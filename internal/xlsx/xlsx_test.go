package xlsx

import (
	"archive/zip"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// readBack 把写出来的工作簿读回来（测试专用解析器）。
//
// 不复用生产代码里的任何东西：写出与读入是两条独立路径，读得回来才说明
// 文件结构真的自洽，而不是「写和读犯的是同一个错」。
type backSheet struct {
	name string
	rows [][]string
}

// readBackWorkbook 解析工作簿，返回每张表的名称与内容。
func readBackWorkbook(t *testing.T, path string) []backSheet {
	t.Helper()
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("打开工作簿失败: %v", err)
	}
	defer zr.Close()

	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[f.Name] = f
	}

	names := readSheetNames(t, files)
	out := make([]backSheet, 0, len(names))
	for i, name := range names {
		f, ok := files["xl/worksheets/sheet"+strconv.Itoa(i+1)+".xml"]
		if !ok {
			t.Fatalf("工作簿里缺第 %d 张工作表的部件", i+1)
		}
		out = append(out, backSheet{name: name, rows: readSheetRows(t, f)})
	}
	return out
}

// readSheetNames 从工作簿清单里取工作表名（按顺序）。
func readSheetNames(t *testing.T, files map[string]*zip.File) []string {
	t.Helper()
	f, ok := files["xl/workbook.xml"]
	if !ok {
		t.Fatal("工作簿里没有 xl/workbook.xml")
	}
	rc, err := f.Open()
	if err != nil {
		t.Fatalf("打开工作簿清单失败: %v", err)
	}
	defer rc.Close()
	dec := xml.NewDecoder(rc)
	var names []string
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("解析工作簿清单失败: %v", err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "sheet" {
			continue
		}
		for _, a := range se.Attr {
			if a.Name.Local == "name" {
				names = append(names, a.Value)
			}
		}
	}
	return names
}

// readSheetRows 解析一张工作表的单元格取值。
func readSheetRows(t *testing.T, f *zip.File) [][]string {
	t.Helper()
	rc, err := f.Open()
	if err != nil {
		t.Fatalf("打开工作表失败: %v", err)
	}
	defer rc.Close()
	dec := xml.NewDecoder(rc)
	var (
		rows   [][]string
		cur    []string
		cellNo int
		text   strings.Builder
		inV    bool
		inT    bool
	)
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("解析工作表失败: %v", err)
		}
		switch el := tok.(type) {
		case xml.StartElement:
			switch el.Name.Local {
			case "row":
				cur = nil
			case "c":
				cellNo = 0
				text.Reset()
				for _, a := range el.Attr {
					if a.Name.Local == "r" {
						cellNo = colFromRef(a.Value)
					}
				}
			case "v":
				inV = true
			case "t":
				inT = true
			}
		case xml.CharData:
			if inV || inT {
				text.Write(el)
			}
		case xml.EndElement:
			switch el.Name.Local {
			case "v":
				inV = false
			case "t":
				inT = false
			case "c":
				pos := cellNo
				if pos <= 0 {
					pos = len(cur) + 1
				}
				for len(cur) < pos-1 {
					cur = append(cur, "")
				}
				if pos-1 < len(cur) {
					cur[pos-1] = text.String()
				} else {
					cur = append(cur, text.String())
				}
			case "row":
				rows = append(rows, cur)
			}
		}
	}
	return rows
}

// colFromRef 从单元格引用算出列号。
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

// TestWriteProducesExpectedParts 写出来的文件结构齐全（OPC 必需部件都在）。
func TestWriteProducesExpectedParts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.xlsx")
	err := Write(path, []Sheet{
		{Name: "附页索引", Rows: []Row{{Cells: []Cell{TextCell("命中 id")}}}},
		{Name: "命中01", Rows: []Row{{Cells: []Cell{TextCell("x")}}}},
	})
	if err != nil {
		t.Fatalf("写工作簿失败: %v", err)
	}
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("打开工作簿失败: %v", err)
	}
	defer zr.Close()
	got := map[string]bool{}
	for _, f := range zr.File {
		got[f.Name] = true
	}
	want := []string{
		"[Content_Types].xml",
		"_rels/.rels",
		"xl/workbook.xml",
		"xl/_rels/workbook.xml.rels",
		"xl/styles.xml",
		"xl/worksheets/sheet1.xml",
		"xl/worksheets/sheet2.xml",
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("工作簿里缺部件 %s", w)
		}
	}
}

// TestCellsRoundTrip 文本 / 数值 / 表头写进去再读出来，逐格相等。
func TestCellsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.xlsx")
	err := Write(path, []Sheet{{
		Name:      "表一",
		ColWidths: []float64{8, 20, 12},
		Rows: []Row{
			{Cells: []Cell{HeaderCell("命中 id"), HeaderCell("数量"), HeaderCell("备注")}},
			{Cells: []Cell{TextCell("ZC-2022-0308|VN-8821"), NumberCell(12), TextCell("正常")}},
			{Cells: []Cell{TextCell("第二行"), NumberCell(0.5), TextCell("")}},
		},
	}})
	if err != nil {
		t.Fatalf("写工作簿失败: %v", err)
	}
	sheets := readBackWorkbook(t, path)
	if len(sheets) != 1 {
		t.Fatalf("应有 1 张表，实际 %d 张", len(sheets))
	}
	if sheets[0].name != "表一" {
		t.Fatalf("工作表名不对: %q", sheets[0].name)
	}
	rows := sheets[0].rows
	if len(rows) != 3 {
		t.Fatalf("应有 3 行，实际 %d 行", len(rows))
	}
	if rows[0][0] != "命中 id" || rows[0][2] != "备注" {
		t.Fatalf("表头不对: %v", rows[0])
	}
	if rows[1][0] != "ZC-2022-0308|VN-8821" {
		t.Fatalf("文本单元格读回来不对: %q", rows[1][0])
	}
	if rows[1][1] != "12" {
		t.Fatalf("数值单元格读回来不对: %q", rows[1][1])
	}
	if rows[2][1] != "0.5" {
		t.Fatalf("小数读回来不对: %q", rows[2][1])
	}
}

