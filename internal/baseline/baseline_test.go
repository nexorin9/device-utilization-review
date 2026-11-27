package baseline

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/store"
)

// fact 造一条事实行（一天一条，来源固定）。
func fact(asset, day string, value float64, line int) ingest.FactRow {
	ts, err := time.Parse(DateLayout, day)
	if err != nil {
		panic(err)
	}
	return ingest.FactRow{
		EntityKey: asset,
		Metric:    MetricUsageCount,
		TS:        ts.UTC(),
		Value:     value,
		Source:    "vendor_usage.csv",
		RowRef:    ingest.RowRef{Source: "vendor_usage.csv", Line: line},
	}
}

// factAt 造一条带具体时刻的事实行（跨零点用例用）。
func factAt(asset string, ts time.Time, value float64, line int) ingest.FactRow {
	return ingest.FactRow{
		EntityKey: asset,
		Metric:    MetricUsageCount,
		TS:        ts.UTC(),
		Value:     value,
		Source:    "vendor_usage.csv",
		RowRef:    ingest.RowRef{Source: "vendor_usage.csv", Line: line},
	}
}

// days 造一段连续日期（从 start 起 n 天）。
func days(start string, n int) []string {
	t, err := time.Parse(DateLayout, start)
	if err != nil {
		panic(err)
	}
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, t.AddDate(0, 0, i).Format(DateLayout))
	}
	return out
}

// windowDays 取窗口内的日期列表。
func windowDays(w Window) []string {
	return days(w.Start.Format(DateLayout), w.Days())
}

// windows 取评估时点下的近期窗口与基线窗口。
//
// 用例数据一律按这两个窗口铺，不写死日期 —— 窗口算法改了，用例跟着走，
// 不会一边改算法一边改期望值把 bug 盖住。
func windows(eval time.Time, n int, align Alignment) (Window, Window) {
	recent := RecentWindow(eval, n)
	return recent, BaselineWindow(recent, n, align)
}

// TestSelfPrevWindowAlignsWeekday 基线窗口必须与近期窗口星期几逐日对齐。
//
// 这是「同期」两个字的全部含义：近 30 天里的每个周一，都对上基线窗口里的
// 某个周一。工作日与周末用量天然不同，拿混了星期的两段比，基线天生偏低。
func TestSelfPrevWindowAlignsWeekday(t *testing.T) {
	for _, n := range []int{7, 14, 28, 30, 21, 1} {
		recent := RecentWindow(time.Date(2025, 7, 31, 12, 0, 0, 0, time.UTC), n)
		base := BaselineWindow(recent, n, AlignmentWeekday)
		if base.Days() != n {
			t.Fatalf("N=%d：基线窗口 %d 天，应等于近期窗口 %d 天", n, base.Days(), n)
		}
		if !WeekdayAligned(recent, base) {
			t.Fatalf("N=%d：基线窗口 %s 与近期窗口 %s 星期几没对齐", n, base, recent)
		}
		if base.End.After(recent.Start) {
			t.Fatalf("N=%d：基线窗口 %s 应完全落在近期窗口 %s 之前", n, base, recent)
		}
	}
}

// TestBaselineWindowAdjacentIsPreceding 紧邻对齐：基线窗口就是上一段等长窗口。
func TestBaselineWindowAdjacentIsPreceding(t *testing.T) {
	eval := time.Date(2025, 7, 31, 12, 0, 0, 0, time.UTC)
	recent, _ := windows(eval, 30, AlignmentAdjacent)
	base := BaselineWindow(recent, 30, AlignmentAdjacent)
	want := recent.Start.AddDate(0, 0, -30).Format(DateLayout) + " ~ " +
		recent.Start.AddDate(0, 0, -1).Format(DateLayout)
	if base.String() != want {
		t.Fatalf("紧邻基线窗口 = %s，应为 %s", base, want)
	}
	if base.Days() != 30 {
		t.Fatalf("紧邻基线窗口 %d 天，应为 30 天", base.Days())
	}
	if base.End != recent.Start {
		t.Fatalf("紧邻基线窗口终点 %s 应等于近期窗口起点 %s", base.End, recent.Start)
	}
}

