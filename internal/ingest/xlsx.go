package ingest

import (
	"archive/zip"
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// ReadXLSX 读取厂商投递的 roster.xlsx（设备名录），产出与 CSV 同一结构的记录。
//
// 只依赖标准库：xlsx 就是 zip + XML，按最小可用子集解析 sharedStrings 与工作表。
// 院内离线环境装第三方依赖是真实约束，能不引就不引。
//
// 解析口径与 CSV 完全一致（表头识别、缺列补空、空值与脏行分别计数），
// 因此 xlsx 与 csv 两条文件形态产出的内部结构逐字段可比。
func ReadXLSX(path string) (*CSVDocument, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, fmt.Errorf("打开 xlsx %s: %w", path, err)
	}
	defer zr.Close()

	files := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		files[f.Name] = f
	}

	shared, err := readSharedStrings(files)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 的共享字符串: %w", path, err)
	}
	sheets, err := readWorkbookSheets(files)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 的工作表清单: %w", path, err)
	}
	if len(sheets) == 0 {
		return nil, fmt.Errorf("xlsx %s 里没有工作表", path)
	}
	rels, relList, err := readWorkbookRels(files)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 的工作表关系: %w", path, err)
	}

	b := &TableBuilder{}
	used := false
	for i, sh := range sheets {
		target := rels[sh.RID]
		if target == "" && i < len(relList) {
			target = relList[i].Target
		}
		if target == "" {
			continue
		}
		name := resolveSheetPath(target)
		f, ok := files[name]
		if !ok {
			continue
		}
		rows, err := readSheetRows(f, shared)
		if err != nil {
			return nil, fmt.Errorf("读取 %s 的工作表 %s: %w", path, sh.Name, err)
		}
		if len(rows) == 0 {
			continue
		}
		for idx, fields := range rows {
			b.Add(idx+1, fields, strings.Join(fields, ","))
		}
		used = true
		break
	}
	if !used {
		return nil, fmt.Errorf("xlsx %s 里没有可读的数据行", path)
	}
	return b.Finish(path), nil
}

// resolveSheetPath 把关系里的相对路径补成 zip 内的完整路径。
func resolveSheetPath(target string) string {
	target = strings.TrimPrefix(target, "/")
	if strings.HasPrefix(target, "xl/") {
		return target
	}
	return "xl/" + target
}

// readSharedStrings 解析 xl/sharedStrings.xml。
func readSharedStrings(files map[string]*zip.File) ([]string, error) {
	f, ok := files["xl/sharedStrings.xml"]
	if !ok {
		return nil, nil
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return parseSharedStringsXML(rc)
}

func parseSharedStringsXML(r io.Reader) ([]string, error) {
	dec := xml.NewDecoder(r)
	var (
		out  []string
		cur  strings.Builder
		inSI bool
		inT  bool
	)
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				inSI = true
				cur.Reset()
			case "t":
				inT = true
			}
		case xml.CharData:
			if inSI && inT {
				cur.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inT = false
			case "si":
				out = append(out, cur.String())
				inSI = false
			}
		}
	}
	return out, nil
}

// xlsxSheet 工作表清单里的一项。
type xlsxSheet struct {
	Name string
	RID  string
}

// readWorkbookSheets 解析 xl/workbook.xml。
func readWorkbookSheets(files map[string]*zip.File) ([]xlsxSheet, error) {
	f, ok := files["xl/workbook.xml"]
	if !ok {
		return nil, fmt.Errorf("工作簿里没有 xl/workbook.xml")
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	dec := xml.NewDecoder(rc)
	var out []xlsxSheet
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "sheet" {
			continue
		}
		sh := xlsxSheet{}
		for _, a := range se.Attr {
			switch {
			case a.Name.Local == "name" && a.Name.Space == "":
				sh.Name = a.Value
			case a.Name.Local == "id" && (a.Name.Space == "" || strings.Contains(a.Name.Space, "relationships")):
				sh.RID = a.Value
			}
		}
		out = append(out, sh)
	}
	return out, nil
}

// xlsxRel 工作表关系里的一项。
type xlsxRel struct {
	ID     string
	Target string
}

// readWorkbookRels 解析 xl/_rels/workbook.xml.rels。
// 返回「关系 ID → 目标路径」与按出现顺序排好的关系列表（供缺 r:id 时按序兜底）。
func readWorkbookRels(files map[string]*zip.File) (map[string]string, []xlsxRel, error) {
	f, ok := files["xl/_rels/workbook.xml.rels"]
	if !ok {
		return nil, nil, nil
	}
	rc, err := f.Open()
	if err != nil {
		return nil, nil, err
	}
	defer rc.Close()

	dec := xml.NewDecoder(rc)
	out := map[string]string{}
	var list []xlsxRel
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "Relationship" {
			continue
		}
		var id, target string
		for _, a := range se.Attr {
			switch a.Name.Local {
			case "Id":
				id = a.Value
			case "Target":
				target = a.Value
			}
		}
		if id != "" {
			out[id] = target
			list = append(list, xlsxRel{ID: id, Target: target})
		}
	}
	return out, list, nil
}

// readSheetRows 解析一个工作表，返回每行的单元格取值。
func readSheetRows(f *zip.File, shared []string) ([][]string, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	dec := xml.NewDecoder(rc)
	var (
		rows    [][]string
		cur     []string
		cellCol int
		cellTyp string
		cellTxt strings.Builder
		inV     bool
		inT     bool
	)
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				cur = nil
			case "c":
				cellCol = 0
				cellTyp = ""
				cellTxt.Reset()
				for _, a := range t.Attr {
					switch a.Name.Local {
					case "r":
						cellCol = colFromRef(a.Value)
					case "t":
						cellTyp = a.Value
					}
				}
			case "v":
				inV = true
			case "t":
				inT = true
			}
		case xml.CharData:
			if inV || inT {
				cellTxt.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v":
				inV = false
			case "t":
				inT = false
			case "c":
				val := resolveCellValue(cellTyp, cellTxt.String(), shared)
				pos := cellCol
				if pos <= 0 {
					pos = len(cur) + 1
				}
				for len(cur) < pos-1 {
					cur = append(cur, "")
				}
				if pos-1 < len(cur) {
					cur[pos-1] = val
				} else {
					cur = append(cur, val)
				}
			case "row":
				rows = append(rows, cur)
			}
		}
	}
	return rows, nil
}

// resolveCellValue 按单元格类型解析取值。
func resolveCellValue(typ, raw string, shared []string) string {
	raw = strings.TrimSpace(raw)
	switch typ {
	case "s":
		idx, err := strconv.Atoi(raw)
		if err != nil || idx < 0 || idx >= len(shared) {
			return ""
		}
		return shared[idx]
	case "b":
		if raw == "1" {
			return "TRUE"
		}
		if raw == "0" {
			return "FALSE"
		}
		return raw
	default:
		return raw
	}
}

// colFromRef 从单元格引用（如 "B7"、"AA12"）算出列号（1 起）。
func colFromRef(ref string) int {
	n := 0
	for i := 0; i < len(ref); i++ {
		c := ref[i]
		switch {
		case c >= 'A' && c <= 'Z':
			n = n*26 + int(c-'A'+1)
		case c >= 'a' && c <= 'z':
			n = n*26 + int(c-'a'+1)
		default:
			return n
		}
	}
	return n
}
