// Package verdict 输出判定结果与证据链。
//
// 本轮（竖切）用的是最窄口径：近 N 天日均使用量 < 自身同期基线 × 阈值。
// 声明式规则引擎与 for 持续时长状态机在后续任务接上，届时本文件的
// 直算结果作为回归基准 —— 引擎必须复现同样的结论。
//
// 一条判定要能回答四个问题，缺一个就发不出去：
//
//	结论是什么      → Verdict
//	凭什么这么说    → BasisRule / BasisExpr / Basis（依据条款：文件 + 文号 + 原文）
//	拿哪几行算的    → Evidence（证据链，每条指回原始流水行号）
//	哪一版口径算的  → RuleSetID / RuleSetVersion / BaselineVersion
package verdict

import (
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"device-utilization-review/internal/ingest"
)

// 判定结论。
const (
	VerdictIdle             = "idle"              // 闲置嫌疑（待人工确认）
	VerdictNotIdle          = "not_idle"          // 使用强度正常
	VerdictInsufficientData = "insufficient_data" // 数据不全，不出闲置结论
	VerdictAmbiguous        = "ambiguous"         // 实体绑定歧义，裁决前不并入任何设备
)

// 窄口径直算的依据标识，写进每条判定的 basis_rule 列。
const (
	BasisRuleNarrow = "R5-窄口径直算"
	// BaselineSelfPrevWindow 自身同期基线：上一个同长度窗口。
	BaselineSelfPrevWindow = "self_prev_window"
)

// Options 判定参数。阈值与窗口须由设备科书面选定后写入规则配置，
// 这里先用默认值跑通竖切路径。
type Options struct {
	WindowDays      int                 // 近期窗口与基线窗口的天数（等长）
	Threshold       float64             // 闲置阈值比例：近期日均 < 基线 × 阈值
	MinCoverageDays int                 // 近期窗口内至少要有多少天的流水，否则判数据不全
	EvalTime        time.Time           // 评估时点；零值取事实行的最大时间
	MaxEvidence     int                 // 每条判定最多列出的证据行数
	DeviceCodes     map[string][]string // asset_no → 厂商侧设备编号（用于回显设备编号）
	DeptByAsset     map[string]string   // asset_no → 科室代码
	// RuleSetID 产出这条判定的规则集 id（空 = 窄口径直算，没有绑定规则集）。
	RuleSetID string
	// RuleSetVersion 产出这条判定的规则集版本号。
	//
	// 这两个字段是**版本与结论的绑定点**：每条判定都要能回答「它是哪一版
	// 口径算出来的」。历史结论按版本重放时，靠的就是这个版本号。
	RuleSetVersion string
	// RuleID 产出这条判定的规则 id（空 = 窄口径直算）。
	RuleID string
	// BasisExpr 判定表达式原文（写进每条判定）。
	//
	// 表达式原文要跟结论一起留着：结论说「低于阈值线」，表达式说的是
	// 「跟哪一段比、比的是哪个指标、阈值几成」。
	BasisExpr string
	// BasisClauseID 命中条款号（R1–R7）。
	//
	// 空 = 按规则 id 前缀推断（"R5-idle" → "R5"）。两条路都认不出时，
	// 判定挂一条「依据条款未登记」的条款 —— 让没依据这件事看得见。
	BasisClauseID string
	// BaselineVersion 基线口径版本号。
	//
	// 「跟谁比」连同窗口、分母、阈值是设备科的口径，口径会改。规则集引用
	// 具体的口径版本，「上个月那台设备为什么判闲置」才答得出来。
	BaselineVersion string
	// Completeness 完备度口径（可配置 + 版本化）。
	//
	// 版本号为空表示「没给口径」：此时取默认口径，且最低覆盖天数沿用
	// 本结构里的 MinCoverageDays（老调用方不用改）。给了版本号就以口径
	// 为准 —— 规则集里写了什么就算什么。
	Completeness CompletenessPolicy
	// SourceQuality 各来源的数据质量统计（接入层给的）。
	//
	// 坏行占比按来源统计，不按设备分摊：脏行常常连设备编号都认不出，
	// 按设备分摊是假精确。
	SourceQuality []SourceQuality
	// AmbiguityHits 与各台设备相关的未裁决歧义：资产编号 → 歧义条目。
	//
	// 候选设备挂着未裁决的歧义时，它这一期的使用量说不准 —— 那批流水
	// 可能本来就是它的。这种设备判数据不全，不出闲置结论。
	AmbiguityHits map[string][]AmbiguityHit
}

