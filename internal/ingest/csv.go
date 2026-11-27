package ingest

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// 归一后的列名。三条入站形态与资产台账导出共用这一套列名，
// 厂商各自的写法在 aliasTable 里映射过来。
const (
	ColAssetNo      = "asset_no"
	ColCheckTime    = "check_time"
	ColItemCode     = "item_code"
	ColQuantity     = "quantity"
	ColDeviceName   = "device_name"
	ColDeptCode     = "dept_code"
	ColName         = "name"
	ColModel        = "model"
	ColRegCertNo    = "reg_cert_no"
	ColUDIDI        = "udi_di"
	ColStatus       = "status"
	ColPurchaseDate = "purchase_date"
	ColInstallDate  = "install_date"
	ColDeviceAlias  = "device_alias"
	// ColCategory 资产台账的设备类别（影像 / 超声 / 检验 / 治疗 …）。
	//
	// 它**不**进 allColumns：allColumns 是「事实行这张表该有的列」，缺了要
	// 报缺列；设备类别是台账独有的维度，厂商流水里本来就没有这一列 ——
	// 把它算进缺列等于天天报一条不存在的缺口。
	ColCategory = "category"
)

// allColumns 归一列的完整清单，用于统计「表头里没出现的列」。
var allColumns = []string{
	ColAssetNo, ColCheckTime, ColItemCode, ColQuantity, ColDeviceName,
	ColDeptCode, ColName, ColModel, ColRegCertNo, ColUDIDI, ColStatus,
	ColPurchaseDate, ColInstallDate, ColDeviceAlias,
}

// aliasTable 厂商与院内导出各自的列名写法 → 归一列名。
// key 已做归一（去空格/下划线/连字符并转小写）。
var aliasTable = map[string]string{
	"assetno": ColAssetNo, "设备编号": ColAssetNo, "设备编码": ColAssetNo,
	"资产编号": ColAssetNo, "资产号": ColAssetNo, "机器编码": ColAssetNo,
	"checktime": ColCheckTime, "使用时间": ColCheckTime, "检查时间": ColCheckTime,
	"统计时间": ColCheckTime, "采集时间": ColCheckTime,
	"itemcode": ColItemCode, "项目代码": ColItemCode, "项目码": ColItemCode,
	"检查项目": ColItemCode, "统计项目": ColItemCode,
	"quantity": ColQuantity, "qty": ColQuantity, "数量": ColQuantity,
	"台次": ColQuantity, "使用次数": ColQuantity, "使用量": ColQuantity,
	"devicename": ColDeviceName, "器械名称": ColDeviceName, "机器名称": ColDeviceName,
	"deptcode": ColDeptCode, "科室代码": ColDeptCode, "科室编码": ColDeptCode, "科室": ColDeptCode,
	"name": ColName, "设备名称": ColName, "资产名称": ColName,
	"model": ColModel, "型号": ColModel, "规格型号": ColModel,
	"regcertno": ColRegCertNo, "注册证号": ColRegCertNo, "注册证编号": ColRegCertNo,
	"医疗器械注册证": ColRegCertNo,
	"udi":     ColUDIDI, "udidi": ColUDIDI, "唯一标识": ColUDIDI, "udi编码": ColUDIDI,
	"status": ColStatus, "状态": ColStatus, "使用状态": ColStatus, "台账状态": ColStatus,
	"purchasedate": ColPurchaseDate, "购置日期": ColPurchaseDate, "购入日期": ColPurchaseDate,
	"采购日期":        ColPurchaseDate,
	"installdate": ColInstallDate, "安装日期": ColInstallDate, "启用日期": ColInstallDate,
	"投入使用日期":      ColInstallDate,
	"devicealias": ColDeviceAlias, "别名": ColDeviceAlias, "设备别名": ColDeviceAlias,
	"院内编码": ColDeviceAlias,
	// 设备类别（台账维度）：院内导出常见「设备类别」「资产类别」，有的直接
	// 写英文 category。
	"category": ColCategory, "设备类别": ColCategory, "资产类别": ColCategory,
	"设备分类": ColCategory, "分类": ColCategory, "类别": ColCategory,
}

