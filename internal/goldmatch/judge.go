package goldmatch

import (
	"fmt"
	"strings"

	"device-utilization-review/internal/rules/ruleset"
)

// 理由归类：人工写的理由与产品给的理由归到同一类才好比。
//
// 「为什么判不出」和「为什么被排除」是要发给科室看的那一截 —— 结论对了
// 但理由说错了，科室照样会问「凭什么」。所以对拍不只看结论，还看理由
// 归到了哪一类。
//
// 两边的措辞本来就不一样（人工写「脏行超阈」，产品写「脏行占比 …
// 超过上限 …」），这里用一张表把两种措辞映射到同一个类别。
const (
	// CategoryTransfer 调拨在途（R6 排除态）。
	CategoryTransfer = "调拨在途"
	// CategoryRepairing 返修停机（R6 排除态）。
	CategoryRepairing = "返修停机"
	// CategorySeasonal 季节性停用（R6 排除态）。
	CategorySeasonal = "季节性停用"
	// CategoryObservation 观察期未满（R6 排除态）。
	CategoryObservation = "观察期未满"
	// CategoryAmbiguous 绑定歧义未决（R3）。
	CategoryAmbiguous = "绑定歧义未决"
	// CategoryGap 采集缺口（R7）。
	CategoryGap = "采集缺口"
	// CategoryDirty 脏行超阈（R7）。
	CategoryDirty = "脏行超阈"
	// CategoryEncoding 编码异常（R7）。
	CategoryEncoding = "编码异常"
	// CategoryNoBaseline 基线无有效使用量（R7）。
	CategoryNoBaseline = "基线无有效使用量"
	// CategoryUnclassified 没归进任何一类。
	CategoryUnclassified = "未归类"
)

// categoryPhrases 类别 ↔ 措辞对照表。
//
// 每个类别列出人工标注与产品判定各会怎么写这件事；归类按前缀匹配 ——
// 理由后面还带着细节（「采集缺口：近 14 天仅 5 天有流水…」），细节不比。
var categoryPhrases = []struct {
	Category string
	Phrases  []string
}{
	{CategoryTransfer, []string{"调拨在途"}},
	{CategoryRepairing, []string{"返修停机"}},
	{CategorySeasonal, []string{"季节性停用"}},
	{CategoryObservation, []string{"观察期未满"}},
	{CategoryAmbiguous, []string{"绑定歧义未决"}},
	{CategoryGap, []string{"采集缺口"}},
	{CategoryDirty, []string{"脏行超阈", "脏行占比"}},
	{CategoryEncoding, []string{"编码异常", "编码错误"}},
	{CategoryNoBaseline, []string{"基线无有效使用量"}},
}

// CategoryOf 把一段理由归到类别里；认不出返回 CategoryUnclassified。
func CategoryOf(text string) string {
	t := strings.TrimSpace(text)
	if t == "" {
		return CategoryUnclassified
	}
	for _, row := range categoryPhrases {
		for _, p := range row.Phrases {
			if strings.HasPrefix(t, p) {
				return row.Category
			}
		}
	}
	return CategoryUnclassified
}

// ClauseOf 按结论取命中条款号（R1–R7）。
//
// 条款号不是装饰：每条结论都要能回答「按哪一条判的」。产品判定内核复算
// 出来的结论不带条款号（条款是出结论那一步挂上去的），这里按结论反查 ——
// 排除态是 R6、歧义是 R3、数据不全是 R7、出闲置结论是 R5。
func ClauseOf(verdict string) string {
	switch verdict {
	case VerdictIdle, VerdictNotIdle:
		return "R5"
	case VerdictExcluded:
		return "R6"
	case VerdictAmbiguous:
		return "R3"
	case VerdictInsufficientData:
		return "R7"
	}
	return ""
}

