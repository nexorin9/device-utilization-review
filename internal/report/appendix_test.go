package report

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/dispatch"
	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/verdict"
)

// appendixRow 造一条清单行（附页的输入）。
func appendixRow(asset, device, verdictCode string, writeState string) Row {
	r := Row{
		Period:              "2025-06",
		DeviceCode:          device,
		AssetNo:             asset,
		Name:                "数字化X线机",
		Model:               "DR-9000",
		DeptCode:            "1001",
		DeptName:            "放射科",
		Metric:              "usage_count",
		Verdict:             verdictCode,
		VerdictLabel:        VerdictLabel(verdictCode),
		Reason:              "",
		RecentAvg:           0.2,
		BaselineValue:       5,
		Threshold:           0.3,
		BaselineAlgorithm:   verdict.BaselineSelfPrevWindow,
		WindowStart:         "2025-06-01",
		WindowEnd:           "2025-06-30",
		BaselineWindowStart: "2025-05-02",
		BaselineWindowEnd:   "2025-05-31",
		BasisRule:           "R5-idle",
		BasisClauseID:       "R5",
		BasisSource:         "规则集",
		BasisCitation:       "《设备使用情况与闲置设备清单口径》R5",
		EvidenceCount:       8,
		EvidenceRefs:        []string{"vendor_usage.csv:60", "vendor_usage.csv:61"},
		RuleSetID:           "idle-utilization",
		RuleSetVersion:      "v2025-06",
		BaselineVersion:     "baseline-v1",
		Completeness:        "complete",
	}
	if writeState != "" {
		r.WriteState = writeState
		r.Disposition = DispositionOf(writeState)
	}
	return r
}

// appendixFact 造一条事实行（附页要摊开的原始流水）。
func appendixFact(asset, source string, line int, ts string, value float64, raw string) ingest.FactRow {
	t, err := time.Parse("2006-01-02 15:04", ts)
	if err != nil {
		panic(err)
	}
	return ingest.FactRow{
		EntityKey: asset,
		Metric:    "usage_count",
		TS:        t.UTC(),
		Value:     value,
		Source:    source,
		RowRef: ingest.RowRef{
			Source:  source,
			Line:    line,
			RawLine: raw,
		},
		Dims: map[string]string{"vendor": "厂商甲", "kind": "检查"},
	}
}

// TestAppendixOnlyContainsHits 只有命中进附页：未闲置、数据不全进清单但不进附页。
//
// 附页是结论的证据，不是全部数据的转储 —— 把「这台设备还在正常用」的
// 流水也塞进附页，评审会上就得分不清哪张表是问题设备。
func TestAppendixOnlyContainsHits(t *testing.T) {
	rows := []Row{
		appendixRow("ZC-2022-0308", "MD-0032", verdict.VerdictIdle, ""),
		appendixRow("ZC-2022-0350", "MD-0038", verdict.VerdictNotIdle, ""),
		appendixRow("ZC-2023-0433", "MD-0039", verdict.VerdictInsufficientData, ""),
	}
	facts := []ingest.FactRow{
		appendixFact("ZC-2022-0308", "vendor_usage.csv", 60, "2025-06-05 09:00", 1, "ZC-2022-0308,2025-06-05 09:00:00,usage_count,1"),
		appendixFact("ZC-2022-0350", "vendor_usage.csv", 180, "2025-06-05 09:00", 3, "ZC-2022-0350,2025-06-05 09:00:00,usage_count,3"),
	}
	ap := BuildAppendix(rows, facts, AppendixOptions{})
	if len(ap.Hits) != 1 {
		t.Fatalf("附页应只有 1 段命中，实际 %d 段", len(ap.Hits))
	}
	if ap.Hits[0].AssetNo != "ZC-2022-0308" {
		t.Fatalf("附页里的命中设备不对: %s", ap.Hits[0].AssetNo)
	}
	if ap.SkippedNotHit != 2 {
		t.Fatalf("非命中应记 2 行，实际 %d 行", ap.SkippedNotHit)
	}
}

