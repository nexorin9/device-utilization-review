// 证据附页：清单给结论，附页给结论背后的原始流水行。
//
// 月度清单是一张表，一行一台设备；评审会上被追问的是「你这台凭什么说它
// 闲置」。清单上写着证据引用（文件名:行号），但引用只是**地址** —— 拿着
// 一个地址还要自己去翻原始文件，评审会上根本来不及。
//
// 附页把那些原始流水行随清单一起附上：每条命中一段（一个工作表），段里
// 是这一条结论背后**实际参与计算**的原始行，逐行给出来源文件、原始行号、
// 事实时间、数量、归一后的维度，以及**保真不改写**的原始行文本。
//
// 三条纪律：
//
//  1. **只附命中**：未闲置、数据不全不是「命中」，不进附页。附页是结论
//     的证据，不是全部数据的转储。
//  2. **被驳回的不附**：结论已经作废，再附上它的证据会让人误以为仍待
//     核对 —— 评审会上「这台为什么判闲置」和「这台已经确认在用」两件事
//     不能混在一起。
//  3. **原文保真**：原始行文本一字不改地摆出来。归一后的字段另列一栏，
//     让人能对着原文看归一做了什么 —— 编码有问题的行还要注明原始编码。

package report

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"device-utilization-review/internal/dispatch"
	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/verdict"
)

// 附页里的窗口角色标签（与证据链用同一套说法，不另造词）。
const (
	// AppendixWindowRecent 近期窗口：被判定的那一段。
	AppendixWindowRecent = verdict.WindowRecent
	// AppendixWindowBaseline 基线窗口：拿来比的那一段。
	AppendixWindowBaseline = verdict.WindowBaseline
)

// appendixDayLayout 日期格式（窗口边界都是 YYYY-MM-DD）。
const appendixDayLayout = "2006-01-02"

// AppendixOptions 附页装配参数。
type AppendixOptions struct {
	// SourceEncoding 来源文件 → 原始编码标签（utf-8 / utf-8+gb18030 / xlsx）。
	//
	// 附页要能回答「这行原文当初是怎么解出来的」：同一份厂商文件里 UTF-8
	// 与 GB18030 混编是常事，标签写清楚，看的人才知道原文有没有被改写
	// 过的可能。查不到的来源留空，不猜。
	SourceEncoding map[string]string
	// MaxRowsPerHit 每段最多展开多少行原始流水（0 = 不限）。
	//
	// 一台用了半年的设备，窗口里可能几千行；全展开的话附页会有几十兆。
	// 超出的行记在 RowsOmitted 里 —— 截断了必须说，否则看的人以为就这么多。
	MaxRowsPerHit int
	// MaxCellRunes 单个单元格最大字符数（0 = 用 DefaultMaxCellRunes）。
	MaxCellRunes int
}

// AppendixRow 附页里的一行原始流水。
type AppendixRow struct {
	// Seq 段内序号（1 起）。
	Seq int
	// Source 来源文件。
	Source string
	// Line 原始行号（1 起）。
	Line int
	// TS 事实发生时间（YYYY-MM-DD HH:mm）。
	TS string
	// Value 该行的数量。
	Value float64
	// Window 窗口角色（近期窗口 / 基线窗口）。
	Window string
	// Dims 归一后的设备维度（k=v; k2=v2）。
	Dims string
	// RawLine 原始行文本，**保真不改写**。
	RawLine string
	// Encoding 该行来源文件的原始编码标签。
	Encoding string
}