// CSVOptions 读取 CSV 的可调参数。
type CSVOptions struct {
	MaxLineBytes int // 单行字节上限，超出记为超长行并打标（不撑爆内存）
	BlockSize    int // 块读取大小；行跨块时保留尾部缓冲，不截断行
}

// CSVStats 读取过程的统计口径：脏行、跳过的表头、编码回退都要单独计数。
type CSVStats struct {
	RowsRead         int      // 成功映射为数据记录的行数
	DirtyRows        int      // 跳过并计数的脏行
	PreambleRows     int      // 表头之前的说明行
	HeaderRows       int      // 识别到的表头行数
	RepeatHeaderRows int      // 其中重复出现的表头（厂商拼接文件常见）
	MissingValues    int      // 已知列取值为空的次数（与脏行分别计数）
	ExtraFieldRows   int      // 字段数多于表头的行
	OversizedRows    int      // 超过单行上限的行（已截断并打标，不静默丢弃）
	GB18030Lines     int      // 触发 GB18030 回退解码的行数
	UndecodableRows  int      // 两种编码都解不出来的行
	MissingColumns   []string // 表头里没有出现、取值恒为空的归一列
}

// CSVRecord 一条已映射到归一列名的记录。
type CSVRecord struct {
	Line      int
	Fields    map[string]string
	RawLine   string
	Dirty     bool
	Oversized bool // 该行超过单行上限，原始文本已截断
	Reason    string
}

// CSVDocument 一个文件读出来的全部记录与统计。
type CSVDocument struct {
	Path    string
	Records []CSVRecord
	Stats   CSVStats
	Header  []string // 归一后的表头列（按原顺序）
}

// DefaultCSVOptions 返回默认读取参数。
func DefaultCSVOptions() CSVOptions {
	return CSVOptions{MaxLineBytes: 32 * 1024 * 1024, BlockSize: 64 * 1024}
}

// DiscoverFiles 列出目录下匹配前缀的 CSV 文件（按文件名排序，保证可复现）。
func DiscoverFiles(dir, prefix string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(strings.ToLower(name), ".csv") {
			continue
		}
		if prefix != "" && !strings.HasPrefix(name, prefix) {
			continue
		}
		out = append(out, filepath.Join(dir, name))
	}
	sort.Strings(out)
	return out, nil
}

// TableBuilder 逐行把原始字段映射成归一列名的记录。
//
// CSV 与 XLSX 共用这一套口径：表头识别、重复表头跳过、缺列补空、
// 空值单独计数、脏行单独计数 —— 两条文件形态产出的内部结构必须一致。
type TableBuilder struct {
	stats      CSVStats
	headerIdx  map[string]int
	headerCols []string
	seenCols   map[string]bool
	records    []CSVRecord
}

// Add 收一行已切分好的字段。fields 为空表示该行没有任何单元格。
func (b *TableBuilder) Add(line int, fields []string, rawText string) {
	if b.headerIdx == nil {
		if idx, cols := detectHeader(fields); idx != nil {
			b.headerIdx, b.headerCols = idx, cols
			b.seenCols = map[string]bool{}
			b.stats.HeaderRows++
			return
		}
		b.stats.PreambleRows++
		return
	}
	if _, cols := detectHeader(fields); cols != nil {
		b.stats.HeaderRows++
		b.stats.RepeatHeaderRows++
		return
	}
	if len(fields) > len(b.headerCols) {
		b.stats.ExtraFieldRows++
		b.stats.DirtyRows++
		b.records = append(b.records, CSVRecord{Line: line, RawLine: rawText, Dirty: true, Reason: "字段数多于表头"})
		return
	}
	mapped := make(map[string]string, len(b.headerCols))
	for col, idx := range b.headerIdx {
		if idx < len(fields) {
			mapped[col] = strings.TrimSpace(fields[idx])
		} else {
			mapped[col] = ""
		}
		if mapped[col] == "" {
			b.stats.MissingValues++
		}
		b.seenCols[col] = true
	}
	b.stats.RowsRead++
	b.records = append(b.records, CSVRecord{Line: line, Fields: mapped, RawLine: rawText})
}

