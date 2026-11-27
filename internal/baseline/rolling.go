package baseline

// 滚动中位数基线（rolling_median）。
//
// 为什么要有第三种基线：自身同期只比**一段**，同类设备同期比的是**横截面**。
// 两种都比完后还剩一个盲区 —— 一台设备的历史里有一段特别高（某次集中体检、
// 某次设备升级后的密集使用），自身同期刚好撞上那段，基线就被抬起来，
// 「比掉三成」永远不成立，这台真闲置的设备就永远出不了清单。
//
// 滚动中位数的做法：**取近 N 段等长窗口，各自算日均，再取这些日均的中位数**。
// 中位数不是平均值 —— 一段异常尖峰能把平均值抬上去，抬不动中位数。
// 这也是「抗单点异常」这句话的具体含义。
//
// 三条纪律：
//
//  1. **窗口数由设备科定**（WindowCount，可配）：取 3 段还是 5 段，
//     参照系就宽窄不同。产品给缺省，不替科室选最终值。
//  2. **没有数据的窗口不进中位数**：窗口内一天都没采到 = 这段没数据，
//     不是「这段用量是 0」。把 0 塞进中位数，基线会被采集缺口拖低 ——
//     缺口越大结论越像闲置，方向正好反了。
//  3. **算两次必须一模一样**：事实行排序固定、窗口顺序固定、中位数排序
//     固定，同一份输入两次算出来的浮点结果逐位一致。

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"device-utilization-review/internal/ingest"
)

// AlgorithmRollingMedian 滚动中位数基线算法名。
//
// 与 internal/rules/ruleset 的基线算法登记表同名 —— 规则 YAML 里写的就是
// 这个名字，两处必须对得上。
const AlgorithmRollingMedian = "rolling_median"

// 滚动中位数基线的缺省参数。
const (
	// DefaultRollingWindowCount 缺省取近几段等长窗口。
	//
	// 为什么是 3：三段是「够看出中位数」的最小段数（两段取中位数等于取平均，
	// 一段等于自身同期，白绕一圈）；再多则越往前的段越旧，跟「近期」的
	// 相关性越弱 —— 设备科要更宽的参照系时在规则里显式指定窗口数。
	DefaultRollingWindowCount = 3

	// DefaultRollingMinWindows 至少要有几段窗口有数据才出基线。
	//
	// 为什么是 2：只有一段有数据时，中位数就是那一段，等于退化成自身同期，
	// 那就没有抗单点异常的意义了 —— 与其给一个看起来是滚动中位数的值，
	// 不如直接说「历史不够，算不出滚动中位数」。
	DefaultRollingMinWindows = 2

	// MaxRollingWindowCount 窗口数上限。
	//
	// 上限不是技术限制，是口径限制：取几十段窗口，每段都要有数据才有资格
	// 参与中位数，而早期的采集往往更稀 —— 窗口开太大，进去的多半是空段，
	// 参照系反而变窄。
	MaxRollingWindowCount = 12
)

// RollingOptions 滚动中位数基线的计算参数。
type RollingOptions struct {
	// Options 窗口、分母、阈值等共用参数（与自身同期基线同一套口径）。
	Options
	// WindowCount 取近几段等长窗口（缺省 DefaultRollingWindowCount）。
	WindowCount int
	// MinWindows 至少要有几段窗口有数据才出基线（缺省 DefaultRollingMinWindows）。
	MinWindows int
}

// DefaultRollingOptions 返回滚动中位数基线的默认参数。
func DefaultRollingOptions() RollingOptions {
	return RollingOptions{
		Options:     DefaultOptions(),
		WindowCount: DefaultRollingWindowCount,
		MinWindows:  DefaultRollingMinWindows,
	}
}

// RollingWindow 一段参与滚动中位数的窗口。
type RollingResultWindow struct {
	// Window 窗口范围。
	Window Window
	// DailyAvg 该窗口的日均（按同一分母口径）。
	DailyAvg float64
	// ValidDays 有采样的天数。
	ValidDays int
	// NaturalDays 窗口自然天数。
	NaturalDays int
	// MissingDays 没有采样的天数。
	MissingDays int
	// MaxGapDays 最长连续采集缺口天数。
	MaxGapDays int
	// Usable 这段窗口有没有资格参与中位数。
	Usable bool
	// Reason 不参与中位数的原因（进依据）。
	Reason string
}

