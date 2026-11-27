// Package report 导出月度《设备使用情况与闲置设备清单》。
//
// 这份清单是设备科每月要交的东西：评审会上拿着它逐行讲「这台设备为什么
// 判闲置」。因此两条要求是硬的：
//
//  1. **每行带证据引用**：拿到清单的人能点回原始流水行。清单上写着「闲置」
//     而点不回原始流水，评审会上第一句就会是「你怎么知道这台设备没在用」。
//  2. **导出可复现**：同一份输入 + 同一版规则口径，两次导出逐字节一致。
//     月度清单要归档、要签字；两次跑出两个不一样的文件，说不清哪份算数。
//
// 导出格式：UTF-8 + BOM（Excel 打开中文不乱码）、CRLF 行尾、表头顺序固定。
//
// 与既有产物的分工：internal/verdict 的判定清单（reports/verdicts.csv）是
// 给机器看的判定明细，列多且全是英文列名；本包的月度清单是给**人**看的
// 交付件 —— 设备名称、科室、结论中文、确认人、工单号都在表上，一眼能念。
package report

import (
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"device-utilization-review/internal/dispatch"
	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/verdict"
)

// 导出格式常量。
const (
	// UTF8BOM Excel 认这个头才按 UTF-8 解码；没有它，中文名在 Excel 里
	// 是一串乱码，而且乱得很隐蔽 —— 双击打开看不出问题，复制到别的表里
	// 才炸。
	UTF8BOM = "\xEF\xBB\xBF"

	// DefaultMaxCellRunes 单个单元格的最大字符数。
	//
	// Excel 的单元格上限是 32767 个字符。超限时 Excel 打开会提示「文件已
	// 损坏」或者直接截断 —— 一份打不开的月度清单等于没有清单。留一点余量
	// 给截断标记。
	DefaultMaxCellRunes = 32000

	// TruncationMarker 单元格被截断时加的尾标。
	TruncationMarker = "…（已截断）"
)

// 处置状态（写回状态机在产品侧留下的状态）。
//
// 这套取值与 internal/dispatch 的写回状态机一一对应：清单上的处置列回答
// 「这一行进了清单之后，设备科处理到哪一步了」。
const (
	// DispositionNone 没人处理过（还没登记进写回台账）。
	DispositionNone = "无人处理"
	// DispositionPending 已命中、待人工确认。
	DispositionPending = "待确认"
	// DispositionConfirmed 人工已确认、待派单。
	DispositionConfirmed = "已确认待派单"
	// DispositionDispatched 工单已派出。
	DispositionDispatched = "已派单"
	// DispositionReverted 已撤回。
	DispositionReverted = "已撤回"
	// DispositionDismissed 已驳回（旁路：没派单、没写台账）。
	DispositionDismissed = "已驳回"
)

// Header 月度清单的表头（顺序固定，便于逐月对比）。
//
// 列分四组，从左到右依次是「**这台设备是谁**」「**判了什么**」「**凭什么
// 判**」「**处理到哪一步**」。这个顺序是给评审会上从左往右念的人用的：
// 先认出设备，再听结论，再问依据，最后看谁确认的、有没有派单。
var Header = []string{
	// —— 这台设备是谁 ——
	"period",
	"device_code",
	"asset_no",
	"device_name",
	"model",
	"dept_code",
	"dept_name",
	// —— 判了什么 ——
	"metric",
	"verdict",
	"verdict_label",
	"reason",
	"recent_avg",
	"baseline_value",
	"threshold",
	"baseline_algorithm",
	"window_start",
	"window_end",
	"baseline_window_start",
	"baseline_window_end",
	// —— 凭什么判 ——
	"basis_rule",
	"basis_clause_id",
	"basis_source",
	"basis_citation",
	"evidence_count",
	"evidence_refs",
	"evidence_omitted",
	// —— 处理到哪一步 ——
	"write_state",
	"disposition",
	"confirmed_by",
	"ticket_no",
	"dismiss_reason",
	// —— 哪一版口径 ——
	"rule_set_id",
	"rule_set_version",
	"baseline_version",
	"completeness",
	"incomplete_label",
}

// AssetLookup 台账查询接口（资产编号 → 台账行）。
//
// 只取三样东西：设备名称、型号、科室。清单上其余信息都来自判定本身。
// 做成接口而不是直接收 *entity.Ledger，是为了导出不依赖台账的存储实现 ——
// 判定清单可以被别处算出来再导出。
type AssetLookup interface {
	// Asset 按资产编号取台账行；查不到时返回 false。
	Asset(assetNo string) (entity.Asset, bool)
}

