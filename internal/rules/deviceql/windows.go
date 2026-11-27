package deviceql

import (
	"fmt"
	"math"
	"sort"
	"time"

	"device-utilization-review/internal/ingest"
)

// 这一层是求值器的「算子库」：窗口函数族 + 同期基线族。
//
// **DeviceQL 的窗口函数一律按自然日口径**，这是与通用时序查询语言最大的
// 差别，也是设备域必须这么定的原因：
//
//  1. `avg_over_time(usage_count[30d])` 是「近 30 天的**日均**」，
//     分母是 30 天，不是窗口里有多少条流水。厂商日志一天上报 1 条还是
//     4 条，不该让同一台设备的「日均」变来变去。
//  2. 窗口按 UTC 自然日对齐。台账里的装入日期、流水里的日期、观察期
//     天数，用的是同一套日历 —— 口径一漂，「新装观察期未满」这类排除态
//     就判不准。
//  3. 缺数据的日子**单独计数**（缺口天数），不当成使用量为零。「没采到」
//     与「真没用」是两件事，混在一起会让采集断档的设备集体被判闲置。
//
// 单位一览（写进依据，下游清单与工单文案直接引用）：
//
//	avg_over_time   次/天   近 N 天日均
//	sum_over_time   次      窗口内总量
//	max_over_time   次/天   窗口内单日最大用量
//	min_over_time   次/天   窗口内单日最小用量
//	count_over_time 条      窗口内样本条数
//	missing_days    天      窗口内没有流水的自然日天数
//	days_below      天      连续低于阈值线的天数
//	baseline_*      次/天   同期基线日均

// windowFuncSpec 一个窗口函数的规格：单位与边界口径。
type windowFuncSpec struct {
	// unit 单位。
	unit string
	// coverageGuarded 是否受覆盖天数门槛约束。
	//
	// 计数类函数（样本条数、缺口天数）不受约束 —— 它们本身就是描述覆盖
	// 情况的尺子，拿尺子去量自己会循环。
	coverageGuarded bool
}

// windowFuncSpecs 窗口函数规格表。
var windowFuncSpecs = map[string]windowFuncSpec{
	"avg_over_time":   {unit: "次/天", coverageGuarded: true},
	"sum_over_time":   {unit: "次", coverageGuarded: true},
	"max_over_time":   {unit: "次/天", coverageGuarded: true},
	"min_over_time":   {unit: "次/天", coverageGuarded: true},
	"count_over_time": {unit: "条", coverageGuarded: false},
	"missing_days":    {unit: "天", coverageGuarded: false},
	"days_below":      {unit: "天", coverageGuarded: true},
}

// baselineFuncSpecs 同期基线函数规格表。
//
// 基线是**参照物**，不是被判定对象：基线窗口覆盖天数不够，不影响「近期
// 有没有掉下来」的判断（但会由 M5 同期基线模块单独记一条口径提示）。
var baselineFuncSpecs = map[string]windowFuncSpec{
	"baseline_self":   {unit: "次/天", coverageGuarded: false},
	"baseline_peer":   {unit: "次/天", coverageGuarded: false},
	"baseline_median": {unit: "次/天", coverageGuarded: false},
}

// dayPoint 某一天的用量汇总。
type dayPoint struct {
	// day 自然日（UTC 零点）。
	day time.Time
	// sum 当天用量之和。
	sum float64
	// rows 当天样本条数。
	rows int
}

// refEntry 一条证据行引用（带时间，便于取最近 / 最早的几行）。
type refEntry struct {
	ts  time.Time
	ref string
}

// series 某台设备某个指标在一个窗口内的日级序列。
type series struct {
	// days 窗口内的全部自然日（升序），没有流水的日子 sum=0、rows=0。
	days []dayPoint
	// coveredDays 有流水的自然日天数。
	coveredDays int
	// total 窗口内用量之和。
	total float64
	// rows 窗口内样本条数。
	rows int
	// refs 证据行引用（按时间排序）。
	refs []refEntry
}

