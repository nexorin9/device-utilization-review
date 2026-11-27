package deviceql_test

import (
	"math"
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/rules/deviceql"
)

// 求值器的单测。
//
// 这一层守的是三件事：
//
//  1. 每个窗口函数算出来的数是对的（单位与边界口径）；
//  2. 没采到数据时是「数据不足」，不是 0；
//  3. 逻辑算子会短路，依据不会丢。

// fact 造一条事实行。
func fact(device, metric, day string, value float64, line int) ingest.FactRow {
	ts, err := time.Parse("2006-01-02", day)
	if err != nil {
		panic(err)
	}
	return ingest.FactRow{
		EntityKey: device,
		Metric:    metric,
		TS:        ts.UTC(),
		Value:     value,
		Source:    "vendor_usage.csv",
		RowRef:    ingest.RowRef{Source: "vendor_usage.csv", Line: line, RawLine: "raw"},
	}
}

// evalAt 在指定时点求值一条表达式。
func evalAt(t *testing.T, expr string, facts []ingest.FactRow, opts deviceql.EvalOptions) []deviceql.Result {
	t.Helper()
	ast, err := deviceql.Parse(expr)
	if err != nil {
		t.Fatalf("解析 %q 失败: %v", expr, err)
	}
	results, err := deviceql.New(opts).EvaluateBatch(ast, facts)
	if err != nil {
		t.Fatalf("求值 %q 失败: %v", expr, err)
	}
	return results
}

// one 求值并取唯一一台设备的结果。
func one(t *testing.T, expr string, facts []ingest.FactRow, opts deviceql.EvalOptions) deviceql.Result {
	t.Helper()
	results := evalAt(t, expr, facts, opts)
	if len(results) != 1 {
		t.Fatalf("求值结果 %d 条，期望 1 条", len(results))
	}
	return results[0]
}

// pick 从一批结果里取某台设备的结果。
func pick(t *testing.T, results []deviceql.Result, entityKey string) deviceql.Result {
	t.Helper()
	for _, r := range results {
		if r.EntityKey == entityKey {
			return r
		}
	}
	t.Fatalf("结果里没有设备 %s（共 %d 条）", entityKey, len(results))
	return deviceql.Result{}
}

// standardFacts 两段窗口的样例事实：
//
//	基线窗口 2025-05-02 ~ 2025-05-31：每天 10 次（30 天全覆盖）
//	近期窗口 2025-06-01 ~ 2025-06-30：每天 2 次（30 天全覆盖）
//
// 近期日均 2 < 基线日均 10，掉到两成 —— 典型的闲置嫌疑。
func standardFacts() []ingest.FactRow {
	var out []ingest.FactRow
	line := 1
	for d := 2; d <= 31; d++ {
		out = append(out, fact("ZC-1", "usage_count", dayOf(2025, 5, d), 10, line))
		line++
	}
	for d := 1; d <= 30; d++ {
		out = append(out, fact("ZC-1", "usage_count", dayOf(2025, 6, d), 2, line))
		line++
	}
	return out
}

// dayOf 拼一个 UTC 日期。
func dayOf(y int, m time.Month, d int) string {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
}

// evalTime 评估时点：2025-06-30。
func evalTime() time.Time {
	t, _ := time.Parse("2006-01-02", "2025-06-30")
	return t.UTC()
}

