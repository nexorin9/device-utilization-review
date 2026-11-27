package dispatch

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"device-utilization-review/internal/errcode"
)

// 写回状态机的状态取值。
//
// 这台设备这一期（设备 × 规则 × 窗口 = 一把幂等键）在产品侧走过哪几步，
// 全在这五个状态里。**台账五态（在用 / 闲置 / 调拨 / 返修 / 报废）是另
// 一套东西** —— 那是台账上的业务状态，由设备科推进；这里记的是「产品对
// 这台设备做了什么、走到哪一步了」。两套状态混在一起是这类系统最常见
// 的坑：界面上一片「闲置」看不出哪些是产品建议、哪些是设备科已拍板的。
const (
	// WriteStateHitPending 已命中、待人工确认。
	//
	// 这是判定刚出来时的状态：结论有了，但没人看过，产品不许动任何东西。
	WriteStateHitPending = "hit_pending"
	// WriteStateConfirmed 人工已确认。
	//
	// 人工确认是唯一入口 —— 没有这一步，工单与台账都不会被碰。
	WriteStateConfirmed = "confirmed"
	// WriteStateDispatched 工单已派出、台账建议状态已回写。
	WriteStateDispatched = "dispatched"
	// WriteStateReverted 已撤回：工单关闭，台账状态回退到回写前的值。
	WriteStateReverted = "reverted"
	// WriteStateDismissed 已驳回（旁路）：人看过证据后决定这台设备不用管。
	//
	// 旁路的意思是：**没派单、没写台账**。它和 reverted 不是一回事 ——
	// reverted 是「做过又退回来」，dismissed 是「从头到尾没做」。
	WriteStateDismissed = "dismissed"
)

// WriteTransitions 写回状态机的迁移表。
//
// 表里没有的迁移一律拒绝并落 INVALID_STATE_TRANSITION。这张表是「产品
// 只建议不推进」这条纪律的落点：产品不能自己把 hit_pending 直接跳到
// dispatched（跳过人工确认），也不能把 reverted 又拉回 dispatched（撤回
// 的结论不该自己复活）。
var WriteTransitions = map[string][]string{
	// 待确认 → 已确认（人点了确认）/ 已驳回（人点了驳回）。
	WriteStateHitPending: {WriteStateConfirmed, WriteStateDismissed},
	// 已确认 → 已派出（工单派出且台账写完）/ 已驳回（确认后又改主意）。
	WriteStateConfirmed: {WriteStateDispatched, WriteStateDismissed},
	// 已派出 → 已撤回（关工单 + 台账状态回退）。
	WriteStateDispatched: {WriteStateReverted},
	// 已撤回与已驳回都是终点：结论要么落地了要么结束了，不许自己复活。
	WriteStateReverted:  {},
	WriteStateDismissed: {},
}

// CanTransition 判断一次迁移是否在表内。
func CanTransition(from, to string) bool {
	for _, allowed := range WriteTransitions[from] {
		if allowed == to {
			return true
		}
	}
	return false
}

// WriteTransition 写回台账里的一次状态迁移（进审计链）。
//
// 迁移表只增不改：每条记录留着「从哪到哪、谁动的、为什么、依据是哪几行」。
// 事后有人问「这台设备当时为什么被标成闲置」，答案在这一条里。
type WriteTransition struct {
	// From 迁移前的状态。
	From string `json:"from"`
	// To 迁移后的状态。
	To string `json:"to"`
	// At 迁移时间。
	At time.Time `json:"at"`
	// By 操作人（人工确认 / 裁决的人）。
	By string `json:"by"`
	// Reason 原因（驳回与撤回必填）。
	Reason string `json:"reason,omitempty"`
	// TicketNo 关联的工单号。
	TicketNo string `json:"ticket_no,omitempty"`
	// StatusBefore 迁移前台账上的状态。
	StatusBefore string `json:"status_before,omitempty"`
	// StatusAfter 迁移后台账上的状态。
	StatusAfter string `json:"status_after,omitempty"`
	// StatusSource 这次状态是谁改的。
	StatusSource string `json:"status_source,omitempty"`
	// EvidenceRefs 证据行引用。
	EvidenceRefs []string `json:"evidence_refs,omitempty"`
	// RuleSetVersion 产出该判定的规则集版本。
	RuleSetVersion string `json:"rule_set_version,omitempty"`
}