// evalWindow 求值一个窗口函数。
func (e *Evaluator) evalWindow(ctx *evalCtx, w *WindowFunc) value {
	spec, ok := windowFuncSpecs[w.Func]
	if !ok {
		return value{err: fmt.Errorf("窗口函数 %q 未登记", w.Func)}
	}
	days := durationDays(w.Range)
	start, end := windowOf(ctx.evalTime, days)
	s := e.buildSeries(ctx.deviceFacts, w.Selector, e.deviceDims(ctx.deviceKey), start, end)

	sub := SubExpr{
		Expr:        w.String(),
		Func:        w.Func,
		Metric:      w.Selector.Metric,
		Unit:        spec.unit,
		WindowStart: start,
		WindowEnd:   end,
		WindowDays:  days,
		CoveredDays: s.coveredDays,
		MissingDays: days - s.coveredDays,
		Rows:        s.rows,
		RowRefs:     pickRefs(s, e.opts.MaxEvidence, true),
	}

	switch w.Func {
	case "count_over_time":
		sub.Value = float64(s.rows)
		sub.HasValue = true
	case "missing_days":
		sub.Value = float64(days - s.coveredDays)
		sub.HasValue = true
	case "avg_over_time":
		if v, ok := e.guardCoverage(s, days, spec); !ok {
			sub.Reason = v.reason
			ctx.subs = append(ctx.subs, sub)
			return v
		}
		sub.Value = s.total / float64(days)
		sub.HasValue = true
	case "sum_over_time":
		if v, ok := e.guardCoverage(s, days, spec); !ok {
			sub.Reason = v.reason
			ctx.subs = append(ctx.subs, sub)
			return v
		}
		sub.Value = s.total
		sub.HasValue = true
	case "max_over_time":
		if v, ok := e.guardCoverage(s, days, spec); !ok {
			sub.Reason = v.reason
			ctx.subs = append(ctx.subs, sub)
			return v
		}
		sub.Value = maxDaySum(s)
		sub.HasValue = true
	case "min_over_time":
		if v, ok := e.guardCoverage(s, days, spec); !ok {
			sub.Reason = v.reason
			ctx.subs = append(ctx.subs, sub)
			return v
		}
		sub.Value = minDaySum(s)
		sub.HasValue = true
	case "days_below":
		if w.Threshold == nil {
			return value{err: fmt.Errorf("函数 %q 缺阈值线参数", w.Func)}
		}
		line := e.evalExpr(ctx, w.Threshold)
		if line.err != nil {
			return line
		}
		if line.insufficient {
			sub.Reason = "阈值线算不出来：" + line.reason
			ctx.subs = append(ctx.subs, sub)
			return insufficientValue(sub.Reason)
		}
		if v, ok := e.guardCoverage(s, days, spec); !ok {
			sub.Reason = v.reason
			ctx.subs = append(ctx.subs, sub)
			return v
		}
		sub.Value = float64(trailingBelowDays(s, end, line.num))
		sub.HasValue = true
	default:
		return value{err: fmt.Errorf("窗口函数 %q 未登记", w.Func)}
	}

	ctx.subs = append(ctx.subs, sub)
	return numValue(sub.Value)
}

// guardCoverage 判断窗口数据是否足以支撑结论。
//
// 覆盖天数门槛只施加在**被判定窗口**上：近期窗口只有 3 天流水，算出来的
// 「近 30 天日均」没有意义，报数据不足而不是拿 3 天的均值去比基线。
func (e *Evaluator) guardCoverage(s series, days int, spec windowFuncSpec) (value, bool) {
	if s.coveredDays == 0 {
		return insufficientValue(fmt.Sprintf("采集缺口：近期窗口无流水（窗口 %d 天）", days)), false
	}
	if spec.coverageGuarded && e.opts.MinCoverageDays > 0 && s.coveredDays < e.opts.MinCoverageDays {
		return insufficientValue(fmt.Sprintf("采集缺口：近期窗口仅 %d/%d 天有流水",
			s.coveredDays, days)), false
	}
	return value{}, true
}

