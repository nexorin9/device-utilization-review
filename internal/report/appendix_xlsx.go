// 证据附页的排版：把附页数据渲染成一份多表工作簿。
//
// 为什么是 xlsx 而不是多份 CSV：附页的要求是「每个命中一段」。一段就是
// 一张工作表 —— 打开一个文件，左边一列命中，点进去就是那一台设备背后的
// 原始流水行。拆成八个 CSV，评审会上要开八个窗口，还容易发错。
//
// 为什么自己写（不引第三方库）：xlsx 就是 zip + XML，本项目已有纯标准库
// 的 xlsx **读**取实现（厂商名录 roster.xlsx 就是这么读的），写一个最小
// 可用的多表写出器不引依赖、不给院内离线部署添麻烦。见 internal/xlsx。
//
// 附页与清单的对应关系落在两处，每条命中都带：
//
//   - **命中 id**：资产编号|厂商编号|规则 id|窗口起|窗口止（自然键，
//     与派单幂等键的四个输入一致）—— 三处对着看的是同一件事。
//   - **清单行号**：这条命中在月度清单里的第几条数据行。

package report

import (
	"fmt"
	"math"
	"strings"

	"device-utilization-review/internal/xlsx"
)

// 附页工作表名。
const (
	// AppendixIndexSheet 索引表名。
	AppendixIndexSheet = "附页索引"
	// appendixHitSheetPrefix 命中段工作表名的前缀（后面接序号与资产编号）。
	appendixHitSheetPrefix = "命中"
)

// 附页工作表的列宽（字符数）。
//
// 「原始行文本」那列给到 90 —— 原始行一般几十个字符，窄了要横向拖才能
// 看全；「归一后维度」给 24 够放几个维度。
var appendixColWidths = []float64{6, 18, 12, 22, 10, 10, 26, 96}

// 附页的列标题。
const (
	colSeq        = "序号"
	colTS         = "事实时间"
	colWindow     = "窗口"
	colSource     = "来源文件"
	colLine       = "原始行号"
	colValue      = "数量"
	colDims       = "归一后维度"
	colRawLine    = "原始行文本（保真不改写）"
	indexSheetCol = "工作表"
)

// AppendixSheets 把附页渲染成工作簿：一张索引表 + 每个命中一张表。
//
// 顺序固定：索引表在前，各命中段按清单顺序排 —— 同一份输入两次导出逐
// 字节一致（归档要签字，两份不一样的文件说不清哪份算数）。
func AppendixSheets(ap Appendix) []xlsx.Sheet {
	sheets := []xlsx.Sheet{appendixIndexSheet(ap)}
	for i := range ap.Hits {
		sheets = append(sheets, appendixHitSheet(ap.Hits[i], i+1))
	}
	return sheets
}

// appendixIndexSheet 索引表：一眼看清附页里有哪几段命中。
func appendixIndexSheet(ap Appendix) xlsx.Sheet {
	head := []xlsx.Cell{
		xlsx.TextCell("证据附页索引"),
		xlsx.TextCell(ap.Period),
	}
	sh := xlsx.Sheet{
		Name:      AppendixIndexSheet,
		ColWidths: appendixColWidths,
		Rows: []xlsx.Row{
			{Cells: head},
			{},
			{Cells: []xlsx.Cell{
				xlsx.HeaderCell("命中 id"),
				xlsx.HeaderCell("清单行号"),
				xlsx.HeaderCell(indexSheetCol),
				xlsx.HeaderCell("资产编号"),
				xlsx.HeaderCell("厂商编号"),
				xlsx.HeaderCell("设备名称"),
				xlsx.HeaderCell("科室"),
				xlsx.HeaderCell("结论"),
			}},
		},
	}
	for i := range ap.Hits {
		h := ap.Hits[i]
		sh.Rows = append(sh.Rows, xlsx.Row{Cells: []xlsx.Cell{
			xlsx.TextCell(h.HitID),
			xlsx.NumberCell(float64(h.ListRow)),
			xlsx.TextCell(h.SheetName),
			xlsx.TextCell(h.AssetNo),
			xlsx.TextCell(h.DeviceCode),
			xlsx.TextCell(h.Name),
			xlsx.TextCell(deptLabel(h.DeptName, h.DeptCode)),
			xlsx.TextCell(h.VerdictLabel),
		}})
	}
	return sh
}

