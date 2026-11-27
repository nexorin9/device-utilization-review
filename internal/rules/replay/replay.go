// Package replay 是「历史结论按版本重放」的落点。
//
// 为什么要有这一层：结论是要发到科室、要派工单、要回写台账的。三个月后
// 有人问「这台设备上个月为什么判闲置」，答案不该是「那时候的阈值好像是
// 0.3 吧」—— 而应该能拿出版本号、当场重放一遍、逐条对上。
//
// 重放的输入是**归档里的那一版口径**（不是当前口径），输出是同一批事实
// 在那一版口径下的判定。与历史结论逐条比对，就能回答两个问题：
//
//	「当时是不是这么算的？」—— 用同一版重放，结论应当逐字段一致；
//	「结论为什么变了？」—— 用新一版重放，差异出现在哪台设备、哪条规则上。
//
// 重放**不改任何业务状态**：它只算，不派单、不回写台账。
package replay

import (
	"fmt"
	"sort"

	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/rules/ruleset"
	"device-utilization-review/internal/verdict"
)

// Result 一次重放的结果。
type Result struct {
	// SetID 规则集 id。
	SetID string `json:"rule_set_id"`
	// Version 重放用的版本号。
	Version string `json:"version"`
	// RuleID 这次重放用的规则 id。
	RuleID string `json:"rule_id"`
	// Threshold 该版本的阈值。
	Threshold float64 `json:"threshold"`
	// Baseline 该版本的基线算法。
	Baseline string `json:"baseline"`
	// Verdicts 重放算出来的判定。
	Verdicts []verdict.Verdict `json:"verdicts"`
}

// Replay 用归档里的某个版本重算同一批事实。
//
// ruleID 缺省时取该版本里第一条**基线算法是自身同期**的规则 —— 窄口径
// 直算只支持自身同期基线，别的基线（同类设备同期 / 滚动中位数）要等
// 声明式引擎接上后才谈得上重放，这里明说而不是悄悄按错的基线算。
func Replay(archive *ruleset.Archive, setID, version, ruleID string,
	facts []ingest.FactRow, opts verdict.Options) (*Result, error) {

	rec, err := archive.Version(setID, version)
	if err != nil {
		return nil, err
	}
	set, err := rec.Set()
	if err != nil {
		return nil, err
	}
	rule, err := pickRule(set, ruleID)
	if err != nil {
		return nil, err
	}
	opts.Threshold = rule.Threshold
	opts.RuleSetID = setID
	opts.RuleSetVersion = version
	opts.RuleID = rule.ID
	vs := verdict.Evaluate(facts, opts)
	return &Result{
		SetID:     setID,
		Version:   version,
		RuleID:    rule.ID,
		Threshold: rule.Threshold,
		Baseline:  rule.Baseline,
		Verdicts:  vs,
	}, nil
}

// pickRule 取重放要用的规则。
func pickRule(set *ruleset.Set, ruleID string) (ruleset.Rule, error) {
	if ruleID != "" {
		r, ok := set.Rule(ruleID)
		if !ok {
			return ruleset.Rule{}, fmt.Errorf("规则集 %s 的版本 %s 里没有规则 %s",
				set.ID, set.Version, ruleID)
		}
		return r, nil
	}
	for _, r := range set.Rules {
		if r.Baseline == "self_prev_window" {
			return r, nil
		}
	}
	return ruleset.Rule{}, fmt.Errorf("规则集 %s 的版本 %s 里没有自身同期基线的规则；"+
		"窄口径直算只支持自身同期基线，别的基线要等声明式引擎接上",
		set.ID, set.Version)
}

// Difference 两条判定清单的差异（逐设备比结论与依据）。
type Difference struct {
	// AssetNo 设备实体键。
	AssetNo string `json:"asset_no"`
	// Field 差异字段。
	Field string `json:"field"`
	// Historical 历史结论的值。
	Historical string `json:"historical"`
	// Replayed 重放出来的值。
	Replayed string `json:"replayed"`
}

// Compare 比两批判定，返回逐条差异。
//
// 比的字段：结论、近期日均、基线日均、阈值、窗口、依据规则、规则集版本。
// 少了任何一个字段都可能放过「结论没变但依据变了」的情况 —— 而依据变了
// 恰恰是「为什么这台设备上个月判得跟这个月不一样」的关键线索。
func Compare(historical, replayed []verdict.Verdict) []Difference {
	hist := map[string]verdict.Verdict{}
	for _, v := range historical {
		hist[v.AssetNo] = v
	}
	rep := map[string]verdict.Verdict{}
	for _, v := range replayed {
		rep[v.AssetNo] = v
	}
	keys := make([]string, 0, len(hist)+len(rep))
	seen := map[string]bool{}
	for k := range hist {
		if !seen[k] {
			keys = append(keys, k)
			seen[k] = true
		}
	}
	for k := range rep {
		if !seen[k] {
			keys = append(keys, k)
			seen[k] = true
		}
	}
	sort.Strings(keys)

	var out []Difference
	for _, k := range keys {
		h, okH := hist[k]
		r, okR := rep[k]
		switch {
		case okH && !okR:
			out = append(out, Difference{AssetNo: k, Field: "结论",
				Historical: h.Verdict, Replayed: "（这一版没有出结论）"})
		case !okH && okR:
			out = append(out, Difference{AssetNo: k, Field: "结论",
				Historical: "（当时没有出结论）", Replayed: r.Verdict})
		default:
			out = append(out, compareOne(h, r)...)
		}
	}
	return out
}

// compareOne 比一条判定的各字段。
func compareOne(h, r verdict.Verdict) []Difference {
	var out []Difference
	add := func(field, a, b string) {
		if a != b {
			out = append(out, Difference{AssetNo: h.AssetNo, Field: field, Historical: a, Replayed: b})
		}
	}
	add("结论", h.Verdict, r.Verdict)
	add("近期日均", formatFloat(h.RecentAvg), formatFloat(r.RecentAvg))
	add("基线日均", formatFloat(h.BaselineValue), formatFloat(r.BaselineValue))
	add("阈值", formatFloat(h.BasisThreshold), formatFloat(r.BasisThreshold))
	add("依据规则", h.BasisRule, r.BasisRule)
	add("窗口起", h.Window.Start, r.Window.Start)
	add("窗口止", h.Window.End, r.Window.End)
	add("基线窗口起", h.Window.BaselineStart, r.Window.BaselineStart)
	add("基线窗口止", h.Window.BaselineEnd, r.Window.BaselineEnd)
	add("规则集版本", h.RuleSetVersion, r.RuleSetVersion)
	return out
}

// formatFloat 固定小数位（比对时逐字比，不引入浮点噪声）。
func formatFloat(v float64) string {
	return fmt.Sprintf("%.4f", v)
}