// evalBaseline 求值一个同期基线函数。
func (e *Evaluator) evalBaseline(ctx *evalCtx, b *BaselineFunc) value {
	spec, ok := baselineFuncSpecs[b.Func]
	if !ok {
		return value{err: fmt.Errorf("基线函数 %q 未登记", b.Func)}
	}
	days := durationDays(b.Range)
	sub := SubExpr{
		Expr:       b.String(),
		Func:       b.Func,
		Metric:     b.Selector.Metric,
		Unit:       spec.unit,
		WindowDays: days,
	}

	switch b.Func {
	case "baseline_self":
		// 紧邻的上一段等长窗口：判定窗口是 [评估日-(N-1), 评估日]，
		// 基线窗口就是它前面那一段 [评估日-(2N-1), 评估日-N]。
		end := dayOf(ctx.evalTime).AddDate(0, 0, -days)
		start := end.AddDate(0, 0, -(days - 1))
		s := e.buildSeries(ctx.deviceFacts, b.Selector, e.deviceDims(ctx.deviceKey), start, end)
		sub.WindowStart, sub.WindowEnd = start, end
		sub.CoveredDays, sub.MissingDays, sub.Rows = s.coveredDays, days-s.coveredDays, s.rows
		sub.RowRefs = pickRefs(s, e.opts.MaxEvidence, false)
		if s.coveredDays == 0 {
			sub.Reason = "基线窗口无流水：没有同期使用量可比"
			ctx.subs = append(ctx.subs, sub)
			return insufficientValue(sub.Reason)
		}
		val := s.total / float64(days)
		if val <= 0 {
			sub.Reason = "基线无有效使用量：同期窗口的使用量为 0，算不出「掉了几成」"
			ctx.subs = append(ctx.subs, sub)
			return insufficientValue(sub.Reason)
		}
		sub.Value, sub.HasValue = val, true
		ctx.subs = append(ctx.subs, sub)
		return numValue(val)

	case "baseline_peer":
		start, end := windowOf(ctx.evalTime, days)
		sub.WindowStart, sub.WindowEnd = start, end
		val, pool, ok := e.peerBaseline(ctx, b.Selector, start, end, days)
		sub.CoveredDays, sub.MissingDays = pool, 0
		if !ok {
			sub.Reason = "同类设备池为空：没有同口径的设备可以作参照"
			ctx.subs = append(ctx.subs, sub)
			return insufficientValue(sub.Reason)
		}
		if val <= 0 {
			sub.Reason = "基线无有效使用量：同类设备池的同期日均为 0，算不出「掉了几成」"
			ctx.subs = append(ctx.subs, sub)
			return insufficientValue(sub.Reason)
		}
		sub.Value, sub.HasValue = val, true
		ctx.subs = append(ctx.subs, sub)
		return numValue(val)

	case "baseline_median":
		start, end := windowOf(ctx.evalTime, days)
		sub.WindowStart, sub.WindowEnd = start, end
		val, n, ok := e.medianBaseline(ctx, b.Selector, days)
		sub.CoveredDays, sub.Rows = n, n
		if !ok {
			sub.Reason = "历史长度不足：算不出滚动中位数基线"
			ctx.subs = append(ctx.subs, sub)
			return insufficientValue(sub.Reason)
		}
		if val <= 0 {
			sub.Reason = "基线无有效使用量：滚动中位数为 0，算不出「掉了几成」"
			ctx.subs = append(ctx.subs, sub)
			return insufficientValue(sub.Reason)
		}
		sub.Value, sub.HasValue = val, true
		ctx.subs = append(ctx.subs, sub)
		return numValue(val)
	}
	return value{err: fmt.Errorf("基线函数 %q 未登记", b.Func)}
}

