package ruleset

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// HotReloader 规则集热更新闸门。
//
// 一句话：**改口径可以，但改完的这份口径得先过离线规则用例集，全绿才准换。**
//
// 三条纪律：
//
//  1. **不过就不换**：离线用例集里有任何一条没过，这份规则集就不许上线，
//     在跑的旧版本原样继续跑（不是「换一半」）。
//  2. **要么整体换，要么不动**：切换是一次指针替换，没有中间态 ——
//     两版口径混着跑出来的结论没法回放，比不换更糟。
//  3. **换过的留痕**：每次换都记下「谁改的、改了哪些字段、从哪版到哪版」，
//     旧版本留在档案里随时可回看。
type HotReloader struct {
	archive *Archive
	caseDir string

	mu     sync.RWMutex
	active map[string]*Set // 规则集 id → 当前生效的规则集
}

// NewHotReloader 建一个热更新闸门。
//
// caseDir 是离线规则用例集目录；**它是必填的** —— 没有用例集的闸门等于
// 没闸门，与其留个空壳让人以为「改口径已经有人把关了」，不如直接报错。
func NewHotReloader(archive *Archive, caseDir string) *HotReloader {
	if archive == nil {
		archive = NewArchive("")
	}
	return &HotReloader{archive: archive, caseDir: caseDir, active: map[string]*Set{}}
}

// ReloadResult 一次热更新的结果。
type ReloadResult struct {
	// SetID 规则集 id。
	SetID string `json:"rule_set_id"`
	// FromVersion 换之前的版本号；首次装入为空。
	FromVersion string `json:"from_version,omitempty"`
	// ToVersion 换之后的版本号。
	ToVersion string `json:"to_version"`
	// At 换的时点。
	At time.Time `json:"at"`
	// By 谁换的。
	By string `json:"by"`
	// Summary 一句话说明。
	Summary string `json:"summary,omitempty"`
	// Report 闸门报告（逐条用例结果）。
	Report *GateReport `json:"report"`
	// Change 变更留痕。
	Change *ChangeLog `json:"change,omitempty"`
}

// GateError 闸门拒绝的错误。
//
// 带上整份闸门报告：拒绝的时候要能一眼看出**是哪几条用例没过、为什么**，
// 只给一句「用例没过」等于让人自己再查一遍。
type GateError struct {
	// Err 规则集层的错误（错误码、字段、说明都在里面）。
	Err *Error
	// Report 闸门报告。
	Report *GateReport
}

// Error 渲染成「错误码 [文件] 说明」。
func (e *GateError) Error() string { return e.Err.Error() }

// Unwrap 让 errors.As 能取到规则集错误（错误码照旧能取到）。
func (e *GateError) Unwrap() error { return e.Err }

// Reload 换口径：先过离线用例集，全绿才换。
//
// 换不成的四种情形都不动在跑的版本：
//
//  1. 规则集本身校验不过（字段级错误，见 Set.Validate）；
//  2. 离线用例集没全绿 —— 落 RULE_SET_TEST_FAILED；
//  3. 候选规则集把原来有离线用例覆盖的规则删了 —— 落 RULE_SET_TEST_FAILED；
//  4. 版本号重复（版本号是回放锚点，重复就没有锚点）。
func (h *HotReloader) Reload(set *Set, by, summary string, at time.Time) (*ReloadResult, error) {
	report, err := h.Check(set)
	if err != nil {
		return nil, err
	}

	// 第四道：归档（含变更留痕）。归档失败同样不动在跑的版本。
	rec, err := h.archive.Register(set, by, summary, at)
	if err != nil {
		return nil, err
	}
	if err := h.archive.Activate(set.ID, set.Version); err != nil {
		return nil, err
	}

	// 切换：一次指针替换，没有中间态。
	h.mu.Lock()
	h.active[set.ID] = set
	h.mu.Unlock()

	return &ReloadResult{
		SetID:       set.ID,
		FromVersion: rec.Change.FromVersion,
		ToVersion:   set.Version,
		At:          at.UTC(),
		By:          by,
		Summary:     summary,
		Report:      report,
		Change:      rec.Change,
	}, nil
}