// TestComputeSelfBaselineDailyAverage 基本口径：基线 = 窗口内总量 / 有效天数。
func TestComputeSelfBaselineDailyAverage(t *testing.T) {
	eval := time.Date(2025, 7, 31, 12, 0, 0, 0, time.UTC)
	opts := DefaultOptions()
	opts.WindowDays = 30
	opts.EvalTime = eval
	opts.Threshold = 0.3
	recent, base := windows(eval, 30, AlignmentWeekday)

	var facts []ingest.FactRow
	line := 1
	for _, d := range windowDays(base) {
		facts = append(facts, fact("ZC-1", d, 10, line))
		line++
	}
	for _, d := range windowDays(recent) {
		facts = append(facts, fact("ZC-1", d, 1, line))
		line++
	}

	res := Compute(facts, opts)
	if !res.Usable {
		t.Fatalf("基线应可用，实际：%s", res.Reason)
	}
	if res.BaselineDailyAvg != 10 {
		t.Fatalf("基线日均 = %v，应为 10", res.BaselineDailyAvg)
	}
	if res.RecentAvg != 1 {
		t.Fatalf("近期日均 = %v，应为 1", res.RecentAvg)
	}
	if math.Abs(res.ThresholdLine-3) > 1e-9 {
		t.Fatalf("阈值线 = %v，应为 3（基线 10 × 阈值 0.3）", res.ThresholdLine)
	}
	if res.Baseline.ValidDays != 30 || res.Baseline.NaturalDays != 30 {
		t.Fatalf("基线窗口有效 %d/%d 天，应为 30/30", res.Baseline.ValidDays, res.Baseline.NaturalDays)
	}
	if res.Baseline.MissingDays != 0 {
		t.Fatalf("基线窗口缺 %d 天，应为 0", res.Baseline.MissingDays)
	}
	if res.Baseline.Window != base {
		t.Fatalf("基线窗口 = %s，应为 %s", res.Baseline.Window, base)
	}
	if !WeekdayAligned(res.Recent.Window, res.Baseline.Window) {
		t.Fatalf("实际使用的基线窗口 %s 与近期窗口 %s 星期几没对齐", res.Baseline.Window, res.Recent.Window)
	}
}

// TestDenominatorModesTwoCalibers 两种分母口径都要能切，且结果不同。
//
// valid_days：缺采样的日子不进分母（缺口不当成零使用）。
// natural_days：缺采样的日子按 0 进分母（采集越差基线越低）。
func TestDenominatorModesTwoCalibers(t *testing.T) {
	eval := time.Date(2025, 7, 10, 12, 0, 0, 0, time.UTC)
	opts := DefaultOptions()
	opts.WindowDays = 10
	opts.EvalTime = eval
	_, base := windows(eval, 10, AlignmentWeekday)

	all := windowDays(base)
	skip := map[string]bool{all[4]: true, all[5]: true}

	var facts []ingest.FactRow
	line := 1
	for _, d := range all {
		if skip[d] {
			continue
		}
		facts = append(facts, fact("ZC-1", d, 5, line))
		line++
	}

	valid := Compute(facts, opts)
	if !valid.Usable {
		t.Fatalf("valid_days 口径应可用：%s", valid.Reason)
	}
	if valid.BaselineDailyAvg != 5 {
		t.Fatalf("valid_days 日均 = %v，应为 5（总量 40 / 有效 8 天）", valid.BaselineDailyAvg)
	}
	if valid.Baseline.MissingDays != 2 {
		t.Fatalf("缺 %d 天，应为 2", valid.Baseline.MissingDays)
	}
	if len(valid.Baseline.MissingDayList) != 2 {
		t.Fatalf("缺采样日期清单应有 2 条，实际 %d 条", len(valid.Baseline.MissingDayList))
	}

	natural := opts
	natural.Denominator = DenominatorNaturalDays
	nat := Compute(facts, natural)
	if nat.BaselineDailyAvg != 4 {
		t.Fatalf("natural_days 日均 = %v，应为 4（总量 40 / 自然 10 天）", nat.BaselineDailyAvg)
	}
	if nat.BaselineDailyAvg >= valid.BaselineDailyAvg {
		t.Fatalf("natural_days 日均 %v 应低于 valid_days 日均 %v（缺口按 0 计入）",
			nat.BaselineDailyAvg, valid.BaselineDailyAvg)
	}
}

