// Package rulecheck 是**离线规则单测**的执行层。
//
// 它回答一个问题：**现在这份口径，还认不认当初设备科认下的那批用例？**
//
// 为什么要有这一层：改口径是常态（阈值从 0.3 调到 0.25 看着只改一个数，
// 实际会让一批设备从「闲置嫌疑」变成「使用正常」）。但「改口径」不能等于
// 「结论随时会变」—— 这些结论要发到科室、要派工单、要回写台账。所以口径
// 改动必须先过一遍离线用例集：过不了就说明这版口径的结论跟当初认下的
// 用例对不上，先别换。
//
// 这一层与热更新闸门（internal/rules/ruleset/hotreload.go）共用同一份
// 用例求值与比对实现（ruleset.RunCaseSuite / ruleset.CompareCase）——
// **同一份用例只能有一套算法**。两处各算一遍的话，闸门说绿、离线单测说红，
// 设备科就不知道该信哪个了。
//
// 形态对齐源产品 app/vmalert-tool 的 unittest 子命令：
//
//	源产品：--files 收 YAML 用例集 → 逐条 pass / fail → 返回 failed 决定退出码
//	本产品：--files / 位置参数收 YAML 用例集 → 逐条 pass / fail → 退出码反映结果
//
// 差别只在领域：源产品考的是告警规则，本产品考的是设备闲置判定口径。
//
// 三条纪律：
//
//  1. **只加载、只求值，不改任何东西**：离线单测是只读操作，跑完现场不变。
//  2. **一条没过就是没过**：不因为「只差一点点」给通过，也不因为「大部分
//     都过了」放过那一条。
//  3. **差异要落到字段**：「没过」不是可行动的结论，「阈值线复算 2.8571、
//     用例期望 3.0000」才是 —— 设备科照着这一行就知道该改哪。
package rulecheck

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"device-utilization-review/internal/rules/ruleset"
)

// Status 一条用例的执行结果分类。
type Status string

const (
	// StatusPass 用例通过：复算结论与写死的期望一致。
	StatusPass Status = "pass"
	// StatusFail 用例没过：复算结论与期望对不上，或口径本身不一致。
	StatusFail Status = "fail"
	// StatusSkip 用例没被认领：这份规则集里没有对应的规则。
	//
	// 「没认领」不等于「没问题」—— R1 / R2 / R4 / R6 / R7 那几条考的是
	// 规则集之外的口径约束（实体键绑定、排除态、数据完备度），不由某一条
	// 规则实现，所以没有对应规则是正常的。但报告里必须列出来，
	// 让人看得见覆盖面。
	StatusSkip Status = "skip"
)

// Difference 一条用例的逐字段差异。
type Difference struct {
	// Field 字段名（机器可读）。
	Field string `json:"field"`
	// Expected 期望值。
	Expected string `json:"expected"`
	// Actual 实际值。
	Actual string `json:"actual"`
}

// String 渲染成一行人话。
func (d Difference) String() string {
	return fmt.Sprintf("%s：期望 %s，实际 %s", d.Field, d.Expected, d.Actual)
}

// CaseResult 一条用例的执行结果。
type CaseResult struct {
	// CaseID 用例 id。
	CaseID string `json:"case_id"`
	// File 用例集文件。
	File string `json:"file"`
	// AlertName 用例指向的规则名。
	AlertName string `json:"alertname"`
	// DeviceCode 用例考的是哪台设备。
	DeviceCode string `json:"device_code"`
	// EvalTime 评估时点。
	EvalTime string `json:"eval_time"`
	// RuleID 认领这条用例的规则 id（未认领为空）。
	RuleID string `json:"rule_id,omitempty"`
	// Bound 这条用例是否被规则集认领。
	Bound bool `json:"bound"`
	// Status 结果分类。
	Status Status `json:"status"`
	// Reason 一句话结论。
	Reason string `json:"reason"`
	// Differences 具体差异（没过时逐条列出）。
	Differences []Difference `json:"differences,omitempty"`
}