// AppendixHit 一条命中对应的一段附页。
type AppendixHit struct {
	// HitID 命中 id（自然键，见 HitIDOf）。
	HitID string
	// ListRow 这条命中在月度清单里的行号（第几条数据行，1 起）。
	ListRow int
	// SheetName 这一段对应的工作表名。
	SheetName string
	// Period 期次（YYYY-MM）。
	Period string

	// —— 这台设备是谁 ——
	DeviceCode string
	AssetNo    string
	Name       string
	Model      string
	DeptCode   string
	DeptName   string
	Metric     string

	// —— 判了什么 ——
	Verdict      string
	VerdictLabel string
	Disposition  string
	ConfirmedBy  string
	TicketNo     string

	// —— 凭什么判 ——
	BasisRule      string
	BasisClauseID  string
	BasisCitation  string
	Threshold      float64
	BaselineValue  float64
	RecentAvg      float64
	BaselineAlgo   string
	WindowStart    string
	WindowEnd      string
	BaselineStart  string
	BaselineEnd    string
	RuleSetID      string
	RuleSetVersion string

	// —— 证据条数（清单与附页的账要平）——
	// EvidenceListed 清单上列出的证据引用条数。
	EvidenceListed int
	// EvidenceOmitted 因证据条数上限没列出的条数。
	EvidenceOmitted int
	// Rows 本段展开的原始流水行。
	Rows []AppendixRow
	// RowsOmitted 因每段行数上限没展开的行数。
	RowsOmitted int
	// Encodings 本段涉及的原始编码标签（去重、按字典序）。
	Encodings []string
}

// Appendix 一整份附页。
type Appendix struct {
	// Period 期次（YYYY-MM）。
	Period string
	// Hits 各条命中的段（顺序与清单一致）。
	Hits []AppendixHit
	// SkippedNotHit 清单里有但不是命中的行数（未闲置 / 数据不全）。
	SkippedNotHit int
	// SkippedDismissed 被驳回、不进附页的命中数。
	SkippedDismissed int
	// FactsTotal 本次附页展开的原始流水行总数。
	FactsTotal int
	// RowsOmitted 因上限没展开的行数（各段合计）。
	RowsOmitted int
}

// HitIDOf 命中 id：资产编号|厂商编号|规则 id|窗口起|窗口止。
//
// 用**自然键**而不是哈希：设备科要在三个地方对着看同一件事 —— 月度清单、
// 证据附页、写回台账（派单幂等键的四个输入完全一致）。人能读懂的键比
// 一串 sha256 好用，「这台设备这一期」四个字就能定位。
func HitIDOf(r Row) string {
	return strings.Join([]string{
		r.AssetNo, r.DeviceCode, r.BasisRule, r.WindowStart, r.WindowEnd,
	}, "|")
}

// BuildAppendix 把月度清单行装配成证据附页。
//
// facts 是**本次判定实际用到**的事实行（已按 R6 排除态过滤过）。给了别的
// 集合，附页里的行就跟清单里的结论对不上 —— 那比没有附页更坏。
func BuildAppendix(rows []Row, facts []ingest.FactRow, opts AppendixOptions) Appendix {
	maxCell := opts.MaxCellRunes
	if maxCell <= 0 {
		maxCell = DefaultMaxCellRunes
	}

	// 事实行按 (实体键, 指标) 分桶：一段附页只取自己那台设备、自己那个
	// 指标的流水，不串。
	buckets := map[string][]ingest.FactRow{}
	for _, f := range facts {
		key := factBucketKey(f.EntityKey, f.Metric)
		buckets[key] = append(buckets[key], f)
	}

	ap := Appendix{}
	for i, r := range rows {
		if r.Verdict != verdict.VerdictIdle {
			// 不是命中（未闲置 / 数据不全 / 待裁决）：进清单，但不进附页。
			ap.SkippedNotHit++
			continue
		}
		if r.WriteState == dispatch.WriteStateDismissed {
			// 已驳回：结论作废，不附证据。
			ap.SkippedDismissed++
			continue
		}
		hit := hitFromRow(r, i+1)
		hit.SheetName = AppendixHitSheetName(len(ap.Hits)+1, hit.AssetNo)
		hit.Rows, hit.RowsOmitted = appendixRows(buckets[factBucketKey(r.AssetNo, r.Metric)], r, opts)
		if len(hit.Rows) > 0 {
			hit.Encodings = encodingsOf(hit.Rows)
		}
		capAppendixText(&hit, maxCell)
		ap.Hits = append(ap.Hits, hit)
		ap.FactsTotal += len(hit.Rows)
		ap.RowsOmitted += hit.RowsOmitted
	}
	if len(ap.Hits) > 0 {
		ap.Period = ap.Hits[0].Period
	}
	return ap
}

