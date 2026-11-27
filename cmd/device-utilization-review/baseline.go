package main

// baseline 子命令：算每台设备的同期基线。
//
// 为什么单独给一条命令：「这台设备到底用没在用」这个问题，第一步不是判定，
// 是**先把参照系摆出来** —— 近期日均多少、同期基线多少、阈值线在哪、
// 这个基线是拿哪一段算的、那段缺了几天。参照系没摆出来，后面所有的
// 判定都是空中楼阁。
//
// 两种基线算法（--algorithm）：
//
//	self_prev_window  自身同期：跟这台机器自己上一段等长同期窗口比。
//	peer_window       同类设备同期：跟同型号同科室的设备池横向比。
//
// 自身同期有个盲区：一台设备如果一直很闲，它自己的基线同样很低，比不出
// 闲置。同类设备同期拿同侪当参照系，把这台设备放到同侪里看。
//
// 两条取数路径：
//
//	--samples <目录>   从厂商投递目录现算（不落库，用于当场看口径）
//	--store <目录>     从事实库取（按设备 + 指标 + 窗口走索引，用于跑批）
//
// 口径参数都是设备科书面选定的那几项：窗口天数、分母口径、对齐方式、
// 阈值比例。产品不替科室选默认值以外的东西。

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"device-utilization-review/internal/baseline"
	"device-utilization-review/internal/config"
	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/errcode"
	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/store"
	"device-utilization-review/internal/verdict"
)

// baselineOptions baseline 子命令的参数。
type baselineOptions struct {
	// samples 样例 / 投递目录（不落库路径）。
	samples string
	// storeDir 事实库存放目录（落库路径）。
	storeDir string
	// backend 存储后端：sqlite | file。
	backend string
	// device 只看某台设备（资产编号）。
	device string
	// metric 指标名。
	metric string
	// source 来源标识（口径分区；空 = 不限）。
	source string
	// algorithm 基线算法：self_prev_window | peer_window。
	algorithm string
	// windowDays 近期窗口天数；基线窗口与之等长。
	windowDays int
	// denominator 日均分母口径。
	denominator string
	// alignment 基线窗口对齐方式。
	alignment string
	// configPath 配置文件路径（缺省 config/config.yaml，不存在则用内置默认值）。
	configPath string
	// minSampleDays 基线最少有效采样日。
	minSampleDays int
	// maxGapDays 基线允许的最长连续缺口天数。
	maxGapDays int
	// threshold 闲置阈值比例。
	threshold float64
	// at 评估时点（2006-01-02 或 RFC3339）；缺省取数据最大时间。
	at string
	// peerMinPool 同类设备池最少参照设备台数。
	peerMinPool int
	// peerTrimQuantile 池内离群截尾分位数（0 = 不截尾）。
	peerTrimQuantile float64
	// peerWindowDays 参照设备取数窗口天数（0 = 与近期窗口同长）。
	peerWindowDays int
	// windowCount 滚动中位数取近几段等长窗口。
	windowCount int
	// archive 基线口径档案目录（当前生效的口径版本）。
	archive string
	// selectionVersion 指定用哪一版口径（留空 = 档案里当前生效的那一版）。
	selectionVersion string
	// observationDays 新装设备观察期天数（R6 排除态用）。
	observationDays int
	// jsonOutput 机器可读输出。
	jsonOutput bool
}

// baselineReport baseline 子命令的输出（--json 时打印）。
type baselineReport struct {
	// Algorithm 算法名。
	Algorithm string `json:"algorithm"`
	// Denominator 分母口径。
	Denominator string `json:"denominator"`
	// Alignment 对齐方式。
	Alignment string `json:"alignment"`
	// WindowDays 近期窗口天数。
	WindowDays int `json:"window_days"`
	// Threshold 阈值比例。
	Threshold float64 `json:"threshold"`
	// PeerMinPool 同类设备池最少参照设备台数（仅同类设备同期）。
	PeerMinPool int `json:"peer_min_pool,omitempty"`
	// PeerWindowDays 参照设备取数窗口天数（0 = 与近期窗口同长）。
	PeerWindowDays int `json:"peer_window_days,omitempty"`
	// DroppedExcluded 因 R6 排除态未出基线的设备台数。
	DroppedExcluded int `json:"dropped_excluded,omitempty"`
	// Devices 逐设备的基线。
	Devices []baselineDevice `json:"devices"`
}

