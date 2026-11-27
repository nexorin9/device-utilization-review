package ruleset

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/verdict"
)

// 这一层是**热更新闸门的执行引擎**：把设备科自己写的离线规则用例集
// 在候选规则集上跑一遍，全绿才准换口径。
//
// 为什么要这道闸门：改口径是常态，但「改口径」不能等于「结论随时会变」。
// 阈值从 0.3 调到 0.25 看着只改了一个数，实际上会让一批设备从「闲置嫌疑」
// 变成「使用正常」—— 这些结论要发到科室、要派工单、要回写台账。
// 所以口径改动必须先过一遍离线用例集：过不了就说明这版口径的结论
// 跟当初设备科认下的那批用例对不上，先别换。
//
// 用例格式借鉴源仓库 app/vmalert-tool 的 unittest 子命令
// （eval_time / group_name / alertname / exp_alerts / exp_annotations），
// 只借鉴格式，不复制代码；本轮同构为设备域字段。

// CaseRuleParams 一条规则用例声明的口径。
type CaseRuleParams struct {
	// Metric 指标名。
	Metric string `yaml:"metric"`
	// WindowDays 近期窗口天数（基线窗口等长）。
	WindowDays int `yaml:"window_days"`
	// Threshold 闲置阈值比例。
	Threshold float64 `yaml:"threshold"`
	// ForDays 持续天数：命中须连续满足这么久才成立。
	ForDays int `yaml:"for_days"`
	// BaselineAlgorithm 基线算法名。
	BaselineAlgorithm string `yaml:"baseline_algorithm"`
	// MinCoverageDays 近期窗口最少有效天数；0 表示不设门槛。
	MinCoverageDays int `yaml:"min_coverage_days"`
	// DirtyRatioThreshold 脏行占比上限；超过判数据不全。
	DirtyRatioThreshold float64 `yaml:"dirty_ratio_threshold"`
	// ObservationDays 观察期天数；新装未满不判闲置。
	ObservationDays int `yaml:"observation_days"`
}

// CaseWindow 一条用例覆盖的窗口。
type CaseWindow struct {
	Days          int    `yaml:"days"`
	Start         string `yaml:"start"`
	End           string `yaml:"end"`
	BaselineStart string `yaml:"baseline_start"`
	BaselineEnd   string `yaml:"baseline_end"`
}

// CaseLedger 用例里的台账快照。
type CaseLedger struct {
	AssetNo      string `yaml:"asset_no"`
	Status       string `yaml:"status"`
	InstallDate  string `yaml:"install_date"`
	PurchaseDate string `yaml:"purchase_date"`
	Model        string `yaml:"model"`
	DeptCode     string `yaml:"dept_code"`
}

// CaseDaily 用例里的日用量序列（null = 那天没有流水）。
type CaseDaily struct {
	RecentStart   string     `yaml:"recent_start"`
	Recent        []*float64 `yaml:"recent"`
	BaselineStart string     `yaml:"baseline_start"`
	Baseline      []*float64 `yaml:"baseline"`
}

// CaseIngest 用例里的采集质量。
type CaseIngest struct {
	DirtyRows      int `yaml:"dirty_rows"`
	TotalRows      int `yaml:"total_rows"`
	EncodingErrors int `yaml:"encoding_errors"`
}

// CasePeer 同类设备池里的参照设备。
type CasePeer struct {
	AssetNo   string  `yaml:"asset_no"`
	Model     string  `yaml:"model"`
	DeptCode  string  `yaml:"dept_code"`
	RecentAvg float64 `yaml:"recent_avg"`
}

// CaseExpectAlert 期望的判定结论。
type CaseExpectAlert struct {
	Verdict         string  `yaml:"verdict"`
	BasisRule       string  `yaml:"basis_rule"`
	Reason          string  `yaml:"reason"`
	ExclusionReason string  `yaml:"exclusion_reason"`
	RecentAvg       float64 `yaml:"recent_avg"`
	BaselineAvg     float64 `yaml:"baseline_avg"`
	ThresholdLine   float64 `yaml:"threshold_line"`
}

// CaseExpectBasis 期望的依据（结构化，比自由文本可核对）。
type CaseExpectBasis struct {
	RuleID            string  `yaml:"rule_id"`
	Metric            string  `yaml:"metric"`
	BaselineAlgorithm string  `yaml:"baseline_algorithm"`
	Threshold         float64 `yaml:"threshold"`
	ThresholdLine     float64 `yaml:"threshold_line"`
	TrailingBelowDays int     `yaml:"trailing_below_days"`
	Basis             string  `yaml:"basis"`
}

