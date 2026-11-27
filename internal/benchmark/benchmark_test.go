package benchmark

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// corpusDir 生成一份基准集到临时目录，返回目录与基准集。
func corpusDir(t *testing.T) (string, *Corpus) {
	t.Helper()
	dir := t.TempDir()
	corpus, err := GenerateCorpus(dir)
	if err != nil {
		t.Fatalf("生成基准集失败: %v", err)
	}
	return dir, corpus
}

// TestCorpusIsDeterministic 基准集必须逐字节可复现 —— 数字要能复现，
// 就不能今天长一个样、明天长另一个样。
func TestCorpusIsDeterministic(t *testing.T) {
	a := t.TempDir()
	b := t.TempDir()
	if _, err := GenerateCorpus(a); err != nil {
		t.Fatalf("生成第一份基准集失败: %v", err)
	}
	if _, err := GenerateCorpus(b); err != nil {
		t.Fatalf("生成第二份基准集失败: %v", err)
	}
	for _, name := range []string{UsageFileName, LedgerFileName, TruthFileName} {
		ra, err := os.ReadFile(filepath.Join(a, name))
		if err != nil {
			t.Fatalf("读 %s: %v", name, err)
		}
		rb, err := os.ReadFile(filepath.Join(b, name))
		if err != nil {
			t.Fatalf("读 %s: %v", name, err)
		}
		if !bytes.Equal(ra, rb) {
			t.Errorf("%s 两次生成不一致（%d vs %d 字节）", name, len(ra), len(rb))
		}
	}
}

// TestCorpusMeetsScaleAndTierCoverage 基准集要够大、够覆盖：不少于 50 台，
// 高中低三档都要有，且十个档位一个不少 —— 少一个档位，对照就少一块证据。
func TestCorpusMeetsScaleAndTierCoverage(t *testing.T) {
	_, corpus := corpusDir(t)
	if len(corpus.Devices) < MinCorpusDevices {
		t.Errorf("基准集只有 %d 台设备，少于 %d 台下限", len(corpus.Devices), MinCorpusDevices)
	}
	byTier := map[Tier]int{}
	for _, d := range corpus.Devices {
		byTier[d.Tier]++
	}
	for _, tier := range []Tier{
		TierHigh, TierMid, TierLow, TierBorderline, TierRepair, TierSeasonal,
		TierNew, TierGap, TierAliasDrift, TierUnbound,
	} {
		if byTier[tier] == 0 {
			t.Errorf("档位 %s 一台都没有", tier)
		}
	}
	// 高中低三档每档至少 5 台 —— 少于 5 台，结论就是个案。
	for _, tier := range []Tier{TierHigh, TierMid, TierLow} {
		if byTier[tier] < 5 {
			t.Errorf("档位 %s 只有 %d 台，少于 5 台", tier, byTier[tier])
		}
	}
	if corpus.Rows < 1000 {
		t.Errorf("基准集只有 %d 行流水，规模不足以计时对照", corpus.Rows)
	}
	if corpus.DirtyRows < 10 {
		t.Errorf("基准集只掺了 %d 条脏行，测不出脏行处理的口径", corpus.DirtyRows)
	}
}

// TestCorpusTruthLabelsFollowTier 真值标签必须与档位一致 —— 真值错了，
// 整份对照报告的误报漏报就全是错的。
func TestCorpusTruthLabelsFollowTier(t *testing.T) {
	_, corpus := corpusDir(t)
	want := map[Tier]string{
		TierHigh:       TruthNotIdle,
		TierMid:        TruthNotIdle,
		TierLow:        TruthIdle,
		TierAliasDrift: TruthIdle,
		TierBorderline: TruthBorderline,
		TierRepair:     TruthExcluded,
		TierSeasonal:   TruthExcluded,
		TierNew:        TruthExcluded,
		TierGap:        TruthIncomplete,
		TierUnbound:    TruthUndecidable,
	}
	for _, d := range corpus.Devices {
		if got := want[d.Tier]; got != d.Truth {
			t.Errorf("设备 %s（档位 %s）真值标签是 %s，应为 %s", d.VendorCode, d.Tier, d.Truth, got)
		}
	}
}