// TestWindowFuncFamily 窗口函数族：每类窗口函数各一条。
func TestWindowFuncFamily(t *testing.T) {
	facts := standardFacts()
	opts := deviceql.DefaultEvalOptions()
	opts.EvalTime = evalTime()

	cases := []struct {
		name     string
		expr     string
		want     float64
		wantUnit string
	}{
		{"近 30 天日均", "avg_over_time(usage_count[30d]) > 1", 2, "次/天"},
		{"窗口内总量", "sum_over_time(usage_count[30d]) > 1", 60, "次"},
		{"单日最大用量", "max_over_time(usage_count[30d]) > 1", 2, "次/天"},
		{"单日最小用量", "min_over_time(usage_count[30d]) > 1", 2, "次/天"},
		{"样本条数", "count_over_time(usage_count[30d]) > 1", 30, "条"},
		{"缺口天数", "missing_days(usage_count[30d]) < 1", 0, "天"},
		{"连续低于阈值线的天数", "days_below(usage_count[30d], 5) > 1", 30, "天"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := one(t, tc.expr, facts, opts)
			if res.Status != deviceql.StatusHit {
				t.Fatalf("结论 = %s（%s），期望命中", res.Status, res.Reason)
			}
			if len(res.Subs) == 0 {
				t.Fatal("没有依据")
			}
			sub := res.Subs[0]
			if !sub.HasValue {
				t.Fatalf("子表达式没有算出数: %+v", sub)
			}
			if math.Abs(sub.Value-tc.want) > 1e-9 {
				t.Errorf("值 = %v，期望 %v", sub.Value, tc.want)
			}
			if sub.Unit != tc.wantUnit {
				t.Errorf("单位 = %q，期望 %q", sub.Unit, tc.wantUnit)
			}
			if sub.WindowDays != 30 {
				t.Errorf("窗口天数 = %d，期望 30", sub.WindowDays)
			}
			if sub.CoveredDays != 30 || sub.MissingDays != 0 {
				t.Errorf("覆盖 %d 天 / 缺 %d 天，期望 30 / 0", sub.CoveredDays, sub.MissingDays)
			}
		})
	}
}

// TestCompareOperators 五种比较算子各一条（这里六种，含 !=）。
func TestCompareOperators(t *testing.T) {
	facts := standardFacts()
	opts := deviceql.DefaultEvalOptions()
	opts.EvalTime = evalTime()

	cases := []struct {
		expr string
		want bool
	}{
		{"avg_over_time(usage_count[30d]) == 2", true},
		{"avg_over_time(usage_count[30d]) != 2", false},
		{"avg_over_time(usage_count[30d]) > 1", true},
		{"avg_over_time(usage_count[30d]) >= 2", true},
		{"avg_over_time(usage_count[30d]) < 3", true},
		{"avg_over_time(usage_count[30d]) <= 2", true},
	}
	for _, tc := range cases {
		t.Run(tc.expr, func(t *testing.T) {
			res := one(t, tc.expr, facts, opts)
			want := deviceql.StatusNoHit
			if tc.want {
				want = deviceql.StatusHit
			}
			if res.Status != want {
				t.Errorf("结论 = %s，期望 %s", res.Status, want)
			}
		})
	}
}

// TestLogicalShortCircuit 逻辑算子短路：不必算的一侧不进依据，跳过的记进 Skipped。
func TestLogicalShortCircuit(t *testing.T) {
	facts := standardFacts()
	opts := deviceql.DefaultEvalOptions()
	opts.EvalTime = evalTime()

	// 左边为假 → 右边不算。
	res := one(t, "avg_over_time(usage_count[30d]) > 100 and avg_over_time(usage_count[30d]) < 1", facts, opts)
	if res.Status != deviceql.StatusNoHit {
		t.Errorf("结论 = %s，期望不命中", res.Status)
	}
	if len(res.Subs) != 1 {
		t.Errorf("依据 %d 条，期望 1 条（右边被短路）", len(res.Subs))
	}
	if len(res.Skipped) != 1 {
		t.Fatalf("跳过 %d 条，期望 1 条", len(res.Skipped))
	}
	if !strings.Contains(res.Skipped[0], "avg_over_time") {
		t.Errorf("跳过的表达式 = %q", res.Skipped[0])
	}

	// 左边为真 → 右边不算。
	res = one(t, "avg_over_time(usage_count[30d]) < 100 or avg_over_time(usage_count[30d]) > 100", facts, opts)
	if res.Status != deviceql.StatusHit {
		t.Errorf("结论 = %s，期望命中", res.Status)
	}
	if len(res.Subs) != 1 {
		t.Errorf("依据 %d 条，期望 1 条（右边被短路）", len(res.Subs))
	}
	if len(res.Skipped) != 1 {
		t.Errorf("跳过 %d 条，期望 1 条", len(res.Skipped))
	}

	// 左边为假 → 整条为假，右边即使数据不足也不影响结论。
	res = one(t, "avg_over_time(usage_count[30d]) > 100 and baseline_self(usage_count[30d]) < 1", facts, opts)
	if res.Status != deviceql.StatusNoHit {
		t.Errorf("结论 = %s，期望不命中", res.Status)
	}
}

