package verdict

// 数据完备度判定（R7）：数据不全时不出闲置结论。
//
// 这是本产品里最该克制的一层。错判的代价不对称：
//
//	漏判（真闲置没报出来）  → 这一期少报一台，月底人工补看还能追回来；
//	误判（数据没采到却报闲置）→ 临床科室收到一条「你的设备没人用」，设备科
//	                            还得解释、还得撤单、还得解释为什么系统会错。
//
// 所以宁可这一期不下结论，也不给一条错结论。
//
// 四类不完备情形（与设备科认下的金标准口径一致）：
//
//	采集缺口 —— 窗口内没采到足够的天数，或中间断了一长段；
//	脏行超阈 —— 采到了，但坏行占比过高，剩下的数字不可信；
//	歧义未决 —— 这批流水可能落在别的设备上，结论会挂错设备；
//	样本不足 —— 没有可比的同期基线（基线窗口无流水 / 合计为 0）。
//
// 另有第五类「编码异常」：文件按 UTF-8 与 GB18030 都解不出来 —— 数据根本没
// 读进来，比脏行更早一步。它与脏行超阈同时成立时，主因记编码异常
// （设备科主管在金标准用例 G074 上裁定的口径）。
//
// 三条纪律：
//
//  1. **不完备不是结论，是不下结论**。insufficient_data 的含义是「这一期
//     判不了」，不是「这台设备有问题」。
//  2. **原因要具体到能派活**。「数据不全」四个字没法派活；「近 14 天仅 5 天
//     有流水，低于最低覆盖 12 天」能直接指向补采集。
//  3. **口径可配置且版本化**。阈值是设备科的口径（改一次就要重跑一遍历史
//     结论），所以口径带版本号，变更要走规则集的离线用例集闸门
//     （internal/rules/ruleset 的热更新闸门）。

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"device-utilization-review/internal/ingest"
)

// 完备度原因码（机器可读，写进判定清单的列）。
//
// 码与标签分开放：码给程序与导出用，标签给临床科室与设备科看。
const (
	// ReasonEncodingError 编码异常：整段数据没读进来。
	ReasonEncodingError = "encoding_error"
	// ReasonCollectionGap 采集缺口：窗口内没采到足够的天数。
	ReasonCollectionGap = "collection_gap"
	// ReasonAmbiguityPending 歧义未决：这批流水可能落在别的设备上。
	ReasonAmbiguityPending = "ambiguity_pending"
	// ReasonDirtyRatio 脏行超阈：采到了，但坏行占比过高。
	ReasonDirtyRatio = "dirty_ratio"
	// ReasonNoBaseline 样本不足：没有可比的同期基线。
	ReasonNoBaseline = "no_baseline"
)

// 完备度原因标签（人看的那一截，写在清单的 reason 列里）。
const (
	// LabelEncodingError 编码异常。
	LabelEncodingError = "编码异常"
	// LabelCollectionGap 采集缺口。
	LabelCollectionGap = "采集缺口"
	// LabelAmbiguityPending 绑定歧义未决。
	LabelAmbiguityPending = "绑定歧义未决"
	// LabelDirtyRatio 脏行超阈。
	LabelDirtyRatio = "脏行超阈"
	// LabelNoBaseline 基线无有效使用量。
	LabelNoBaseline = "基线无有效使用量"
)

// 完备度原因归口（四类，界面按这个分组显示）。
//
// 归口与原因码不是一回事：编码异常与脏行超阈归「脏行超阈」一类（都是数据
// 本身不可信），基线无有效使用量归「样本不足」（参照系的问题）。
const (
	// CategoryGap 采集缺口。
	CategoryGap = "采集缺口"
	// CategoryDirty 脏行超阈（含编码异常）。
	CategoryDirty = "脏行超阈"
	// CategoryAmbiguity 歧义未决。
	CategoryAmbiguity = "歧义未决"
	// CategorySample 样本不足。
	CategorySample = "样本不足"
)

// DefaultCompletenessVersion 默认完备度口径版本号。
//
// 版本号不是装饰：口径改了（阈值、覆盖天数、脏行上限）历史结论就得重跑，
// 没有版本号就说不清「上个月那台为什么判数据不全」。
const DefaultCompletenessVersion = "cp-default-2026-01-15"