// baselineDevice 一台设备的基线结果。
type baselineDevice struct {
	// AssetNo 权威实体键。
	AssetNo string `json:"asset_no"`
	// DeviceCode 厂商侧设备编号（回显用）。
	DeviceCode string `json:"device_code,omitempty"`
	// Usable 基线能不能用。
	Usable bool `json:"usable"`
	// Reason 不可用或降级的原因。
	Reason string `json:"reason"`
	// Basis 依据句。
	Basis string `json:"basis"`
	// BaselineDailyAvg 基线日均。
	BaselineDailyAvg float64 `json:"baseline_daily_avg"`
	// RecentAvg 近期日均。
	RecentAvg float64 `json:"recent_avg"`
	// ThresholdLine 阈值线。
	ThresholdLine float64 `json:"threshold_line"`
	// BaselineWindow 基线窗口。
	BaselineWindow string `json:"baseline_window"`
	// RecentWindow 近期窗口。
	RecentWindow string `json:"recent_window"`
	// BaselineValidDays 基线窗口有效采样天数。
	BaselineValidDays int `json:"baseline_valid_days"`
	// BaselineNaturalDays 基线窗口自然天数。
	BaselineNaturalDays int `json:"baseline_natural_days"`
	// BaselineMissingDays 基线窗口缺采样天数。
	BaselineMissingDays int `json:"baseline_missing_days"`
	// BaselineMaxGapDays 基线窗口最长连续缺口天数。
	BaselineMaxGapDays int `json:"baseline_max_gap_days"`
	// Truncated 基线窗口是否被截断。
	Truncated bool `json:"truncated"`
	// ReasonCode 不可用原因的机器可读标识（仅同类设备同期）。
	ReasonCode string `json:"reason_code,omitempty"`
	// DataIncomplete 该设备这一期数据不全（仅同类设备同期）。
	DataIncomplete bool `json:"data_incomplete,omitempty"`
	// Cohort 同类设备池分组键（仅同类设备同期）。
	Cohort string `json:"cohort,omitempty"`
	// CohortSize 同型号同科室的设备共几台。
	CohortSize int `json:"cohort_size,omitempty"`
	// PeerCount 可作参照的设备台数。
	PeerCount int `json:"peer_count,omitempty"`
	// ExcludedCount 因 R6 排除没进参照集的台数。
	ExcludedCount int `json:"excluded_count,omitempty"`
	// PeerWindow 参照设备取数窗口。
	PeerWindow string `json:"peer_window,omitempty"`
	// TrimmedCount 被离群截尾的台数。
	TrimmedCount int `json:"trimmed_count,omitempty"`
	// Peers 池内参照设备明细。
	Peers []baselinePeer `json:"peers,omitempty"`
}

// baselinePeer 池内一台参照设备。
type baselinePeer struct {
	// AssetNo 权威实体键。
	AssetNo string `json:"asset_no"`
	// DailyAvg 参与统计的日均。
	DailyAvg float64 `json:"daily_avg"`
	// RawDailyAvg 截尾前的原始日均。
	RawDailyAvg float64 `json:"raw_daily_avg"`
	// ValidDays 有效采样天数。
	ValidDays int `json:"valid_days"`
	// Trimmed 是否被离群截尾。
	Trimmed bool `json:"trimmed,omitempty"`
	// TrimmedTo 截尾后的取值。
	TrimmedTo float64 `json:"trimmed_to,omitempty"`
}