// TestKleeneThreeValuedLogic 数据不足是「不知道」，不是一个 false。
func TestKleeneThreeValuedLogic(t *testing.T) {
	// 近期窗口只有 3 天流水，门槛 25 天 → avg_over_time 未知；
	// count_over_time 是计数类函数（不受门槛约束），仍能给出确定值。
	var facts []ingest.FactRow
	for d := 28; d <= 30; d++ {
		facts = append(facts, fact("ZC-1", "usage_count", dayOf(2025, 6, d), 2, d))
	}
	opts := deviceql.DefaultEvalOptions()
	opts.EvalTime = evalTime()

	// 未知 ∧ 真 = 未知。
	res := one(t, "avg_over_time(usage_count[30d]) < 1 and count_over_time(usage_count[30d]) < 100", facts, opts)
	if res.Status != deviceql.StatusInsufficientData {
		t.Errorf("未知 ∧ 真 结论 = %s，期望数据不足", res.Status)
	}
	// 未知 ∨ 真 = 真。
	res = one(t, "avg_over_time(usage_count[30d]) < 1 or count_over_time(usage_count[30d]) < 100", facts, opts)
	if res.Status != deviceql.StatusHit {
		t.Errorf("未知 ∨ 真 结论 = %s，期望命中", res.Status)
	}
	// 未知 ∧ 假 = 假：右边已确定为假，整条判定就是假。
	res = one(t, "avg_over_time(usage_count[30d]) < 1 and count_over_time(usage_count[30d]) > 100", facts, opts)
	if res.Status != deviceql.StatusNoHit {
		t.Errorf("未知 ∧ 假 结论 = %s，期望不命中", res.Status)
	}
	// 未知 ∨ 假 = 未知。
	res = one(t, "avg_over_time(usage_count[30d]) < 1 or count_over_time(usage_count[30d]) > 100", facts, opts)
	if res.Status != deviceql.StatusInsufficientData {
		t.Errorf("未知 ∨ 假 结论 = %s，期望数据不足", res.Status)
	}
	// 取反遇到未知，仍是未知。
	res = one(t, "!(avg_over_time(usage_count[30d]) < 1)", facts, opts)
	if res.Status != deviceql.StatusInsufficientData {
		t.Errorf("!未知 结论 = %s，期望数据不足", res.Status)
	}
}

// TestInsufficientDataNotZero 没有流水时报「数据不足」，不是 0。
func TestInsufficientDataNotZero(t *testing.T) {
	opts := deviceql.DefaultEvalOptions()
	opts.EvalTime = evalTime()

	// 设备在册，但窗口内一条流水都没有（事实行落在窗口之外）。
	outside := []ingest.FactRow{fact("ZC-1", "usage_count", "2025-01-15", 7, 1)}
	res := one(t, "avg_over_time(usage_count[30d]) < baseline_self(usage_count[30d]) * 0.3", outside, opts)
	if res.Status != deviceql.StatusInsufficientData {
		t.Fatalf("结论 = %s，期望数据不足", res.Status)
	}
	if !strings.Contains(res.Reason, "采集缺口") {
		t.Errorf("原因 = %q，期望点明采集缺口", res.Reason)
	}
	// 依据里也不能出现一个 0 当作使用量。
	for _, s := range res.Subs {
		if s.Func == "avg_over_time" && s.HasValue {
			t.Errorf("avg_over_time 在无数据时给出了值 %v", s.Value)
		}
	}

	// 覆盖天数不足：报数据不足，而不是拿 3 天的均值去比基线。
	facts := []ingest.FactRow{
		fact("ZC-1", "usage_count", "2025-06-28", 2, 1),
		fact("ZC-1", "usage_count", "2025-06-29", 2, 2),
		fact("ZC-1", "usage_count", "2025-06-30", 2, 3),
	}
	res = one(t, "avg_over_time(usage_count[30d]) < baseline_self(usage_count[30d]) * 0.3", facts, opts)
	if res.Status != deviceql.StatusInsufficientData {
		t.Fatalf("结论 = %s，期望数据不足", res.Status)
	}
	if !strings.Contains(res.Reason, "3/30") {
		t.Errorf("原因 = %q，期望点明覆盖天数 3/30", res.Reason)
	}
}

