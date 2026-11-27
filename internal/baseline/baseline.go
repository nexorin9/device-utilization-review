// Package baseline 算设备使用强度的「同期基线」。
//
// 为什么需要这一层：「这台设备最近用得少」这句话本身没有意义 ——
// 少是跟谁比？跟它自己上一段同期比，还是跟同型号的机器比？「同期基线」
// 就是回答这个「跟谁比」的问题。没有基线，闲置判定就只是「最近数量少了」，
// 设备科问一句「少了多少算闲置」就答不上来。
//
// 本条（1/4）落**自身同期基线**：跟本台设备上一段星期构成完全一致的等长
// 窗口比。同类设备同期在 id 34，滚动中位数在 id 35，三算法横向对比在
// id 36。
//
// 三条纪律：
//
//  1. **基线窗口必须能解释**。基线不是「一个数」，是「哪一段时间、按什么
//     分母、缺了哪几天」—— 这四样都要进依据，否则设备科问「这个数怎么
//     来的」没人答得上来。
//  2. **采集缺口不冒充闲置**。缺采样的日子要么不进分母（默认），要么按 0
//     进分母（另一种口径，由设备科书面选定）；但**任何一种口径下**，
//     缺口的天数与最长连续缺口都要写进依据。
//  3. **算两次必须一模一样**。同一份事实行两次计算逐位一致 —— 基线是
//     判定的参照系，参照系飘了，结论就没法复现、没法回放。
package baseline

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"device-utilization-review/internal/ingest"
)

// 算法名。与 internal/rules/ruleset 的基线算法登记表同名 ——
// 规则 YAML 里写的就是这个名字，两处必须对得上。
const (
	// AlgorithmSelfPrevWindow 自身同期基线。
	AlgorithmSelfPrevWindow = "self_prev_window"
)

// Denominator 日均的分母口径。
type Denominator string

const (
	// DenominatorValidDays 分母 = 窗口内有采样的天数（缺采样的日子不进分母，
	// 但逐日打标写进依据）。
	//
	// 为什么默认是它：采集缺口是**数据问题**，不是设备闲置。缺口按 0 计入
	// 分母，基线就被缺口拖低 —— 缺口越大，结论越「像闲置」，方向正好反了。
	DenominatorValidDays Denominator = "valid_days"

	// DenominatorNaturalDays 分母 = 窗口自然天数（缺采样的日子按 0 计入分母）。
	//
	// 更保守的一种口径：采集越差基线越低。设备科要「宁可多报也不漏报」时
	// 选它。两种口径由设备科书面选定，产品不替科室选。
	DenominatorNaturalDays Denominator = "natural_days"
)

// Alignment 基线窗口与近期窗口的对齐方式。
type Alignment string

const (
	// AlignmentWeekday 星期几逐日对齐（默认）。
	//
	// 基线窗口往前推 7×⌈N/7⌉ 天，于是近 30 天里的每个周一，恰好对上基线
	// 窗口里的某个周一 —— 工作日与周末的使用量差异不会被算成「闲置」。
	// 设备一周七天的工作量本来就不一样，拿混了星期的两段比，基线天生偏低。
	AlignmentWeekday Alignment = "weekday"

	// AlignmentAdjacent 紧邻的上一段等长窗口（不做星期几对齐）。
	//
	// 与窄口径直算（internal/verdict）同口径，留着做对照：同一份数据，
	// 两种对齐方式差多少，一眼能看出来。
	AlignmentAdjacent Alignment = "adjacent"
)

// Options 计算参数。
type Options struct {
	// Metric 指标名（缺省 usage_count）。
	Metric string
	// Source 来源标识（缺省不限；同一指标不同来源不混算）。
	Source string
	// WindowDays 近期窗口天数；基线窗口与之等长。
	WindowDays int
	// Denominator 日均分母口径（缺省 valid_days）。
	Denominator Denominator
	// Alignment 基线窗口对齐方式（缺省 weekday）。
	Alignment Alignment
	// MinSampleDays 基线窗口内至少要有多少个有效采样日；不足则基线不可用。
	// 0 = 不设下限。
	MinSampleDays int
	// MaxGapDays 基线窗口内允许的最长连续采集缺口天数；超过则基线不可用。
	// 0 = 不限制。
	MaxGapDays int
	// Threshold 闲置阈值比例（基线 × 阈值 = 阈值线）。
	Threshold float64
	// EvalTime 评估时点；零值取事实行的最大时间。
	EvalTime time.Time
	// Availability 该设备的数据可用范围。
	//
	// 已知（Known=true）时用它判断基线窗口两端是否被截断；未知时退回到
	// 「传入的事实行覆盖到的范围」推断。
	Availability Availability
}