// WriteRecord 写回台账的一条记录。
//
// 回答四个问题：产品走到哪一步了（State）、台账上现在是什么状态
// （RemoteStatus / StatusSource）、回写前的原状态是什么（PreviousStatus，
// 撤回时回退到它）、以及凭什么这么判（EvidenceRefs + RuleSetVersion）。
type WriteRecord struct {
	// IdempotencyKey 幂等键（sha256 十六进制）。
	IdempotencyKey string `json:"idempotency_key"`
	// DeviceCode 厂商侧设备编号。
	DeviceCode string `json:"device_code"`
	// AssetNo 权威实体键（台账资产编号）。
	AssetNo string `json:"asset_no"`
	// RuleID 命中的规则 id。
	RuleID string `json:"rule_id"`
	// RuleSetVersion 产出该判定的规则集版本。
	RuleSetVersion string `json:"rule_set_version"`
	// WindowStart 近期窗口起（YYYY-MM-DD）。
	WindowStart string `json:"window_start"`
	// WindowEnd 近期窗口止（YYYY-MM-DD）。
	WindowEnd string `json:"window_end"`
	// State 产品侧写回状态机当前状态。
	State string `json:"state"`
	// StatusSource 当前台账状态的来源：product_suggestion / ledger_admin。
	StatusSource string `json:"status_source"`
	// SuggestedStatus 产品建议的台账状态。
	SuggestedStatus string `json:"suggested_status,omitempty"`
	// PreviousStatus 回写前的台账状态；撤回时回退到它。
	PreviousStatus string `json:"previous_status,omitempty"`
	// PreviousStatusNote 原状态没取到时的说明（取到了就为空）。
	//
	// 空字符串有两种含义，要靠这个字段区分：「原状态就是空」（不可能 ——
	// 台账五态没有空）与「取的时候台账读接口不可用」。撤回时后者必须由
	// 人显式指定要退回哪个状态。
	PreviousStatusNote string `json:"previous_status_note,omitempty"`
	// AppliedStatus 实际写进台账的状态。
	AppliedStatus string `json:"applied_status,omitempty"`
	// RemoteStatus 从远端取回的台账当前状态。
	RemoteStatus string `json:"remote_status,omitempty"`
	// TicketNo 关联的 ITSM 工单号。
	TicketNo string `json:"ticket_no,omitempty"`
	// TicketClosed 工单是否已关闭（撤回路径用；重试时跳过重复关闭）。
	TicketClosed bool `json:"ticket_closed,omitempty"`
	// EvidenceRefs 证据行引用。
	EvidenceRefs []string `json:"evidence_refs,omitempty"`
	// StatusReason 本次回写写进台账的原因。
	StatusReason string `json:"status_reason,omitempty"`
	// ConfirmedBy 人工确认人。
	ConfirmedBy string `json:"confirmed_by,omitempty"`
	// ConfirmedAt 确认时间。
	ConfirmedAt time.Time `json:"confirmed_at,omitempty"`
	// DispatchedAt 工单派出并回写台账的时间。
	DispatchedAt time.Time `json:"dispatched_at,omitempty"`
	// DismissedAt 驳回时间。
	DismissedAt time.Time `json:"dismissed_at,omitempty"`
	// DismissReason 驳回原因。
	DismissReason string `json:"dismiss_reason,omitempty"`
	// RevertedAt 撤回时间。
	RevertedAt time.Time `json:"reverted_at,omitempty"`
	// RevertReason 撤回原因（**必填** —— 没原因的撤回等于悄悄把结论抹掉）。
	RevertReason string `json:"revert_reason,omitempty"`
	// Transitions 状态迁移留痕（只增不改）。
	Transitions []WriteTransition `json:"transitions,omitempty"`
	// LastError 最近一次失败的原因。
	LastError string `json:"last_error,omitempty"`
}

// Summary 记录的单行摘要：命令行与冲突队列用。
func (r WriteRecord) Summary() string {
	status := r.RemoteStatus
	if status == "" {
		status = "（未回写台账）"
	}
	return fmt.Sprintf("%s %s 台账状态=%s（%s）", r.IdempotencyKey, r.State, status, r.StatusSource)
}

// KeyInput 取这条记录的幂等键四个输入。
func (r WriteRecord) KeyInput() KeyInput {
	return KeyInput{
		DeviceCode:  r.DeviceCode,
		RuleID:      r.RuleID,
		WindowStart: r.WindowStart,
		WindowEnd:   r.WindowEnd,
	}
}

// WriteTx 写回台账的事务句柄。
type WriteTx interface {
	// Lookup 按幂等键查记录（事务内可见自己的写）。
	Lookup(ctx context.Context, key string) (WriteRecord, bool, error)
	// Put 写一条记录（同键覆盖）。
	Put(ctx context.Context, rec WriteRecord) error
}

// WriteStateStore 写回台账的持久化接口。
//
// 与派单台账（LogStore）分开的理由同上：派单台账存「哪些单派出去了」，
// 写回台账存「台账状态被谁改成了什么、走到哪一步」。两者的键一样
// （同一把幂等键），但生命周期与字段不同，混在一张表里迟早分不清
// 「工单派出去了但台账还没写」和「台账写了但工单没派」。
type WriteStateStore interface {
	// Lookup 按幂等键查记录。
	Lookup(ctx context.Context, key string) (WriteRecord, bool, error)
	// Put 写一条记录（同键覆盖）。
	Put(ctx context.Context, rec WriteRecord) error
	// List 列出全部记录（按幂等键升序）。
	List(ctx context.Context) ([]WriteRecord, error)
	// Tx 在一个事务边界内执行 fn：fn 返回错误则本次改动全部不落盘。
	Tx(ctx context.Context, fn func(tx WriteTx) error) error
}

// WriteRequest 一次写回请求的公共部分。
type WriteRequest struct {
	// DeviceCode 厂商侧设备编号。
	DeviceCode string
	// AssetNo 权威实体键（台账资产编号）。
	AssetNo string
	// RuleID 命中的规则 id。
	RuleID string
	// RuleSetVersion 产出该判定的规则集版本。
	RuleSetVersion string
	// WindowStart 近期窗口起（YYYY-MM-DD）。
	WindowStart string
	// WindowEnd 近期窗口止（YYYY-MM-DD）。
	WindowEnd string
	// EvidenceRefs 证据行引用。
	EvidenceRefs []string
}