// TestBaselineSelfPreviousWindow 自身同期基线取紧邻的上一段等长窗口。
func TestBaselineSelfPreviousWindow(t *testing.T) {
	facts := standardFacts()
	opts := deviceql.DefaultEvalOptions()
	opts.EvalTime = evalTime()

	res := one(t, "baseline_self(usage_count[30d]) > 1", facts, opts)
	if res.Status != deviceql.StatusHit {
		t.Fatalf("结论 = %s（%s）", res.Status, res.Reason)
	}
	sub := res.Subs[0]
	if math.Abs(sub.Value-10) > 1e-9 {
		t.Errorf("基线日均 = %v，期望 10", sub.Value)
	}
	wantStart, _ := time.Parse("2006-01-02", "2025-05-02")
	wantEnd, _ := time.Parse("2006-01-02", "2025-05-31")
	if !sub.WindowStart.Equal(wantStart) || !sub.WindowEnd.Equal(wantEnd) {
		t.Errorf("基线窗口 = %s ~ %s，期望 2025-05-02 ~ 2025-05-31",
			sub.WindowStart.Format("2006-01-02"), sub.WindowEnd.Format("2006-01-02"))
	}
}

// TestBaselineZeroIsInsufficient 基线为 0 时算不出「掉了几成」，报数据不足。
func TestBaselineZeroIsInsufficient(t *testing.T) {
	var facts []ingest.FactRow
	// 近期有量，基线窗口全是 0 —— 用另一台设备的历史窗口制造不出，
	// 这里直接构造：近期 2 次/天，基线 0 次/天。
	for d := 1; d <= 30; d++ {
		facts = append(facts, fact("ZC-1", "usage_count", dayOf(2025, 6, d), 2, d))
	}
	for d := 2; d <= 31; d++ {
		facts = append(facts, fact("ZC-1", "usage_count", dayOf(2025, 5, d), 0, 100+d))
	}
	opts := deviceql.DefaultEvalOptions()
	opts.EvalTime = evalTime()

	res := one(t, "avg_over_time(usage_count[30d]) < baseline_self(usage_count[30d]) * 0.3", facts, opts)
	if res.Status != deviceql.StatusInsufficientData {
		t.Fatalf("结论 = %s，期望数据不足", res.Status)
	}
	if !strings.Contains(res.Reason, "基线") {
		t.Errorf("原因 = %q，期望点明基线", res.Reason)
	}
}

// TestDaysBelowStopsAtGap 连续天数：遇到缺口即停（缺数据 ≠ 没使用）。
func TestDaysBelowStopsAtGap(t *testing.T) {
	var facts []ingest.FactRow
	// 6 月 25 ~ 30 每天 2 次，24 日缺一天（缺口），其余没有数据。
	for d := 25; d <= 30; d++ {
		facts = append(facts, fact("ZC-1", "usage_count", dayOf(2025, 6, d), 2, d))
	}
	opts := deviceql.EvalOptions{MinCoverageDays: 0, MaxEvidence: 8}
	opts.EvalTime = evalTime()

	res := one(t, "days_below(usage_count[30d], 5) > 1", facts, opts)
	if res.Status != deviceql.StatusHit {
		t.Fatalf("结论 = %s（%s）", res.Status, res.Reason)
	}
	if got := res.Subs[0].Value; got != 6 {
		t.Errorf("连续天数 = %v，期望 6（6/25~6/30 六天）", got)
	}

	// 中间断一天：连续天数从断点起算。
	facts = nil
	for _, d := range []int{27, 28, 29, 30} {
		facts = append(facts, fact("ZC-1", "usage_count", dayOf(2025, 6, d), 2, d))
	}
	res = one(t, "days_below(usage_count[30d], 5) > 1", facts, opts)
	if got := res.Subs[0].Value; got != 4 {
		t.Errorf("连续天数 = %v，期望 4（6/27~6/30）", got)
	}
}