// CaseBinding 用例里的实体绑定快照。
//
// 绑定状态是**结论的前置**：厂商流水绑不上台账（命中多台候选）时，那批行
// 裁决前不并入任何设备，这台设备压根没有「用没用」这回事 —— 结论是
// ambiguous（等人裁决），不是 insufficient_data（等人补采集）。两件事要
// 办的人不一样，不能混成一个「数据不全」。
type CaseBinding struct {
	// Status 绑定状态：unique（唯一命中）/ ambiguous（命中多台候选）。
	Status string `yaml:"status"`
	// Candidates 候选台账资产编号（ambiguous 时有值）。
	Candidates []string `yaml:"candidates"`
}

// RuleCase 一条规则用例。
type RuleCase struct {
	CaseID     string            `yaml:"case_id"`
	EvalTime   string            `yaml:"eval_time"`
	GroupName  string            `yaml:"group_name"`
	AlertName  string            `yaml:"alertname"`
	DeviceCode string            `yaml:"device_code"`
	Metric     string            `yaml:"metric"`
	Rule       CaseRuleParams    `yaml:"rule"`
	Window     CaseWindow        `yaml:"window"`
	Ledger     CaseLedger        `yaml:"ledger"`
	Binding    CaseBinding       `yaml:"binding"`
	Daily      CaseDaily         `yaml:"daily"`
	Peers      []CasePeer        `yaml:"peers"`
	Ingest     CaseIngest        `yaml:"ingest"`
	ExpAlerts  []CaseExpectAlert `yaml:"exp_alerts"`
	ExpBasis   CaseExpectBasis   `yaml:"exp_basis"`
	// CompletenessPolicy 这条用例是照哪一版完备度口径写的。
	//
	// 写了这一项，用例就**受完备度口径约束**：闸门会用候选规则集里的完备度
	// 口径把这条用例重算一遍，结论翻了就是口径改动推翻了当初设备科认下的
	// 判断 —— 热更新被挡下来。不写这一项的用例（如 R1 / R2 / R4 那几条
	// 口径约束）与完备度无关，按各自的方式复核。
	CompletenessPolicy string `yaml:"completeness_policy"`
}

// BindingAmbiguous 这条用例是不是「绑定歧义」情形。
func (c RuleCase) BindingAmbiguous() bool {
	return strings.EqualFold(strings.TrimSpace(c.Binding.Status), "ambiguous")
}

// CaseFile 一个用例集文件。
type CaseFile struct {
	// Path 文件路径（错误提示用）。
	Path string `yaml:"-"`
	// RuleSet 这批用例针对哪个规则集。
	RuleSet string `yaml:"rule_set"`
	// Cases 用例列表。
	Cases []RuleCase `yaml:"cases"`
}

// LoadCaseFile 读一个用例集文件。
func LoadCaseFile(path string) (*CaseFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, newError(CodeFileNotFound, path, "", 0, "规则用例集文件读不出来", err)
	}
	var f CaseFile
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, newError(CodeInvalidYAML, path, "", 0,
			fmt.Sprintf("规则用例集不是合法 YAML：%v", err), err)
	}
	f.Path = path
	if len(f.Cases) == 0 {
		return nil, newError(CodeFieldMissing, path, "cases", 0,
			"规则用例集里一条用例都没有：空用例集的闸门等于没闸门", nil)
	}
	for i, c := range f.Cases {
		if strings.TrimSpace(c.CaseID) == "" {
			return nil, newError(CodeFieldMissing, path, fmt.Sprintf("cases[%d].case_id", i), 0,
				"用例缺 case_id：闸门报告要能点名是哪一条用例没过", nil)
		}
	}
	return &f, nil
}

