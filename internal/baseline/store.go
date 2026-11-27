package baseline

import (
	"context"
	"sort"
	"time"

	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/store"
)

// Request 自身同期基线的取数请求。
//
// 与 Options 的区别：Request 是**面向取数**的（要从库里捞哪一段），
// Options 是**面向计算**的（怎么算）。两者分开，命令行、界面、规则引擎
// 三个入口才能共用同一套算法。
type Request struct {
	// EntityKey 权威实体键（资产台账 asset_no）。
	EntityKey string
	// Metric 指标名（缺省 usage_count）。
	Metric string
	// Source 来源标识（缺省不限）。
	Source string
	// EvalTime 评估时点；零值取该设备最近一条事实的时间。
	EvalTime time.Time
	// WindowDays 近期窗口天数；基线窗口与之等长。
	WindowDays int
	// Denominator 日均分母口径。
	Denominator Denominator
	// Alignment 基线窗口对齐方式。
	Alignment Alignment
	// MinSampleDays 基线最少有效采样日；0 = 不设下限。
	MinSampleDays int
	// MaxGapDays 基线允许的最长连续缺口天数；0 = 不限制。
	MaxGapDays int
	// Threshold 闲置阈值比例。
	Threshold float64
}

// options 把请求转成计算参数。
func (r Request) options(evalTime time.Time) Options {
	return Options{
		Metric:        r.Metric,
		Source:        r.Source,
		WindowDays:    r.WindowDays,
		Denominator:   r.Denominator,
		Alignment:     r.Alignment,
		MinSampleDays: r.MinSampleDays,
		MaxGapDays:    r.MaxGapDays,
		Threshold:     r.Threshold,
		EvalTime:      evalTime,
	}
}

// SelfBaseline 从事实库取窗口内的事实行，算出一台设备的自身同期基线。
//
// 取数有三条讲究：
//
//  1. **按设备 + 指标 + 窗口取**：不同来源的同一指标不混算，口径分区与
//     接入层一致。
//  2. **窗口两端要问到**：除了窗口内的行，还要单独问一句「这台设备最早
//     与最晚一条流水在什么时候」—— 没有它就分不清「这段没数据」与
//     「这段设备还没开始用」。
//  3. **取数失败要看得见**：库读不出来时把错误原样带回去，不把空结果
//     当成「设备没用过」。
func SelfBaseline(ctx context.Context, st store.Store, req Request) (Result, error) {
	opts := req.options(time.Time{})
	if opts.Metric == "" {
		opts.Metric = MetricUsageCount
	}
	if opts.WindowDays <= 0 {
		opts.WindowDays = 30
	}
	opts.Denominator = normalizeOptions(opts).Denominator
	opts.Alignment = normalizeOptions(opts).Alignment

	// 评估时点：没给就取该设备最近一条事实的时间。
	if req.EvalTime.IsZero() {
		latest, ok, err := st.LatestUsage(ctx, req.EntityKey)
		if err != nil {
			return Result{}, err
		}
		if !ok {
			// 这台设备库里一行流水都没有：直接给一个「窗口无数据」的结论，
			// 不去查空窗口。
			res := Result{
				Algorithm:   AlgorithmSelfPrevWindow,
				Metric:      opts.Metric,
				Source:      opts.Source,
				Denominator: opts.Denominator,
				Alignment:   opts.Alignment,
				Threshold:   opts.Threshold,
				Planned:     BaselineWindow(RecentWindow(time.Time{}, opts.WindowDays), opts.WindowDays, opts.Alignment),
			}
			res.Usable = false
			res.Reason = "该设备在事实库里没有任何流水，无法计算同期基线"
			return res, nil
		}
		opts.EvalTime = latest.TS
	}

	recent := RecentWindow(opts.EvalTime, opts.WindowDays)
	planned := BaselineWindow(recent, opts.WindowDays, opts.Alignment)

	// 数据可用范围：最早一条 + 最晚一条。
	avail := Availability{}
	first, err := st.Query(ctx, store.Query{
		EntityKey: req.EntityKey,
		Metric:    opts.Metric,
		Limit:     1,
	})
	if err != nil {
		return Result{}, err
	}
	if len(first) > 0 {
		avail.Earliest = DayOf(first[0].TS)
		avail.Known = true
	}
	latest, ok, err := st.LatestUsage(ctx, req.EntityKey)
	if err != nil {
		return Result{}, err
	}
	if ok {
		avail.Latest = DayOf(latest.TS)
		avail.Known = true
	}
	opts.Availability = avail

	// 窗口内的事实行。To 是含端点的，所以要退 1 毫秒，别把窗口外的那一天
	// 捞进来。
	facts, err := st.Query(ctx, store.Query{
		EntityKey: req.EntityKey,
		Metric:    opts.Metric,
		From:      planned.Start,
		To:        recent.End.Add(-time.Millisecond),
	})
	if err != nil {
		return Result{}, err
	}
	res := Compute(facts, opts)
	res.AssetNo = req.EntityKey
	return res, nil
}

// SelfBaselineAll 对事实库里每台设备分别算基线。
//
// 每台设备各算各的可用范围：一台新装设备的数据从上周才开始，不能让
// 另一台老设备的起点把它的窗口「撑」成完整的样子。
func SelfBaselineAll(ctx context.Context, st store.Store, req Request) ([]Result, error) {
	opts := req.options(time.Time{})
	if opts.Metric == "" {
		opts.Metric = MetricUsageCount
	}
	if opts.WindowDays <= 0 {
		opts.WindowDays = 30
	}
	normalized := normalizeOptions(opts)
	opts.Denominator = normalized.Denominator
	opts.Alignment = normalized.Alignment

	// 先取全库事实（限量，避免把库拉爆），再按设备分组。
	//
	// 来源过滤在本地做：存储层的查询条件只有设备 / 指标 / 时间窗，
	// 口径分区（指标 + 来源）由计算层统一管，两处不各写一套。
	facts, err := st.Query(ctx, store.Query{Metric: opts.Metric})
	if err != nil {
		return nil, err
	}
	grouped := map[string][]ingest.FactRow{}
	for _, f := range facts {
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
		group := grouped[k]
		o := opts
		if o.EvalTime.IsZero() {
			o.EvalTime = latestTS(sortFacts(group))
		}
		res := Compute(group, o)
		res.Algorithm = AlgorithmSelfPrevWindow
		res.AssetNo = k
		out = append(out, res)
	}
	return out, nil
}