// DefaultOptions 返回竖切阶段的默认判定参数。
func DefaultOptions() Options {
	return Options{WindowDays: 30, Threshold: 0.3, MinCoverageDays: 25, MaxEvidence: DefaultMaxEvidence}
}

// Window 判定窗口。
//
// 近期窗口 = 被判定的那一段；基线窗口 = 拿来比的那一段（等长、紧邻）。
// 两段窗口都要写进判定：「跟哪一段比」是设备科最会追问的一句。
type Window struct {
	// Start 近期窗口起（YYYY-MM-DD，含）。
	Start string
	// End 近期窗口止（YYYY-MM-DD，含）。
	End string
	// Days 近期窗口天数（基线窗口等长）。
	Days int
	// BaselineStart 基线窗口起（YYYY-MM-DD，含）。
	BaselineStart string
	// BaselineEnd 基线窗口止（YYYY-MM-DD，含）。
	BaselineEnd string
}

// Verdict 一条判定结论及其依据与证据。
type Verdict struct {
	DeviceCode string // 厂商侧设备编号
	AssetNo    string // 权威实体键（歧义未裁决时为空 —— 还没并入任何设备）
	DeptCode   string // 科室
	Metric     string // 指标名
	Verdict    string // idle / not_idle / insufficient_data / ambiguous
	Reason     string // 结论说明（数据不全或歧义时是具体原因）
	// BasisRule 命中的规则 id。
	BasisRule string
	// BasisExpr 判定表达式原文。
	BasisExpr string
	// Basis 命中条款：文件 + 文号 + 条款 + 原文摘录 + 判定算子。
	Basis BasisClause
	// BasisThreshold 阈值比例。
	BasisThreshold float64
	// BaselineAlgo 基线算法。
	BaselineAlgo string
	// BaselineVersion 基线口径版本号。
	BaselineVersion string
	// BaselineValue 基线日均。
	BaselineValue float64
	// RecentAvg 近期日均。
	RecentAvg float64
	// Window 判定窗口（近期 + 基线）。
	Window Window
	// Evidence 证据链：按时间序排列，每条指回原始流水行。
	Evidence []EvidenceItem
	// EvidenceRowRefs 证据行引用（文件名:行号），界面与导出点回原始行用。
	EvidenceRowRefs []string
	// EvidenceTruncated 证据行超出上限的条数（还有多少行没列出来）。
	EvidenceTruncated int
	// EvidenceDeduped 因同一事实重复投递而被合并掉的条数。
	//
	// 单独报出来：看着凭空少了几行会让人不放心 —— 说清「合并了 N 条重复
	// 投递的同一事实」，复核的人才知道数据没丢。
	EvidenceDeduped int
	// Confidence 数据完备度置信度：近期窗口里有流水的天数占比（0–1）。
	//
	// **不是模型置信度** —— 本产品不引入模型（ai_role=none），这个数只是
	// 「这一期的数据够不够」的量化说明：0.83 表示窗口里 83% 的日子有流水。
	// 采集缺口期它会明显偏低，设备科一眼看得出结论该不该当回事。
	Confidence float64
	// RuleSetID 产出这条判定的规则集 id（空 = 窄口径直算）。
	RuleSetID string
	// RuleSetVersion 产出这条判定的规则集版本号。
	RuleSetVersion string
	// Completeness 数据完备度结论（complete / incomplete）。
	//
	// 这一列回答的是「这一期的结论该不该当回事」：不完备的设备这一期
	// 判不出闲置结论（insufficient_data），不是「这台设备有问题」。
	Completeness string
	// IncompleteCode 不完备原因码（完备时为空）。
	//
	// 机器可读，给导出与界面分组用；人看的是 IncompleteLabel。
	IncompleteCode string
	// IncompleteLabel 不完备原因标签（完备时为空）：采集缺口 / 脏行超阈 /
	// 绑定歧义未决 / 基线无有效使用量。
	IncompleteLabel string
	// IncompleteCategory 不完备原因归口（四类之一，界面按它分组）。
	IncompleteCategory string
	// CompletenessVersion 判这条结论时用的完备度口径版本。
	//
	// 口径改了历史结论就要重跑 —— 没有版本号就说不清「上个月那台为什么
	// 判数据不全」。
	CompletenessVersion string
	// GapSummary 采集缺口摘要（没有缺口时为空）。
	GapSummary string
	// CollectionGaps 这一期窗口内的采集断档（跨来源合并的设备级口径）。
	//
	// 结构化给出「哪一段没采到」：起止日期与天数。界面上的「采集中断」视图
	// 直接用这份数据，不再自己算一遍断档 —— 断档的口径只有一份。
	CollectionGaps []Gap
	// CollectionStopped 采集是否已停摆（尾部连续无流水达到 TailGapLimitDays）。
	//
	// 停摆 = 采集侧停了，不是设备闲了。所以这一台在判定里必然是
	// insufficient_data：界面上标着「采集中断」的行，判定里给的一定是
	// 「数据不全」，不会给出闲置结论。
	CollectionStopped bool
	// CollectionStoppedSince 停摆起点（首个没有流水的自然日，YYYY-MM-DD）。
	CollectionStoppedSince string
	// CollectionStoppedDays 已停摆天数（贴着评估时点的那一段）。
	CollectionStoppedDays int
}