// TestMissingDays 缺口天数：窗口内没有流水的自然日天数。
func TestMissingDays(t *testing.T) {
	var facts []ingest.FactRow
	for d := 1; d <= 20; d++ {
		facts = append(facts, fact("ZC-1", "usage_count", dayOf(2025, 6, d), 3, d))
	}
	opts := deviceql.EvalOptions{MinCoverageDays: 0}
	opts.EvalTime = evalTime()

	res := one(t, "missing_days(usage_count[30d]) > 1", facts, opts)
	if res.Status != deviceql.StatusHit {
		t.Fatalf("结论 = %s（%s）", res.Status, res.Reason)
	}
	if got := res.Subs[0].Value; got != 10 {
		t.Errorf("缺口天数 = %v，期望 10", got)
	}
	if got := res.Subs[0].MissingDays; got != 10 {
		t.Errorf("依据里的缺口天数 = %v，期望 10", got)
	}
}

// TestBasisCarriesEvidence 依据带得上窗口、覆盖天数与证据行引用。
func TestBasisCarriesEvidence(t *testing.T) {
	facts := standardFacts()
	opts := deviceql.DefaultEvalOptions()
	opts.EvalTime = evalTime()

	res := one(t, "avg_over_time(usage_count[30d]) < baseline_self(usage_count[30d]) * 0.5", facts, opts)
	if res.Status != deviceql.StatusHit {
		t.Fatalf("结论 = %s（%s）", res.Status, res.Reason)
	}
	if len(res.Subs) != 2 {
		t.Fatalf("依据 %d 条，期望 2 条（近期窗口 / 基线）", len(res.Subs))
	}
	if res.Subs[0].Func != "avg_over_time" || res.Subs[1].Func != "baseline_self" {
		t.Errorf("依据顺序 = %s, %s", res.Subs[0].Func, res.Subs[1].Func)
	}
	if res.Subs[1].Value <= 0 {
		t.Errorf("基线值 = %v", res.Subs[1].Value)
	}
	if len(res.EvidenceRowRefs) == 0 {
		t.Fatal("没有证据行引用")
	}
	for _, ref := range res.EvidenceRowRefs {
		if !strings.Contains(ref, "vendor_usage.csv:") {
			t.Errorf("证据行引用 = %q，期望形如 vendor_usage.csv:行号", ref)
		}
	}
}

// TestSelectorDimensionMatching 选择器的维度匹配：行内维度优先，行内没有看设备维度。
func TestSelectorDimensionMatching(t *testing.T) {
	facts := []ingest.FactRow{
		{EntityKey: "ZC-1", Metric: "usage_count", TS: evalTime(), Value: 5, Source: "s.csv",
			RowRef: ingest.RowRef{Source: "s.csv", Line: 1}, Dims: map[string]string{"vendor": "A"}},
		{EntityKey: "ZC-1", Metric: "usage_count", TS: evalTime(), Value: 7, Source: "s.csv",
			RowRef: ingest.RowRef{Source: "s.csv", Line: 2}, Dims: map[string]string{"vendor": "B"}},
	}
	opts := deviceql.EvalOptions{MinCoverageDays: 0}
	opts.EvalTime = evalTime()

	res := one(t, `sum_over_time(usage_count{vendor="A"}[30d]) > 1`, facts, opts)
	if res.Status != deviceql.StatusHit {
		t.Fatalf("结论 = %s（%s）", res.Status, res.Reason)
	}
	if got := res.Subs[0].Value; got != 5 {
		t.Errorf("值 = %v，期望 5（只取 vendor=A 那一行）", got)
	}

	// 维度不匹配 → 窗口内没有数据 → 数据不足，而不是 0。
	res = one(t, `sum_over_time(usage_count{vendor="C"}[30d]) > 1`, facts, opts)
	if res.Status != deviceql.StatusInsufficientData {
		t.Errorf("结论 = %s，期望数据不足", res.Status)
	}

	// 设备维度（台账里的科室）也参与匹配。
	opts.DeviceDims = map[string]map[string]string{"ZC-1": {"dept_code": "放射科"}}
	res = one(t, `sum_over_time(usage_count{dept_code="放射科"}[30d]) > 1`, facts, opts)
	if res.Status != deviceql.StatusHit {
		t.Fatalf("结论 = %s（%s）", res.Status, res.Reason)
	}
	if got := res.Subs[0].Value; got != 12 {
		t.Errorf("值 = %v，期望 12（两行都算）", got)
	}
}

