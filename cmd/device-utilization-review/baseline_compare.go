package main

// 三基线横向对比的命令行入口。
//
// 为什么要有这条命令：设备科对「这台到底算不算闲置」的分歧，多数不是算错了，
// 而是**参照系不同** —— 跟自己的上一段比、跟同科室同型号的他机比、跟自
// 历史多段窗口的中位数比，同一台机器能得出三种结论。这条命令把三种参照系
// 并排摆成一张表（reports/baseline-compare.csv + .json），主管当场就能裁定，
// 评审材料也引得动。
//
// 源产品侧的可核路径：`github_ref/victoriametrics/lib/protoparser/zabbixconnector/parser_test.go`
// 的 `compareRows()` —— 先比行数再逐行比字段，差异位置报出来。对比表的形态
// 照这个来：按行定位，差异落在具体哪两列。

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"device-utilization-review/internal/baseline"
	"device-utilization-review/internal/verdict"
)

// baselineCompareOptions baseline-compare 子命令的参数。
type baselineCompareOptions struct {
	// samples 样例 / 投递目录（不落库路径）。
	samples string
	// storeDir 事实库存放目录（落库路径）。
	storeDir string
	// backend 存储后端：sqlite | file。
	backend string
	// metric 指标名。
	metric string
	// source 来源标识（口径分区；空 = 不限）。
	source string
	// windowDays 近期窗口天数；基线窗口与之等长。
	windowDays int
	// denominator 日均分母口径。
	denominator string
	// alignment 基线窗口对齐方式。
	alignment string
	// threshold 闲置阈值比例。
	threshold float64
	// at 评估时点（2006-01-02 或 RFC3339）；缺省取数据最大时间。
	at string
	// minCoverageDays 近期窗口最少有效采样日。
	minCoverageDays int
	// minSampleDays 基线窗口最少有效采样日。
	minSampleDays int
	// maxGapDays 基线允许的最长连续缺口天数。
	maxGapDays int
	// peerMinPool 同类设备池最少参照设备台数。
	peerMinPool int
	// peerTrimQuantile 池内离群截尾分位数。
	peerTrimQuantile float64
	// peerWindowDays 参照设备取数窗口天数。
	peerWindowDays int
	// windowCount 滚动中位数取近几段等长窗口。
	windowCount int
	// observationDays 新装设备观察期天数（R6 排除态用）。
	observationDays int
	// configPath 配置文件路径。
	configPath string
	// out 对比表 CSV 输出路径。
	out string
	// jsonOut 对比表 JSON 输出路径（留空 = 与 CSV 同名换后缀）。
	jsonOut string
	// jsonOutput 机器可读输出打到标准输出。
	jsonOutput bool
}