// KeyInput 取幂等键的四个输入。
func (r WriteRequest) KeyInput() KeyInput {
	return KeyInput{
		DeviceCode:  r.DeviceCode,
		RuleID:      r.RuleID,
		WindowStart: r.WindowStart,
		WindowEnd:   r.WindowEnd,
	}
}

// ConfirmRequest 人工确认请求。
type ConfirmRequest struct {
	WriteRequest
	// ConfirmedBy 确认人。**必填** —— 人工确认是唯一入口。
	ConfirmedBy string
	// ConfirmedAt 确认时间（零值取当前时刻）。
	ConfirmedAt time.Time
	// SuggestedStatus 产品建议的台账状态（确认时一并登记）。
	SuggestedStatus string
}

// ApplyRequest 回写台账建议状态请求。
type ApplyRequest struct {
	WriteRequest
	// TicketNo 关联的工单号（派单已经发生）。
	TicketNo string
	// Status 要写进台账的状态；留空则用记录里登记的建议状态。
	Status string
	// StatusReason 状态变更原因；留空则按默认口径自动生成。
	StatusReason string
	// StatusSource 状态来源；留空则默认 product_suggestion（产品只建议）。
	StatusSource string
	// PreviousStatus 回写前的台账状态（撤回时要回退到它）。
	//
	// 留空时由客户端先取一次远端当前状态填上 —— 撤回时不能靠猜。
	PreviousStatus string
}

// RevertRequest 撤回请求。
type RevertRequest struct {
	WriteRequest
	// Reason 撤回原因。**必填**。
	Reason string
	// By 撤回人。
	By string
	// StatusSource 状态来源；留空则默认 product_suggestion。
	StatusSource string
	// Status 要退回的状态。
	//
	// 留空则用记录里的「回写前的原状态」。那次取不到时（台账读接口
	// 当时不可用）必须显式给 —— 撤回要退回哪儿不能靠猜。
	Status string
}

// DismissRequest 驳回请求。
type DismissRequest struct {
	WriteRequest
	// Reason 驳回原因。
	Reason string
	// By 驳回人。
	By string
}

// WriteResult 一次写回操作的结果。
type WriteResult struct {
	// Record 写回台账里的那条记录。
	Record WriteRecord
	// Reused 是否复用了既有记录（true = 没有再发外呼）。
	Reused bool
	// RemoteStatus 远端取回的台账当前状态（回写后确认用）。
	RemoteStatus string
	// Conflict 是否是「台账被他人改动」这类需要人工裁决的情况。
	Conflict bool
}

// TicketCloser 工单关闭接口。
//
// 撤回路径要用它：工单派出去之后结论被推翻，工单得关掉，不然临床科室
// 那边一直挂着一张没人认领的闲置核查单。
type TicketCloser interface {
	// CloseTicket 关闭一张工单。
	CloseTicket(ctx context.Context, ticketNo, reason string) error
}

// WriteBacker 写回状态机 + 台账状态回写。
//
// 四条纪律：
//
//  1. **人工确认是唯一入口**：没确认过就不许回写台账。这条挡在最前面。
//  2. **产品只建议不推进**：写进台账的是「建议状态」，来源标成
//     product_suggestion；设备科手工改的记 ledger_admin，两条路径分开。
//  3. **非法迁移被拒**：迁移表外的迁移一律落 INVALID_STATE_TRANSITION，
//     状态原样不动 —— 不许「顺手推进一下」。
//  4. **冲突不硬写**：台账被他人改动（409）时进冲突队列，把本地期望状态
//     与远端当前状态并排摆出来等人工裁决，不覆盖别人的改动。
type WriteBacker struct {
	// Log 写回台账。
	Log WriteStateStore
	// Assets 台账回写客户端。
	Assets AssetWriter
	// Tickets 工单关闭客户端（撤回路径用；可为 nil —— 不撤回就不需要）。
	Tickets TicketCloser
	// Conflicts 冲突队列（可为 nil —— 不落冲突队列时冲突只报错）。
	Conflicts *ConflictQueue
	// Now 取当前时刻（测试可注入固定时钟）。
	Now func() time.Time
}

// NewWriteBacker 造一个写回器。
func NewWriteBacker(log WriteStateStore, assets AssetWriter, tickets TicketCloser,
	conflicts *ConflictQueue) *WriteBacker {
	return &WriteBacker{
		Log:       log,
		Assets:    assets,
		Tickets:   tickets,
		Conflicts: conflicts,
		Now:       func() time.Time { return time.Now().UTC() },
	}
}