// runBaseline 算自身同期基线。
func runBaseline(args []string) error {
	fs := flag.NewFlagSet("baseline", flag.ContinueOnError)
	opts := baselineOptions{}
	fs.StringVar(&opts.samples, "samples", "tests/samples", "样例/投递目录（不落库路径）")
	fs.StringVar(&opts.storeDir, "store", "", "事实库存放目录（留空则走 --samples 现算路径）")
	fs.StringVar(&opts.backend, "backend", "", "存储后端：sqlite | file（留空取配置 store.backend）")
	fs.StringVar(&opts.device, "device", "", "只看某台设备（资产编号）；留空算全部设备")
	fs.StringVar(&opts.metric, "metric", baseline.MetricUsageCount, "指标名")
	fs.StringVar(&opts.source, "source", "", "来源标识（口径分区；留空 = 不限来源）")
	fs.IntVar(&opts.windowDays, "window-days", 30, "近期窗口天数（基线窗口与之等长）")
	fs.StringVar(&opts.denominator, "denominator", "",
		"日均分母口径：valid_days（缺采样不进分母）| natural_days（缺采样按 0 计入）；缺省取配置文件里的口径")
	fs.StringVar(&opts.alignment, "alignment", "",
		"基线窗口对齐方式：weekday（同一星期几）| adjacent（紧邻上一段等长窗口）；缺省取配置文件里的口径")
	fs.IntVar(&opts.minSampleDays, "min-sample-days", 0, "基线最少有效采样日；不足判基线不可用（0 = 不设下限）")
	fs.IntVar(&opts.maxGapDays, "max-gap-days", 7, "基线允许的最长连续采集缺口天数（0 = 不限制）")
	fs.Float64Var(&opts.threshold, "threshold", 0.3, "闲置阈值：近期日均 < 基线 × 阈值")
	fs.StringVar(&opts.at, "at", "", "评估时点（2006-01-02 或 RFC3339），缺省取数据最大时间")
	fs.StringVar(&opts.algorithm, "algorithm", "",
		"基线算法：self_prev_window（自身同期）| peer_window（同类设备同期）；缺省取配置文件里的口径")
	fs.IntVar(&opts.peerMinPool, "peer-min-pool", baseline.DefaultPeerMinPool,
		"同类设备池最少参照设备台数（不含本机）；不足判设备池不足")
	fs.Float64Var(&opts.peerTrimQuantile, "peer-trim-quantile", baseline.DefaultPeerTrimQuantile,
		"池内离群截尾分位数（0 = 不截尾；参照设备太少时自动不截尾）")
	fs.IntVar(&opts.peerWindowDays, "peer-window-days", 0,
		"参照设备取数窗口天数（0 = 与近期窗口同长，横向对比）")
	fs.IntVar(&opts.windowCount, "window-count", baseline.DefaultRollingWindowCount,
		"滚动中位数取近几段等长窗口（仅 rolling_median 用）")
	fs.StringVar(&opts.archive, "archive", "",
		"基线口径档案目录；给了就用档案里当前生效的那一版口径（--selection-version 指定别的版本）")
	fs.StringVar(&opts.selectionVersion, "selection-version", "",
		"指定用哪一版基线口径（留空 = 档案里当前生效的那一版）")
	fs.IntVar(&opts.observationDays, "observation-days", 0,
		"新装设备观察期天数（R6 排除态用；0 = 取配置文件里的口径）")
	fs.StringVar(&opts.configPath, "config", "", "配置文件路径（缺省 config/config.yaml，不存在则用内置默认值）")
	fs.BoolVar(&opts.jsonOutput, "json", false, "机器可读输出")
	if err := fs.Parse(args); err != nil {
		return err
	}

	// 口径来源的优先级：命令行 > 口径档案当前生效版本 > 配置文件 > 内置缺省。
	//
	// 口径是设备科书面选定的东西，落在口径档案与配置文件里；命令行参数是
	// 临时换口径对照用的。命令行显式给了的参数不被档案覆盖。
	setFlags := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })

	cfg, err := loadRuntimeConfig(opts.configPath)
	if err != nil {
		return err
	}
	sel, err := loadBaselineSelection(opts, setFlags)
	if err != nil {
		return err
	}
	// 口径档案里那一版的参数当缺省值：命令行显式给了的不覆盖。
	if sel != nil {
		if !setFlags["window-days"] && sel.Params.WindowDays > 0 {
			opts.windowDays = sel.Params.WindowDays
		}
		if !setFlags["threshold"] && sel.Params.Threshold > 0 {
			opts.threshold = sel.Params.Threshold
		}
		if !setFlags["min-sample-days"] && sel.Params.MinSampleDays > 0 {
			opts.minSampleDays = sel.Params.MinSampleDays
		}
		if !setFlags["max-gap-days"] && sel.Params.MaxGapDays > 0 {
			opts.maxGapDays = sel.Params.MaxGapDays
		}
		if !setFlags["window-count"] && sel.Params.WindowCount > 0 {
			opts.windowCount = sel.Params.WindowCount
		}
	}
	denomName := strings.TrimSpace(opts.denominator)
	if denomName == "" && sel != nil {
		denomName = string(sel.Params.Denominator)
	}
	if denomName == "" {
		denomName = cfg.Evaluation.BaselineDenominator
	}
	alignName := strings.TrimSpace(opts.alignment)
	if alignName == "" && sel != nil {
		alignName = string(sel.Params.Alignment)
	}
	if alignName == "" {
		alignName = cfg.Evaluation.BaselineAlignment
	}
	denom, err := parseDenominator(denomName)
	if err != nil {
		return err
	}
	align, err := parseAlignment(alignName)
	if err != nil {
		return err
	}
	var evalTime time.Time
	if strings.TrimSpace(opts.at) != "" {
		t, err := parseEvalTime(opts.at)
		if err != nil {
			return err
		}
		evalTime = t
	}

	req := baseline.Request{
		EntityKey:     strings.TrimSpace(opts.device),
		Metric:        strings.TrimSpace(opts.metric),
		Source:        strings.TrimSpace(opts.source),
		EvalTime:      evalTime,
		WindowDays:    opts.windowDays,
		Denominator:   denom,
		Alignment:     align,
		MinSampleDays: opts.minSampleDays,
		MaxGapDays:    opts.maxGapDays,
		Threshold:     opts.threshold,
	}

	// 基线算法：命令行 > 口径档案当前生效版本 > 配置文件 > 报错（口径未选定）。
	//
	// **没有兜底默认**：口径不替科室选。没选定就没有「跟谁比」这个参照系，
	// 闲置规则不启用 —— 悄悄按一种算法跑起来，出来的清单没人能复核。
	algoName := strings.TrimSpace(opts.algorithm)
	if algoName == "" && sel != nil {
		algoName = sel.Algorithm
	}
	if algoName == "" {
		algoName = strings.TrimSpace(cfg.Evaluation.BaselineAlgorithm)
	}
	if algoName == "" {
		return errBaselineNotSelected(
			"基线口径未选定：闲置规则不启用 —— 须设备科书面选定后写入规则 YAML 的 baseline / baseline_version，" +
				"或配置文件的 evaluation.baseline_algorithm，或用 select-baseline 登记并生效一版口径")
	}
	switch algoName {
	case baseline.AlgorithmPeerWindow:
		return runPeerBaseline(opts, cfg, req)
	case baseline.AlgorithmRollingMedian:
		return runRollingBaseline(opts, req)
	case baseline.AlgorithmSelfPrevWindow:
	default:
		return errcode.New(errcode.CodeRuleSetBaselineUnknown, "baseline", "",
			fmt.Sprintf("基线算法 %q 不认识（只认 %s）",
				algoName, strings.Join(baseline.AlgorithmNames(), " / ")))
	}

	var results []baseline.Result
	if strings.TrimSpace(opts.storeDir) != "" {
		results, err = baselineFromStore(opts, req)
	} else {
		results, err = baselineFromSamples(opts, req)
	}
	if err != nil {
		return err
	}

	rep := baselineReport{
		Algorithm:   baseline.AlgorithmSelfPrevWindow,
		Denominator: string(denom),
		Alignment:   string(align),
		WindowDays:  opts.windowDays,
		Threshold:   opts.threshold,
	}
	for _, r := range results {
		rep.Devices = append(rep.Devices, baselineDevice{
			AssetNo:             r.AssetNo,
			Usable:              r.Usable,
			Reason:              r.Reason,
			Basis:               r.Basis(),
			BaselineDailyAvg:    r.BaselineDailyAvg,
			RecentAvg:           r.RecentAvg,
			ThresholdLine:       r.ThresholdLine,
			BaselineWindow:      r.Baseline.Window.String(),
			RecentWindow:        r.Recent.Window.String(),
			BaselineValidDays:   r.Baseline.ValidDays,
			BaselineNaturalDays: r.Baseline.NaturalDays,
			BaselineMissingDays: r.Baseline.MissingDays,
			BaselineMaxGapDays:  r.Baseline.MaxGapDays,
			Truncated:           r.Truncated,
		})
	}

	if opts.jsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	printBaseline(rep, results)
	return nil
}

