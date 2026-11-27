package entity

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"device-utilization-review/internal/ingest"
)

// 歧义队列 —— 命中 ≥2 条候选的流水行。
//
// 三条纪律：
//
//	① 队列里的行不并入任何设备。确认之前，它们既不属于 A 也不不属于 B ——
//	   就近合并会把两台设备的使用量混成一台，直接产出一条错误的闲置结论。
//	② 全部候选连同候选理由都留着。裁决的人得看懂「为什么是这几台」，
//	   否则「选一个」就变成了盲选。
//	③ 裁决是幂等的。同一条歧义行被重复裁决只生效一次；裁决到别的设备会被
//	   拒 —— 改判要走显式的改判流程，不靠重复点击。
//
// 队列按厂商侧设备编号聚合：一个编号往往带进来几百行流水，人在界面上
// 一次裁决就能把这批流水全接上。

// ErrAdjudicationConflict 同一个厂商编号被重复裁决到不同的设备。
var ErrAdjudicationConflict = errors.New("该厂商编号已裁决到别的设备")

// ErrAdjudicationUnknown 裁决了一个不在歧义队列里的厂商编号。
var ErrAdjudicationUnknown = errors.New("该厂商编号不在歧义队列里")

// Adjudication 一次歧义裁决（进审计链）。
type Adjudication struct {
	// VendorCode 被裁决的厂商侧设备编号。
	VendorCode string
	// AssetNo 裁决到的台账资产编号。
	AssetNo string
	// AssetName 该资产编号对应的设备名（回显用）。
	AssetName string
	// By 裁决人 —— 裁决必须能追到人。
	By string
	// At 裁决时间。
	At time.Time
	// Note 裁决理由（人话：怎么核对出来的）。
	Note string
	// MergedRows 本次真正并入的行数。重复裁决时为 0（幂等：只生效一次）。
	MergedRows int
	// AlreadyApplied 本次调用命中了既有裁决，本次没有重复并入。
	//
	// 与 MergedRows 分开是因为两件事要分开回答：「这条裁决一共并了多少行」
	// （审计链里的事实）与「我这次点了会不会再并一遍」（界面上要显示的）。
	AlreadyApplied bool
	// RowRefs 并入的行引用（证据锚点，可点回原始流水）。
	RowRefs []ingest.RowRef
}

// AmbiguityEntry 歧义队列里的一条（按厂商侧设备编号聚合）。
type AmbiguityEntry struct {
	// VendorCode 厂商侧设备编号。
	VendorCode string
	// Candidates 全部候选，连同候选理由 —— 裁决的人在界面上直接看。
	Candidates []Candidate
	// RowRefs 原始行引用（证据锚点，可点回原始流水）。
	RowRefs []ingest.RowRef
	// RowCount 这批歧义流水的总行数（可能大于 len(RowRefs)）。
	RowCount int
	// RowRefsTruncated 行引用是否被截断（超出上限时为 true）。
	RowRefsTruncated bool
	// FirstSeen / LastSeen 首次与末次见到这个编号的时点。
	FirstSeen time.Time
	LastSeen  time.Time
	// Reason 为什么进歧义队列（人话）。
	Reason string
	// Adjudication 裁决结果；未裁决为 nil。
	Adjudication *Adjudication
}

// ambiguityEntry 队列条目的内部记录（带原始行，裁决时重新解析成事实行）。
type ambiguityEntry struct {
	AmbiguityEntry
	rows []ingest.RawRow
}

// AmbiguityQueue 歧义队列。
type AmbiguityQueue struct {
	entries map[string]*ambiguityEntry
	order   []string
	// adj 已裁决记录（按厂商编号）—— 幂等与审计链都用它。
	adj map[string]Adjudication
	// merged 已经并入的行（行号锚点）—— 防止同一条歧义行被并两次。
	merged  map[string]bool
	maxRefs int
}

// NewAmbiguityQueue 建一个空的歧义队列。
//
// maxRefs 是每条目保留的证据行引用上限（<=0 用默认值）—— 证据行要能点回
// 原始流水，但一个编号带上万行时全留着会把界面撑垮。
func NewAmbiguityQueue(maxRefs int) *AmbiguityQueue {
	if maxRefs <= 0 {
		maxRefs = defaultMaxPendingRefs
	}
	return &AmbiguityQueue{
		entries: map[string]*ambiguityEntry{},
		adj:     map[string]Adjudication{},
		merged:  map[string]bool{},
		maxRefs: maxRefs,
	}
}

// Add 把一行歧义流水收进队列。
func (q *AmbiguityQueue) Add(code string, row ingest.RawRow, cands []Candidate, reason string, at time.Time) {
	if q == nil || code == "" {
		return
	}
	if q.entries == nil {
		q.entries = map[string]*ambiguityEntry{}
	}
	e, ok := q.entries[code]
	if !ok {
		e = &ambiguityEntry{}
		e.VendorCode = code
		e.Candidates = append([]Candidate(nil), cands...)
		e.Reason = reason
		e.FirstSeen = at
		q.entries[code] = e
		q.order = append(q.order, code)
	}
	e.rows = append(e.rows, row)
	e.LastSeen = at
	q.refresh(e)
}