// TailGapLimitDays 尾部中断上限：评估时点前连续多少天没有任何新流水，
// 就判「采集已停摆」，这一期不出闲置结论。
//
// 为什么这条不写成口径阈值（不像最低覆盖天数那样进规则集）：
//
//  1. 它是**产品级安全底线**，不是设备科可选的口径。「厂商日志停了两天」
//     与「这台机器闲了」必须分开 —— 分不开就是这套系统最不能犯的错。
//     把它做成可调项，迟早有人为了多出几条结论把它调成 0。
//  2. 界面上的「采集中断」徽标用的是同一个数（internal/web 引用本常量），
//     两边同源才谈得上「界面上说中断的，判定里一定是数据不全」。
//
// 3 天是拍出来的经验值：厂商流水按天投喂，停了 3 天基本就是采集侧出问题了。
// 真要改，就改这一个常量 —— 判定层与界面层一起跟着变。
const TailGapLimitDays = 3

// CompletenessPolicy 完备度口径（可配置 + 版本化）。
//
// 阈值全部是**设备科的口径**，产品不替科室挑默认值之外的东西：默认值只在
// 规则集没写完备度段时兜底，一旦规则集写了，就以规则集为准。
//
// JSON 键名与规则集 YAML 段的键名**逐字一致**（version / min_coverage_days
// / …）：归档文件、接口返回、规则集文件三处对同一项阈值叫同一个名字，
// 三个月后翻档案不用猜哪个键是什么。
type CompletenessPolicy struct {
	// Version 口径版本号（如 cp-2026-01-15）。改了任何一项阈值就要换号。
	Version string `json:"version"`
	// MinCoverageDays 近期窗口内至少要有多少天的流水，低于此判采集缺口。
	MinCoverageDays int `json:"min_coverage_days"`
	// MinBaselineDays 基线窗口内至少要有多少天的流水，低于此判样本不足。
	// 0 = 不设下限。
	MinBaselineDays int `json:"min_baseline_days"`
	// MaxGapDays 近期窗口内允许的最长连续采集缺口天数，超过判采集缺口。
	// 0 = 不限制（只看覆盖天数够不够）。
	MaxGapDays int `json:"max_gap_days"`
	// DirtyRatioThreshold 单个来源的坏行占比上限，超过判脏行超阈。
	// 取值 (0, 1]。
	DirtyRatioThreshold float64 `json:"dirty_ratio_threshold"`
	// RequireAdjudicated 歧义未决是否判数据不全。
	//
	// 默认开启：候选设备里还挂着一个没裁决的歧义时，这台设备这一期的
	// 使用量就说不准 —— 那批流水可能本来就是它的。
	RequireAdjudicated bool `json:"require_adjudicated"`
}

// DefaultCompletenessPolicy 返回默认完备度口径。
//
// 默认值与竖切阶段的直算口径一致（近期窗口 30 天、最少 25 天有效流水）——
// 接上完备度判定后必须复现同样的结论，这条是回归基准。
func DefaultCompletenessPolicy() CompletenessPolicy {
	return CompletenessPolicy{
		Version:             DefaultCompletenessVersion,
		MinCoverageDays:     25,
		MinBaselineDays:     0,
		MaxGapDays:          0,
		DirtyRatioThreshold: 0.25,
		RequireAdjudicated:  true,
	}
}

// Validate 校验完备度口径的取值。
//
// 口径写坏时给一句能照着改的话，不给默认值 —— 静默补默认值会让口径
// 「看着配了，其实没生效」，这比报错难查得多。
func (p CompletenessPolicy) Validate() error {
	if strings.TrimSpace(p.Version) == "" {
		return fmt.Errorf("完备度口径版本号不能为空：口径要落到具体版本上")
	}
	if p.MinCoverageDays < 0 {
		return fmt.Errorf("最低覆盖天数不能是负数（当前 %d）", p.MinCoverageDays)
	}
	if p.MinBaselineDays < 0 {
		return fmt.Errorf("基线最少有效天数不能是负数（当前 %d）", p.MinBaselineDays)
	}
	if p.MaxGapDays < 0 {
		return fmt.Errorf("最长连续缺口上限不能是负数（当前 %d）", p.MaxGapDays)
	}
	if p.DirtyRatioThreshold <= 0 || p.DirtyRatioThreshold > 1 {
		return fmt.Errorf("坏行占比上限须在 (0, 1] 之间（当前 %g）", p.DirtyRatioThreshold)
	}
	return nil
}