// SetResult 一个规则集上的执行结果。
type SetResult struct {
	// RuleSetID 规则集 id。
	RuleSetID string `json:"rule_set_id"`
	// Version 规则集版本号。
	Version string `json:"version"`
	// SourcePath 规则集文件路径。
	SourcePath string `json:"source_path"`
	// Total 用例总数。
	Total int `json:"total"`
	// Passed 通过条数。
	Passed int `json:"passed"`
	// Failed 没过的条数。
	Failed int `json:"failed"`
	// Skipped 没被认领的条数。
	Skipped int `json:"skipped"`
	// Bound 被认领的条数（含认领了但没过的）。
	Bound int `json:"bound"`
	// Cases 逐条结果。
	Cases []CaseResult `json:"cases"`
	// Completeness 完备度口径复核的逐条结果。
	//
	// 与 Cases 分开放：R7 那几条「数据不全」的用例不被任何闲置规则认领，
	// 在 Cases 里是「未认领」，但它们**受完备度口径约束** —— 口径改了，
	// 它们的结论可能翻。这里的结果是那道复核的账。
	Completeness []CompletenessResult `json:"completeness,omitempty"`
	// CompletenessConflicts 完备度口径复核里结论翻了的条数。
	CompletenessConflicts int `json:"completeness_conflicts"`
	// Notes 口径差异提示（不判失败，但要让人看见）。
	Notes []string `json:"notes,omitempty"`
}

// CompletenessResult 一条受完备度口径约束的用例的复核结果。
type CompletenessResult struct {
	// CaseID 用例 id。
	CaseID string `json:"case_id"`
	// File 用例集文件。
	File string `json:"file"`
	// WrittenPolicy 用例写的时候照的完备度口径版本。
	WrittenPolicy string `json:"written_policy"`
	// CandidatePolicy 待测规则集里的完备度口径版本。
	CandidatePolicy string `json:"candidate_policy"`
	// Expected 用例写死的期望结论。
	Expected string `json:"expected"`
	// Actual 按待测口径复算出来的结论。
	Actual string `json:"actual"`
	// Conflict 结论是否翻了。
	Conflict bool `json:"conflict"`
	// Failed 复核没做成（用例没写期望 / 复算失败）。
	Failed bool `json:"failed"`
	// Detail 说明。
	Detail string `json:"detail,omitempty"`
}

// OK 这一个规则集上的结果是否放行。
//
// 放行条件两条：一条都没不过，且**至少有一条用例被认领**。
// 「一条都没不过但也没认领任何用例」等于没设闸门 —— 这种情况必须挡住，
// 否则删光规则的规则集也能过关。
func (r *SetResult) OK() bool {
	return r != nil && r.Failed == 0 && r.Bound > 0 && r.CompletenessConflicts == 0
}

// Report 一次离线规则单测的完整结果。
type Report struct {
	// CaseFiles 用例集文件（按文件名排序）。
	CaseFiles []string `json:"case_files"`
	// Sets 逐个规则集的结果。
	Sets []SetResult `json:"sets"`
}

// Total 用例总数（跨规则集）。
func (r *Report) Total() int {
	n := 0
	for _, s := range r.Sets {
		n += s.Total
	}
	return n
}

// Failed 没过的条数（跨规则集）。
func (r *Report) Failed() int {
	n := 0
	for _, s := range r.Sets {
		n += s.Failed
	}
	return n
}

// Passed 通过条数（跨规则集）。
func (r *Report) Passed() int {
	n := 0
	for _, s := range r.Sets {
		n += s.Passed
	}
	return n
}

// Skipped 没被认领的条数（跨规则集）。
func (r *Report) Skipped() int {
	n := 0
	for _, s := range r.Sets {
		n += s.Skipped
	}
	return n
}