// TestMissingDaysAreTagged 缺采样的日子要逐日打标，不能只在计数里。
func TestMissingDaysAreTagged(t *testing.T) {
	eval := time.Date(2025, 7, 10, 12, 0, 0, 0, time.UTC)
	opts := DefaultOptions()
	opts.WindowDays = 10
	opts.EvalTime = eval
	recent, base := windows(eval, 10, AlignmentWeekday)

	all := windowDays(base)
	var facts []ingest.FactRow
	line := 1
	for _, d := range all[:5] {
		facts = append(facts, fact("ZC-1", d, 3, line))
		line++
	}
	// 近期窗口也要有流水：设备还在用，只是基线窗口那一段缺了几天 ——
	// 这才是「节假日缺口」，不是「设备停报」。
	for _, d := range windowDays(recent) {
		facts = append(facts, fact("ZC-1", d, 3, line))
		line++
	}
	res := Compute(facts, opts)
	want := map[string]bool{}
	for _, d := range all[5:] {
		want[d] = true
	}
	got := map[string]bool{}
	for _, d := range res.Baseline.MissingDayList {
		got[d] = true
	}
	for d := range want {
		if !got[d] {
			t.Fatalf("缺采样日期 %s 没有被打标（实际清单 %v）", d, res.Baseline.MissingDayList)
		}
	}
	if res.Baseline.MaxGapDays != 5 {
		t.Fatalf("最长连续缺口 = %d 天，应为 5", res.Baseline.MaxGapDays)
	}
}

// TestInsufficientSamples 基线样本不足 → 基线不可用，不得据此出闲置结论。
func TestInsufficientSamples(t *testing.T) {
	eval := time.Date(2025, 7, 31, 12, 0, 0, 0, time.UTC)
	opts := DefaultOptions()
	opts.WindowDays = 30
	opts.MinSampleDays = 20
	opts.EvalTime = eval
	_, base := windows(eval, 30, AlignmentWeekday)

	var facts []ingest.FactRow
	line := 1
	for _, d := range windowDays(base)[:10] { // 只覆盖 10 天 < 20 天下限
		facts = append(facts, fact("ZC-1", d, 4, line))
		line++
	}
	res := Compute(facts, opts)
	if res.Usable {
		t.Fatalf("样本不足时基线应不可用，实际可用：%s", res.Basis())
	}
	if res.BaselineDailyAvg != 0 {
		t.Fatalf("不可用时基线值应清零，实际 %v", res.BaselineDailyAvg)
	}
	if res.ThresholdLine != 0 {
		t.Fatalf("不可用时阈值线应清零，实际 %v", res.ThresholdLine)
	}
	if res.Reason == "" {
		t.Fatal("样本不足必须给出原因")
	}
}

// TestWindowTruncatedWhenDeviceStartedLater 窗口截断：新装设备的数据起点
// 晚于基线窗口起点，窗口要收到实际有数据的范围并打标。
//
// 截断只砍整周：起点挪到与近期窗口同一星期几的那一天，保住「同期」。
func TestWindowTruncatedWhenDeviceStartedLater(t *testing.T) {
	eval := time.Date(2025, 7, 31, 12, 0, 0, 0, time.UTC)
	opts := DefaultOptions()
	opts.WindowDays = 30
	opts.EvalTime = eval
	recent, base := windows(eval, 30, AlignmentWeekday)

	// 设备从基线窗口的第 13 天才开始有流水。
	started := base.Start.AddDate(0, 0, 12)
	var facts []ingest.FactRow
	line := 1
	for _, d := range days(started.Format(DateLayout), 20) {
		facts = append(facts, fact("ZC-NEW", d, 2, line))
		line++
	}
	res := Compute(facts, opts)
	if !res.Truncated {
		t.Fatal("设备数据起点晚于基线窗口起点时应记为窗口截断")
	}
	// 截断后的起点 = 数据起点往后挪到与近期窗口同一星期几的那一天。
	wantStart := AlignStartToWeekday(started, recent.Start)
	if res.Baseline.Window.Start.Format(DateLayout) != wantStart.Format(DateLayout) {
		t.Fatalf("截断后基线窗口起点 = %s，应为 %s（数据起点 %s 之后第一个与近期窗口同星期几的日子）",
			res.Baseline.Window.Start.Format(DateLayout), wantStart.Format(DateLayout), started.Format(DateLayout))
	}
	if res.Baseline.NaturalDays != int(base.End.Sub(wantStart).Hours()/24) {
		t.Fatalf("截断后基线窗口 %d 天，应为 %d 天", res.Baseline.NaturalDays,
			int(base.End.Sub(wantStart).Hours()/24))
	}
	if res.BaselineDailyAvg != 2 {
		t.Fatalf("截断后基线日均 = %v，应为 2", res.BaselineDailyAvg)
	}
	if res.Reason == "" || res.Basis() == "" {
		t.Fatal("截断必须写进依据")
	}
	if !res.AlignmentPreserved {
		t.Fatal("截断后星期几对齐应仍然成立")
	}
}

