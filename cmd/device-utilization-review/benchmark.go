package main

// benchmark 子命令：人工拼表 vs 本产品的对照。
//
// 「惊艳点」不能只写在文档里。这一条把「月末 2–3 小时人肉拼表」变成
// 一个可复现的数字：同一批设备上，人工口径（照设备科现在的 Excel 做法
// 逐台翻流水）与本产品各跑一遍，比耗时、比识别出的设备数、比口径变更后
// 的重算耗时，最后落一份带逐台差异清单的报告。
//
// 两条口径都摆出来：
//
//	现有做法档 —— 人工现在的八步，不查完备度、不按状态过滤、不算观察期、
//	               按字面查台账编号。这是设备科今天真实在做的事。
//	口径做全档 —— 把本产品多出来的三项检查都手工做上，再算一遍耗时。
//	               这一档回答「就算人工把口径做全了，还要多久」。
//
// 人工侧的耗时是**成本模型推算值**（参数可覆盖，报告里逐项列出并做敏感度
// 分析）；产品侧是**本机墙钟实测**。两者不是一回事，报告里写明。

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"device-utilization-review/internal/benchmark"
)

// benchmarkOptions benchmark 子命令的参数。
type benchmarkOptions struct {
	// samples 基准集 / 样例目录。
	samples string
	// truth 真值标签文件路径。
	truth string
	// outDir 报告输出目录。
	outDir string
	// reportPath 报告文件路径（留空 = 输出目录下的 benchmark.md）。
	reportPath string
	// diffPath 差异表路径（留空 = 输出目录下的 benchmark-diff.csv）。
	diffPath string
	// threshold 闲置阈值。
	threshold float64
	// windowDays 近期窗口天数。
	windowDays int
	// minCoverageDays 完备度口径的最少有效天数。
	minCoverageDays int
	// observationDays 新装设备观察期天数。
	observationDays int
	// at 评估时点（留空取数据最大时间）。
	at string
	// manualSecondsPerDevice 人工基线：每台设备固定开销（秒）。
	manualSecondsPerDevice float64
	// manualSecondsPerRow 人工基线：每行核对开销（秒）。
	manualSecondsPerRow float64
	// manualSecondsPerUnresolved 人工基线：编号对不上台账的额外开销（秒）。
	manualSecondsPerUnresolved float64
	// manualRerunFactor 人工基线：口径变更整表重做系数。
	manualRerunFactor float64
	// manualSecondsPerCompletenessCheck 人工基线：查数据完备度的额外开销（每台）。
	manualSecondsPerCompletenessCheck float64
	// manualSecondsPerStatusCheck 人工基线：查台账状态的额外开销（每台）。
	manualSecondsPerStatusCheck float64
	// manualSecondsPerObservationCheck 人工基线：算新装观察期的额外开销（每台）。
	manualSecondsPerObservationCheck float64
	// rerunThreshold 口径变更重算用的新阈值。
	rerunThreshold float64
}

// runBenchmarkGen 生成基准集。
//
// 基准集是合成的，但**确定性**：同一份代码永远长成同一个样子（不用
// math/rand，用固定种子的线性同余），换 Go 版本也不会变 —— 数字要能复现。
func runBenchmarkGen(args []string) error {
	fs := flag.NewFlagSet("benchmark-gen", flag.ContinueOnError)
	out := fs.String("out", "tests/benchmark/data", "基准集输出目录")
	if err := fs.Parse(args); err != nil {
		return err
	}
	corpus, err := benchmark.GenerateCorpus(*out)
	if err != nil {
		return err
	}
	byTier := map[benchmark.Tier]int{}
	for _, d := range corpus.Devices {
		byTier[d.Tier]++
	}
	fmt.Printf("基准集已生成: %s\n", *out)
	fmt.Printf("设备 %d 台 ｜ 流水 %d 行 ｜ 脏行 %d 条\n",
		len(corpus.Devices), corpus.Rows, corpus.DirtyRows)
	for _, t := range []benchmark.Tier{
		benchmark.TierHigh, benchmark.TierMid, benchmark.TierLow, benchmark.TierBorderline,
		benchmark.TierRepair, benchmark.TierSeasonal, benchmark.TierNew,
		benchmark.TierGap, benchmark.TierAliasDrift, benchmark.TierUnbound,
	} {
		fmt.Printf("  %-12s %d 台\n", t, byTier[t])
	}
	fmt.Println("（基准集只用于计时与识别能力对照，不参与通过判定；参与通过判定的是 tests/gold/ 的人工标注用例集）")
	return nil
}