// runBaselineCompare 跑三基线横向对比并落盘。
func runBaselineCompare(args []string) error {
	fs := flag.NewFlagSet("baseline-compare", flag.ContinueOnError)
	opts := baselineCompareOptions{}
	fs.StringVar(&opts.samples, "samples", "tests/samples", "样例/投递目录（不落库路径）")
	fs.StringVar(&opts.storeDir, "store", "", "事实库存放目录（留空则走 --samples 现算路径）")
	fs.StringVar(&opts.backend, "backend", "", "存储后端：sqlite | file（留空取配置 store.backend）")
	fs.StringVar(&opts.metric, "metric", baseline.MetricUsageCount, "指标名")
	fs.StringVar(&opts.source, "source", "", "来源标识（口径分区；留空 = 不限来源）")
	fs.IntVar(&opts.windowDays, "window-days", 30, "近期窗口天数（基线窗口与之等长）")
	fs.StringVar(&opts.denominator, "denominator", "",
		"日均分母口径：valid_days（缺采样不进分母）| natural_days（缺采样按 0 计入）；缺省取配置文件里的口径")
	fs.StringVar(&opts.alignment, "alignment", "",
		"基线窗口对齐方式：weekday（同一星期几）| adjacent（紧邻上一段等长窗口）；缺省取配置文件里的口径")
	fs.Float64Var(&opts.threshold, "threshold", 0.3, "闲置阈值：近期日均 < 基线 × 阈值")
	fs.StringVar(&opts.at, "at", "", "评估时点（2006-01-02 或 RFC3339），缺省取数据最大时间")
	fs.IntVar(&opts.minCoverageDays, "min-coverage-days", 25, "近期窗口最少有效采样日；不足判数据不全（0 = 不设下限）")
	fs.IntVar(&opts.minSampleDays, "min-sample-days", 0, "基线窗口最少有效采样日；不足判基线不可用（0 = 不设下限）")
	fs.IntVar(&opts.maxGapDays, "max-gap-days", 0, "基线允许的最长连续采集缺口天数（0 = 不限制）")
	fs.IntVar(&opts.peerMinPool, "peer-min-pool", baseline.DefaultPeerMinPool,
		"同类设备池最少参照设备台数（不含本机）；不足判设备池不足")
	fs.Float64Var(&opts.peerTrimQuantile, "peer-trim-quantile", baseline.DefaultPeerTrimQuantile,
		"池内离群截尾分位数（0 = 不截尾；参照设备太少时自动不截尾）")
	fs.IntVar(&opts.peerWindowDays, "peer-window-days", 0,
		"参照设备取数窗口天数（0 = 与近期窗口同长，横向对比）")
	fs.IntVar(&opts.windowCount, "window-count", baseline.DefaultRollingWindowCount,
		"滚动中位数取近几段等长窗口")
	fs.IntVar(&opts.observationDays, "observation-days", 0,
		"新装设备观察期天数（R6 排除态用；0 = 取配置文件里的口径）")
	fs.StringVar(&opts.configPath, "config", "", "配置文件路径（缺省 config/config.yaml，不存在则用内置默认值）")
	fs.StringVar(&opts.out, "out", filepath.Join("reports", "baseline-compare.csv"), "对比表 CSV 输出路径")
	fs.StringVar(&opts.jsonOut, "json-out", "", "对比表 JSON 输出路径（留空 = 与 CSV 同名换后缀）")
	fs.BoolVar(&opts.jsonOutput, "json", false, "把对比结果打到标准输出（机器可读）")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := loadRuntimeConfig(opts.configPath)
	if err != nil {
		return err
	}

	denomName := strings.TrimSpace(opts.denominator)
	if denomName == "" {
		denomName = cfg.Evaluation.BaselineDenominator
	}
	denom, err := parseDenominator(denomName)
	if err != nil {
		return err
	}
	alignName := strings.TrimSpace(opts.alignment)
	if alignName == "" {
		alignName = cfg.Evaluation.BaselineAlignment
	}
	align, err := parseAlignment(alignName)
	if err != nil {
		return err
	}

	// 事实行：现算路径从厂商投递目录来，落库路径从事实库来。
	req := baseline.Request{
		Metric:      strings.TrimSpace(opts.metric),
		Source:      strings.TrimSpace(opts.source),
		WindowDays:  opts.windowDays,
		Denominator: denom,
		Alignment:   align,
		Threshold:   opts.threshold,
	}
	facts, codes, err := loadBaselineFacts(baselineCompareAsBaselineOptions(opts), req)
	if err != nil {
		return err
	}
	if len(facts) == 0 {
		return fmt.Errorf("没有事实行，算不出三基线横向对比")
	}

	var evalTime time.Time
	if strings.TrimSpace(opts.at) != "" {
		t, err := parseEvalTime(opts.at)
		if err != nil {
			return err
		}
		evalTime = t
	}
	if evalTime.IsZero() {
		evalTime = verdict.EvalTimeOf(facts)
	}

	// 同类设备池按资产台账的型号 + 科室归集；R6 排除态与已注销设备不进池。
	led, err := loadPeerLedger(opts.samples)
	if err != nil {
		return err
	}
	observationDays := opts.observationDays
	if observationDays <= 0 {
		observationDays = cfg.Evaluation.ObservationDays
	}
	excluded := peerExcludedAssets(led, evalTime, observationDays, codes)

	base := baseline.Options{
		Metric:        req.Metric,
		Source:        req.Source,
		WindowDays:    req.WindowDays,
		Denominator:   req.Denominator,
		Alignment:     req.Alignment,
		Threshold:     req.Threshold,
		EvalTime:      evalTime,
		MinSampleDays: opts.minSampleDays,
		MaxGapDays:    opts.maxGapDays,
	}
	calc := baseline.CompareOptions{
		Self: base,
		Peer: baseline.PeerOptions{
			Options:          base,
			Cohort:           baseline.NewLedgerCohorts(led, excluded),
			MinPoolSize:      opts.peerMinPool,
			PeerWindowDays:   opts.peerWindowDays,
			TrimQuantile:     opts.peerTrimQuantile,
			PeerMinValidDays: baseline.DefaultPeerMinValidDays,
		},
		Rolling: baseline.RollingOptions{
			Options:     base,
			WindowCount: opts.windowCount,
		},
		MinCoverageDays: opts.minCoverageDays,
	}

	devices := baseline.CompareAll(facts, calc)
	// R6 排除态的设备这一期不判闲置（调拨在途 / 返修停机 / 季节性停用 /
	// 观察期未满 / 已注销），不进对比表 —— 与 report 的判定清单同一口径。
	devices = filterCompareExcluded(devices, excluded)
	if len(devices) == 0 {
		return fmt.Errorf("没有可对比的设备")
	}
	// 厂商侧编号回显：设备科看的是机器上的铭牌号，不是台账编号。
	for i := range devices {
		devices[i].DeviceCode = primaryVendorCode(codes[devices[i].AssetNo])
	}

	summary := baseline.BuildCompareSummary(devices, calc, evalTime)

	csvPath := strings.TrimSpace(opts.out)
	if csvPath == "" {
		return fmt.Errorf("--out 不能为空")
	}
	jsonPath := strings.TrimSpace(opts.jsonOut)
	if jsonPath == "" {
		jsonPath = strings.TrimSuffix(csvPath, filepath.Ext(csvPath)) + ".json"
	}
	if err := baseline.WriteCompareCSV(csvPath, devices); err != nil {
		return fmt.Errorf("写对比表 %s: %w", csvPath, err)
	}
	if err := baseline.WriteCompareJSON(jsonPath, summary); err != nil {
		return fmt.Errorf("写对比表 %s: %w", jsonPath, err)
	}

	if opts.jsonOutput {
		return printCompareJSON(summary)
	}
	printCompare(summary, csvPath, jsonPath, excluded)
	return nil
}