// Options 导出参数。
type Options struct {
	// Period 期次（YYYY-MM）。留空则按判定窗口的结束日推导。
	Period string
	// DeptNames 科室代码 → 科室名称。没有这张表时科室列留空，只给代码。
	DeptNames map[string]string
	// WriteStates 写回台账记录：用来把确认人、工单号、处置状态并到清单上。
	//
	// 按幂等键（设备编号|规则|窗口起止）匹配 —— 与派单、驳回用的是同一把
	// 钥匙，不另造一套口径。
	WriteStates []dispatch.WriteRecord
	// MaxCellRunes 单个单元格最大字符数；0 时用 DefaultMaxCellRunes。
	MaxCellRunes int
}

// Row 月度清单的一行。
type Row struct {
	// Period 期次（YYYY-MM）。
	Period string
	// DeviceCode 厂商侧设备编号。
	DeviceCode string
	// AssetNo 资产编号（权威实体键）。
	AssetNo string
	// Name 设备名称。
	Name string
	// Model 型号。
	Model string
	// DeptCode 科室代码。
	DeptCode string
	// DeptName 科室名称（没有映射时为空）。
	DeptName string
	// Metric 指标名。
	Metric string
	// Verdict 结论（idle / not_idle / insufficient_data / ambiguous）。
	Verdict string
	// VerdictLabel 结论中文标签。
	VerdictLabel string
	// Reason 结论说明。
	Reason string
	// RecentAvg 近期日均使用量。
	RecentAvg float64
	// BaselineValue 同期基线日均。
	BaselineValue float64
	// Threshold 闲置阈值比例。
	Threshold float64
	// BaselineAlgorithm 基线算法。
	BaselineAlgorithm string
	// WindowStart 近期窗口起（YYYY-MM-DD）。
	WindowStart string
	// WindowEnd 近期窗口止（YYYY-MM-DD）。
	WindowEnd string
	// BaselineWindowStart 基线窗口起。
	BaselineWindowStart string
	// BaselineWindowEnd 基线窗口止。
	BaselineWindowEnd string
	// BasisRule 命中规则 id。
	BasisRule string
	// BasisClauseID 命中条款号（R1–R7）。
	BasisClauseID string
	// BasisSource 依据来源分类。
	BasisSource string
	// BasisCitation 依据出处（文件 + 文号 + 条款定位）。
	BasisCitation string
	// EvidenceCount 证据行总数（列出的 + 没列出的）。
	EvidenceCount int
	// EvidenceRefs 证据行引用（文件名:行号）。
	EvidenceRefs []string
	// EvidenceOmitted 因单元格长度上限没列出的证据行数。
	EvidenceOmitted int
	// WriteState 产品侧写回状态机状态（hit_pending / confirmed /
	// dispatched / reverted / dismissed；没人处理过时为空）。
	WriteState string
	// Disposition 处置状态中文。
	Disposition string
	// ConfirmedBy 确认人。
	ConfirmedBy string
	// TicketNo ITSM 工单号。
	TicketNo string
	// DismissReason 驳回原因（被驳回时才有）。
	DismissReason string
	// RuleSetID 规则集 id。
	RuleSetID string
	// RuleSetVersion 规则集版本号。
	RuleSetVersion string
	// BaselineVersion 基线口径版本号。
	BaselineVersion string
	// Completeness 数据完备度结论（complete / incomplete）。
	Completeness string
	// IncompleteLabel 数据不完备的原因标签。
	IncompleteLabel string
}

