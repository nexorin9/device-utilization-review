package entity

// 厂商设备名录（roster）与待绑定候选。
//
// 流水里只有设备编号、时间与数量，没有型号、注册证号这些属性。待绑定区要
// 给出「可能是这几台」的候选，就得靠厂商随流水一起投过来的设备名录 ——
// 名录里的设备编号与流水同口径（都是厂商侧编号），属性字段则是候选匹配的
// 依据。

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode"

	"device-utilization-review/internal/ingest"
)

// 候选匹配用的四个维度。
const (
	DimModel     = "model"       // 型号
	DimRegCertNo = "reg_cert_no" // 注册人（医疗器械注册证号）
	DimDeptCode  = "dept_code"   // 科室
	DimUDIDI     = "udi_di"      // UDI 唯一标识
)

// VendorDims 厂商侧登记的设备属性，用于待绑定候选匹配。
type VendorDims struct {
	Name      string
	Model     string
	RegCertNo string
	DeptCode  string
	UDIDI     string
}

// Empty 四个维度都没有取值 —— 这台设备没法参与候选匹配。
func (d VendorDims) Empty() bool {
	return d.Model == "" && d.RegCertNo == "" && d.DeptCode == "" && d.UDIDI == ""
}

// VendorDevice 名录里的一台设备。
type VendorDevice struct {
	VendorCode string     // 厂商侧设备编号（与流水同口径）
	Dims       VendorDims // 设备属性
}

// Catalog 厂商设备名录索引。
type Catalog struct {
	byVendor map[string]VendorDevice
}

// CatalogFromRows 从名录原始行建索引。
//
// 名录来自厂商投递目录里的 roster.xlsx，或设备采集接口带回来的设备属性 ——
// 两边归一到同一套列名，所以索引只有一份实现。
//
// 注意：名录里的 asset_no 列放的是**厂商侧**设备编号（与流水里的设备编号
// 同口径），不是台账的资产编号。台账资产编号是绑定之后的结果。
func CatalogFromRows(rows []ingest.RawRow) *Catalog {
	c := &Catalog{byVendor: map[string]VendorDevice{}}
	for _, row := range rows {
		code := strings.TrimSpace(row.Fields[ingest.ColAssetNo])
		if code == "" {
			continue
		}
		dev := VendorDevice{
			VendorCode: code,
			Dims: VendorDims{
				Name:      strings.TrimSpace(row.Fields[ingest.ColDeviceName]),
				Model:     strings.TrimSpace(row.Fields[ingest.ColModel]),
				RegCertNo: strings.TrimSpace(row.Fields[ingest.ColRegCertNo]),
				DeptCode:  strings.TrimSpace(row.Fields[ingest.ColDeptCode]),
				UDIDI:     strings.TrimSpace(row.Fields[ingest.ColUDIDI]),
			},
		}
		// 同一编号在名录里出现多次（厂商合并了多个产品线）时以属性更全的一条为准。
		if old, ok := c.byVendor[code]; ok && dimsFilled(dev.Dims) <= dimsFilled(old.Dims) {
			continue
		}
		c.byVendor[code] = dev
	}
	return c
}

// dimsFilled 数一条维度里有几个字段有取值。
func dimsFilled(d VendorDims) int {
	n := 0
	for _, v := range []string{d.Name, d.Model, d.RegCertNo, d.DeptCode, d.UDIDI} {
		if v != "" {
			n++
		}
	}
	return n
}

// LoadCatalog 读厂商设备名录文件（.csv 或 .xlsx）。
func LoadCatalog(path string) (*Catalog, error) {
	var doc *ingest.CSVDocument
	var err error
	switch strings.ToLower(filepath.Ext(path)) {
	case ".xlsx":
		doc, err = ingest.ReadXLSX(path)
	default:
		doc, err = ingest.ReadCSV(path, ingest.DefaultCSVOptions())
	}
	if err != nil {
		return nil, fmt.Errorf("读取厂商设备名录 %s: %w", path, err)
	}
	rows := make([]ingest.RawRow, 0, len(doc.Records))
	for _, rec := range doc.Records {
		if rec.Dirty {
			continue
		}
		rows = append(rows, ingest.RawRow{
			Source:  path,
			Line:    rec.Line,
			Fields:  rec.Fields,
			RawLine: rec.RawLine,
		})
	}
	return CatalogFromRows(rows), nil
}

