package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"device-utilization-review/internal/errcode"
)

// TicketRequest 一次派单的请求内容。
//
// 字段与 docs/interfaces.md §6 的 ITSM 请求体逐项对齐（真实客户端在 id 39
// 落地）；本条只把这份请求在层内传下去，不做 HTTP。
type TicketRequest struct {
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
	// Threshold 本次判定用的闲置阈值比例。
	Threshold float64
	// BaselineVersion 基线口径版本。
	BaselineVersion string
	// EvidenceRows 证据行引用。
	EvidenceRows []string
	// SuggestedAction 建议动作。
	SuggestedAction string
	// RequestedBy 发起人（人工确认人）。
	RequestedBy string
	// IdempotencyKey 幂等键 —— 客户端原样放进 Idempotency-Key 请求头。
	IdempotencyKey string
	// Context 工单文案素材（设备名称、近期日均与基线、命中条款）。
	Context TicketContext
}

// TicketReceipt 工单回执。
type TicketReceipt struct {
	// TicketNo 工单号。缺失就算派单失败（见 Dispatcher 里的回执校验）。
	TicketNo string
	// CreatedAt 工单创建时间。
	CreatedAt time.Time
}

// TicketIssuer 出站派单接口。
//
// 真实实现（id 39）：POST {itsm_base_url}/api/v1/tickets，头带
// `Idempotency-Key: sha256(device_code|rule_id|window_start|window_end)`，
// 409 视为成功。本条只定接口与语义，HTTP 客户端在 id 39 落地。
type TicketIssuer interface {
	// IssueTicket 派一张工单并取回回执。
	IssueTicket(ctx context.Context, req TicketRequest) (TicketReceipt, error)
}

// DispatchRequest 一次派单请求。
type DispatchRequest struct {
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
	// Threshold 本次判定用的闲置阈值比例。
	Threshold float64
	// BaselineVersion 基线口径版本。
	BaselineVersion string
	// EvidenceRows 证据行引用。
	EvidenceRows []string
	// SuggestedAction 建议动作。
	SuggestedAction string
	// ConfirmedBy 人工确认人。**必填** —— 人工确认是唯一入口。
	ConfirmedBy string
	// ConfirmedAt 确认时间（零值取派单时刻）。
	ConfirmedAt time.Time
	// Context 工单文案素材（设备名称、近期日均与基线、命中条款）。
	Context TicketContext
	// RuleSetID 规则集 id（写审计留痕用；不参与幂等键）。
	RuleSetID string
	// Expr 判定表达式原文（写审计留痕用；不参与幂等键）。
	Expr string
	// ForDuration 持续时长要求（如 7d；写审计留痕用）。
	ForDuration string
	// BaselineAlgorithm 基线算法（写审计留痕用）。
	BaselineAlgorithm string
	// EntityBindingSource 实体绑定来源（写审计留痕用）。
	EntityBindingSource string
}

// DispatchResult 一次派单的结果。
type DispatchResult struct {
	// IdempotencyKey 本次用的幂等键。
	IdempotencyKey string
	// TicketNo 工单号。
	TicketNo string
	// Reused 是否复用了既有工单（true = 没有再发外呼）。
	Reused bool
	// Status 记录状态。
	Status string
	// RetryCount 这条记录累计的重试次数。
	RetryCount int
	// Record 台账里的那条记录。
	Record Record
}

// Dispatcher 幂等派单器。
//
// 三条纪律：
//
//  1. **人工确认是唯一入口**：没有确认人不许产生工单。这条挡在所有事情
//     前面 —— 判定结论本身只是建议，派单才是改变业务状态的那一步。
//  2. **先占位再外呼**：外呼之前先把幂等键写进派单台账。这样「工单派出去
//     了但台账里没有」不可能发生；崩在中间只会留下一条 pending 记录，
//     重启后重投不会多派一张。
//  3. **同键重投不发外呼**：命中同键且内容一致时直接返回既有工单号。
//  4. **同键并发只发一次外呼**：同一把幂等键的派单请求按闸门串行执行
//     （见 keygate.go）。两个人同时点同一台设备时，只有一个人真的派出
//     去了，另一个直接拿到既有工单号 —— 不靠上游去重兜底。
//  5. **先写审计再外呼**：审计链写不下去就不派单。工单派出去了但审计里
//     查不到这条，是最难查的一种状态 —— 上游有单、这边没记录。
type Dispatcher struct {
	// Log 派单台账。
	Log LogStore
	// Issuer 出站派单客户端。
	Issuer TicketIssuer
	// Conflicts 键冲突队列（可为 nil —— 不落冲突队列时冲突只报错）。
	Conflicts *ConflictQueue
	// Audit 审计链（可为 nil —— 不接审计链时不写审计条目）。
	//
	// 接上之后：外呼之前先落「人工确认」那条留痕，审计写失败就不外呼；
	// 派单成功再落「已派出（含工单号）」那条，失败落「未成功（含原因）」。
	Audit AuditSink
	// Now 取当前时刻（测试可注入固定时钟）。
	Now func() time.Time
	// gate 按幂等键分片的并发闸门。零值可用。
	gate keyGate
}