// TestPeerBaseline 同类设备同期基线：池内他机的量只作参照。
func TestPeerBaseline(t *testing.T) {
	var facts []ingest.FactRow
	// ZC-1 近期每天 2 次；同型号同科室的 ZC-2 每天 20 次；不同科室的 ZC-3 每天 100 次。
	for d := 1; d <= 30; d++ {
		facts = append(facts, fact("ZC-1", "usage_count", dayOf(2025, 6, d), 2, d))
		facts = append(facts, fact("ZC-2", "usage_count", dayOf(2025, 6, d), 20, 100+d))
		facts = append(facts, fact("ZC-3", "usage_count", dayOf(2025, 6, d), 100, 200+d))
	}
	opts := deviceql.EvalOptions{MinCoverageDays: 0, PeerDimensions: []string{"model", "dept_code"}}
	opts.EvalTime = evalTime()
	opts.DeviceDims = map[string]map[string]string{
		"ZC-1": {"model": "M-1", "dept_code": "1001"},
		"ZC-2": {"model": "M-1", "dept_code": "1001"},
		"ZC-3": {"model": "M-1", "dept_code": "2002"},
	}

	res := pick(t, evalAt(t, "baseline_peer(usage_count[30d]) > 1", facts, opts), "ZC-1")
	if res.Status != deviceql.StatusHit {
		t.Fatalf("结论 = %s（%s）", res.Status, res.Reason)
	}
	if got := res.Subs[0].Value; math.Abs(got-20) > 1e-9 {
		t.Errorf("同类设备基线 = %v，期望 20（只有 ZC-2 与本机同类）", got)
	}

	// 池里没有同类设备 → 数据不足。
	opts.DeviceDims = map[string]map[string]string{
		"ZC-1": {"model": "M-1", "dept_code": "1001"},
		"ZC-2": {"model": "M-9", "dept_code": "1001"},
		"ZC-3": {"model": "M-1", "dept_code": "2002"},
	}
	res = pick(t, evalAt(t, "baseline_peer(usage_count[30d]) > 1", facts, opts), "ZC-1")
	if res.Status != deviceql.StatusInsufficientData {
		t.Errorf("结论 = %s，期望数据不足", res.Status)
	}
}

// TestMedianBaseline 滚动中位数基线：抗单次异常尖峰。
func TestMedianBaseline(t *testing.T) {
	var facts []ingest.FactRow
	// 两段历史窗口：一段日均 10，一段日均 20；近期（6 月）每天 2 次。
	for d := 2; d <= 31; d++ {
		facts = append(facts, fact("ZC-1", "usage_count", dayOf(2025, 5, d), 10, d))
	}
	for d := 1; d <= 31; d++ {
		facts = append(facts, fact("ZC-1", "usage_count", dayOf(2025, 4, d), 20, 100+d))
	}
	for d := 1; d <= 30; d++ {
		facts = append(facts, fact("ZC-1", "usage_count", dayOf(2025, 6, d), 2, 200+d))
	}
	opts := deviceql.EvalOptions{MinCoverageDays: 0}
	opts.EvalTime = evalTime()

	res := one(t, "baseline_median(usage_count[30d]) > 1", facts, opts)
	if res.Status != deviceql.StatusHit {
		t.Fatalf("结论 = %s（%s）", res.Status, res.Reason)
	}
	// 滚动窗口：5 月（日均 10）与 4 月（日均 20），中位数 = 15。
	if got := res.Subs[0].Value; math.Abs(got-15) > 1e-9 {
		t.Errorf("滚动中位数基线 = %v，期望 15", got)
	}
}