// baselineFromSamples 从厂商投递目录现算基线（不落库）。
func baselineFromSamples(opts baselineOptions, req baseline.Request) ([]baseline.Result, error) {
	ctx, err := loadBindingContext(opts.samples, ledgerFileName, rosterFileName, "", "")
	if err != nil {
		return nil, err
	}
	facts := ctx.Built.Facts
	if len(facts) == 0 {
		return nil, fmt.Errorf("目录 %s 下没有可绑定的厂商流水", opts.samples)
	}
	calc := baseline.Options{
		Metric:        req.Metric,
		Source:        req.Source,
		WindowDays:    req.WindowDays,
		Denominator:   req.Denominator,
		Alignment:     req.Alignment,
		MinSampleDays: req.MinSampleDays,
		MaxGapDays:    req.MaxGapDays,
		Threshold:     req.Threshold,
		EvalTime:      req.EvalTime,
	}
	results := baseline.ComputeAll(facts, calc)
	if req.EntityKey != "" {
		results = filterBaselineByAsset(results, req.EntityKey)
	}
	if len(results) == 0 {
		return nil, fmt.Errorf("没有匹配到设备 %s 的流水", req.EntityKey)
	}
	// 厂商侧编号回显：设备科看的是机器上的铭牌号，不是台账编号。
	for i := range results {
		results[i].DeviceCode = primaryVendorCode(ctx.Built.CodesByAsset[results[i].AssetNo])
	}
	return results, nil
}

