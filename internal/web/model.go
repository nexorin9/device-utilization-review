// Package web 的数据模型：界面上看得见的东西，一律在这里定死字段名。
//
// 为什么要单独一层模型：判定内核（internal/verdict）与实体层（internal/entity）
// 的结构是给计算用的，字段名带内部口径（BaselineValue / EvidenceDeduped …）。
// 直接把它们序列化出去，界面上就会长出一堆「这是内部名」的字段，前端每处
// 都要自己认一遍。这里定一层面向使用者的字段：拿到就是能显示、能点回、能
// 排序的形状。
//
// 三条纪律：
//
//  1. **字段名是接口的一部分**：改了就是改了，界面与导出都要跟着改。
//  2. **每行结论都要能点回原始行**：EvidenceLine.Source/Line 就是锚点。
//  3. **金额与数量用 float64、序号用 int**：不做字符串化 —— 界面要自己
//     决定右对齐与小数位。
package web

import "time"

// DeviceRow 设备目录的一行。
//
// 设备目录是界面的主屏：一屏之内要能回答「现在哪些设备在跑、哪些数据没
// 进来、这台设备的判定结论是什么」。所以一行里同时带台账属性（名字、科室、
// 型号、台账状态）与判定属性（结论、近期日均、同期基线、最近使用时间）。
type DeviceRow struct {
	// AssetNo 权威实体键（台账资产编号）。
	AssetNo string `json:"asset_no"`
	// Name 设备名称。
	Name string `json:"name"`
	// Model 型号。
	Model string `json:"model"`
	// DeptCode 科室编码。
	DeptCode string `json:"dept_code"`
	// DeptName 科室名称（台账外的科室字典；没有就留空，不拿编码凑数）。
	DeptName string `json:"dept_name"`
	// Category 设备类别（影像 / 超声 / 检验 / 治疗 …；台账没这一列时为空）。
	//
	// 界面把它当作三级浏览的中间层：科室 → 类别 → 设备。台账里没登记类别
	// 的设备归到「未分类」，不替它猜一个 —— 猜出来的类别会让「这个科室这
	// 类设备都没在用」这种结论看起来有依据，其实没有。
	Category string `json:"category"`
	// Status 规范化的台账状态（在用 / 闲置 / 调拨 / 返修 / 报废）。
	Status string `json:"status"`
	// StatusRaw 台账里的原始写法。
	//
	// 单独留着：台账上写着「在用（待维修）」而规范化判成返修时，界面要
	// 能把原文摆在旁边 —— 光给规范值，人会觉得系统在乱改台账。
	StatusRaw string `json:"status_raw"`
	// VendorCode 厂商侧设备编号（空 = 这一期没有流水绑上）。
	VendorCode string `json:"vendor_code"`
	// Verdict 这一期的结论：idle / not_idle / insufficient_data / ambiguous。
	Verdict string `json:"verdict"`
	// Reason 结论说明（数据不全或歧义时是具体原因）。
	Reason string `json:"reason"`
	// RecentAvg 近期窗口日均使用量。
	RecentAvg float64 `json:"recent_avg"`
	// BaselineValue 同期基线日均。
	BaselineValue float64 `json:"baseline_value"`
	// Threshold 本次判定用的闲置阈值比例。
	Threshold float64 `json:"threshold"`
	// LastUsedAt 最近一次使用时间（YYYY-MM-DD HH:mm）。
	//
	// 空 = 这一期一条流水都没有 —— 与「最近一次使用是 2020 年」是两件事，
	// 界面上要分开显示，不能都显示成空。
	LastUsedAt string `json:"last_used_at"`
	// BoundRows 这一期绑上这台设备的事实行数。
	BoundRows int `json:"bound_rows"`
	// Excluded 这一期是否被 R6 排除（调拨在途 / 返修停机 / 季节性停用 /
	// 观察期未满）。
	Excluded bool `json:"excluded"`
	// ExcludeReason 排除原因（人话）。
	ExcludeReason string `json:"exclude_reason"`
	// ExcludeDetail 排除说明（已观察多少天、本期要求多少天）。
	ExcludeDetail string `json:"exclude_detail"`
	// IngestStatus 采集状态：reporting / interrupted / silent / excluded。
	//
	// 这个状态回答的是「**数据还进不进来**」，不是「设备用没用」——
	// 一台很少被使用的设备，看起来和一台采集器坏了的设备一样（都很少
	// 有流水）。所以它只影响「这一期能不能下结论」（R7：采集缺口不出闲
	// 置结论），不影响判不判闲置。
	IngestStatus string `json:"ingest_status"`
	// IngestDetail 采集状态的人话说明（断了多久、从哪天起没数据）。
	IngestDetail string `json:"ingest_detail"`
	// LastDataDay 最近一条流水的日期（YYYY-MM-DD；没有则为空）。
	LastDataDay string `json:"last_data_day"`
	// IdleDays 距最近一条流水过了多少天（没有流水时为 0，看 IngestStatus）。
	IdleDays int `json:"idle_days"`
	// Binding 绑定状态：bound（这一期绑上了流水）/ unbound（一条没绑上）。
	Binding string `json:"binding"`
	// Metrics 这一期绑上这台设备的指标名（去重后升序）。
	//
	// 指标名是一个维度：同一台设备可能同时报使用次数与开机时长，界面上的
	// 「维度基数」视图按它统计取值数，点某个指标值能跳回这台设备的目录行。
	Metrics []string `json:"metrics"`
	// CollectionStopped 采集是否已停摆（尾部连续无流水达到判定层的上限）。
	//
	// 停摆 = 采集侧停了，不是设备闲了。所以这一台在判定里必然是
	// insufficient_data —— 界面上标「采集中断」的行，判定里给的一定是
	// 「数据不全」，不会给出闲置结论。
	CollectionStopped bool `json:"collection_stopped"`
	// StoppedSince 停摆起点（最后一个有流水的自然日的次日，YYYY-MM-DD）。
	StoppedSince string `json:"stopped_since"`
	// StoppedDays 已停摆天数（贴着评估时点的那一段）。
	StoppedDays int `json:"stopped_days"`
}

