package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"device-utilization-review/internal/errcode"
)

// 键冲突的处置状态。
const (
	// ConflictPending 待人工裁决。
	ConflictPending = "pending"
	// ConflictResolved 已裁决（保留在队列里，不删 —— 冲突本身是留痕）。
	ConflictResolved = "resolved"
)

// 冲突的种类。
const (
	// ConflictKindKeyConflict 同一把幂等键上出现内容不同的派单请求。
	//
	// 老条目没有这个字段（空串），按这一类读 —— 加字段不改老文件的读法。
	ConflictKindKeyConflict = "key_conflict"
	// ConflictKindRejected 上游明确拒绝这张工单（HTTP 422）。
	ConflictKindRejected = "ticket_rejected"
	// ConflictKindAssetWriteConflict 台账被他人改动（HTTP 409）。
	//
	// 与前两类不同：这一类**不是**两把锁开同一扇门，而是「我以为这台设备
	// 是闲置、那边已经改成返修了」。条目带 ExpectedStatus（本地期望状态）
	// 与 RemoteStatus（远端当前状态），界面上并排显示，等设备科裁决。
	ConflictKindAssetWriteConflict = "asset_write_conflict"
)

// conflictFileVersion 冲突队列文件格式版本。
const conflictFileVersion = 1

// Conflict 一条键冲突。
//
// 冲突是**业务事件**，不是程序错误：同一个幂等键上出现了两份内容不同的
// 派单请求，说明口径变了、或者有人在两次确认之间改了结论。程序不替人
// 决定哪一份算数 —— 它把两份都摆出来，等设备科裁决。
type Conflict struct {
	// IdempotencyKey 冲突的幂等键。
	IdempotencyKey string `json:"idempotency_key"`
	// DetectedAt 发现时间。
	DetectedAt time.Time `json:"detected_at"`
	// Existing 台账里已有的那条记录（内容指纹与工单号都在里面）。
	Existing Record `json:"existing"`
	// Incoming 新来的那份内容。
	Incoming Content `json:"incoming"`
	// IncomingSummary 新内容的一行摘要。
	IncomingSummary string `json:"incoming_summary"`
	// Status 处置状态（pending / resolved）。
	Status string `json:"status"`
	// Kind 冲突种类（key_conflict / ticket_rejected）；空串按 key_conflict 读。
	Kind string `json:"kind,omitempty"`
	// UpstreamReason 上游给的原因（只有 ticket_rejected 这一类有）。
	UpstreamReason string `json:"upstream_reason,omitempty"`
	// ResolvedBy 裁决人。
	ResolvedBy string `json:"resolved_by,omitempty"`
	// ResolvedAt 裁决时间。
	ResolvedAt time.Time `json:"resolved_at,omitempty"`
	// ResolutionNote 裁决理由（写清「以哪一份为准、另一份怎么处理」）。
	ResolutionNote string `json:"resolution_note,omitempty"`
	// AssetNo 涉及的资产编号（台账写回冲突用）。
	AssetNo string `json:"asset_no,omitempty"`
	// ExpectedStatus 本地期望写进台账的状态（台账写回冲突用）。
	ExpectedStatus string `json:"expected_status,omitempty"`
	// RemoteStatus 远端台账当前的实际状态（台账写回冲突用）。
	//
	// 与 ExpectedStatus 并排显示：一眼看出「我以为是闲置、那边已经是返修」。
	RemoteStatus string `json:"remote_status,omitempty"`
	// EvidenceRefs 证据行引用（顶层一份，界面直接展示）。
	//
	// 冲突条目要给设备科看的是「凭什么这么判」：证据行能点回原始流水，
	// 人不用去翻别的系统。顶层再放一份，是为了让界面不必钻进 Incoming
	// 里翻。
	EvidenceRefs []string `json:"evidence_refs,omitempty"`
	// AdjudicationHint 裁决入口说明：这条该怎么裁、在哪儿裁。
	//
	// 空串按默认口径读（见 DefaultAdjudicationHint）。
	AdjudicationHint string `json:"adjudication_hint,omitempty"`
}