// TestCorpusAliasDriftAndUnboundAreConstructedRight 别名漂移档与查无此机档
// 是整个对照里最有意思的两档 —— 构造错了，差异清单就编不出真实原因。
func TestCorpusAliasDriftAndUnboundAreConstructedRight(t *testing.T) {
	_, corpus := corpusDir(t)
	drift, unbound := 0, 0
	for _, d := range corpus.Devices {
		switch d.Tier {
		case TierAliasDrift:
			drift++
			if d.LedgerAlias == d.VendorCode {
				t.Errorf("设备 %s 的台账别名与厂商编号相同，写法漂移没构造出来", d.VendorCode)
			}
			if !strings.Contains(d.LedgerAlias, " ") {
				t.Errorf("设备 %s 的台账别名 %q 里没有空格，写法漂移没构造出来", d.VendorCode, d.LedgerAlias)
			}
		case TierUnbound:
			unbound++
			if d.AssetNo != "" || d.LedgerAlias != "" {
				t.Errorf("设备 %s 是台账查无此机档，却给出了资产编号 %q / 别名 %q",
					d.VendorCode, d.AssetNo, d.LedgerAlias)
			}
		}
	}
	if drift == 0 || unbound == 0 {
		t.Errorf("别名漂移 %d 台、查无此机 %d 台，两档都得有台数", drift, unbound)
	}
}

// TestManualSkipsDirtyRowsAndCountsThem 脏行要被剔掉并计数 —— 人工看表时
// 也会剔掉它们，但剔掉这件事本身要记在账上。
func TestManualSkipsDirtyRowsAndCountsThem(t *testing.T) {
	dir, corpus := corpusDir(t)
	opts := DefaultManualOptions()
	res, err := RunManual(dir, opts)
	if err != nil {
		t.Fatalf("跑人工基线失败: %v", err)
	}
	if res.SkippedRows < 10 {
		t.Errorf("人工只剔掉 %d 行异常，脏行没被认出来", res.SkippedRows)
	}
	// 剔掉的行不能变成任何一台设备的用量。
	for _, d := range res.Devices {
		if d.KeptRows+d.SkippedRows != d.Rows {
			t.Errorf("设备 %s 保留 %d 行 + 剔掉 %d 行 != 看过的 %d 行",
				d.VendorCode, d.KeptRows, d.SkippedRows, d.Rows)
		}
	}
	_ = corpus
}

// TestManualLiteralLookupCannotResolveAliasDrift 按字面查表（Excel VLOOKUP
// 的语义）查不到写法漂移的编号 —— 这正是那批设备被人工漏掉的真实原因。
func TestManualLiteralLookupCannotResolveAliasDrift(t *testing.T) {
	dir, corpus := corpusDir(t)
	res, err := RunManual(dir, DefaultManualOptions())
	if err != nil {
		t.Fatalf("跑人工基线失败: %v", err)
	}
	drift := map[string]bool{}
	for _, d := range corpus.Devices {
		if d.Tier == TierAliasDrift {
			drift[d.VendorCode] = true
		}
	}
	found := 0
	for _, d := range res.Devices {
		if !drift[d.VendorCode] {
			continue
		}
		found++
		if d.Outcome != ManualUnresolved {
			t.Errorf("设备 %s（别名写法漂移）人工结论是 %s，应为判不出（按字面查表对不上）",
				d.VendorCode, d.Outcome)
		}
	}
	if found != len(drift) {
		t.Errorf("别名漂移档 %d 台，人工基线里只碰到 %d 台", len(drift), found)
	}
}

// TestManualNormalizedLookupResolvesAliasDrift 编号归一后就能查到 ——
// 本产品的实体键绑定做的事。
func TestManualNormalizedLookupResolvesAliasDrift(t *testing.T) {
	dir, corpus := corpusDir(t)
	opts := DefaultManualOptions()
	opts.MatchAliasNormalized = true
	res, err := RunManual(dir, opts)
	if err != nil {
		t.Fatalf("跑人工基线失败: %v", err)
	}
	drift := map[string]bool{}
	for _, d := range corpus.Devices {
		if d.Tier == TierAliasDrift {
			drift[d.VendorCode] = true
		}
	}
	for _, d := range res.Devices {
		if drift[d.VendorCode] && d.Outcome == ManualUnresolved {
			t.Errorf("设备 %s 归一查表后仍判不出", d.VendorCode)
		}
	}
}