// AddDirty 收一行已知坏掉的记录（超长行、解析失败等）。
func (b *TableBuilder) AddDirty(rec CSVRecord) {
	b.stats.DirtyRows++
	b.records = append(b.records, rec)
}

// Finish 收尾：补齐缺列清单并产出文档。
func (b *TableBuilder) Finish(path string) *CSVDocument {
	doc := &CSVDocument{Path: path, Records: b.records, Stats: b.stats, Header: b.headerCols}
	if b.headerIdx != nil {
		for _, col := range allColumns {
			if !b.seenCols[col] {
				doc.Stats.MissingColumns = append(doc.Stats.MissingColumns, col)
			}
		}
	}
	return doc
}

// ReadCSV 读取一个 CSV 文件：自动探测 UTF-8 / GB18030、识别表头、
// 缺列补空、跳过脏行并计数。输出归一列名映射后的记录。
func ReadCSV(path string, opts CSVOptions) (*CSVDocument, error) {
	if opts.MaxLineBytes <= 0 {
		opts.MaxLineBytes = 32 * 1024 * 1024
	}
	if opts.BlockSize <= 0 {
		opts.BlockSize = 64 * 1024
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	lines, err := readPhysicalLines(f, opts.BlockSize, opts.MaxLineBytes)
	if err != nil {
		return nil, fmt.Errorf("读取 %s: %w", path, err)
	}

	b := &TableBuilder{}
	for _, rec := range decodeRecords(lines, &b.stats) {
		if rec.Oversized {
			b.AddDirty(CSVRecord{Line: rec.Line, RawLine: rec.Text, Dirty: true, Oversized: true,
				Reason: "超过单行上限，原始文本已截断"})
			continue
		}
		fields, err := parseRecord(rec.Text)
		if err != nil {
			b.AddDirty(CSVRecord{Line: rec.Line, RawLine: rec.Text, Dirty: true, Reason: "CSV 解析失败: " + err.Error()})
			continue
		}
		b.Add(rec.Line, fields, rec.Text)
	}
	return b.Finish(path), nil
}

// readPhysicalLines 按块读取物理行：块边界不截断行（尾部保留到下一块），
// 单行超过上限时截断并打标，不撑爆内存。
//
// 这套语义对齐源产品「按块读行 + 行长上限」的流式读取：一行可以跨块，
// 但不会被块边界切断；超长行不撑爆内存，也不被静默丢弃。
func readPhysicalLines(r io.Reader, blockSize, maxLineBytes int) ([]rawLine, error) {
	br := bufio.NewReaderSize(r, 64*1024)
	var (
		out      []rawLine
		tail     []byte
		lineNo   int
		skipping bool
	)
	for {
		chunk := make([]byte, blockSize)
		n, err := br.Read(chunk)
		if n > 0 {
			buf := append(tail, chunk[:n]...)
			tail = nil
			for len(buf) > 0 {
				idx := bytes.IndexByte(buf, '\n')
				if skipping {
					if idx < 0 {
						buf = nil
						break
					}
					buf = buf[idx+1:]
					skipping = false
					continue
				}
				if idx < 0 {
					if len(buf) > maxLineBytes {
						lineNo++
						out = append(out, rawLine{Line: lineNo, Bytes: buf[:maxLineBytes], Oversized: true})
						buf = nil
						skipping = true
					} else {
						tail = buf
					}
					break
				}
				part := buf[:idx]
				buf = buf[idx+1:]
				lineNo++
				if len(part) > maxLineBytes {
					out = append(out, rawLine{Line: lineNo, Bytes: part[:maxLineBytes], Oversized: true})
					continue
				}
				out = append(out, rawLine{Line: lineNo, Bytes: part})
			}
		}
		if err == io.EOF {
			if len(tail) > 0 {
				lineNo++
				out = append(out, rawLine{Line: lineNo, Bytes: tail})
			}
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

type rawLine struct {
	Line      int
	Bytes     []byte
	Oversized bool
}

// decodeRecords 逐行解码（UTF-8 优先，非法字节序列回退 GB18030），
// 并把被引号包裹的跨行字段合并成一条逻辑记录。
func decodeRecords(lines []rawLine, stats *CSVStats) []logicalRecord {
	var out []logicalRecord
	for _, ln := range lines {
		if ln.Oversized {
			stats.OversizedRows++
			stats.DirtyRows++
			text, _, ok := decodeBytes(ln.Bytes)
			if !ok {
				text = string(ln.Bytes)
			}
			out = append(out, logicalRecord{Line: ln.Line, Text: text, Oversized: true})
			continue
		}
		text, isGB, ok := decodeBytes(ln.Bytes)
		if !ok {
			stats.UndecodableRows++
			stats.DirtyRows++
			continue
		}
		if isGB {
			stats.GB18030Lines++
		}
		text = strings.TrimSuffix(text, "\r")
		if len(out) > 0 && out[len(out)-1].Open {
			out[len(out)-1].Text += "\n" + text
			out[len(out)-1].Open = hasOpenQuote(out[len(out)-1].Text)
			continue
		}
		out = append(out, logicalRecord{Line: ln.Line, Text: text, Open: hasOpenQuote(text)})
	}
	return out
}

type logicalRecord struct {
	Line      int
	Text      string
	Open      bool // 引号尚未闭合，等下一行拼接
	Oversized bool
}

// decodeBytes UTF-8 优先；不是合法 UTF-8 时回退 GB18030。
// 两种都解不出来时返回 ok=false（该行按脏行计数，不静默吞掉）。
func decodeBytes(b []byte) (text string, isGB18030 bool, ok bool) {
	b = bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
	if utf8.Valid(b) {
		return string(b), false, true
	}
	out, err := simplifiedchinese.GB18030.NewDecoder().Bytes(b)
	if err != nil || bytes.ContainsRune(out, utf8.RuneError) {
		return "", true, false
	}
	return string(out), true, true
}

// hasOpenQuote 判断引号是否成对闭合（"" 是转义的双引号）。
func hasOpenQuote(s string) bool {
	inQuote := false
	for i := 0; i < len(s); i++ {
		if s[i] != '"' {
			continue
		}
		if inQuote && i+1 < len(s) && s[i+1] == '"' {
			i++
			continue
		}
		inQuote = !inQuote
	}
	return inQuote
}

// parseRecord 用 encoding/csv 解析一条逻辑记录（容忍脏行里的错位引号）。
func parseRecord(text string) ([]string, error) {
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	r.TrimLeadingSpace = true
	return r.Read()
}

// detectHeader 判断一行是否是表头：命中两个及以上已知列别名才算。
// 返回 归一列名 → 列下标，以及归一后的表头列序列。
func detectHeader(fields []string) (map[string]int, []string) {
	idx := map[string]int{}
	var cols []string
	hits := 0
	for i, cell := range fields {
		key := normalizeKey(cell)
		canonical, ok := aliasTable[key]
		if !ok {
			continue
		}
		if _, dup := idx[canonical]; dup {
			continue
		}
		idx[canonical] = i
		cols = append(cols, canonical)
		hits++
	}
	if hits < 2 {
		return nil, nil
	}
	return idx, cols
}

// normalizeKey 列名归一：去空格、去下划线与连字符、转小写。
func normalizeKey(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ToLower(s)
	replacer := strings.NewReplacer("_", "", "-", "", " ", "", "　", "")
	return replacer.Replace(s)
}