// RollingResult 一台设备的滚动中位数基线结果。
//
// 结论与依据都在这里：取了几段、哪几段进了中位数、每段日均多少、中位数
// 多少、阈值线在哪 —— 设备科问「这个 4.7 怎么来的」，答案就在这些字段里。
type RollingResult struct {
	// AssetNo 权威实体键（台账资产编号）。
	AssetNo string
	// DeviceCode 厂商侧设备编号（回显用）。
	DeviceCode string
	// Algorithm 算法名。
	Algorithm string
	// Metric 指标名。
	Metric string
	// Source 来源标识（空 = 不限）。
	Source string
	// Denominator 分母口径。
	Denominator Denominator
	// Alignment 对齐方式。
	Alignment Alignment
	// Threshold 阈值比例。
	Threshold float64
	// EvalTime 评估时点。
	EvalTime time.Time
	// WindowCount 计划取几段窗口。
	WindowCount int

	// Recent 近期窗口统计。
	Recent WindowStats
	// Windows 逐段窗口的统计（按时间从近到远）。
	Windows []RollingResultWindow
	// UsedWindows 参与中位数的窗口段数。
	UsedWindows int

	// BaselineDailyAvg 滚动中位数基线日均。
	BaselineDailyAvg float64
	// ThresholdLine 阈值线 = 基线日均 × 阈值。
	ThresholdLine float64
	// RecentAvg 近期日均（按同一分母口径算，便于与基线直接比）。
	RecentAvg float64

	// Usable 基线能不能用；false 时不得据此出闲置结论。
	Usable bool
	// Reason 不可用或降级的原因（进依据）。
	Reason string
}

// RollingWindows 取近期窗口之前的 count 段等长窗口（从近到远）。
//
// weekday 对齐（默认）：每段窗口的起点都落在与近期窗口**同一个星期几**的
// 日子上，于是每段窗口里的工作日 / 周末比例一致 —— 拿工作日多的那段去比
// 周末多的那段，比出来的是日历不是用量。
//
// adjacent 对齐：紧邻往前排的等长窗口，不做星期几对齐。
func RollingWindows(recent Window, windowDays, count int, align Alignment) []Window {
	if windowDays <= 0 {
		windowDays = recent.Days()
	}
	if windowDays <= 0 {
		windowDays = 30
	}
	if count <= 0 {
		count = DefaultRollingWindowCount
	}
	shift := windowDays
	if align == AlignmentWeekday {
		shift = 7 * ((windowDays + 6) / 7)
	}
	out := make([]Window, 0, count)
	for i := 0; i < count; i++ {
		start := recent.Start.AddDate(0, 0, -(i+1)*shift)
		out = append(out, Window{Start: start, End: start.AddDate(0, 0, windowDays)})
	}
	return out
}

// ComputeRolling 算一台设备的滚动中位数基线。
//
// facts 是这台设备的**全部**事实行（近期窗口、更早的都算进来）：窗口够不够
// 长、有没有数据，靠的就是窗口之外的事实行。
//
// 计算是确定性的：事实行按（时间, 来源, 行号, 指标, 量值）排序后逐条累加，
// 窗口顺序固定，中位数内部再排一次 —— 同一份输入两次算出来的浮点结果逐位一致。
func ComputeRolling(facts []ingest.FactRow, opts RollingOptions) RollingResult {
	opts = normalizeRollingOptions(opts)

	filtered := filterFacts(facts, opts.Metric, opts.Source)
	sorted := sortFacts(filtered)

	res := RollingResult{
		Algorithm:   AlgorithmRollingMedian,
		Metric:      opts.Metric,
		Source:      opts.Source,
		Denominator: opts.Denominator,
		Alignment:   opts.Alignment,
		Threshold:   opts.Threshold,
		WindowCount: opts.WindowCount,
	}
	if len(sorted) > 0 {
		res.AssetNo = sorted[0].EntityKey
	}

	evalTime := opts.EvalTime
	if evalTime.IsZero() {
		evalTime = latestTS(sorted)
	}
	res.EvalTime = evalTime

	recent := RecentWindow(evalTime, opts.WindowDays)
	res.Recent = summarize(recent, sorted, opts.Options)
	res.RecentAvg = res.Recent.DailyAverage(opts.Denominator)

	// 逐段窗口：先按时间从近到远排好，再逐段算日均。
	windows := RollingWindows(recent, opts.WindowDays, opts.WindowCount, opts.Alignment)
	values := make([]float64, 0, len(windows))
	for _, w := range windows {
		stats := summarize(w, sorted, opts.Options)
		rw := RollingResultWindow{
			Window:      w,
			DailyAvg:    stats.DailyAverage(opts.Denominator),
			ValidDays:   stats.ValidDays,
			NaturalDays: stats.NaturalDays,
			MissingDays: stats.MissingDays,
			MaxGapDays:  stats.MaxGapDays,
		}
		switch {
		case stats.NaturalDays == 0:
			rw.Reason = "窗口为空"
		case stats.ValidDays == 0:
			rw.Reason = "窗口内无采样：这段没数据，不是用量为 0"
		case opts.MinSampleDays > 0 && stats.ValidDays < opts.MinSampleDays:
			rw.Reason = fmt.Sprintf("有效采样 %d 天 < 最低 %d 天", stats.ValidDays, opts.MinSampleDays)
		case opts.MaxGapDays > 0 && stats.MaxGapDays > opts.MaxGapDays:
			rw.Reason = fmt.Sprintf("最长连续缺口 %d 天 > 上限 %d 天", stats.MaxGapDays, opts.MaxGapDays)
		default:
			rw.Usable = true
			values = append(values, rw.DailyAvg)
		}
		res.Windows = append(res.Windows, rw)
	}
	res.UsedWindows = len(values)

	switch {
	case len(values) == 0:
		res.Usable = false
		res.Reason = fmt.Sprintf("近 %d 段窗口里没有一段有可用数据（近期窗口 %s），算不出滚动中位数基线",
			opts.WindowCount, recent.String())
		res.clearRollingBaseline()
		return res
	case len(values) < opts.MinWindows:
		res.Usable = false
		res.Reason = fmt.Sprintf("滚动中位数历史不足：可用窗口 %d 段 < 最低 %d 段（只有一段时中位数等于那一段，等于退化成自身同期）",
			len(values), opts.MinWindows)
		res.clearRollingBaseline()
		return res
	}

	res.BaselineDailyAvg = median(values)
	res.ThresholdLine = res.BaselineDailyAvg * opts.Threshold
	res.Usable = true
	res.Reason = res.basis()
	return res
}