// New 造一个派单器。
func New(log LogStore, issuer TicketIssuer, conflicts *ConflictQueue) *Dispatcher {
	return &Dispatcher{
		Log:       log,
		Issuer:    issuer,
		Conflicts: conflicts,
		Now:       func() time.Time { return time.Now().UTC() },
	}
}

// Dispatch 幂等派单。
//
// 流程：
//
//	确认闸门 → 算幂等键 → 查派单台账
//	  ├─ 命中且内容一致且已派单 → 直接返回既有工单号（不发外呼）
//	  ├─ 命中且内容不同          → IDEMPOTENCY_KEY_CONFLICT，进冲突队列
//	  └─ 未命中 / 上次没派成功    → 事务占位 → 外呼 → 事务结算
//
// 失败时**台账里一定有记录**（failed + 重试次数 + 原因）：不静默丢。
func (d *Dispatcher) Dispatch(ctx context.Context, req DispatchRequest) (DispatchResult, error) {
	if d == nil || d.Log == nil {
		return DispatchResult{}, errcode.New(errcode.CodeDispatchLogWriteFailed, stage, req.DeviceCode,
			"派单器没有派单台账")
	}
	if d.Issuer == nil {
		return DispatchResult{}, errcode.New(errcode.CodeDispatchLogWriteFailed, stage, req.DeviceCode,
			"派单器没有出站客户端")
	}

	// 人工确认闸门：没确认人就不许产生工单。
	if strings.TrimSpace(req.ConfirmedBy) == "" {
		return DispatchResult{}, errcode.New(errcode.CodeDispatchNotConfirmed, stage, req.DeviceCode,
			"派单必须有人工确认人：人工确认是唯一入口")
	}

	key, err := IdempotencyKey(req.KeyInput())
	if err != nil {
		return DispatchResult{}, err
	}
	// 并发闸门：同一把键的派单串行执行。
	//
	// 闸门在**算完键之后**才拿 —— 键算不出来（缺字段）时没什么可串的，
	// 直接报错即可。整段「查台账 → 占位 → 外呼 → 结算」都在闸门里：
	// 第二个 goroutine 拿到闸门时台账里已经有记录，直接复用既有工单号，
	// 一次外呼都不发。
	release, err := d.gate.acquire(ctx, key)
	if err != nil {
		return DispatchResult{}, err
	}
	defer release()

	content := req.Content()
	fingerprint := content.Fingerprint()
	now := d.now()

	// 查台账：同键重投在这里被挡住。
	existing, found, err := d.Log.Lookup(ctx, key)
	if err != nil {
		return DispatchResult{}, err
	}
	if found {
		if existing.ContentFingerprint != fingerprint {
			return DispatchResult{}, d.reportConflict(key, existing, content, fingerprint, now)
		}
		if existing.Dispatched() {
			// 已经派过：直接返回既有工单号，**不发外呼**。
			return DispatchResult{
				IdempotencyKey: key,
				TicketNo:       existing.TicketNo,
				Reused:         true,
				Status:         existing.Status,
				RetryCount:     existing.RetryCount,
				Record:         existing,
			}, nil
		}
		// 上次没派成功（pending / failed）：按重试处理，重试次数加一。
		existing.RetryCount++
		existing.Status = StatusPending
		existing.LastAttemptAt = now
		existing.LastError = ""
		if err := d.reserve(ctx, existing); err != nil {
			return DispatchResult{}, err
		}
		return d.issue(ctx, key, existing, req, content, fingerprint, now)
	}

	// 首次派单：事务占位 —— 外呼之前键已经占住。
	rec := NewRecord(req, key, fingerprint, now)
	if err := d.reserve(ctx, rec); err != nil {
		return DispatchResult{}, err
	}
	return d.issue(ctx, key, rec, req, content, fingerprint, now)
}