// primaryVendorCode 取该台账设备出现次数最多的厂商侧编号。
func primaryVendorCode(codes []string) string {
	if len(codes) == 0 {
		return ""
	}
	sorted := append([]string(nil), codes...)
	sort.Strings(sorted)
	return sorted[0]
}

// baselineFromStore 从事实库取窗口内的事实行算基线。
func baselineFromStore(opts baselineOptions, req baseline.Request) ([]baseline.Result, error) {
	backend := opts.backend
	if backend == "" {
		backend = store.BackendSQLite
	}
	st, err := store.Open(backend, store.Options{Dir: opts.storeDir, ShardDays: 1})
	if err != nil {
		return nil, err
	}
	defer st.Close()

	ctx := context.Background()
	var results []baseline.Result
	if req.EntityKey != "" {
		res, err := baseline.SelfBaseline(ctx, st, req)
		if err != nil {
			return nil, err
		}
		results = []baseline.Result{res}
	} else {
		results, err = baseline.SelfBaselineAll(ctx, st, req)
		if err != nil {
			return nil, err
		}
	}
	return results, nil
}

// filterBaselineByAsset 按资产编号过滤结果。
func filterBaselineByAsset(results []baseline.Result, asset string) []baseline.Result {
	out := make([]baseline.Result, 0, 1)
	for _, r := range results {
		if r.AssetNo == asset {
			out = append(out, r)
		}
	}
	return out
}

