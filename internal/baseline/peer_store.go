package baseline

// 同类设备同期基线的事实库取数路径。
//
// 为什么单独一份：命令行、界面、规则引擎三个入口都要能从事实库算同侪
// 参照。参照值来自**别的设备**的事实行，所以取数不能只捞一台设备 ——
// 要把口径分区（指标 + 来源）内的事实行整批捞出来，再按设备分组。

import (
	"context"
	"sort"
	"time"

	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/store"
)

// PeerRequest 同类设备同期基线的取数请求。
type PeerRequest struct {
	// Request 窗口、分母、阈值等共用参数。
	Request
	// AssetNo 只算这一台设备（留空算全部）。
	AssetNo string
	// Ledger 资产台账（型号与科室的权威来源）。
	Ledger *entity.Ledger
	// ExcludedAssets R6 排除态与已注销设备（不计入参照）。
	ExcludedAssets map[string]bool
	// MinPoolSize 最少参照设备台数。
	MinPoolSize int
	// PeerWindowDays 参照设备的取数窗口天数；0 = 与近期窗口同长。
	PeerWindowDays int
	// TrimQuantile 池内离群截尾分位数。
	TrimQuantile float64
	// PeerMinValidDays 参照设备的最少有效采样日。
	PeerMinValidDays int
}

// peerOptions 把请求转成计算参数。
func (r PeerRequest) peerOptions() PeerOptions {
	return PeerOptions{
		Options: Options{
			Metric:        r.Metric,
			Source:        r.Source,
			WindowDays:    r.WindowDays,
			Denominator:   r.Denominator,
			Alignment:     r.Alignment,
			MinSampleDays: r.MinSampleDays,
			MaxGapDays:    r.MaxGapDays,
			Threshold:     r.Threshold,
			EvalTime:      r.EvalTime,
		},
		Cohort:           NewLedgerCohorts(r.Ledger, r.ExcludedAssets),
		MinPoolSize:      r.MinPoolSize,
		PeerWindowDays:   r.PeerWindowDays,
		TrimQuantile:     r.TrimQuantile,
		PeerMinValidDays: r.PeerMinValidDays,
	}
}

// PeerBaseline 从事实库取数，算一台设备的同类设备同期基线。
//
// 取数失败原样带回去，不把空结果当成「设备没用过」。
func PeerBaseline(ctx context.Context, st store.Store, req PeerRequest) (PeerResult, error) {
	facts, err := peerFacts(ctx, st, req)
	if err != nil {
		return PeerResult{}, err
	}
	target := req.AssetNo
	if target == "" {
		target = req.EntityKey
	}
	opts := req.peerOptions()
	opts.Options = normalizeOptions(opts.Options)
	res := ComputePeer(facts, target, opts)
	res.AssetNo = target
	return res, nil
}

// PeerBaselineAll 从事实库取数，算每台设备的同类设备同期基线。
func PeerBaselineAll(ctx context.Context, st store.Store, req PeerRequest) ([]PeerResult, error) {
	facts, err := peerFacts(ctx, st, req)
	if err != nil {
		return nil, err
	}
	opts := req.peerOptions()
	opts.Options = normalizeOptions(opts.Options)
	return ComputePeerAll(facts, opts), nil
}

// peerFacts 从事实库捞口径分区内的事实行。
//
// 来源过滤在本地做：存储层的查询条件只有设备 / 指标 / 时间窗，口径分区
// （指标 + 来源）由计算层统一管，两处不各写一套。
func peerFacts(ctx context.Context, st store.Store, req PeerRequest) ([]ingest.FactRow, error) {
	metric := req.Metric
	if metric == "" {
		metric = MetricUsageCount
	}
	facts, err := st.Query(ctx, store.Query{Metric: metric})
	if err != nil {
		return nil, err
	}
	if req.Source == "" {
		return facts, nil
	}
	out := make([]ingest.FactRow, 0, len(facts))
	for _, f := range facts {
		if f.Source == req.Source {
			out = append(out, f)
		}
	}
	return out, nil
}

// PeerStats 汇总一批同类设备同期基线结果（打印与清单用）。
type PeerStats struct {
	// Devices 参与计算的设备台数。
	Devices int
	// Usable 基线可用的台数。
	Usable int
	// PoolInsufficient 设备池不足的台数。
	PoolInsufficient int
	// PoolEmpty 同类设备池为空的台数。
	PoolEmpty int
	// NoSamples 参照设备没有有效采样的台数。
	NoSamples int
	// NotPoolable 归不进设备池的台数。
	NotPoolable int
	// Cohorts 涉及到的设备池个数。
	Cohorts int
}

// SummarizePeer 汇总一批同类设备同期基线结果。
func SummarizePeer(results []PeerResult) PeerStats {
	st := PeerStats{Devices: len(results)}
	cohorts := map[CohortKey]bool{}
	for _, r := range results {
		switch {
		case r.Usable:
			st.Usable++
			cohorts[r.Cohort] = true
		case r.ReasonCode == ReasonPeerPoolEmpty:
			st.PoolEmpty++
		case r.ReasonCode == ReasonPeerPoolInsufficient:
			st.PoolInsufficient++
		case r.ReasonCode == ReasonPeerNoSamples:
			st.NoSamples++
		default:
			st.NotPoolable++
		}
	}
	st.Cohorts = len(cohorts)
	return st
}

// PeerDeviceCodes 回填厂商侧设备编号（回显用）。
//
// 设备科看的是机器上的铭牌号，不是台账编号；台账里没有别名时留空。
func PeerDeviceCodes(results []PeerResult, codes map[string][]string) {
	keys := make([]string, 0, len(codes))
	for k := range codes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for i := range results {
		list := codes[results[i].AssetNo]
		if len(list) == 0 {
			continue
		}
		sorted := append([]string(nil), list...)
		sort.Strings(sorted)
		results[i].DeviceCode = sorted[0]
	}
}

// PeerEvalTime 取一批事实行的最晚时间（评估时点缺省值）。
func PeerEvalTime(facts []ingest.FactRow) time.Time {
	return latestTS(facts)
}
