package verdict

// 依据条款登记：一条判定挂的「为什么」。
//
// 为什么要有这一层：一条闲置结论要发给临床科室、可能要派工单、可能要写进
// 月度清单 —— 每一次都要回答同一个问题：**凭什么说它闲置**。答不上来，
// 结论就只是「设备科说它闲置」，科室只能申诉，没人能复核。
//
// 依据分三类，登记表里逐条写明，不靠人记：
//
//   - **官方语料**（SourceCorpus）：依据能在 domain/ 语料或官方文件里查到原文。
//     写清「文件 + 文号 + 条款」，并抄下原文摘录 —— 抄原文是为了让人能自己核，
//     写「参见相关规定」等于没写。
//   - **经验推断**（SourceEmpirical）：院级与国家层面都没有「设备闲置」统一数值
//     定义（阈值取几成、连续多少天才算）。这类口径必须由设备科书面选定后写入
//     规则 YAML。本产品只登记「这是经验推断」，**不假装它有官方出处**。
//   - **产品内一致性约束**（SourceInternal）：产品自己定的纪律（如采集缺口期
//     不出闲置结论），不引官方文件，但写明依据来自哪条产品内约束。
//
// 找不到对应条款的规则会挂一条 SourceUnregistered 的空条款 —— 让界面与清单
// 上标「未登记」，比悄悄留空让人以为「没这回事」强。

import (
	"sort"
	"strings"
)

// 依据来源分类。
const (
	// SourceCorpus 官方语料：依据能在 domain/ 语料或官方文件里查到原文。
	SourceCorpus = "官方语料"
	// SourceEmpirical 经验推断：无官方数值定义，口径由设备科书面选定。
	SourceEmpirical = "经验推断"
	// SourceInternal 产品内一致性约束：产品自己定的纪律。
	SourceInternal = "产品内一致性约束"
	// SourceUnregistered 未登记：这条规则在依据登记表里查不到对应条款。
	SourceUnregistered = "未登记"
)

// BasisClause 一条依据条款。
type BasisClause struct {
	// ID 条款号（R1–R7）。
	ID string
	// Title 条款标题（短句，给人看）。
	Title string
	// Citation 文件 + 文号 + 条款定位；经验推断类写明「没有官方出处」。
	Citation string
	// Excerpt 原文摘录（1–3 句）；经验推断类为空。
	Excerpt string
	// Source 来源分类（SourceCorpus / SourceEmpirical / SourceInternal）。
	Source string
	// Operator 判定算子：这条条款落到产品里是怎么算的。
	Operator string
}