// clearRollingBaseline 基线不可用时把基线值与阈值线清零。
//
// 不可用的基线必须**看不出像个可用数字**：留着数字，下游一个不小心的
// 比较就会拿它当阈值线用。
func (r *RollingResult) clearRollingBaseline() {
	r.BaselineDailyAvg = 0
	r.ThresholdLine = 0
}

// ComputeRollingAll 对多台设备分别算滚动中位数基线。
//
// facts 可以混着多台设备：按实体键分组后各算各的。结果按资产编号升序，
// 同一份输入两次算出来的顺序也一样。
func ComputeRollingAll(facts []ingest.FactRow, opts RollingOptions) []RollingResult {
	opts = normalizeRollingOptions(opts)
	grouped := map[string][]ingest.FactRow{}
	for _, f := range facts {
		if opts.Metric != "" && f.Metric != opts.Metric {
			continue
		}
		if opts.Source != "" && f.Source != opts.Source {
			continue
		}
		grouped[f.EntityKey] = append(grouped[f.EntityKey], f)
	}
	keys := make([]string, 0, len(grouped))
	for k := range grouped {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]RollingResult, 0, len(keys))
	for _, k := range keys {
		out = append(out, ComputeRolling(grouped[k], opts))
	}
	return out
}

// basis 拼一句依据：取了几段、中位数多少、哪几段进了中位数。
func (r RollingResult) basis() string {
	var b strings.Builder
	b.WriteString("滚动中位数基线 ")
	fmt.Fprintf(&b, "%.4g", r.BaselineDailyAvg)
	b.WriteString(fmt.Sprintf("（近 %d 段 %d 天窗口取中位数，%d 段参与", r.WindowCount, r.Recent.Window.Days(), r.UsedWindows))
	for _, w := range r.Windows {
		if !w.Usable {
			continue
		}
		fmt.Fprintf(&b, "，%s 日均 %.4g", w.Window.String(), w.DailyAvg)
	}
	b.WriteString("，分母口径 ")
	b.WriteString(string(r.Denominator))
	b.WriteString("）")
	return b.String()
}

// Basis 返回这条基线的依据句（可直接写进证据链）。
func (r RollingResult) Basis() string {
	if !r.Usable {
		return "基线不可用：" + r.Reason
	}
	return r.basis()
}

// normalizeRollingOptions 补齐缺省参数。
func normalizeRollingOptions(opts RollingOptions) RollingOptions {
	opts.Options = normalizeOptions(opts.Options)
	if opts.WindowCount <= 0 {
		opts.WindowCount = DefaultRollingWindowCount
	}
	if opts.WindowCount > MaxRollingWindowCount {
		opts.WindowCount = MaxRollingWindowCount
	}
	if opts.MinWindows <= 0 {
		opts.MinWindows = DefaultRollingMinWindows
	}
	if opts.MinWindows > opts.WindowCount {
		opts.MinWindows = opts.WindowCount
	}
	return opts
}