// TestDismissedHitNotInAppendix 被驳回的项不进附页。
//
// 结论已经作废，再附上它的证据会让人误以为仍待核对。
func TestDismissedHitNotInAppendix(t *testing.T) {
	rows := []Row{
		appendixRow("ZC-2022-0308", "MD-0032", verdict.VerdictIdle, dispatch.WriteStateDismissed),
		appendixRow("ZC-2022-0350", "MD-0038", verdict.VerdictIdle, dispatch.WriteStateConfirmed),
	}
	facts := []ingest.FactRow{
		appendixFact("ZC-2022-0308", "vendor_usage.csv", 60, "2025-06-05 09:00", 1, "a"),
		appendixFact("ZC-2022-0350", "vendor_usage.csv", 180, "2025-06-05 09:00", 1, "b"),
	}
	ap := BuildAppendix(rows, facts, AppendixOptions{})
	if len(ap.Hits) != 1 {
		t.Fatalf("附页应只剩 1 段，实际 %d 段", len(ap.Hits))
	}
	if ap.Hits[0].AssetNo != "ZC-2022-0350" {
		t.Fatalf("附页里留的不是已确认那条: %s", ap.Hits[0].AssetNo)
	}
	if ap.SkippedDismissed != 1 {
		t.Fatalf("被驳回应记 1 条，实际 %d 条", ap.SkippedDismissed)
	}
}

// TestAppendixRowCarriesOriginalLine 附页每行带原始行号、原始文本、来源文件与归一后的维度。
func TestAppendixRowCarriesOriginalLine(t *testing.T) {
	rows := []Row{appendixRow("ZC-2022-0308", "MD-0032", verdict.VerdictIdle, "")}
	raw := "ZC-2022-0308,2025-06-05 09:00:00,usage_count,1,数字化X线机"
	facts := []ingest.FactRow{
		appendixFact("ZC-2022-0308", "vendor_usage.csv", 60, "2025-06-05 09:00", 1, raw),
	}
	ap := BuildAppendix(rows, facts, AppendixOptions{})
	if len(ap.Hits) != 1 || len(ap.Hits[0].Rows) != 1 {
		t.Fatalf("附页应有 1 段 1 行，实际 %d 段 %d 行", len(ap.Hits), len(ap.Hits[0].Rows))
	}
	r := ap.Hits[0].Rows[0]
	if r.Source != "vendor_usage.csv" {
		t.Errorf("来源文件不对: %q", r.Source)
	}
	if r.Line != 60 {
		t.Errorf("原始行号不对: %d", r.Line)
	}
	if r.RawLine != raw {
		t.Errorf("原始行文本被改写了: %q", r.RawLine)
	}
	if !strings.Contains(r.Dims, "vendor=厂商甲") {
		t.Errorf("归一后的维度不对: %q", r.Dims)
	}
	if r.Seq != 1 {
		t.Errorf("段内序号不对: %d", r.Seq)
	}
}

// TestAppendixWindowsAreLabelled 近期窗口与基线窗口分别标出来。
func TestAppendixWindowsAreLabelled(t *testing.T) {
	rows := []Row{appendixRow("ZC-2022-0308", "MD-0032", verdict.VerdictIdle, "")}
	facts := []ingest.FactRow{
		appendixFact("ZC-2022-0308", "vendor_usage.csv", 60, "2025-06-05 09:00", 1, "近期"),
		appendixFact("ZC-2022-0308", "vendor_usage.csv", 61, "2025-05-10 09:00", 2, "基线"),
		appendixFact("ZC-2022-0308", "vendor_usage.csv", 62, "2025-04-01 09:00", 3, "窗口外"),
	}
	ap := BuildAppendix(rows, facts, AppendixOptions{})
	got := map[string]string{}
	for _, r := range ap.Hits[0].Rows {
		got[r.RawLine] = r.Window
	}
	if got["近期"] != AppendixWindowRecent {
		t.Errorf("近期行窗口标签不对: %q", got["近期"])
	}
	if got["基线"] != AppendixWindowBaseline {
		t.Errorf("基线行窗口标签不对: %q", got["基线"])
	}
	if _, ok := got["窗口外"]; ok {
		t.Error("窗口外的流水不该进附页")
	}
}