// HitRow 命中项（判定结论）的一行。
//
// 「命中项」= 待人工确认的闲置嫌疑项。这行是**建议**，不是事实 —— 所以
// 处置状态（待确认 / 已派单 / 已驳回）也放在这一行里，让人一眼看出这条
// 建议走到哪一步了。
type HitRow struct {
	// DeviceCode 厂商侧设备编号。
	DeviceCode string `json:"device_code"`
	// AssetNo 权威实体键。
	AssetNo string `json:"asset_no"`
	// DeviceName 设备名称。
	DeviceName string `json:"device_name"`
	// DeptCode 科室编码。
	DeptCode string `json:"dept_code"`
	// DeptName 科室名称。
	DeptName string `json:"dept_name"`
	// Verdict 结论：idle / not_idle / insufficient_data / ambiguous。
	Verdict string `json:"verdict"`
	// Reason 结论说明。
	Reason string `json:"reason"`
	// BasisID 命中条款 id（R1–R7）。
	BasisID string `json:"basis_id"`
	// BasisTitle 命中条款标题。
	BasisTitle string `json:"basis_title"`
	// BasisSource 条款出处（文件 + 文号 + 条款）。
	BasisSource string `json:"basis_source"`
	// BasisQuote 条款原文摘录。
	BasisQuote string `json:"basis_quote"`
	// BasisExpr 判定表达式原文。
	BasisExpr string `json:"basis_expr"`
	// Threshold 闲置阈值比例。
	Threshold float64 `json:"threshold"`
	// BaselineAlgo 基线算法。
	BaselineAlgo string `json:"baseline_algo"`
	// BaselineVersion 基线口径版本号。
	BaselineVersion string `json:"baseline_version"`
	// RecentAvg 近期日均。
	RecentAvg float64 `json:"recent_avg"`
	// BaselineValue 同期基线日均。
	BaselineValue float64 `json:"baseline_value"`
	// WindowStart / WindowEnd 近期窗口起止。
	WindowStart string `json:"window_start"`
	WindowEnd   string `json:"window_end"`
	// BaselineWindowStart / BaselineWindowEnd 基线窗口起止。
	BaselineWindowStart string `json:"baseline_window_start"`
	BaselineWindowEnd   string `json:"baseline_window_end"`
	// EvidenceRowRefs 证据行引用（文件名:行号），点得回原始流水行。
	EvidenceRowRefs []string `json:"evidence_row_refs"`
	// EvidenceTruncated 因超出上限没列出来的证据行条数。
	EvidenceTruncated int `json:"evidence_truncated"`
	// EvidenceDeduped 因重复投递被合并掉的条数。
	EvidenceDeduped int `json:"evidence_deduped"`
	// Confidence 数据完备度：近期窗口里有流水的天数占比（0–1）。
	//
	// 不是模型置信度 —— 本产品不引入模型，这个数只是「这一期数据够不够」。
	Confidence float64 `json:"confidence"`
	// Completeness 完备度结论（complete / incomplete）。
	Completeness string `json:"completeness"`
	// IncompleteCode 不完备原因码。
	IncompleteCode string `json:"incomplete_code"`
	// IncompleteLabel 不完备原因标签（采集缺口 / 脏行超阈 / 绑定歧义未决 …）。
	IncompleteLabel string `json:"incomplete_label"`
	// IncompleteCategory 不完备原因归口。
	IncompleteCategory string `json:"incomplete_category"`
	// GapSummary 采集缺口摘要。
	GapSummary string `json:"gap_summary"`
	// RuleSetID 产出这条结论的规则集 id。
	RuleSetID string `json:"rule_set_id"`
	// RuleSetVersion 规则集版本号。
	RuleSetVersion string `json:"rule_set_version"`
	// RuleID 命中的规则 id。
	RuleID string `json:"rule_id"`
	// DispatchState 处置状态：pending / dispatched / dismissed。
	DispatchState string `json:"dispatch_state"`
	// TicketNo 工单号（已派单时）。
	TicketNo string `json:"ticket_no"`
	// ConfirmedBy 人工确认人（已确认过时）。
	ConfirmedBy string `json:"confirmed_by"`
	// DismissReason 人工驳回的原因（驳回时给出，供界面回显）。
	//
	// 驳回必填原因 —— 没有原因的驳回三个月后没人能复核。
	DismissReason string `json:"dismiss_reason"`
}

