package verdict

import (
	"bufio"
	"encoding/csv"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/ingest"
)

// 证据链的测试。
//
// 守的是三件事：证据行指回得到原始文件、时间序成立、重复与截断都如实标出来。

// sampleVendorFile 样例厂商流水（脱敏，真实形态）。
const sampleVendorFile = "../../tests/samples/vendor_usage.csv"

// TestEvidenceChainSortedByTime 证据链按事实时间排序。
func TestEvidenceChainSortedByTime(t *testing.T) {
	facts := []ingest.FactRow{
		fact("ZC-1", "2025-06-21", 1, 100),
		fact("ZC-1", "2025-06-25", 1, 101),
		fact("ZC-1", "2025-06-23", 1, 102),
	}
	chain := BuildEvidence(facts, nil, 8)
	if len(chain.Items) != 3 {
		t.Fatalf("证据条数 = %d, 期望 3", len(chain.Items))
	}
	for i := 1; i < len(chain.Items); i++ {
		if chain.Items[i].TS < chain.Items[i-1].TS {
			t.Fatalf("证据链未按时间排序: %d 的时间早于 %d",
				chain.Items[i].TS, chain.Items[i-1].TS)
		}
	}
}

// TestEvidenceDeduplicatesSameFact 同一事实重复投递只列一次，合并数如实报出。
//
// 去重键与事实库幂等键一致（实体键 + 指标 + 事实时间 + 来源）：同一份
// 投递重复导入时那几行会被合并。合并掉的条数要报出来 —— 看着凭空少了
// 几行，复核的人不放心。
func TestEvidenceDeduplicatesSameFact(t *testing.T) {
	dup := fact("ZC-1", "2025-06-21", 1, 100)
	again := fact("ZC-1", "2025-06-21", 1, 205) // 同一事实, 另一行（重复投递）
	chain := BuildEvidence([]ingest.FactRow{dup, again}, nil, 8)
	if len(chain.Items) != 1 {
		t.Fatalf("重复事实应合并成 1 条, 实际 %d 条", len(chain.Items))
	}
	if chain.Deduped != 1 {
		t.Errorf("合并掉的条数 = %d, 期望 1", chain.Deduped)
	}
	if chain.Candidates != 2 {
		t.Errorf("候选条数 = %d, 期望 2（去重前）", chain.Candidates)
	}
	if chain.Items[0].Line != 100 {
		t.Errorf("保留的行 = %d, 期望先出现的那行 100", chain.Items[0].Line)
	}
}

// TestEvidenceTruncationMarked 证据条数有上限，超出部分标注已截断。
func TestEvidenceTruncationMarked(t *testing.T) {
	var facts []ingest.FactRow
	for i := 0; i < 20; i++ {
		facts = append(facts, fact("ZC-1", "2025-06-"+pad2(i+1), 1, 100+i))
	}
	chain := BuildEvidence(facts, nil, 8)
	if len(chain.Items) > 8 {
		t.Fatalf("证据条数 = %d, 超出上限 8", len(chain.Items))
	}
	if chain.Truncated == 0 {
		t.Error("超限的证据行应标注截断数")
	}
	if chain.Truncated != 20-len(chain.Items) {
		t.Errorf("截断数 = %d, 期望 %d（候选 20 − 列出 %d）",
			chain.Truncated, 20-len(chain.Items), len(chain.Items))
	}
}

// TestEvidenceKeepsBothWindows 近期窗口与基线窗口都要在证据链里。
//
// 只按时间取最近的 N 行的话，基线段会被近期段整段挤掉 —— 而「跟哪一段
// 比」恰恰是设备科最会追问的一句。
func TestEvidenceKeepsBothWindows(t *testing.T) {
	recent := []ingest.FactRow{
		fact("ZC-1", "2025-06-21", 1, 100),
		fact("ZC-1", "2025-06-25", 1, 101),
	}
	baseline := []ingest.FactRow{
		fact("ZC-1", "2025-06-11", 10, 50),
		fact("ZC-1", "2025-06-15", 10, 51),
	}
	chain := BuildEvidence(recent, baseline, 8)
	var hasRecent, hasBaseline bool
	for _, it := range chain.Items {
		switch it.Window {
		case WindowRecent:
			hasRecent = true
		case WindowBaseline:
			hasBaseline = true
		}
	}
	if !hasRecent || !hasBaseline {
		t.Errorf("证据链应同时含近期窗口与基线窗口, 实际 recent=%v baseline=%v", hasRecent, hasBaseline)
	}
}