// TestTruncationKeepsWeekdayAlignment 截断之后，基线窗口的每一天仍要与
// 近期窗口的对应那天同星期几 —— 「同期」两个字不能被截断吃掉。
func TestTruncationKeepsWeekdayAlignment(t *testing.T) {
	eval := time.Date(2025, 7, 31, 12, 0, 0, 0, time.UTC)
	opts := DefaultOptions()
	opts.WindowDays = 30
	opts.EvalTime = eval
	recent, _ := windows(eval, 30, AlignmentWeekday)

	// 设备的数据起点故意落在一个星期几的中间。
	started := recent.Start.AddDate(0, 0, -35).AddDate(0, 0, 3)
	var facts []ingest.FactRow
	line := 1
	for _, d := range days(started.Format(DateLayout), 60) {
		facts = append(facts, fact("ZC-NEW", d, 2, line))
		line++
	}
	res := Compute(facts, opts)
	if !res.Truncated {
		t.Fatal("应记为窗口截断")
	}
	if !AlignmentKept(recent, res.Baseline.Window) {
		t.Fatalf("截断后基线窗口 %s 与近期窗口 %s 的星期几配对被截断了",
			res.Baseline.Window, recent)
	}
	if !res.AlignmentPreserved {
		t.Fatal("AlignmentPreserved 应为 true")
	}
	if !strings.Contains(res.Basis(), "已保住星期几对齐") {
		t.Fatalf("依据应写明星期几对齐已保住：%s", res.Basis())
	}
}

// TestAdjacentAlignmentTruncationKeepsExactStart 紧邻对齐不挪起点：
// 截断到数据真实起点（对齐方式换了，星期几对齐的要求不适用）。
func TestAdjacentAlignmentTruncationKeepsExactStart(t *testing.T) {
	eval := time.Date(2025, 7, 31, 12, 0, 0, 0, time.UTC)
	opts := DefaultOptions()
	opts.WindowDays = 30
	opts.EvalTime = eval
	opts.Alignment = AlignmentAdjacent
	_, base := windows(eval, 30, AlignmentAdjacent)

	started := base.Start.AddDate(0, 0, 12)
	var facts []ingest.FactRow
	line := 1
	for _, d := range days(started.Format(DateLayout), 30) {
		facts = append(facts, fact("ZC-NEW", d, 2, line))
		line++
	}
	res := Compute(facts, opts)
	if !res.Truncated {
		t.Fatal("应记为窗口截断")
	}
	if res.Baseline.Window.Start.Format(DateLayout) != started.Format(DateLayout) {
		t.Fatalf("紧邻对齐的截断起点 = %s，应为数据起点 %s",
			res.Baseline.Window.Start.Format(DateLayout), started.Format(DateLayout))
	}
}

// TestTruncatedWindowUnderOneWeekIsUnusable 截断后不满一个完整星期 →
// 基线不可用（每个星期几各出现不到一次，比的不是同期）。
func TestTruncatedWindowUnderOneWeekIsUnusable(t *testing.T) {
	eval := time.Date(2025, 7, 31, 12, 0, 0, 0, time.UTC)
	opts := DefaultOptions()
	opts.WindowDays = 30
	opts.EvalTime = eval
	_, base := windows(eval, 30, AlignmentWeekday)

	var facts []ingest.FactRow
	line := 1
	for _, d := range windowDays(base)[:6] { // 只到基线窗口的第 6 天
		facts = append(facts, fact("ZC-OLD", d, 6, line))
		line++
	}
	res := Compute(facts, opts)
	if !res.Truncated {
		t.Fatal("设备停报后基线窗口应记为截断")
	}
	if res.Usable {
		t.Fatalf("截断后不满一个完整星期时基线应不可用，实际：%s", res.Basis())
	}
	if !strings.Contains(res.Reason, "同期周期不足") {
		t.Fatalf("原因应点明同期周期不足：%s", res.Reason)
	}
	if res.BaselineDailyAvg != 0 || res.ThresholdLine != 0 {
		t.Fatalf("不可用时基线值与阈值线应清零，实际 %v / %v", res.BaselineDailyAvg, res.ThresholdLine)
	}
}

