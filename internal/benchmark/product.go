package benchmark

// 本产品的判定主路径（benchmark 用），并分段计时。
//
// 分段不是为了好看，是为了让「快在哪」说得清：接入归一 / 实体键绑定 /
// 排除态 / 规则评估与证据生成 —— 四段各自多少毫秒，写进报告。设备科问
// 「上次那批数据跑一遍要多久」，要能答出「快在哪一段」而不是只给一个
// 总数。
//
// 这里跑的是**和 CLI 主路径同一套调用**（同一批 internal 包、同样的顺序、
// 同样的口径参数），不是另写一条「benchmark 专用路径」—— 那样测出来的
// 数字跟产品实际表现对不上。

import (
	"fmt"
	"path/filepath"
	"time"

	"device-utilization-review/internal/baseline"
	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/ingest/filedrop"
	"device-utilization-review/internal/verdict"
)

// UsageFilePrefix 厂商流水文件名前缀（与 cmd 层同口径）。
const UsageFilePrefix = "vendor_usage"

// ProductOptions 本产品判定路径的参数。
type ProductOptions struct {
	// Samples 样例 / 投递目录。
	Samples string
	// Threshold 闲置阈值比例。
	Threshold float64
	// WindowDays 近期窗口天数（基线窗口与之等长）。
	WindowDays int
	// MinCoverageDays 完备度口径：近期窗口最少有效天数。
	MinCoverageDays int
	// ObservationDays 新装设备观察期天数（0 = 不启用过滤）。
	ObservationDays int
	// EvalTime 评估时点（零值取数据最大时间）。
	EvalTime time.Time
}

// DefaultProductOptions 返回默认口径。
func DefaultProductOptions() ProductOptions {
	return ProductOptions{
		Threshold:       DefaultThreshold,
		WindowDays:      RecentDays,
		MinCoverageDays: 25,
	}
}

// PhaseTiming 分段耗时。
type PhaseTiming struct {
	// Ingest 接入与归一：读文件、解码、归一列名、脏行计数。
	Ingest time.Duration
	// Bind 实体键绑定：厂商编号 → 台账资产编号。
	Bind time.Duration
	// Exclude 排除态（R6）：调拨在途 / 返修停机 / 季节性停用 / 观察期未满。
	Exclude time.Duration
	// Evaluate 规则评估与证据生成。
	Evaluate time.Duration
	// Total 整条链路耗时。
	Total time.Duration
}

// ProductResult 本产品判定路径的结果。
type ProductResult struct {
	// Verdicts 判定清单。
	Verdicts []verdict.Verdict
	// Timing 分段耗时。
	Timing PhaseTiming
	// FactRows 进入判定的事实行数。
	FactRows int
	// Devices 参与判定的设备台数。
	Devices int
	// Idle 判为闲置的台数。
	Idle int
	// NotIdle 判为使用强度正常的台数。
	NotIdle int
	// Insufficient 判为数据不全的台数。
	Insufficient int
	// Excluded R6 排除态设备台数。
	Excluded int
	// UncoveredAssets 台账在册但一条流水都没绑上的设备台数。
	UncoveredAssets int
	// UnboundCodes 厂商流水里出现、但台账查无此机的厂商编号个数。
	UnboundCodes int
	// PendingCodes 进了待绑定区、等人确认的厂商编号个数。
	PendingCodes int
	// Exclusions 排除态明细。
	Exclusions entity.ExclusionReport
	// BindingRate 绑定率体检结果。
	BindingRate entity.BindingRateReport
	// RawRows 读到的原始行数（含脏行）。
	RawRows int
	// DirtyRows 脏行数。
	DirtyRows int
	// EvalTime 评估时点。
	EvalTime time.Time
	// WindowStart 近期窗口起。
	WindowStart string
	// WindowEnd 近期窗口止。
	WindowEnd string
}

