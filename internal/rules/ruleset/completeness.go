package ruleset

// 完备度口径段（completeness）的解析与校验。
//
// 为什么完备度口径要进规则集，而不是放在运行配置里：它决定「这一期的
// 数据够不够下结论」，也就是决定哪些设备这一期**不出**闲置结论。改一个
// 阈值，一批历史结论就得重跑 —— 这跟改闲置阈值是同一件事，所以它必须
// 跟着规则集版本号走，而不是躺在配置文件里悄悄生效。
//
// 段是**选填**的：没写就用默认口径（internal/verdict 的默认口径版本）。
// 写了就以写的为准 —— 规则集是设备科自己维护的口径文件，产品不替科室
// 在配置与默认之间和稀泥。

import (
	"fmt"

	"gopkg.in/yaml.v3"

	"device-utilization-review/internal/verdict"
)

// completenessKeys 完备度段认识的键名。
var completenessKeys = []string{
	"version",
	"min_coverage_days",
	"min_baseline_days",
	"max_gap_days",
	"dirty_ratio_threshold",
	"require_adjudicated",
}

// parseCompleteness 解析完备度口径段。
//
// 字段级报错：错在哪个字段、错成什么样、该怎么改，一并给出来。
func parseCompleteness(n *yaml.Node, source string) (verdict.CompletenessPolicy, error) {
	f, err := newFields(n, "completeness", source, completenessKeys)
	if err != nil {
		return verdict.CompletenessPolicy{}, err
	}
	if err := f.checkUnknown(); err != nil {
		return verdict.CompletenessPolicy{}, err
	}

	policy := verdict.DefaultCompletenessPolicy()

	// version（必填）：口径要落到具体版本上。
	e, err := f.require("version")
	if err != nil {
		return verdict.CompletenessPolicy{}, err
	}
	policy.Version, err = f.rawText(e, "version")
	if err != nil {
		return verdict.CompletenessPolicy{}, err
	}
	if !versionPattern.MatchString(policy.Version) {
		return verdict.CompletenessPolicy{}, newError(CodeVersionInvalid, source, "completeness.version", e.line,
			fmt.Sprintf("完备度口径版本号 %q 不合法（只允许字母、数字、点、短横线）", policy.Version), nil)
	}

	// min_coverage_days（选填，默认沿用默认口径）。
	if e, ok := f.optional("min_coverage_days"); ok && !isNull(e.value) {
		num, err := f.scalarNumber(e, "min_coverage_days")
		if err != nil {
			return verdict.CompletenessPolicy{}, err
		}
		if num < 0 || num != float64(int(num)) {
			return verdict.CompletenessPolicy{}, newError(CodeFieldTypeInvalid, source, "completeness.min_coverage_days", e.line,
				fmt.Sprintf("最低覆盖天数要写非负整数（当前 %g）", num), nil)
		}
		policy.MinCoverageDays = int(num)
	}

	// min_baseline_days（选填，0 = 不设下限）。
	if e, ok := f.optional("min_baseline_days"); ok && !isNull(e.value) {
		num, err := f.scalarNumber(e, "min_baseline_days")
		if err != nil {
			return verdict.CompletenessPolicy{}, err
		}
		if num < 0 || num != float64(int(num)) {
			return verdict.CompletenessPolicy{}, newError(CodeFieldTypeInvalid, source, "completeness.min_baseline_days", e.line,
				fmt.Sprintf("基线最少有效天数要写非负整数（当前 %g）", num), nil)
		}
		policy.MinBaselineDays = int(num)
	}

	// max_gap_days（选填，0 = 不限制连续缺口）。
	if e, ok := f.optional("max_gap_days"); ok && !isNull(e.value) {
		num, err := f.scalarNumber(e, "max_gap_days")
		if err != nil {
			return verdict.CompletenessPolicy{}, err
		}
		if num < 0 || num != float64(int(num)) {
			return verdict.CompletenessPolicy{}, newError(CodeFieldTypeInvalid, source, "completeness.max_gap_days", e.line,
				fmt.Sprintf("最长连续缺口上限要写非负整数（当前 %g）", num), nil)
		}
		policy.MaxGapDays = int(num)
	}

	// dirty_ratio_threshold（选填，取值 (0, 1]）。
	if e, ok := f.optional("dirty_ratio_threshold"); ok && !isNull(e.value) {
		num, err := f.scalarNumber(e, "dirty_ratio_threshold")
		if err != nil {
			return verdict.CompletenessPolicy{}, err
		}
		if num <= 0 || num > 1 {
			return verdict.CompletenessPolicy{}, newError(CodeThresholdOutOfRange, source, "completeness.dirty_ratio_threshold", e.line,
				fmt.Sprintf("坏行占比上限须在 (0, 1] 之间（当前 %g）；写 0.25 表示 25%%", num), nil)
		}
		policy.DirtyRatioThreshold = num
	}

	// require_adjudicated（选填，默认 true）。
	if e, ok := f.optional("require_adjudicated"); ok && !isNull(e.value) {
		b, err := f.scalarBool(e, "require_adjudicated")
		if err != nil {
			return verdict.CompletenessPolicy{}, err
		}
		policy.RequireAdjudicated = b
	}

	if err := policy.Validate(); err != nil {
		return verdict.CompletenessPolicy{}, newError(CodeFieldTypeInvalid, source, "completeness", 0, err.Error(), err)
	}
	return policy, nil
}

// DiffCompleteness 比两版完备度口径，产出变更留痕。
//
// 口径变了要看得见改了什么字段：「最低覆盖从 25 天调到 20 天」比
// 「口径变了」有用得多 —— 主管要能一眼看出这次改动的影响面。
func DiffCompleteness(old, updated verdict.CompletenessPolicy) []RuleChange {
	if old.Equal(updated) {
		return nil
	}
	var fields []string
	if old.Version != updated.Version {
		fields = append(fields, "version")
	}
	if old.MinCoverageDays != updated.MinCoverageDays {
		fields = append(fields, "min_coverage_days")
	}
	if old.MinBaselineDays != updated.MinBaselineDays {
		fields = append(fields, "min_baseline_days")
	}
	if old.MaxGapDays != updated.MaxGapDays {
		fields = append(fields, "max_gap_days")
	}
	if old.DirtyRatioThreshold != updated.DirtyRatioThreshold {
		fields = append(fields, "dirty_ratio_threshold")
	}
	if old.RequireAdjudicated != updated.RequireAdjudicated {
		fields = append(fields, "require_adjudicated")
	}
	return []RuleChange{{
		Kind:   ChangeChanged,
		RuleID: "completeness",
		Fields: fields,
		Before: old.Describe(),
		After:  updated.Describe(),
	}}
}