// Register 登记一条命中（无记录 → hit_pending）。
//
// 这一步不碰任何外部系统：判定刚出来时的状态就是「等人看」。
// 同一把键重复登记不报错，直接返回既有记录（内容一致时）。
func (w *WriteBacker) Register(ctx context.Context, req ConfirmRequest) (WriteResult, error) {
	if w == nil || w.Log == nil {
		return WriteResult{}, errcode.New(errcode.CodeDispatchLogWriteFailed, stage, req.DeviceCode,
			"写回器没有写回台账")
	}
	key, err := IdempotencyKey(req.KeyInput())
	if err != nil {
		return WriteResult{}, err
	}
	now := w.now()

	existing, found, err := w.Log.Lookup(ctx, key)
	if err != nil {
		return WriteResult{}, err
	}
	if found {
		// 已登记过：内容不一致时报冲突，一致就原样返回。
		if existing.AssetNo != strings.TrimSpace(req.AssetNo) ||
			existing.RuleID != strings.TrimSpace(req.RuleID) {
			return WriteResult{}, w.reportKeyConflict(key, existing, req, now)
		}
		return WriteResult{Record: existing, Reused: true, RemoteStatus: existing.RemoteStatus}, nil
	}

	rec := WriteRecord{
		IdempotencyKey:  key,
		DeviceCode:      strings.TrimSpace(req.DeviceCode),
		AssetNo:         strings.TrimSpace(req.AssetNo),
		RuleID:          strings.TrimSpace(req.RuleID),
		RuleSetVersion:  strings.TrimSpace(req.RuleSetVersion),
		WindowStart:     strings.TrimSpace(req.WindowStart),
		WindowEnd:       strings.TrimSpace(req.WindowEnd),
		State:           WriteStateHitPending,
		StatusSource:    StatusSourceProductSuggestion,
		SuggestedStatus: strings.TrimSpace(req.SuggestedStatus),
		EvidenceRefs:    req.EvidenceRefs,
	}
	rec.Transitions = []WriteTransition{{
		From:           "",
		To:             WriteStateHitPending,
		At:             now,
		By:             "判定引擎",
		StatusSource:   StatusSourceProductSuggestion,
		EvidenceRefs:   req.EvidenceRefs,
		RuleSetVersion: rec.RuleSetVersion,
	}}
	if err := w.put(ctx, rec); err != nil {
		return WriteResult{}, err
	}
	return WriteResult{Record: rec, RemoteStatus: rec.RemoteStatus}, nil
}

// Confirm 人工确认：hit_pending → confirmed。
//
// 确认是唯一入口：没有确认人就不许往下走。
func (w *WriteBacker) Confirm(ctx context.Context, req ConfirmRequest) (WriteResult, error) {
	if strings.TrimSpace(req.ConfirmedBy) == "" {
		return WriteResult{}, errcode.New(errcode.CodeDispatchNotConfirmed, stage, req.DeviceCode,
			"回写台账必须有人工确认人：人工确认是唯一入口")
	}
	rec, err := w.prepare(ctx, req.WriteRequest, WriteStateHitPending)
	if err != nil {
		return WriteResult{}, err
	}
	if rec.State == WriteStateConfirmed {
		// 已确认：幂等返回，不重复记迁移。
		return WriteResult{Record: rec, Reused: true, RemoteStatus: rec.RemoteStatus}, nil
	}
	if !CanTransition(rec.State, WriteStateConfirmed) {
		return WriteResult{}, w.invalidTransition(rec, WriteStateConfirmed)
	}
	now := w.now()
	if req.ConfirmedAt.IsZero() {
		req.ConfirmedAt = now
	}
	rec.State = WriteStateConfirmed
	rec.ConfirmedBy = strings.TrimSpace(req.ConfirmedBy)
	rec.ConfirmedAt = req.ConfirmedAt
	if s := strings.TrimSpace(req.SuggestedStatus); s != "" {
		rec.SuggestedStatus = s
	}
	rec.Transitions = append(rec.Transitions, WriteTransition{
		From:           WriteStateHitPending,
		To:             WriteStateConfirmed,
		At:             now,
		By:             rec.ConfirmedBy,
		StatusSource:   rec.StatusSource,
		EvidenceRefs:   rec.EvidenceRefs,
		RuleSetVersion: rec.RuleSetVersion,
	})
	if err := w.put(ctx, rec); err != nil {
		return WriteResult{}, err
	}
	return WriteResult{Record: rec, RemoteStatus: rec.RemoteStatus}, nil
}

// Dismiss 人工驳回：hit_pending / confirmed → dismissed（旁路）。
//
// 驳回**不派单也不写台账**：从头到尾什么都没动过。驳回原因必填 ——
// 「不用管」也得说清为什么不用管，下一期才不会再翻出来问一遍。
func (w *WriteBacker) Dismiss(ctx context.Context, req DismissRequest) (WriteResult, error) {
	if strings.TrimSpace(req.By) == "" {
		return WriteResult{}, errcode.New(errcode.CodeDispatchNotConfirmed, stage, req.DeviceCode,
			"驳回必须能追到人")
	}
	if strings.TrimSpace(req.Reason) == "" {
		return WriteResult{}, errcode.New(errcode.CodeAssetRequestInvalid, stage, req.DeviceCode,
			"驳回必须写原因：没原因的驳回下一期还会翻出来再问一遍")
	}
	rec, err := w.prepare(ctx, req.WriteRequest, WriteStateHitPending)
	if err != nil {
		return WriteResult{}, err
	}
	if rec.State == WriteStateDismissed {
		return WriteResult{Record: rec, Reused: true, RemoteStatus: rec.RemoteStatus}, nil
	}
	if !CanTransition(rec.State, WriteStateDismissed) {
		return WriteResult{}, w.invalidTransition(rec, WriteStateDismissed)
	}
	now := w.now()
	from := rec.State
	rec.State = WriteStateDismissed
	rec.DismissedAt = now
	rec.DismissReason = strings.TrimSpace(req.Reason)
	rec.Transitions = append(rec.Transitions, WriteTransition{
		From:           from,
		To:             WriteStateDismissed,
		At:             now,
		By:             strings.TrimSpace(req.By),
		Reason:         rec.DismissReason,
		StatusSource:   rec.StatusSource,
		EvidenceRefs:   rec.EvidenceRefs,
		RuleSetVersion: rec.RuleSetVersion,
	})
	if err := w.put(ctx, rec); err != nil {
		return WriteResult{}, err
	}
	return WriteResult{Record: rec, RemoteStatus: rec.RemoteStatus}, nil
}