// appendixHitSheet 一个命中段：上面是这段结论的依据，下面是原始流水行。
func appendixHitSheet(h AppendixHit, seq int) xlsx.Sheet {
	name := h.SheetName
	if name == "" {
		name = xlsx.SanitizeSheetName(fmt.Sprintf("%s%02d %s",
			appendixHitSheetPrefix, seq, h.AssetNo))
	}

	sh := xlsx.Sheet{Name: name, ColWidths: appendixColWidths}
	sh.Rows = append(sh.Rows,
		// 标题 + 三行关键信息。
		xlsx.Row{Cells: []xlsx.Cell{xlsx.HeaderCell("证据附页 · " + h.Name)}},
		xlsx.Row{Cells: []xlsx.Cell{
			xlsx.TextCell("命中 id"), xlsx.TextCell(h.HitID),
			xlsx.TextCell("清单行号"), xlsx.NumberCell(float64(h.ListRow)),
			xlsx.TextCell("期次"), xlsx.TextCell(h.Period),
			xlsx.TextCell("规则集版本"), xlsx.TextCell(ruleSetLabel(h)),
		}},
		xlsx.Row{Cells: []xlsx.Cell{
			xlsx.TextCell("资产编号"), xlsx.TextCell(h.AssetNo),
			xlsx.TextCell("厂商编号"), xlsx.TextCell(h.DeviceCode),
			xlsx.TextCell("科室"), xlsx.TextCell(deptLabel(h.DeptName, h.DeptCode)),
			xlsx.TextCell("指标"), xlsx.TextCell(h.Metric),
		}},
		xlsx.Row{Cells: []xlsx.Cell{
			xlsx.TextCell("结论"), xlsx.TextCell(h.VerdictLabel),
			xlsx.TextCell("判定依据"), xlsx.TextCell(h.BasisRule),
			xlsx.TextCell("依据条款"), xlsx.TextCell(h.BasisClauseID),
			xlsx.TextCell("处置"), xlsx.TextCell(h.Disposition),
		}},
		xlsx.Row{Cells: []xlsx.Cell{
			xlsx.TextCell("近期窗口"), xlsx.TextCell(windowLabel(h.WindowStart, h.WindowEnd)),
			xlsx.TextCell("基线窗口"), xlsx.TextCell(windowLabel(h.BaselineStart, h.BaselineEnd)),
			xlsx.TextCell("基线算法"), xlsx.TextCell(h.BaselineAlgo),
			xlsx.TextCell("闲置阈值"), xlsx.NumberCell(round4(h.Threshold)),
		}},
		xlsx.Row{Cells: []xlsx.Cell{
			xlsx.TextCell("近期日均"), xlsx.NumberCell(round4(h.RecentAvg)),
			xlsx.TextCell("基线日均"), xlsx.NumberCell(round4(h.BaselineValue)),
			xlsx.TextCell("阈值线"), xlsx.NumberCell(round4(h.BaselineValue * h.Threshold)),
			xlsx.TextCell("确认人 / 工单号"), xlsx.TextCell(handlerLabel(h)),
		}},
		xlsx.Row{Cells: []xlsx.Cell{
			xlsx.TextCell("依据出处"), xlsx.TextCell(h.BasisCitation),
		}},
		xlsx.Row{Cells: []xlsx.Cell{
			xlsx.TextCell("本段原始流水"), xlsx.NumberCell(float64(len(h.Rows))),
			xlsx.TextCell("清单列出证据"), xlsx.NumberCell(float64(h.EvidenceListed)),
			xlsx.TextCell("清单未列出"), xlsx.NumberCell(float64(h.EvidenceOmitted)),
			xlsx.TextCell("原始编码"), xlsx.TextCell(encodingsLabel(h.Encodings)),
		}},
		// 空行分隔：上面是「结论与依据」，下面是「原始流水」。
		xlsx.Row{},
		// 表头。
		xlsx.Row{Cells: []xlsx.Cell{
			xlsx.HeaderCell(colSeq),
			xlsx.HeaderCell(colTS),
			xlsx.HeaderCell(colWindow),
			xlsx.HeaderCell(colSource),
			xlsx.HeaderCell(colLine),
			xlsx.HeaderCell(colValue),
			xlsx.HeaderCell(colDims),
			xlsx.HeaderCell(colRawLine),
		}},
	)
	for _, r := range h.Rows {
		sh.Rows = append(sh.Rows, xlsx.Row{Cells: []xlsx.Cell{
			xlsx.NumberCell(float64(r.Seq)),
			xlsx.TextCell(r.TS),
			xlsx.TextCell(r.Window),
			xlsx.TextCell(r.Source),
			xlsx.NumberCell(float64(r.Line)),
			xlsx.NumberCell(round4(r.Value)),
			xlsx.TextCell(r.Dims),
			xlsx.TextCell(r.RawLine),
		}})
	}
	return sh
}