// Build 把判定装配成月度清单行。
//
// 三条纪律：
//
//  1. **排序确定**：按（资产编号, 厂商编号, 规则 id, 窗口）排。同样的输入
//     必须给出同样的顺序 —— 两次导出逐字节一致是硬要求。
//  2. **不塞运行时刻**：清单里没有「导出时间」这一列。期次由窗口结束日
//     推导，是口径的一部分，不是跑批的时刻。
//  3. **结论与处置分开**：verdict 说「判了什么」，disposition 说「人处理到
//     哪一步」。两件事混在一列里，就会出现「已驳回」被读成「没处理」。
func Build(vs []verdict.Verdict, assets AssetLookup, opts Options) []Row {
	maxCell := opts.MaxCellRunes
	if maxCell <= 0 {
		maxCell = DefaultMaxCellRunes
	}
	states := indexWriteStates(opts.WriteStates)

	rows := make([]Row, 0, len(vs))
	for _, v := range vs {
		row := Row{
			Period:              strings.TrimSpace(opts.Period),
			DeviceCode:          v.DeviceCode,
			AssetNo:             v.AssetNo,
			Metric:              v.Metric,
			Verdict:             v.Verdict,
			VerdictLabel:        VerdictLabel(v.Verdict),
			Reason:              v.Reason,
			RecentAvg:           v.RecentAvg,
			BaselineValue:       v.BaselineValue,
			Threshold:           v.BasisThreshold,
			BaselineAlgorithm:   v.BaselineAlgo,
			WindowStart:         v.Window.Start,
			WindowEnd:           v.Window.End,
			BaselineWindowStart: v.Window.BaselineStart,
			BaselineWindowEnd:   v.Window.BaselineEnd,
			BasisRule:           v.BasisRule,
			BasisClauseID:       v.Basis.ID,
			BasisSource:         v.Basis.Source,
			BasisCitation:       v.Basis.Citation,
			EvidenceRefs:        append([]string(nil), v.EvidenceRowRefs...),
			RuleSetID:           v.RuleSetID,
			RuleSetVersion:      v.RuleSetVersion,
			BaselineVersion:     v.BaselineVersion,
			Completeness:        v.Completeness,
			IncompleteLabel:     v.IncompleteLabel,
		}
		row.EvidenceCount = len(row.EvidenceRefs) + v.EvidenceTruncated
		// 判定引擎按证据条数上限截掉的那部分，先记进「没列出的条数」。
		// 这样清单上的账始终是平的：**列出的 + 没列出的 = 证据总数**。
		row.EvidenceOmitted = v.EvidenceTruncated

		// 台账信息：名称、型号、科室。
		if assets != nil && v.AssetNo != "" {
			if asset, ok := assets.Asset(v.AssetNo); ok {
				row.Name = asset.Name
				row.Model = asset.Model
				row.DeptCode = asset.DeptCode
			}
		}
		if row.DeptCode == "" {
			row.DeptCode = v.DeptCode
		}
		if name, ok := opts.DeptNames[row.DeptCode]; ok {
			row.DeptName = name
		}

		// 处置状态：按幂等键并上写回台账里的记录。
		row.WriteState = ""
		row.Disposition = DispositionNone
		if rec, ok := lookupWriteState(states, v); ok {
			row.WriteState = rec.State
			row.Disposition = DispositionOf(rec.State)
			row.ConfirmedBy = rec.ConfirmedBy
			row.TicketNo = rec.TicketNo
			row.DismissReason = rec.DismissReason
		}
		rows = append(rows, row)
	}

	sortRows(rows)
	fillPeriod(rows, opts.Period)
	capEvidence(rows, maxCell)
	capTextCells(rows, maxCell)
	return rows
}

// sortRows 按（资产编号, 厂商编号, 规则 id, 窗口起, 窗口止）排序。
//
// 键要足够全：同一台设备可能命中多条规则（不同口径版本、不同窗口），
// 只按资产编号排的话，相对顺序取决于输入顺序 —— 那就不是可复现的。
func sortRows(rows []Row) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.AssetNo != b.AssetNo {
			return a.AssetNo < b.AssetNo
		}
		if a.DeviceCode != b.DeviceCode {
			return a.DeviceCode < b.DeviceCode
		}
		if a.BasisRule != b.BasisRule {
			return a.BasisRule < b.BasisRule
		}
		if a.WindowStart != b.WindowStart {
			return a.WindowStart < b.WindowStart
		}
		return a.WindowEnd < b.WindowEnd
	})
}

// fillPeriod 定稿期次：给了就用给的，没给就按窗口结束日推导。
//
// 推导口径取**最晚**的窗口结束日：一份清单覆盖多台设备时，它们的窗口
// 可能差一天（最后一台设备少投了一天流水）。取最晚的那个，期次与清单
// 覆盖的那一段对得上。
func fillPeriod(rows []Row, given string) {
	given = strings.TrimSpace(given)
	if given != "" {
		for i := range rows {
			rows[i].Period = given
		}
		return
	}
	latest := ""
	for _, r := range rows {
		if r.WindowEnd > latest {
			latest = r.WindowEnd
		}
	}
	if len(latest) < 7 {
		return
	}
	period := latest[:7]
	for i := range rows {
		rows[i].Period = period
	}
}