// Check 只跑闸门，不换口径（干跑）。
//
// 设备科改完 YAML 想先看看会不会被挡：跑一次 Check 就知道，不用真去换。
// 三道检查与 Reload 完全一致 —— 干跑放行了，真换也会放行。
func (h *HotReloader) Check(set *Set) (*GateReport, error) {
	if set == nil {
		return nil, newError(CodeFieldMissing, "", "", 0, "规则集是空的", nil)
	}
	// 第一道：规则集自身的字段级校验。
	if err := set.Validate(); err != nil {
		return nil, err
	}
	// 第一道之二：完备度口径改了就得换规则集版本号。
	//
	// 完备度口径决定「哪些设备这一期不出闲置结论」—— 改一个阈值，一批
	// 历史结论就得重跑。沿用旧版本号装上去，历史结论就再也说不清是哪
	// 一版口径算的。这道检查放在离线用例集之前：版本号没换是静态问题，
	// 跑用例也跑不出来。
	if err := h.checkCompletenessVersion(set); err != nil {
		return nil, err
	}
	// 第二道：离线用例集闸门。
	files, err := LoadCaseDir(h.caseDir)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, newError(CodeFileNotFound, h.caseDir, "", 0,
			"离线规则用例集目录里一个用例集文件都没有：没有用例集的闸门等于没闸门", nil)
	}
	report := RunCaseSuite(files, set)

	// 第二道之二：完备度口径复核。
	//
	// R7 那几条「数据不全」的用例不被任何闲置规则认领，在上面那道闸门里
	// 全是「未认领」—— 不计入失败。所以改完备度阈值时，规则认领那道闸门
	// 根本看不见。这道闸门专门复核它们：用候选规则集里的完备度口径把
	// 这些用例重算一遍，结论翻了就是口径改动推翻了当初设备科认下的判断，
	// 热更新被挡下来。
	report.Completeness = CheckCompletenessPolicy(files, set)
	if conflicts := CompletenessConflicts(report.Completeness); len(conflicts) > 0 {
		names := make([]string, 0, len(conflicts))
		for _, c := range conflicts {
			names = append(names, c.CaseID)
		}
		return report, &GateError{
			Err: newError(CodeCompletenessPolicyConflict, set.SourcePath, "completeness", 0,
				fmt.Sprintf("完备度口径改完之后，离线用例 %s 的结论翻了（共 %d 条）："+
					"新规则集拒绝热加载，在跑的旧版本保持不动；"+
					"先看清是哪几条翻了，再决定改口径还是改用例",
					strings.Join(names, " / "), len(conflicts)), nil),
			Report: report,
		}
	}

	// 第三道：回归检查 —— 候选规则集不能把原来有离线用例覆盖的规则删掉。
	if prev, ok := h.current(set.ID); ok {
		prevReport := RunCaseSuite(files, prev)
		candidate := boundRules(report)
		for _, ruleID := range sortedBoundRules(prevReport) {
			if candidate[ruleID] == 0 {
				report.Failed++
				report.Outcomes = append(report.Outcomes, CaseOutcome{
					CaseID:    "-",
					File:      h.caseDir,
					AlertName: ruleID,
					RuleID:    ruleID,
					Status:    CaseFail,
					Reason: fmt.Sprintf("候选规则集删掉了规则 %s：上一版有 %d 条离线用例覆盖它，"+
						"删规则要用例集一起改", ruleID, caseCountFor(prevReport, ruleID)),
				})
			}
		}
	}

	if report.Failed > 0 {
		return report, &GateError{
			Err: newError(CodeTestFailed, set.SourcePath, "", 0,
				fmt.Sprintf("离线规则用例集没过 %d 条（共 %d 条，已认领 %d 条），"+
					"新规则集拒绝热加载，在跑的旧版本保持不动",
					report.Failed, report.Total, report.Bound), nil),
			Report: report,
		}
	}
	return report, nil
}

// checkCompletenessVersion 完备度口径改了却沿用旧版本号 → 拒收。
//
// 只在「已经装过同一规则集 id 的某一版」时才有得比：第一次装没有上一版，
// 谈不上「沿用旧版本号」。
func (h *HotReloader) checkCompletenessVersion(set *Set) error {
	prev, ok := h.current(set.ID)
	if !ok {
		return nil
	}
	if prev.Version != set.Version {
		return nil
	}
	if prev.Completeness.Equal(set.Completeness) {
		return nil
	}
	return newError(CodeCompletenessVersionStale, set.SourcePath, "completeness.version", 0,
		fmt.Sprintf("完备度口径改了（%s → %s），但规则集版本号还是 %s："+
			"换了口径就要换版本号，否则历史结论说不清是哪一版算的",
			prev.Completeness.Describe(), set.Completeness.Describe(), set.Version), nil)
}