// RunProduct 跑一遍本产品的判定主路径并分段计时。
func RunProduct(opts ProductOptions) (*ProductResult, error) {
	if opts.WindowDays <= 0 {
		opts.WindowDays = RecentDays
	}
	start := time.Now()

	// ① 接入与归一。
	t0 := time.Now()
	fd, err := filedrop.ReadDir(opts.Samples, UsageFilePrefix, filedrop.DefaultOptions())
	if err != nil {
		return nil, fmt.Errorf("读厂商流水: %w", err)
	}
	ledgerPath := filepath.Join(opts.Samples, LedgerFileName)
	led, _, err := entity.LoadLedger(ledgerPath, ingest.DefaultCSVOptions())
	if err != nil {
		return nil, fmt.Errorf("读资产台账 %s: %w", ledgerPath, err)
	}
	ingestCost := time.Since(t0)

	// ② 实体键绑定。
	t1 := time.Now()
	binder := entity.NewBinderWith(led, entity.BinderOptions{})
	built := binder.BuildFacts(fd.Rows)
	bindCost := time.Since(t1)

	evalTime := opts.EvalTime
	if evalTime.IsZero() {
		evalTime = verdict.EvalTimeOf(built.Facts)
	}

	// ③ 排除态（R6）。
	t2 := time.Now()
	exclusions := entity.EvaluateExclusions(led, entity.ExclusionOptions{
		Observation: entity.ObservationPolicy{
			Days:   opts.ObservationDays,
			Source: "benchmark 命令行参数 --observation-days",
		},
		EvalTime:    evalTime,
		DeviceCodes: built.CodesByAsset,
	})
	facts, _ := entity.FilterExcludedFacts(built.Facts, exclusions)
	excludeCost := time.Since(t2)

	// ④ 规则评估与证据生成。
	t3 := time.Now()
	deptByAsset := map[string]string{}
	for _, a := range led.Assets() {
		deptByAsset[a.AssetNo] = a.DeptCode
	}
	vopts := verdict.DefaultOptions()
	vopts.WindowDays = opts.WindowDays
	vopts.Threshold = opts.Threshold
	vopts.MinCoverageDays = opts.MinCoverageDays
	vopts.DeviceCodes = built.CodesByAsset
	vopts.DeptByAsset = deptByAsset
	vopts.Completeness = verdict.DefaultCompletenessPolicy()
	vopts.SourceQuality = SourceQualities(fd)
	vs := verdict.Evaluate(facts, vopts)
	evaluateCost := time.Since(t3)

	res := &ProductResult{
		Verdicts:    vs,
		FactRows:    len(facts),
		Devices:     len(vs),
		Exclusions:  exclusions,
		BindingRate: entity.BuildBindingRateReport(led, built.Outcomes),
		RawRows:     fd.Stats.Rows + fd.Stats.DirtyRows,
		DirtyRows:   fd.Stats.DirtyRows,
		EvalTime:    evalTime,
	}
	for _, v := range vs {
		switch v.Verdict {
		case verdict.VerdictIdle:
			res.Idle++
		case verdict.VerdictNotIdle:
			res.NotIdle++
		case verdict.VerdictInsufficientData:
			res.Insufficient++
		}
	}
	res.Excluded = exclusions.ExcludedCount()
	counts := res.BindingRate.Overall.Counts
	res.UnboundCodes = counts.Rejected.Codes
	res.PendingCodes = counts.Pending.Codes
	covered := counts.Bound.Devices + res.Excluded
	if res.BindingRate.Overall.DeviceDenominator > covered {
		res.UncoveredAssets = res.BindingRate.Overall.DeviceDenominator - covered
	}
	if len(vs) > 0 {
		res.WindowStart = vs[0].Window.Start
		res.WindowEnd = vs[0].Window.End
	}
	res.Timing = PhaseTiming{
		Ingest:   ingestCost,
		Bind:     bindCost,
		Exclude:  excludeCost,
		Evaluate: evaluateCost,
		Total:    time.Since(start),
	}
	return res, nil
}