// factBucketKey 事实行分桶键（实体键 + 指标）。
func factBucketKey(entityKey, metric string) string {
	return entityKey + "|" + metric
}

// hitFromRow 从清单行装配出一段附页的表头信息。
func hitFromRow(r Row, listRow int) AppendixHit {
	return AppendixHit{
		HitID:           HitIDOf(r),
		ListRow:         listRow,
		Period:          r.Period,
		DeviceCode:      r.DeviceCode,
		AssetNo:         r.AssetNo,
		Name:            r.Name,
		Model:           r.Model,
		DeptCode:        r.DeptCode,
		DeptName:        r.DeptName,
		Metric:          r.Metric,
		Verdict:         r.Verdict,
		VerdictLabel:    r.VerdictLabel,
		Disposition:     r.Disposition,
		ConfirmedBy:     r.ConfirmedBy,
		TicketNo:        r.TicketNo,
		BasisRule:       r.BasisRule,
		BasisClauseID:   r.BasisClauseID,
		BasisCitation:   r.BasisCitation,
		Threshold:       r.Threshold,
		BaselineValue:   r.BaselineValue,
		RecentAvg:       r.RecentAvg,
		BaselineAlgo:    r.BaselineAlgorithm,
		WindowStart:     r.WindowStart,
		WindowEnd:       r.WindowEnd,
		BaselineStart:   r.BaselineWindowStart,
		BaselineEnd:     r.BaselineWindowEnd,
		RuleSetID:       r.RuleSetID,
		RuleSetVersion:  r.RuleSetVersion,
		EvidenceListed:  len(r.EvidenceRefs),
		EvidenceOmitted: r.EvidenceOmitted,
	}
}

// appendixRows 取这条命中背后的原始流水行。
//
// 窗口边界直接取清单行上的四个日期（近期起止、基线起止）—— 那四个日期
// 就是判定时用的窗口，不在这里重新推导一遍：两处各算各的，附页摊开的
// 行跟清单里的结论迟早对不上。
func appendixRows(facts []ingest.FactRow, r Row, opts AppendixOptions) ([]AppendixRow, int) {
	recentStart, err := time.Parse(appendixDayLayout, r.WindowStart)
	if err != nil {
		return nil, 0
	}
	recentEnd, err := time.Parse(appendixDayLayout, r.WindowEnd)
	if err != nil {
		return nil, 0
	}
	baseStart, err := time.Parse(appendixDayLayout, r.BaselineWindowStart)
	if err != nil {
		return nil, 0
	}
	baseEnd, err := time.Parse(appendixDayLayout, r.BaselineWindowEnd)
	if err != nil {
		return nil, 0
	}

	out := make([]AppendixRow, 0, len(facts))
	for _, f := range facts {
		d := dayOf(f.TS)
		window := ""
		switch {
		case !d.Before(recentStart) && !d.After(recentEnd):
			window = AppendixWindowRecent
		case !d.Before(baseStart) && !d.After(baseEnd):
			window = AppendixWindowBaseline
		default:
			continue
		}
		out = append(out, AppendixRow{
			Source:   f.RowRef.Source,
			Line:     f.RowRef.Line,
			TS:       f.TS.UTC().Format("2006-01-02 15:04"),
			Value:    f.Value,
			Window:   window,
			Dims:     formatDims(f.Dims),
			RawLine:  f.RowRef.RawLine,
			Encoding: opts.SourceEncoding[f.RowRef.Source],
		})
	}
	sortAppendixRows(out)

	// 每段行数上限：超出的记数，不静默丢。
	omitted := 0
	if opts.MaxRowsPerHit > 0 && len(out) > opts.MaxRowsPerHit {
		omitted = len(out) - opts.MaxRowsPerHit
		out = out[:opts.MaxRowsPerHit]
	}
	for i := range out {
		out[i].Seq = i + 1
	}
	return out, omitted
}