// EvalTimeOf 取这批事实行的评估时点：各行时间的最大值。
//
// 排除态过滤（R6）与判定要用**同一个**评估时点 —— 两边时点不一致时，
// 「新装观察期未满」与「近期窗口」会对不上同一段数据，结论没法互相印证。
func EvalTimeOf(facts []ingest.FactRow) time.Time {
	var latest time.Time
	for _, f := range facts {
		if f.TS.After(latest) {
			latest = f.TS
		}
	}
	return latest
}

// Evaluate 按窄口径逐设备判定。
//
// 窗口按自然日对齐：近期窗口取评估日往前 N 天（含当天），
// 基线窗口取紧邻的上一段等长区间（自身同期基线）。
func Evaluate(facts []ingest.FactRow, opts Options) []Verdict {
	if opts.WindowDays <= 0 {
		opts.WindowDays = 30
	}
	if opts.MaxEvidence <= 0 {
		opts.MaxEvidence = DefaultMaxEvidence
	}
	evalTime := opts.EvalTime
	if evalTime.IsZero() {
		evalTime = EvalTimeOf(facts)
	}
	evalDay := dayOf(evalTime)
	win := windowOf(evalDay, opts.WindowDays)
	recentStart, err := parseDay(win.Start)
	if err != nil {
		return nil
	}
	baselineStart, err := parseDay(win.BaselineStart)
	if err != nil {
		return nil
	}
	baselineEnd, err := parseDay(win.BaselineEnd)
	if err != nil {
		return nil
	}

	// 完备度口径：给了口径就以口径为准（规则集里写了什么就算什么）；
	// 没给就退回默认口径，最低覆盖天数沿用老参数 —— 老调用方不用改。
	policy := opts.Completeness
	if strings.TrimSpace(policy.Version) == "" {
		policy = DefaultCompletenessPolicy()
		if opts.MinCoverageDays > 0 {
			policy.MinCoverageDays = opts.MinCoverageDays
		}
	}

	type bucket struct {
		recent   []ingest.FactRow
		baseline []ingest.FactRow
	}
	groups := map[string]*bucket{}
	for _, f := range facts {
		if f.Metric != "usage_count" {
			continue
		}
		g := groups[f.EntityKey]
		if g == nil {
			g = &bucket{}
			groups[f.EntityKey] = g
		}
		d := dayOf(f.TS)
		if !d.Before(recentStart) && !d.After(evalDay) {
			g.recent = append(g.recent, f)
		} else if !d.Before(baselineStart) && !d.After(baselineEnd) {
			g.baseline = append(g.baseline, f)
		}
	}

	out := make([]Verdict, 0, len(groups))
	for asset, g := range groups {
		v := Verdict{
			AssetNo:         asset,
			Metric:          "usage_count",
			BasisRule:       BasisRuleNarrow,
			BasisThreshold:  opts.Threshold,
			BaselineAlgo:    BaselineSelfPrevWindow,
			Window:          win,
			DeptCode:        opts.DeptByAsset[asset],
			RuleSetID:       opts.RuleSetID,
			RuleSetVersion:  opts.RuleSetVersion,
			BaselineVersion: opts.BaselineVersion,
			BasisExpr:       opts.BasisExpr,
		}
		if opts.RuleID != "" {
			v.BasisRule = opts.RuleID
		}
		if v.BasisExpr == "" {
			v.BasisExpr = NarrowExpr(opts.WindowDays, opts.Threshold)
		}
		v.Basis = ClauseForRule(v.BasisRule, opts.BasisClauseID)
		if len(g.recent) == 0 && len(g.baseline) == 0 {
			continue
		}
		recentSum, baselineSum := 0.0, 0.0
		for _, f := range g.recent {
			recentSum += f.Value
		}
		for _, f := range g.baseline {
			baselineSum += f.Value
		}
		v.RecentAvg = recentSum / float64(opts.WindowDays)
		v.BaselineValue = baselineSum / float64(opts.WindowDays)
		covered := distinctDays(g.recent)
		v.Confidence = float64(covered) / float64(opts.WindowDays)

		// 数据完备度判定（R7）：数据不全时不出闲置结论。
		//
		// 这一段放在算结论**之前**：先判「这一期的数据够不够」，再判
		// 「这台设备闲不闲」。反过来写就会把「厂商日志没上来」当成
		// 「这台机器真没人用」—— 那是这套系统最不能犯的错。
		comp := AssessCompleteness(CompletenessInput{
			AssetNo:   asset,
			Recent:    g.recent,
			Baseline:  g.baseline,
			Window:    win,
			Sources:   opts.SourceQuality,
			Ambiguity: opts.AmbiguityHits[asset],
			Policy:    policy,
		})
		v.Completeness = CompletenessComplete
		v.CompletenessVersion = comp.PolicyVersion
		if len(comp.Gaps) > 0 {
			v.GapSummary = gapsSummary(comp.Gaps)
		}
		// 采集断档（设备级合并口径）原样带给界面：界面上「采集中断」那一屏
		// 显示的起止与天数就是这一份，不另算一遍。
		v.CollectionGaps = combinedGaps(comp.Gaps)
		v.CollectionStopped = comp.CollectionStopped
		v.CollectionStoppedDays = comp.TrailingGapDays
		if comp.CollectionStopped {
			v.CollectionStoppedSince = dayAfter(comp.LastDataDay)
		}
		if !comp.Complete {
			v.Verdict = VerdictInsufficientData
			v.Completeness = CompletenessIncomplete
			v.Reason = comp.ReasonText()
			v.BasisRule = "R7"
			v.Basis = ClauseForRule("R7", "")
			if r, ok := comp.Primary(); ok {
				v.IncompleteCode = r.Code
				v.IncompleteLabel = r.Label
				v.IncompleteCategory = r.Category
			}
			applyEvidence(&v, BuildEvidence(g.recent, g.baseline, opts.MaxEvidence))
			out = append(out, v)
			continue
		}
		if v.RecentAvg < v.BaselineValue*opts.Threshold {
			v.Verdict = VerdictIdle
		} else {
			v.Verdict = VerdictNotIdle
		}
		applyEvidence(&v, BuildEvidence(g.recent, g.baseline, opts.MaxEvidence))
		out = append(out, v)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].AssetNo < out[j].AssetNo })
	for i := range out {
		out[i].DeviceCode = primaryDeviceCode(out[i].AssetNo, opts.DeviceCodes)
	}
	return out
}