// reserve 事务占位：把这条记录写进派单台账。
//
// 这一步是「落库与写回在同一事务边界内」的落点：外呼之前键已经落盘，
// 所以「工单派出去了但台账里查不到」不可能发生。外呼本身在事务之外
// （HTTP 调用没法放进本地事务），靠占位 + 结算两段保证一致性。
func (d *Dispatcher) reserve(ctx context.Context, rec Record) error {
	return d.Log.Tx(ctx, func(tx LogTx) error {
		return tx.Put(ctx, rec)
	})
}

// issue 外呼并结算。
func (d *Dispatcher) issue(ctx context.Context, key string, rec Record, req DispatchRequest,
	content Content, fingerprint string, now time.Time) (DispatchResult, error) {

	// 审计先行：审计链写不下去就不派单。
	//
	// 「工单派出去了但审计里没有这条」是最难查的一种状态 —— 上游那边
	// 有单、这边查不到记录。所以顺序是死的：先落审计，再调外呼。
	// 审计条目带去重键，同一把幂等键的重投不会把链堆成一片。
	if d.Audit != nil {
		if _, err := d.Audit.Append(auditEntryConfirmed(req, key, now)); err != nil {
			return DispatchResult{}, errcode.New(errcode.CodeAuditWriteFailed, stage, req.DeviceCode,
				"审计留痕写不进去，这张单没有派出去: "+err.Error())
		}
	}

	receipt, err := d.Issuer.IssueTicket(ctx, TicketRequest{
		DeviceCode:      req.DeviceCode,
		AssetNo:         req.AssetNo,
		RuleID:          req.RuleID,
		RuleSetVersion:  req.RuleSetVersion,
		WindowStart:     req.WindowStart,
		WindowEnd:       req.WindowEnd,
		Threshold:       req.Threshold,
		BaselineVersion: req.BaselineVersion,
		EvidenceRows:    req.EvidenceRows,
		SuggestedAction: req.SuggestedAction,
		RequestedBy:     req.ConfirmedBy,
		IdempotencyKey:  key,
		Context:         req.Context,
	})
	if err != nil {
		// 外呼失败：台账里留下 failed 记录（重试次数 + 原因），不静默丢。
		failed := rec
		failed.Status = StatusFailed
		failed.RetryCount = rec.RetryCount
		failed.LastAttemptAt = now
		failed.LastError = err.Error()
		if perr := d.reserve(ctx, failed); perr != nil {
			return DispatchResult{}, fmt.Errorf("派单失败（%v）且台账写不下去: %w", err, perr)
		}
		// 失败也要留痕：半夜查「昨晚到底派出去没有」靠的就是这条。
		// 这条留痕写不下去时不再叠加错误 —— 派单失败本身已经是主错误。
		if d.Audit != nil {
			_, _ = d.Audit.Append(auditEntryFailed(req, key, now, err))
		}
		// 上游明确拒绝这张工单（422）：重投还是被拒，得人看 —— 进冲突队列。
		if IsTicketRejected(err) {
			d.queueRejected(ctx, key, rec, content, now, err)
		}
		return DispatchResult{}, err
	}
	if strings.TrimSpace(receipt.TicketNo) == "" {
		// 回执缺工单号：按失败处理，绝不记成「派成功了」。
		failed := rec
		failed.Status = StatusFailed
		failed.LastAttemptAt = now
		failed.LastError = "回执缺工单号"
		if perr := d.reserve(ctx, failed); perr != nil {
			return DispatchResult{}, fmt.Errorf("回执缺工单号且台账写不下去: %w", perr)
		}
		return DispatchResult{}, errcode.New(errcode.CodeDispatchLogWriteFailed, stage, req.DeviceCode,
			"回执缺工单号，不算派单成功")
	}

	settled := rec
	settled.Status = StatusDispatched
	settled.TicketNo = receipt.TicketNo
	settled.LastAttemptAt = now
	settled.LastError = ""
	settled.ContentFingerprint = fingerprint
	if err := d.reserve(ctx, settled); err != nil {
		return DispatchResult{}, err
	}
	// 工单号已经取回、派单台账也结算了 —— 这时补一条「已派出」的留痕。
	// 这一条写不下去要把工单号说出来：单已经派出去了，人得知道。
	if d.Audit != nil {
		if _, aerr := d.Audit.Append(auditEntryDispatched(req, key, receipt.TicketNo, now)); aerr != nil {
			return DispatchResult{}, errcode.New(errcode.CodeAuditWriteFailed, stage, req.DeviceCode,
				"工单已派出（工单号 "+receipt.TicketNo+"）但审计留痕写不进去: "+aerr.Error())
		}
	}
	return DispatchResult{
		IdempotencyKey: key,
		TicketNo:       receipt.TicketNo,
		Reused:         false,
		Status:         settled.Status,
		RetryCount:     settled.RetryCount,
		Record:         settled,
	}, nil
}