// ClauseOfBasis 从人工写的依据原文里取条款号。
//
// 依据原文的格式是「R5 闲置判定：…」「R6 排除态：…」，条款号在开头。
func ClauseOfBasis(basis string) string {
	b := strings.TrimSpace(basis)
	if b == "" {
		return ""
	}
	if i := strings.IndexAny(b, " ：:"); i > 0 {
		return b[:i]
	}
	return b
}

// Diff 一条用例上的一个字段差异。
type Diff struct {
	// Field 字段名（机器可读）。
	Field string `json:"field"`
	// Expected 人工认定的值。
	Expected string `json:"expected"`
	// Actual 产品算出来的值。
	Actual string `json:"actual"`
}

// String 渲染成一行人话：字段：期望 X，实际 Y。
func (d Diff) String() string {
	return fmt.Sprintf("%s：期望 %s，实际 %s", d.Field, d.Expected, d.Actual)
}

// Judgement 一条用例的对拍结果。
type Judgement struct {
	// CaseID 用例编号。
	CaseID string `json:"case_id"`
	// Category 这条用例的负样本类别。
	Category string `json:"category"`
	// IsNegative 是否负样本。
	IsNegative bool `json:"is_negative"`
	// DeviceCode 厂商侧设备编号。
	DeviceCode string `json:"device_code"`
	// AssetNo 权威实体键。
	AssetNo string `json:"asset_no"`
	// Expected 人工认定的结论。
	Expected string `json:"expected"`
	// Actual 产品算出来的结论。
	Actual string `json:"actual"`
	// Match 结论是否一致。
	Match bool `json:"match"`
	// ExpectedClause 人工依据里的条款号。
	ExpectedClause string `json:"expected_clause"`
	// ActualClause 产品结论对应的条款号。
	ActualClause string `json:"actual_clause"`
	// ExpectedReason 人工写的理由。
	ExpectedReason string `json:"expected_reason"`
	// ActualReason 产品给的理由。
	ActualReason string `json:"actual_reason"`
	// ExpectedCategory 人工理由归到的类别。
	ExpectedCategory string `json:"expected_category"`
	// ActualCategory 产品理由归到的类别。
	ActualCategory string `json:"actual_category"`
	// ExpectedBasis 人工写的依据原文。
	ExpectedBasis string `json:"expected_basis"`
	// ActualBasis 产品给出的依据（判定内核的复算说明）。
	ActualBasis string `json:"actual_basis"`
	// Diffs 逐字段差异（结论一致时也可能有数值的差异）。
	Diffs []Diff `json:"diffs,omitempty"`
	// RuleID 命中的规则标识（条款号 + 口径标识）。
	RuleID string `json:"rule_id"`
	// Caliber 这条用例选定的口径（基线算法 / 阈值 / 持续天数 / 窗口）。
	Caliber string `json:"caliber"`
	// Note 人工标注说明。
	Note string `json:"note"`
}

// OK 一条用例是否完全对上（结论、理由类别、数值依据都对得上）。
func (j Judgement) OK() bool {
	return len(j.Diffs) == 0
}

// Override 口径覆盖：模拟设备科改了口径之后，这批人工结论还成不成立。
//
// 为什么要有这个口子：热更新闸门守的是**规则用例集**（28 条，覆盖每条
// 规则的边界），金标准守的是**人工认下的 80 条判断**。改一个阈值会影
// 响哪一批人工结论，只有拿这 80 条重算一遍才知道 —— 这就是「改口径先
// 看它推翻了谁」。
type Override struct {
	// Defaults 对全部用例生效的口径覆盖。
	Defaults RuleOverride `json:"defaults"`
	// Cases 针对指定用例的口径覆盖（用例编号 → 覆盖）。
	Cases map[string]RuleOverride `json:"cases"`
	// Path 覆盖文件路径（报告里留痕）。
	Path string `json:"-"`
}