// TestManualHasNoBaselineForNewDevices 新装设备只有 10 天流水，上一段窗口
// 是空的 —— 人工比不出基线，只能判不出。
func TestManualHasNoBaselineForNewDevices(t *testing.T) {
	dir, corpus := corpusDir(t)
	res, err := RunManual(dir, DefaultManualOptions())
	if err != nil {
		t.Fatalf("跑人工基线失败: %v", err)
	}
	newDevs := map[string]bool{}
	for _, d := range corpus.Devices {
		if d.Tier == TierNew {
			newDevs[d.VendorCode] = true
		}
	}
	seen := 0
	for _, d := range res.Devices {
		if !newDevs[d.VendorCode] {
			continue
		}
		seen++
		if d.Outcome != ManualNoBaseline {
			t.Errorf("设备 %s（新装仅 %d 天）人工结论是 %s，应为「没有上一段可比」",
				d.VendorCode, NewObservedDays, d.Outcome)
		}
	}
	if seen != len(newDevs) {
		t.Errorf("新装档 %d 台，人工基线里只碰到 %d 台", len(newDevs), seen)
	}
	if res.NoBaselineCodes != len(newDevs) {
		t.Errorf("「没有上一段可比」计了 %d 台，应为 %d 台", res.NoBaselineCodes, len(newDevs))
	}
}

// TestManualCostModelScales 参数改一改，总耗时要跟着按公式变 —— 报告里的
// 每个数字都随这组参数走，参数与数字对不上，报告就是空话。
func TestManualCostModelScales(t *testing.T) {
	dir, _ := corpusDir(t)
	base := DefaultManualOptions()
	baseRes, err := RunManual(dir, base)
	if err != nil {
		t.Fatalf("跑人工基线失败: %v", err)
	}
	// 每行核对开销翻倍 → 总耗时应增加 行数 × 原每行开销。
	doubled := base
	doubled.Cost.SecondsPerRow = base.Cost.SecondsPerRow * 2
	doubledRes, err := RunManual(dir, doubled)
	if err != nil {
		t.Fatalf("跑人工基线失败: %v", err)
	}
	want := baseRes.TotalSeconds + base.Cost.SecondsPerRow*float64(baseRes.TotalRows)
	if diff := doubledRes.TotalSeconds - want; diff > 1e-6 || diff < -1e-6 {
		t.Errorf("每行开销翻倍后总耗时 %.3f，应为 %.3f", doubledRes.TotalSeconds, want)
	}
	// 编号对不上的台数越多，额外开销越大。
	if baseRes.UnresolvedCodes == 0 {
		t.Errorf("人工基线里没有「编号对不上台账」的设备，对照测不出绑定缺口")
	}
}

// TestManualFullChecklistRemovesFalsePositives 把本产品多出来的三项检查
// 都手工做上之后，人工口径的误报应当归零 —— 这一档回答「就算人工把
// 口径做全了，结论也该一样，只是慢」。
func TestManualFullChecklistRemovesFalsePositives(t *testing.T) {
	dir, corpus := corpusDir(t)
	plain, err := RunManual(dir, DefaultManualOptions())
	if err != nil {
		t.Fatalf("跑人工基线失败: %v", err)
	}
	full := DefaultManualOptions()
	full.CheckCompleteness = true
	full.FilterLedgerStatus = true
	full.ApplyObservationPeriod = true
	full.MatchAliasNormalized = true
	fullRes, err := RunManual(dir, full)
	if err != nil {
		t.Fatalf("跑人工基线失败: %v", err)
	}
	truth, err := LoadTruth(filepath.Join(dir, TruthFileName))
	if err != nil {
		t.Fatalf("读真值失败: %v", err)
	}
	plainCmp := Compare(truth, plain, &ProductResult{})
	fullCmp := Compare(truth, fullRes, &ProductResult{})
	if len(plainCmp.ManualFP) == 0 {
		t.Fatalf("现有做法档没有误报，测不出三项检查的价值")
	}
	if len(fullCmp.ManualFP) != 0 {
		t.Errorf("口径做全档仍有 %d 台误报：%v", len(fullCmp.ManualFP), fullCmp.ManualFP)
	}
	// 口径做全更慢 —— 这就是「靠人硬扛口径」的真实代价。
	if fullRes.TotalSeconds <= plain.TotalSeconds {
		t.Errorf("口径做全档耗时 %.1f 秒，不应快于现有做法的 %.1f 秒",
			fullRes.TotalSeconds, plain.TotalSeconds)
	}
	_ = corpus
}