// TestAppendixDoesNotLeakOtherDevices 别的设备的流水不进这一段。
func TestAppendixDoesNotLeakOtherDevices(t *testing.T) {
	rows := []Row{appendixRow("ZC-2022-0308", "MD-0032", verdict.VerdictIdle, "")}
	facts := []ingest.FactRow{
		appendixFact("ZC-2022-0308", "vendor_usage.csv", 60, "2025-06-05 09:00", 1, "本机"),
		appendixFact("ZC-2022-0350", "vendor_usage.csv", 61, "2025-06-05 09:00", 9, "别机"),
	}
	ap := BuildAppendix(rows, facts, AppendixOptions{})
	for _, r := range ap.Hits[0].Rows {
		if r.RawLine == "别机" {
			t.Fatal("别的设备的流水串进了附页")
		}
	}
	if len(ap.Hits[0].Rows) != 1 {
		t.Fatalf("本段应只有 1 行，实际 %d 行", len(ap.Hits[0].Rows))
	}
}

// TestAppendixRowsAreTimeOrdered 附页行按事实时间排（读下来是一条时间线）。
func TestAppendixRowsAreTimeOrdered(t *testing.T) {
	rows := []Row{appendixRow("ZC-2022-0308", "MD-0032", verdict.VerdictIdle, "")}
	facts := []ingest.FactRow{
		appendixFact("ZC-2022-0308", "vendor_usage.csv", 63, "2025-06-20 09:00", 1, "第三"),
		appendixFact("ZC-2022-0308", "vendor_usage.csv", 61, "2025-06-01 09:00", 1, "第一"),
		appendixFact("ZC-2022-0308", "vendor_usage.csv", 62, "2025-06-10 09:00", 1, "第二"),
	}
	ap := BuildAppendix(rows, facts, AppendixOptions{})
	got := []string{}
	for _, r := range ap.Hits[0].Rows {
		got = append(got, r.RawLine)
	}
	want := []string{"第一", "第二", "第三"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("附页行顺序不对: %v", got)
	}
}

// TestAppendixHitIDIsNaturalKey 命中 id 是自然键（与派单幂等键的四个输入一致）。
func TestAppendixHitIDIsNaturalKey(t *testing.T) {
	rows := []Row{appendixRow("ZC-2022-0308", "MD-0032", verdict.VerdictIdle, "")}
	ap := BuildAppendix(rows, nil, AppendixOptions{})
	want := "ZC-2022-0308|MD-0032|R5-idle|2025-06-01|2025-06-30"
	if ap.Hits[0].HitID != want {
		t.Fatalf("命中 id 不对: %q", ap.Hits[0].HitID)
	}
}

// TestAppendixListRowPointsBackToList 附页每段都带清单行号，能点回清单。
func TestAppendixListRowPointsBackToList(t *testing.T) {
	rows := []Row{
		appendixRow("ZC-2021-0001", "MD-0001", verdict.VerdictNotIdle, ""),
		appendixRow("ZC-2022-0308", "MD-0032", verdict.VerdictIdle, ""),
		appendixRow("ZC-2022-0350", "MD-0038", verdict.VerdictIdle, ""),
	}
	ap := BuildAppendix(rows, nil, AppendixOptions{})
	if len(ap.Hits) != 2 {
		t.Fatalf("应有 2 段命中，实际 %d 段", len(ap.Hits))
	}
	if ap.Hits[0].ListRow != 2 {
		t.Errorf("第一段命中的清单行号应为 2，实际 %d", ap.Hits[0].ListRow)
	}
	if ap.Hits[1].ListRow != 3 {
		t.Errorf("第二段命中的清单行号应为 3，实际 %d", ap.Hits[1].ListRow)
	}
}

