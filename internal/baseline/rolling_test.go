package baseline

// 滚动中位数基线（rolling_median）的测试。
//
// 这一条守的是三件事：
//
//  1. **中位数不是平均值**：历史里有一段尖峰（集中体检、设备升级后的密集
//     使用），平均值被抬上去、中位数抬不动 —— 抗单点异常这句话得能测出来。
//  2. **没数据的窗口不进中位数**：那段没数据 ≠ 那段用量是 0。把 0 塞进去，
//     采集缺口越大基线越低，结论越像闲置，方向正好反了。
//  3. **算两次一模一样**：同一份事实行两次算出来的浮点结果逐位一致。

import (
	"math"
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/ingest"
)

// rollingEval 滚动中位数用例的评估时点。
var rollingEval = time.Date(2025, 7, 31, 12, 0, 0, 0, time.UTC)

// rollingOpts 默认的滚动中位数参数：7 天窗口、3 段、星期几对齐。
func rollingOpts() RollingOptions {
	opts := DefaultRollingOptions()
	opts.Options.WindowDays = 7
	opts.Options.EvalTime = rollingEval
	opts.Options.Threshold = 0.3
	return opts
}

// rollingDays 铺一段连续日期的每日用量（每天一条事实）。
func rollingDays(asset, start string, n int, value float64, line *int) []ingest.FactRow {
	out := make([]ingest.FactRow, 0, n)
	for _, d := range days(start, n) {
		*line++
		out = append(out, fact(asset, d, value, *line))
	}
	return out
}

// TestRollingMedianTakesMedianOfWindowAverages 滚动基线 = 各窗口日均的中位数。
//
// 参照系：近期窗口 2025-07-25 ~ 07-31，往前数三段 7 天窗口
// （07-18 ~ 07-24、07-11 ~ 07-17、07-04 ~ 07-10）。
func TestRollingMedianTakesMedianOfWindowAverages(t *testing.T) {
	line := 0
	var facts []ingest.FactRow
	facts = append(facts, rollingDays("ZC-1", "2025-07-04", 7, 100, &line)...)
	facts = append(facts, rollingDays("ZC-1", "2025-07-11", 7, 10, &line)...)
	facts = append(facts, rollingDays("ZC-1", "2025-07-18", 7, 10, &line)...)
	facts = append(facts, rollingDays("ZC-1", "2025-07-25", 7, 1, &line)...)

	res := ComputeRolling(facts, rollingOpts())
	if !res.Usable {
		t.Fatalf("滚动中位数基线应可用：%s", res.Reason)
	}
	if res.UsedWindows != 3 {
		t.Fatalf("参与中位数的窗口 = %d 段，期望 3 段", res.UsedWindows)
	}
	// 三段日均是 100 / 10 / 10：中位数 10，平均值 40。
	if res.BaselineDailyAvg != 10 {
		t.Fatalf("滚动中位数基线 = %v，期望 10（中位数不是平均值）", res.BaselineDailyAvg)
	}
	if math.Abs(res.ThresholdLine-3) > 1e-9 {
		t.Fatalf("阈值线 = %v，期望 3", res.ThresholdLine)
	}
	if res.RecentAvg != 1 {
		t.Fatalf("近期日均 = %v，期望 1", res.RecentAvg)
	}
	if res.Algorithm != AlgorithmRollingMedian {
		t.Fatalf("算法名 = %q，期望 %q", res.Algorithm, AlgorithmRollingMedian)
	}
}