// TestDivisionByZeroIsError 除零是规则写错，不是数据问题 —— 报错，不出结论。
func TestDivisionByZeroIsError(t *testing.T) {
	ast, err := deviceql.Parse("avg_over_time(usage_count[30d]) < baseline_self(usage_count[30d]) / 0")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	_, err = deviceql.New(deviceql.DefaultEvalOptions()).EvaluateBatch(ast, standardFacts())
	if err == nil {
		t.Fatal("除零应该报错")
	}
	if !strings.Contains(err.Error(), "除数为 0") {
		t.Errorf("错误 = %v，期望点明除数为 0", err)
	}
}

// TestEvalTimeFromFacts 评估时点缺省取事实行的最大时间。
func TestEvalTimeFromFacts(t *testing.T) {
	facts := standardFacts()
	opts := deviceql.DefaultEvalOptions()
	res := one(t, "avg_over_time(usage_count[30d]) > 1", facts, opts)
	if res.Status != deviceql.StatusHit {
		t.Fatalf("结论 = %s（%s）", res.Status, res.Reason)
	}
	sub := res.Subs[0]
	if got := sub.WindowEnd.Format("2006-01-02"); got != "2025-06-30" {
		t.Errorf("窗口止 = %s，期望 2025-06-30", got)
	}
}

// TestParseDaysBelow days_below 是二元窗口函数：第二个参数是阈值线表达式。
func TestParseDaysBelow(t *testing.T) {
	ast, err := deviceql.Parse("days_below(usage_count[30d], baseline_self(usage_count[90d]) * 0.3) >= 7")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	got := deviceql.Format(ast)
	want := "days_below(usage_count[30d], baseline_self(usage_count[90d]) * 0.3) >= 7"
	if got != want {
		t.Errorf("规范化形式 = %q，期望 %q", got, want)
	}
	// 再解析一次，得到的树必须一样（打印 → 解析 → 打印 稳定）。
	ast2, err := deviceql.Parse(got)
	if err != nil {
		t.Fatalf("二次解析失败: %v", err)
	}
	if got2 := deviceql.Format(ast2); got2 != got {
		t.Errorf("二次规范化 = %q，期望 %q", got2, got)
	}
}

// TestParseDaysBelowMissingArgument days_below 缺第二个参数要报错并指到位置。
func TestParseDaysBelowMissingArgument(t *testing.T) {
	_, err := deviceql.Parse("days_below(usage_count[30d]) < 1")
	if err == nil {
		t.Fatal("缺第二个参数应该报错")
	}
	if !strings.Contains(err.Error(), "缺第二个参数") {
		t.Errorf("错误 = %v，期望点明缺第二个参数", err)
	}
}

// TestParseDaysBelowRoundTripValues days_below 的阈值线表达式能真的算出数。
func TestParseDaysBelowRoundTripValues(t *testing.T) {
	var facts []ingest.FactRow
	for d := 1; d <= 30; d++ {
		facts = append(facts, fact("ZC-1", "usage_count", dayOf(2025, 6, d), 2, d))
	}
	for d := 2; d <= 31; d++ {
		facts = append(facts, fact("ZC-1", "usage_count", dayOf(2025, 5, d), 10, 100+d))
	}
	opts := deviceql.EvalOptions{MinCoverageDays: 0}
	opts.EvalTime = evalTime()

	res := one(t, "days_below(usage_count[30d], baseline_self(usage_count[30d]) * 0.5) > 1", facts, opts)
	if res.Status != deviceql.StatusHit {
		t.Fatalf("结论 = %s（%s）", res.Status, res.Reason)
	}
	// 阈值线 = 基线 10 × 0.5 = 5；近期每天 2 次，30 天全在阈值线下。
	sub, ok := res.Sub("days_below")
	if !ok {
		t.Fatalf("依据里没有 days_below: %+v", res.Subs)
	}
	if got := sub.Value; got != 30 {
		t.Errorf("连续天数 = %v，期望 30", got)
	}
}
