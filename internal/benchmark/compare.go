package benchmark

// 三方对照：基准集真值 × 人工判定 × 本产品判定。
//
// 为什么要两个参照系：
//
//	对「真值」    —— 看谁判错了（误报 / 漏报）。真值来自数据构造，与判定
//	                 引擎无关，不是自己给自己判卷。
//	对「人工判定」—— 看两侧识别能力的差在哪台设备、差在哪个能力上。人工
//	                 判定是设备科今天真实会拿出来的那份清单。
//
// 两个参照系给两类不同的答案，混成一个数字就会把「谁错了」与「谁多做了
// 事」搅在一起。

import (
	"fmt"
	"sort"
	"time"
)

// DiffItem 一条差异。
type DiffItem struct {
	// VendorCode 厂商侧设备编号。
	VendorCode string
	// AssetNo 台账资产编号。
	AssetNo string
	// Truth 真值标签。
	Truth string
	// Manual 人工口径的结论。
	Manual string
	// Product 本产品的结论。
	Product string
	// Reason 这条差异差在哪（人话）。
	Reason string
}

// Comparison 三方对照的结果。
type Comparison struct {
	// Truth 真值标签表。
	Truth []TruthRow
	// Manual 人工基线结果。
	Manual *ManualResult
	// Product 本产品判定结果。
	Product *ProductResult

	// ManualFP 人工判为闲置但真值不是闲置（人工多报）。
	ManualFP []DiffItem
	// ManualFN 真值是闲置但人工没报出来（人工漏报）。
	ManualFN []DiffItem
	// ProductFP 本产品判为闲置但真值不是闲置（本产品多报）。
	ProductFP []DiffItem
	// ProductFN 真值是闲置但本产品没报出来（本产品漏报）。
	ProductFN []DiffItem
	// ManualOnlyIdle 人工报了闲置、本产品没报（同一台设备）。
	ManualOnlyIdle []DiffItem
	// ProductOnlyIdle 本产品报了闲置、人工没报（同一台设备）。
	ProductOnlyIdle []DiffItem
	// BothIdle 两侧都报了闲置。
	BothIdle []DiffItem
	// Borderline 边界档设备（不计入误报漏报，单列）。
	Borderline []DiffItem
	// ManualUnresolved 人工判不出的台数。
	ManualUnresolved int
	// ManualUnresolvedCodes 人工因编号对不上台账而判不出的台数。
	ManualUnresolvedCodes int
	// ManualNoBaseline 人工因没有上一段可比而判不出的台数。
	ManualNoBaseline int
	// ProductUnresolved 本产品没出结论的台数（数据不全 / 排除态 / 台账在册但没流水）。
	ProductUnresolved int
	// ProductInsufficient 本产品判数据不全的台数。
	ProductInsufficient int
	// ProductExcluded 本产品按 R6 排除态排除的台数。
	ProductExcluded int
	// ProductUncovered 台账在册但一条流水都没绑上的设备台数。
	ProductUncovered int
	// UnboundCodes 厂商流水里有、台账里查无此机的编号个数（两侧都判不了）。
	UnboundCodes int
	// Counted 真值参与误报漏报统计的台数。
	Counted int
}