// TestEvidencePointsBackToOriginalFile 证据行逐条对回原始文件的真实行。
//
// 这一条是 M6 的核心承诺：每条判定都能指回原始流水行。用真实样例文件
// 跑 —— 引用里的行号必须落在文件里、且那一行确实是这台设备的数据。
func TestEvidencePointsBackToOriginalFile(t *testing.T) {
	lines := readVendorLines(t)
	facts := factsOfVendor(t, lines, "VN-8821")

	opts := baseOptions()
	opts.EvalTime = time.Date(2025, 6, 30, 0, 0, 0, 0, time.UTC)
	vs := Evaluate(facts, opts)
	if len(vs) != 1 {
		t.Fatalf("判定条数 = %d, 期望 1", len(vs))
	}
	v := vs[0]
	if len(v.EvidenceRowRefs) == 0 {
		t.Fatal("判定必须带证据行引用")
	}
	for _, ref := range v.EvidenceRowRefs {
		src, line, ok := splitRef(ref)
		if !ok {
			t.Fatalf("证据引用 %q 格式不对", ref)
		}
		if src != "vendor_usage.csv" {
			t.Fatalf("证据引用来源 = %q, 期望 vendor_usage.csv", src)
		}
		if line < 1 || line > len(lines) {
			t.Fatalf("证据行号 %d 超出原文件行数 %d", line, len(lines))
		}
		if !strings.HasPrefix(lines[line-1], "VN-8821,") {
			t.Errorf("第 %d 行不是 VN-8821 的数据: %s", line, lines[line-1])
		}
	}
	// 证据行必须覆盖两段窗口, 且不多于上限。
	if len(v.Evidence) > opts.MaxEvidence {
		t.Errorf("证据条数 %d 超出上限 %d", len(v.Evidence), opts.MaxEvidence)
	}
	var hasRecent, hasBaseline bool
	for _, it := range v.Evidence {
		switch it.Window {
		case WindowRecent:
			hasRecent = true
		case WindowBaseline:
			hasBaseline = true
		}
	}
	if !hasRecent || !hasBaseline {
		t.Errorf("真实样例的证据链应同时含两段窗口, 实际 recent=%v baseline=%v", hasRecent, hasBaseline)
	}
}

// TestEvidenceOrderMatchesFileOrder 证据链的时间序与原始文件里的先后一致。
func TestEvidenceOrderMatchesFileOrder(t *testing.T) {
	lines := readVendorLines(t)
	facts := factsOfVendor(t, lines, "VN-8821")
	opts := baseOptions()
	opts.EvalTime = time.Date(2025, 6, 30, 0, 0, 0, 0, time.UTC)
	vs := Evaluate(facts, opts)
	if len(vs) != 1 {
		t.Fatalf("判定条数 = %d, 期望 1", len(vs))
	}
	prevLine := 0
	for _, it := range vs[0].Evidence {
		if it.Line < prevLine {
			t.Fatalf("证据链行号未随时间递增: %d 在 %d 之后", it.Line, prevLine)
		}
		prevLine = it.Line
	}
}