// EvidenceLine 证据行：一条结论背后实际参与计算的原始流水行。
//
// 原始行文本保真不改写（RawLine）：人工核对时看到的必须就是厂商投递的
// 那一行 —— 改写过的行没法当证据。
type EvidenceLine struct {
	// Source 来源标识（文件名或接口标识）。
	Source string `json:"source"`
	// Line 原始行号（1 起）。
	Line int `json:"line"`
	// Ref 证据锚点（文件名:行号）。
	Ref string `json:"ref"`
	// TS 事实发生时间（YYYY-MM-DD HH:mm）。
	TS string `json:"ts"`
	// Window 这行属于哪一段窗口（近期 / 基线 / 待裁决）。
	Window string `json:"window"`
	// Value 量值。
	Value float64 `json:"value"`
	// RawLine 原始行文本。
	RawLine string `json:"raw_line"`
}

// EvidenceBundle 证据查询结果。
type EvidenceBundle struct {
	// Hit 这条结论本身（点开抽屉时一并显示，省一次请求）。
	Hit HitRow `json:"hit"`
	// Lines 证据行。
	Lines []EvidenceLine `json:"lines"`
	// Total 候选证据行总数。
	Total int `json:"total"`
	// Truncated 因超出上限没列出来的条数。
	Truncated int `json:"truncated"`
	// Deduped 因重复投递被合并掉的条数。
	Deduped int `json:"deduped"`
}