// RuleOverride 可覆盖的口径字段。
//
// 零值 = 不覆盖。阈值用指针，避免「阈值 0」与「不覆盖」分不开。
type RuleOverride struct {
	Threshold         *float64 `json:"threshold,omitempty"`
	ForDays           *int     `json:"for_days,omitempty"`
	BaselineAlgorithm *string  `json:"baseline_algorithm,omitempty"`
	MinCoverageDays   *int     `json:"min_coverage_days,omitempty"`
	DirtyRatioThresh  *float64 `json:"dirty_ratio_threshold,omitempty"`
	ObservationDays   *int     `json:"observation_days,omitempty"`
	WindowDays        *int     `json:"window_days,omitempty"`
}

// Apply 把覆盖套到一条用例的口径上。
func (o Override) Apply(c Case) Case {
	if o.Defaults.Threshold != nil {
		c.Input.Rule.Threshold = *o.Defaults.Threshold
	}
	if o.Defaults.ForDays != nil {
		c.Input.Rule.ForDays = *o.Defaults.ForDays
	}
	if o.Defaults.BaselineAlgorithm != nil {
		c.Input.Rule.BaselineAlgorithm = *o.Defaults.BaselineAlgorithm
	}
	if o.Defaults.MinCoverageDays != nil {
		c.Input.Rule.MinCoverageDays = *o.Defaults.MinCoverageDays
	}
	if o.Defaults.DirtyRatioThresh != nil {
		c.Input.Rule.DirtyRatioThresh = *o.Defaults.DirtyRatioThresh
	}
	if o.Defaults.ObservationDays != nil {
		c.Input.Rule.ObservationDays = *o.Defaults.ObservationDays
	}
	if o.Defaults.WindowDays != nil {
		c.Input.Rule.WindowDays = *o.Defaults.WindowDays
	}
	if cased, ok := o.Cases[c.CaseID]; ok {
		if cased.Threshold != nil {
			c.Input.Rule.Threshold = *cased.Threshold
		}
		if cased.ForDays != nil {
			c.Input.Rule.ForDays = *cased.ForDays
		}
		if cased.BaselineAlgorithm != nil {
			c.Input.Rule.BaselineAlgorithm = *cased.BaselineAlgorithm
		}
		if cased.MinCoverageDays != nil {
			c.Input.Rule.MinCoverageDays = *cased.MinCoverageDays
		}
		if cased.DirtyRatioThresh != nil {
			c.Input.Rule.DirtyRatioThresh = *cased.DirtyRatioThresh
		}
		if cased.ObservationDays != nil {
			c.Input.Rule.ObservationDays = *cased.ObservationDays
		}
		if cased.WindowDays != nil {
			c.Input.Rule.WindowDays = *cased.WindowDays
		}
	}
	return c
}