// reportConflict 记一条键冲突并返回 IDEMPOTENCY_KEY_CONFLICT 错误。
//
// 既有记录**不动**：它手里可能已经有一张真实的工单号，改它会把那张工单
// 的凭据抹掉。冲突另存冲突队列，等人工裁决。
func (d *Dispatcher) reportConflict(key string, existing Record, content Content,
	fingerprint string, now time.Time) error {

	msg := fmt.Sprintf("同一把幂等键上出现内容不同的派单请求：既有 %s｜新来 %s；已进冲突队列待裁决",
		existing.Summary(), content.Summary())
	if d.Conflicts != nil {
		c := Conflict{
			IdempotencyKey:  key,
			DetectedAt:      now,
			Existing:        existing,
			Incoming:        content,
			IncomingSummary: content.Summary(),
			Status:          ConflictPending,
		}
		if err := d.Conflicts.Append(context.Background(), c); err != nil {
			return errcode.New(errcode.CodeDispatchLogWriteFailed, stage, existing.DeviceCode,
				"键冲突入队失败: "+err.Error())
		}
	}
	return errcode.New(errcode.CodeIdempotencyKeyConflict, stage, existing.DeviceCode, msg)
}

// queueRejected 把「上游拒绝这张工单」挂进冲突队列。
//
// 422 是上游对**内容**的判决：字段校验不过，或者工单内容不符合它的业务
// 规则。这件事程序判不了 —— 得人看是内容不对、还是口径该改。程序能做的
// 是把这条挂进冲突队列，别让它烂在失败记录里没人看见。
//
// 冲突条目带着上游原话，人一眼能看出是被哪一条规则挡下来的。
func (d *Dispatcher) queueRejected(ctx context.Context, key string, rec Record,
	content Content, now time.Time, cause error) {

	if d.Conflicts == nil {
		return
	}
	c := Conflict{
		IdempotencyKey:  key,
		DetectedAt:      now,
		Existing:        rec,
		Incoming:        content,
		IncomingSummary: content.Summary(),
		Status:          ConflictPending,
		Kind:            ConflictKindRejected,
		UpstreamReason:  cause.Error(),
		EvidenceRefs:    content.EvidenceRows,
		AdjudicationHint: "上游拒绝了这张工单：先看证据行与建议动作是不是写错了，" +
			"改完在「冲突队列」里裁决后重派；不改就驳回。",
	}
	// 入队失败不覆盖原始错误：调用方要看到「上游拒绝了什么」，而不是
	// 「连冲突队列都写不进去」这种把根因盖掉的话。
	_ = d.Conflicts.Append(ctx, c)
}

// now 取当前时刻（测试可注入固定时钟）。
func (d *Dispatcher) now() time.Time {
	if d.Now != nil {
		return d.Now().UTC()
	}
	return time.Now().UTC()
}

// AsConflict 判断错误是否为键冲突。
func AsConflict(err error) bool {
	return errcode.Is(err, errcode.CodeIdempotencyKeyConflict)
}

// IsNotConfirmed 判断错误是否为「没有人工确认人」。
func IsNotConfirmed(err error) bool {
	return errcode.Is(err, errcode.CodeDispatchNotConfirmed)
}

// IsDispatchError 判断错误是否来自写回层。
//
// 判据是错误码在统一表里登记的阶段域 —— 写回层的码阶段域都是 dispatch。
func IsDispatchError(err error) bool {
	var e *errcode.Error
	if !errors.As(err, &e) {
		return false
	}
	spec, ok := errcode.Lookup(e.Code)
	return ok && spec.Scope == errcode.ScopeDispatch
}