// AmbiguousVerdict 为「实体绑定歧义、待人工裁决」的设备出一条判定。
//
// 这条判定**不下结论**：厂商流水绑不上台账（命中多台候选），裁决之前这批
// 行不并入任何设备，也就没有「这台用没在用」这回事。之所以仍出一条判定，
// 是让设备科在**同一张清单**上看到「这台还等着裁决」—— 混在待绑定区里
// 容易被忘掉，等到月底才发现时，闲置结论的覆盖面已经缺了一块。
//
// 结论固定为 ambiguous：它既不是闲置，也不是没闲置，是「还判不了」。
func AmbiguousVerdict(vendorCode string, candidates []string, refs []ingest.RowRef, opts Options) Verdict {
	if opts.WindowDays <= 0 {
		opts.WindowDays = 30
	}
	if opts.MaxEvidence <= 0 {
		opts.MaxEvidence = DefaultMaxEvidence
	}
	evalTime := opts.EvalTime
	if evalTime.IsZero() {
		evalTime = time.Now().UTC()
	}
	win := windowOf(dayOf(evalTime), opts.WindowDays)

	v := Verdict{
		DeviceCode:      vendorCode,
		Metric:          "usage_count",
		Verdict:         VerdictAmbiguous,
		Reason:          "绑定歧义：命中 " + strconv.Itoa(len(candidates)) + " 台候选（" + strings.Join(candidates, " / ") + "），裁决前不并入任何设备",
		BasisRule:       "R3",
		BasisExpr:       NarrowExpr(opts.WindowDays, opts.Threshold),
		Basis:           ClauseForRule("R3", ""),
		BasisThreshold:  opts.Threshold,
		BaselineAlgo:    BaselineSelfPrevWindow,
		BaselineVersion: opts.BaselineVersion,
		Window:          win,
		RuleSetID:       opts.RuleSetID,
		RuleSetVersion:  opts.RuleSetVersion,
	}
	items := EvidenceFromRowRefs(refs, WindowPending)
	if len(items) > opts.MaxEvidence {
		v.EvidenceTruncated = len(items) - opts.MaxEvidence
		items = items[:opts.MaxEvidence]
	}
	v.Evidence = items
	v.EvidenceRowRefs = refsOf(items)
	return v
}