// filterCompareExcluded 去掉 R6 排除态的设备（这一期不判闲置，不进对比表）。
func filterCompareExcluded(devices []baseline.CompareDevice, excluded map[string]bool) []baseline.CompareDevice {
	out := make([]baseline.CompareDevice, 0, len(devices))
	for _, d := range devices {
		if excluded[d.AssetNo] {
			continue
		}
		out = append(out, d)
	}
	return out
}

// printCompareJSON 把对比结果打到标准输出。
func printCompareJSON(summary baseline.CompareSummary) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(summary)
}

// baselineCompareAsBaselineOptions 把对比命令的参数换成取数那一步认的参数。
//
// 取数路径（厂商投递目录 / 事实库）两个子命令共用，所以参数结构也共用；
// 这里只转字段，不改语义。
func baselineCompareAsBaselineOptions(opts baselineCompareOptions) baselineOptions {
	return baselineOptions{
		samples:  opts.samples,
		storeDir: opts.storeDir,
		backend:  opts.backend,
		metric:   opts.metric,
		source:   opts.source,
	}
}

// printCompare 打印三基线横向对比的结果。
func printCompare(summary baseline.CompareSummary, csvPath, jsonPath string, excluded map[string]bool) {
	fmt.Printf("三基线横向对比 ｜ 窗口 %d 天 ｜ 对齐 %s ｜ 分母 %s ｜ 阈值 %.4g ｜ 评估时点 %s\n",
		summary.WindowDays, summary.Alignment, summary.Denominator, summary.Threshold, summary.EvalTime)
	fmt.Printf("共 %d 台设备（R6 排除 %d 台不进对比）\n", summary.Stats.Devices, len(excluded))
	fmt.Println()

	for _, algo := range summary.Algorithms {
		c := summary.Stats.ConclusionByAlgorithm[algo]
		fmt.Printf("  %s：判闲置 %d 台 ｜ 判不闲置 %d 台 ｜ 数据不全 %d 台\n",
			baseline.CompareAlgorithmDisplayName[algo],
			c[baseline.CompareConclusionIdle],
			c[baseline.CompareConclusionNotIdle],
			c[baseline.CompareConclusionInsufficientData])
	}
	fmt.Println()

	fmt.Printf("结论相反设备数：%d 台\n", summary.Stats.OppositeDevices)
	for _, pair := range sortedPairKeys(summary.Stats.OppositeByPair) {
		fmt.Printf("  %s：%d 台\n", pair, summary.Stats.OppositeByPair[pair])
	}
	for _, t := range []string{baseline.OppositeTypeShouldIdle, baseline.OppositeTypeShouldNotIdle} {
		fmt.Printf("  %s：%d 台（按设备去重）｜ %d 次（按设备 × 算法对计）\n",
			compareTypeLabel(t),
			summary.Stats.OppositeDevicesByType[t],
			summary.Stats.OppositeByType[t])
	}
	fmt.Println()

	for _, d := range summary.Devices {
		if !d.Opposite {
			continue
		}
		name := d.AssetNo
		if d.DeviceCode != "" {
			name = fmt.Sprintf("%s（%s）", d.AssetNo, d.DeviceCode)
		}
		fmt.Printf("  %s：%s\n", name, strings.Join(compareDetailLines(d), " ｜ "))
		fmt.Printf("    自身同期基线 %.4f（阈值线 %.4f）｜ 同类设备同期基线 %.4f（阈值线 %.4f）｜ 滚动中位数基线 %.4f（阈值线 %.4f）\n",
			d.Self.BaselineDailyAvg, d.Self.ThresholdLine,
			d.Peer.BaselineDailyAvg, d.Peer.ThresholdLine,
			d.Rolling.BaselineDailyAvg, d.Rolling.ThresholdLine)
	}
	fmt.Printf("\n对比表已落盘：%s\n", csvPath)
	fmt.Printf("机器可读版本：%s\n", jsonPath)
}