// TestXMLSpecialCharsSurvive XML 特殊字符写进去再读出来仍是原样。
func TestXMLSpecialCharsSurvive(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.xlsx")
	raw := `a & b < c > d " e ' f`
	err := Write(path, []Sheet{{
		Name: "特殊字符",
		Rows: []Row{{Cells: []Cell{TextCell(raw)}}},
	}})
	if err != nil {
		t.Fatalf("写工作簿失败: %v", err)
	}
	sheets := readBackWorkbook(t, path)
	if got := sheets[0].rows[0][0]; got != raw {
		t.Fatalf("特殊字符被改写了: %q", got)
	}
}

// TestControlCharactersAreStripped 控制字符被丢掉，文件仍可解析。
//
// 厂商流水里混进 BEL、VT 这类控制字符不是稀罕事。带着它们写进 XML，
// Excel 会报「文件已损坏」。
func TestControlCharactersAreStripped(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.xlsx")
	err := Write(path, []Sheet{{
		Name: "控制字符",
		Rows: []Row{{Cells: []Cell{TextCell("正常\x00\x07\x1f文本")}}},
	}})
	if err != nil {
		t.Fatalf("写工作簿失败: %v", err)
	}
	sheets := readBackWorkbook(t, path)
	got := sheets[0].rows[0][0]
	if strings.ContainsAny(got, "\x00\x07\x1f") {
		t.Fatalf("控制字符没被去掉: %q", got)
	}
	if got != "正常文本" {
		t.Fatalf("去掉控制字符后文本不对: %q", got)
	}
}

// TestInvalidUTF8IsDropped 非法 UTF-8 字节序列被丢掉，文件仍可解析。
func TestInvalidUTF8IsDropped(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.xlsx")
	err := Write(path, []Sheet{{
		Name: "坏字节",
		Rows: []Row{{Cells: []Cell{TextCell("好\xff\xfe头")}}},
	}})
	if err != nil {
		t.Fatalf("写工作簿失败: %v", err)
	}
	sheets := readBackWorkbook(t, path)
	got := sheets[0].rows[0][0]
	if strings.ContainsRune(got, 0xFFFD) {
		t.Fatalf("非法字节没被处理: %q", got)
	}
}

// TestSheetNamesAreValidated 工作表名非法时**报错**，不静默改名。
func TestSheetNamesAreValidated(t *testing.T) {
	dir := t.TempDir()
	long := strings.Repeat("长", MaxSheetNameRunes+1)
	cases := []struct {
		name  string
		sheet string
	}{
		{"空名", ""},
		{"超长", long},
		{"含斜杠", "命中/01"},
		{"含冒号", "命中:01"},
		{"含问号", "命中?01"},
		{"含星号", "命中*01"},
		{"含方括号", "命中[01]"},
	}
	for _, c := range cases {
		path := filepath.Join(dir, "bad.xlsx")
		err := Write(path, []Sheet{{Name: c.sheet}})
		if err == nil {
			t.Errorf("%s 的工作表名应被拒绝", c.name)
		}
	}
	// 重复名也要拒绝。
	path := filepath.Join(dir, "dup.xlsx")
	err := Write(path, []Sheet{{Name: "同名"}, {Name: "同名"}})
	if err == nil {
		t.Error("重复的工作表名应被拒绝")
	}
}

// TestNoSheetsRejected 没有工作表时报错（空工作簿 Excel 打不开）。
func TestNoSheetsRejected(t *testing.T) {
	dir := t.TempDir()
	err := Write(filepath.Join(dir, "empty.xlsx"), nil)
	if err == nil {
		t.Error("没有工作表时应报错")
	}
}

// TestColumnName 列号转列名（超过 Z 的进位不能算错）。
func TestColumnName(t *testing.T) {
	cases := map[int]string{1: "A", 26: "Z", 27: "AA", 28: "AB", 52: "AZ", 53: "BA", 702: "ZZ", 703: "AAA"}
	for in, want := range cases {
		if got := colName(in); got != want {
			t.Errorf("colName(%d) = %q，应为 %q", in, got, want)
		}
	}
}

// TestOutputFileIsNotEmpty 写出来的文件不是 0 字节（能被 Excel 打开的前提）。
func TestOutputFileIsNotEmpty(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.xlsx")
	if err := Write(path, []Sheet{{Name: "表", Rows: []Row{{Cells: []Cell{TextCell("x")}}}}}); err != nil {
		t.Fatalf("写工作簿失败: %v", err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("查文件失败: %v", err)
	}
	if st.Size() == 0 {
		t.Fatal("写出来的文件是 0 字节")
	}
}