// DefaultAdjudicationHint 冲突裁决的默认入口说明。
//
// 写成人话而不是接口名：这条提示会出现在界面的冲突卡片上，设备科的人
// 照着做就行，不需要知道「幂等键」是什么。
const DefaultAdjudicationHint = "在「冲突队列」里点「裁决」：确认以哪一份为准（本地建议 / 远端现状），" +
	"填裁决人与理由后，这条冲突才会结掉；不裁决就一直挂着，不会被自动推进。"

// AdjudicateHintOf 返回裁决入口说明（空串给默认口径）。
func (c Conflict) AdjudicateHintOf() string {
	if strings.TrimSpace(c.AdjudicationHint) == "" {
		return DefaultAdjudicationHint
	}
	return c.AdjudicationHint
}

// KindOf 返回冲突种类；老条目（没有这个字段）按键冲突读。
func (c Conflict) KindOf() string {
	if c.Kind == "" {
		return ConflictKindKeyConflict
	}
	return c.Kind
}

// conflictFileJSON 冲突队列的文件形态。
type conflictFileJSON struct {
	Version   int        `json:"version"`
	Conflicts []Conflict `json:"conflicts"`
}

// ConflictQueue 键冲突队列。
//
// 为什么冲突要单独一个队列而不是直接报个错就完事：报了错，这一期的派单就
// 停在那里，没人知道该拿哪一份内容去派。冲突队列把「两份内容 + 既有工单
// 号」摆在一起，等设备科在界面上点一下 —— 点完写上裁决人与理由，冲突
// 本身也留在队列里（只标 resolved，不删），事后能查「当时是怎么裁的」。
type ConflictQueue struct {
	path string
	mu   sync.Mutex
}

// NewConflictQueue 造一个文件后端冲突队列。
func NewConflictQueue(path string) *ConflictQueue {
	return &ConflictQueue{path: path}
}

// Path 返回冲突队列文件路径。
func (q *ConflictQueue) Path() string { return q.path }

