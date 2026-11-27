// Package xlsx 是一个最小 XLSX 写出器（纯标准库）。
//
// 为什么自己写：证据附页要的是「每个命中一段」，也就是一份工作簿里摆多张
// 工作表。引一个第三方 xlsx 库，等于给院内离线部署添一个依赖；而 xlsx 本
// 来就是 zip + XML，用标准库写一份最小可用的多表工作簿并不复杂。
//
// 只做本项目用得到的子集：内联字符串（不建共享字符串表）、数值、列宽、
// 表头加粗。不做样式、不做公式、不做图表 —— 附页要的是「原始流水行逐条
// 摆出来给人核对」，不是一张要精心排版的报表。
//
// 兼容性由测试守着两件事：
//
//  1. 写出来的文件能被 Excel / WPS / LibreOffice 打开；
//  2. 文件结构能被独立解析器读回（本包的测试解析器，以及院内
//     Python 环境的 openpyxl 校验）。
package xlsx

import (
	"archive/zip"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MaxSheetNameRunes 工作表名长度上限（Excel 的硬限制）。
const MaxSheetNameRunes = 31

// forbiddenSheetChars 工作表名里不允许出现的字符。
//
// Excel 直接拒绝含这些字符的工作表名 —— 报「名称无效」，而不是替用户
// 改掉。所以这里在写文件前就拦下来并报清楚是哪个名字。
const forbiddenSheetChars = `:\/?*[]`

// Cell 一个单元格：要么文本，要么数值。
type Cell struct {
	// Text 文本内容（IsNumber 为 false 时用）。
	Text string
	// Number 数值内容（IsNumber 为 true 时用）。
	Number float64
	// IsNumber 是否按数值写入（数值能被 Excel 求和，文本不能）。
	IsNumber bool
	// Header 是否是表头（加粗）。
	Header bool
}

// TextCell 造一个文本单元格。
func TextCell(s string) Cell { return Cell{Text: s} }

// NumberCell 造一个数值单元格。
func NumberCell(v float64) Cell { return Cell{Number: v, IsNumber: true} }

// HeaderCell 造一个加粗的表头单元格。
func HeaderCell(s string) Cell { return Cell{Text: s, Header: true} }

// Row 一行。
type Row struct {
	// Cells 单元格（从 A 列开始依次排）。
	Cells []Cell
}

// Sheet 一张工作表。
type Sheet struct {
	// Name 工作表名（≤31 字符，不含 : \ / ? * [ ]）。
	Name string
	// ColWidths 各列宽度（可留空）。
	ColWidths []float64
	// Rows 行（顺序即行序）。
	Rows []Row
}

// Write 把工作簿写到 path。
//
// 工作表名重复或非法时**报错**，不静默改名 —— 附页的工作表名带命中 id，
// 改名等于把「哪张表是哪条命中」这件事弄丢了。
func Write(path string, sheets []Sheet) error {
	if len(sheets) == 0 {
		return fmt.Errorf("xlsx: 没有工作表可写")
	}
	names := make([]string, len(sheets))
	seen := map[string]bool{}
	for i, sh := range sheets {
		name, err := checkSheetName(sh.Name, seen)
		if err != nil {
			return fmt.Errorf("xlsx: 第 %d 张工作表 %q: %w", i+1, sh.Name, err)
		}
		seen[name] = true
		names[i] = name
	}

	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("xlsx: 建目录 %s: %w", dir, err)
		}
	}
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("xlsx: 建文件 %s: %w", path, err)
	}
	defer f.Close()

	zw := zip.NewWriter(f)
	parts := []struct {
		name string
		data string
	}{
		{"[Content_Types].xml", contentTypes(len(sheets))},
		{"_rels/.rels", rootRels()},
		{"xl/workbook.xml", workbookXML(names)},
		{"xl/_rels/workbook.xml.rels", workbookRels(len(sheets))},
		{"xl/styles.xml", stylesXML()},
	}
	for i, sh := range sheets {
		parts = append(parts, struct {
			name string
			data string
		}{fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1), sheetXML(sh)})
	}
	for _, p := range parts {
		if err := writePart(zw, p.name, p.data); err != nil {
			return fmt.Errorf("xlsx: 写 %s: %w", p.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		return fmt.Errorf("xlsx: 收尾 zip: %w", err)
	}
	return nil
}

// writePart 写一个 zip 部件。
func writePart(zw *zip.Writer, name, data string) error {
	w, err := zw.CreateHeader(&zip.FileHeader{
		Name:   name,
		Method: zip.Deflate,
	})
	if err != nil {
		return err
	}
	_, err = w.Write([]byte(data))
	return err
}

// checkSheetName 校验工作表名；非法时报错。
func checkSheetName(name string, seen map[string]bool) (string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", fmt.Errorf("工作表名为空")
	}
	if utf8.RuneCountInString(trimmed) > MaxSheetNameRunes {
		return "", fmt.Errorf("工作表名超过 %d 个字符", MaxSheetNameRunes)
	}
	if strings.ContainsAny(trimmed, forbiddenSheetChars) {
		return "", fmt.Errorf("工作表名含 Excel 不允许的字符 %s", forbiddenSheetChars)
	}
	if seen[trimmed] {
		return "", fmt.Errorf("工作表名重复")
	}
	return trimmed, nil
}