// LoadCaseDir 读一个目录下的全部用例集文件（按文件名排序）。
func LoadCaseDir(dir string) ([]*CaseFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, newError(CodeFileNotFound, dir, "", 0,
				"规则用例集目录不存在；闸门目录配错了，或用例集还没部署上去", err)
		}
		return nil, newError(CodeFileNotFound, dir, "", 0, "规则用例集目录读不出来", err)
	}
	var paths []string
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		switch strings.ToLower(filepath.Ext(e.Name())) {
		case ".yaml", ".yml":
			paths = append(paths, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(paths)
	out := make([]*CaseFile, 0, len(paths))
	for _, p := range paths {
		f, err := LoadCaseFile(p)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// CaseStatus 一条用例的执行结果分类。
type CaseStatus string

const (
	// CasePass 用例通过。
	CasePass CaseStatus = "pass"
	// CaseFail 用例没过。
	CaseFail CaseStatus = "fail"
	// CaseSkip 用例没被认领（候选规则集里没有对应的规则），不计入失败。
	CaseSkip CaseStatus = "skip"
)

// CaseOutcome 一条用例的执行结果。
type CaseOutcome struct {
	// CaseID 用例 id。
	CaseID string `json:"case_id"`
	// File 用例集文件。
	File string `json:"file"`
	// AlertName 用例指向的规则名。
	AlertName string `json:"alertname"`
	// RuleID 认领这条用例的规则 id（未认领为空）。
	RuleID string `json:"rule_id,omitempty"`
	// Bound 这条用例是否被候选规则集认领（认领了但没过也算认领）。
	//
	// 「认领」与「通过」分开记：认领说明这份规则集有离线用例盯着，
	// 通过说明这一版的结论跟用例写死的期望一致。
	Bound bool `json:"bound"`
	// Status 结果分类。
	Status CaseStatus `json:"status"`
	// Reason 一句话结论。
	Reason string `json:"reason"`
	// Details 具体差异（没过时逐条列出，给人看的文案）。
	Details []string `json:"details,omitempty"`
	// Diffs 同一批差异的结构化形式（字段名 / 期望 / 实际）。
	//
	// Details 是给人读的，机器读不了 —— 离线单测 CLI 要把「哪个字段不同」
	// 摆进 JSON 输出，就得有一份带字段名的形式。两份内容同源，
	// 都是 CompareCase 出来的。
	Diffs []CaseDiff `json:"diffs,omitempty"`
}

// GateReport 闸门报告：候选规则集在离线用例集上跑出来的结果。
type GateReport struct {
	// Total 用例总数。
	Total int `json:"total"`
	// Passed 通过条数。
	Passed int `json:"passed"`
	// Failed 没过的条数。
	Failed int `json:"failed"`
	// Skipped 没被认领的条数。
	Skipped int `json:"skipped"`
	// Bound 被候选规则集认领的条数（含认领了但没过的）。
	Bound int `json:"bound"`
	// Outcomes 逐条结果。
	Outcomes []CaseOutcome `json:"outcomes"`
	// Completeness 完备度口径复核的逐条结果。
	//
	// 与 Outcomes 分开放：Outcomes 是「规则认领那道闸门」的结果，
	// Completeness 是「完备度口径那道闸门」的结果 —— R7 那几条用例不被
	// 任何规则认领，在 Outcomes 里是「未认领」，但在 Completeness 里是
	// 逐条复核过的。混在一起会让人以为「未认领 = 没验过」。
	Completeness []CompletenessOutcome `json:"completeness,omitempty"`
	// Notes 口径差异提示（不判失败，但要让人看见）。
	Notes []string `json:"notes,omitempty"`
}

// OK 闸门是否放行。
//
// 放行条件两条：一条都没不过，且**至少有一条用例被认领**。
// 「一条都没不过但也没认领任何用例」等于没设闸门 —— 这种情况必须挡住，
// 否则删光规则的规则集也能换上去。
func (r *GateReport) OK() bool {
	return r != nil && r.Failed == 0 && r.Bound > 0
}

// FailedOutcomes 列出没过（与闸门级失败）的用例。
func (r *GateReport) FailedOutcomes() []CaseOutcome {
	if r == nil {
		return nil
	}
	out := make([]CaseOutcome, 0, r.Failed)
	for _, o := range r.Outcomes {
		if o.Status == CaseFail {
			out = append(out, o)
		}
	}
	return out
}

// RunCaseSuite 在候选规则集上跑一遍离线规则用例集。
//
// 逐条用例做两件事：
//
//  1. **用例自洽复核**：拿用例自己的数据与口径重算一遍，结论、基线日均、
//     阈值线、连续天数都要跟用例写死的期望值对得上。对不上说明这条用例
//     本身写坏了 —— 用例坏了就没资格当闸门。
//  2. **口径认领**：用例指向的规则（alertname）必须在候选规则集里找得到，
//     而且规则声明的阈值与基线算法要和用例写的一致。改口径不改用例，
//     这里就会挡住。
//
// 找不到对应规则的用例记「未认领」：R1 / R2 / R4 / R6 / R7 那几条是
// 规则集之外的口径约束（绑定、排除、完备度），不由某一条规则实现，
// 没有对应规则是正常的 —— 但报告里要列出来，让人看得见覆盖面。
func RunCaseSuite(files []*CaseFile, set *Set) *GateReport {
	rep := &GateReport{}
	if set == nil {
		rep.Outcomes = append(rep.Outcomes, CaseOutcome{
			CaseID: "-", Status: CaseFail, Reason: "候选规则集是空的",
		})
		rep.Failed = 1
		rep.Total = 1
		return rep
	}
	for _, f := range files {
		for _, c := range f.Cases {
			rep.Total++
			out, note := runOneCase(f, c, set)
			if note != "" {
				rep.Notes = append(rep.Notes, note)
			}
			switch out.Status {
			case CasePass:
				rep.Passed++
			case CaseFail:
				rep.Failed++
			case CaseSkip:
				rep.Skipped++
			}
			if out.Bound {
				rep.Bound++
			}
			rep.Outcomes = append(rep.Outcomes, out)
		}
	}
	if rep.Bound == 0 && rep.Failed == 0 {
		rep.Failed++
		rep.Outcomes = append(rep.Outcomes, CaseOutcome{
			CaseID: "-", Status: CaseFail,
			Reason: "没有任何一条离线用例认领这份候选规则集：这份规则集还没被用例集认领，不该换上去",
		})
	}
	return rep
}

// runOneCase 跑一条用例。
func runOneCase(f *CaseFile, c RuleCase, set *Set) (CaseOutcome, string) {
	out := CaseOutcome{CaseID: c.CaseID, File: f.Path, AlertName: c.AlertName}

	// 一、认领规则。
	rule, bound, note := bindRule(c, set)
	if !bound {
		out.Status = CaseSkip
		out.Reason = fmt.Sprintf("候选规则集里没有认领这条用例的规则（%s）："+
			"这条用例考的是规则集之外的口径约束，不计入失败", c.AlertName)
		return out, note
	}
	out.RuleID = rule.ID
	out.Bound = true

	// 二、口径一致性：规则声明的阈值与基线算法要和用例写的一致。
	var details []string
	var diffs []CaseDiff
	if !closeEnough(rule.Threshold, c.Rule.Threshold) {
		details = append(details, fmt.Sprintf("口径不一致：规则 %s 的阈值是 %.4g，用例 %s 写的是 %.4g；"+
			"改口径要先改离线用例", rule.ID, rule.Threshold, c.CaseID, c.Rule.Threshold))
		diffs = append(diffs, CaseDiff{
			Field:    "rule_threshold",
			Expected: formatFloat(c.Rule.Threshold),
			Actual:   formatFloat(rule.Threshold),
		})
	}
	if rule.Baseline != c.Rule.BaselineAlgorithm {
		details = append(details, fmt.Sprintf("口径不一致：规则 %s 的基线算法是 %s，用例 %s 写的是 %s；"+
			"改口径要先改离线用例", rule.ID, rule.Baseline, c.CaseID, c.Rule.BaselineAlgorithm))
		diffs = append(diffs, CaseDiff{
			Field:    "rule_baseline",
			Expected: c.Rule.BaselineAlgorithm,
			Actual:   rule.Baseline,
		})
	}
	if len(details) > 0 {
		out.Status = CaseFail
		out.Reason = "候选规则集的口径与离线用例对不上"
		out.Details = details
		out.Diffs = diffs
		return out, note
	}

	// 三、用例自洽复核：按用例自己的数据与口径重算一遍。
	got, err := EvaluateCase(c)
	if err != nil {
		out.Status = CaseFail
		out.Reason = "用例复算失败"
		out.Details = []string{err.Error()}
		out.Diffs = []CaseDiff{{Field: "recompute", Expected: "可复算", Actual: err.Error()}}
		return out, note
	}
	if len(c.ExpAlerts) == 0 {
		out.Status = CaseFail
		out.Reason = "用例没写期望结论（exp_alerts）：没有期望就没有闸门"
		out.Diffs = []CaseDiff{{Field: "exp_alerts", Expected: "至少一条期望结论", Actual: "空"}}
		return out, note
	}
	// 比对只有一份实现：闸门报告与 rulecheck 离线单测都走 CompareCase，
	// 两边报出来的差异字段必须逐字一致 —— 两套口径各说各话时，
	// 设备科根本不知道该信哪边。
	diffs = CompareCase(c, got)
	for _, d := range diffs {
		details = append(details, d.String())
	}
	if len(details) > 0 {
		out.Status = CaseFail
		out.Reason = "离线用例没过：候选规则集算出来的结论与用例写死的期望对不上"
		out.Details = details
		out.Diffs = diffs
		return out, note
	}

	out.Status = CasePass
	out.Reason = fmt.Sprintf("结论 %s 与期望一致（阈值线 %.4f，连续 %d 天）",
		got.Verdict, got.ThresholdLine, got.TrailingBelow)
	return out, note
}

// bindRule 给用例认领规则。
//
// 认领顺序：规则 id 精确相等 → 规则的 labels.basis 等于用例 exp_basis.rule_id
// 且基线算法一致（此时若命中多条且阈值不一致，取阈值一致的那条）。
func bindRule(c RuleCase, set *Set) (Rule, bool, string) {
	for _, r := range set.Rules {
		if r.ID == c.AlertName {
			return r, true, ""
		}
	}
	// 按依据条款号认领（labels.basis）。
	var candidates []Rule
	for _, r := range set.Rules {
		if r.Labels["basis"] != "" && r.Labels["basis"] == c.ExpBasis.RuleID {
			candidates = append(candidates, r)
		}
	}
	if len(candidates) == 0 {
		return Rule{}, false, ""
	}
	if len(candidates) == 1 {
		return candidates[0], true, ""
	}
	// 多条候选：按基线算法与阈值筛。
	var narrowed []Rule
	for _, r := range candidates {
		if r.Baseline == c.Rule.BaselineAlgorithm && closeEnough(r.Threshold, c.Rule.Threshold) {
			narrowed = append(narrowed, r)
		}
	}
	if len(narrowed) == 1 {
		return narrowed[0], true, ""
	}
	note := fmt.Sprintf("用例 %s 指向 %s（依据 %s），候选规则集里有多条同依据规则，这条用例没被唯一认领，按未认领处理",
		c.CaseID, c.AlertName, c.ExpBasis.RuleID)
	return Rule{}, false, note
}

// CaseResult 一条用例的复算结果。
//
// 字段导出，因为离线单测 CLI（internal/rulecheck）要把复算值与用例写死的
// 期望值逐字段摆出来给人看 —— 「哪个字段不同」比「没过」有用得多。
type CaseResult struct {
	// Verdict 复算出的结论（idle / not_idle / excluded / insufficient_data）。
	Verdict string
	// Reason 一句话结论。
	Reason string
	// ExclusionReason 排除原因（R6 排除态）。
	ExclusionReason string
	// RecentAvg 近期日均。
	RecentAvg float64
	// BaselineAvg 基线日均。
	BaselineAvg float64
	// ThresholdLine 阈值线（基线 × 阈值）。
	ThresholdLine float64
	// TrailingBelow 末尾连续低于阈值线的天数。
	TrailingBelow int
	// CoverageDays 近期窗口内有流水的天数。
	CoverageDays int
}

// CaseDiff 一条用例的逐字段差异。
//
// 「没过」不是可行动的结论，「阈值线复算 2.8571、用例期望 3.0000」才是。
// 所以差异按字段拆开存，命令行与 JSON 两种输出都基于它。
type CaseDiff struct {
	// Field 字段名（机器可读，如 verdict / threshold_line）。
	Field string
	// Expected 期望值（按用例写死的值渲染）。
	Expected string
	// Actual 实际值（按复算结果渲染）。
	Actual string
}

// String 渲染成一行人话：字段：期望 X，实际 Y。
func (d CaseDiff) String() string {
	return fmt.Sprintf("%s：期望 %s，实际 %s", d.Field, d.Expected, d.Actual)
}

// CompareCase 逐字段比对一条用例的复算结果与写死的期望值。
//
// 返回空切片表示一致。**这是唯一的比对实现** —— 闸门报告（RunCaseSuite）与
// 离线单测 CLI（internal/rulecheck）都调它，两边报出来的差异必须一致。
//
// 比对的字段：
//
//	verdict           结论
//	recent_avg        近期日均
//	baseline_avg      基线日均
//	threshold_line    阈值线
//	trailing_below_days 末尾连续低于阈值线的天数
//	exclusion_reason  排除原因
//	basis_rule        用例自洽（exp_basis.rule_id 与 exp_alerts[0].basis_rule）
//
// 结论为 excluded / insufficient_data 时不比对日均与阈值线 —— 那两种结论
// 本来就不出日均，比对只会报出一堆无意义的差异。
func CompareCase(c RuleCase, got CaseResult) []CaseDiff {
	var diffs []CaseDiff
	if len(c.ExpAlerts) == 0 {
		return diffs
	}
	want := c.ExpAlerts[0]
	if got.Verdict != want.Verdict {
		diffs = append(diffs, CaseDiff{
			Field:    "verdict",
			Expected: want.Verdict,
			Actual:   got.Verdict,
		})
	}
	if want.Verdict != "excluded" && want.Verdict != "insufficient_data" {
		if !closeEnough(got.RecentAvg, want.RecentAvg) {
			diffs = append(diffs, CaseDiff{
				Field:    "recent_avg",
				Expected: formatFloat(want.RecentAvg),
				Actual:   formatFloat(got.RecentAvg),
			})
		}
		if !closeEnough(got.BaselineAvg, want.BaselineAvg) {
			diffs = append(diffs, CaseDiff{
				Field:    "baseline_avg",
				Expected: formatFloat(want.BaselineAvg),
				Actual:   formatFloat(got.BaselineAvg),
			})
		}
		if !closeEnough(got.ThresholdLine, want.ThresholdLine) {
			diffs = append(diffs, CaseDiff{
				Field:    "threshold_line",
				Expected: formatFloat(want.ThresholdLine),
				Actual:   formatFloat(got.ThresholdLine),
			})
		}
	}
	if c.ExpBasis.RuleID != "" && want.BasisRule != "" && c.ExpBasis.RuleID != want.BasisRule {
		diffs = append(diffs, CaseDiff{
			Field:    "basis_rule",
			Expected: c.ExpBasis.RuleID,
			Actual:   want.BasisRule,
		})
	}
	if got.TrailingBelow != c.ExpBasis.TrailingBelowDays {
		diffs = append(diffs, CaseDiff{
			Field:    "trailing_below_days",
			Expected: itoa(c.ExpBasis.TrailingBelowDays),
			Actual:   itoa(got.TrailingBelow),
		})
	}
	if want.ExclusionReason != "" && got.ExclusionReason != want.ExclusionReason {
		diffs = append(diffs, CaseDiff{
			Field:    "exclusion_reason",
			Expected: want.ExclusionReason,
			Actual:   got.ExclusionReason,
		})
	}
	return diffs
}

// formatFloat 浮点数渲染成 4 位小数（与用例标注口径一致）。
func formatFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', 4, 64)
}

// EvaluateCase 按用例自己的数据与口径复算一遍结论。
//
// 口径与 tests/gold 里人工标注用例的口径一致（同一套算法定义、两处独立实现）：
// 日均的分母是**窗口天数**（缺采样的日子算 0，不是只除以有流水的天数）——
// 分母换成有效天数会让采集缺口期的日均虚高，「停用了」与「没采到数」就分不开了。
func EvaluateCase(c RuleCase) (CaseResult, error) {
	return evaluateCase(c, nil)
}

// evaluateCase 复算一条用例；policy 非空时用 policy 的完备度阈值替代
// 用例自己写死的阈值。
//
// 「替代」而不是「合并」：policy 是一整版口径（版本号 + 四项阈值），
// 拿它去复算用例，问的是「按这版口径，这条用例的结论还成立吗」。
func evaluateCase(c RuleCase, policy *verdict.CompletenessPolicy) (CaseResult, error) {
	var res CaseResult
	days := c.Rule.WindowDays
	if days <= 0 {
		days = c.Window.Days
	}
	if days <= 0 {
		return res, fmt.Errorf("用例 %s 没写窗口天数", c.CaseID)
	}

	var recentSum float64
	var covered int
	for _, v := range c.Daily.Recent {
		if v == nil {
			continue
		}
		recentSum += *v
		covered++
	}
	res.CoverageDays = covered
	if covered > 0 {
		res.RecentAvg = recentSum / float64(days)
	}

	switch c.Rule.BaselineAlgorithm {
	case "peer_median":
		vals := make([]float64, 0, len(c.Peers))
		for _, p := range c.Peers {
			vals = append(vals, p.RecentAvg)
		}
		sort.Float64s(vals)
		res.BaselineAvg = medianOf(vals)
	default:
		var bsum float64
		var bcount int
		for _, v := range c.Daily.Baseline {
			if v == nil {
				continue
			}
			bsum += *v
			bcount++
		}
		if bcount > 0 {
			res.BaselineAvg = bsum / float64(days)
		}
	}
	res.ThresholdLine = res.BaselineAvg * c.Rule.Threshold

	// 连续段：从窗口最后一天往前数，遇到缺采样或回到阈值线以上即中止。
	for i := len(c.Daily.Recent) - 1; i >= 0; i-- {
		v := c.Daily.Recent[i]
		if v == nil || *v >= res.ThresholdLine {
			break
		}
		res.TrailingBelow++
	}

	// 一、R6 排除态：台账状态或观察期。
	if reason, ok := exclusionReasonOf(c.Ledger, c.EvalTime, c.Rule.ObservationDays); ok {
		res.Verdict = "excluded"
		res.ExclusionReason = reason
		res.Reason = reason
		return res, nil
	}

	// 二、绑定歧义：这批流水在裁决前不并入任何设备。
	//
	// 排在完备度之前：歧义不是「数据不全」，是「这批数据还没归到人头上」。
	// 两件事要办的人不一样 —— 歧义等设备科裁决，缺口等厂商补采集。混成
	// 一句「数据不全」，科室不知道该找谁。
	if c.BindingAmbiguous() {
		res.Verdict = "ambiguous"
		res.Reason = fmt.Sprintf("绑定歧义未决：厂商编号命中 %d 条台账候选（%s），裁决前不并入任何设备",
			len(c.Binding.Candidates), strings.Join(c.Binding.Candidates, " / "))
		return res, nil
	}

	// 三、R7 数据完备度。
	//
	// 阈值来源：给了完备度口径就按口径的来（闸门复核时走这条路），没给就按
	// 用例自己写死的（离线单测独立复算时走这条路）。
	minCoverage := c.Rule.MinCoverageDays
	dirtyThreshold := c.Rule.DirtyRatioThreshold
	if policy != nil {
		minCoverage = policy.MinCoverageDays
		dirtyThreshold = policy.DirtyRatioThreshold
		if minCoverage > days {
			// 与 internal/verdict 的 AssessCompleteness 同一口径：最低覆盖
			// 天数比窗口还长时按窗口封顶，不让一台设备因为配置笔误整期判不出。
			minCoverage = days
		}
	}
	dirtyRatio := 0.0
	if c.Ingest.TotalRows > 0 {
		dirtyRatio = float64(c.Ingest.DirtyRows) / float64(c.Ingest.TotalRows)
	}
	// 尾部中断：贴着评估时点的那一段没有采样。与 internal/verdict 的
	// AssessCompleteness 同一口径（verdict.TailGapLimitDays）—— 离线闸门
	// 与常驻服务必须对同一条数据给出同一个结论。
	tailGap, lastDataDay := trailingGapOf(c.Daily.Recent, c.Daily.RecentStart)
	switch {
	case c.Ingest.EncodingErrors > 0:
		// 编码异常排在采集缺口前面 —— 与 internal/verdict 的
		// AssessCompleteness 同一口径：整段数据没读进来是**根因**，
		// 覆盖天数不够只是它的后果。先报「采集缺口」会把根因盖住，
		// 科室拿着「少采了几天」去催厂商，其实要先去查编码。
		res.Verdict = "insufficient_data"
		res.Reason = fmt.Sprintf("编码错误 %d 条，数据不全", c.Ingest.EncodingErrors)
		return res, nil
	case minCoverage > 0 && covered < minCoverage:
		res.Verdict = "insufficient_data"
		res.Reason = fmt.Sprintf("采集缺口：近 %d 天仅 %d 天有流水（覆盖 %d/%d < 最低覆盖 %d 天）",
			days, covered, covered, days, minCoverage)
		return res, nil
	case tailGap >= verdict.TailGapLimitDays:
		// 尾部中断：采集侧停了，不是设备闲了 —— 这一期不出闲置结论。
		res.Verdict = "insufficient_data"
		if lastDataDay == "" {
			res.Reason = fmt.Sprintf("近 %d 天没有任何流水（尾部中断 %d 天，尾部中断上限 %d 天）",
				days, tailGap, verdict.TailGapLimitDays)
		} else {
			res.Reason = fmt.Sprintf("最近一次流水 %s，此后 %d 天没有新数据进来（尾部中断上限 %d 天）",
				lastDataDay, tailGap, verdict.TailGapLimitDays)
		}
		return res, nil
	case dirtyThreshold > 0 && dirtyRatio > dirtyThreshold:
		res.Verdict = "insufficient_data"
		res.Reason = fmt.Sprintf("脏行占比 %.4f 超过上限 %.4f，数据不全", dirtyRatio, dirtyThreshold)
		return res, nil
	case res.BaselineAvg == 0:
		res.Verdict = "insufficient_data"
		res.Reason = "基线无有效使用量"
		return res, nil
	}

	// 四、闲置判定：日均低于阈值线，且连续满足 for 天。
	if covered > 0 && res.RecentAvg < res.ThresholdLine &&
		(c.Rule.ForDays == 0 || res.TrailingBelow >= c.Rule.ForDays) {
		res.Verdict = "idle"
		return res, nil
	}
	res.Verdict = "not_idle"
	return res, nil
}

// trailingGapOf 尾部中断天数与最后一条流水日期。
//
// 尾部 = 贴着窗口末端的那一段缺采样（nil = 那天没有数据）。与
// internal/verdict 的 trailingGapDays 同一口径：判定层按事实行算，这里按
// 用例的采样序列算，两边给出同一个结论，离线闸门才拦得住口径漂移。
func trailingGapOf(recent []*float64, recentStart string) (int, string) {
	gap := 0
	lastIdx := -1
	for i := len(recent) - 1; i >= 0; i-- {
		if recent[i] == nil {
			gap++
			continue
		}
		lastIdx = i
		break
	}
	if lastIdx < 0 {
		// 一条采样都没有：整段窗口都是尾部中断（判定层那边先被「无流水」
		// 那条规则接住，结论同样是数据不全）。
		return gap, ""
	}
	last := recentStart
	if t, err := time.Parse("2006-01-02", recentStart); err == nil {
		last = t.AddDate(0, 0, lastIdx).Format("2006-01-02")
	}
	return gap, last
}

// exclusionReasonOf 判这台设备这一期是否落在 R6 排除态。
func exclusionReasonOf(l CaseLedger, evalTime string, observationDays int) (string, bool) {
	status, ok := entity.NormalizeStatus(l.Status)
	if ok {
		switch status {
		case entity.StatusTransfer:
			return string(entity.ReasonTransferInTransit), true
		case entity.StatusRepairing:
			return string(entity.ReasonRepairing), true
		case entity.StatusSeasonal:
			return string(entity.ReasonSeasonal), true
		}
	}
	if observationDays > 0 {
		inst := parseCaseDate(l.InstallDate)
		eval := parseCaseDate(evalTime)
		if !inst.IsZero() && !eval.IsZero() {
			days := int(eval.Sub(inst).Hours() / 24)
			if days < observationDays {
				return string(entity.ReasonObservationPeriod), true
			}
		}
	}
	return "", false
}

// parseCaseDate 解析日期（只取到日）。
func parseCaseDate(s string) time.Time {
	s = strings.TrimSpace(s)
	if len(s) >= 10 {
		s = s[:10]
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// medianOf 取中位数。
func medianOf(sorted []float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}

// closeEnough 两个浮点数是否相等（容差 1e-4）。
//
// 容差取 1e-4 是因为用例里的期望值按 4 位小数标注（0.3571 就是 5/14），
// 用更严的容差会把「标注四舍五入」误判成「口径变了」。真正的口径改动
// （阈值 0.3 → 0.25）远大于这个容差，不会被放过。
func closeEnough(a, b float64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d <= 1e-4
}

// formatCaseID 渲染用例 id（报告用）。
func formatCaseID(c RuleCase) string {
	if c.CaseID == "" {
		return "(未编号)"
	}
	return c.CaseID + "(" + c.AlertName + ")"
}

// caseCountFor 统计某个规则认领了多少条用例（回归检查用）。
func caseCountFor(rep *GateReport, ruleID string) int {
	if rep == nil {
		return 0
	}
	n := 0
	for _, o := range rep.Outcomes {
		if o.RuleID == ruleID && o.Status == CasePass {
			n++
		}
	}
	return n
}

// ruleIDsOf 列出一个规则集里的规则 id。
func ruleIDsOf(set *Set) []string {
	if set == nil {
		return nil
	}
	out := make([]string, 0, len(set.Rules))
	for _, r := range set.Rules {
		out = append(out, r.ID)
	}
	return out
}

// itoa 把整数转成字符串（报告里拼数字用）。
func itoa(n int) string { return strconv.Itoa(n) }