// TestRollingMedianResistsSingleSpike 一段尖峰抬不动中位数。
//
// 尖峰把平均值抬到 40，按平均值算阈值线就是 12，近期日均 1 仍判得出闲置；
// 但如果尖峰那段恰好是**唯一**有数据的窗口，按平均值算就会得出一个
// 虚高的基线，真闲置的设备反而比不出来。中位数不受单段影响。
func TestRollingMedianResistsSingleSpike(t *testing.T) {
	line := 0
	var facts []ingest.FactRow
	facts = append(facts, rollingDays("ZC-1", "2025-07-04", 7, 100, &line)...)
	facts = append(facts, rollingDays("ZC-1", "2025-07-11", 7, 10, &line)...)
	facts = append(facts, rollingDays("ZC-1", "2025-07-18", 7, 10, &line)...)
	facts = append(facts, rollingDays("ZC-1", "2025-07-25", 7, 1, &line)...)

	res := ComputeRolling(facts, rollingOpts())
	mean := (100.0 + 10.0 + 10.0) / 3.0
	if res.BaselineDailyAvg >= mean {
		t.Fatalf("基线 = %v，应当低于三段日均的平均值 %v（单段尖峰不该抬高基线）",
			res.BaselineDailyAvg, mean)
	}
	if !strings.Contains(res.Basis(), "滚动中位数基线") {
		t.Fatalf("依据句没说是滚动中位数：%s", res.Basis())
	}
}

// TestRollingSkipsWindowsWithoutData 没数据的窗口不进中位数。
//
// 采集缺口是**数据问题**，不是设备闲置。把空窗口当成「用量 0」塞进中位数，
// 缺口越大基线越低，结论越像闲置 —— 方向正好反了。
func TestRollingSkipsWindowsWithoutData(t *testing.T) {
	line := 0
	var facts []ingest.FactRow
	facts = append(facts, rollingDays("ZC-1", "2025-07-11", 7, 10, &line)...)
	facts = append(facts, rollingDays("ZC-1", "2025-07-18", 7, 10, &line)...)
	facts = append(facts, rollingDays("ZC-1", "2025-07-25", 7, 1, &line)...)

	res := ComputeRolling(facts, rollingOpts())
	if !res.Usable {
		t.Fatalf("两段可用窗口够算中位数：%s", res.Reason)
	}
	if res.UsedWindows != 2 {
		t.Fatalf("参与中位数的窗口 = %d 段，期望 2 段（空窗口不进中位数）", res.UsedWindows)
	}
	if res.BaselineDailyAvg != 10 {
		t.Fatalf("滚动中位数基线 = %v，期望 10", res.BaselineDailyAvg)
	}
	// 空窗口要留下原因，说明它为什么没进中位数。
	var emptyReason string
	for _, w := range res.Windows {
		if !w.Usable {
			emptyReason = w.Reason
		}
	}
	if emptyReason == "" {
		t.Fatal("空窗口没留下原因：设备科看不出这段为什么没进中位数")
	}
	if !strings.Contains(emptyReason, "没数据") && !strings.Contains(emptyReason, "无采样") {
		t.Fatalf("空窗口的原因没点明「没数据」：%s", emptyReason)
	}
}

// TestRollingInsufficientWindowsClearsBaseline 可用窗口不足 → 基线清零。
//
// 只有一段有数据时，中位数就是那一段，等于退化成自身同期 —— 那就没有抗
// 单点异常的意义。不如直接说「历史不够」，并且**不给出一个看起来能用
// 的数字**（基线与阈值线一并清零）。
func TestRollingInsufficientWindowsClearsBaseline(t *testing.T) {
	line := 0
	var facts []ingest.FactRow
	facts = append(facts, rollingDays("ZC-1", "2025-07-18", 7, 10, &line)...)
	facts = append(facts, rollingDays("ZC-1", "2025-07-25", 7, 1, &line)...)

	res := ComputeRolling(facts, rollingOpts())
	if res.Usable {
		t.Fatal("只有一段可用窗口却给出了基线")
	}
	if res.BaselineDailyAvg != 0 || res.ThresholdLine != 0 {
		t.Fatalf("基线不可用时基线值 = %v / 阈值线 = %v，期望都是 0",
			res.BaselineDailyAvg, res.ThresholdLine)
	}
	if !strings.Contains(res.Reason, "历史不足") {
		t.Fatalf("原因没点明「历史不足」：%s", res.Reason)
	}
	if !strings.Contains(res.Basis(), "基线不可用") {
		t.Fatalf("依据句没标出基线不可用：%s", res.Basis())
	}
}