// Judge 拿一条用例跑一遍产品判定内核，与人工标注逐项比对。
//
// 返回的 Judgement 既有结论层面的对错，也有依据层面的对错 —— 只比结论
// 的话，「日均算对了但基线取错了段」这类问题会漏过去，而这类问题在现
// 场恰恰是最难查的（结论看着对，数字对不上）。
func Judge(c Case, ov Override) Judgement {
	c = ov.Apply(c)

	j := Judgement{
		CaseID:           c.CaseID,
		Category:         c.Category,
		IsNegative:       c.IsNegative,
		DeviceCode:       c.DeviceCode,
		AssetNo:          c.AssetNo,
		Expected:         c.ExpectedVerdict,
		ExpectedClause:   ClauseOfBasis(c.ExpectedBasis),
		ExpectedReason:   c.ExpectedReason,
		ExpectedBasis:    c.ExpectedBasis,
		ExpectedCategory: expectedCategory(c),
		Caliber:          caliberOf(c),
		Note:             c.Note,
	}

	rc := toRuleCase(c)
	got, err := ruleset.EvaluateCase(rc)
	if err != nil {
		j.Actual = "复算失败"
		j.ActualClause = ""
		j.ActualReason = err.Error()
		j.ActualBasis = err.Error()
		j.ActualCategory = CategoryUnclassified
		j.Diffs = append(j.Diffs, Diff{
			Field:    "recompute",
			Expected: "可复算",
			Actual:   err.Error(),
		})
		return j
	}

	j.Actual = got.Verdict
	j.ActualClause = ClauseOf(got.Verdict)
	j.ActualBasis = got.Reason
	if got.Verdict == VerdictExcluded && got.ExclusionReason != "" {
		j.ActualReason = got.ExclusionReason
		j.ActualCategory = got.ExclusionReason
	} else {
		j.ActualReason = got.Reason
		j.ActualCategory = CategoryOf(got.Reason)
	}
	j.RuleID = j.ActualClause
	if j.RuleID == "" {
		j.RuleID = "-"
	}

	// 一、结论。
	if got.Verdict != c.ExpectedVerdict {
		j.Diffs = append(j.Diffs, Diff{
			Field:    "verdict",
			Expected: c.ExpectedVerdict,
			Actual:   got.Verdict,
		})
	}

	// 二、理由类别（只对「不出结论」那一类比）。
	//
	// 出了结论的用例，理由不是一句话能对得上的：人工会写清楚是「for=7
	// 未满足」还是「基线口径不同」，产品给的是数值依据。这一类用例改比
	// 数值（第三步），比理由类别更实在。
	if expectsReason(c.ExpectedVerdict) {
		if j.ExpectedCategory != j.ActualCategory {
			j.Diffs = append(j.Diffs, Diff{
				Field:    "reason_category",
				Expected: j.ExpectedCategory,
				Actual:   j.ActualCategory,
			})
		}
	}

	// 三、数值依据：日均、基线、阈值线、连续天数、覆盖天数。
	j.Diffs = append(j.Diffs, numericDiffs(c, got)...)

	j.Match = len(j.Diffs) == 0
	return j
}

// expectsReason 这类结论要不要比「理由类别」。
func expectsReason(verdict string) bool {
	switch verdict {
	case VerdictExcluded, VerdictAmbiguous, VerdictInsufficientData:
		return true
	}
	return false
}

// numericDiffs 比数值依据。
//
// 人工标注里的 -1 是「这一栏不适用」的哨兵（歧义用例压根没有日均可比），
// 遇到就跳过，不当成算错。
func numericDiffs(c Case, got ruleset.CaseResult) []Diff {
	var diffs []Diff
	add := func(field string, expected, actual float64) {
		if expected == NotApplicable {
			return
		}
		if !closeEnough(expected, actual) {
			diffs = append(diffs, Diff{
				Field:    field,
				Expected: formatFloat(expected),
				Actual:   formatFloat(actual),
			})
		}
	}
	add("recent_avg", c.Expect.RecentAvg, got.RecentAvg)
	add("baseline_avg", c.Expect.BaselineAvg, got.BaselineAvg)
	add("threshold_line", c.Expect.ThresholdLine, got.ThresholdLine)
	if c.Expect.TrailingBelowDay != NotApplicable && c.Expect.TrailingBelowDay != got.TrailingBelow {
		diffs = append(diffs, Diff{
			Field:    "trailing_below_days",
			Expected: fmt.Sprintf("%d", c.Expect.TrailingBelowDay),
			Actual:   fmt.Sprintf("%d", got.TrailingBelow),
		})
	}
	if c.Expect.CoverageDays != NotApplicable && c.Expect.CoverageDays != got.CoverageDays {
		diffs = append(diffs, Diff{
			Field:    "coverage_days",
			Expected: fmt.Sprintf("%d", c.Expect.CoverageDays),
			Actual:   fmt.Sprintf("%d", got.CoverageDays),
		})
	}
	return diffs
}

// expectedCategory 人工理由归到的类别。
func expectedCategory(c Case) string {
	if c.ExpectedVerdict == VerdictExcluded {
		// 排除态的人工理由就是排除原因本身（调拨在途 / 返修停机 / …）。
		return CategoryOf(c.ExpectedReason)
	}
	return CategoryOf(c.ExpectedReason)
}