// Equal 比两个口径是否完全一致。
//
// 热更新闸门用它判断「口径变了没换版本号」：换了阈值却沿用旧版本号，
// 历史结论就再也说不清是哪一版口径算的。
func (p CompletenessPolicy) Equal(other CompletenessPolicy) bool {
	return p.Version == other.Version &&
		p.MinCoverageDays == other.MinCoverageDays &&
		p.MinBaselineDays == other.MinBaselineDays &&
		p.MaxGapDays == other.MaxGapDays &&
		p.DirtyRatioThreshold == other.DirtyRatioThreshold &&
		p.RequireAdjudicated == other.RequireAdjudicated
}

// Describe 把口径渲染成一行人话（清单与体检表里用）。
func (p CompletenessPolicy) Describe() string {
	parts := []string{"版本 " + p.Version}
	if p.MinCoverageDays > 0 {
		parts = append(parts, fmt.Sprintf("最低覆盖 %d 天", p.MinCoverageDays))
	}
	if p.MinBaselineDays > 0 {
		parts = append(parts, fmt.Sprintf("基线最少 %d 天", p.MinBaselineDays))
	}
	if p.MaxGapDays > 0 {
		parts = append(parts, fmt.Sprintf("最长缺口 %d 天", p.MaxGapDays))
	}
	parts = append(parts, fmt.Sprintf("坏行占比上限 %.2f%%", p.DirtyRatioThreshold*100))
	if p.RequireAdjudicated {
		parts = append(parts, "歧义未决判数据不全")
	} else {
		parts = append(parts, "歧义未决不阻断判定")
	}
	return strings.Join(parts, "｜")
}

// SourceQuality 一个来源的数据质量（接入层给的）。
//
// 脏行占比按**来源**统计，不按设备分摊：脏行往往连设备编号都认不出
// （时间坏掉、数量不是数字），按设备分摊是假精确。设备科问「这台机器
// 为什么判数据不全」，答案要落到「哪个厂商的这份文件坏了」这一级。
type SourceQuality struct {
	// Source 来源标识（投递文件名或接口标识）。
	Source string
	// TotalRows 读到的总行数（含脏行）。
	TotalRows int
	// DirtyRows 脏行数：结构坏掉或关键取值坏掉，已跳过。
	DirtyRows int
	// UndecodableRows 两种编码都解不出来的行数（脏行的子集）。
	UndecodableRows int
}

// DirtyRatio 坏行占比；没有读到行时按 0 计。
func (q SourceQuality) DirtyRatio() float64 {
	if q.TotalRows <= 0 {
		return 0
	}
	return float64(q.DirtyRows) / float64(q.TotalRows)
}

// AmbiguityHit 一条与某台设备相关的未裁决歧义。
//
// 厂商编号命中多台台账设备时，这批流水在裁决前不并入任何设备 —— 但
// 候选设备因此「说不准」：那批流水可能本来就是它的。候选设备这一期
// 因此判数据不全，而不是照别的设备的流水算一个结论出来。
type AmbiguityHit struct {
	// VendorCode 厂商侧设备编号。
	VendorCode string
	// Candidates 候选台账资产编号。
	Candidates []string
}

// Gap 一个采集缺口区间（窗口内连续无流水的日子）。
type Gap struct {
	// Source 来源标识；跨来源合并的缺口记 "<合计>"。
	Source string
	// Start 缺口起（YYYY-MM-DD，含）。
	Start string
	// End 缺口止（YYYY-MM-DD，含）。
	End string
	// Days 连续缺口天数。
	Days int
}

// String 渲染成 "2025-05-24~2025-06-01（9 天）"。
func (g Gap) String() string {
	return fmt.Sprintf("%s~%s（%d 天）", g.Start, g.End, g.Days)
}

// IncompleteReason 一条不完备原因。
type IncompleteReason struct {
	// Code 原因码（机器可读）。
	Code string
	// Label 标签（人看的那一截）。
	Label string
	// Category 归口（四类之一，界面按它分组）。
	Category string
	// Detail 细节（人话，能直接指向下一步动作）。
	Detail string
}

// String 渲染成 "标签：细节"。
func (r IncompleteReason) String() string {
	if r.Detail == "" {
		return r.Label
	}
	return r.Label + "：" + r.Detail
}