// compareDetailLines 结论相反的人话说明。
func compareDetailLines(d baseline.CompareDevice) []string {
	out := make([]string, 0, len(d.OppositePairs))
	for _, p := range d.OppositePairs {
		out = append(out, fmt.Sprintf("%s 判%s ↔ %s 判%s",
			baseline.CompareAlgorithmDisplayName[p.From], compareConclusionLabel(d, p.From),
			baseline.CompareAlgorithmDisplayName[p.To], compareConclusionLabel(d, p.To)))
	}
	return out
}

// compareConclusionLabel 取某种基线下的结论中文说法。
func compareConclusionLabel(d baseline.CompareDevice, algorithm string) string {
	arm := d.Self
	switch algorithm {
	case baseline.AlgorithmPeerWindow:
		arm = d.Peer
	case baseline.AlgorithmRollingMedian:
		arm = d.Rolling
	}
	switch arm.Conclusion {
	case baseline.CompareConclusionIdle:
		return "闲置"
	case baseline.CompareConclusionNotIdle:
		return "不闲置"
	case baseline.CompareConclusionInsufficientData:
		return "数据不全"
	}
	return arm.Conclusion
}

// compareTypeLabel 相反类型的中文说法。
func compareTypeLabel(t string) string {
	switch t {
	case baseline.OppositeTypeShouldIdle:
		return "该用不该（前者判闲置、后者判不闲置）"
	case baseline.OppositeTypeShouldNotIdle:
		return "该不该用（前者判不闲置、后者判闲置）"
	}
	return t
}

// sortedPairKeys 相反算法对的键，按字典序排（保证打印顺序固定）。
func sortedPairKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