// sortAppendixRows 按事实时间排序；同一时刻按来源与行号，保证结果确定。
//
// 顺序与证据链一致：顺着看下来就是一条时间线，看得出「哪天开始塌的」。
func sortAppendixRows(rows []AppendixRow) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.TS != b.TS {
			return a.TS < b.TS
		}
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		return a.Line < b.Line
	})
}

// formatDims 把归一后的维度渲染成「k=v; k2=v2」。
//
// 键排序后拼接 —— 维度是 map，不排序的话同一份数据两次导出能给出两种
// 顺序，「两次导出逐字节一致」就守不住了。
func formatDims(dims map[string]string) string {
	if len(dims) == 0 {
		return ""
	}
	keys := make([]string, 0, len(dims))
	for k := range dims {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+dims[k])
	}
	return strings.Join(parts, "; ")
}

// encodingsOf 取这些行涉及的原始编码标签（去重、按字典序）。
func encodingsOf(rows []AppendixRow) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, r := range rows {
		if r.Encoding == "" {
			continue
		}
		if seen[r.Encoding] {
			continue
		}
		seen[r.Encoding] = true
		out = append(out, r.Encoding)
	}
	sort.Strings(out)
	return out
}

// capAppendixText 把附页里的自由文本裁到单元格长度上限内。
//
// 原始行文本**不裁**：裁了就对不回原始行，等于把「保真」这条纪律废了。
// 超长的是设备名、依据出处这类自由文本 —— 那些裁断了也不影响核对。
func capAppendixText(hit *AppendixHit, maxCell int) {
	if maxCell <= 0 || hit == nil {
		return
	}
	hit.Name = capText(hit.Name, maxCell)
	hit.Model = capText(hit.Model, maxCell)
	hit.BasisCitation = capText(hit.BasisCitation, maxCell)
	hit.ConfirmedBy = capText(hit.ConfirmedBy, maxCell)
	hit.TicketNo = capText(hit.TicketNo, maxCell)
	for i := range hit.Rows {
		hit.Rows[i].Dims = capText(hit.Rows[i].Dims, maxCell)
	}
}

// dayOf 取 UTC 自然日（与判定里的窗口切分同一口径）。
func dayOf(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

// Summary 附页摘要：交材料时口头汇报用。
type AppendixSummary struct {
	// Hits 命中段数。
	Hits int
	// Facts 展开的原始流水行总数。
	Facts int
	// Omitted 因上限没展开的行数。
	Omitted int
	// NotHit 清单里有但不是命中的行数。
	NotHit int
	// Dismissed 被驳回没进附页的命中数。
	Dismissed int
	// Sheets 工作表数（索引表 + 每命中一段）。
	Sheets int
}

// SummarizeAppendix 汇总附页口径。
func SummarizeAppendix(ap Appendix) AppendixSummary {
	return AppendixSummary{
		Hits:      len(ap.Hits),
		Facts:     ap.FactsTotal,
		Omitted:   ap.RowsOmitted,
		NotHit:    ap.SkippedNotHit,
		Dismissed: ap.SkippedDismissed,
		Sheets:    len(ap.Hits) + 1,
	}
}

// String 把附页摘要渲染成一行行中文（命令行打印用）。
func (s AppendixSummary) String() string {
	return strings.Join([]string{
		fmt.Sprintf("附页 %d 段（命中 %d 台）｜展开原始流水 %d 行", s.Sheets, s.Hits, s.Facts),
		fmt.Sprintf("不进附页：非命中 %d 行 / 已驳回 %d 条", s.NotHit, s.Dismissed),
	}, "\n")
}