// TestRollingNoUsableWindow 历史一段数据都没有 → 基线不可用。
func TestRollingNoUsableWindow(t *testing.T) {
	line := 0
	facts := rollingDays("ZC-1", "2025-07-25", 7, 1, &line)

	res := ComputeRolling(facts, rollingOpts())
	if res.Usable {
		t.Fatal("历史里没有可用窗口却给出了基线")
	}
	if res.BaselineDailyAvg != 0 || res.ThresholdLine != 0 {
		t.Fatalf("基线不可用时基线值 = %v / 阈值线 = %v，期望都是 0",
			res.BaselineDailyAvg, res.ThresholdLine)
	}
	if !strings.Contains(res.Reason, "没有一段有可用数据") {
		t.Fatalf("原因没点明「没有一段有可用数据」：%s", res.Reason)
	}
}

// TestRollingDeterministic 同一份事实行两次算，逐位一致。
//
// 打乱输入顺序也要一致：事实行是逐条累加的，顺序一变浮点加法顺序就变，
// 末位可能差一点点 —— 清单上的数要能复算，就得先把它钉死。
func TestRollingDeterministic(t *testing.T) {
	line := 0
	var facts []ingest.FactRow
	facts = append(facts, rollingDays("ZC-1", "2025-07-04", 7, 100, &line)...)
	facts = append(facts, rollingDays("ZC-1", "2025-07-11", 7, 10, &line)...)
	facts = append(facts, rollingDays("ZC-1", "2025-07-18", 7, 10, &line)...)
	facts = append(facts, rollingDays("ZC-1", "2025-07-25", 7, 1, &line)...)

	first := ComputeRolling(facts, rollingOpts())
	second := ComputeRolling(facts, rollingOpts())
	if first.BaselineDailyAvg != second.BaselineDailyAvg || first.ThresholdLine != second.ThresholdLine {
		t.Fatalf("两次计算不一致: %v/%v vs %v/%v",
			first.BaselineDailyAvg, first.ThresholdLine, second.BaselineDailyAvg, second.ThresholdLine)
	}
	if first.Basis() != second.Basis() {
		t.Fatalf("两次依据句不一致:\n%s\n%s", first.Basis(), second.Basis())
	}

	shuffled := make([]ingest.FactRow, len(facts))
	copy(shuffled, facts)
	for i := len(shuffled) - 1; i > 0; i-- {
		j := (i * 7) % (i + 1)
		shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
	}
	third := ComputeRolling(shuffled, rollingOpts())
	if third.BaselineDailyAvg != first.BaselineDailyAvg || third.ThresholdLine != first.ThresholdLine {
		t.Fatalf("打乱输入顺序后结果变了: %v/%v vs %v/%v",
			third.BaselineDailyAvg, third.ThresholdLine, first.BaselineDailyAvg, first.ThresholdLine)
	}
}

// TestRollingWindowsWeekdayAligned 星期几对齐：每段窗口与近期窗口同一星期几。
func TestRollingWindowsWeekdayAligned(t *testing.T) {
	recent := RecentWindow(rollingEval, 30)
	windows := RollingWindows(recent, 30, 3, AlignmentWeekday)
	if len(windows) != 3 {
		t.Fatalf("窗口数 = %d，期望 3", len(windows))
	}
	for i, w := range windows {
		if w.Days() != 30 {
			t.Errorf("窗口[%d] 天数 = %d，期望 30", i, w.Days())
		}
		if w.Start.Weekday() != recent.Start.Weekday() {
			t.Errorf("窗口[%d] 起点 %s 的星期几与近期窗口 %s 不一致",
				i, w.Start.Format(DateLayout), recent.Start.Format(DateLayout))
		}
	}
	// 段与段之间要隔开（7×⌈30/7⌉ = 35 天），不能首尾相接。
	if got := windows[0].Start.Sub(windows[1].Start); got != 35*24*time.Hour {
		t.Errorf("相邻两段窗口的间隔 = %v，期望 35 天", got)
	}
}