// WriteAppendixXLSX 把证据附页写成 xlsx 文件。
//
// 附页与清单是**两份文件**：清单是评审时念的表，附页是核对时翻的证据。
// 分成两个文件，评审时先看清单、有人追问再翻附页 —— 一次甩一个几十兆的
// 附页过去，评审会就变成看表会了。
func WriteAppendixXLSX(path string, ap Appendix) error {
	return xlsx.Write(path, AppendixSheets(ap))
}

// round4 把数值收敛到四位小数（与月度清单的 formatFloat 同一口径）。
//
// 不收敛的话，阈值线会写成 3.5999999999999996 —— 附页上出现这种数字，
// 看的人第一反应是「这工具算得不对」，而它其实只是浮点尾数。
func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

// deptLabel 科室标签（有名称用名称，没有就只给代码）。
func deptLabel(name, code string) string {
	switch {
	case name != "" && code != "":
		return name + "（" + code + "）"
	case name != "":
		return name
	default:
		return code
	}
}

// windowLabel 窗口标签（起 ~ 止）。
func windowLabel(start, end string) string {
	if start == "" && end == "" {
		return ""
	}
	return start + " ~ " + end
}

// ruleSetLabel 规则集版本标签。
func ruleSetLabel(h AppendixHit) string {
	if h.RuleSetID == "" && h.RuleSetVersion == "" {
		return "窄口径直算（未绑定规则集）"
	}
	return h.RuleSetID + "@" + h.RuleSetVersion
}

// handlerLabel 确认人与工单号（没人处理过时留空）。
func handlerLabel(h AppendixHit) string {
	switch {
	case h.ConfirmedBy != "" && h.TicketNo != "":
		return h.ConfirmedBy + " / " + h.TicketNo
	case h.ConfirmedBy != "":
		return h.ConfirmedBy
	default:
		return h.TicketNo
	}
}

// encodingsLabel 原始编码标签（没有就写「未标注」—— 不猜）。
func encodingsLabel(encodings []string) string {
	if len(encodings) == 0 {
		return "未标注"
	}
	return strings.Join(encodings, "、")
}

// AppendixSheetNames 列出附页的工作表名（索引表在前）。
func AppendixSheetNames(ap Appendix) []string {
	names := make([]string, 0, len(ap.Hits)+1)
	names = append(names, AppendixIndexSheet)
	for i := range ap.Hits {
		names = append(names, xlsx.SanitizeSheetName(fmt.Sprintf("%s%02d %s",
			appendixHitSheetPrefix, i+1, ap.Hits[i].AssetNo)))
	}
	return names
}

// AppendixHitSheetName 某一段的工作表名（与实际写进工作簿的一致）。
func AppendixHitSheetName(hitIndex int, assetNo string) string {
	return xlsx.SanitizeSheetName(fmt.Sprintf("%s%02d %s",
		appendixHitSheetPrefix, hitIndex, assetNo))
}