// SanitizeSheetName 把任意字符串收拾成一个合法的工作表名。
//
// 非法字符换成 "-"，超长截断，空名给个兜底。**不**处理重名 —— 重名要
// 报错，不能悄悄改名（附页的工作表名带命中 id，改名等于把「哪张表是哪条
// 命中」弄丢了）。
func SanitizeSheetName(name string) string {
	cleaned := strings.Map(func(r rune) rune {
		if strings.ContainsRune(forbiddenSheetChars, r) {
			return '-'
		}
		return r
	}, strings.TrimSpace(name))
	cleaned = strings.TrimSpace(cleaned)
	if utf8.RuneCountInString(cleaned) > MaxSheetNameRunes {
		runes := []rune(cleaned)
		cleaned = string(runes[:MaxSheetNameRunes])
	}
	if cleaned == "" {
		return "Sheet"
	}
	return cleaned
}

// xmlHeader XML 声明。所有部件都以它开头。
const xmlHeader = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n"

// contentTypes 内容类型清单（OPC 必需）。
func contentTypes(sheetCount int) string {
	var b strings.Builder
	b.WriteString(xmlHeader)
	b.WriteString(`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">`)
	b.WriteString(`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>`)
	b.WriteString(`<Default Extension="xml" ContentType="application/xml"/>`)
	b.WriteString(`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>`)
	b.WriteString(`<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>`)
	for i := 1; i <= sheetCount; i++ {
		b.WriteString(`<Override PartName="/xl/worksheets/sheet`)
		b.WriteString(strconv.Itoa(i))
		b.WriteString(`.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`)
	}
	b.WriteString(`</Types>`)
	return b.String()
}

// rootRels 包级关系（指向工作簿）。
func rootRels() string {
	return xmlHeader +
		`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>` +
		`</Relationships>`
}

// workbookXML 工作簿清单。
func workbookXML(names []string) string {
	var b strings.Builder
	b.WriteString(xmlHeader)
	b.WriteString(`<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">`)
	b.WriteString(`<sheets>`)
	for i, name := range names {
		b.WriteString(`<sheet name="`)
		b.WriteString(escapeXML(name))
		b.WriteString(`" sheetId="`)
		b.WriteString(strconv.Itoa(i + 1))
		b.WriteString(`" r:id="rId`)
		b.WriteString(strconv.Itoa(i + 1))
		b.WriteString(`"/>`)
	}
	b.WriteString(`</sheets></workbook>`)
	return b.String()
}

// workbookRels 工作簿部件的关系（工作表 + 样式）。
func workbookRels(sheetCount int) string {
	var b strings.Builder
	b.WriteString(xmlHeader)
	b.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	for i := 1; i <= sheetCount; i++ {
		b.WriteString(`<Relationship Id="rId`)
		b.WriteString(strconv.Itoa(i))
		b.WriteString(`" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet`)
		b.WriteString(strconv.Itoa(i))
		b.WriteString(`.xml"/>`)
	}
	b.WriteString(`<Relationship Id="rId`)
	b.WriteString(strconv.Itoa(sheetCount + 1))
	b.WriteString(`" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>`)
	b.WriteString(`</Relationships>`)
	return b.String()
}