// applyEvidence 把证据链接到判定上。
//
// 证据链的三个数（列出的行数、截断的行数、合并掉的重复行数）一起落 ——
// 只列行数不说截断了多少，看的人会以为就这么多。
func applyEvidence(v *Verdict, chain EvidenceChain) {
	v.Evidence = chain.Items
	v.EvidenceRowRefs = chain.Refs()
	v.EvidenceTruncated = chain.Truncated
	v.EvidenceDeduped = chain.Deduped
}

// refsOf 把证据项渲染成 "文件名:行号" 列表。
func refsOf(items []EvidenceItem) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Ref())
	}
	return out
}

// NarrowExpr 窄口径直算的表达式原文。
//
// 与 config/rules/idle-utilization.yaml 里的写法对齐（同一套口径、同一份
// 阈值），评审材料上两处写着同一个表达式，才不会让人以为是两套算法。
func NarrowExpr(windowDays int, threshold float64) string {
	return fmt.Sprintf("avg_over_time(usage_count[%dd]) < baseline_self(usage_count[%dd]) * %s",
		windowDays, windowDays, formatFloat(threshold))
}

// windowOf 算近期窗口与基线窗口（自然日对齐，等长、紧邻）。
func windowOf(evalDay time.Time, days int) Window {
	if days <= 0 {
		days = 30
	}
	recentStart := evalDay.AddDate(0, 0, -(days - 1))
	baselineEnd := evalDay.AddDate(0, 0, -days)
	baselineStart := baselineEnd.AddDate(0, 0, -(days - 1))
	return Window{
		Start:         recentStart.Format("2006-01-02"),
		End:           evalDay.Format("2006-01-02"),
		Days:          days,
		BaselineStart: baselineStart.Format("2006-01-02"),
		BaselineEnd:   baselineEnd.Format("2006-01-02"),
	}
}

// parseDay 解析 YYYY-MM-DD。
func parseDay(s string) (time.Time, error) {
	return time.Parse("2006-01-02", s)
}

// primaryDeviceCode 取该台账设备出现次数最多的厂商侧编号。
func primaryDeviceCode(asset string, codes map[string][]string) string {
	list := codes[asset]
	if len(list) == 0 {
		return asset
	}
	sorted := append([]string(nil), list...)
	sort.Strings(sorted)
	return sorted[0]
}

// distinctDays 统计事实行覆盖的自然日数。
func distinctDays(facts []ingest.FactRow) int {
	seen := map[string]bool{}
	for _, f := range facts {
		seen[dayOf(f.TS).Format("2006-01-02")] = true
	}
	return len(seen)
}