// capEvidence 按单元格长度上限裁剪证据引用。
//
// 裁的是**条数**不是字符：一条证据引用是「文件名:行号」，从中间切断会
// 得到一个指不回任何原始行的半截引用 —— 比少列几条糟得多。被裁掉的条数
// 记在 evidence_omitted 里，看的人知道「表上还有没列全的」。
//
// 加上判定引擎按条数上限先截掉的那部分，全表的账始终是平的：
// **列出的条数 + evidence_omitted = evidence_count**。
func capEvidence(rows []Row, maxCell int) {
	for i := range rows {
		refs := rows[i].EvidenceRefs
		if len(refs) == 0 {
			continue
		}
		kept := len(refs)
		for kept > 0 && len(strings.Join(refs[:kept], " ")) > maxCell {
			kept--
		}
		rows[i].EvidenceOmitted += len(refs) - kept
		rows[i].EvidenceRefs = refs[:kept]
	}
}

// capTextCells 把自由文本单元格限制在长度上限内。
//
// 截断只发生在自由文本上（依据出处、结论说明、驳回原因、设备名称…）。
// 证据引用不走这条路 —— 它按条裁，见 capEvidence：半截的「文件名:行号」
// 指不回任何原始行，比少列几条糟得多。
func capTextCells(rows []Row, maxCell int) {
	for i := range rows {
		rows[i].Name = capText(rows[i].Name, maxCell)
		rows[i].Model = capText(rows[i].Model, maxCell)
		rows[i].Reason = capText(rows[i].Reason, maxCell)
		rows[i].BasisCitation = capText(rows[i].BasisCitation, maxCell)
		rows[i].DismissReason = capText(rows[i].DismissReason, maxCell)
		rows[i].ConfirmedBy = capText(rows[i].ConfirmedBy, maxCell)
		rows[i].TicketNo = capText(rows[i].TicketNo, maxCell)
	}
}

// capText 把一段文本裁到上限内，超出时留尾标。
func capText(s string, maxCell int) string {
	if maxCell <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= maxCell {
		return s
	}
	keep := maxCell - len([]rune(TruncationMarker))
	if keep < 0 {
		keep = 0
	}
	return string(r[:keep]) + TruncationMarker
}

// indexWriteStates 把写回台账记录按幂等键索引。
func indexWriteStates(recs []dispatch.WriteRecord) map[string]dispatch.WriteRecord {
	if len(recs) == 0 {
		return nil
	}
	out := make(map[string]dispatch.WriteRecord, len(recs))
	for _, rec := range recs {
		key := strings.TrimSpace(rec.IdempotencyKey)
		if key == "" {
			continue
		}
		out[key] = rec
	}
	return out
}

// lookupWriteState 按判定算出幂等键，再取写回台账里的对应记录。
//
// 键的四个输入（设备编号 / 规则 id / 窗口起止）与派单、驳回时用的是同一
// 套 —— 清单上并进来的「确认人」「工单号」因此一定对应同一件事。
func lookupWriteState(states map[string]dispatch.WriteRecord, v verdict.Verdict) (dispatch.WriteRecord, bool) {
	if len(states) == 0 {
		return dispatch.WriteRecord{}, false
	}
	key, err := dispatch.IdempotencyKey(dispatch.KeyInput{
		DeviceCode:  v.DeviceCode,
		RuleID:      v.BasisRule,
		WindowStart: v.Window.Start,
		WindowEnd:   v.Window.End,
	})
	if err != nil {
		// 算不出键 = 这条判定的四个输入不齐（没有规则 id 或没有窗口）。
		// 它本来就不可能被确认过，按「没人处理」处理，不猜。
		return dispatch.WriteRecord{}, false
	}
	rec, ok := states[key]
	return rec, ok
}

// VerdictLabel 结论的中文标签。
func VerdictLabel(verdictCode string) string {
	switch verdictCode {
	case verdict.VerdictIdle:
		return "闲置嫌疑（待人工确认）"
	case verdict.VerdictNotIdle:
		return "使用强度正常"
	case verdict.VerdictInsufficientData:
		return "数据不全（不出闲置结论）"
	case verdict.VerdictAmbiguous:
		return "待裁决（实体绑定歧义）"
	default:
		return verdictCode
	}
}

// DispositionOf 写回状态 → 处置状态中文。
func DispositionOf(state string) string {
	switch state {
	case dispatch.WriteStateHitPending:
		return DispositionPending
	case dispatch.WriteStateConfirmed:
		return DispositionConfirmed
	case dispatch.WriteStateDispatched:
		return DispositionDispatched
	case dispatch.WriteStateReverted:
		return DispositionReverted
	case dispatch.WriteStateDismissed:
		return DispositionDismissed
	default:
		return DispositionNone
	}
}