// runBenchmark 跑对照并落盘。
func runBenchmark(args []string) error {
	fs := flag.NewFlagSet("benchmark", flag.ContinueOnError)
	opts := benchmarkOptions{}
	fs.StringVar(&opts.samples, "samples", "tests/benchmark/data", "基准集 / 样例目录")
	fs.StringVar(&opts.truth, "truth", "", "真值标签文件路径（留空 = 取样例目录下的 truth.csv；没有就跳过真值对照）")
	fs.StringVar(&opts.outDir, "out-dir", "reports", "报告输出目录")
	fs.StringVar(&opts.reportPath, "out", "", "报告文件路径（留空 = <输出目录>/benchmark.md）")
	fs.StringVar(&opts.diffPath, "diff-out", "", "差异表路径（留空 = <输出目录>/benchmark-diff.csv）")
	fs.Float64Var(&opts.threshold, "threshold", benchmark.DefaultThreshold, "闲置阈值：近期日均 < 基线 × 阈值")
	fs.IntVar(&opts.windowDays, "window-days", benchmark.RecentDays, "近期窗口天数（基线窗口与之等长）")
	fs.IntVar(&opts.minCoverageDays, "min-coverage-days", 25, "完备度口径：近期窗口最少有效天数")
	fs.IntVar(&opts.observationDays, "observation-days", 60, "新装设备观察期天数（0 = 不启用过滤）")
	fs.StringVar(&opts.at, "at", "", "评估时点（2006-01-02 或 RFC3339；缺省取数据最大时间）")
	fs.Float64Var(&opts.manualSecondsPerDevice, "manual-seconds-per-device", 45, "人工基线：每台设备固定开销（秒）")
	fs.Float64Var(&opts.manualSecondsPerRow, "manual-seconds-per-row", 0.9, "人工基线：每行核对开销（秒）")
	fs.Float64Var(&opts.manualSecondsPerUnresolved, "manual-seconds-per-unresolved", 120, "人工基线：编号对不上台账的额外开销（秒）")
	fs.Float64Var(&opts.manualRerunFactor, "manual-rerun-factor", 1.0, "人工基线：口径变更整表重做系数（1.0 = 全量重做）")
	fs.Float64Var(&opts.manualSecondsPerCompletenessCheck, "manual-seconds-per-completeness-check", 10, "人工基线：查数据完备度的额外开销（每台秒数，仅口径做全档计入）")
	fs.Float64Var(&opts.manualSecondsPerStatusCheck, "manual-seconds-per-status-check", 8, "人工基线：查台账状态的额外开销（每台秒数，仅口径做全档计入）")
	fs.Float64Var(&opts.manualSecondsPerObservationCheck, "manual-seconds-per-observation-check", 12, "人工基线：算新装观察期的额外开销（每台秒数，仅口径做全档计入）")
	fs.Float64Var(&opts.rerunThreshold, "rerun-threshold", 0.35, "口径变更重算用的新阈值")
	if err := fs.Parse(args); err != nil {
		return err
	}

	truthPath := strings.TrimSpace(opts.truth)
	if truthPath == "" {
		candidate := filepath.Join(opts.samples, "truth.csv")
		if _, err := os.Stat(candidate); err == nil {
			truthPath = candidate
		}
	}

	// 人工口径：现有做法档 + 口径做全档。
	manualOpts := benchmark.DefaultManualOptions()
	manualOpts.Threshold = opts.threshold
	manualOpts.WindowDays = opts.windowDays
	manualOpts.MinCoverageDays = opts.minCoverageDays
	manualOpts.ObservationDays = opts.observationDays
	manualOpts.Cost.SecondsPerDevice = opts.manualSecondsPerDevice
	manualOpts.Cost.SecondsPerRow = opts.manualSecondsPerRow
	manualOpts.Cost.SecondsPerUnresolved = opts.manualSecondsPerUnresolved
	manualOpts.Cost.RerunFactor = opts.manualRerunFactor
	manualOpts.Cost.SecondsPerCompletenessCheck = opts.manualSecondsPerCompletenessCheck
	manualOpts.Cost.SecondsPerStatusCheck = opts.manualSecondsPerStatusCheck
	manualOpts.Cost.SecondsPerObservationCheck = opts.manualSecondsPerObservationCheck

	manual, err := benchmark.RunManual(opts.samples, manualOpts)
	if err != nil {
		return err
	}

	fullOpts := manualOpts
	fullOpts.CheckCompleteness = true
	fullOpts.FilterLedgerStatus = true
	fullOpts.ApplyObservationPeriod = true
	fullOpts.MatchAliasNormalized = true
	fullManual, err := benchmark.RunManual(opts.samples, fullOpts)
	if err != nil {
		return err
	}

	// 本产品判定主路径。
	productOpts := benchmark.DefaultProductOptions()
	productOpts.Samples = opts.samples
	productOpts.Threshold = opts.threshold
	productOpts.WindowDays = opts.windowDays
	productOpts.MinCoverageDays = opts.minCoverageDays
	productOpts.ObservationDays = opts.observationDays
	if strings.TrimSpace(opts.at) != "" {
		t, err := parseEvalTime(opts.at)
		if err != nil {
			return err
		}
		productOpts.EvalTime = t
	}

	product, err := benchmark.RunProduct(productOpts)
	if err != nil {
		return err
	}

	// 口径变更重算：改阈值。
	rerunOpts := productOpts
	rerunOpts.Threshold = opts.rerunThreshold
	rerun, err := benchmark.RunProduct(rerunOpts)
	if err != nil {
		return err
	}

	// 口径变更重算：换基线算法。
	baselineArm, err := benchmark.RunBaselineArms(productOpts)
	if err != nil {
		return err
	}

	// 真值对照（没有真值文件就只比两侧）。
	var truth []benchmark.TruthRow
	if truthPath != "" {
		truth, err = benchmark.LoadTruth(truthPath)
		if err != nil {
			return err
		}
	}
	cmp := benchmark.Compare(truth, manual, product)
	timing := benchmark.CompareTiming(manual, product, manualOpts, rerun, baselineArm)
	sens := benchmark.Sensitivity(manual, product.Timing.Total.Seconds(), manualOpts.Cost)

	var corpus *benchmark.Corpus
	if len(truth) > 0 {
		// 基准集概况从**实际读到的真值表**统计，而不是从生成器重算一遍 ——
		// 指到别的样例目录时，档位分布也得跟着那份数据走。
		corpus = &benchmark.Corpus{
			Devices:   make([]benchmark.Device, 0, len(truth)),
			Truth:     truth,
			Rows:      product.RawRows,
			DirtyRows: product.DirtyRows,
			End:       product.EvalTime,
		}
		corpus.Start = product.EvalTime.AddDate(0, 0, -(benchmark.CorpusDays - 1))
		for _, t := range truth {
			corpus.Devices = append(corpus.Devices, benchmark.Device{
				VendorCode: t.VendorCode,
				AssetNo:    t.AssetNo,
				Tier:       t.Tier,
				Truth:      t.Truth,
				Note:       t.Note,
			})
		}
	}

	in := benchmark.ReportInput{
		Samples:     opts.samples,
		TruthFile:   truthPath,
		ManualOpts:  manualOpts,
		ProductOpts: productOpts,
		Comparison:  cmp,
		Timing:      timing,
		Sensitivity: sens,
		BaselineArm: baselineArm,
		Rerun:       rerun,
		Corpus:      corpus,
		GeneratedAt: time.Now(),
	}
	body := benchmark.RenderReport(in)

	reportPath := strings.TrimSpace(opts.reportPath)
	if reportPath == "" {
		reportPath = filepath.Join(opts.outDir, "benchmark.md")
	}
	diffPath := strings.TrimSpace(opts.diffPath)
	if diffPath == "" {
		diffPath = filepath.Join(opts.outDir, "benchmark-diff.csv")
	}
	if err := benchmark.WriteReport(reportPath, body); err != nil {
		return err
	}
	if err := benchmark.WriteDiffCSV(diffPath, cmp); err != nil {
		return err
	}

	printBenchmarkSummary(reportPath, diffPath, manual, fullManual, product, rerun, baselineArm, cmp, timing, opts)
	return nil
}

