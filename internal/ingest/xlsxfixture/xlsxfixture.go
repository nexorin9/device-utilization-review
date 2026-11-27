// Package xlsxfixture 构造最小 xlsx 测试夹具。
//
// 厂商投递的设备名录是 xlsx，单测需要能自己造出真实结构的文件；
// 这里用标准库 archive/zip + 手写 XML 拼一个最小工作簿，
// 不引第三方依赖（院内离线环境装依赖是真实约束）。
package xlsxfixture

import (
	"archive/zip"
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// Cell 一个单元格：文本、共享字符串或数值三种存储形态。
type Cell struct {
	Text   string
	Shared bool // 用共享字符串存储（t="s"）
	Number bool // 用数值存储（无 t 属性）
}

// TextCell 文本单元格（内联字符串）。
func TextCell(s string) Cell { return Cell{Text: s} }

// SharedCell 共享字符串单元格。
func SharedCell(s string) Cell { return Cell{Text: s, Shared: true} }

// NumberCell 数值单元格。
func NumberCell(v float64) Cell {
	return Cell{Text: strconv.FormatFloat(v, 'f', -1, 64), Number: true}
}

// Sheet 一个工作表。
type Sheet struct {
	Name string
	Rows [][]Cell
}

// Build 造一个 xlsx 文件的字节流。共享字符串按出现顺序收集。
func Build(sheets ...Sheet) ([]byte, error) {
	if len(sheets) == 0 {
		return nil, fmt.Errorf("至少要有一个工作表")
	}
	var shared []string
	sharedIndex := map[string]int{}
	for _, sh := range sheets {
		for _, row := range sh.Rows {
			for _, c := range row {
				if !c.Shared {
					continue
				}
				if _, ok := sharedIndex[c.Text]; !ok {
					sharedIndex[c.Text] = len(shared)
					shared = append(shared, c.Text)
				}
			}
		}
	}

	buf := &bytes.Buffer{}
	zw := zip.NewWriter(buf)
	write := func(name, content string) error {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write([]byte(content))
		return err
	}

	if err := write("[Content_Types].xml", contentTypes(sheets)); err != nil {
		return nil, err
	}
	if err := write("xl/workbook.xml", workbook(sheets)); err != nil {
		return nil, err
	}
	if err := write("xl/_rels/workbook.xml.rels", workbookRels(sheets)); err != nil {
		return nil, err
	}
	if err := write("xl/styles.xml", stylesXML); err != nil {
		return nil, err
	}
	if err := write("xl/sharedStrings.xml", sharedStrings(shared)); err != nil {
		return nil, err
	}
	for i, sh := range sheets {
		if err := write(fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1), sheetXML(sh, sharedIndex)); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func contentTypes(sheets []Sheet) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	b.WriteString(`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">`)
	b.WriteString(`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>`)
	b.WriteString(`<Default Extension="xml" ContentType="application/xml"/>`)
	b.WriteString(`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>`)
	b.WriteString(`<Override PartName="/xl/sharedStrings.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sharedStrings+xml"/>`)
	b.WriteString(`<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>`)
	for i := range sheets {
		b.WriteString(fmt.Sprintf(`<Override PartName="/xl/worksheets/sheet%d.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`, i+1))
	}
	b.WriteString(`</Types>`)
	return b.String()
}

func workbook(sheets []Sheet) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	b.WriteString(`<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" `)
	b.WriteString(`xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">`)
	b.WriteString(`<sheets>`)
	for i, sh := range sheets {
		name := sh.Name
		if name == "" {
			name = fmt.Sprintf("Sheet%d", i+1)
		}
		b.WriteString(fmt.Sprintf(`<sheet name="%s" sheetId="%d" r:id="rId%d"/>`, escape(name), i+1, i+1))
	}
	b.WriteString(`</sheets></workbook>`)
	return b.String()
}

func workbookRels(sheets []Sheet) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	b.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	for i := range sheets {
		b.WriteString(fmt.Sprintf(`<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet%d.xml"/>`, i+1, i+1))
	}
	b.WriteString(`<Relationship Id="rIdStyles" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>`)
	b.WriteString(`<Relationship Id="rIdShared" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings" Target="sharedStrings.xml"/>`)
	b.WriteString(`</Relationships>`)
	return b.String()
}

const stylesXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
	`<fonts count="1"><font><sz val="11"/><name val="Calibri"/></font></fonts>` +
	`<fills count="1"><fill><patternFill patternType="none"/></fill></fills>` +
	`<borders count="1"><border/></borders>` +
	`<cellStyleXfs count="1"><xf/></cellStyleXfs>` +
	`<cellXfs count="1"><xf xfId="0"/></cellXfs></styleSheet>`

func sharedStrings(shared []string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	b.WriteString(fmt.Sprintf(`<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" count="%d" uniqueCount="%d">`, len(shared), len(shared)))
	for _, s := range shared {
		b.WriteString(`<si><t xml:space="preserve">` + escape(s) + `</t></si>`)
	}
	b.WriteString(`</sst>`)
	return b.String()
}

func sheetXML(sh Sheet, sharedIndex map[string]int) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	b.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	b.WriteString(`<sheetData>`)
	for r, row := range sh.Rows {
		b.WriteString(fmt.Sprintf(`<row r="%d">`, r+1))
		for c, cell := range row {
			ref := fmt.Sprintf("%s%d", colName(c+1), r+1)
			switch {
			case cell.Shared:
				b.WriteString(fmt.Sprintf(`<c r="%s" t="s"><v>%d</v></c>`, ref, sharedIndex[cell.Text]))
			case cell.Number:
				b.WriteString(fmt.Sprintf(`<c r="%s"><v>%s</v></c>`, ref, escape(cell.Text)))
			default:
				b.WriteString(fmt.Sprintf(`<c r="%s" t="inlineStr"><is><t xml:space="preserve">%s</t></is></c>`, ref, escape(cell.Text)))
			}
		}
		b.WriteString(`</row>`)
	}
	b.WriteString(`</sheetData></worksheet>`)
	return b.String()
}

// colName 列号 → 列字母（1 → A，27 → AA）。
func colName(n int) string {
	name := ""
	for n > 0 {
		n--
		name = string(rune('A'+n%26)) + name
		n /= 26
	}
	return name
}

// escape XML 文本转义。
func escape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}