// CandidateRow 候选台账设备（待绑定区与歧义队列里的一行）。
//
// 界面上要让人看懂「为什么是这台」：命中了哪几维、差在哪几维，都摆出来。
// 只给一个资产编号，人就只能盲选。
type CandidateRow struct {
	// AssetNo 权威实体键（台账资产编号）。
	AssetNo string `json:"asset_no"`
	// Name 设备名称。
	Name string `json:"name"`
	// Model 型号。
	Model string `json:"model"`
	// DeptCode 科室编码。
	DeptCode string `json:"dept_code"`
	// DeptName 科室名称。
	DeptName string `json:"dept_name"`
	// Score 命中的维度数（0..4：型号 / 注册人 / 科室 / UDI）。
	Score int `json:"score"`
	// MatchedDims 命中的维度名。
	MatchedDims []string `json:"matched_dims"`
	// MissingDims 比对不上的维度名。
	MissingDims []string `json:"missing_dims"`
	// Reason 人话理由：这台为什么像、差在哪。
	Reason string `json:"reason"`
}

// PendingRow 待绑定区的一行（按厂商侧设备编号聚合）。
//
// 待绑定区不是错误队列，是「等一个人拍板」的队列：厂商流水进来了，
// 但台账里对不上号。界面上一键确认之后，这批流水才并到那台设备名下。
type PendingRow struct {
	// VendorCode 厂商侧设备编号。
	VendorCode string `json:"vendor_code"`
	// Reason 为什么进待绑定区（人话）。
	Reason string `json:"reason"`
	// RowCount 这批流水的总行数。
	RowCount int `json:"row_count"`
	// RowRefs 原始行引用（可点回原始流水）。
	RowRefs []string `json:"row_refs"`
	// RowRefsTruncated 行引用是否被截断（超出上限时为 true）。
	RowRefsTruncated bool `json:"row_refs_truncated"`
	// Resolution 二级归并结论形态（unique_triple / ambiguous_triple …）。
	Resolution string `json:"resolution"`
	// ResolutionReason 一句话说明这个结论怎么来的。
	ResolutionReason string `json:"resolution_reason"`
	// Candidates 候选台账设备，按匹配度排序。
	Candidates []CandidateRow `json:"candidates"`
	// FirstSeen 首次见到这个编号的时点（YYYY-MM-DD HH:mm）。
	FirstSeen string `json:"first_seen"`
}

// AmbiguityRow 歧义队列的一行（按厂商侧设备编号聚合）。
//
// 歧义 = 命中了两台以上设备。确认之前这批流水**不属于任何一台** ——
// 就近合并会把两台设备的使用量混成一台，直接产出一条错误的闲置结论。
type AmbiguityRow struct {
	// VendorCode 厂商侧设备编号。
	VendorCode string `json:"vendor_code"`
	// Reason 为什么进歧义队列（人话）。
	Reason string `json:"reason"`
	// RowCount 这批歧义流水的总行数。
	RowCount int `json:"row_count"`
	// RowRefs 原始行引用（可点回原始流水）。
	RowRefs []string `json:"row_refs"`
	// RowRefsTruncated 行引用是否被截断。
	RowRefsTruncated bool `json:"row_refs_truncated"`
	// Candidates 全部候选，连同候选理由。
	Candidates []CandidateRow `json:"candidates"`
	// Adjudicated 是否已裁决。
	Adjudicated bool `json:"adjudicated"`
	// AdjudicatedAssetNo 裁决到的资产编号。
	AdjudicatedAssetNo string `json:"adjudicated_asset_no"`
	// AdjudicatedBy 裁决人。
	AdjudicatedBy string `json:"adjudicated_by"`
	// AdjudicatedAt 裁决时点（YYYY-MM-DD HH:mm）。
	AdjudicatedAt string `json:"adjudicated_at"`
	// FirstSeen 首次见到这个编号的时点。
	FirstSeen string `json:"first_seen"`
}

