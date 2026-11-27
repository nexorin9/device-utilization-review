package verdict

// 证据链：一条判定凭什么成立，指回原始流水行。
//
// 「这台设备到底用没在用」这句话要能被复核，前提是结论能指回**原始行**：
// 哪一行流水、哪个时间点、那个数是多少。指不回去的结论在科室那边就是
// 「设备科说它闲置」，只能申诉，没人能核。
//
// 三条纪律：
//
//  1. **按时间序**。证据链按事实时间排列，不按文件名或读取顺序 ——
//     设备科顺着看下来就是一条时间线，看得出「哪天开始塌的」。
//  2. **去重**。同一件事被重复投递、重复导入时只能算一条；重复列出来
//     会让人以为「同一件事发生了两次」。合并掉的条数要报出来（Deduped），
//     不然看着像凭空少了几行。
//  3. **上限可配、截断要标**。证据列太多界面撑不住，但截断了不能不说 ——
//     清单上要写明「还有 N 行没列出来」，否则看的人以为就这么多。

import (
	"sort"
	"strconv"

	"device-utilization-review/internal/ingest"
)

// 证据行在本次判定里的角色。
const (
	// WindowRecent 近期窗口：被判定的那一段。
	WindowRecent = "近期窗口"
	// WindowBaseline 基线窗口：拿来比的那一段。
	WindowBaseline = "基线窗口"
	// WindowPending 歧义未裁决：还没并入任何设备的原始行。
	WindowPending = "待裁决"
)

// DefaultMaxEvidence 每条判定默认最多列出的证据行数。
const DefaultMaxEvidence = 8

// EvidenceItem 证据链上的一条：原始流水行 + 它在本次判定里的角色。
//
// RowRef 三个字段原样留着（来源 / 行号 / 原始行文本），界面点回原始行、
// 导出附页贴原文都用得上 —— 原始行文本保真不改写，人工核对时看到的
// 就是厂商投递的那一行。
type EvidenceItem struct {
	// Source 来源标识：文件名（文件投递）或接口标识（HTTP 接入）。
	Source string
	// Line 原始行号（1 起）；接口接入时为片段序号。
	Line int
	// RawLine 原始行文本，保真不改写。
	RawLine string
	// TS 事实发生时间（UTC 毫秒）。
	TS int64
	// Value 该行的量值。
	Value float64
	// Window 这行属于哪个窗口（近期 / 基线 / 待裁决）。
	Window string
}

// Ref 渲染成 "文件名:行号"，可直接贴进工单文案与清单。
func (e EvidenceItem) Ref() string {
	return e.Source + ":" + strconv.Itoa(e.Line)
}

// EvidenceChain 一条判定的证据链。
type EvidenceChain struct {
	// Items 证据行（按时间序；同一时刻按来源与行号）。
	Items []EvidenceItem
	// Truncated 因超出上限而没列出的条数。
	Truncated int
	// Deduped 因同一事实重复投递而被合并掉的条数。
	Deduped int
	// Candidates 候选行总数（去重前）。
	Candidates int
}

// Refs 把证据链渲染成 "文件名:行号" 列表。
func (c EvidenceChain) Refs() []string {
	if len(c.Items) == 0 {
		return nil
	}
	out := make([]string, 0, len(c.Items))
	for _, it := range c.Items {
		out = append(out, it.Ref())
	}
	return out
}