// refresh 重算条目的行引用视图（截断到上限）。
func (q *AmbiguityQueue) refresh(e *ambiguityEntry) {
	e.RowCount = len(e.rows)
	e.RowRefs = e.RowRefs[:0]
	for i, row := range e.rows {
		if i >= q.maxRefs {
			e.RowRefsTruncated = true
			break
		}
		e.RowRefs = append(e.RowRefs,
			ingest.RowRef{Source: row.Source, Line: row.Line, RawLine: row.RawLine})
	}
}

// Entries 返回队列全部条目，按入队顺序（谁先出现谁先排 —— 与流水时间线一致）。
func (q *AmbiguityQueue) Entries() []AmbiguityEntry {
	if q == nil {
		return nil
	}
	out := make([]AmbiguityEntry, 0, len(q.order))
	for _, code := range q.order {
		e, ok := q.entries[code]
		if !ok {
			continue
		}
		out = append(out, e.AmbiguityEntry)
	}
	return out
}

// Entry 按厂商编号取队列条目。
func (q *AmbiguityQueue) Entry(code string) (AmbiguityEntry, bool) {
	if q == nil {
		return AmbiguityEntry{}, false
	}
	e, ok := q.entries[code]
	if !ok {
		return AmbiguityEntry{}, false
	}
	return e.AmbiguityEntry, true
}

// Codes 队列里的厂商编号数。
func (q *AmbiguityQueue) Codes() int {
	if q == nil {
		return 0
	}
	return len(q.entries)
}

// Rows 队列里的歧义流水总行数。
func (q *AmbiguityQueue) Rows() int {
	if q == nil {
		return 0
	}
	n := 0
	for _, e := range q.entries {
		n += len(e.rows)
	}
	return n
}

// PendingCodes 还没裁决的厂商编号数。
func (q *AmbiguityQueue) PendingCodes() int {
	if q == nil {
		return 0
	}
	n := 0
	for _, e := range q.entries {
		if e.Adjudication == nil {
			n++
		}
	}
	return n
}

// Adjudications 返回全部裁决记录（按裁决时间、厂商编号排序）。
func (q *AmbiguityQueue) Adjudications() []Adjudication {
	if q == nil {
		return nil
	}
	out := make([]Adjudication, 0, len(q.adj))
	for _, a := range q.adj {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.Before(out[j].At)
		}
		return out[i].VendorCode < out[j].VendorCode
	})
	return out
}

// Adjudication 取某个厂商编号的裁决记录。
func (q *AmbiguityQueue) Adjudication(code string) (Adjudication, bool) {
	if q == nil {
		return Adjudication{}, false
	}
	a, ok := q.adj[code]
	return a, ok
}

// Adjudicate 裁决一条歧义：把该编号的歧义行并入指定设备。
//
// 返回三样东西：裁决记录（进审计链）、本次真正并入的事实行、以及错误。
//
// 幂等：同一个编号重复裁决同一台设备，第二次返回既有裁决记录且不再并入
// （MergedRows = 0，无事实行返回）；裁决到别的设备报 ErrAdjudicationConflict。
func (q *AmbiguityQueue) Adjudicate(code, assetNo, by, note string, at time.Time) (Adjudication, []ingest.FactRow, error) {
	if q == nil {
		return Adjudication{}, nil, ErrAdjudicationUnknown
	}
	if adj, ok := q.adj[code]; ok {
		if adj.AssetNo != assetNo {
			return adj, nil, fmt.Errorf("%w：%s 已裁决到 %s", ErrAdjudicationConflict, code, adj.AssetNo)
		}
		// 幂等：本次不重复并入，但把「此前已裁决」这件事说清楚。
		applied := adj
		applied.AlreadyApplied = true
		return applied, nil, nil
	}
	e, ok := q.entries[code]
	if !ok {
		return Adjudication{}, nil, fmt.Errorf("%w：%s", ErrAdjudicationUnknown, code)
	}

	adj := Adjudication{
		VendorCode: code,
		AssetNo:    assetNo,
		By:         by,
		At:         at,
		Note:       note,
	}
	var facts []ingest.FactRow
	for _, row := range e.rows {
		key := rowRefKey(row)
		if q.merged[key] {
			continue // 这行已经并进过，不重复并
		}
		fact, skip := ingest.ParseFactRow(row)
		if skip != nil {
			continue // 这一行本身就解析不出来，不进事实行
		}
		fact.EntityKey = assetNo
		q.merged[key] = true
		adj.RowRefs = append(adj.RowRefs, fact.RowRef)
		facts = append(facts, fact)
	}
	adj.MergedRows = len(facts)
	e.Adjudication = &adj
	q.adj[code] = adj
	return adj, facts, nil
}

// setAdjudication 覆盖队列里保存的裁决记录（补设备名等补充字段时用）。
func (q *AmbiguityQueue) setAdjudication(adj Adjudication) {
	if q == nil {
		return
	}
	q.adj[adj.VendorCode] = adj
	if e, ok := q.entries[adj.VendorCode]; ok {
		saved := adj
		e.Adjudication = &saved
	}
}

// rowRefKey 行锚点：来源 + 行号。用来判「这条流水是不是已经并过了」。
func rowRefKey(row ingest.RawRow) string {
	return row.Source + ":" + itoa(row.Line)
}

// itoa 把整数转成字符串（避免为一行代码引入 strconv 依赖面）。
func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