// Stats 一期快照的统计口径。
//
// 这一组数字是设备科判断「这套口径能不能用」的依据：判定清单干净不等于
// 覆盖面广，绑定率低意味着闲置结论只覆盖了全院设备的一小部分。
type Stats struct {
	// EvalAt 评估时点。
	EvalAt time.Time `json:"eval_at"`
	// Devices 台账在册设备数（分母 = 在册且未注销）。
	Devices int `json:"devices"`
	// BoundDevices 这一期至少绑上一行流水的设备数。
	BoundDevices int `json:"bound_devices"`
	// BindRate 绑定成功率（设备口径，0–1）。
	BindRate float64 `json:"bind_rate"`
	// RowDenominator 参与绑定的流水行数（行口径分母）。
	RowDenominator int `json:"row_denominator"`
	// AmbiguousRate 歧义率（行口径，0–1）。
	AmbiguousRate float64 `json:"ambiguous_rate"`
	// RejectRate 拒收率（行口径，0–1）。
	RejectRate float64 `json:"reject_rate"`
	// Facts 参与判定的事实行数。
	Facts int `json:"facts"`
	// DirtyRows 接入时跳过的脏行数。
	DirtyRows int `json:"dirty_rows"`
	// ExcludedDevices 这一期被 R6 排除的设备数。
	ExcludedDevices int `json:"excluded_devices"`
	// Hits 命中项条数（闲置嫌疑）。
	Hits int `json:"hits"`
	// InsufficientData 数据不全的条数。
	InsufficientData int `json:"insufficient_data"`
	// Ambiguous 待裁决的条数。
	Ambiguous int `json:"ambiguous"`
	// Dispatched 已派单的条数。
	Dispatched int `json:"dispatched"`
	// Dismissed 已驳回的条数。
	Dismissed int `json:"dismissed"`
	// Pending 待确认的条数。
	Pending int `json:"pending"`
	// RuleSetID 产出这期结论的规则集 id（空 = 窄口径直算）。
	RuleSetID string `json:"rule_set_id"`
	// RuleSetVersion 规则集版本号。
	RuleSetVersion string `json:"rule_set_version"`
}

// Snapshot 一期判定快照：界面一次要拿的东西都在这里。
//
// 快照是**不可变**的：一次装配出来就一直用，刷新时整份换掉。这样界面读
// 到的设备目录与命中项永远是同一期的，不会出现「目录是新的、命中项是旧的」
// 这种对不上的画面。
type Snapshot struct {
	// Stats 这一期的统计口径。
	Stats Stats
	// Devices 设备目录。
	Devices []DeviceRow
	// Hits 命中项。
	Hits []HitRow
	// Evidence 证据行，按设备键索引（厂商编号或资产编号都行）。
	Evidence map[string][]EvidenceLine
	// Tree 三级浏览树（科室 → 类别 → 设备）。
	//
	// 与 Devices 是同一期的同一份数据，只是按层级组织：Devices 给表格
	// （可排序、可分页），Tree 给浏览（哪个科室、哪一类设备有问题）。
	Tree CatalogTree
	// Cardinality 维度基数（科室 / 类别 / 厂商标识 / 指标名的取值数与暴涨提示）。
	Cardinality CardinalityReport
	// Interruptions 采集中断（该动没动的设备与中断时段）。
	Interruptions InterruptionReport
	// Pending 待绑定区（厂商流水与台账对不上号，等人拍板）。
	Pending []PendingRow
	// Ambiguity 歧义队列（命中多台设备，等人裁决）。
	Ambiguity []AmbiguityRow
}

// EvidenceOf 按设备键取证据。
//
// 设备键两种都认：厂商编号（界面上点的那一行）与资产编号（台账里的权威
// 实体键）。设备科手上有的是前者、工单上写的是后者 —— 两种都得能查回
// 同一份证据。
func (s *Snapshot) EvidenceOf(device string) (EvidenceBundle, bool) {
	if s == nil {
		return EvidenceBundle{}, false
	}
	lines, ok := s.Evidence[device]
	if !ok {
		return EvidenceBundle{}, false
	}
	bundle := EvidenceBundle{Lines: lines, Total: len(lines)}
	// 结论那一行一并给出：抽屉里要同时显示「结论」与「依据它的行」。
	for _, h := range s.Hits {
		if h.DeviceCode == device || h.AssetNo == device {
			bundle.Hit = h
			bundle.Truncated = h.EvidenceTruncated
			bundle.Deduped = h.EvidenceDeduped
			break
		}
	}
	return bundle, true
}