// peerBaseline 同类设备同期基线：池内各设备在同一段窗口的日均，再取均值。
//
// 「同类」的判定：选择器里写明的维度匹配必须成立；此外，池内设备与本机在
// PeerDimensions 登记的维度（默认型号 + 科室）上取值相同才算同类 —— 两边
// 都缺这个维度时该维度不作区分依据。
func (e *Evaluator) peerBaseline(ctx *evalCtx, sel *SelectorExpr, start, end time.Time, days int) (float64, int, bool) {
	byDevice := map[string][]ingest.FactRow{}
	for _, f := range ctx.allFacts {
		byDevice[f.EntityKey] = append(byDevice[f.EntityKey], f)
	}
	keys := make([]string, 0, len(byDevice))
	for k := range byDevice {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	selfDims := e.deviceDims(ctx.deviceKey)
	var sum float64
	var n int
	for _, key := range keys {
		if key == ctx.deviceKey {
			continue // 池内他机的量只作参照，不并入本台使用量
		}
		dims := e.deviceDims(key)
		if len(sel.Matchers) > 0 && !matchDimensions(sel.Matchers, ingest.FactRow{}, dims) {
			continue
		}
		if !samePeerClass(selfDims, dims, e.opts.PeerDimensions) {
			continue
		}
		s := e.buildSeries(byDevice[key], sel, dims, start, end)
		if s.coveredDays == 0 {
			continue
		}
		if e.opts.MinCoverageDays > 0 && s.coveredDays < e.opts.MinCoverageDays {
			continue
		}
		sum += s.total / float64(days)
		n++
	}
	if n == 0 {
		return 0, 0, false
	}
	return sum / float64(n), n, true
}

// samePeerClass 判断两台设备算不算「同类」。
//
// 维度取值两边都有才作区分依据；有一边缺这个维度 → 该维度不作区分（宁可
// 多收几台进池，也不要把不同型号的设备混在一起当同类）。
func samePeerClass(a, b map[string]string, dims []string) bool {
	for _, key := range dims {
		av, aok := a[key]
		bv, bok := b[key]
		if !aok || !bok {
			continue
		}
		if av != bv {
			return false
		}
	}
	return true
}

// medianBaseline 滚动中位数基线：本台设备历史里各段等长窗口日均的中位数。
//
// 抗单次异常尖峰 —— 某一天突然多采了一百条，不该把基线抬上去。
func (e *Evaluator) medianBaseline(ctx *evalCtx, sel *SelectorExpr, days int) (float64, int, bool) {
	histStart, ok := earliestDay(ctx.deviceFacts)
	if !ok {
		return 0, 0, false
	}
	evalDay := dayOf(ctx.evalTime)
	var values []float64
	for k := 1; ; k++ {
		end := evalDay.AddDate(0, 0, -k*days)
		start := end.AddDate(0, 0, -(days - 1))
		if start.Before(histStart) {
			break
		}
		s := e.buildSeries(ctx.deviceFacts, sel, e.deviceDims(ctx.deviceKey), start, end)
		if s.coveredDays == 0 {
			continue
		}
		values = append(values, s.total/float64(days))
	}
	if len(values) == 0 {
		return 0, 0, false
	}
	return median(values), len(values), true
}

// median 取中位数（偶数个取中间两个的平均）。
func median(values []float64) float64 {
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	n := len(sorted)
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}

// buildSeries 把事实行汇成窗口内的日级序列。
func (e *Evaluator) buildSeries(facts []ingest.FactRow, sel *SelectorExpr, deviceDims map[string]string, start, end time.Time) series {
	s := series{days: windowDayList(start, end)}
	idx := make(map[time.Time]int, len(s.days))
	for i := range s.days {
		idx[s.days[i].day] = i
	}
	for _, f := range facts {
		if f.Metric != sel.Metric {
			continue
		}
		i, ok := idx[dayOf(f.TS)]
		if !ok {
			continue
		}
		if !matchDimensions(sel.Matchers, f, deviceDims) {
			continue
		}
		s.days[i].sum += f.Value
		s.days[i].rows++
		s.total += f.Value
		s.rows++
		s.refs = append(s.refs, refEntry{ts: f.TS, ref: f.RowRef.String()})
	}
	sort.Slice(s.refs, func(i, j int) bool {
		if s.refs[i].ts.Equal(s.refs[j].ts) {
			return s.refs[i].ref < s.refs[j].ref
		}
		return s.refs[i].ts.Before(s.refs[j].ts)
	})
	for _, p := range s.days {
		if p.rows > 0 {
			s.coveredDays++
		}
	}
	return s
}

// matchDimensions 判断事实行是否满足选择器的维度匹配条件。
//
// 维度取值先看行内维度（模板改写拆出来的），行里没有再看设备维度（台账里
// 的科室、型号、台账状态）。两处都没有 → 不匹配：宁可取不到数据，也不要
// 「按默认值算」。
func matchDimensions(ms []Matcher, f ingest.FactRow, deviceDims map[string]string) bool {
	for _, m := range ms {
		v, ok := f.Dims[m.Key]
		if !ok {
			v, ok = deviceDims[m.Key]
		}
		if !ok || v != m.Value {
			return false
		}
	}
	return true
}

// deviceDims 取某台设备的维度表。
func (e *Evaluator) deviceDims(entityKey string) map[string]string {
	if e.opts.DeviceDims == nil {
		return nil
	}
	return e.opts.DeviceDims[entityKey]
}

// trailingBelowDays 连续低于阈值线的天数。
//
// 从窗口末尾（评估日）往回数：**遇到没有流水的一天就停** —— 数据缺失
// 不等于「这天没使用」，不能当成「低于阈值线」。这与整体「没采到 ≠ 零」
// 的口径一致。
func trailingBelowDays(s series, end time.Time, line float64) int {
	count := 0
	for i := len(s.days) - 1; i >= 0; i-- {
		p := s.days[i]
		if p.rows == 0 {
			break
		}
		if p.sum >= line {
			break
		}
		count++
	}
	return count
}

// maxDaySum 窗口内单日最大用量。
func maxDaySum(s series) float64 {
	best := math.Inf(-1)
	for _, p := range s.days {
		if p.rows == 0 {
			continue
		}
		if p.sum > best {
			best = p.sum
		}
	}
	if math.IsInf(best, -1) {
		return 0
	}
	return best
}

// minDaySum 窗口内单日最小用量。
func minDaySum(s series) float64 {
	best := math.Inf(1)
	for _, p := range s.days {
		if p.rows == 0 {
			continue
		}
		if p.sum < best {
			best = p.sum
		}
	}
	if math.IsInf(best, 1) {
		return 0
	}
	return best
}

// pickRefs 取证据行引用：被判定窗口取最近几行，参照窗口取最早几行。
func pickRefs(s series, max int, latest bool) []string {
	if max <= 0 {
		max = 8
	}
	if len(s.refs) == 0 {
		return nil
	}
	if len(s.refs) <= max {
		out := make([]string, 0, len(s.refs))
		for _, r := range s.refs {
			out = append(out, r.ref)
		}
		return out
	}
	out := make([]string, 0, max)
	if latest {
		for _, r := range s.refs[len(s.refs)-max:] {
			out = append(out, r.ref)
		}
		return out
	}
	for _, r := range s.refs[:max] {
		out = append(out, r.ref)
	}
	return out
}

// windowOf 按评估时点算出窗口起止（自然日对齐，含首含尾）。
func windowOf(evalTime time.Time, days int) (time.Time, time.Time) {
	end := dayOf(evalTime)
	start := end.AddDate(0, 0, -(days - 1))
	return start, end
}

// windowDayList 列出一个窗口内的全部自然日（升序）。
func windowDayList(start, end time.Time) []dayPoint {
	out := make([]dayPoint, 0, 1)
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		out = append(out, dayPoint{day: d})
	}
	return out
}