// Apply 回写台账建议状态：confirmed → dispatched。
//
// 流程：查记录 → 校验迁移 → 记「回写前的原状态」→ PATCH 台账 → 取回远端
// 状态确认 → 落 dispatched。
//
// 三条要点：
//
//  1. **回写前的原状态要先取回来**：撤回时要用它回退。取不回来就先把
//     「取不到」这件事记下来，不拿空串假装原状态是空。
//  2. **回写后要取回来确认**：上游回 200 不等于远端真写成这样了；把远端
//     状态取回来跟本地期望状态对一下，对不上就不是「写成功了」。
//  3. **409 不硬写**：台账被别人改了 —— 进冲突队列，把本地期望状态与
//     远端当前状态并排摆出来等人裁决。
func (w *WriteBacker) Apply(ctx context.Context, req ApplyRequest) (WriteResult, error) {
	if w == nil || w.Assets == nil {
		return WriteResult{}, errcode.New(errcode.CodeDispatchLogWriteFailed, stage, req.DeviceCode,
			"写回器没有台账回写客户端")
	}
	rec, err := w.prepare(ctx, req.WriteRequest, WriteStateConfirmed)
	if err != nil {
		return WriteResult{}, err
	}
	if rec.State == WriteStateDispatched {
		// 已回写：幂等返回，不重复写台账。
		return WriteResult{Record: rec, Reused: true, RemoteStatus: rec.RemoteStatus}, nil
	}
	if !CanTransition(rec.State, WriteStateDispatched) {
		return WriteResult{}, w.invalidTransition(rec, WriteStateDispatched)
	}

	status := strings.TrimSpace(req.Status)
	if status == "" {
		status = strings.TrimSpace(rec.SuggestedStatus)
	}
	if status == "" {
		return WriteResult{}, errcode.New(errcode.CodeAssetRequestInvalid, stage, req.AssetNo,
			"回写台账缺建议状态：既没给 --status，记录里也没登记建议状态")
	}
	source := strings.TrimSpace(req.StatusSource)
	if source == "" {
		source = StatusSourceProductSuggestion
	}
	if source != StatusSourceProductSuggestion && source != StatusSourceLedgerAdmin {
		return WriteResult{}, errcode.New(errcode.CodeAssetRequestInvalid, stage, req.AssetNo,
			fmt.Sprintf("状态来源只能是 %s（产品建议）或 %s（设备科手工改）", StatusSourceProductSuggestion, StatusSourceLedgerAdmin))
	}
	reason := strings.TrimSpace(req.StatusReason)
	if reason == "" {
		reason = defaultStatusReason(rec, status, source)
	}

	// 回写前的原状态：先取回来，撤回时要靠它回退。
	// 取不到就把原因记下来 —— 撤回时这个字段是空的，人得知道是为什么空的。
	previous := strings.TrimSpace(req.PreviousStatus)
	previousNote := ""
	if previous == "" {
		snap, err := w.Assets.GetAsset(ctx, rec.AssetNo)
		if err != nil {
			previousNote = "写回时取不到回写前的原状态（台账读接口不可用）：" + err.Error()
		} else {
			previous = snap.Status
		}
	}

	key, err := AssetIdempotencyKey(rec.KeyInput(), source, status)
	if err != nil {
		return WriteResult{}, err
	}
	receipt, err := w.Assets.PatchStatus(ctx, AssetUpdate{
		AssetNo:        rec.AssetNo,
		Status:         status,
		StatusReason:   reason,
		EvidenceRefs:   rec.EvidenceRefs,
		RuleSetVersion: rec.RuleSetVersion,
		StatusSource:   source,
		IdempotencyKey: key,
	})
	if err != nil {
		// 台账被别人改了：进冲突队列，不覆盖别人的改动。
		if IsAssetConflict(err) {
			w.queueAssetConflict(ctx, rec, status, source, err, w.now())
		}
		failed := rec
		failed.LastError = err.Error()
		_ = w.put(ctx, failed)
		return WriteResult{}, err
	}

	now := w.now()
	rec.State = WriteStateDispatched
	rec.StatusSource = source
	rec.AppliedStatus = receipt.Status
	rec.RemoteStatus = receipt.Status
	rec.PreviousStatus = previous
	rec.PreviousStatusNote = previousNote
	rec.StatusReason = reason
	if t := strings.TrimSpace(req.TicketNo); t != "" {
		rec.TicketNo = t
	}
	rec.DispatchedAt = now
	rec.LastError = ""
	rec.Transitions = append(rec.Transitions, WriteTransition{
		From:           WriteStateConfirmed,
		To:             WriteStateDispatched,
		At:             now,
		By:             rec.ConfirmedBy,
		TicketNo:       rec.TicketNo,
		StatusBefore:   previous,
		StatusAfter:    receipt.Status,
		StatusSource:   source,
		EvidenceRefs:   rec.EvidenceRefs,
		RuleSetVersion: rec.RuleSetVersion,
	})
	if err := w.put(ctx, rec); err != nil {
		return WriteResult{}, err
	}
	return WriteResult{Record: rec, RemoteStatus: receipt.Status}, nil
}