// TestVerdictCarriesBasisClause 判定带着依据条款：出处、原文、算子齐全。
func TestVerdictCarriesBasisClause(t *testing.T) {
	facts := append(days("ZC-1", "2025-06-11", "2025-06-20", 10, 1),
		days("ZC-1", "2025-06-21", "2025-06-30", 1, 100)...)
	vs := Evaluate(facts, baseOptions())
	if len(vs) != 1 {
		t.Fatalf("判定条数 = %d, 期望 1", len(vs))
	}
	v := vs[0]
	if v.Basis.ID != "R5" {
		t.Errorf("依据条款 = %q, 期望 R5", v.Basis.ID)
	}
	if v.Basis.Source != SourceEmpirical {
		t.Errorf("R5 的来源 = %q, 期望 %q（无官方数值定义）", v.Basis.Source, SourceEmpirical)
	}
	if v.Basis.Citation == "" || v.Basis.Operator == "" {
		t.Error("依据条款缺出处或判定算子")
	}
	if v.BasisExpr == "" {
		t.Error("判定缺表达式原文")
	}
	if !strings.Contains(v.BasisExpr, "baseline_self") {
		t.Errorf("表达式原文 = %q, 应写明跟哪一段比", v.BasisExpr)
	}
	// 置信度 = 近期窗口里有流水的天数占比。
	if v.Confidence != 1 {
		t.Errorf("置信度 = %v, 期望 1（近期 10 天全有流水）", v.Confidence)
	}
}

// TestVerdictConfidenceDropsOnGap 采集缺口期置信度明显偏低。
func TestVerdictConfidenceDropsOnGap(t *testing.T) {
	facts := append(days("ZC-1", "2025-06-11", "2025-06-20", 10, 1),
		days("ZC-1", "2025-06-28", "2025-06-30", 0, 100)...)
	vs := Evaluate(facts, baseOptions())
	if len(vs) != 1 {
		t.Fatalf("判定条数 = %d, 期望 1", len(vs))
	}
	if vs[0].Verdict != VerdictInsufficientData {
		t.Fatalf("结论 = %q, 期望 %q", vs[0].Verdict, VerdictInsufficientData)
	}
	if vs[0].Confidence != 0.3 {
		t.Errorf("置信度 = %v, 期望 0.3（近期 10 天里只有 3 天有流水）", vs[0].Confidence)
	}
}

// TestAmbiguousVerdict 歧义判定：不下结论、挂着依据、带着原始行。
func TestAmbiguousVerdict(t *testing.T) {
	refs := []ingest.RowRef{
		{Source: "vendor_usage.csv", Line: 481, RawLine: "VN-9100,2025-05-27 08:00:00,IMG-CT,4,64排螺旋CT"},
		{Source: "vendor_usage.csv", Line: 482, RawLine: "VN-9100,2025-05-28 08:00:00,IMG-CT,4,64排螺旋CT"},
	}
	opts := baseOptions()
	v := AmbiguousVerdict("VN-9100", []string{"ZC-2021-0188", "ZC-2020-0051"}, refs, opts)
	if v.Verdict != VerdictAmbiguous {
		t.Fatalf("结论 = %q, 期望 %q", v.Verdict, VerdictAmbiguous)
	}
	if v.AssetNo != "" {
		t.Errorf("歧义判定不该有权威实体键, 实际 %q", v.AssetNo)
	}
	if v.DeviceCode != "VN-9100" {
		t.Errorf("厂商编号 = %q, 期望 VN-9100", v.DeviceCode)
	}
	if !strings.Contains(v.Reason, "ZC-2021-0188") || !strings.Contains(v.Reason, "ZC-2020-0051") {
		t.Errorf("歧义原因应点名候选设备: %s", v.Reason)
	}
	if v.Basis.ID != "R3" {
		t.Errorf("依据条款 = %q, 期望 R3（设备实体以资产台账为准）", v.Basis.ID)
	}
	if len(v.EvidenceRowRefs) != 2 {
		t.Fatalf("证据行 = %d 条, 期望 2", len(v.EvidenceRowRefs))
	}
	if v.EvidenceRowRefs[0] != "vendor_usage.csv:481" {
		t.Errorf("首条证据 = %q, 期望 vendor_usage.csv:481", v.EvidenceRowRefs[0])
	}
	if v.Evidence[0].Window != WindowPending {
		t.Errorf("歧义证据窗口 = %q, 期望 %q", v.Evidence[0].Window, WindowPending)
	}
	if v.Confidence != 0 {
		t.Error("歧义判定不该有置信度数值（还没并入任何设备）")
	}
}