// Completeness 一台设备这一期的数据完备度结论。
type Completeness struct {
	// Complete 数据是否完备（true = 这一期可以下结论）。
	Complete bool
	// Reasons 触发的不完备原因，按主因优先排序（第一条是主因）。
	Reasons []IncompleteReason
	// Notes 未触发阈值但值得记一笔的观察（如脏行没超阈）。
	Notes []string
	// PolicyVersion 判这条结论时用的口径版本。
	PolicyVersion string
	// CoveredDays 近期窗口内有流水的天数。
	CoveredDays int
	// BaselineDays 基线窗口内有流水的天数。
	BaselineDays int
	// WindowDays 近期窗口的自然天数。
	WindowDays int
	// DirtyRows 参与统计的坏行数。
	DirtyRows int
	// TotalRows 参与统计的总行数。
	TotalRows int
	// DirtyRatio 坏行占比。
	DirtyRatio float64
	// UndecodableRows 两种编码都解不出来的行数。
	UndecodableRows int
	// Gaps 采集缺口区间（按来源列出；跨来源合并的记在 Source="<合计>"）。
	Gaps []Gap
	// LongestGap 最长连续缺口天数。
	LongestGap int
	// TrailingGapDays 尾部中断天数：评估时点往前连续没有任何新流水的天数。
	//
	// 与 LongestGap 的区别：LongestGap 是窗口里**最长**的一段断档（可能在
	// 中间，早就补上了）；TrailingGapDays 是**贴着评估时点**的那一段 ——
	// 「该动没动」说的就是它。
	TrailingGapDays int
	// CollectionStopped 采集是否已停摆（尾部中断达到 TailGapLimitDays）。
	CollectionStopped bool
	// LastDataDay 最近一条流水的日期（YYYY-MM-DD）；没有则为空。
	LastDataDay string
}

// Primary 取主因（第一条原因）；数据完备时返回 false。
func (c Completeness) Primary() (IncompleteReason, bool) {
	if len(c.Reasons) == 0 {
		return IncompleteReason{}, false
	}
	return c.Reasons[0], true
}

// ReasonText 渲染这一期的完备度说明（写进判定的 reason 列）。
//
// 主因在前，其余触发原因与观察跟在后面 —— 一句话说完「为什么这一期判不了
// 以及还差什么」，设备科不用翻日志。
func (c Completeness) ReasonText() string {
	parts := make([]string, 0, len(c.Reasons)+len(c.Notes))
	for _, r := range c.Reasons {
		parts = append(parts, r.String())
	}
	parts = append(parts, c.Notes...)
	return strings.Join(parts, "；")
}

// CompletenessInput 完备度判定的输入。
type CompletenessInput struct {
	// AssetNo 权威实体键。
	AssetNo string
	// Recent 近期窗口的事实行。
	Recent []ingest.FactRow
	// Baseline 基线窗口的事实行。
	Baseline []ingest.FactRow
	// Window 判定窗口（近期 + 基线）。
	Window Window
	// Sources 喂给这台设备的来源质量。
	Sources []SourceQuality
	// Ambiguity 与这台设备相关的未裁决歧义。
	Ambiguity []AmbiguityHit
	// Policy 完备度口径。
	Policy CompletenessPolicy
}