// printBaseline 打印基线表。
func printBaseline(rep baselineReport, results []baseline.Result) {
	fmt.Printf("基线算法: %s ｜ 窗口 %d 天 ｜ 对齐 %s ｜ 分母 %s ｜ 阈值 %.4g\n",
		rep.Algorithm, rep.WindowDays, rep.Alignment, rep.Denominator, rep.Threshold)
	fmt.Printf("共 %d 台设备\n", len(rep.Devices))
	usable := 0
	for _, d := range rep.Devices {
		if d.Usable {
			usable++
		}
	}
	fmt.Printf("基线可用 %d 台 / 不可用 %d 台\n\n", usable, len(rep.Devices)-usable)

	for i, d := range rep.Devices {
		name := d.AssetNo
		if code := baselineDeviceCode(results, i); code != "" {
			name = fmt.Sprintf("%s（%s）", d.AssetNo, code)
		}
		if !d.Usable {
			fmt.Printf("  %s：基线不可用 —— %s\n", name, d.Reason)
			continue
		}
		fmt.Printf("  %s：基线日均 %.2f ｜ 近期日均 %.2f ｜ 阈值线 %.2f\n",
			name, d.BaselineDailyAvg, d.RecentAvg, d.ThresholdLine)
		fmt.Printf("    基线窗口 %s（有效采样 %d/%d 天，缺 %d 天，最长连续缺口 %d 天%s）\n",
			d.BaselineWindow, d.BaselineValidDays, d.BaselineNaturalDays,
			d.BaselineMissingDays, d.BaselineMaxGapDays, truncatedNote(d.Truncated))
		fmt.Printf("    近期窗口 %s\n", d.RecentWindow)
	}
}

// baselineDeviceCode 取该台设备出现次数最多的厂商侧编号（回显用）。
func baselineDeviceCode(results []baseline.Result, idx int) string {
	if idx >= len(results) {
		return ""
	}
	return results[idx].DeviceCode
}

// truncatedNote 窗口截断的提示语。
func truncatedNote(truncated bool) string {
	if truncated {
		return "，窗口已按实际数据范围截断"
	}
	return ""
}

// parseDenominator 解析分母口径参数。
func parseDenominator(s string) (baseline.Denominator, error) {
	switch baseline.Denominator(strings.TrimSpace(s)) {
	case baseline.DenominatorValidDays:
		return baseline.DenominatorValidDays, nil
	case baseline.DenominatorNaturalDays:
		return baseline.DenominatorNaturalDays, nil
	default:
		return "", fmt.Errorf("分母口径 %q 不认识（只认 valid_days / natural_days）", s)
	}
}

// parseAlignment 解析对齐方式参数。
func parseAlignment(s string) (baseline.Alignment, error) {
	switch baseline.Alignment(strings.TrimSpace(s)) {
	case baseline.AlignmentWeekday:
		return baseline.AlignmentWeekday, nil
	case baseline.AlignmentAdjacent:
		return baseline.AlignmentAdjacent, nil
	default:
		return "", fmt.Errorf("对齐方式 %q 不认识（只认 weekday / adjacent）", s)
	}
}