// Append 追加一条冲突（同键已有未裁决冲突时合并为一条，计数加一）。
func (q *ConflictQueue) Append(ctx context.Context, c Conflict) error {
	if q == nil || q.path == "" {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()

	conflicts, err := q.load()
	if err != nil {
		return err
	}
	merged := false
	for i := range conflicts {
		if conflicts[i].IdempotencyKey != c.IdempotencyKey {
			continue
		}
		if conflicts[i].Status == ConflictResolved {
			// 已裁决过：再冲突就是新的事实，重新挂一条待裁决。
			conflicts = append(conflicts, c)
			merged = true
			break
		}
		// 同一把键还在待裁决：把新内容并进去，别刷出两条一样的条目。
		conflicts[i].Incoming = c.Incoming
		conflicts[i].IncomingSummary = c.IncomingSummary
		conflicts[i].DetectedAt = c.DetectedAt
		if len(c.EvidenceRefs) > 0 {
			conflicts[i].EvidenceRefs = c.EvidenceRefs
		}
		if strings.TrimSpace(c.AdjudicationHint) != "" {
			conflicts[i].AdjudicationHint = c.AdjudicationHint
		}
		// 台账写回冲突的两个状态也跟着更新 —— 远端状态是会变的，
		// 留一份旧的并排显示会误导人。
		if c.Kind == ConflictKindAssetWriteConflict {
			conflicts[i].Kind = c.Kind
			conflicts[i].AssetNo = c.AssetNo
			conflicts[i].ExpectedStatus = c.ExpectedStatus
			conflicts[i].RemoteStatus = c.RemoteStatus
			conflicts[i].UpstreamReason = c.UpstreamReason
		}
		merged = true
		break
	}
	if !merged {
		conflicts = append(conflicts, c)
	}
	sortConflicts(conflicts)
	return q.save(conflicts)
}

// List 列出全部冲突（按检测时间、再按幂等键升序）。
func (q *ConflictQueue) List(ctx context.Context) ([]Conflict, error) {
	if q == nil || q.path == "" {
		return nil, nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	conflicts, err := q.load()
	if err != nil {
		return nil, err
	}
	out := append([]Conflict(nil), conflicts...)
	sortConflicts(out)
	return out, nil
}

// Pending 列出待裁决的冲突。
func (q *ConflictQueue) Pending(ctx context.Context) ([]Conflict, error) {
	all, err := q.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Conflict, 0, len(all))
	for _, c := range all {
		if c.Status == ConflictPending {
			out = append(out, c)
		}
	}
	return out, nil
}

// Resolve 裁决一条冲突：写清谁裁的、裁成什么。
//
// 裁决**不删记录** —— 冲突本身是留痕，删了就看不出「当时为什么有两份
// 内容」。
func (q *ConflictQueue) Resolve(ctx context.Context, key, by, note string, at time.Time) error {
	if q == nil || q.path == "" {
		return errcode.New(errcode.CodeDispatchLogWriteFailed, stage, key, "冲突队列路径为空")
	}
	if by == "" {
		return errcode.New(errcode.CodeDispatchNotConfirmed, stage, key, "裁决必须能追到人")
	}
	q.mu.Lock()
	defer q.mu.Unlock()

	conflicts, err := q.load()
	if err != nil {
		return err
	}
	found := false
	for i := range conflicts {
		if conflicts[i].IdempotencyKey != key {
			continue
		}
		conflicts[i].Status = ConflictResolved
		conflicts[i].ResolvedBy = by
		conflicts[i].ResolvedAt = at
		conflicts[i].ResolutionNote = note
		found = true
	}
	if !found {
		return errcode.New(errcode.CodeIdempotencyKeyInvalid, stage, key,
			"冲突队列里没有这把幂等键的条目")
	}
	sortConflicts(conflicts)
	return q.save(conflicts)
}

// load 读冲突队列文件。
func (q *ConflictQueue) load() ([]Conflict, error) {
	if q.path == "" {
		return nil, errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "", "冲突队列路径为空")
	}
	data, err := os.ReadFile(q.path)
	if err != nil {
		if os.IsNotExist(err) {
			return []Conflict{}, nil
		}
		return nil, errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "",
			fmt.Sprintf("读冲突队列 %s 失败: %v", q.path, err))
	}
	var f conflictFileJSON
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, errcode.New(errcode.CodeDispatchLogCorrupt, stage, "",
			fmt.Sprintf("冲突队列 %s 格式不对: %v", q.path, err))
	}
	return f.Conflicts, nil
}

// save 写冲突队列文件（临时文件 + 改名）。
func (q *ConflictQueue) save(conflicts []Conflict) error {
	if q.path == "" {
		return errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "", "冲突队列路径为空")
	}
	f := conflictFileJSON{Version: conflictFileVersion, Conflicts: conflicts}
	if f.Conflicts == nil {
		f.Conflicts = []Conflict{}
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "",
			fmt.Sprintf("序列化冲突队列失败: %v", err))
	}
	data = append(data, '\n')

	if dir := filepath.Dir(q.path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "",
				fmt.Sprintf("创建冲突队列目录 %s 失败: %v", dir, err))
		}
	}
	tmp := q.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "",
			fmt.Sprintf("写冲突队列 %s 失败: %v", tmp, err))
	}
	if err := os.Rename(tmp, q.path); err != nil {
		os.Remove(tmp)
		return errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "",
			fmt.Sprintf("落盘冲突队列 %s 失败: %v", q.path, err))
	}
	return nil
}

// sortConflicts 按检测时间升序、同时间按幂等键升序。
func sortConflicts(conflicts []Conflict) {
	sort.SliceStable(conflicts, func(i, j int) bool {
		if !conflicts[i].DetectedAt.Equal(conflicts[j].DetectedAt) {
			return conflicts[i].DetectedAt.Before(conflicts[j].DetectedAt)
		}
		return conflicts[i].IdempotencyKey < conflicts[j].IdempotencyKey
	})
}