// TestRollingWindowsAdjacent 紧邻对齐：每段窗口接着上一段。
func TestRollingWindowsAdjacent(t *testing.T) {
	recent := RecentWindow(rollingEval, 30)
	windows := RollingWindows(recent, 30, 3, AlignmentAdjacent)
	if len(windows) != 3 {
		t.Fatalf("窗口数 = %d，期望 3", len(windows))
	}
	if !windows[0].End.Equal(recent.Start) {
		t.Errorf("第一段窗口 %s 应紧邻近期窗口起点 %s", windows[0].End, recent.Start)
	}
	if !windows[1].End.Equal(windows[0].Start) {
		t.Errorf("第二段窗口 %s 应紧邻第一段起点 %s", windows[1].End, windows[0].Start)
	}
}

// TestRollingWindowCountConfigurable 窗口段数可配，且有上限。
//
// 取几段是设备科的口径：段数越宽，参照系越稳但越旧。
func TestRollingWindowCountConfigurable(t *testing.T) {
	opts := rollingOpts()
	opts.WindowCount = 5
	recent := RecentWindow(rollingEval, 7)
	if got := len(RollingWindows(recent, 7, opts.WindowCount, AlignmentWeekday)); got != 5 {
		t.Fatalf("窗口数 = %d，期望 5", got)
	}
	// 上限 12 段：再多的窗口多半是空段，参照系反而变窄。
	opts.WindowCount = 99
	res := ComputeRolling(nil, opts)
	if res.WindowCount != MaxRollingWindowCount {
		t.Fatalf("窗口数 = %d，期望被截到 %d", res.WindowCount, MaxRollingWindowCount)
	}
}

// TestRollingComputeAllGroupsByDevice 多台设备各算各的，结果按资产编号排序。
func TestRollingComputeAllGroupsByDevice(t *testing.T) {
	line := 0
	var facts []ingest.FactRow
	facts = append(facts, rollingDays("ZC-2", "2025-07-11", 7, 10, &line)...)
	facts = append(facts, rollingDays("ZC-2", "2025-07-18", 7, 10, &line)...)
	facts = append(facts, rollingDays("ZC-2", "2025-07-25", 7, 1, &line)...)
	facts = append(facts, rollingDays("ZC-1", "2025-07-11", 7, 20, &line)...)
	facts = append(facts, rollingDays("ZC-1", "2025-07-18", 7, 20, &line)...)
	facts = append(facts, rollingDays("ZC-1", "2025-07-25", 7, 1, &line)...)

	results := ComputeRollingAll(facts, rollingOpts())
	if len(results) != 2 {
		t.Fatalf("结果条数 = %d，期望 2", len(results))
	}
	if results[0].AssetNo != "ZC-1" || results[1].AssetNo != "ZC-2" {
		t.Fatalf("结果顺序 = %s / %s，期望按资产编号升序", results[0].AssetNo, results[1].AssetNo)
	}
	if results[0].BaselineDailyAvg != 20 || results[1].BaselineDailyAvg != 10 {
		t.Fatalf("两台设备的基线 = %v / %v，期望 20 / 10",
			results[0].BaselineDailyAvg, results[1].BaselineDailyAvg)
	}
}