// runPeerBaseline 算同类设备同期基线（与同型号同科室的设备池横向比）。
//
// 与自身同期基线的差别只在**参照系**：参照值来自同池他机，不是这台机器
// 自己。池子按台账的型号 + 科室归集；正在调拨 / 返修 / 季节性停用 /
// 观察期未满的设备不进池 —— 它们用得少是应该的，算进去会把同侪里真在用
// 的设备也拖成「闲置」。
func runPeerBaseline(opts baselineOptions, cfg *config.Config, req baseline.Request) error {
	led, err := loadPeerLedger(opts.samples)
	if err != nil {
		return err
	}

	observationDays := opts.observationDays
	if observationDays <= 0 {
		observationDays = cfg.Evaluation.ObservationDays
	}

	// 事实行：现算路径从厂商投递目录来，落库路径从事实库来。
	var facts []ingest.FactRow
	var codes map[string][]string
	if strings.TrimSpace(opts.storeDir) != "" {
		backend := opts.backend
		if backend == "" {
			backend = store.BackendSQLite
		}
		st, err := store.Open(backend, store.Options{Dir: opts.storeDir, ShardDays: 1})
		if err != nil {
			return err
		}
		defer st.Close()
		all, err := st.Query(context.Background(), store.Query{Metric: req.Metric})
		if err != nil {
			return err
		}
		for _, f := range all {
			if req.Source == "" || f.Source == req.Source {
				facts = append(facts, f)
			}
		}
	} else {
		bindCtx, err := loadBindingContext(opts.samples, ledgerFileName, rosterFileName, "", "")
		if err != nil {
			return err
		}
		facts = bindCtx.Built.Facts
		codes = bindCtx.Built.CodesByAsset
	}
	if len(facts) == 0 {
		return fmt.Errorf("没有事实行，算不出同类设备同期基线")
	}

	evalTime := req.EvalTime
	if evalTime.IsZero() {
		evalTime = verdict.EvalTimeOf(facts)
	}
	excluded := peerExcludedAssets(led, evalTime, observationDays, codes)

	calc := baseline.PeerOptions{
		Options: baseline.Options{
			Metric:        req.Metric,
			Source:        req.Source,
			WindowDays:    req.WindowDays,
			Denominator:   req.Denominator,
			Alignment:     req.Alignment,
			MinSampleDays: req.MinSampleDays,
			MaxGapDays:    req.MaxGapDays,
			Threshold:     req.Threshold,
			EvalTime:      evalTime,
		},
		Cohort:           baseline.NewLedgerCohorts(led, excluded),
		MinPoolSize:      opts.peerMinPool,
		PeerWindowDays:   opts.peerWindowDays,
		TrimQuantile:     opts.peerTrimQuantile,
		PeerMinValidDays: baseline.DefaultPeerMinValidDays,
	}

	results := baseline.ComputePeerAll(facts, calc)
	// R6 排除态的设备这一期不判闲置（调拨在途 / 返修停机 / 季节性停用 /
	// 观察期未满 / 已注销），不出基线 —— 出了也是白出。
	results, dropped := filterPeerExcluded(results, excluded)
	if req.EntityKey != "" {
		results = filterPeerByAsset(results, req.EntityKey)
		if len(results) == 0 {
			return fmt.Errorf("没有匹配到设备 %s 的流水", req.EntityKey)
		}
	}
	baseline.PeerDeviceCodes(results, codes)

	rep := baselineReport{
		Algorithm:       baseline.AlgorithmPeerWindow,
		Denominator:     string(req.Denominator),
		Alignment:       string(req.Alignment),
		WindowDays:      req.WindowDays,
		Threshold:       req.Threshold,
		PeerMinPool:     opts.peerMinPool,
		PeerWindowDays:  opts.peerWindowDays,
		DroppedExcluded: dropped,
	}
	for _, r := range results {
		d := baselineDevice{
			AssetNo:          r.AssetNo,
			DeviceCode:       r.DeviceCode,
			Usable:           r.Usable,
			Reason:           r.Reason,
			ReasonCode:       r.ReasonCode,
			DataIncomplete:   r.DataIncomplete,
			Basis:            r.Basis(),
			BaselineDailyAvg: r.BaselineDailyAvg,
			RecentAvg:        r.RecentAvg,
			ThresholdLine:    r.ThresholdLine,
			RecentWindow:     r.Recent.Window.String(),
			PeerWindow:       r.PeerWindow.String(),
			Cohort:           r.Cohort.String(),
			CohortSize:       r.CohortSize,
			PeerCount:        r.PeerCount,
			ExcludedCount:    r.ExcludedCount,
			TrimmedCount:     r.TrimmedCount,
		}
		for _, p := range r.Peers {
			d.Peers = append(d.Peers, baselinePeer{
				AssetNo:     p.AssetNo,
				DailyAvg:    p.DailyAvg,
				RawDailyAvg: p.RawDailyAvg,
				ValidDays:   p.ValidDays,
				Trimmed:     p.Trimmed,
				TrimmedTo:   p.TrimmedTo,
			})
		}
		rep.Devices = append(rep.Devices, d)
	}

	if opts.jsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	printPeerBaseline(rep, results)
	return nil
}

// loadPeerLedger 读资产台账（型号与科室的权威来源）。
func loadPeerLedger(samples string) (*entity.Ledger, error) {
	path := filepath.Join(samples, ledgerFileName)
	led, _, err := entity.LoadLedger(path, ingest.DefaultCSVOptions())
	if err != nil {
		return nil, fmt.Errorf("读取资产台账 %s: %w", path, err)
	}
	return led, nil
}

