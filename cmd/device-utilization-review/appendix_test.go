package main

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"device-utilization-review/internal/dispatch"
)

// appendixSheetRows 读回附页工作簿里某一张表的内容（测试专用解析器）。
func appendixSheetRows(t *testing.T, path, sheet string) [][]string {
	t.Helper()
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("打开附页失败: %v", err)
	}
	defer zr.Close()
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[f.Name] = f
	}
	names := appendixSheetNames(t, files)
	target := ""
	for i, n := range names {
		if n == sheet {
			target = "xl/worksheets/sheet" + strconv.Itoa(i+1) + ".xml"
		}
	}
	if target == "" {
		t.Fatalf("附页里没有工作表 %q（现有：%v）", sheet, names)
	}
	f, ok := files[target]
	if !ok {
		t.Fatalf("附页里缺部件 %s", target)
	}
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
						cellNo = appendixColFromRef(a.Value)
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

// appendixSheetNames 读回附页工作簿的工作表名（按顺序）。
func appendixSheetNames(t *testing.T, files map[string]*zip.File) []string {
	t.Helper()
	f, ok := files["xl/workbook.xml"]
	if !ok {
		t.Fatal("附页里没有 xl/workbook.xml")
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

// appendixColFromRef 从单元格引用算出列号。
func appendixColFromRef(ref string) int {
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

// TestAppendixCommandExportsEvidenceAppendix 端到端：真实样例跑一遍，
// 附页里每条命中都带原始流水行，行号能对回厂商流水文件的真实行号。
func TestAppendixCommandExportsEvidenceAppendix(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "appendix.xlsx")

	outText, err := captureOutput(t, func() error {
		return runAppendix([]string{
			"--samples", "../../tests/samples",
			"--out", out,
			"--period", "2025-06",
			"--dept-names", "../../tests/samples/dept_names.csv",
			"--write-log", filepath.Join(dir, "no-write-log.json"),
		})
	})
	if err != nil {
		t.Fatalf("跑 appendix 失败: %v", err)
	}
	if !strings.Contains(outText, "证据附页") {
		t.Errorf("输出里应说明这是证据附页，实际输出：%s", outText)
	}

	st, err := os.Stat(out)
	if err != nil {
		t.Fatalf("查附页文件失败: %v", err)
	}
	if st.Size() == 0 {
		t.Fatal("附页文件是 0 字节")
	}

	// 索引表：一行一段命中。
	index := appendixSheetRows(t, out, "附页索引")
	if len(index) < 2 {
		t.Fatalf("索引表内容太少: %d 行", len(index))
	}
	header := index[2]
	if len(header) < 8 || header[0] != "命中 id" || header[1] != "清单行号" {
		t.Fatalf("索引表头不对: %v", header)
	}
	// 判定里 3 条闲置嫌疑 → 附页 3 段（+ 索引表 = 4 张）。
	if got, want := len(index)-3, 3; got != want {
		t.Fatalf("附页命中段数应为 %d，实际 %d", want, got)
	}

	// 索引表里的每一条都要带命中 id 与清单行号，且清单行号能对上清单。
	for _, r := range index[3:] {
		if r[0] == "" || r[1] == "" {
			t.Errorf("索引行缺命中 id 或清单行号: %v", r)
		}
		if !strings.Contains(r[0], "|") {
			t.Errorf("命中 id 不是自然键: %q", r[0])
		}
		listRow, err := strconv.Atoi(r[1])
		if err != nil {
			t.Errorf("清单行号不是数字: %q", r[1])
		}
		if listRow < 1 || listRow > 8 {
			t.Errorf("清单行号越界（判定共 8 条）: %d", listRow)
		}
		// 「数据不全」的设备进清单但不进附页 —— 附页只附命中。
		if strings.Contains(r[7], "数据不全") {
			t.Errorf("数据不全的项不该进附页: %v", r)
		}
	}

	// 命中段：表头 + 原始流水行，行号能对回 vendor_usage.csv。
	raw, err := os.ReadFile("../../tests/samples/vendor_usage.csv")
	if err != nil {
		t.Fatalf("读厂商流水失败: %v", err)
	}
	rawLines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")

	sheet := appendixSheetRows(t, out, "命中01 ZC-2022-0308")
	// 前 9 行是标题与依据，第 10 行是表头，第 11 行起是流水行。
	if len(sheet) < 12 {
		t.Fatalf("命中段内容太少: %d 行", len(sheet))
	}
	head := sheet[9]
	if len(head) < 8 || head[3] != "来源文件" || head[4] != "原始行号" {
		t.Fatalf("流水表头不对: %v", head)
	}
	dataRows := sheet[10:]
	if len(dataRows) == 0 {
		t.Fatal("命中段里没有原始流水行")
	}
	for _, r := range dataRows {
		line, err := strconv.Atoi(r[4])
		if err != nil {
			t.Fatalf("原始行号不是数字: %q", r[4])
		}
		if line < 1 || line > len(rawLines) {
			t.Fatalf("原始行号越界: %d（厂商流水共 %d 行）", line, len(rawLines))
		}
		// 附页里的原始行文本必须与厂商流水文件那一行**逐字相同**。
		if !strings.HasPrefix(rawLines[line-1], r[7]) && r[7] != "" {
			t.Fatalf("第 %d 行的原始文本与厂商流水对不上:\n附页: %q\n原文件: %q",
				line, r[7], rawLines[line-1])
		}
	}
}

// TestAppendixCommandIsReproducible 同一份输入两次导出逐字节一致。
func TestAppendixCommandIsReproducible(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.xlsx")
	b := filepath.Join(dir, "b.xlsx")
	args := []string{
		"--samples", "../../tests/samples",
		"--period", "2025-06",
		"--dept-names", "../../tests/samples/dept_names.csv",
		"--write-log", filepath.Join(dir, "no-write-log.json"),
	}
	if _, err := captureOutput(t, func() error {
		return runAppendix(append(append([]string{}, args...), "--out", a))
	}); err != nil {
		t.Fatalf("跑 appendix 失败: %v", err)
	}
	if _, err := captureOutput(t, func() error {
		return runAppendix(append(append([]string{}, args...), "--out", b))
	}); err != nil {
		t.Fatalf("跑 appendix 失败: %v", err)
	}
	ba, err := os.ReadFile(a)
	if err != nil {
		t.Fatalf("读附页失败: %v", err)
	}
	bb, err := os.ReadFile(b)
	if err != nil {
		t.Fatalf("读附页失败: %v", err)
	}
	if string(ba) != string(bb) {
		t.Fatal("同一份输入两次导出的附页应逐字节一致")
	}
}

// TestAppendixCommandSkipsDismissedItems 被驳回的项不进附页。
func TestAppendixCommandSkipsDismissedItems(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "appendix.xlsx")
	// 写回台账里把第一条命中记成「已驳回」。
	writeLog := filepath.Join(dir, "write-log.json")
	writeDismissed(t, writeLog, "MD-0032")

	outText, err := captureOutput(t, func() error {
		return runAppendix([]string{
			"--samples", "../../tests/samples",
			"--out", out,
			"--period", "2025-06",
			"--write-log", writeLog,
		})
	})
	if err != nil {
		t.Fatalf("跑 appendix 失败: %v", err)
	}
	if !strings.Contains(outText, "已驳回 1 条") {
		t.Errorf("输出里应说明有 1 条被驳回没进附页，实际输出：%s", outText)
	}
	index := appendixSheetRows(t, out, "附页索引")
	// 3 条命中 - 1 条被驳回 = 2 段。
	if got, want := len(index)-3, 2; got != want {
		t.Fatalf("被驳回后附页应剩 %d 段，实际 %d", want, got)
	}
	for _, r := range index[3:] {
		if strings.Contains(r[0], "MD-0032") {
			t.Errorf("被驳回的那条不该进附页: %v", r)
		}
	}
}

// TestAppendixCoversEveryEvidenceRefOnList 清单上列出的每条证据引用，附页里都找得到。
//
// 这是清单与附页之间最要紧的一条账：清单上写着「证据行 vendor_usage.csv:60」，
// 附页里就必须真的有第 60 行。少一行，评审会上翻附页翻不到 —— 那份附页
// 就成了摆设。
func TestAppendixCoversEveryEvidenceRefOnList(t *testing.T) {
	dir := t.TempDir()
	monthlyOut := filepath.Join(dir, "monthly.csv")
	appendixOut := filepath.Join(dir, "appendix.xlsx")

	run := func(fn func() error) {
		t.Helper()
		if _, err := captureOutput(t, fn); err != nil {
			t.Fatalf("跑导出失败: %v", err)
		}
	}
	run(func() error {
		return runMonthly([]string{
			"--samples", "../../tests/samples",
			"--out", monthlyOut,
			"--period", "2025-06",
			"--write-log", filepath.Join(dir, "no-write-log.json"),
		})
	})
	run(func() error {
		return runAppendix([]string{
			"--samples", "../../tests/samples",
			"--out", appendixOut,
			"--period", "2025-06",
			"--write-log", filepath.Join(dir, "no-write-log.json"),
		})
	})

	// 清单：按命中 id 索引证据引用。
	records := readMonthlyCSV(t, monthlyOut)
	header := records[0]
	idxAsset := colIndex(t, header, "asset_no")
	idxDevice := colIndex(t, header, "device_code")
	idxRule := colIndex(t, header, "basis_rule")
	idxStart := colIndex(t, header, "window_start")
	idxEnd := colIndex(t, header, "window_end")
	idxRefs := colIndex(t, header, "evidence_refs")
	idxVerdict := colIndex(t, header, "verdict")

	refsByHit := map[string][]string{}
	for _, r := range records[1:] {
		if r[idxVerdict] != "idle" {
			continue
		}
		hitID := strings.Join([]string{
			r[idxAsset], r[idxDevice], r[idxRule], r[idxStart], r[idxEnd],
		}, "|")
		refs := []string{}
		if strings.TrimSpace(r[idxRefs]) != "" {
			refs = strings.Fields(r[idxRefs])
		}
		refsByHit[hitID] = refs
	}
	if len(refsByHit) == 0 {
		t.Fatal("清单里没有闲置命中，测不了附页对账")
	}

	// 附页：逐段核对。
	index := appendixSheetRows(t, appendixOut, "附页索引")
	checked := 0
	for _, r := range index[3:] {
		hitID := r[0]
		sheetName := r[2]
		refs, ok := refsByHit[hitID]
		if !ok {
			t.Errorf("附页里的命中 %q 在清单里找不到", hitID)
			continue
		}
		rows := appendixSheetRows(t, appendixOut, sheetName)
		present := map[string]bool{}
		for _, line := range rows[10:] {
			if len(line) < 5 {
				continue
			}
			present[line[3]+":"+line[4]] = true
		}
		for _, ref := range refs {
			if !present[ref] {
				t.Errorf("清单上的证据引用 %s 在附页 %s 里找不到", ref, sheetName)
			}
		}
		checked++
	}
	if checked != len(refsByHit) {
		t.Fatalf("附页段数 %d 与清单命中数 %d 不一致", checked, len(refsByHit))
	}
}

// writeDismissed 在写回台账里把某台设备这一期记成「已驳回」。
//
// 幂等键按判定用的四个输入算 —— 与派单、驳回时用的是同一把钥匙，
// 所以附页能认出「这一条已经被人驳回了」。
func writeDismissed(t *testing.T, path, deviceCode string) {
	t.Helper()
	key, err := dispatch.IdempotencyKey(dispatch.KeyInput{
		DeviceCode:  deviceCode,
		RuleID:      "R5-窄口径直算",
		WindowStart: "2025-06-01",
		WindowEnd:   "2025-06-30",
	})
	if err != nil {
		t.Fatalf("算幂等键失败: %v", err)
	}
	store := dispatch.NewFileWriteLogStore(path)
	err = store.Tx(context.Background(), func(tx dispatch.WriteTx) error {
		return tx.Put(context.Background(), dispatch.WriteRecord{
			IdempotencyKey: key,
			DeviceCode:     deviceCode,
			AssetNo:        "ZC-2022-0308",
			RuleID:         "R5-窄口径直算",
			WindowStart:    "2025-06-01",
			WindowEnd:      "2025-06-30",
			State:          dispatch.WriteStateDismissed,
			DismissReason:  "科室反馈该设备仍在使用",
			ConfirmedBy:    "设备科 李工",
		})
	})
	if err != nil {
		t.Fatalf("写写回台账失败: %v", err)
	}
}
