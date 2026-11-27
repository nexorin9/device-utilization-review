package ruleset

// 完备度口径的离线复核闸门。
//
// 这一层回答的是：**把完备度口径改了之后，设备科当初认下的那批判断还
// 成立吗？**
//
// 为什么要有这道闸门：完备度口径决定「哪些设备这一期**不出**闲置结论」。
// 把「最低覆盖天数」从 25 天放宽到 5 天，看着只是松了一点，实际上会让一批
// 设备从「数据不全」翻成「闲置嫌疑」—— 这批结论要发到临床科室、要派工单、
// 要回写资产台账。口径改一个数，一批结论就跟着翻。
//
// 原来的闸门盯不住这件事：离线用例集里 R7 那几条「数据不全」的用例，**没
// 有被任何一条闲置规则认领**（R7 是规则集之外的口径约束），于是它们在闸
// 门报告里全是「未认领」—— 不计入失败。改完备度阈值时，闸门照样放行。
//
// 所以这里补一道独立的复核：
//
//	凡是在用例里写了 completeness_policy 的用例，都受完备度口径约束；
//	闸门用候选规则集里的那一版口径把它重算一遍，结论翻了就是冲突，
//	热更新被挡下来（在跑的旧版本原样继续跑）。
//
// 与规则认领那道闸门的关系：两道各管各的 —— 认领那道管「规则自己的阈值
// 与基线算法有没有改」，本道管「完备度口径有没有改到结论」。

import (
	"fmt"
	"strings"

	"device-utilization-review/internal/verdict"
)

// CompletenessOutcome 一条受完备度口径约束的用例的复核结果。
type CompletenessOutcome struct {
	// CaseID 用例 id。
	CaseID string `json:"case_id"`
	// File 用例集文件。
	File string `json:"file"`
	// WrittenPolicy 这条用例写的时候照的完备度口径版本。
	WrittenPolicy string `json:"written_policy"`
	// CandidatePolicy 候选规则集里的完备度口径版本。
	CandidatePolicy string `json:"candidate_policy"`
	// Expected 用例写死的期望结论。
	Expected string `json:"expected"`
	// Actual 按候选口径复算出来的结论。
	Actual string `json:"actual"`
	// Conflict 结论是否翻了。
	Conflict bool `json:"conflict"`
	// Failed 复核没做成（用例没写期望 / 复算失败）—— 与「翻了」是两回事，
	// 但同样不能放行：没复核成等于没验过。
	Failed bool `json:"failed"`
	// Detail 冲突说明（没冲突时为空）。
	Detail string `json:"detail,omitempty"`
}

// CheckCompletenessPolicy 用候选规则集的完备度口径复核离线用例集。
//
// 返回逐条复核结果（包含没冲突的用例 —— 让人看得见「这一版口径下这批用例
// 复核过、结论没变」，而不只是「没出事」）。
//
// set 为空时返回 nil：没有候选口径就没有可比对的基准。
func CheckCompletenessPolicy(files []*CaseFile, set *Set) []CompletenessOutcome {
	if set == nil {
		return nil
	}
	policy := set.Completeness
	if strings.TrimSpace(policy.Version) == "" {
		policy = verdict.DefaultCompletenessPolicy()
	}

	var out []CompletenessOutcome
	for _, f := range files {
		for _, c := range f.Cases {
			if strings.TrimSpace(c.CompletenessPolicy) == "" {
				continue
			}
			o := CompletenessOutcome{
				CaseID:          c.CaseID,
				File:            f.Path,
				WrittenPolicy:   c.CompletenessPolicy,
				CandidatePolicy: policy.Version,
			}
			if len(c.ExpAlerts) == 0 {
				o.Failed = true
				o.Detail = "用例没写期望结论（exp_alerts），没法复核"
				out = append(out, o)
				continue
			}
			o.Expected = c.ExpAlerts[0].Verdict
			got, err := evaluateCase(c, &policy)
			if err != nil {
				o.Failed = true
				o.Detail = "按候选口径复算失败：" + err.Error()
				out = append(out, o)
				continue
			}
			o.Actual = got.Verdict
			if o.Actual != o.Expected {
				o.Conflict = true
				o.Detail = fmt.Sprintf(
					"完备度口径 %s 下用例 %s 的结论从 %s 翻成 %s：口径改动推翻了当初设备科认下的判断，"+
						"先看清这一条再决定是改口径还是改用例",
					policy.Version, c.CaseID, o.Expected, o.Actual)
			}
			out = append(out, o)
		}
	}
	return out
}

// CompletenessConflicts 从复核结果里挑出冲突的条目。
func CompletenessConflicts(outcomes []CompletenessOutcome) []CompletenessOutcome {
	var out []CompletenessOutcome
	for _, o := range outcomes {
		if o.Conflict || o.Failed {
			out = append(out, o)
		}
	}
	return out
}

// DescribeCompletenessOutcome 把一条复核结果渲染成一行人话。
func DescribeCompletenessOutcome(o CompletenessOutcome) string {
	if o.Conflict {
		return fmt.Sprintf("口径冲突 %s：期望 %s，按 %s 复算是 %s", o.CaseID, o.Expected, o.CandidatePolicy, o.Actual)
	}
	if o.Failed {
		return fmt.Sprintf("口径复核未做成 %s：%s", o.CaseID, o.Detail)
	}
	return fmt.Sprintf("口径复核 %s：按 %s 复算仍是 %s", o.CaseID, o.CandidatePolicy, o.Actual)
}