// TestAppendixEncodingsAreAnnotated 附页标注原始编码（混编文件要看得出来）。
func TestAppendixEncodingsAreAnnotated(t *testing.T) {
	rows := []Row{appendixRow("ZC-2022-0308", "MD-0032", verdict.VerdictIdle, "")}
	facts := []ingest.FactRow{
		appendixFact("ZC-2022-0308", "vendor_usage.csv", 60, "2025-06-05 09:00", 1, "甲"),
		appendixFact("ZC-2022-0308", "vendor_usage_b.csv", 61, "2025-06-05 09:00", 1, "乙"),
	}
	ap := BuildAppendix(rows, facts, AppendixOptions{
		SourceEncoding: map[string]string{
			"vendor_usage.csv":   "utf-8+gb18030",
			"vendor_usage_b.csv": "utf-8",
		},
	})
	if len(ap.Hits[0].Encodings) != 2 {
		t.Fatalf("应标出 2 种原始编码，实际 %d 种: %v", len(ap.Hits[0].Encodings), ap.Hits[0].Encodings)
	}
	for _, r := range ap.Hits[0].Rows {
		if r.Encoding == "" {
			t.Errorf("第 %d 行没标原始编码", r.Line)
		}
	}
}

// TestMaxRowsPerHitCapsAndReports 每段行数上限生效，超出的条数要报出来。
func TestMaxRowsPerHitCapsAndReports(t *testing.T) {
	rows := []Row{appendixRow("ZC-2022-0308", "MD-0032", verdict.VerdictIdle, "")}
	facts := []ingest.FactRow{}
	for i := 1; i <= 20; i++ {
		facts = append(facts, appendixFact("ZC-2022-0308", "vendor_usage.csv", i,
			"2025-06-"+pad2(i)+" 09:00", 1, "行"))
	}
	ap := BuildAppendix(rows, facts, AppendixOptions{MaxRowsPerHit: 5})
	if len(ap.Hits[0].Rows) != 5 {
		t.Fatalf("应只展开 5 行，实际 %d 行", len(ap.Hits[0].Rows))
	}
	if ap.Hits[0].RowsOmitted != 15 {
		t.Fatalf("未展开的行数应记 15，实际 %d", ap.Hits[0].RowsOmitted)
	}
	if ap.RowsOmitted != 15 {
		t.Fatalf("合计未展开行数应记 15，实际 %d", ap.RowsOmitted)
	}
}

// TestAppendixXLSXHasSheetPerHit 附页工作簿：一张索引表 + 每个命中一张表。
func TestAppendixXLSXHasSheetPerHit(t *testing.T) {
	rows := []Row{
		appendixRow("ZC-2022-0308", "MD-0032", verdict.VerdictIdle, ""),
		appendixRow("ZC-2022-0350", "MD-0038", verdict.VerdictIdle, ""),
	}
	facts := []ingest.FactRow{
		appendixFact("ZC-2022-0308", "vendor_usage.csv", 60, "2025-06-05 09:00", 1, "甲"),
	}
	ap := BuildAppendix(rows, facts, AppendixOptions{})
	sheets := AppendixSheets(ap)
	if len(sheets) != 3 {
		t.Fatalf("应有 3 张表（索引 + 2 段），实际 %d 张", len(sheets))
	}
	if sheets[0].Name != AppendixIndexSheet {
		t.Errorf("第一张应是索引表，实际 %q", sheets[0].Name)
	}
	if sheets[1].Name != "命中01 ZC-2022-0308" {
		t.Errorf("第二张表名不对: %q", sheets[1].Name)
	}
	if sheets[2].Name != "命中02 ZC-2022-0350" {
		t.Errorf("第三张表名不对: %q", sheets[2].Name)
	}
	// 每段表里都带命中 id 与清单行号。
	found := false
	for _, r := range sheets[1].Rows {
		for _, c := range r.Cells {
			if c.Text == "ZC-2022-0308|MD-0032|R5-idle|2025-06-01|2025-06-30" {
				found = true
			}
		}
	}
	if !found {
		t.Error("命中段里没找到命中 id")
	}
}