// SourceQualities 把接入层的逐文件统计摊成完备度判定要的质量口径。
func SourceQualities(fd *filedrop.Result) []verdict.SourceQuality {
	if fd == nil {
		return nil
	}
	out := make([]verdict.SourceQuality, 0, len(fd.PerFile))
	for _, f := range fd.PerFile {
		if f.Rows == 0 && f.Dirty == 0 {
			continue
		}
		out = append(out, verdict.SourceQuality{
			Source:          f.Path,
			TotalRows:       f.Rows + f.Dirty,
			DirtyRows:       f.Dirty,
			UndecodableRows: f.Undecodable,
		})
	}
	return out
}

// BaselineArmResult 换基线算法重算的结果。
type BaselineArmResult struct {
	// Devices 三基线横向对照表。
	Devices []baseline.CompareDevice
	// Cost 重算耗时。
	Cost time.Duration
	// Flipped 换基线后结论与自身同期基线相反的设备台数。
	Flipped int
}

// RunBaselineArms 跑三基线横向对照 —— 用于测「换基线算法后重算一遍」的耗时。
//
// 这是真实的口径切换：自身同期基线换成同类设备池基线或滚动中位数基线，
// 结论会跟着变 —— 变了就意味着评审材料要重讲一遍，这正是「口径一改整表
// 重做」在人工那边的代价来源。
func RunBaselineArms(opts ProductOptions) (*BaselineArmResult, error) {
	start := time.Now()

	fd, err := filedrop.ReadDir(opts.Samples, UsageFilePrefix, filedrop.DefaultOptions())
	if err != nil {
		return nil, fmt.Errorf("读厂商流水: %w", err)
	}
	ledgerPath := filepath.Join(opts.Samples, LedgerFileName)
	led, _, err := entity.LoadLedger(ledgerPath, ingest.DefaultCSVOptions())
	if err != nil {
		return nil, fmt.Errorf("读资产台账 %s: %w", ledgerPath, err)
	}
	binder := entity.NewBinderWith(led, entity.BinderOptions{})
	built := binder.BuildFacts(fd.Rows)

	evalTime := opts.EvalTime
	if evalTime.IsZero() {
		evalTime = verdict.EvalTimeOf(built.Facts)
	}
	exclusions := entity.EvaluateExclusions(led, entity.ExclusionOptions{
		Observation: entity.ObservationPolicy{Days: opts.ObservationDays, Source: "benchmark --observation-days"},
		EvalTime:    evalTime,
		DeviceCodes: built.CodesByAsset,
	})
	facts, _ := entity.FilterExcludedFacts(built.Facts, exclusions)
	if len(facts) == 0 {
		return nil, fmt.Errorf("没有事实行，算不出基线对照")
	}

	base := baseline.Options{
		Metric:      baseline.MetricUsageCount,
		WindowDays:  opts.WindowDays,
		Denominator: baseline.DenominatorNaturalDays,
		Alignment:   baseline.AlignmentAdjacent,
		Threshold:   opts.Threshold,
		EvalTime:    evalTime,
	}
	calc := baseline.CompareOptions{
		Self: base,
		Peer: baseline.PeerOptions{
			Options:          base,
			Cohort:           baseline.NewLedgerCohorts(led, exclusions.ExcludedAssets()),
			MinPoolSize:      baseline.DefaultPeerMinPool,
			PeerMinValidDays: baseline.DefaultPeerMinValidDays,
		},
		Rolling: baseline.RollingOptions{
			Options:     base,
			WindowCount: baseline.DefaultRollingWindowCount,
		},
		MinCoverageDays: opts.MinCoverageDays,
	}
	devices := baseline.CompareAll(facts, calc)

	// R6 排除态的设备这一期不判闲置，不进对照表 —— 与判定清单同一口径。
	out := make([]baseline.CompareDevice, 0, len(devices))
	excluded := exclusions.ExcludedAssets()
	flipped := 0
	for _, d := range devices {
		if excluded[d.AssetNo] {
			continue
		}
		if d.Opposite {
			flipped++
		}
		out = append(out, d)
	}
	return &BaselineArmResult{Devices: out, Cost: time.Since(start), Flipped: flipped}, nil
}