// Lookup 查名录里的设备。
func (c *Catalog) Lookup(vendorCode string) (VendorDevice, bool) {
	if c == nil {
		return VendorDevice{}, false
	}
	d, ok := c.byVendor[strings.TrimSpace(vendorCode)]
	return d, ok
}

// Len 名录里的设备数。
func (c *Catalog) Len() int {
	if c == nil {
		return 0
	}
	return len(c.byVendor)
}

// PendingCandidate 待绑定区里的一个候选台账设备及其匹配度。
type PendingCandidate struct {
	Asset Asset
	// Score 命中的维度数（0..4）。
	Score int
	// MatchedDims 命中的维度名，按固定顺序（型号 → 注册人 → 科室 → UDI）。
	MatchedDims []string
	// MissingDims 比对不上的维度名 —— 界面上要让人知道差在哪。
	MissingDims []string
	// UnavailableDims 任一侧没登记、无法比对的维度名。
	UnavailableDims []string
	// Reason 人话理由：这台为什么像、差在哪。
	Reason string
	// Normalizations 比对前做过的归一动作。
	Normalizations []string
	// UDIConfirmed UDI 与台账完全一致（最强的一维）。
	UDIConfirmed bool
	// UDIContributed UDI 是否参与了判定。
	UDIContributed bool
}

// matchCandidates 按二级归并键给台账设备打分并排序（分高在前）。
//
// 这一层只给「候选」，不下结论：候选是给人一键确认的清单，不是自动合并
// 的依据 —— 就近合并会把两台设备的使用量混成一台。三元组命中多台时由
// SecondaryResult.Ambiguous 点名，必须人工裁决。
func matchCandidates(dims VendorDims, assets []Asset, limit int, opts SecondaryOptions) ([]PendingCandidate, SecondaryResult) {
	if limit > 0 {
		opts.Limit = limit
	}
	res := NewSecondaryKey(opts).Match(dims, assets)
	out := make([]PendingCandidate, 0, len(res.Candidates))
	for _, c := range res.Candidates {
		out = append(out, PendingCandidate{
			Asset:           c.Asset,
			Score:           c.Score,
			MatchedDims:     c.MatchedDims,
			MissingDims:     c.MissingDims,
			UnavailableDims: c.UnavailableDims,
			Reason:          c.Reason,
			Normalizations:  c.Normalizations,
			UDIConfirmed:    c.UDIConfirmed,
			UDIContributed:  c.UDIContributed,
		})
	}
	return out, res
}

// normalizeDim 维度取值的归一：去空白、全角转半角、字母转大写。
//
// 台账状态归一（报废 / 注销 / 退网…）用它；设备属性的容错归一在二级归并键
// 里做 —— 那边需要给出理由，不能悄悄放宽匹配。
func normalizeDim(s string) string {
	return strings.ToUpper(strings.TrimSpace(toHalfWidth(s)))
}

// toHalfWidth 全角 ASCII 转半角。
func toHalfWidth(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '　' {
			return ' '
		}
		if r >= '！' && r <= '～' {
			return r - '！' + '!'
		}
		return r
	}, s)
}

// normalizeCode 厂商侧设备编号的归一：去空白与常见分隔符、全角转半角、字母转大写。
//
// 分隔符（- _ .）一并去掉，是为了让「MD-0032」「MD 0032」「ＭＤ－００３２」
// 这三种写法落到同一个桶里。代价是两个只差分隔符的编号会撞进同一个桶 ——
// 那时它们会一起进歧义队列由人裁决，绝不会自动合并成一台。
func normalizeCode(s string) string {
	var b strings.Builder
	for _, r := range toHalfWidth(strings.TrimSpace(s)) {
		if unicode.IsSpace(r) || r == '-' || r == '_' || r == '.' {
			continue
		}
		b.WriteRune(unicode.ToUpper(r))
	}
	return b.String()
}