// TestWindowTruncatedWhenDeviceStoppedReporting 设备提前停报：基线窗口
// 终点收到最后一条流水所在日（停报但数据仍够一个完整星期时，基线照用）。
func TestWindowTruncatedWhenDeviceStoppedReporting(t *testing.T) {
	eval := time.Date(2025, 7, 31, 12, 0, 0, 0, time.UTC)
	opts := DefaultOptions()
	opts.WindowDays = 30
	opts.EvalTime = eval
	_, base := windows(eval, 30, AlignmentWeekday)

	var facts []ingest.FactRow
	line := 1
	for _, d := range windowDays(base)[:10] { // 只到基线窗口的第 10 天
		facts = append(facts, fact("ZC-OLD", d, 6, line))
		line++
	}
	res := Compute(facts, opts)
	if !res.Truncated {
		t.Fatal("设备停报后基线窗口应记为截断")
	}
	if res.Baseline.NaturalDays != 10 {
		t.Fatalf("截断后基线窗口 %d 天，应为 10 天", res.Baseline.NaturalDays)
	}
	if res.BaselineDailyAvg != 6 {
		t.Fatalf("截断后基线日均 = %v，应为 6", res.BaselineDailyAvg)
	}
	if !res.AlignmentPreserved {
		t.Fatal("截断后星期几对齐应仍然成立")
	}
}

// TestDeviceStartedAfterWindowIsNotTruncation 设备第一条流水落在基线窗口
// **之后**：这是「这段没流水」，不是「窗口被截断」—— 两件事不能混。
func TestDeviceStartedAfterWindowIsNotTruncation(t *testing.T) {
	eval := time.Date(2025, 7, 31, 12, 0, 0, 0, time.UTC)
	opts := DefaultOptions()
	opts.WindowDays = 30
	opts.EvalTime = eval
	recent, base := windows(eval, 30, AlignmentWeekday)

	// 设备 7 月才开始有流水，基线窗口在 5 月 —— 整段没有流水。
	var facts []ingest.FactRow
	line := 1
	for _, d := range windowDays(recent) {
		facts = append(facts, fact("ZC-LATE", d, 2, line))
		line++
	}
	res := Compute(facts, opts)
	if res.Truncated {
		t.Fatal("设备在基线期整段没有流水，不该记成窗口截断")
	}
	if res.Baseline.NaturalDays != base.Days() {
		t.Fatalf("基线窗口 %d 天，应保持完整 %d 天", res.Baseline.NaturalDays, base.Days())
	}
	if res.Baseline.ValidDays != 0 {
		t.Fatalf("有效采样 %d 天，应为 0", res.Baseline.ValidDays)
	}
	if res.Usable {
		t.Fatal("基线窗口整段没数据时基线应不可用")
	}
}

// TestCrossMidnightFactsLandInRightDay 跨零点：23:59:59 归当天，00:00:00 归次日。
func TestCrossMidnightFactsLandInRightDay(t *testing.T) {
	eval := time.Date(2025, 7, 10, 12, 0, 0, 0, time.UTC)
	opts := DefaultOptions()
	opts.WindowDays = 10
	opts.EvalTime = eval
	_, base := windows(eval, 10, AlignmentWeekday)

	d0 := base.Start
	d1 := base.Start.AddDate(0, 0, 1)
	facts := []ingest.FactRow{
		factAt("ZC-1", d0.Add(23*time.Hour+59*time.Minute+59*time.Second), 4, 1),
		factAt("ZC-1", d1, 6, 2),
		factAt("ZC-1", d1.Add(23*time.Hour), 2, 3),
	}
	res := Compute(facts, opts)
	if res.Baseline.ValidDays != 2 {
		t.Fatalf("有效采样 %d 天，应为 2（%s 与 %s）", res.Baseline.ValidDays, d0.Format(DateLayout), d1.Format(DateLayout))
	}
	byDay := map[string]float64{}
	for _, d := range res.Baseline.Daily {
		byDay[d.Day] = d.Total
	}
	if byDay[d0.Format(DateLayout)] != 4 {
		t.Fatalf("%s 总量 = %v，应为 4（23:59:59 归当天）", d0.Format(DateLayout), byDay[d0.Format(DateLayout)])
	}
	if byDay[d1.Format(DateLayout)] != 8 {
		t.Fatalf("%s 总量 = %v，应为 8（00:00:00 与 23:00 都归当天）", d1.Format(DateLayout), byDay[d1.Format(DateLayout)])
	}
}

