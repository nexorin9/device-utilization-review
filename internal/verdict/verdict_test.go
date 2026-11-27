package verdict

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/ingest"
)

// fact 造一条事实行。
func fact(asset string, day string, value float64, line int) ingest.FactRow {
	ts, err := time.Parse("2006-01-02", day)
	if err != nil {
		panic(err)
	}
	return ingest.FactRow{
		EntityKey: asset,
		Metric:    "usage_count",
		TS:        ts,
		Value:     value,
		Source:    "vendor_usage.csv",
		RowRef:    ingest.RowRef{Source: "vendor_usage.csv", Line: line},
	}
}

// days 生成 [from, to] 区间内每天一行事实。
func days(asset, from, to string, value float64, startLine int) []ingest.FactRow {
	var out []ingest.FactRow
	t, _ := time.Parse("2006-01-02", from)
	end, _ := time.Parse("2006-01-02", to)
	line := startLine
	for !t.After(end) {
		out = append(out, fact(asset, t.Format("2006-01-02"), value, line))
		line++
		t = t.AddDate(0, 0, 1)
	}
	return out
}

func baseOptions() Options {
	o := DefaultOptions()
	o.WindowDays = 10
	o.MinCoverageDays = 8
	o.EvalTime = time.Date(2025, 6, 30, 0, 0, 0, 0, time.UTC)
	return o
}

// TestIdleVerdict 近期用量塌到基线 30% 以下 → 闲置嫌疑，并带证据行。
func TestIdleVerdict(t *testing.T) {
	facts := append(days("ZC-1", "2025-06-11", "2025-06-20", 10, 1),
		days("ZC-1", "2025-06-21", "2025-06-30", 1, 100)...)
	vs := Evaluate(facts, baseOptions())
	if len(vs) != 1 {
		t.Fatalf("判定条数 = %d, 期望 1", len(vs))
	}
	v := vs[0]
	if v.Verdict != VerdictIdle {
		t.Fatalf("结论 = %q, 期望 %q", v.Verdict, VerdictIdle)
	}
	if v.BaselineValue != 10 || v.RecentAvg != 1 {
		t.Errorf("基线 %.2f / 近期 %.2f, 期望 10 / 1", v.BaselineValue, v.RecentAvg)
	}
	if len(v.EvidenceRowRefs) == 0 {
		t.Fatal("闲置判定必须带证据行引用")
	}
	if v.Window.Start != "2025-06-21" || v.Window.End != "2025-06-30" {
		t.Errorf("窗口 = %s ~ %s", v.Window.Start, v.Window.End)
	}
	if v.Window.BaselineStart != "2025-06-11" || v.Window.BaselineEnd != "2025-06-20" {
		t.Errorf("基线窗口 = %s ~ %s", v.Window.BaselineStart, v.Window.BaselineEnd)
	}
}

// TestNotIdleVerdict 近期用量与基线持平 → 不出闲置结论。
func TestNotIdleVerdict(t *testing.T) {
	facts := append(days("ZC-1", "2025-06-11", "2025-06-20", 5, 1),
		days("ZC-1", "2025-06-21", "2025-06-30", 5, 100)...)
	vs := Evaluate(facts, baseOptions())
	if len(vs) != 1 || vs[0].Verdict != VerdictNotIdle {
		t.Fatalf("判定 = %+v, 期望 not_idle", vs)
	}
}

// TestInsufficientDataOnGap 采集缺口 → 只出数据不全，不出闲置结论。
func TestInsufficientDataOnGap(t *testing.T) {
	// 近期只有 3 天流水（其余停采），但基线满期
	facts := append(days("ZC-1", "2025-06-11", "2025-06-20", 10, 1),
		days("ZC-1", "2025-06-28", "2025-06-30", 0, 100)...)
	vs := Evaluate(facts, baseOptions())
	if len(vs) != 1 {
		t.Fatalf("判定条数 = %d, 期望 1", len(vs))
	}
	if vs[0].Verdict != VerdictInsufficientData {
		t.Fatalf("结论 = %q, 期望 %q", vs[0].Verdict, VerdictInsufficientData)
	}
	if vs[0].Reason == "" {
		t.Error("数据不全必须给出具体原因")
	}
}

// TestNoFactsNoVerdict 完全没有流水的设备不产生判定（连数据不全都不算）。
func TestNoFactsNoVerdict(t *testing.T) {
	if vs := Evaluate(nil, baseOptions()); len(vs) != 0 {
		t.Fatalf("判定条数 = %d, 期望 0", len(vs))
	}
}

// TestEvidencePointsBack 证据行引用能逐条对回原始文件的行号。
func TestEvidencePointsBack(t *testing.T) {
	facts := append(days("ZC-1", "2025-06-11", "2025-06-20", 10, 1),
		days("ZC-1", "2025-06-21", "2025-06-30", 1, 100)...)
	vs := Evaluate(facts, baseOptions())
	seen := map[int]bool{}
	for _, ref := range vs[0].EvidenceRowRefs {
		idx := strings.LastIndex(ref, ":")
		if idx < 0 {
			t.Fatalf("证据引用 %q 缺少行号", ref)
		}
		line, err := strconv.Atoi(ref[idx+1:])
		if err != nil {
			t.Fatalf("证据引用 %q 行号解析失败: %v", ref, err)
		}
		if seen[line] {
			t.Errorf("证据行重复: %d", line)
		}
		seen[line] = true
	}
	if len(seen) == 0 {
		t.Fatal("没有证据行")
	}
}

// TestWriteCSVDeterministic 同一份输入两次导出逐字节一致。
func TestWriteCSVDeterministic(t *testing.T) {
	facts := append(days("ZC-1", "2025-06-11", "2025-06-20", 10, 1),
		days("ZC-2", "2025-06-21", "2025-06-30", 1, 100)...)
	vs := Evaluate(facts, baseOptions())
	dir := t.TempDir()
	a := filepath.Join(dir, "a.csv")
	b := filepath.Join(dir, "b.csv")
	if err := WriteCSV(a, vs); err != nil {
		t.Fatal(err)
	}
	if err := WriteCSV(b, vs); err != nil {
		t.Fatal(err)
	}
	ca, _ := os.ReadFile(a)
	cb, _ := os.ReadFile(b)
	if string(ca) != string(cb) {
		t.Fatal("两次导出内容不一致")
	}
	if len(ca) == 0 {
		t.Fatal("导出文件为空")
	}
}
