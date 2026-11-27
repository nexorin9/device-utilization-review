package entity

// 显式映射表：厂商侧设备编号 → 台账 asset_no。
//
// 台账自带的别名列覆盖不到的情况很常见：厂商换号、院内二次编码、同一台
// 机器在两个厂商系统里挂着两个编号。这些由信息科维护一张显式表 —— 一级键
// 里最直接的一条路：人已经核对过的事实，机器不需要再猜一遍。
//
// 这张表是人工维护的对照表，不是流水：不走接入层那套容错读取（脏行、
// 超长行、块边界那些），但编码探测与台账保持一致 —— 厂商给什么编码都得能读。

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
)

// MappingEntry 显式映射表的一行。
type MappingEntry struct {
	VendorCode string // 厂商侧设备编号
	AssetNo    string // 台账资产编号（权威实体键）
	Note       string // 备注：谁在什么时候核对过
}

// ErrMappingAssetUnknown 映射表指向台账里不存在的资产编号。
var ErrMappingAssetUnknown = errors.New("映射表指向的资产编号不在台账中")

// Mapping 显式映射表索引。
type Mapping struct {
	byVendor map[string]MappingEntry
	rows     []MappingEntry // 按文件顺序保留，便于回看与导出
}

// 映射表表头别名 → 归一列名。厂商与信息科导出这张表时写法不一。
var mappingHeaderAliases = map[string]string{
	"vendorcode": "vendor_code", "vendor_code": "vendor_code",
	"厂商编号": "vendor_code", "厂商设备编号": "vendor_code", "设备编号": "vendor_code",
	"assetno": "asset_no", "asset_no": "asset_no",
	"资产编号": "asset_no", "资产号": "asset_no", "台账资产编号": "asset_no",
	"note": "note", "remark": "note",
	"备注": "note", "说明": "note",
}

// MappingFromEntries 用一批条目建映射表索引。
func MappingFromEntries(entries []MappingEntry) *Mapping {
	m := &Mapping{byVendor: map[string]MappingEntry{}}
	for _, e := range entries {
		e.VendorCode = strings.TrimSpace(e.VendorCode)
		e.AssetNo = strings.TrimSpace(e.AssetNo)
		if e.VendorCode == "" || e.AssetNo == "" {
			continue
		}
		m.byVendor[e.VendorCode] = e
		m.rows = append(m.rows, e)
	}
	return m
}

// LoadMapping 读显式映射表（CSV）。表头列：vendor_code / asset_no / note。
//
// 空行与 # 开头的注释行跳过；两列任一为空的行跳过（不算错误 —— 这张表是
// 人工维护的，填一半的行留着比报错更常见）。
func LoadMapping(path string) (*Mapping, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取显式映射表 %s: %w", path, err)
	}
	text, err := decodeText(data)
	if err != nil {
		return nil, fmt.Errorf("解码显式映射表 %s: %w", path, err)
	}
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord = -1
	r.TrimLeadingSpace = true

	records, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("解析显式映射表 %s: %w", path, err)
	}
	if len(records) == 0 {
		return MappingFromEntries(nil), nil
	}

	colVendor, colAsset, colNote := -1, -1, -1
	for i, h := range records[0] {
		key := strings.ToLower(strings.TrimSpace(h))
		key = strings.NewReplacer(" ", "", "_", "", "-", "", "　", "").Replace(key)
		switch mappingHeaderAliases[key] {
		case "vendor_code":
			colVendor = i
		case "asset_no":
			colAsset = i
		case "note":
			colNote = i
		}
	}
	if colVendor < 0 || colAsset < 0 {
		return nil, fmt.Errorf("显式映射表 %s 的表头不对：需要 vendor_code 与 asset_no 两列", path)
	}

	var entries []MappingEntry
	for _, rec := range records[1:] {
		if len(rec) == 0 {
			continue
		}
		line := strings.TrimSpace(strings.Join(rec, ""))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		entry := MappingEntry{}
		if colVendor < len(rec) {
			entry.VendorCode = strings.TrimSpace(rec[colVendor])
		}
		if colAsset < len(rec) {
			entry.AssetNo = strings.TrimSpace(rec[colAsset])
		}
		if colNote >= 0 && colNote < len(rec) {
			entry.Note = strings.TrimSpace(rec[colNote])
		}
		if entry.VendorCode == "" || entry.AssetNo == "" {
			continue
		}
		entries = append(entries, entry)
	}
	return MappingFromEntries(entries), nil
}

// Lookup 查显式映射。
func (m *Mapping) Lookup(vendorCode string) (MappingEntry, bool) {
	if m == nil {
		return MappingEntry{}, false
	}
	e, ok := m.byVendor[strings.TrimSpace(vendorCode)]
	return e, ok
}

// Len 表内条目数。
func (m *Mapping) Len() int {
	if m == nil {
		return 0
	}
	return len(m.rows)
}

// Rows 按文件顺序返回全部条目。
func (m *Mapping) Rows() []MappingEntry {
	if m == nil {
		return nil
	}
	return append([]MappingEntry(nil), m.rows...)
}

// MissingAssets 找出映射表里指向台账中不存在资产编号的条目。
//
// 这类条目不能默默留着：映射指向一台不存在的机器，人在界面上点了「确认」
// 也是错的。返回出来由信息科当场修表。
func (m *Mapping) MissingAssets(ledger *Ledger) []MappingEntry {
	if m == nil || ledger == nil {
		return nil
	}
	var out []MappingEntry
	for _, e := range m.rows {
		if _, ok := ledger.Asset(e.AssetNo); !ok {
			out = append(out, e)
		}
	}
	return out
}

// decodeText 解码文件内容：优先 UTF-8（去 BOM），不是 UTF-8 就按 GB18030 读。
//
// 与接入层同一套编码探测 —— 厂商给 GBK/GB18030 的表在信息科那边也常见。
func decodeText(data []byte) (string, error) {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if utf8.Valid(data) {
		return string(data), nil
	}
	dec := transform.NewReader(bytes.NewReader(data), simplifiedchinese.GB18030.NewDecoder())
	out, err := io.ReadAll(dec)
	if err != nil {
		return "", err
	}
	return string(out), nil
}