// Compare 做三方对照。
//
// 误报与漏报的判定口径（写死在这里，报告里逐条说明）：
//
//	误报（FP）：这一侧判「闲置」，而真值不是「闲置」。
//	漏报（FN）：真值是「闲置」，而这一侧没判「闲置」。
//	不参与统计：真值是边界档 / 排除态 / 数据不全 / 谁都判不了 ——
//	          这些档位的正确做法是「不出结论」，拿它们记功记过都不对。
//
// 边界档单独列出来：它们的结论本来就取决于阈值口径，不该拿来给任何一方
// 记功或记过 —— 但必须让人看见，否则会以为「两边都对齐了」。
func Compare(truth []TruthRow, manual *ManualResult, product *ProductResult) *Comparison {
	cmp := &Comparison{Truth: truth, Manual: manual, Product: product}

	productByCode := map[string]string{}
	productReason := map[string]string{}
	productAsset := map[string]string{}
	for _, v := range product.Verdicts {
		code := v.DeviceCode
		if code == "" {
			code = v.AssetNo
		}
		productByCode[code] = v.Verdict
		productAsset[code] = v.AssetNo
		productReason[code] = v.Reason
	}
	manualByCode := map[string]ManualDevice{}
	for _, d := range manual.Devices {
		manualByCode[d.VendorCode] = d
	}

	for _, t := range truth {
		md, hasManual := manualByCode[t.VendorCode]
		mOutcome := ""
		if hasManual {
			mOutcome = md.Outcome
		}
		pOutcome := productByCode[t.VendorCode]
		pReason := productReason[t.VendorCode]

		item := DiffItem{
			VendorCode: t.VendorCode,
			AssetNo:    t.AssetNo,
			Truth:      t.Truth,
			Manual:     mOutcome,
			Product:    pOutcome,
		}

		switch t.Truth {
		case TruthBorderline:
			item.Reason = "边界档：近期日均贴着阈值线，结论本就取决于口径，不计误报也不计漏报"
			cmp.Borderline = append(cmp.Borderline, item)
			continue
		case TruthExcluded, TruthIncomplete, TruthUndecidable:
			// 真值是「应当弃判」：这一侧报了闲置就是多报，没报就是对的。
			if mOutcome == ManualIdle {
				item.Reason = fmt.Sprintf("真值应当弃判（%s），人工口径仍判成闲置", truthLabel(t.Truth))
				cmp.ManualFP = append(cmp.ManualFP, item)
			}
			if pOutcome == "idle" {
				item.Reason = fmt.Sprintf("真值应当弃判（%s），本产品仍判成闲置", truthLabel(t.Truth))
				cmp.ProductFP = append(cmp.ProductFP, item)
			}
			cmp.Counted++
			continue
		}

		cmp.Counted++
		// 误报。
		if mOutcome == ManualIdle && t.Truth != TruthIdle {
			item.Reason = manualFPReason(t, md)
			cmp.ManualFP = append(cmp.ManualFP, item)
		}
		if pOutcome == "idle" && t.Truth != TruthIdle {
			item.Reason = productFPReason(t, pReason)
			cmp.ProductFP = append(cmp.ProductFP, item)
		}
		// 漏报。
		if t.Truth == TruthIdle && mOutcome != ManualIdle {
			item.Reason = manualFNReason(t, md, hasManual)
			cmp.ManualFN = append(cmp.ManualFN, item)
		}
		if t.Truth == TruthIdle && pOutcome != "idle" {
			item.Reason = productFNReason(t, pOutcome, pReason)
			cmp.ProductFN = append(cmp.ProductFN, item)
		}
		// 两侧对照。
		switch {
		case mOutcome == ManualIdle && pOutcome == "idle":
			cmp.BothIdle = append(cmp.BothIdle, item)
		case mOutcome == ManualIdle:
			cmp.ManualOnlyIdle = append(cmp.ManualOnlyIdle, item)
		case pOutcome == "idle":
			cmp.ProductOnlyIdle = append(cmp.ProductOnlyIdle, item)
		}
	}
	cmp.ManualUnresolved = manual.UnresolvedCount
	cmp.ManualUnresolvedCodes = manual.UnresolvedCodes
	cmp.ManualNoBaseline = manual.NoBaselineCodes
	cmp.ProductInsufficient = product.Insufficient
	cmp.ProductExcluded = product.Excluded
	cmp.ProductUncovered = product.UncoveredAssets
	cmp.UnboundCodes = product.UnboundCodes
	cmp.ProductUnresolved = product.Insufficient + product.Excluded + product.UncoveredAssets
	return cmp
}