// dayOf 取 UTC 自然日。
func dayOf(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

// earliestDay 取一批事实行的最早自然日。
func earliestDay(facts []ingest.FactRow) (time.Time, bool) {
	var earliest time.Time
	found := false
	for _, f := range facts {
		d := dayOf(f.TS)
		if !found || d.Before(earliest) {
			earliest = d
			found = true
		}
	}
	return earliest, found
}

// durationDays 把时长折算成自然日天数。
//
// 不足一天按一天算（30d 与 720h 都是 30 天）；36h 算 2 天 —— 窗口按
// 自然日对齐，没有「半日」这个概念。
func durationDays(d *DurationLiteral) int {
	if d == nil {
		return 0
	}
	ms := d.Value * unitMillis(d.Unit)
	days := int(math.Ceil(ms / (24 * 3600 * 1000)))
	if days < 1 {
		days = 1
	}
	return days
}

// unitMillis 时间单位折算成毫秒。
func unitMillis(unit string) float64 {
	switch unit {
	case "ms":
		return 1
	case "s":
		return 1000
	case "m":
		return 60 * 1000
	case "h":
		return 3600 * 1000
	case "d":
		return 24 * 3600 * 1000
	case "w":
		return 7 * 24 * 3600 * 1000
	default:
		return 0
	}
}