// Restore 从版本档案里恢复当前生效的规则集。
//
// 进程重启后，靠这个把「现在跑的是哪一版口径」接回来 —— 否则热更新闸门
// 的回归检查（不许删掉有离线用例覆盖的规则）会以为这是第一次装。
func (h *HotReloader) Restore() error {
	for _, setID := range h.archive.SetIDs() {
		rec, ok := h.archive.Current(setID)
		if !ok {
			continue
		}
		set, err := rec.Set()
		if err != nil {
			return err
		}
		h.mu.Lock()
		h.active[setID] = set
		h.mu.Unlock()
	}
	return nil
}

// Active 取当前生效的规则集。
func (h *HotReloader) Active(setID string) (*Set, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	set, ok := h.active[setID]
	return set, ok
}

// ActiveVersion 取当前生效的版本号。
func (h *HotReloader) ActiveVersion(setID string) string {
	set, ok := h.Active(setID)
	if !ok {
		return ""
	}
	return set.Version
}

// Archive 返回版本档案（回看旧版本用）。
func (h *HotReloader) Archive() *Archive { return h.archive }

// current 取当前生效的规则集（内部用）。
func (h *HotReloader) current(setID string) (*Set, bool) {
	return h.Active(setID)
}

// boundRules 列出报告里被认领的规则 id 与条数。
func boundRules(rep *GateReport) map[string]int {
	out := map[string]int{}
	if rep == nil {
		return out
	}
	for _, o := range rep.Outcomes {
		if o.RuleID != "" && o.Bound {
			out[o.RuleID]++
		}
	}
	return out
}

// sortedBoundRules 按规则 id 排序列出被认领的规则（顺序稳定，报告可逐字比对）。
func sortedBoundRules(rep *GateReport) []string {
	counts := boundRules(rep)
	out := make([]string, 0, len(counts))
	for id := range counts {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// DescribeGateReport 把闸门报告渲染成几行人话（命令行与界面共用）。
func DescribeGateReport(rep *GateReport) []string {
	if rep == nil {
		return []string{"（没有闸门报告）"}
	}
	out := []string{
		fmt.Sprintf("离线用例 %d 条：通过 %d ／ 没过 %d ／ 未认领 %d ／ 已认领 %d",
			rep.Total, rep.Passed, rep.Failed, rep.Skipped, rep.Bound),
	}
	for _, o := range rep.FailedOutcomes() {
		line := fmt.Sprintf("没过 %s（%s）：%s", o.CaseID, o.AlertName, o.Reason)
		out = append(out, line)
		for _, d := range o.Details {
			out = append(out, "  · "+d)
		}
	}
	if len(rep.Notes) > 0 {
		out = append(out, "口径差异提示：")
		for _, n := range rep.Notes {
			out = append(out, "  · "+n)
		}
	}
	if len(rep.Completeness) > 0 {
		conflicts := CompletenessConflicts(rep.Completeness)
		out = append(out, fmt.Sprintf("完备度口径复核 %d 条：冲突 %d 条",
			len(rep.Completeness), len(conflicts)))
		for _, o := range rep.Completeness {
			out = append(out, "  · "+DescribeCompletenessOutcome(o))
		}
	}
	return out
}

// SummarizeGate 把闸门报告压成一行（审计链与工单文案用）。
func SummarizeGate(rep *GateReport) string {
	if rep == nil {
		return "离线用例未跑"
	}
	return fmt.Sprintf("离线用例 %d 条：通过 %d ／ 没过 %d ／ 未认领 %d",
		rep.Total, rep.Passed, rep.Failed, rep.Skipped)
}

// SortedRuleIDs 把规则 id 排序（报告里顺序稳定）。
func SortedRuleIDs(set *Set) []string {
	ids := ruleIDsOf(set)
	sort.Strings(ids)
	return ids
}

// JoinLines 把多行拼成一段（供错误信息与报告复用）。
func JoinLines(lines []string) string {
	return strings.Join(lines, "；")
}