// AssessCompleteness 判一台设备这一期的数据完备度。
//
// 判完给出：能不能下结论（Complete）、不能下的话是什么原因（Reasons）、
// 以及支撑这些判断的数（覆盖天数、缺口、坏行占比）。
//
// 判定顺序（主因优先级）——先说最致命的：
//
//	编码异常 → 采集缺口 → 歧义未决 → 脏行超阈 → 样本不足
//
// 编码异常排第一是因为它意味着数据根本没读进来（后面几条都建立在「读到
// 了」的前提上）；歧义未决排第三是因为它不影响别的设备的结论，只影响
// 这台设备「说不准」。
func AssessCompleteness(in CompletenessInput) Completeness {
	policy := in.Policy
	if strings.TrimSpace(policy.Version) == "" {
		policy = DefaultCompletenessPolicy()
	}
	days := in.Window.Days
	if days <= 0 {
		days = 30
	}

	out := Completeness{
		Complete:      true,
		PolicyVersion: policy.Version,
		WindowDays:    days,
	}

	covered := distinctDays(in.Recent)
	out.CoveredDays = covered
	out.BaselineDays = distinctDays(in.Baseline)

	// 坏行统计：按来源合并（这台设备可能同时吃两个来源的流水）。
	for _, q := range in.Sources {
		out.DirtyRows += q.DirtyRows
		out.TotalRows += q.TotalRows
		out.UndecodableRows += q.UndecodableRows
	}
	if out.TotalRows > 0 {
		out.DirtyRatio = float64(out.DirtyRows) / float64(out.TotalRows)
	}

	// 缺口：按来源比对时间连续性，找出中断区间。
	out.Gaps = DetectGaps(in.Recent, in.Window, policy.MaxGapDays)
	for _, g := range out.Gaps {
		if g.Days > out.LongestGap {
			out.LongestGap = g.Days
		}
	}
	if len(in.Recent) > 0 {
		out.LastDataDay = dayOf(maxTS(in.Recent)).Format("2006-01-02")
	}
	// 尾部中断：评估时点往前连续多少天没有任何新流水。
	out.TrailingGapDays = trailingGapDays(out.LastDataDay, in.Window.End)
	out.CollectionStopped = out.TrailingGapDays >= TailGapLimitDays

	// —— 触发条件（按主因优先级排列）——

	// 1) 编码异常：两种编码都解不出来的行 —— 数据没读进来。
	if out.UndecodableRows > 0 {
		out.Reasons = append(out.Reasons, IncompleteReason{
			Code:     ReasonEncodingError,
			Label:    LabelEncodingError,
			Category: CategoryDirty,
			Detail:   encodingDetail(out, policy),
		})
	}

	// 2) 采集缺口：覆盖天数不够，或中间断了太长一截。
	minCoverage := policy.MinCoverageDays
	if minCoverage > days {
		// 口径写的最低覆盖天数比窗口还长：这版口径配错了，按窗口封顶，
		// 不让一台设备因为配置笔误整期判不出结论。
		minCoverage = days
	}
	switch {
	case covered == 0:
		out.Reasons = append(out.Reasons, IncompleteReason{
			Code:     ReasonCollectionGap,
			Label:    LabelCollectionGap,
			Category: CategoryGap,
			Detail:   fmt.Sprintf("近 %d 天无流水", days),
		})
	case minCoverage > 0 && covered < minCoverage:
		out.Reasons = append(out.Reasons, IncompleteReason{
			Code:     ReasonCollectionGap,
			Label:    LabelCollectionGap,
			Category: CategoryGap,
			Detail: fmt.Sprintf("近 %d 天仅 %d 天有流水，低于最低覆盖 %d 天",
				days, covered, minCoverage),
		})
	case policy.MaxGapDays > 0 && out.LongestGap > policy.MaxGapDays:
		out.Reasons = append(out.Reasons, IncompleteReason{
			Code:     ReasonCollectionGap,
			Label:    LabelCollectionGap,
			Category: CategoryGap,
			Detail: fmt.Sprintf("近 %d 天内最长连续缺口 %d 天，超过上限 %d 天",
				days, out.LongestGap, policy.MaxGapDays),
		})
	case out.CollectionStopped:
		// 尾部中断：贴着评估时点的那一段没有数据 —— 采集侧停了，不是设备闲了。
		//
		// 这一条排在覆盖天数之后：覆盖天数不够时已经判了缺口，原因写得更全
		// （既说了缺多少天，也说了从哪天停的）；覆盖够但尾部停了，才轮到这条。
		out.Reasons = append(out.Reasons, IncompleteReason{
			Code:     ReasonCollectionGap,
			Label:    LabelCollectionGap,
			Category: CategoryGap,
			Detail: fmt.Sprintf("最近一次流水 %s，此后 %d 天没有新数据进来（尾部中断上限 %d 天）",
				out.LastDataDay, out.TrailingGapDays, TailGapLimitDays),
		})
	}

	// 3) 歧义未决：这批流水可能落在别的设备上。
	if policy.RequireAdjudicated && len(in.Ambiguity) > 0 {
		vendor := in.Ambiguity[0].VendorCode
		cands := in.Ambiguity[0].Candidates
		out.Reasons = append(out.Reasons, IncompleteReason{
			Code:     ReasonAmbiguityPending,
			Label:    LabelAmbiguityPending,
			Category: CategoryAmbiguity,
			Detail: fmt.Sprintf("厂商编号 %s 命中 %d 条候选（%s），裁决前不并入任何设备",
				vendor, len(cands), strings.Join(cands, " / ")),
		})
	}

	// 4) 脏行超阈：采到了，但坏行占比过高，剩下的数字不可信。
	if out.TotalRows > 0 && out.DirtyRatio > policy.DirtyRatioThreshold {
		out.Reasons = append(out.Reasons, IncompleteReason{
			Code:     ReasonDirtyRatio,
			Label:    LabelDirtyRatio,
			Category: CategoryDirty,
			Detail: fmt.Sprintf("坏行占比 %.2f%%（%d/%d）超过阈值 %.2f%%",
				out.DirtyRatio*100, out.DirtyRows, out.TotalRows, policy.DirtyRatioThreshold*100),
		})
	}

	// 5) 样本不足：没有可比的同期基线。
	baselineSum := 0.0
	for _, f := range in.Baseline {
		baselineSum += f.Value
	}
	switch {
	case len(in.Baseline) == 0:
		out.Reasons = append(out.Reasons, IncompleteReason{
			Code:     ReasonNoBaseline,
			Label:    LabelNoBaseline,
			Category: CategorySample,
			Detail:   "同期基线窗口无流水，基线 0.0000",
		})
	case baselineSum == 0:
		out.Reasons = append(out.Reasons, IncompleteReason{
			Code:     ReasonNoBaseline,
			Label:    LabelNoBaseline,
			Category: CategorySample,
			Detail:   "同期基线窗口有流水但合计为 0，基线 0.0000",
		})
	case policy.MinBaselineDays > 0 && out.BaselineDays < policy.MinBaselineDays:
		out.Reasons = append(out.Reasons, IncompleteReason{
			Code:     ReasonNoBaseline,
			Label:    LabelNoBaseline,
			Category: CategorySample,
			Detail: fmt.Sprintf("同期基线窗口仅 %d 天有流水，低于最低 %d 天",
				out.BaselineDays, policy.MinBaselineDays),
		})
	}

	// 观察：没超阈的坏行也记一笔。
	//
	// 记下来是因为它有用：「覆盖不够」与「数据脏」是两件要分别处理的事，
	// 补采集与让厂商重导也是两条路。只写一句「数据不全」，科室不知道
	// 该找谁。
	if out.TotalRows > 0 && out.DirtyRows > 0 && out.DirtyRatio <= policy.DirtyRatioThreshold {
		out.Notes = append(out.Notes, fmt.Sprintf("本期另有 %d 行坏行（%.2f%%，未超阈）",
			out.DirtyRows, out.DirtyRatio*100))
	}

	out.Complete = len(out.Reasons) == 0
	return out
}