// Availability 设备的数据可用范围（最早 / 最晚一条事实所在的自然日）。
//
// 为什么单独有它：光看窗口内的事实行，分不清「这段没数据」与「这段设备
// 还没开始用」—— 前者是采集问题，后者是新装设备。拿这个区别去做窗口
// 截断判断，才不会把新装设备的基线窗口硬撑成一段没数据的假完整窗口。
type Availability struct {
	// Earliest 最早一条事实所在的自然日。
	Earliest time.Time
	// Latest 最晚一条事实所在的自然日。
	Latest time.Time
	// Known 可用范围是否已知。
	Known bool
}

// DefaultOptions 返回基线计算的默认参数。
func DefaultOptions() Options {
	return Options{
		Metric:        MetricUsageCount,
		WindowDays:    30,
		Denominator:   DenominatorValidDays,
		Alignment:     AlignmentWeekday,
		MinSampleDays: 0,
		MaxGapDays:    7,
		Threshold:     0.3,
	}
}

// MetricUsageCount 默认指标名：使用台次。
const MetricUsageCount = "usage_count"

// Result 自身同期基线的计算结果。
//
// 结论与依据都在这里：谁说这个基线是 3.2，答案就在 ValidDays / MissingDays
// / Denominator / Window 这几个字段里。
type Result struct {
	// AssetNo 权威实体键（台账资产编号）。
	AssetNo string
	// DeviceCode 厂商侧设备编号（回显用；由调用方按台账别名回填）。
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

	// Recent 近期窗口统计。
	Recent WindowStats
	// Baseline 基线窗口统计。
	Baseline WindowStats
	// Planned 计划中的基线窗口（截断前）。
	Planned Window

	// Truncated 基线窗口是否被截断（设备的数据覆盖不到窗口的两端）。
	Truncated bool
	// TruncatedStart 截断后的窗口起点（零值 = 未截断起点）。
	TruncatedStart time.Time
	// TruncatedEnd 截断后的窗口终点（零值 = 未截断终点）。
	TruncatedEnd time.Time

	// AlignmentPreserved 截断之后，基线窗口与近期窗口的星期几配对是否
	// 仍然成立（仅对 weekday 对齐有意义）。
	AlignmentPreserved bool

	// BaselineDailyAvg 基线日均。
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

// Compute 算一台设备的自身同期基线。
//
// facts 是这台设备的**全部**事实行（近期窗口、基线窗口、更早的都算进来）：
// 窗口两端有没有数据可看，靠的就是窗口之外的事实行 —— 只有窗口内的行，
// 就分不清「这段没数据」和「这段设备还没开始用」。
//
// 计算是确定性的：事实行按（时间, 来源, 行号, 指标, 量值）排序后逐条累加，
// 同一份输入两次算出来的浮点结果逐位一致。
func Compute(facts []ingest.FactRow, opts Options) Result {
	opts = normalizeOptions(opts)

	filtered := filterFacts(facts, opts.Metric, opts.Source)
	sorted := sortFacts(filtered)

	res := Result{
		Algorithm:   AlgorithmSelfPrevWindow,
		Metric:      opts.Metric,
		Source:      opts.Source,
		Denominator: opts.Denominator,
		Alignment:   opts.Alignment,
		Threshold:   opts.Threshold,
	}
	if len(sorted) > 0 {
		res.AssetNo = sorted[0].EntityKey
	}

	evalTime := opts.EvalTime
	if evalTime.IsZero() {
		evalTime = latestTS(sorted)
	}
	res.EvalTime = evalTime

	days := opts.WindowDays
	recent := RecentWindow(evalTime, days)
	planned := BaselineWindow(recent, days, opts.Alignment)
	res.Planned = planned

	// 窗口两端截断：设备的数据覆盖不到计划窗口的两端时，把窗口收到
	// 实际有数据的范围。截断了就必须记下来 —— 拿一段短窗口当整段用，
	// 结论看着有基线，其实比的不是同一段时间。
	avail := opts.Availability
	if !avail.Known && len(sorted) > 0 {
		avail = Availability{
			Earliest: DayOf(firstTS(sorted)),
			Latest:   DayOf(latestTS(sorted)),
			Known:    true,
		}
	}
	effStart, effEnd := planned.Start, planned.End
	if avail.Known {
		// 起点截断：设备的第一条流水落在窗口**之内** —— 说明它确实是
		// 「窗口没覆盖到设备的全历史」，窗口要收到它的起点。
		// 设备第一条流水在窗口之后（整段没数据）不算截断：那是「这段没有
		// 流水」，窗口保持完整，缺的天数由覆盖率表达 —— 两件事不能混。
		if avail.Earliest.After(effStart) && avail.Earliest.Before(effEnd) {
			effStart = avail.Earliest
			res.Truncated = true
			if opts.Alignment == AlignmentWeekday {
				// 截断只砍整周：把起点挪到与近期窗口同一星期几的那一天，
				// 保住「同期」的对齐。砍到一半的星期会把工作日与周末的比例
				// 搅乱 —— 基线看着有值，其实比的不是同一段时间。
				effStart = AlignStartToWeekday(effStart, recent.Start)
			}
			res.TruncatedStart = effStart
		}
		// 终点截断：设备最后一条流水落在窗口之内（提前停报）。
		if last := avail.Latest.AddDate(0, 0, 1); last.Before(effEnd) && last.After(effStart) {
			effEnd = last
			res.Truncated = true
			res.TruncatedEnd = effEnd
		}
	}
	baselineWindow := Window{Start: effStart, End: effEnd}
	if !baselineWindow.End.After(baselineWindow.Start) {
		baselineWindow = Window{Start: effStart, End: effStart}
	}
	if opts.Alignment == AlignmentWeekday {
		res.AlignmentPreserved = AlignmentKept(recent, baselineWindow)
	}

	// 近期窗口不截断：近期缺采就是「数据不全」（R7），由覆盖率与有效天数
	// 表达，不该悄悄把窗口缩短 —— 缩短了看不出来。
	res.Baseline = summarize(baselineWindow, sorted, opts)
	res.Recent = summarize(recent, sorted, opts)

	// 分母口径决定日均的分母。
	res.BaselineDailyAvg = res.Baseline.DailyAverage(opts.Denominator)
	res.RecentAvg = res.Recent.DailyAverage(opts.Denominator)
	res.ThresholdLine = res.BaselineDailyAvg * opts.Threshold

	switch {
	case res.Baseline.NaturalDays == 0:
		res.Usable = false
		res.Reason = fmt.Sprintf("基线窗口内没有任何可观测日期（计划窗口 %s ~ %s，该设备在该段无流水）",
			planned.Start.Format(DateLayout), planned.End.AddDate(0, 0, -1).Format(DateLayout))
		res.clearBaseline()
		return res
	case res.Baseline.ValidDays == 0:
		res.Usable = false
		res.Reason = fmt.Sprintf("基线窗口 %s ~ %s 无任何采样（自然 %d 天，有效 0 天）",
			baselineWindow.Start.Format(DateLayout), baselineWindow.End.AddDate(0, 0, -1).Format(DateLayout),
			res.Baseline.NaturalDays)
		res.clearBaseline()
		return res
	case res.Truncated && opts.Alignment == AlignmentWeekday && res.Baseline.NaturalDays < MinAlignedDays:
		// 截断后不满一个完整星期：每个星期几各出现不到一次，日均天然偏斜，
		// 比出来的不是同期。宁可判基线不可用，也不给一条歪掉的参照系。
		res.Usable = false
		res.Reason = fmt.Sprintf("同期周期不足：可用数据只覆盖 %d 天，不足一个完整星期（%d 天），算不出可比的同时期基线",
			res.Baseline.NaturalDays, MinAlignedDays)
		res.clearBaseline()
		return res
	case opts.MinSampleDays > 0 && res.Baseline.ValidDays < opts.MinSampleDays:
		res.Usable = false
		res.Reason = fmt.Sprintf("基线样本不足：有效采样 %d 天 < 最低 %d 天（窗口 %s ~ %s，缺 %d 天）",
			res.Baseline.ValidDays, opts.MinSampleDays,
			baselineWindow.Start.Format(DateLayout), baselineWindow.End.AddDate(0, 0, -1).Format(DateLayout),
			res.Baseline.MissingDays)
		res.clearBaseline()
		return res
	case opts.MaxGapDays > 0 && res.Baseline.MaxGapDays > opts.MaxGapDays:
		res.Usable = false
		res.Reason = fmt.Sprintf("基线窗口存在连续 %d 天采集缺口（上限 %d 天；节假日停采也会这样）",
			res.Baseline.MaxGapDays, opts.MaxGapDays)
		res.clearBaseline()
		return res
	}

	res.Usable = true
	res.Reason = res.basis()
	return res
}

// clearBaseline 基线不可用时把基线值与阈值线清零。
//
// 不可用的基线必须**看不出像个可用数字**：留着数字，下游一个不小心的
// 比较就会拿它当阈值线用 —— 拿一段没数据的窗口算出来的「基线 0」去比
// 「近期日均」，结果是每台设备都判闲置。
func (r *Result) clearBaseline() {
	r.BaselineDailyAvg = 0
	r.ThresholdLine = 0
}

// ComputeAll 对多台设备分别算基线。
//
// facts 可以混着多台设备：按实体键分组后各算各的。结果按资产编号升序，
// 同一份输入两次算出来的顺序也一样。
func ComputeAll(facts []ingest.FactRow, opts Options) []Result {
	opts = normalizeOptions(opts)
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
	out := make([]Result, 0, len(keys))
	for _, k := range keys {
		out = append(out, Compute(grouped[k], opts))
	}
	return out
}

// basis 拼一句依据：基线是多少、按什么口径、缺了哪几天。
//
// 这一句要能直接进证据链 —— 设备科问「这个 3.2 怎么来的」，
// 答案就该在这一句里。
func (r Result) basis() string {
	var b strings.Builder
	b.WriteString("自身同期基线 ")
	fmt.Fprintf(&b, "%.4g", r.BaselineDailyAvg)
	b.WriteString("（")
	b.WriteString(r.Baseline.Window.String())
	b.WriteString("，有效采样 ")
	fmt.Fprintf(&b, "%d/%d 天", r.Baseline.ValidDays, r.Baseline.NaturalDays)
	if r.Baseline.MissingDays > 0 {
		fmt.Fprintf(&b, "，缺 %d 天", r.Baseline.MissingDays)
	}
	if r.Baseline.MaxGapDays > 0 {
		fmt.Fprintf(&b, "，最长连续缺口 %d 天", r.Baseline.MaxGapDays)
	}
	b.WriteString("，分母口径 ")
	b.WriteString(string(r.Denominator))
	if r.Truncated {
		b.WriteString("，窗口已截断")
		if r.Alignment == AlignmentWeekday {
			if r.AlignmentPreserved {
				b.WriteString("（已保住星期几对齐）")
			} else {
				b.WriteString("（星期几对齐未保住）")
			}
		}
	}
	b.WriteString("）")
	return b.String()
}

// Basis 返回这条基线的依据句（可直接写进证据链）。
func (r Result) Basis() string {
	if !r.Usable {
		return "基线不可用：" + r.Reason
	}
	return r.basis()
}

// normalizeOptions 补齐缺省参数。
func normalizeOptions(opts Options) Options {
	if strings.TrimSpace(opts.Metric) == "" {
		opts.Metric = MetricUsageCount
	}
	if opts.WindowDays <= 0 {
		opts.WindowDays = 30
	}
	switch opts.Denominator {
	case DenominatorValidDays, DenominatorNaturalDays:
	default:
		opts.Denominator = DenominatorValidDays
	}
	switch opts.Alignment {
	case AlignmentWeekday, AlignmentAdjacent:
	default:
		opts.Alignment = AlignmentWeekday
	}
	return opts
}

// filterFacts 按指标与来源过滤事实行。
func filterFacts(facts []ingest.FactRow, metric, source string) []ingest.FactRow {
	out := make([]ingest.FactRow, 0, len(facts))
	for _, f := range facts {
		if metric != "" && f.Metric != metric {
			continue
		}
		if source != "" && f.Source != source {
			continue
		}
		out = append(out, f)
	}
	return out
}

// sortFacts 按（时间, 来源, 行号, 指标, 量值）排序。
//
// 排序不只是为了输出稳定 —— 浮点加法不满足结合律，先加哪一条会改变末位。
// 排序固定了，累加顺序就固定了，两次计算逐位一致。
func sortFacts(facts []ingest.FactRow) []ingest.FactRow {
	out := append([]ingest.FactRow(nil), facts...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if !a.TS.Equal(b.TS) {
			return a.TS.Before(b.TS)
		}
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		if a.RowRef.Line != b.RowRef.Line {
			return a.RowRef.Line < b.RowRef.Line
		}
		if a.Metric != b.Metric {
			return a.Metric < b.Metric
		}
		return a.Value < b.Value
	})
	return out
}

// firstTS 取最早的一条事实时间。
func firstTS(facts []ingest.FactRow) time.Time {
	if len(facts) == 0 {
		return time.Time{}
	}
	return facts[0].TS
}

// latestTS 取最晚的一条事实时间。
func latestTS(facts []ingest.FactRow) time.Time {
	var latest time.Time
	for _, f := range facts {
		if f.TS.After(latest) {
			latest = f.TS
		}
	}
	return latest
}