// peerExcludedAssets 算 R6 排除态与已注销设备（不计入参照的设备集合）。
func peerExcludedAssets(led *entity.Ledger, evalTime time.Time, observationDays int, codes map[string][]string) map[string]bool {
	out := map[string]bool{}
	rep := entity.EvaluateExclusions(led, entity.ExclusionOptions{
		Observation: entity.ObservationPolicy{
			Days:   observationDays,
			Source: "命令行参数 --observation-days（规则集落地后由规则 YAML 的 observation_days 给出）",
		},
		EvalTime:    evalTime,
		DeviceCodes: codes,
	})
	for _, e := range rep.Entries {
		if e.Disposition == entity.DispositionExcluded || e.Disposition == entity.DispositionRetired {
			out[e.AssetNo] = true
		}
	}
	return out
}

// filterPeerExcluded 去掉 R6 排除态的设备（这一期不判闲置）。
func filterPeerExcluded(results []baseline.PeerResult, excluded map[string]bool) ([]baseline.PeerResult, int) {
	out := make([]baseline.PeerResult, 0, len(results))
	dropped := 0
	for _, r := range results {
		if excluded[r.AssetNo] {
			dropped++
			continue
		}
		out = append(out, r)
	}
	return out, dropped
}

// filterPeerByAsset 按资产编号过滤同类设备同期基线结果。
func filterPeerByAsset(results []baseline.PeerResult, asset string) []baseline.PeerResult {
	out := make([]baseline.PeerResult, 0, 1)
	for _, r := range results {
		if r.AssetNo == asset {
			out = append(out, r)
		}
	}
	return out
}

// printPeerBaseline 打印同类设备同期基线表。
func printPeerBaseline(rep baselineReport, results []baseline.PeerResult) {
	fmt.Printf("基线算法: %s ｜ 窗口 %d 天 ｜ 分母 %s ｜ 阈值 %.4g ｜ 最少参照 %d 台\n",
		rep.Algorithm, rep.WindowDays, rep.Denominator, rep.Threshold, rep.PeerMinPool)
	fmt.Printf("共 %d 台设备\n", len(rep.Devices))
	stats := baseline.SummarizePeer(results)
	fmt.Printf("基线可用 %d 台 ｜ 设备池不足 %d 台 ｜ 池为空 %d 台 ｜ 参照无采样 %d 台 ｜ 归不进池 %d 台 ｜ 涉及设备池 %d 个\n",
		stats.Usable, stats.PoolInsufficient, stats.PoolEmpty, stats.NoSamples, stats.NotPoolable, stats.Cohorts)
	if rep.DroppedExcluded > 0 {
		fmt.Printf("R6 排除 %d 台（本期不判闲置，不出基线）\n", rep.DroppedExcluded)
	}
	fmt.Println()

	for _, d := range rep.Devices {
		name := d.AssetNo
		if d.DeviceCode != "" {
			name = fmt.Sprintf("%s（%s）", d.AssetNo, d.DeviceCode)
		}
		if !d.Usable {
			fmt.Printf("  %s：基线不可用 —— %s\n", name, d.Reason)
			continue
		}
		fmt.Printf("  %s：同类设备基线 %.2f ｜ 本机近期日均 %.2f ｜ 阈值线 %.2f\n",
			name, d.BaselineDailyAvg, d.RecentAvg, d.ThresholdLine)
		fmt.Printf("    %s\n", d.Cohort)
		fmt.Printf("    同池 %d 台，参照 %d 台", d.CohortSize, d.PeerCount)
		if d.ExcludedCount > 0 {
			fmt.Printf("，R6 排除 %d 台未进池", d.ExcludedCount)
		}
		if d.TrimmedCount > 0 {
			fmt.Printf("，离群截尾 %d 台", d.TrimmedCount)
		}
		fmt.Println()
		fmt.Printf("    本机窗口 %s ｜ 参照窗口 %s\n", d.RecentWindow, d.PeerWindow)
		for _, p := range d.Peers {
			line := fmt.Sprintf("      参照 %s：日均 %.2f（有效 %d 天）", p.AssetNo, p.DailyAvg, p.ValidDays)
			if p.Trimmed {
				line += fmt.Sprintf("｜原始 %.2f，已按分位数截尾", p.RawDailyAvg)
			}
			fmt.Println(line)
		}
	}
}
