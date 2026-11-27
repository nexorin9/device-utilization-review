package dispatch

import (
	"fmt"
	"strings"
)

// TicketContext 工单文案的素材：从判定侧带来的可读信息。
//
// 为什么单独一个结构：工单要给**临床科室**看。他们要回答的是「这台机器
// 到底有没有在用、拿什么判的」，不是「规则 id 是什么」。这些数字与名称
// 由判定侧带来，写回层原样排进文案，不自己另算一套 —— 另算就会与判定
// 清单对不上，临床科室拿两处数字一比，反而不敢认。
type TicketContext struct {
	// DeviceName 设备名称（台账）。
	DeviceName string `json:"device_name,omitempty"`
	// DeptName 科室名称。
	DeptName string `json:"dept_name,omitempty"`
	// RecentAvg 近期日均使用量。
	RecentAvg float64 `json:"recent_avg,omitempty"`
	// BaselineAvg 同期基线日均。
	BaselineAvg float64 `json:"baseline_avg,omitempty"`
	// ThresholdLine 阈值线 = 基线 × 阈值。
	ThresholdLine float64 `json:"threshold_line,omitempty"`
	// CoverageDays 近期窗口里的有效采样天数。
	CoverageDays int `json:"coverage_days,omitempty"`
	// WindowDays 近期窗口天数。
	WindowDays int `json:"window_days,omitempty"`
	// BasisClause 命中条款来源（依据文件与文号）。
	BasisClause string `json:"basis_clause,omitempty"`
	// HasUsageNumbers 三个数字是否齐；不齐就不写对比结论。
	//
	// 宁可少写一句，也不要写「近期日均 0.00 次/天」—— 那是「没采到数据」
	// 被写成了「这台机器一次没用过」。
	HasUsageNumbers bool `json:"has_usage_numbers,omitempty"`
}

// BlameWords 工单文案里不该出现的字眼。
//
// 这张单是**内部核查建议**：告诉临床科室「这台机器的使用量明显偏低，
// 麻烦核实一下」，不是通知谁失职。写上「违规」「问责」这类词，单子在群里
// 一转就变成追责通知 —— 科室接到的是核查任务，产生的却是防御情绪，
// 下次设备科再想核一台机器就难了。
var BlameWords = []string{
	"违规",
	"问责",
	"追责",
	"处罚",
	"罚款",
	"失职",
	"严肃处理",
	"应予撤除",
	"配置不合理",
	"配置不达标",
}

// FindBlameWords 找出文案里的问责字眼（返回命中的词；没有则返回 nil）。
func FindBlameWords(text string) []string {
	var hit []string
	for _, w := range BlameWords {
		if strings.Contains(text, w) {
			hit = append(hit, w)
		}
	}
	return hit
}

// BuildTicketText 生成工单文案。
//
// 文案要回答四件事，缺一件这张单在临床上就推不动：
//
//  1. 哪台设备 —— 资产编号 + 名称 + 科室 + 厂商编号；
//  2. 凭什么说它闲置 —— 近期日均与同期基线的对比数字；
//  3. 证据在哪 —— 证据行摘要；
//  4. 接下来要谁做什么 —— 建议动作与发起人。
//
// 命中条款来源一并写进去：临床科室会问「你们按什么标准」，答不出依据的
// 核查建议没人会配合。
func BuildTicketText(req TicketRequest) string {
	var b strings.Builder

	b.WriteString("设备使用情况核查建议（内部核查用，供临床科室与设备科核对）\n")

	// 1. 哪台设备
	name := strings.TrimSpace(req.Context.DeviceName)
	if name == "" {
		name = "（台账未登记名称）"
	}
	dept := strings.TrimSpace(req.Context.DeptName)
	if dept == "" {
		dept = "（台账未登记科室）"
	}
	fmt.Fprintf(&b, "设备：%s（%s）｜厂商编号 %s｜科室 %s\n",
		strings.TrimSpace(req.AssetNo), name, strings.TrimSpace(req.DeviceCode), dept)

	// 2. 核查窗口与使用情况对比
	window := strings.TrimSpace(req.WindowStart) + " ~ " + strings.TrimSpace(req.WindowEnd)
	if req.Context.WindowDays > 0 {
		window += fmt.Sprintf("（近 %d 天）", req.Context.WindowDays)
	}
	fmt.Fprintf(&b, "核查窗口：%s\n", window)
	if req.Context.HasUsageNumbers {
		fmt.Fprintf(&b, "使用情况：近期日均 %.2f 次/天，同期基线 %.2f 次/天，阈值线 %.2f 次/天\n",
			req.Context.RecentAvg, req.Context.BaselineAvg, req.Context.ThresholdLine)
		if req.Context.CoverageDays > 0 {
			fmt.Fprintf(&b, "采样覆盖：窗口内 %d 天有流水\n", req.Context.CoverageDays)
		}
		b.WriteString("判定结论：近期使用量低于同期基线阈值线，列为闲置嫌疑，需临床科室核实实际使用情况\n")
	} else {
		b.WriteString("判定结论：按设备使用强度口径判为闲置嫌疑，需临床科室核实实际使用情况\n")
	}

	// 3. 命中条款
	clause := strings.TrimSpace(req.Context.BasisClause)
	if clause != "" {
		fmt.Fprintf(&b, "命中条款：%s（规则 %s）\n", clause, strings.TrimSpace(req.RuleID))
	} else {
		fmt.Fprintf(&b, "命中条款：规则 %s\n", strings.TrimSpace(req.RuleID))
	}

	// 4. 证据行摘要
	fmt.Fprintf(&b, "证据行：%s\n", evidenceSummary(req.EvidenceRows))

	// 5. 建议动作与发起人
	fmt.Fprintf(&b, "建议动作：%s\n", strings.TrimSpace(req.SuggestedAction))
	fmt.Fprintf(&b, "规则集版本：%s\n", strings.TrimSpace(req.RuleSetVersion))
	fmt.Fprintf(&b, "发起人：%s\n", strings.TrimSpace(req.RequestedBy))

	return b.String()
}

// evidenceSummary 证据行摘要：列前若干条并写清总数。
//
// 只列前 6 条：全量证据行可能几十上百条，整段贴进工单正文没人看；要看
// 全量的人点进判定清单与证据附页。总数一定要写 —— 不写会被当成「就这些」。
func evidenceSummary(rows []string) string {
	clean := make([]string, 0, len(rows))
	for _, r := range rows {
		r = strings.TrimSpace(r)
		if r != "" {
			clean = append(clean, r)
		}
	}
	if len(clean) == 0 {
		return "（无）"
	}
	const show = 6
	if len(clean) <= show {
		return strings.Join(clean, "、")
	}
	return fmt.Sprintf("%s 等 %d 条（完整证据见判定清单与证据附页）",
		strings.Join(clean[:show], "、"), len(clean))
}