// TestNoDataInWholeWindow 全窗口无数据 → 基线不可用，理由说清楚。
func TestNoDataInWholeWindow(t *testing.T) {
	eval := time.Date(2025, 7, 31, 12, 0, 0, 0, time.UTC)
	opts := DefaultOptions()
	opts.WindowDays = 30
	opts.EvalTime = eval

	res := Compute(nil, opts)
	if res.Usable {
		t.Fatal("全窗口无数据时基线应不可用")
	}
	if res.Baseline.NaturalDays != 30 {
		t.Fatalf("自然天数 = %d，应为 30（窗口本身是完整的）", res.Baseline.NaturalDays)
	}
	if res.Baseline.ValidDays != 0 {
		t.Fatalf("有效天数 = %d，应为 0", res.Baseline.ValidDays)
	}
	if res.BaselineDailyAvg != 0 {
		t.Fatalf("不可用时基线值应清零，实际 %v", res.BaselineDailyAvg)
	}
	if res.Reason == "" {
		t.Fatal("必须给出原因")
	}
}

// TestHolidayGapExceedsLimit 节假日缺口：连续缺口超上限 → 基线不可用。
func TestHolidayGapExceedsLimit(t *testing.T) {
	eval := time.Date(2025, 7, 31, 12, 0, 0, 0, time.UTC)
	opts := DefaultOptions()
	opts.WindowDays = 30
	opts.MaxGapDays = 2
	opts.EvalTime = eval
	_, base := windows(eval, 30, AlignmentWeekday)

	all := windowDays(base)
	var facts []ingest.FactRow
	line := 1
	for _, d := range all[:10] { // 前 10 天
		facts = append(facts, fact("ZC-1", d, 3, line))
		line++
	}
	for _, d := range all[13:] { // 跳过中间 3 天（春节停机），后段恢复
		facts = append(facts, fact("ZC-1", d, 3, line))
		line++
	}
	res := Compute(facts, opts)
	if res.Baseline.MaxGapDays != 3 {
		t.Fatalf("最长连续缺口 = %d 天，应为 3", res.Baseline.MaxGapDays)
	}
	if res.Usable {
		t.Fatal("连续缺口超上限时基线应不可用")
	}
	if res.Reason == "" {
		t.Fatal("缺口超限必须给出原因")
	}
}

// TestDeterministicSameResult 确定性：同一份事实行两次计算逐位一致。
//
// 基线是判定的参照系。参照系飘了，结论就没法复现、没法回放。
func TestDeterministicSameResult(t *testing.T) {
	eval := time.Date(2025, 7, 31, 12, 0, 0, 0, time.UTC)
	opts := DefaultOptions()
	opts.WindowDays = 30
	opts.EvalTime = eval
	recent, base := windows(eval, 30, AlignmentWeekday)

	var facts []ingest.FactRow
	line := 1
	for i, d := range windowDays(base) {
		facts = append(facts, fact("ZC-1", d, float64(i%7)+0.1, line))
		line++
	}
	for i, d := range windowDays(recent) {
		facts = append(facts, fact("ZC-1", d, float64(i%5)+0.3, line))
		line++
	}
	a := Compute(facts, opts)
	b := Compute(facts, opts)
	if a.BaselineDailyAvg != b.BaselineDailyAvg {
		t.Fatalf("两次基线不一致：%v vs %v", a.BaselineDailyAvg, b.BaselineDailyAvg)
	}
	if a.RecentAvg != b.RecentAvg {
		t.Fatalf("两次近期日均不一致：%v vs %v", a.RecentAvg, b.RecentAvg)
	}
	if a.Basis() != b.Basis() {
		t.Fatalf("两次依据不一致：%q vs %q", a.Basis(), b.Basis())
	}
	// 打乱输入顺序再算一次：排序固定了，结果也必须一样。
	shuffled := append([]ingest.FactRow(nil), facts...)
	for i := 0; i < len(shuffled); i += 2 {
		shuffled[i], shuffled[len(shuffled)-1-i] = shuffled[len(shuffled)-1-i], shuffled[i]
	}
	c := Compute(shuffled, opts)
	if c.BaselineDailyAvg != a.BaselineDailyAvg {
		t.Fatalf("输入顺序不同导致基线不同：%v vs %v", c.BaselineDailyAvg, a.BaselineDailyAvg)
	}
}

