package main

import (
	"fmt"
	"testing"
	"time"

	"device-utilization-review/internal/baseline"
	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/rules/deviceql"
)

// 自身同期基线（internal/baseline）与规则引擎基线函数（internal/rules/deviceql）
// 的对照。
//
// 为什么要有这条对照：同一件事：「拿哪一段当参照系」，现在有两处实现 ——
// 规则引擎里的 `baseline_self`（紧邻的上一段等长窗口）与本轮新建的基线模块
//（默认「同一星期几」的同期窗口）。两处各算各的，就会出现「规则里判闲置、
// 基线体检表里说没闲置」这种没法解释的分叉。对照测试守的是**换实现不换
// 口径**：口径（紧邻 + 自然日分母）一致时，两处必须给出同一个数。
//
// 第二条对照守的是**同期为什么要按星期几对齐**：工作日与周末的使用量天然
// 不同，窗口不是 7 的整数倍时，紧邻窗口与近期窗口的星期构成就不同 ——
// 周末多的那段基线天然偏低，判定会偏向「没闲置」。这条测试把差额算出来，
// 让设备科知道两种对齐方式差在哪、差多少。

// crossFact 造一条某天的使用量事实行。
func crossFact(asset, day string, value float64, line int) ingest.FactRow {
	ts, err := time.Parse(baseline.DateLayout, day)
	if err != nil {
		panic(err)
	}
	return ingest.FactRow{
		EntityKey: asset,
		Metric:    baseline.MetricUsageCount,
		TS:        ts.UTC(),
		Value:     value,
		Source:    "vendor_usage.csv",
		RowRef:    ingest.RowRef{Source: "vendor_usage.csv", Line: line},
	}
}

// crossDates 生成从 start 起连续 n 天的日期。
func crossDates(start time.Time, n int) []time.Time {
	out := make([]time.Time, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, start.AddDate(0, 0, i))
	}
	return out
}

// weekdaySequence 取窗口内每一天的星期几（周一=0 … 周日=6）。
func weekdaySequence(w baseline.Window) []time.Weekday {
	out := make([]time.Weekday, 0, w.Days())
	for i := 0; i < w.Days(); i++ {
		out = append(out, w.Start.AddDate(0, 0, i).UTC().Weekday())
	}
	return out
}