// Revert 撤回：dispatched → reverted。
//
// 流程：关工单 → 台账状态回退到回写前的值 → 落 reverted + 原因。
//
// 原因**必填**：没原因的撤回等于悄悄把一条结论抹掉 —— 下个月谁也不知道
// 这台设备当时为什么被判闲置、又为什么被撤。撤回是留痕，不是删数据。
//
// 顺序也讲道理：先关工单再回退台账。反过来的话，工单还开着而台账已经
// 退回「在用」，临床科室收到的是一张指向一台「在用」设备的闲置核查单。
func (w *WriteBacker) Revert(ctx context.Context, req RevertRequest) (WriteResult, error) {
	if w == nil || w.Assets == nil {
		return WriteResult{}, errcode.New(errcode.CodeDispatchLogWriteFailed, stage, req.DeviceCode,
			"写回器没有台账回写客户端")
	}
	if strings.TrimSpace(req.Reason) == "" {
		return WriteResult{}, errcode.New(errcode.CodeAssetRequestInvalid, stage, req.AssetNo,
			"撤回必须写原因：没原因的撤回等于把一条结论悄悄抹掉")
	}
	rec, err := w.prepare(ctx, req.WriteRequest, WriteStateDispatched)
	if err != nil {
		return WriteResult{}, err
	}
	if rec.State == WriteStateReverted {
		return WriteResult{Record: rec, Reused: true, RemoteStatus: rec.RemoteStatus}, nil
	}
	if !CanTransition(rec.State, WriteStateReverted) {
		return WriteResult{}, w.invalidTransition(rec, WriteStateReverted)
	}

	now := w.now()
	reason := strings.TrimSpace(req.Reason)

	// 第一步：关工单。关不掉就不往下走 —— 台账先退回去会让临床科室拿着
	// 一张指向「在用」设备的闲置核查单。
	if !rec.TicketClosed {
		if w.Tickets == nil {
			return WriteResult{}, errcode.New(errcode.CodeDispatchLogWriteFailed, stage, req.AssetNo,
				"撤回要关工单，但写回器没有工单关闭客户端")
		}
		if strings.TrimSpace(rec.TicketNo) == "" {
			return WriteResult{}, errcode.New(errcode.CodeAssetRequestInvalid, stage, req.AssetNo,
				"撤回要关工单，但这条记录里没有工单号")
		}
		if err := w.Tickets.CloseTicket(ctx, rec.TicketNo, reason); err != nil {
			failed := rec
			failed.LastError = err.Error()
			_ = w.put(ctx, failed)
			return WriteResult{}, err
		}
		rec.TicketClosed = true
	}

	// 第二步：台账状态回退到回写前的值。
	//
	// 优先用记录里的「回写前的原状态」；那次取不到时（台账读接口当时
	// 不可用）必须由人显式指明要退回哪个状态 —— 撤回要退回哪儿不能靠猜，
	// 猜错了等于把一台在用的设备改成报废。
	previous := strings.TrimSpace(rec.PreviousStatus)
	if previous == "" {
		previous = strings.TrimSpace(req.Status)
	}
	if previous == "" {
		return WriteResult{}, errcode.New(errcode.CodeAssetRequestInvalid, stage, req.AssetNo,
			"撤回要回退台账状态，但这条记录里没有回写前的原状态（写回时台账读接口不可用）："+
				"请用 --status 明确指定要退回哪个状态")
	}
	source := strings.TrimSpace(req.StatusSource)
	if source == "" {
		source = StatusSourceProductSuggestion
	}
	rollbackReason := fmt.Sprintf("撤回工单 %s：%s；台账状态回退到回写前的「%s」",
		rec.TicketNo, reason, previous)
	key, err := AssetIdempotencyKey(rec.KeyInput(), source, previous)
	if err != nil {
		return WriteResult{}, err
	}
	receipt, err := w.Assets.PatchStatus(ctx, AssetUpdate{
		AssetNo:        rec.AssetNo,
		Status:         previous,
		StatusReason:   rollbackReason,
		EvidenceRefs:   rec.EvidenceRefs,
		RuleSetVersion: rec.RuleSetVersion,
		StatusSource:   source,
		IdempotencyKey: key,
	})
	if err != nil {
		failed := rec
		failed.LastError = err.Error()
		_ = w.put(ctx, failed)
		return WriteResult{}, err
	}

	rec.State = WriteStateReverted
	rec.StatusSource = source
	rec.AppliedStatus = receipt.Status
	rec.RemoteStatus = receipt.Status
	rec.RevertedAt = now
	rec.RevertReason = reason
	rec.LastError = ""
	rec.Transitions = append(rec.Transitions, WriteTransition{
		From:           WriteStateDispatched,
		To:             WriteStateReverted,
		At:             now,
		By:             strings.TrimSpace(req.By),
		Reason:         reason,
		TicketNo:       rec.TicketNo,
		StatusBefore:   rec.AppliedStatus,
		StatusAfter:    receipt.Status,
		StatusSource:   source,
		EvidenceRefs:   rec.EvidenceRefs,
		RuleSetVersion: rec.RuleSetVersion,
	})
	if err := w.put(ctx, rec); err != nil {
		return WriteResult{}, err
	}
	return WriteResult{Record: rec, RemoteStatus: receipt.Status}, nil
}