// stylesXML 最小样式表。
//
// Excel 有两条硬要求：fills 的前两个必须是 none 与 gray125；cellXfs 至少
// 一条（s="1" 指向第二条 = 加粗表头）。
func stylesXML() string {
	return xmlHeader +
		`<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
		`<fonts count="2">` +
		`<font><sz val="11"/><name val="等线"/></font>` +
		`<font><b/><sz val="11"/><name val="等线"/></font>` +
		`</fonts>` +
		`<fills count="2">` +
		`<fill><patternFill patternType="none"/></fill>` +
		`<fill><patternFill patternType="gray125"/></fill>` +
		`</fills>` +
		`<borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders>` +
		`<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>` +
		`<cellXfs count="2">` +
		`<xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/>` +
		`<xf numFmtId="0" fontId="1" fillId="0" borderId="0" xfId="0" applyFont="1"/>` +
		`</cellXfs>` +
		// cellStyles 给出「Normal」默认样式：少了它，openpyxl 会提示
		// 「工作簿没有默认样式」，Excel 也会把整表套成无格式。
		`<cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles>` +
		`</styleSheet>`
}

// sheetXML 一张工作表的 XML。
func sheetXML(sh Sheet) string {
	var b strings.Builder
	b.WriteString(xmlHeader)
	b.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	if len(sh.ColWidths) > 0 {
		b.WriteString(`<cols>`)
		for i, w := range sh.ColWidths {
			b.WriteString(`<col min="`)
			b.WriteString(strconv.Itoa(i + 1))
			b.WriteString(`" max="`)
			b.WriteString(strconv.Itoa(i + 1))
			b.WriteString(`" width="`)
			b.WriteString(strconv.FormatFloat(w, 'f', -1, 64))
			b.WriteString(`" customWidth="1"/>`)
		}
		b.WriteString(`</cols>`)
	}
	b.WriteString(`<sheetData>`)
	for ri, row := range sh.Rows {
		b.WriteString(`<row r="`)
		b.WriteString(strconv.Itoa(ri + 1))
		b.WriteString(`">`)
		for ci, c := range row.Cells {
			writeCell(&b, ci+1, ri+1, c)
		}
		b.WriteString(`</row>`)
	}
	b.WriteString(`</sheetData></worksheet>`)
	return b.String()
}

// writeCell 写一个单元格。
//
// 空文本单元格整个不写：Excel 里空单元格与「有内容但为空」没有区别，
// 但写进去会让文件大一圈。
func writeCell(b *strings.Builder, col, row int, c Cell) {
	ref := colName(col) + strconv.Itoa(row)
	style := ""
	if c.Header {
		style = ` s="1"`
	}
	if c.IsNumber {
		b.WriteString(`<c r="`)
		b.WriteString(ref)
		b.WriteString(`"`)
		b.WriteString(style)
		b.WriteString(`><v>`)
		b.WriteString(strconv.FormatFloat(c.Number, 'f', -1, 64))
		b.WriteString(`</v></c>`)
		return
	}
	text := sanitizeText(c.Text)
	if text == "" {
		return
	}
	b.WriteString(`<c r="`)
	b.WriteString(ref)
	b.WriteString(`"`)
	b.WriteString(style)
	b.WriteString(` t="inlineStr"><is><t xml:space="preserve">`)
	b.WriteString(escapeXML(text))
	b.WriteString(`</t></is></c>`)
}

// colName 列号转列名（1 → A，27 → AA）。
func colName(n int) string {
	if n <= 0 {
		return "A"
	}
	name := ""
	for n > 0 {
		n--
		name = string(rune('A'+n%26)) + name
		n /= 26
	}
	return name
}

// escapeXML 转义 XML 文本里的特殊字符。
func escapeXML(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		case '\'':
			b.WriteString("&apos;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// sanitizeText 去掉 XML 1.0 不允许出现的字符。
//
// 厂商流水里有控制字符（BEL、VT 等）不是稀罕事。带着它们写进 XML，
// Excel 会报「文件已损坏」—— 一份打不开的附页等于没有附页。
// 非法 UTF-8 字节序列同样在这里丢掉（转成 U+FFFD 会被 Excel 当乱码，
// 直接删掉更干净）。
func sanitizeText(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ToValidUTF8(s, "")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\t', r == '\n', r == '\r':
			b.WriteRune(r)
		case r < 0x20:
			// 其余控制字符在 XML 里非法，直接丢。
		case r == 0xFFFE || r == 0xFFFF:
			// 非字符位，丢。
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