// TestSourcePartitionNotMixed 同指标不同来源不混算（口径分区）。
func TestSourcePartitionNotMixed(t *testing.T) {
	eval := time.Date(2025, 7, 31, 12, 0, 0, 0, time.UTC)
	opts := DefaultOptions()
	opts.WindowDays = 30
	opts.EvalTime = eval
	opts.Source = "vendor_usage.csv"
	_, base := windows(eval, 30, AlignmentWeekday)

	var facts []ingest.FactRow
	line := 1
	for _, d := range windowDays(base) {
		facts = append(facts, fact("ZC-1", d, 4, line))
		line++
	}
	other := fact("ZC-1", base.Start.Format(DateLayout), 100, line)
	other.Source = "other_vendor.csv"
	facts = append(facts, other)

	res := Compute(facts, opts)
	if res.BaselineDailyAvg != 4 {
		t.Fatalf("基线日均 = %v，应为 4（另一来源不混算）", res.BaselineDailyAvg)
	}
}

// TestComputeAllPerDevice 多台设备各算各的，结果按资产编号升序。
func TestComputeAllPerDevice(t *testing.T) {
	eval := time.Date(2025, 7, 10, 12, 0, 0, 0, time.UTC)
	opts := DefaultOptions()
	opts.WindowDays = 10
	opts.EvalTime = eval
	recent, base := windows(eval, 10, AlignmentWeekday)

	var facts []ingest.FactRow
	line := 1
	for _, asset := range []string{"ZC-2", "ZC-1"} {
		for _, d := range append(windowDays(base), windowDays(recent)...) {
			facts = append(facts, fact(asset, d, 2, line))
			line++
		}
	}
	results := ComputeAll(facts, opts)
	if len(results) != 2 {
		t.Fatalf("应算出 2 台设备的基线，实际 %d 台", len(results))
	}
	if results[0].Algorithm != AlgorithmSelfPrevWindow {
		t.Fatalf("算法名 = %q，应为 %q", results[0].Algorithm, AlgorithmSelfPrevWindow)
	}
	for _, r := range results {
		if !r.Usable {
			t.Fatalf("基线应可用：%s", r.Reason)
		}
	}
}