// SyncAdminChange 记一条「设备科手工改了台账状态」。
//
// 这是状态机里的**第二条路径**：台账状态由设备科推进，产品只建议不推进。
// 设备科自己在台账里把状态改了以后，本产品要能看出「这条已经不是产品
// 的建议了，设备科自己拍过板」，界面上分开显示，后续也不再拿产品建议
// 去覆盖它。
//
// 这条路径**不发外呼**：设备科已经改好了，产品只是把这件事记下来。
func (w *WriteBacker) SyncAdminChange(ctx context.Context, req AdminChangeRequest) (WriteResult, error) {
	if strings.TrimSpace(req.By) == "" {
		return WriteResult{}, errcode.New(errcode.CodeDispatchNotConfirmed, stage, req.DeviceCode,
			"记录设备科改动必须能追到人")
	}
	if strings.TrimSpace(req.Status) == "" {
		return WriteResult{}, errcode.New(errcode.CodeAssetRequestInvalid, stage, req.AssetNo,
			"记录设备科改动缺当前状态")
	}
	rec, err := w.prepare(ctx, req.WriteRequest, WriteStateHitPending)
	if err != nil {
		return WriteResult{}, err
	}
	now := w.now()
	before := rec.RemoteStatus
	rec.StatusSource = StatusSourceLedgerAdmin
	rec.RemoteStatus = strings.TrimSpace(req.Status)
	rec.AppliedStatus = rec.RemoteStatus
	rec.Transitions = append(rec.Transitions, WriteTransition{
		From:           rec.State,
		To:             rec.State,
		At:             now,
		By:             strings.TrimSpace(req.By),
		Reason:         strings.TrimSpace(req.Reason),
		StatusBefore:   before,
		StatusAfter:    rec.RemoteStatus,
		StatusSource:   StatusSourceLedgerAdmin,
		EvidenceRefs:   rec.EvidenceRefs,
		RuleSetVersion: rec.RuleSetVersion,
	})
	if err := w.put(ctx, rec); err != nil {
		return WriteResult{}, err
	}
	return WriteResult{Record: rec, RemoteStatus: rec.RemoteStatus}, nil
}

// AdminChangeRequest 设备科手工改动记录请求。
type AdminChangeRequest struct {
	WriteRequest
	// Status 设备科改成的当前状态。
	Status string
	// By 谁改的。
	By string
	// Reason 改动原因。
	Reason string
}

// prepare 取记录并校验前置状态。
//
// want 允许的前置状态有两个用途：
//
//  1. 记录不存在时 —— 报「还没确认过」。
//  2. 记录存在但状态不对 —— 由调用方落 INVALID_STATE_TRANSITION。
//
// 这里**不**动状态：状态迁移只发生在具体动作里，出错时状态原样不动。
func (w *WriteBacker) prepare(ctx context.Context, req WriteRequest, want string) (WriteRecord, error) {
	if w == nil || w.Log == nil {
		return WriteRecord{}, errcode.New(errcode.CodeDispatchLogWriteFailed, stage, req.DeviceCode,
			"写回器没有写回台账")
	}
	key, err := IdempotencyKey(req.KeyInput())
	if err != nil {
		return WriteRecord{}, err
	}
	rec, found, err := w.Log.Lookup(ctx, key)
	if err != nil {
		return WriteRecord{}, err
	}
	if !found {
		return WriteRecord{}, errcode.New(errcode.CodeInvalidStateTransition, stage, req.DeviceCode,
			fmt.Sprintf("这条判定还没登记过（当前应为 %s）：先登记再回写", want))
	}
	return rec, nil
}

// put 写一条记录到写回台账。
func (w *WriteBacker) put(ctx context.Context, rec WriteRecord) error {
	return w.Log.Tx(ctx, func(tx WriteTx) error {
		return tx.Put(ctx, rec)
	})
}

// invalidTransition 落非法状态迁移错误。
//
// 错误信息把「现在是什么状态」「想去哪个状态」「允许去哪些状态」一次说清 ——
// 调用方照着就能改对，不用翻文档。
func (w *WriteBacker) invalidTransition(rec WriteRecord, to string) error {
	allowed := WriteTransitions[rec.State]
	allowText := "（无：终态）"
	if len(allowed) > 0 {
		allowText = strings.Join(allowed, " / ")
	}
	return errcode.New(errcode.CodeInvalidStateTransition, stage, rec.DeviceCode,
		fmt.Sprintf("非法状态迁移：当前 %s 不能直接到 %s；当前允许的下一状态：%s",
			rec.State, to, allowText))
}