// TestThreeBaselineAlgorithmsEachUsable 三种基线算法各自都能出基线。
//
// 「一次只让一种基线生效」说的是**同一份清单里不混用**，不是「只许一种
// 算法存在」。三种算法都要能单独跑起来，设备科才有得选。
func TestThreeBaselineAlgorithmsEachUsable(t *testing.T) {
	// 台账：两台同型号同科室的设备，供同类设备同期作参照。
	ledger := peerLedger(
		peerAsset{"ZC-1", "M-1", "1001"},
		peerAsset{"ZC-2", "M-1", "1001"},
	)

	eval := time.Date(2025, 6, 30, 12, 0, 0, 0, time.UTC)
	base := DefaultOptions()
	base.WindowDays = 30
	base.EvalTime = eval
	base.Threshold = 0.3

	// 自身同期与滚动中位数用的事实行：近期低、历史高。
	//
	// 历史铺到 2025-01-01：滚动中位数取近 3 段 30 天窗口（星期几对齐时
	// 每段往前推 35 天），历史不够长的话后两段就是空的。
	line := 0
	var facts []ingest.FactRow
	for _, d := range days("2025-01-01", 151) {
		facts = append(facts, fact("ZC-1", d, 10, line+1))
		line++
	}
	for _, d := range days("2025-06-01", 30) {
		facts = append(facts, fact("ZC-1", d, 1, line+1))
		line++
	}

	// 一、自身同期。
	self := Compute(facts, base)
	if !self.Usable {
		t.Fatalf("自身同期基线应可用：%s", self.Reason)
	}
	if self.BaselineDailyAvg != 10 {
		t.Fatalf("自身同期基线 = %v，期望 10", self.BaselineDailyAvg)
	}

	// 二、滚动中位数（取近 3 段 30 天窗口）。
	rollOpts := DefaultRollingOptions()
	rollOpts.Options = base
	rollOpts.WindowCount = 3
	roll := ComputeRolling(facts, rollOpts)
	if !roll.Usable {
		t.Fatalf("滚动中位数基线应可用：%s", roll.Reason)
	}
	if roll.BaselineDailyAvg != 10 {
		t.Fatalf("滚动中位数基线 = %v，期望 10", roll.BaselineDailyAvg)
	}

	// 三、同类设备同期：ZC-2 当参照（每天 5 台次），ZC-1 自己每天 1 台次。
	var peerFacts []ingest.FactRow
	pline := 0
	for _, d := range days("2025-06-01", 30) {
		peerFacts = append(peerFacts, fact("ZC-1", d, 1, pline+1))
		peerFacts = append(peerFacts, fact("ZC-2", d, 5, pline+1))
		pline++
	}
	peerOpts := DefaultPeerOptions()
	peerOpts.Options = base
	peerOpts.Cohort = NewLedgerCohorts(ledger, nil)
	peer := ComputePeer(peerFacts, "ZC-1", peerOpts)
	if !peer.Usable {
		t.Fatalf("同类设备同期基线应可用：%s", peer.Reason)
	}
	if peer.BaselineDailyAvg != 5 {
		t.Fatalf("同类设备同期基线 = %v，期望 5", peer.BaselineDailyAvg)
	}
}

// TestRollingMetricPartition 同一设备不同指标的流水不混算。
func TestRollingMetricPartition(t *testing.T) {
	line := 0
	var facts []ingest.FactRow
	facts = append(facts, rollingDays("ZC-1", "2025-07-11", 7, 10, &line)...)
	facts = append(facts, rollingDays("ZC-1", "2025-07-18", 7, 10, &line)...)
	facts = append(facts, rollingDays("ZC-1", "2025-07-25", 7, 1, &line)...)

	opts := rollingOpts()
	opts.Metric = "on_time_minutes"
	res := ComputeRolling(facts, opts)
	if res.Usable {
		t.Fatal("换了指标却算出了基线：不同指标的流水不能混算")
	}
	if res.UsedWindows != 0 {
		t.Fatalf("参与中位数的窗口 = %d 段，期望 0", res.UsedWindows)
	}
}

// TestRollingLedgerNotNeeded 滚动中位数不需要台账（台账是同类设备同期才要的）。
//
// 参照系只看本机自己的历史，所以滚动中位数在一台新装、没有台账的机器上
// 也能算 —— 前提是它自己有足够的历史。
func TestRollingLedgerNotNeeded(t *testing.T) {
	line := 0
	var facts []ingest.FactRow
	facts = append(facts, rollingDays("ZC-NEW", "2025-07-11", 7, 10, &line)...)
	facts = append(facts, rollingDays("ZC-NEW", "2025-07-18", 7, 10, &line)...)
	facts = append(facts, rollingDays("ZC-NEW", "2025-07-25", 7, 1, &line)...)

	res := ComputeRolling(facts, rollingOpts())
	if !res.Usable {
		t.Fatalf("滚动中位数不依赖台账，应可用：%s", res.Reason)
	}
	if res.AssetNo != "ZC-NEW" {
		t.Fatalf("资产编号 = %q，期望 ZC-NEW", res.AssetNo)
	}
}