// TestBaselineModuleMatchesEngineAdjacentBaseline 紧邻口径下，基线模块与
// 规则引擎的 `baseline_self` 必须给出同一个数、同一段窗口。
func TestBaselineModuleMatchesEngineAdjacentBaseline(t *testing.T) {
	const windowDays = 30
	eval := time.Date(2025, 7, 30, 0, 0, 0, 0, time.UTC)

	// 造 60 天数据：前 30 天 10 次/天，后 30 天 2 次/天。
	var facts []ingest.FactRow
	line := 1
	for i, d := range crossDates(eval.AddDate(0, 0, -59), 60) {
		v := 10.0
		if i >= 30 {
			v = 2
		}
		facts = append(facts, crossFact("ZC-1", d.Format(baseline.DateLayout), v, line))
		line++
	}

	opts := baseline.Options{
		Metric:      baseline.MetricUsageCount,
		WindowDays:  windowDays,
		Denominator: baseline.DenominatorNaturalDays,
		Alignment:   baseline.AlignmentAdjacent,
		Threshold:   0.3,
		EvalTime:    eval,
	}
	res := baseline.Compute(facts, opts)
	if !res.Usable {
		t.Fatalf("基线应可用：%s", res.Reason)
	}
	if res.Truncated {
		t.Fatalf("数据覆盖完整窗口，不该截断（起点 %s / 终点 %s）", res.TruncatedStart, res.TruncatedEnd)
	}

	// 规则引擎：同一条基线函数。
	ast, err := deviceql.Parse(fmt.Sprintf("baseline_self(usage_count[%dd]) > 0", windowDays))
	if err != nil {
		t.Fatalf("解析基线表达式失败: %v", err)
	}
	evOpts := deviceql.DefaultEvalOptions()
	evOpts.EvalTime = eval
	results, err := deviceql.New(evOpts).EvaluateBatch(ast, facts)
	if err != nil {
		t.Fatalf("求值失败: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("应只求值 1 台设备，实际 %d 台", len(results))
	}
	sub, ok := results[0].Sub("baseline_self")
	if !ok {
		t.Fatalf("求值结果里没有 baseline_self 子表达式：%+v", results[0])
	}
	if !sub.HasValue {
		t.Fatalf("引擎没算出基线值：%s", sub.Reason)
	}

	// 两处必须是同一个数（同一段窗口、同一分母口径）。
	if diff := res.BaselineDailyAvg - sub.Value; diff > 1e-9 || diff < -1e-9 {
		t.Fatalf("基线模块算出 %v，引擎算出 %v，两处口径不一致", res.BaselineDailyAvg, sub.Value)
	}
	// 窗口也必须是同一段。
	engineStart := sub.WindowStart
	engineEnd := sub.WindowEnd
	if res.Baseline.Window.Start.Format(baseline.DateLayout) != engineStart.Format(baseline.DateLayout) {
		t.Fatalf("基线模块窗口起点 %s，引擎窗口起点 %s", res.Baseline.Window.Start, engineStart)
	}
	if res.Baseline.Window.End.AddDate(0, 0, -1).Format(baseline.DateLayout) != engineEnd.Format(baseline.DateLayout) {
		t.Fatalf("基线模块窗口止点 %s，引擎窗口止点 %s",
			res.Baseline.Window.End.AddDate(0, 0, -1), engineEnd)
	}
	t.Logf("紧邻口径对照一致：基线 %.4f（窗口 %s），引擎窗口 %s ~ %s",
		res.BaselineDailyAvg, res.Baseline.Window, engineStart.Format(baseline.DateLayout),
		engineEnd.Format(baseline.DateLayout))
}

// TestWeekdayAlignmentRemovesWeekdayMixBias 星期几对齐把窗口的星期构成
// 对齐了：窗口不是 7 的整数倍时，紧邻窗口与近期窗口的星期构成不同，周末
// 多的那段基线天然偏低，判定会偏向「没闲置」。
//
// 这条用例把差额算出来：同一批数据、同一阈值，两种对齐方式给出**相反的
// 结论** —— 设备科据此选口径，而不是由产品替他选。
func TestWeekdayAlignmentRemovesWeekdayMixBias(t *testing.T) {
	const windowDays = 30
	const threshold = 0.51
	eval := time.Date(2025, 7, 30, 0, 0, 0, 0, time.UTC)

	// 造 90 天数据：工作日 10 次/天，周末 2 次/天；最近 30 天整体减半
	// （工作日 5 次/天、周末 1 次/天）—— 模拟真实的使用量下滑。
	var facts []ingest.FactRow
	line := 1
	for i, d := range crossDates(eval.AddDate(0, 0, -89), 90) {
		weekend := d.Weekday() == time.Saturday || d.Weekday() == time.Sunday
		v := 10.0
		if weekend {
			v = 2
		}
		if i >= 60 { // 最近 30 天：整体减半
			v = v / 2
		}
		facts = append(facts, crossFact("ZC-1", d.Format(baseline.DateLayout), v, line))
		line++
	}

	aligned := baseline.Compute(facts, baseline.Options{
		Metric:      baseline.MetricUsageCount,
		WindowDays:  windowDays,
		Denominator: baseline.DenominatorNaturalDays,
		Alignment:   baseline.AlignmentWeekday,
		Threshold:   threshold,
		EvalTime:    eval,
	})
	adjacent := baseline.Compute(facts, baseline.Options{
		Metric:      baseline.MetricUsageCount,
		WindowDays:  windowDays,
		Denominator: baseline.DenominatorNaturalDays,
		Alignment:   baseline.AlignmentAdjacent,
		Threshold:   threshold,
		EvalTime:    eval,
	})
	for name, r := range map[string]baseline.Result{"对齐": aligned, "紧邻": adjacent} {
		if !r.Usable {
			t.Fatalf("%s口径基线应可用：%s", name, r.Reason)
		}
	}

	// 星期构成：对齐口径与近期窗口逐日同星期几；紧邻口径不是。
	recent := baseline.RecentWindow(eval, windowDays)
	alignedSeq := weekdaySequence(aligned.Baseline.Window)
	recentSeq := weekdaySequence(recent)
	for i := range recentSeq {
		if alignedSeq[i] != recentSeq[i] {
			t.Fatalf("对齐口径第 %d 天星期几 %v 与近期窗口 %v 不一致", i, alignedSeq[i], recentSeq[i])
		}
	}
	adjacentSeq := weekdaySequence(adjacent.Baseline.Window)
	sameMix := true
	for i := range recentSeq {
		if adjacentSeq[i] != recentSeq[i] {
			sameMix = false
			break
		}
	}
	if sameMix {
		t.Fatal("紧邻口径的窗口与近期窗口星期构成应不同（30 天不是 7 的整数倍）")
	}

	// 差额必须看得见：周末多的紧邻窗口基线被周末拖低。
	if !(aligned.BaselineDailyAvg > adjacent.BaselineDailyAvg) {
		t.Fatalf("对齐基线 %v 应高于紧邻基线 %v（周末多的那段被拖低）",
			aligned.BaselineDailyAvg, adjacent.BaselineDailyAvg)
	}

	// 结论翻转：同一阈值下，两种对齐方式给出相反的结论。
	alignedIdle := aligned.RecentAvg < aligned.ThresholdLine
	adjacentIdle := adjacent.RecentAvg < adjacent.ThresholdLine
	if alignedIdle == adjacentIdle {
		t.Fatalf("阈值 %g 下两种对齐方式结论应相反（对齐: 近期 %v / 线 %v；紧邻: 近期 %v / 线 %v）",
			threshold, aligned.RecentAvg, aligned.ThresholdLine, adjacent.RecentAvg, adjacent.ThresholdLine)
	}
	t.Logf("同一阈值 %g 下两种对齐方式结论相反：对齐基线 %.4f（线 %.4f，判闲置=%v）／紧邻基线 %.4f（线 %.4f，判闲置=%v）；近期日均 %.4f",
		threshold, aligned.BaselineDailyAvg, aligned.ThresholdLine, alignedIdle,
		adjacent.BaselineDailyAvg, adjacent.ThresholdLine, adjacentIdle, aligned.RecentAvg)
}