// OK 整体是否放行：每个规则集都放行才算放行。
func (r *Report) OK() bool {
	if r == nil || len(r.Sets) == 0 {
		return false
	}
	for _, s := range r.Sets {
		if !s.OK() {
			return false
		}
	}
	return true
}

// FailedCases 列出没过（与闸门级失败）的用例。
func (r *Report) FailedCases() []CaseResult {
	var out []CaseResult
	for _, s := range r.Sets {
		for _, c := range s.Cases {
			if c.Status == StatusFail {
				out = append(out, c)
			}
		}
	}
	return out
}

// Options 离线单测的入参。
type Options struct {
	// CasePaths 用例集路径：文件或目录。目录按 *.yaml / *.yml 逐个读。
	CasePaths []string
	// RulePaths 规则集路径：文件或目录。目录按 *.yaml / *.yml 逐个装。
	RulePaths []string
}

// Run 跑一次离线规则单测。
//
// 流程与源产品 app/vmalert-tool 的 unittest 子命令一致：
//
//	收用例集 → 收规则集 → 逐条求值比对 → 逐条 pass / fail → 汇总
//
// 返回的 Report 里带逐条结果与逐字段差异；**由调用方拿报告的 OK() 决定
// 退出码** —— 这一层不自己退出，退出码是 CLI 的事。
func Run(opts Options) (*Report, error) {
	if len(opts.CasePaths) == 0 {
		return nil, fmt.Errorf("没有指定用例集：用例集是离线单测的题目，没题目就没法考")
	}
	if len(opts.RulePaths) == 0 {
		return nil, fmt.Errorf("没有指定规则集：没有待测口径就无从判定")
	}

	caseFiles, casePaths, err := loadCases(opts.CasePaths)
	if err != nil {
		return nil, err
	}
	sets, err := loadRuleSets(opts.RulePaths)
	if err != nil {
		return nil, err
	}

	rep := &Report{CaseFiles: casePaths}
	for _, set := range sets {
		rep.Sets = append(rep.Sets, runSet(caseFiles, set))
	}
	return rep, nil
}

// runSet 在一个规则集上跑一遍用例集。
func runSet(caseFiles []*ruleset.CaseFile, set *ruleset.Set) SetResult {
	gate := ruleset.RunCaseSuite(caseFiles, set)
	res := SetResult{
		RuleSetID:  set.ID,
		Version:    set.Version,
		SourcePath: set.SourcePath,
		Total:      gate.Total,
		Passed:     gate.Passed,
		Failed:     gate.Failed,
		Skipped:    gate.Skipped,
		Bound:      gate.Bound,
		Notes:      gate.Notes,
	}
	// 用例元信息（设备、评估时点）要从用例集里回查 —— 闸门报告里只留了
	// 用例 id 与规则名，诊断要指到「哪台设备、哪个时点」才查得下去。
	// 完备度口径复核：R7 那几条用例不被规则认领，Cases 里看不见它们，
	// 但口径改了它们的结论可能翻 —— 这笔账单独算，算完并进 OK()。
	for _, o := range ruleset.CheckCompletenessPolicy(caseFiles, set) {
		res.Completeness = append(res.Completeness, CompletenessResult{
			CaseID:          o.CaseID,
			File:            o.File,
			WrittenPolicy:   o.WrittenPolicy,
			CandidatePolicy: o.CandidatePolicy,
			Expected:        o.Expected,
			Actual:          o.Actual,
			Conflict:        o.Conflict,
			Failed:          o.Failed,
			Detail:          o.Detail,
		})
		if o.Conflict || o.Failed {
			res.CompletenessConflicts++
		}
	}
	meta := caseMeta(caseFiles)
	for _, o := range gate.Outcomes {
		c := CaseResult{
			CaseID:    o.CaseID,
			File:      o.File,
			AlertName: o.AlertName,
			RuleID:    o.RuleID,
			Bound:     o.Bound,
			Status:    Status(o.Status),
			Reason:    o.Reason,
		}
		if m, ok := meta[o.CaseID]; ok {
			c.DeviceCode = m.DeviceCode
			c.EvalTime = m.EvalTime
		}
		for _, d := range o.Diffs {
			c.Differences = append(c.Differences, Difference{
				Field:    d.Field,
				Expected: d.Expected,
				Actual:   d.Actual,
			})
		}
		res.Cases = append(res.Cases, c)
	}
	return res
}