// TestProductPathFindsIdleAndAbstains 判定主路径要在基准集上跑出预期形状：
// 真闲置的判闲置，数据不全的判数据不全，排除态的不出结论。
func TestProductPathFindsIdleAndAbstains(t *testing.T) {
	dir, corpus := corpusDir(t)
	opts := DefaultProductOptions()
	opts.Samples = dir
	opts.ObservationDays = 60
	res, err := RunProduct(opts)
	if err != nil {
		t.Fatalf("跑本产品判定失败: %v", err)
	}
	byVendor := map[string]verdictOf{}
	for _, v := range res.Verdicts {
		byVendor[v.DeviceCode] = verdictOf{v.Verdict, v.AssetNo}
	}
	for _, d := range corpus.Devices {
		switch d.Tier {
		case TierLow, TierAliasDrift:
			got, ok := byVendor[d.VendorCode]
			if !ok {
				t.Errorf("设备 %s（真值应判闲置）没有出判定", d.VendorCode)
				continue
			}
			if got.verdict != "idle" {
				t.Errorf("设备 %s（真值应判闲置）判成 %s", d.VendorCode, got.verdict)
			}
		case TierGap:
			got, ok := byVendor[d.VendorCode]
			if !ok {
				t.Errorf("设备 %s（采集缺口）没有出判定", d.VendorCode)
				continue
			}
			if got.verdict != "insufficient_data" {
				t.Errorf("设备 %s（采集缺口）判成 %s，应为 insufficient_data", d.VendorCode, got.verdict)
			}
		case TierRepair, TierSeasonal, TierNew:
			if got, ok := byVendor[d.VendorCode]; ok {
				t.Errorf("设备 %s（排除态）不该出结论，却出了 %s", d.VendorCode, got.verdict)
			}
		}
	}
	if res.Excluded < 4 {
		t.Errorf("排除态只排除了 %d 台，预期至少 4 台（返修 2 / 季节停用 1 / 新装 2）", res.Excluded)
	}
	if res.Insufficient != 2 {
		t.Errorf("判数据不全 %d 台，预期 2 台（采集缺口档）", res.Insufficient)
	}
}

// verdictOf 判定结论的小结构。
type verdictOf struct {
	verdict string
	assetNo string
}

// TestCompareAgainstTruth 产品零误报零漏报、人工有误报有漏报 —— 这两个
// 数字是本条任务的核心结论，必须由三方对照独立算出来。
func TestCompareAgainstTruth(t *testing.T) {
	dir, _ := corpusDir(t)
	truth, err := LoadTruth(filepath.Join(dir, TruthFileName))
	if err != nil {
		t.Fatalf("读真值失败: %v", err)
	}
	manual, err := RunManual(dir, DefaultManualOptions())
	if err != nil {
		t.Fatalf("跑人工基线失败: %v", err)
	}
	opts := DefaultProductOptions()
	opts.Samples = dir
	opts.ObservationDays = 60
	product, err := RunProduct(opts)
	if err != nil {
		t.Fatalf("跑本产品判定失败: %v", err)
	}
	cmp := Compare(truth, manual, product)

	if len(cmp.ProductFP) != 0 {
		t.Errorf("本产品有 %d 台误报：%v", len(cmp.ProductFP), cmp.ProductFP)
	}
	if len(cmp.ProductFN) != 0 {
		t.Errorf("本产品有 %d 台漏报：%v", len(cmp.ProductFN), cmp.ProductFN)
	}
	if len(cmp.ManualFP) == 0 {
		t.Errorf("人工口径一台误报都没有，测不出差别")
	}
	if len(cmp.ManualFN) == 0 {
		t.Errorf("人工口径一台漏报都没有，测不出差别")
	}
	// 每条差异都要写清原因 —— 没原因的差异清单等于没写。
	for _, items := range [][]DiffItem{cmp.ManualFP, cmp.ManualFN, cmp.ProductFP, cmp.ProductFN} {
		for _, it := range items {
			if strings.TrimSpace(it.Reason) == "" {
				t.Errorf("差异 %s 没写原因", it.VendorCode)
			}
		}
	}
}