// TestAppendixXLSXIsDeterministic 同一份输入两次写出的附页逐字节一致。
func TestAppendixXLSXIsDeterministic(t *testing.T) {
	rows := []Row{appendixRow("ZC-2022-0308", "MD-0032", verdict.VerdictIdle, "")}
	facts := []ingest.FactRow{
		appendixFact("ZC-2022-0308", "vendor_usage.csv", 60, "2025-06-05 09:00", 1, "甲"),
		appendixFact("ZC-2022-0308", "vendor_usage.csv", 61, "2025-05-10 09:00", 2, "乙"),
	}
	ap := BuildAppendix(rows, facts, AppendixOptions{})
	dir := t.TempDir()
	a := filepath.Join(dir, "a.xlsx")
	b := filepath.Join(dir, "b.xlsx")
	if err := WriteAppendixXLSX(a, ap); err != nil {
		t.Fatalf("写附页失败: %v", err)
	}
	if err := WriteAppendixXLSX(b, ap); err != nil {
		t.Fatalf("写附页失败: %v", err)
	}
	ba, err := os.ReadFile(a)
	if err != nil {
		t.Fatalf("读附页失败: %v", err)
	}
	bb, err := os.ReadFile(b)
	if err != nil {
		t.Fatalf("读附页失败: %v", err)
	}
	if !bytes.Equal(ba, bb) {
		t.Fatal("同一份输入两次导出的附页应逐字节一致")
	}
}

// TestLargeAppendixVolumeAndTime 命中数很大时的附页体积与耗时。
//
// 一台用了一年的设备，窗口里几千行；全院一起导，附页可能有几十兆。
// 这条用例守住「规模上来之后仍然能导得出来、导得完」—— 体积与耗时都要
// 打出来，不能只在脑子里估。
func TestLargeAppendixVolumeAndTime(t *testing.T) {
	const devices = 200
	const days = 90
	rows := make([]Row, 0, devices)
	facts := make([]ingest.FactRow, 0, devices*days)
	for d := 0; d < devices; d++ {
		asset := "ZC-BIG-" + pad4(d)
		rows = append(rows, appendixRow(asset, "MD-"+pad4(d), verdict.VerdictIdle, ""))
		for day := 1; day <= days; day++ {
			facts = append(facts, appendixFact(asset, "vendor_usage.csv", d*days+day,
				"2025-06-"+pad2((day%28)+1)+" 09:00", 1, "ZC-BIG,"+pad2(day)))
		}
	}
	start := time.Now()
	ap := BuildAppendix(rows, facts, AppendixOptions{})
	built := time.Since(start)

	if len(ap.Hits) != devices {
		t.Fatalf("应有 %d 段命中，实际 %d 段", devices, len(ap.Hits))
	}
	if ap.FactsTotal != devices*days {
		t.Fatalf("应展开 %d 行原始流水，实际 %d 行", devices*days, ap.FactsTotal)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "big.xlsx")
	start = time.Now()
	if err := WriteAppendixXLSX(path, ap); err != nil {
		t.Fatalf("写大附页失败: %v", err)
	}
	elapsed := time.Since(start)
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("查附页文件失败: %v", err)
	}
	// 体积：200 段 × 90 行不该膨胀到离谱（原始行每行几十字节）。
	if st.Size() > 64*1024*1024 {
		t.Fatalf("附页体积异常: %d 字节", st.Size())
	}
	// 耗时：给一个宽松上限，只用来抓「卡死」而不是「慢一点」。
	if elapsed > 60*time.Second {
		t.Fatalf("导出大附页太慢: %s", elapsed)
	}
	t.Logf("200 段命中 × 90 行：装配 %s，导出 %s，体积 %.1f MB",
		built, elapsed, float64(st.Size())/1024/1024)
}

// pad2 两位补零。
func pad2(v int) string {
	if v < 10 {
		return "0" + string(rune('0'+v))
	}
	return string(rune('0'+v/10)) + string(rune('0'+v%10))
}

// pad4 四位补零。
func pad4(v int) string {
	s := pad2(v / 100)
	return s + pad2(v%100)
}