// caseMeta 取用例集的元信息：用例 id → 设备编号 / 评估时点。
func caseMeta(files []*ruleset.CaseFile) map[string]struct {
	DeviceCode string
	EvalTime   string
} {
	out := map[string]struct {
		DeviceCode string
		EvalTime   string
	}{}
	for _, f := range files {
		for _, c := range f.Cases {
			out[c.CaseID] = struct {
				DeviceCode string
				EvalTime   string
			}{DeviceCode: c.DeviceCode, EvalTime: c.EvalTime}
		}
	}
	return out
}

// loadCases 读用例集：路径既可以是文件，也可以是目录。
//
// 目录按 *.yaml / *.yml 逐个读，按文件名排序 —— 报告的顺序要稳定，
// 两次跑的输出要能逐字比对。
func loadCases(paths []string) ([]*ruleset.CaseFile, []string, error) {
	var files []*ruleset.CaseFile
	var seenPaths []string
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		info, err := os.Stat(p)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, nil, fmt.Errorf("用例集路径不存在：%s", p)
			}
			return nil, nil, fmt.Errorf("读用例集路径 %s 失败: %w", p, err)
		}
		if !info.IsDir() {
			f, err := ruleset.LoadCaseFile(p)
			if err != nil {
				return nil, nil, err
			}
			files = append(files, f)
			seenPaths = append(seenPaths, p)
			continue
		}
		sub, err := ruleset.LoadCaseDir(p)
		if err != nil {
			return nil, nil, err
		}
		if len(sub) == 0 {
			return nil, nil, fmt.Errorf("用例集目录里一个用例集文件都没有：%s", p)
		}
		for _, f := range sub {
			files = append(files, f)
			seenPaths = append(seenPaths, f.Path)
		}
	}
	if len(files) == 0 {
		return nil, nil, fmt.Errorf("一条用例都没读到：离线单测的题目是空的")
	}
	return files, seenPaths, nil
}

// loadRuleSets 读规则集：路径既可以是文件，也可以是目录。
func loadRuleSets(paths []string) ([]*ruleset.Set, error) {
	var sets []*ruleset.Set
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		info, err := os.Stat(p)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, fmt.Errorf("规则集路径不存在：%s", p)
			}
			return nil, fmt.Errorf("读规则集路径 %s 失败: %w", p, err)
		}
		if !info.IsDir() {
			set, err := ruleset.Load(p)
			if err != nil {
				return nil, err
			}
			sets = append(sets, set)
			continue
		}
		sub, err := ruleset.LoadDir(p)
		if err != nil {
			return nil, err
		}
		if len(sub) == 0 {
			return nil, fmt.Errorf("规则集目录里没有 *.yaml 规则集文件：%s", p)
		}
		sets = append(sets, sub...)
	}
	if len(sets) == 0 {
		return nil, fmt.Errorf("没读到任何规则集：没有待测口径就无从判定")
	}
	return sets, nil
}

// SortRuleSets 按规则集 id 排序（报告顺序稳定）。
func SortRuleSets(sets []*ruleset.Set) {
	sort.Slice(sets, func(i, j int) bool { return sets[i].ID < sets[j].ID })
}

// RelPath 把路径压成相对当前工作目录的短写法（报告里用）。
func RelPath(p string) string {
	rel, err := filepath.Rel(".", p)
	if err != nil {
		return p
	}
	return rel
}