// printBenchmarkSummary 把结论打到标准输出（对话里能直接看到数）。
func printBenchmarkSummary(reportPath, diffPath string,
	manual, fullManual *benchmark.ManualResult,
	product, rerun *benchmark.ProductResult,
	baselineArm *benchmark.BaselineArmResult,
	cmp *benchmark.Comparison,
	timing benchmark.TimingComparison,
	opts benchmarkOptions) {
	fmt.Println("=== 人工拼表 vs 本产品 ===")
	fmt.Printf("样本目录: %s\n", opts.samples)
	fmt.Printf("设备台数: 人工口径看到 %d 台 ｜ 本产品判定 %d 台\n", len(manual.Devices), product.Devices)
	fmt.Printf("流水行数: 人工逐行核对 %d 行（剔掉 %d 行异常）｜ 本产品读入 %d 行（脏行 %d 行）\n",
		manual.TotalRows, manual.SkippedRows, product.RawRows, product.DirtyRows)
	fmt.Println()
	fmt.Println("耗时:")
	fmt.Printf("  人工拼表（现有做法，模型推算）: %s\n", benchmark.FormatDuration(timing.ManualSeconds))
	fmt.Printf("  人工拼表（口径做全，模型推算）: %s\n", benchmark.FormatDuration(fullManual.TotalSeconds))
	fmt.Printf("  本产品首次判定（实测）      : %s\n", benchmark.FormatDuration(timing.ProductSeconds))
	fmt.Printf("  本产品改阈值后重算（实测）  : %s\n", benchmark.FormatDuration(timing.ProductRerunSeconds))
	fmt.Printf("  本产品换基线后重算（实测）  : %s\n", benchmark.FormatDuration(timing.ProductBaselineRerunSeconds))
	fmt.Printf("  人工口径变更后重做（推算）  : %s\n", benchmark.FormatDuration(timing.ManualRerunSeconds))
	fmt.Printf("  压缩倍数：首次 %s ｜ 口径变更 %s\n", benchmark.FormatRatio(timing.Compression), benchmark.FormatRatio(timing.RerunCompression))
	fmt.Println()
	fmt.Println("识别差异:")
	fmt.Printf("  两侧都判闲置: %d 台\n", len(cmp.BothIdle))
	fmt.Printf("  仅人工判闲置: %d 台\n", len(cmp.ManualOnlyIdle))
	fmt.Printf("  仅本产品判闲置: %d 台\n", len(cmp.ProductOnlyIdle))
	fmt.Printf("  人工判不出: %d 台 ｜ 本产品未出结论: %d 台\n", cmp.ManualUnresolved, cmp.ProductUnresolved)
	fmt.Println()
	fmt.Println("相对基准集真值:")
	fmt.Printf("  人工: 误报 %d 台 / 漏报 %d 台\n", len(cmp.ManualFP), len(cmp.ManualFN))
	fmt.Printf("  本产品: 误报 %d 台 / 漏报 %d 台\n", len(cmp.ProductFP), len(cmp.ProductFN))
	fmt.Printf("  边界档（不计入）: %d 台\n", len(cmp.Borderline))
	if baselineArm != nil {
		fmt.Printf("  换基线算法后结论相反: %d 台\n", baselineArm.Flipped)
	}
	fmt.Println()
	fmt.Printf("报告: %s\n", reportPath)
	fmt.Printf("差异表: %s\n", diffPath)
}