// 依据条款登记表。
//
// 顺序即条款号顺序，导出与清单按这个顺序走 —— 评审材料里条款表的顺序
// 与 spec.md 的规则表一致，两处对着看不会串行。
var basisClauses = []BasisClause{
	{
		ID:       "R1",
		Title:    "使用量只认实际使用事实",
		Citation: "domain/rules/医保违规负面清单.md §3.6 虚构医药服务项目常见表现（依据《医疗保障基金使用监督管理条例》国务院令第735号；武汉市医疗保障局《10大类医疗保障基金使用负面清单》2023）",
		Excerpt:  "只下医嘱不做检查治疗；没有治疗设备而虚构项目收费；费用清单记录与医嘱或实际使用不符。",
		Source:   SourceCorpus,
		Operator: "判定输入只接受流水 / 开机时长事实行；台账在册状态不进入使用量算子",
	},
	{
		ID:       "R2",
		Title:    "使用量须可核算到单台设备",
		Citation: "domain/rules/医保违规负面清单.md §3.5 过度诊疗 / 过度检查 第 3 项（依据《医疗保障基金使用监督管理条例》国务院令第735号；武汉市医疗保障局《10大类医疗保障基金使用负面清单》2023）",
		Excerpt:  "无明显指征开展大型医用设备检查、检验检查；",
		Source:   SourceCorpus,
		Operator: "使用量按设备实体聚合到检查台次；与「大型医用设备」类别字典交叉",
	},
	{
		ID:       "R3",
		Title:    "设备实体以资产台账为准，绑定不上即拒收",
		Citation: "domain/corpus/records/core_systems_18_医疗质量安全核心制度要点18项全文.html（国卫医发〔2018〕8 号）十、查对制度（一）定义（二）基本要求",
		Excerpt:  "医疗机构的查对制度应当涵盖患者身份识别、临床诊疗行为、设备设施运行和医疗环境安全等相关方面。",
		Source:   SourceCorpus,
		Operator: "流水行绑定不上台账即拒收并计数；命中多条进人工歧义队列，确认前不并入任何设备",
	},
	{
		ID:       "R4",
		Title:    "闲置清单是配置合规面，但「是否相适应」不下结论",
		Citation: "domain/corpus/regulation/hosp_fixed_mgmt_no2_医疗机构医疗保障定点管理暂行办法医保局2号令.html（国家医疗保障局令第 2 号）第九条（三）",
		Excerpt:  "（三）核查与服务功能相适应的诊断、治疗、手术、住院、药品贮存及发放、检查检验放射等基础设施和仪器设备；",
		Source:   SourceCorpus,
		Operator: "本产品只提供可核算的使用量事实与证据行，不下「是否相适应」结论；结论进《设备使用情况与闲置设备清单》，可被医保经办评估引用",
	},
	{
		ID:       "R5",
		Title:    "闲置判定 = 近 N 天日均使用量 < 同期基线 × 阈值，且连续 M 天",
		Citation: "经验推断：院级与国家层面均无「设备闲置」的统一数值定义，语料未收录；阈值与基线须设备科书面选定后写入规则 YAML",
		Excerpt:  "",
		Source:   SourceEmpirical,
		Operator: "基线窗口统计 + 阈值比例比较 + 连续天数计数；阈值与基线不写死在本产品里",
	},
	{
		ID:       "R6",
		Title:    "判定范围排除：调拨在途 / 返修停机 / 季节性停用 / 新装未满观察期",
		Citation: "经验推断：院内实操口径，语料未收录；排除态与观察期天数须设备科书面选定后写入规则 YAML",
		Excerpt:  "",
		Source:   SourceEmpirical,
		Operator: "台账状态字段过滤 + 观察期天数过滤；台账状态枚举漂移由映射表吸收",
	},
	{
		ID:       "R7",
		Title:    "采集缺口时不得给出「闲置」结论",
		Citation: "产品内一致性约束：采集缺口期不得给出闲置结论（与「队列满返回可重试、不静默丢数据」同源）",
		Excerpt:  "",
		Source:   SourceInternal,
		Operator: "接入水位 + 拒收计数超阈值 → 该设备本期降级为「数据不全，不出闲置结论」",
	},
}

// LookupClause 按条款号取一条依据条款。
//
// 条款号写法放宽到「规则 id 前缀」：规则集里的规则 id 是 "R5-idle"，
// 依据条款号是 "R5" —— 两者对得上才挂得上依据，取 "-" 前的一段做匹配。
func LookupClause(id string) (BasisClause, bool) {
	key := normalizeClauseID(id)
	if key == "" {
		return BasisClause{}, false
	}
	for _, c := range basisClauses {
		if c.ID == key {
			return c, true
		}
	}
	return BasisClause{}, false
}

// ClauseForRule 给一条规则找依据条款。
//
// 先看规则自己标的依据号（labels.basis，如 "R5"），没有就按规则 id 的前缀
// 推断（"R5-idle" → "R5"）。两条路都找不到时返回一条 SourceUnregistered 的
// 空条款 —— 让「没依据」这件事在清单上看得见，而不是静悄悄地空着。
func ClauseForRule(ruleID string, basisLabel string) BasisClause {
	if c, ok := LookupClause(basisLabel); ok {
		return c
	}
	if c, ok := LookupClause(ruleID); ok {
		return c
	}
	return BasisClause{
		ID:       normalizeClauseID(ruleID),
		Source:   SourceUnregistered,
		Title:    "依据条款未登记",
		Citation: "这条规则在依据条款登记表里没有对应条款；口径由设备科书面选定并补登记后才可派单",
		Operator: "未登记",
	}
}

// AllClauses 返回全部依据条款，按条款号排序。
func AllClauses() []BasisClause {
	out := append([]BasisClause(nil), basisClauses...)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// normalizeClauseID 把规则 id 归一成条款号。
//
// "R5-idle" → "R5"；"r5" → "R5"（大小写不敏感）；空串 → 空串。
func normalizeClauseID(id string) string {
	s := strings.TrimSpace(id)
	if s == "" {
		return ""
	}
	if i := strings.IndexAny(s, "-_."); i > 0 {
		s = s[:i]
	}
	return strings.ToUpper(s)
}