// truthLabel 真值标签的中文说明。
func truthLabel(truth string) string {
	switch truth {
	case TruthIdle:
		return "闲置"
	case TruthNotIdle:
		return "使用强度正常"
	case TruthBorderline:
		return "边界档"
	case TruthExcluded:
		return "按 R6 排除态应当弃判"
	case TruthIncomplete:
		return "数据不全应当弃判"
	case TruthUndecidable:
		return "台账查无此机，谁都判不了"
	}
	return truth
}

// manualFPReason 人工多报的原因。
func manualFPReason(t TruthRow, md ManualDevice) string {
	switch t.Truth {
	case TruthExcluded:
		return "台账状态或观察期本该排除，人工口径没查这两项，低使用量被当成闲置"
	case TruthIncomplete:
		return fmt.Sprintf("近期窗口只有零星几天有流水，人工按现有行算日均（覆盖 %d 天），缺采集被当成没人用", md.CoveredDays)
	case TruthNotIdle:
		return "人工口径算出的近期日均与基线之比低于阈值，但真值是使用强度正常"
	}
	return "人工口径判成闲置，真值不是闲置"
}

// productFPReason 本产品多报的原因。
func productFPReason(t TruthRow, reason string) string {
	if reason != "" {
		return reason
	}
	return "本产品判成闲置，真值不是闲置"
}

// manualFNReason 人工漏报的原因。
func manualFNReason(t TruthRow, md ManualDevice, hasManual bool) string {
	if !hasManual {
		return "人工口径没有这台设备的记录"
	}
	switch md.Outcome {
	case ManualUnresolved:
		return "厂商编号与台账按字面对不上（台账别名写法不一致），人工没绑上这台设备"
	case ManualNoBaseline:
		return "上一段窗口没有流水，人工比不出基线"
	case ManualIncomplete:
		return "人工口径查了完备度，这台设备有效天数不够，判不出"
	case ManualExcluded:
		return "人工口径按台账状态或观察期把这台排除了"
	}
	return "人工口径没判成闲置，真值是闲置"
}

// productFNReason 本产品漏报的原因。
func productFNReason(t TruthRow, outcome, reason string) string {
	switch outcome {
	case "insufficient_data":
		return "本产品判数据不全，按 R7 不出闲置结论：" + reason
	case "":
		return "本产品没有为这台设备出结论（未绑定到台账 / 在排除态里）"
	}
	return "本产品结论不是闲置，真值是闲置：" + reason
}

// TimingComparison 三种耗时的对照。
type TimingComparison struct {
	// ManualSeconds 人工首次拼表耗时（模型推算，秒）。
	ManualSeconds float64
	// ProductSeconds 本产品首次判定耗时（实测，秒）。
	ProductSeconds float64
	// Compression 压缩倍数（人工 ÷ 本产品）。
	Compression float64
	// ManualRerunSeconds 人工口径变更后重做耗时（模型推算，秒）。
	ManualRerunSeconds float64
	// ProductRerunSeconds 本产品改阈值后重算耗时（实测，秒）。
	ProductRerunSeconds float64
	// ProductBaselineRerunSeconds 本产品换基线算法后重算耗时（实测，秒）。
	ProductBaselineRerunSeconds float64
	// RerunCompression 口径变更重算的压缩倍数（人工 ÷ 本产品改阈值）。
	RerunCompression float64
	// ProductFlipped 换基线算法后结论与自身同期基线相反的台数。
	ProductFlipped int
}