// TestWriteCSVIncludesBasisAndEvidence 清单里带着依据列与证据列。
func TestWriteCSVIncludesBasisAndEvidence(t *testing.T) {
	facts := append(days("ZC-1", "2025-06-11", "2025-06-20", 10, 1),
		days("ZC-1", "2025-06-21", "2025-06-30", 1, 100)...)
	vs := Evaluate(facts, baseOptions())
	dir := t.TempDir()
	path := filepath.Join(dir, "verdicts.csv")
	if err := WriteCSV(path, vs); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	recs, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) < 2 {
		t.Fatalf("清单行数 = %d, 期望 ≥2（表头 + 1 条判定）", len(recs))
	}
	header := recs[0]
	row := recs[1]
	idx := func(name string) int {
		for i, h := range header {
			if h == name {
				return i
			}
		}
		return -1
	}
	for _, col := range []string{
		"basis_rule", "basis_expr", "basis_clause_id", "basis_source",
		"basis_citation", "basis_excerpt", "basis_operator",
		"baseline_version", "window_start", "window_end", "window_days",
		"baseline_window_start", "baseline_window_end",
		"evidence_row_refs", "evidence_truncated", "confidence",
	} {
		if idx(col) < 0 {
			t.Errorf("清单缺列 %s", col)
		}
	}
	if got := row[idx("basis_clause_id")]; got != "R5" {
		t.Errorf("basis_clause_id = %q, 期望 R5", got)
	}
	if got := row[idx("basis_source")]; got != SourceEmpirical {
		t.Errorf("basis_source = %q, 期望 %q", got, SourceEmpirical)
	}
	if got := row[idx("evidence_row_refs")]; got == "" {
		t.Error("evidence_row_refs 为空")
	}
	if got := row[idx("confidence")]; got != "1.0000" {
		t.Errorf("confidence = %q, 期望 1.0000", got)
	}
}

// readVendorLines 读样例厂商流水的全部行（含表头与说明行）。
func readVendorLines(t *testing.T) []string {
	t.Helper()
	f, err := os.Open(sampleVendorFile)
	if err != nil {
		t.Fatalf("打开样例流水 %s 失败: %v", sampleVendorFile, err)
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for sc.Scan() {
		out = append(out, sc.Text())
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(out) < 10 {
		t.Fatalf("样例流水只有 %d 行, 读不出来", len(out))
	}
	return out
}

// factsOfVendor 从样例流水里取某个厂商编号的事实行（行号对得上原文件）。
func factsOfVendor(t *testing.T, lines []string, vendor string) []ingest.FactRow {
	t.Helper()
	var out []ingest.FactRow
	for i, line := range lines {
		parts := strings.Split(line, ",")
		if len(parts) < 4 || parts[0] != vendor {
			continue
		}
		ts, ok := parseSampleTime(parts[1])
		if !ok {
			continue
		}
		qty, err := strconv.ParseFloat(parts[3], 64)
		if err != nil {
			continue
		}
		out = append(out, ingest.FactRow{
			EntityKey: vendor,
			Metric:    "usage_count",
			TS:        ts,
			Value:     qty,
			Source:    "vendor_usage.csv",
			RowRef:    ingest.RowRef{Source: "vendor_usage.csv", Line: i + 1, RawLine: line},
		})
	}
	if len(out) == 0 {
		t.Fatalf("样例流水里没有 %s 的数据行", vendor)
	}
	return out
}

// parseSampleTime 解析样例里的三种时间写法（ISO / 空格 / Unix 秒）。
func parseSampleTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return time.Unix(n, 0).UTC(), true
	}
	return time.Time{}, false
}

// splitRef 拆 "文件名:行号"。
func splitRef(ref string) (string, int, bool) {
	i := strings.LastIndex(ref, ":")
	if i < 0 {
		return "", 0, false
	}
	n, err := strconv.Atoi(ref[i+1:])
	if err != nil {
		return "", 0, false
	}
	return ref[:i], n, true
}

// pad2 两位数补零（造日期用）。
func pad2(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}