// BuildEvidence 构建一条判定的证据链。
//
// 候选是近期窗口与基线窗口两段流水；处理顺序：
//
//	去重（同一事实只算一次） → 按时间排序 → 分窗口配额取样 → 合并后再按时间排序
//
// 分窗口配额是为了两段都不丢：只按时间取最近的 N 行，基线段会被近期段
// 整段挤掉 —— 而「跟哪一段比」恰恰是设备科最会追问的一句。配额按窗口各
// 留一半（某一段为空时配额让给另一段），各段取**最新的**若干行：基线段
// 取最新的一段，紧邻近期段，拼起来就是一条连续的时间线。
//
// 去重的键与事实库幂等键一致：实体键 + 指标 + 事实时间 + 来源。同一份
// 投递重复导入时，那几行会被合并成一条，并计入 Deduped。
func BuildEvidence(recent, baseline []ingest.FactRow, max int) EvidenceChain {
	if max <= 0 {
		max = DefaultMaxEvidence
	}
	recentItems, recentDeduped := dedupFacts(recent, WindowRecent)
	baselineItems, baselineDeduped := dedupFacts(baseline, WindowBaseline)
	chain := EvidenceChain{
		Candidates: len(recent) + len(baseline),
		Deduped:    recentDeduped + baselineDeduped,
	}

	// 分窗口配额。
	recentQuota := max / 2
	baselineQuota := max - recentQuota
	if len(recentItems) == 0 {
		recentQuota = 0
	} else if recentQuota < 1 {
		recentQuota = 1
	}
	if len(baselineItems) == 0 {
		baselineQuota = 0
	} else if baselineQuota < 1 {
		baselineQuota = 1
	}
	if recentQuota+baselineQuota > max {
		over := recentQuota + baselineQuota - max
		if baselineQuota-over >= 1 {
			baselineQuota -= over
		} else {
			recentQuota = max - baselineQuota
		}
	}

	picked := make([]EvidenceItem, 0, max)
	picked = append(picked, tailItems(recentItems, recentQuota)...)
	picked = append(picked, tailItems(baselineItems, baselineQuota)...)

	// 合并后再去一次重（同一行理论上不会跨窗口，但两段各取一次仍可能撞上），
	// 然后按时间序排 —— 证据链读下来就是一条时间线。
	merged := dedupItemsByItem(picked)
	sortItems(merged)
	chain.Truncated = len(recentItems) + len(baselineItems) - len(merged)
	if chain.Truncated < 0 {
		chain.Truncated = 0
	}
	if len(merged) > max {
		chain.Truncated += len(merged) - max
		merged = merged[:max]
	}
	chain.Items = merged
	return chain
}

// EvidenceFromRowRefs 用一组行引用造证据链（歧义未裁决的情形用）。
//
// 这批行还没并入任何设备，时间与量值未知 —— 所以只带来源、行号与原始行文本。
// 排序按行号：歧义队列里的行本来就没有可靠时间序，行号是唯一的先后依据。
func EvidenceFromRowRefs(refs []ingest.RowRef, window string) []EvidenceItem {
	out := make([]EvidenceItem, 0, len(refs))
	for _, r := range refs {
		out = append(out, EvidenceItem{
			Source:  r.Source,
			Line:    r.Line,
			RawLine: r.RawLine,
			Window:  window,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Source != out[j].Source {
			return out[i].Source < out[j].Source
		}
		return out[i].Line < out[j].Line
	})
	return dedupItemsByItem(out)
}

// dedupFacts 把事实行去重成证据项，返回（去重后的行，合并掉的条数）。
//
// 去重键与事实库的幂等键一致：实体键 + 指标 + 事实时间 + 来源。
func dedupFacts(facts []ingest.FactRow, window string) ([]EvidenceItem, int) {
	out := make([]EvidenceItem, 0, len(facts))
	seen := make(map[string]bool, len(facts))
	deduped := 0
	for _, f := range facts {
		key := factKey(f)
		if seen[key] {
			deduped++
			continue
		}
		seen[key] = true
		out = append(out, EvidenceItem{
			Source:  f.RowRef.Source,
			Line:    f.RowRef.Line,
			RawLine: f.RowRef.RawLine,
			TS:      f.TS.UnixMilli(),
			Value:   f.Value,
			Window:  window,
		})
	}
	sortItems(out)
	return out, deduped
}

// factKey 事实身份键：实体键 + 指标 + 事实时间 + 来源。
//
// 与 internal/store 的幂等键同一套口径 —— 同一件事在库里只算一条，
// 在证据链里也只能列一次。
func factKey(f ingest.FactRow) string {
	return f.EntityKey + "|" + f.Metric + "|" +
		strconv.FormatInt(f.TS.UnixMilli(), 10) + "|" + f.Source
}

// dedupItemsByItem 按「来源 + 行号」去重（同一行只保留第一条）。
func dedupItemsByItem(items []EvidenceItem) []EvidenceItem {
	seen := make(map[string]bool, len(items))
	out := make([]EvidenceItem, 0, len(items))
	for _, it := range items {
		key := it.Source + ":" + strconv.Itoa(it.Line)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, it)
	}
	return out
}

// sortItems 按时间序排；同一时刻按来源与行号排，保证结果确定。
func sortItems(items []EvidenceItem) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.TS != b.TS {
			return a.TS < b.TS
		}
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		return a.Line < b.Line
	})
}

// tailItems 取最后 n 条（最新的 n 条）；n <= 0 返回空。
func tailItems(items []EvidenceItem, n int) []EvidenceItem {
	if n <= 0 || len(items) == 0 {
		return nil
	}
	if n >= len(items) {
		out := make([]EvidenceItem, len(items))
		copy(out, items)
		return out
	}
	out := make([]EvidenceItem, n)
	copy(out, items[len(items)-n:])
	return out
}