// encodingDetail 渲染编码异常的原因细节。
func encodingDetail(c Completeness, policy CompletenessPolicy) string {
	parts := fmt.Sprintf("%d 行未能解码", c.UndecodableRows)
	if c.TotalRows > 0 {
		ratio := float64(c.DirtyRows) / float64(c.TotalRows)
		parts += fmt.Sprintf("，占比 %.2f%%", ratio*100)
		if ratio > policy.DirtyRatioThreshold {
			parts += fmt.Sprintf("超过阈值 %.2f%%", policy.DirtyRatioThreshold*100)
		}
	}
	parts += fmt.Sprintf("；剩余覆盖 %d/%d 天", c.CoveredDays, c.WindowDays)
	return parts
}

// DetectGaps 按来源找窗口内连续无流水的区间。
//
// 按来源比对时间连续性：每个来源各自有哪些天采到了，缺哪几段，一段段
// 列出来。设备科看到「vendor_b 这份文件从 5 月 24 日起断了 9 天」比看到
// 一个「覆盖率 70%」有用得多 —— 前者能直接找厂商，后者只能干瞪眼。
//
// minGapDays 是「多长的断档才算缺口」：0 表示所有断档都列出来（≥1 天）。
// 跨来源合计的断档单列一条（Source="<合计>"），因为「所有来源都没数据
// 的那几天」才是真正影响判定的断档。
func DetectGaps(facts []ingest.FactRow, win Window, minGapDays int) []Gap {
	if minGapDays < 0 {
		minGapDays = 0
	}
	days := win.Days
	if days <= 0 {
		return nil
	}
	start, err := parseDay(win.Start)
	if err != nil {
		return nil
	}

	// 按来源记有数据的日子。
	perSource := map[string]map[string]bool{}
	all := map[string]bool{}
	for _, f := range facts {
		d := dayOf(f.TS).Format("2006-01-02")
		if perSource[f.Source] == nil {
			perSource[f.Source] = map[string]bool{}
		}
		perSource[f.Source][d] = true
		all[d] = true
	}

	var out []Gap
	for _, src := range sortedKeys(perSource) {
		out = append(out, gapsIn(src, perSource[src], start, days, minGapDays)...)
	}
	out = append(out, gapsIn(GapSourceCombined, all, start, days, minGapDays)...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Source != out[j].Source {
			return out[i].Source < out[j].Source
		}
		return out[i].Start < out[j].Start
	})
	return out
}