// TestSelfBaselineFromStore 从事实库取数算基线（窗口取数路径）。
func TestSelfBaselineFromStore(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(store.BackendFile, store.Options{Dir: dir, ShardDays: 1})
	if err != nil {
		t.Fatalf("打开文件后端: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	eval := time.Date(2025, 7, 31, 12, 0, 0, 0, time.UTC)
	recent, base := windows(eval, 30, AlignmentWeekday)

	var rows []ingest.FactRow
	line := 1
	for _, d := range windowDays(base) {
		rows = append(rows, fact("ZC-1", d, 10, line))
		line++
	}
	for _, d := range windowDays(recent) {
		rows = append(rows, fact("ZC-1", d, 1, line))
		line++
	}
	if _, err := st.Put(ctx, rows); err != nil {
		t.Fatalf("写事实行: %v", err)
	}

	res, err := SelfBaseline(ctx, st, Request{
		EntityKey:   "ZC-1",
		WindowDays:  30,
		Denominator: DenominatorValidDays,
		Alignment:   AlignmentWeekday,
		Threshold:   0.3,
	})
	if err != nil {
		t.Fatalf("SelfBaseline: %v", err)
	}
	if !res.Usable {
		t.Fatalf("基线应可用：%s", res.Reason)
	}
	if res.BaselineDailyAvg != 10 {
		t.Fatalf("库取数算出的基线 = %v，应为 10", res.BaselineDailyAvg)
	}
	if res.RecentAvg != 1 {
		t.Fatalf("库取数算出的近期日均 = %v，应为 1", res.RecentAvg)
	}
	if res.EvalTime.Format(DateLayout) != "2025-07-31" {
		t.Fatalf("评估时点 = %s，应取最近一条事实的时间 2025-07-31", res.EvalTime.Format(DateLayout))
	}
	if res.Baseline.Window != base {
		t.Fatalf("库取数算出的基线窗口 = %s，应为 %s", res.Baseline.Window, base)
	}
}

// TestSelfBaselineFromStoreTruncatesOnDeviceStart 从库里取数时，新装设备的
// 基线窗口同样要截断 —— 数据可用范围要从库里问出来，不能只看窗口内的行。
func TestSelfBaselineFromStoreTruncatesOnDeviceStart(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(store.BackendFile, store.Options{Dir: dir, ShardDays: 1})
	if err != nil {
		t.Fatalf("打开文件后端: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	eval := time.Date(2025, 7, 31, 12, 0, 0, 0, time.UTC)
	recent, base := windows(eval, 30, AlignmentWeekday)

	// 设备从基线窗口的第 13 天才开始有流水，一直有到近期窗口末尾。
	started := base.Start.AddDate(0, 0, 12)
	var rows []ingest.FactRow
	line := 1
	for _, d := range days(started.Format(DateLayout), 60) {
		rows = append(rows, fact("ZC-NEW", d, 3, line))
		line++
	}
	if _, err := st.Put(ctx, rows); err != nil {
		t.Fatalf("写事实行: %v", err)
	}

	res, err := SelfBaseline(ctx, st, Request{EntityKey: "ZC-NEW", WindowDays: 30, Threshold: 0.3})
	if err != nil {
		t.Fatalf("SelfBaseline: %v", err)
	}
	if !res.Truncated {
		t.Fatal("新装设备的基线窗口应记为截断")
	}
	wantStart := AlignStartToWeekday(started, recent.Start)
	if res.Baseline.Window.Start.Format(DateLayout) != wantStart.Format(DateLayout) {
		t.Fatalf("截断后窗口起点 = %s，应为 %s（数据起点 %s 之后第一个与近期窗口同星期几的日子）",
			res.Baseline.Window.Start.Format(DateLayout), wantStart.Format(DateLayout), started.Format(DateLayout))
	}
	if !res.AlignmentPreserved {
		t.Fatal("截断后星期几对齐应仍然成立")
	}
}

// TestSelfBaselineAllFromStore 库里多台设备各算各的。
func TestSelfBaselineAllFromStore(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(store.BackendFile, store.Options{Dir: dir, ShardDays: 1})
	if err != nil {
		t.Fatalf("打开文件后端: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	eval := time.Date(2025, 7, 10, 12, 0, 0, 0, time.UTC)
	recent, base := windows(eval, 10, AlignmentWeekday)

	var rows []ingest.FactRow
	line := 1
	for _, asset := range []string{"ZC-1", "ZC-2"} {
		for _, d := range append(windowDays(base), windowDays(recent)...) {
			rows = append(rows, fact(asset, d, 5, line))
			line++
		}
	}
	if _, err := st.Put(ctx, rows); err != nil {
		t.Fatalf("写事实行: %v", err)
	}
	results, err := SelfBaselineAll(ctx, st, Request{WindowDays: 10, Threshold: 0.3})
	if err != nil {
		t.Fatalf("SelfBaselineAll: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("应算出 2 台设备，实际 %d 台", len(results))
	}
	for _, r := range results {
		if !r.Usable {
			t.Fatalf("基线应可用：%s", r.Reason)
		}
		if r.BaselineDailyAvg != 5 {
			t.Fatalf("基线日均 = %v，应为 5", r.BaselineDailyAvg)
		}
	}
}

// TestEmptyDevicePoolIsPeerBaselineScope 设备池为空是同类设备同期基线的
// 边界（id 34），本条只留一条占位说明，避免后人以为漏了。
func TestEmptyDevicePoolIsPeerBaselineScope(t *testing.T) {
	// 本条（自身同期）不涉及设备池：基线只跟本台设备比。
	// 同类设备同期基线的设备池为空边界由 id 34 落。
	t.Log("设备池为空属同类设备同期基线（id 34）范围，自身同期基线不涉及")
}