// WriteCSV 把月度清单写成 CSV（BOM + UTF-8 + CRLF）。
//
// 目录不存在时自动建 —— 导出目录来自配置，设备科换台机器就能跑。
func WriteCSV(path string, rows []Row) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("建导出目录 %s: %w", dir, err)
		}
	}
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("建清单文件 %s: %w", path, err)
	}
	defer f.Close()
	if err := WriteCSVTo(f, rows); err != nil {
		return fmt.Errorf("写清单文件 %s: %w", path, err)
	}
	return nil
}

// WriteCSVTo 把月度清单写到任意输出流。
//
// 表头永远先写一行：结果为空时文件只有表头，Excel 双击打开是一张空表
// （列名齐全），而不是「打不开」或「0 字节」。空的月度清单也是一份材料 ——
// 它说明这一期没有设备被判定闲置。
func WriteCSVTo(w io.Writer, rows []Row) error {
	if _, err := io.WriteString(w, UTF8BOM); err != nil {
		return err
	}
	cw := csv.NewWriter(w)
	cw.UseCRLF = true
	if err := cw.Write(Header); err != nil {
		return err
	}
	for _, r := range rows {
		if err := cw.Write(r.record()); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// record 把一行渲染成 CSV 记录（列序与 Header 一一对应）。
//
// 数值一律固定小数位：同一份输入两次导出必须逐字节一致，浮点的默认
// 格式化会随舍入策略抖出不同字面量。
func (r Row) record() []string {
	return []string{
		r.Period,
		r.DeviceCode,
		r.AssetNo,
		r.Name,
		r.Model,
		r.DeptCode,
		r.DeptName,
		r.Metric,
		r.Verdict,
		r.VerdictLabel,
		r.Reason,
		formatFloat(r.RecentAvg),
		formatFloat(r.BaselineValue),
		formatFloat(r.Threshold),
		r.BaselineAlgorithm,
		r.WindowStart,
		r.WindowEnd,
		r.BaselineWindowStart,
		r.BaselineWindowEnd,
		r.BasisRule,
		r.BasisClauseID,
		r.BasisSource,
		r.BasisCitation,
		strconv.Itoa(r.EvidenceCount),
		strings.Join(r.EvidenceRefs, " "),
		strconv.Itoa(r.EvidenceOmitted),
		r.WriteState,
		r.Disposition,
		r.ConfirmedBy,
		r.TicketNo,
		r.DismissReason,
		r.RuleSetID,
		r.RuleSetVersion,
		r.BaselineVersion,
		r.Completeness,
		r.IncompleteLabel,
	}
}

// formatFloat 固定小数位（与 internal/verdict 同一口径）。
func formatFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', 4, 64)
}

// Summary 月度清单的摘要：交材料时口头汇报用。
type Summary struct {
	// Rows 总行数。
	Rows int
	// ByVerdict 各结论的台数。
	ByVerdict map[string]int
	// ByDisposition 各处置状态的台数。
	ByDisposition map[string]int
	// Idle 闲置嫌疑台数。
	Idle int
	// InsufficientData 数据不全台数。
	InsufficientData int
	// Dismissed 已驳回台数。
	Dismissed int
	// Dispatched 已派单台数。
	Dispatched int
	// EvidenceTotal 证据引用总条数。
	EvidenceTotal int
}

// Summarize 汇总清单各口径的计数。
func Summarize(rows []Row) Summary {
	s := Summary{
		Rows:          len(rows),
		ByVerdict:     map[string]int{},
		ByDisposition: map[string]int{},
	}
	for _, r := range rows {
		s.ByVerdict[r.Verdict]++
		disp := r.Disposition
		if disp == "" {
			disp = DispositionNone
		}
		s.ByDisposition[disp]++
		switch r.Verdict {
		case verdict.VerdictIdle:
			s.Idle++
		case verdict.VerdictInsufficientData:
			s.InsufficientData++
		}
		switch r.WriteState {
		case dispatch.WriteStateDismissed:
			s.Dismissed++
		case dispatch.WriteStateDispatched:
			s.Dispatched++
		}
		s.EvidenceTotal += len(r.EvidenceRefs)
	}
	return s
}

// String 把摘要渲染成一行行中文（命令行打印用）。
func (s Summary) String() string {
	lines := []string{
		fmt.Sprintf("清单 %d 行：闲置嫌疑 %d / 数据不全 %d", s.Rows, s.Idle, s.InsufficientData),
		fmt.Sprintf("处置：已派单 %d / 已驳回 %d / 其余 %d",
			s.Dispatched, s.Dismissed, s.Rows-s.Dispatched-s.Dismissed),
		fmt.Sprintf("证据引用共 %d 条", s.EvidenceTotal),
	}
	return strings.Join(lines, "\n")
}