// gapsIn 在一个来源的有数据日集合里找连续断档。
func gapsIn(source string, have map[string]bool, start time.Time, days, minGapDays int) []Gap {
	var out []Gap
	runStart := ""
	runDays := 0
	flush := func() {
		if runDays >= 1 && (minGapDays <= 0 || runDays >= minGapDays) {
			out = append(out, Gap{
				Source: source,
				Start:  runStart,
				End:    lastDayOf(runStart, runDays),
				Days:   runDays,
			})
		}
		runStart = ""
		runDays = 0
	}
	for i := 0; i < days; i++ {
		day := start.AddDate(0, 0, i).Format("2006-01-02")
		if have[day] {
			flush()
			continue
		}
		if runDays == 0 {
			runStart = day
		}
		runDays++
	}
	flush()
	return out
}

// lastDayOf 算出从 start 起连续 n 天的最后一天。
func lastDayOf(start string, n int) string {
	t, err := parseDay(start)
	if err != nil {
		return start
	}
	return t.AddDate(0, 0, n-1).Format("2006-01-02")
}

// sortedKeys 取 map 的键（升序），保证结果确定。
func sortedKeys(m map[string]map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// maxTS 取一组事实行的最大时间。
func maxTS(facts []ingest.FactRow) time.Time {
	var latest time.Time
	for _, f := range facts {
		if f.TS.After(latest) {
			latest = f.TS
		}
	}
	return latest
}

// Dispatchable 从判定清单里挑出**可以派单**的条目。
//
// 只有「闲置嫌疑 + 数据完备」的条目能进派单流程：
//
//	数据不全的条目（insufficient_data）不是结论，是「这一期判不了」——
//	拿它去派工单，等于把「厂商日志没上来」当成「这台设备没人用」通知到
//	临床科室；
//	歧义未决的条目（ambiguous）还没落到具体设备上，派单对象都不确定；
//	未闲置的条目压根没有要办的事。
//
// 写回层（工单 POST / 台账 PATCH）只认这个函数挑出来的条目 —— 「不产生
// 工单」这件事由代码保证，不靠调用方自觉。
func Dispatchable(vs []Verdict) []Verdict {
	out := make([]Verdict, 0, len(vs))
	for _, v := range vs {
		if v.Verdict != VerdictIdle {
			continue
		}
		if v.Completeness != "" && v.Completeness != CompletenessComplete {
			continue
		}
		out = append(out, v)
	}
	return out
}

// 完备度结论取值。
const (
	// CompletenessComplete 数据完备，这一期可以下结论。
	CompletenessComplete = "complete"
	// CompletenessIncomplete 数据不完备，这一期不下结论。
	CompletenessIncomplete = "incomplete"
)

// gapsSummary 把采集缺口渲染成一行摘要（写进判定的 gap_summary 列）。
//
// 只列「<合计>」那条：这台设备在所有来源上都断掉的那几段，才是真正影响
// 这一期判定的断档。单个来源的断档在 Completeness.Gaps 里留着，界面上
// 按来源展开看。
func gapsSummary(gaps []Gap) string {
	parts := make([]string, 0, len(gaps))
	for _, g := range gaps {
		if g.Source != GapSourceCombined {
			continue
		}
		parts = append(parts, g.String())
	}
	return strings.Join(parts, "；")
}

// GapSourceCombined 跨来源合计的缺口标记（所有来源都没数据的那几天）。
const GapSourceCombined = "<合计>"