// dayOf 取 UTC 自然日。
func dayOf(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

// trailingGapDays 尾部中断天数：lastDataDay 之后到 windowEnd 连续没有流水的天数。
//
// lastDataDay 为空（近期窗口一条流水都没有）时给 0 —— 那种情况由「无流水」
// 那条规则管，不重复计一次尾部中断。
func trailingGapDays(lastDataDay, windowEnd string) int {
	if lastDataDay == "" || windowEnd == "" {
		return 0
	}
	last, err := parseDay(lastDataDay)
	if err != nil {
		return 0
	}
	end, err := parseDay(windowEnd)
	if err != nil {
		return 0
	}
	if !end.After(last) {
		return 0
	}
	return int(end.Sub(last).Hours() / 24)
}

// combinedGaps 取跨来源合计口径的断档（设备级）。
//
// 按来源列的断档是「这一家厂商的文件里缺了哪几天」，设备科要问的是
// 「这台设备整体缺了哪几天」—— 后者才是断档。
func combinedGaps(gaps []Gap) []Gap {
	out := make([]Gap, 0, len(gaps))
	for _, g := range gaps {
		if g.Source == GapSourceCombined {
			out = append(out, g)
		}
	}
	return out
}

// dayAfter 给日期加一天（停摆起点 = 最后一条流水的次日）。
func dayAfter(day string) string {
	t, err := parseDay(day)
	if err != nil {
		return ""
	}
	return t.AddDate(0, 0, 1).Format("2006-01-02")
}

// CSVHeader 判定清单的表头（顺序固定，便于逐月对比）。
//
// 末尾两列是**规则集版本**：每条判定都要能回答「它是哪一版口径算出来的」。
// 历史结论按版本回放靠的就是这两列。
//
// 中间几组是**依据**（basis_*）与**证据**（evidence_*）：结论说「闲置」，
// 依据说「按哪条条款、哪个表达式、什么阈值、跟哪一段比算出来的」，
// 证据说「拿哪几行原始流水算的」。三组缺一列，结论就发不出去。
var CSVHeader = []string{
	"device_code", "asset_no", "dept_code", "metric", "verdict", "reason",
	"basis_rule", "basis_expr",
	"basis_clause_id", "basis_source", "basis_citation", "basis_excerpt", "basis_operator",
	"basis_threshold", "baseline_algorithm", "baseline_version", "baseline_value",
	"recent_avg",
	"window_start", "window_end", "window_days",
	"baseline_window_start", "baseline_window_end",
	"evidence_row_refs", "evidence_truncated", "confidence",
	"rule_set_id", "rule_set_version",
	"completeness", "incomplete_code", "incomplete_label", "incomplete_category",
	"completeness_version", "gap_summary",
}

// WriteCSV 把判定写成 CSV：每行带证据行引用，可逐条点回原始流水。
func WriteCSV(path string, vs []Verdict) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	if err := w.Write(CSVHeader); err != nil {
		return err
	}
	for _, v := range vs {
		rec := []string{
			v.DeviceCode, v.AssetNo, v.DeptCode, v.Metric, v.Verdict, v.Reason,
			v.BasisRule, v.BasisExpr,
			v.Basis.ID, v.Basis.Source, v.Basis.Citation, v.Basis.Excerpt, v.Basis.Operator,
			formatFloat(v.BasisThreshold), v.BaselineAlgo, v.BaselineVersion,
			formatFloat(v.BaselineValue), formatFloat(v.RecentAvg),
			v.Window.Start, v.Window.End, strconv.Itoa(v.Window.Days),
			v.Window.BaselineStart, v.Window.BaselineEnd,
			strings.Join(v.EvidenceRowRefs, " "), strconv.Itoa(v.EvidenceTruncated),
			formatFloat(v.Confidence),
			v.RuleSetID, v.RuleSetVersion,
			v.Completeness, v.IncompleteCode, v.IncompleteLabel, v.IncompleteCategory,
			v.CompletenessVersion, v.GapSummary,
		}
		if err := w.Write(rec); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

// formatFloat 固定小数位，保证同一份输入两次导出逐字节一致。
func formatFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', 4, 64)
}