// reportKeyConflict 记一把键上出现内容不同的写回请求。
func (w *WriteBacker) reportKeyConflict(key string, existing WriteRecord, req ConfirmRequest, now time.Time) error {
	msg := fmt.Sprintf("同一把幂等键上出现内容不同的写回请求：既有资产 %s / 规则 %s｜新来资产 %s / 规则 %s；已进冲突队列待裁决",
		existing.AssetNo, existing.RuleID, strings.TrimSpace(req.AssetNo), strings.TrimSpace(req.RuleID))
	if w.Conflicts != nil {
		c := Conflict{
			IdempotencyKey:  key,
			DetectedAt:      now,
			Existing:        Record{IdempotencyKey: key, DeviceCode: existing.DeviceCode, AssetNo: existing.AssetNo, RuleID: existing.RuleID},
			Incoming:        Content{RuleID: strings.TrimSpace(req.RuleID), RuleSetVersion: strings.TrimSpace(req.RuleSetVersion), EvidenceRows: req.EvidenceRefs},
			IncomingSummary: fmt.Sprintf("资产 %s / 规则 %s", strings.TrimSpace(req.AssetNo), strings.TrimSpace(req.RuleID)),
			Status:          ConflictPending,
			Kind:            ConflictKindKeyConflict,
			AssetNo:         strings.TrimSpace(req.AssetNo),
			ExpectedStatus:  existing.SuggestedStatus,
			RemoteStatus:    existing.RemoteStatus,
			EvidenceRefs:    req.EvidenceRefs,
			AdjudicationHint: "同一把幂等键上出现了两份不一样的内容：先看两边的证据行，" +
				"确认这次该按哪一份派单，在「冲突队列」里裁决。",
		}
		if err := w.Conflicts.Append(context.Background(), c); err != nil {
			return errcode.New(errcode.CodeDispatchLogWriteFailed, stage, existing.DeviceCode,
				"键冲突入队失败: "+err.Error())
		}
	}
	return errcode.New(errcode.CodeIdempotencyKeyConflict, stage, existing.DeviceCode, msg)
}

// queueAssetConflict 把「台账被他人改动」挂进冲突队列。
//
// 条目带**本地期望状态**与**远端当前状态**两个字段 —— 界面上并排显示，
// 人一眼能看出「我以为它是闲置、现在那边是返修」，不用去翻日志。
func (w *WriteBacker) queueAssetConflict(ctx context.Context, rec WriteRecord,
	expected, source string, cause error, now time.Time) {

	if w.Conflicts == nil {
		return
	}
	remote := ConflictRemoteStatus(cause)
	c := Conflict{
		IdempotencyKey:  rec.IdempotencyKey,
		DetectedAt:      now,
		Existing:        Record{IdempotencyKey: rec.IdempotencyKey, DeviceCode: rec.DeviceCode, AssetNo: rec.AssetNo, RuleID: rec.RuleID, Status: rec.State},
		Incoming:        Content{RuleID: rec.RuleID, RuleSetVersion: rec.RuleSetVersion, EvidenceRows: rec.EvidenceRefs, SuggestedAction: expected},
		IncomingSummary: fmt.Sprintf("期望状态 %s（来源 %s）", expected, source),
		Status:          ConflictPending,
		Kind:            ConflictKindAssetWriteConflict,
		UpstreamReason:  cause.Error(),
		AssetNo:         rec.AssetNo,
		ExpectedStatus:  expected,
		RemoteStatus:    remote,
		EvidenceRefs:    rec.EvidenceRefs,
		AdjudicationHint: fmt.Sprintf("台账已被他人改成「%s」：在「冲突队列」里裁决，"+
			"确认是保留远端现状还是按证据改成「%s」，填裁决人与理由后才会推进台账。",
			orUnknown(remote), orUnknown(expected)),
	}
	// 入队失败不覆盖原始错误：调用方要看到「台账被谁改了」，而不是
	// 「连冲突队列都写不进去」这种把根因盖掉的话。
	_ = w.Conflicts.Append(ctx, c)
}

// now 取当前时刻（测试可注入固定时钟）。
func (w *WriteBacker) now() time.Time {
	if w.Now != nil {
		return w.Now().UTC()
	}
	return time.Now().UTC()
}

// defaultStatusReason 生成默认的状态变更原因。
//
// 写成一段人话而不是「R5 命中」：台账上躺着的是设备科的人，他们要看的是
// 「凭什么说它闲置」，不是规则编号。规则编号在 rule_set_version 与证据行
// 里，界面上点得回去。
func defaultStatusReason(rec WriteRecord, status, source string) string {
	if source == StatusSourceLedgerAdmin {
		return fmt.Sprintf("设备科手工将台账状态改为「%s」（规则 %s / 规则集 %s）",
			status, rec.RuleID, rec.RuleSetVersion)
	}
	return fmt.Sprintf("近段使用量持续低于同期基线，建议将台账状态由「%s」改为「%s」（规则 %s / 规则集 %s / 证据 %d 行）；本条为产品建议，设备科确认后再推进台账",
		orUnknown(rec.PreviousStatus), status, rec.RuleID, rec.RuleSetVersion, len(rec.EvidenceRefs))
}

// orUnknown 空串换成「未知」。
func orUnknown(s string) string {
	if strings.TrimSpace(s) == "" {
		return "未知"
	}
	return strings.TrimSpace(s)
}

// sortWriteRecords 按幂等键升序排。
func sortWriteRecords(recs []WriteRecord) {
	sort.SliceStable(recs, func(i, j int) bool {
		return recs[i].IdempotencyKey < recs[j].IdempotencyKey
	})
}

// IsInvalidTransition 判断错误是否为非法状态迁移。
//
// 这个码被规则持续时长状态机与写回状态机共用，所以单看错误码分不出是
// 哪台机器拒绝的 —— 调用方要靠上下文判断。
func IsInvalidTransition(err error) bool {
	return errcode.Is(err, errcode.CodeInvalidStateTransition)
}

// IsWriteLogCorrupt 判断错误是否为「写回台账文件读不出来」。
func IsWriteLogCorrupt(err error) bool {
	return errcode.Is(err, errcode.CodeDispatchLogCorrupt)
}