// caliberOf 这条用例选定的口径，写进报告便于复核。
func caliberOf(c Case) string {
	return fmt.Sprintf("基线 %s ／ 阈值 %s ／ 持续 %d 天 ／ 窗口 %d 天",
		c.Input.Rule.BaselineAlgorithm,
		formatFloat(c.Input.Rule.Threshold),
		c.Input.Rule.ForDays,
		c.Input.Rule.WindowDays)
}

// toRuleCase 把金标准用例映射成产品判定内核的用例结构。
//
// 映射只有一处口径要留意：金标准的「日用量序列」与规则用例集的
// 「日用量序列」是同一份东西（null = 那天没流水），所以直接搬，不用
// 重新编码。
func toRuleCase(c Case) ruleset.RuleCase {
	rc := ruleset.RuleCase{
		CaseID:     c.CaseID,
		EvalTime:   c.Input.EvalTime,
		DeviceCode: c.DeviceCode,
		Metric:     c.Input.Rule.Metric,
		Rule: ruleset.CaseRuleParams{
			Metric:              c.Input.Rule.Metric,
			WindowDays:          c.Input.Rule.WindowDays,
			Threshold:           c.Input.Rule.Threshold,
			ForDays:             c.Input.Rule.ForDays,
			BaselineAlgorithm:   c.Input.Rule.BaselineAlgorithm,
			MinCoverageDays:     c.Input.Rule.MinCoverageDays,
			DirtyRatioThreshold: c.Input.Rule.DirtyRatioThresh,
			ObservationDays:     c.Input.Rule.ObservationDays,
		},
		Window: ruleset.CaseWindow{
			Days:          c.Window.Days,
			Start:         c.Window.Start,
			End:           c.Window.End,
			BaselineStart: c.Window.BaselineStart,
			BaselineEnd:   c.Window.BaselineEnd,
		},
		Ledger: ruleset.CaseLedger{
			AssetNo:      c.Input.Ledger.AssetNo,
			Status:       c.Input.Ledger.Status,
			InstallDate:  c.Input.Ledger.InstallDate,
			PurchaseDate: c.Input.Ledger.PurchaseDate,
			Model:        c.Input.Ledger.Model,
			DeptCode:     c.Input.Ledger.DeptCode,
		},
		Binding: ruleset.CaseBinding{
			Status:     c.Input.Binding.Status,
			Candidates: c.Input.Binding.Candidates,
		},
		Daily: ruleset.CaseDaily{
			RecentStart:   c.Input.Daily.RecentStart,
			Recent:        c.Input.Daily.Recent,
			BaselineStart: c.Input.Daily.BaselineStart,
			Baseline:      c.Input.Daily.Baseline,
		},
		Ingest: ruleset.CaseIngest{
			DirtyRows:      c.Input.Ingest.DirtyRows,
			TotalRows:      c.Input.Ingest.TotalRows,
			EncodingErrors: c.Input.Ingest.EncodingErrors,
		},
	}
	for _, p := range c.Input.Peers {
		rc.Peers = append(rc.Peers, ruleset.CasePeer{
			AssetNo:   p.AssetNo,
			Model:     p.Model,
			DeptCode:  p.DeptCode,
			RecentAvg: p.RecentAvg,
		})
	}
	return rc
}

// closeEnough 两个浮点数是否相等（容差 1e-4）。
//
// 人工标注按 4 位小数写（0.3571 就是 5/14），用更严的容差会把「标注
// 四舍五入」误判成「口径变了」。真正的口径改动（阈值 0.3 → 0.25）远
// 大于这个容差，不会被放过。
func closeEnough(a, b float64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d <= 1e-4
}

// formatFloat 浮点数渲染成 4 位小数（与金标准标注口径一致）。
func formatFloat(v float64) string {
	return fmt.Sprintf("%.4f", v)
}