// TestBorderlineNotCounted 边界档不计误报也不计漏报 —— 它们的结论本就
// 取决于口径，拿它们记功记过都不对。
func TestBorderlineNotCounted(t *testing.T) {
	dir, corpus := corpusDir(t)
	truth, err := LoadTruth(filepath.Join(dir, TruthFileName))
	if err != nil {
		t.Fatalf("读真值失败: %v", err)
	}
	manual, err := RunManual(dir, DefaultManualOptions())
	if err != nil {
		t.Fatalf("跑人工基线失败: %v", err)
	}
	opts := DefaultProductOptions()
	opts.Samples = dir
	opts.ObservationDays = 60
	product, err := RunProduct(opts)
	if err != nil {
		t.Fatalf("跑本产品判定失败: %v", err)
	}
	cmp := Compare(truth, manual, product)
	borderline := map[string]bool{}
	for _, d := range corpus.Devices {
		if d.Tier == TierBorderline {
			borderline[d.VendorCode] = true
		}
	}
	if len(cmp.Borderline) != len(borderline) {
		t.Errorf("边界档列了 %d 台，应为 %d 台", len(cmp.Borderline), len(borderline))
	}
	for _, items := range [][]DiffItem{cmp.ManualFP, cmp.ManualFN, cmp.ProductFP, cmp.ProductFN} {
		for _, it := range items {
			if borderline[it.VendorCode] {
				t.Errorf("边界档设备 %s 被算进了误报 / 漏报", it.VendorCode)
			}
		}
	}
}

// TestSensitivityIsMonotonic 假设越贵，压缩倍数越大 —— 敏感度分析表要是
// 不单调，说明算错了。
func TestSensitivityIsMonotonic(t *testing.T) {
	dir, _ := corpusDir(t)
	manual, err := RunManual(dir, DefaultManualOptions())
	if err != nil {
		t.Fatalf("跑人工基线失败: %v", err)
	}
	points := Sensitivity(manual, 0.031, DefaultManualCostModel())
	if len(points) != 15 {
		t.Fatalf("敏感度分析给了 %d 个点，应为 15 个（5 组每台 × 3 组每行）", len(points))
	}
	byDevice := map[float64][]SensitivityPoint{}
	for _, p := range points {
		byDevice[p.SecondsPerDevice] = append(byDevice[p.SecondsPerDevice], p)
	}
	for device, ps := range byDevice {
		for i := 1; i < len(ps); i++ {
			if ps[i].Compression <= ps[i-1].Compression {
				t.Errorf("每台 %.0f 秒时，每行开销变大压缩倍数反而变小", device)
			}
		}
	}
	for _, p := range points {
		if p.Compression <= 0 {
			t.Errorf("压缩倍数算出了非正数：%.2f", p.Compression)
		}
	}
}