// CompareTiming 汇总三种耗时。
func CompareTiming(manual *ManualResult, product *ProductResult, manualOpts ManualOptions,
	rerun *ProductResult, baselineArm *BaselineArmResult) TimingComparison {
	tc := TimingComparison{
		ManualSeconds:  manual.TotalSeconds,
		ProductSeconds: product.Timing.Total.Seconds(),
	}
	if tc.ProductSeconds > 0 {
		tc.Compression = tc.ManualSeconds / tc.ProductSeconds
	}
	tc.ManualRerunSeconds = ManualRerunSeconds(*manual, manualOpts)
	if rerun != nil {
		tc.ProductRerunSeconds = rerun.Timing.Total.Seconds()
	}
	if baselineArm != nil {
		tc.ProductBaselineRerunSeconds = baselineArm.Cost.Seconds()
		tc.ProductFlipped = baselineArm.Flipped
	}
	if tc.ProductRerunSeconds > 0 {
		tc.RerunCompression = tc.ManualRerunSeconds / tc.ProductRerunSeconds
	}
	return tc
}

// SensitivityPoint 敏感度分析的一个点。
type SensitivityPoint struct {
	// SecondsPerDevice 每台设备固定开销假设。
	SecondsPerDevice float64
	// SecondsPerRow 每行核对开销假设。
	SecondsPerRow float64
	// ManualSeconds 该假设下的人工总耗时。
	ManualSeconds float64
	// Compression 该假设下的压缩倍数。
	Compression float64
}

// Sensitivity 做耗时假设的敏感度分析。
//
// 参数是人定的，人定的参数就不该只给一个数。这里扫几组「每台 / 每行」
// 假设，把每组下的压缩倍数都列出来 —— 读者可以看自己在哪一格，也能在
// 不同意某一格时直接换自己的数。
func Sensitivity(manual *ManualResult, productSeconds float64, base ManualCostModel) []SensitivityPoint {
	perDevice := []float64{15, 30, 45, 60, 90}
	perRow := []float64{0.5, 0.9, 1.5}
	out := make([]SensitivityPoint, 0, len(perDevice)*len(perRow))
	for _, d := range perDevice {
		for _, r := range perRow {
			cost := base
			cost.SecondsPerDevice = d
			cost.SecondsPerRow = r
			total := manual.TotalSeconds - base.SecondsPerDevice*float64(len(manual.Devices)) -
				base.SecondsPerRow*float64(manual.TotalRows) +
				d*float64(len(manual.Devices)) + r*float64(manual.TotalRows)
			p := SensitivityPoint{SecondsPerDevice: d, SecondsPerRow: r, ManualSeconds: total}
			if productSeconds > 0 {
				p.Compression = total / productSeconds
			}
			out = append(out, p)
		}
	}
	return out
}

// FormatDuration 把秒数格式成人读的时长。
func FormatDuration(seconds float64) string {
	d := time.Duration(seconds * float64(time.Second))
	if d < time.Second {
		return fmt.Sprintf("%.0f 毫秒", float64(d.Microseconds())/1000)
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1f 秒", d.Seconds())
	}
	if d < time.Hour {
		return fmt.Sprintf("%.1f 分钟（%s）", d.Minutes(), d.Round(time.Second))
	}
	return fmt.Sprintf("%.2f 小时（%s）", d.Hours(), d.Round(time.Second))
}

// FormatRatio 把倍数格式成人读的写法。
//
// 倍数到万位以上再逐位写（281114 倍）没人读得下去 —— 「28.1 万倍」
// 一眼就知道量级。
func FormatRatio(ratio float64) string {
	if ratio >= 10000 {
		return fmt.Sprintf("%.1f 万倍", ratio/10000)
	}
	if ratio >= 100 {
		return fmt.Sprintf("%.0f 倍", ratio)
	}
	return fmt.Sprintf("%.1f 倍", ratio)
}

// FormatMillis 把耗时格式成毫秒（短耗时的读数更有说服力）。
func FormatMillis(d time.Duration) string {
	if d < time.Millisecond {
		return fmt.Sprintf("%.2f ms", float64(d.Microseconds())/1000)
	}
	return fmt.Sprintf("%.1f ms", float64(d.Microseconds())/1000)
}

// SortDiff 按厂商编号排序（保证输出可复现）。
func SortDiff(items []DiffItem) {
	sort.Slice(items, func(i, j int) bool { return items[i].VendorCode < items[j].VendorCode })
}