// TestDiffCSVIsReproducible 差异表只含判定结论，必须逐字节可复现 ——
// 它要能当评审材料归档。
func TestDiffCSVIsReproducible(t *testing.T) {
	dir, _ := corpusDir(t)
	truth, err := LoadTruth(filepath.Join(dir, TruthFileName))
	if err != nil {
		t.Fatalf("读真值失败: %v", err)
	}
	manual, err := RunManual(dir, DefaultManualOptions())
	if err != nil {
		t.Fatalf("跑人工基线失败: %v", err)
	}
	opts := DefaultProductOptions()
	opts.Samples = dir
	opts.ObservationDays = 60
	product, err := RunProduct(opts)
	if err != nil {
		t.Fatalf("跑本产品判定失败: %v", err)
	}
	cmp := Compare(truth, manual, product)

	a := filepath.Join(t.TempDir(), "diff.csv")
	b := filepath.Join(t.TempDir(), "diff.csv")
	if err := WriteDiffCSV(a, cmp); err != nil {
		t.Fatalf("写差异表失败: %v", err)
	}
	if err := WriteDiffCSV(b, cmp); err != nil {
		t.Fatalf("写差异表失败: %v", err)
	}
	ra, err := os.ReadFile(a)
	if err != nil {
		t.Fatalf("读差异表失败: %v", err)
	}
	rb, err := os.ReadFile(b)
	if err != nil {
		t.Fatalf("读差异表失败: %v", err)
	}
	if !bytes.Equal(ra, rb) {
		t.Error("两次写出的差异表不一致")
	}
	if !bytes.Contains(ra, []byte("vendor_code,asset_no,truth")) {
		t.Error("差异表表头不对")
	}
}

// TestReportContainsTimingsAndDiffLists 报告要含三种耗时与逐台差异清单 ——
// 「惊艳点」不能只写在代码注释里。
func TestReportContainsTimingsAndDiffLists(t *testing.T) {
	dir, _ := corpusDir(t)
	truth, err := LoadTruth(filepath.Join(dir, TruthFileName))
	if err != nil {
		t.Fatalf("读真值失败: %v", err)
	}
	manual, err := RunManual(dir, DefaultManualOptions())
	if err != nil {
		t.Fatalf("跑人工基线失败: %v", err)
	}
	opts := DefaultProductOptions()
	opts.Samples = dir
	opts.ObservationDays = 60
	product, err := RunProduct(opts)
	if err != nil {
		t.Fatalf("跑本产品判定失败: %v", err)
	}
	cmp := Compare(truth, manual, product)
	timing := CompareTiming(manual, product, DefaultManualOptions(), product, nil)
	body := RenderReport(ReportInput{
		Samples:     dir,
		TruthFile:   filepath.Join(dir, TruthFileName),
		ManualOpts:  DefaultManualOptions(),
		ProductOpts: opts,
		Comparison:  cmp,
		Timing:      timing,
		Sensitivity: Sensitivity(manual, product.Timing.Total.Seconds(), DefaultManualCostModel()),
		Corpus:      &Corpus{Devices: corpusDevices(truth), Truth: truth, Rows: product.RawRows, DirtyRows: product.DirtyRows, End: product.EvalTime},
	})

	for _, want := range []string{
		"人工拼表（现有做法）",
		"本产品首次判定",
		"人工口径变更后重做",
		"本产品改阈值后重算",
		"压缩倍数",
		"误报与漏报清单",
		"人工口径的误报",
		"人工口径的漏报",
		"本产品的误报",
		"本产品的漏报",
		"敏感度分析",
		"耗时模型参数（假设值，可覆盖）",
		"现有做法不做的三件事",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("报告里少了「%s」", want)
		}
	}
	if !strings.Contains(body, "27.7") && !strings.Contains(body, "倍") {
		t.Error("报告里没有压缩倍数")
	}
}

// corpusDevices 由真值表造一份设备清单（报告渲染用）。
func corpusDevices(truth []TruthRow) []Device {
	out := make([]Device, 0, len(truth))
	for _, t := range truth {
		out = append(out, Device{VendorCode: t.VendorCode, AssetNo: t.AssetNo, Tier: t.Tier, Truth: t.Truth})
	}
	return out
}

// TestFormatRatioAndDuration 数字的写法也得对：万位以上不能逐位写。
func TestFormatRatioAndDuration(t *testing.T) {
	if got := FormatRatio(281114); got != "28.1 万倍" {
		t.Errorf("FormatRatio(281114) = %q，应为「28.1 万倍」", got)
	}
	if got := FormatRatio(25); got != "25.0 倍" {
		t.Errorf("FormatRatio(25) = %q，应为「25.0 倍」", got)
	}
	if got := FormatDuration(0.031); got != "31 毫秒" {
		t.Errorf("FormatDuration(0.031) = %q，应为「31 毫秒」", got)
	}
}
