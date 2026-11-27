package dispatch

import (
	"time"

	"device-utilization-review/internal/audit"
)

// AuditSink 审计链写入口。
//
// 由 internal/audit.Chain 实现。派单器只依赖这个接口，不直接依赖审计链
// 的具体实现 —— 换存储（文件 → 数据库）时这一层不用动。
//
// 为什么派单器要写审计：外呼是**唯一**改变业务状态的动作。工单派出去了
// 但审计里查不到这条，是最难查的一种状态 —— 上游那边有单、这边没记录。
// 所以顺序是死的：**先落审计，再调外呼**。
type AuditSink interface {
	// Append 追加一条审计留痕，返回落盘后的条目（含算好的哈希）。
	Append(e audit.Entry) (audit.Entry, error)
}

// auditEntryConfirmed 人工确认那条留痕（外呼之前落）。
//
// 这一条回答的是「谁、在什么时候、看着哪几行原始流水、同意派这张单」。
// 它必须先于外呼落盘：审计写不下去就不派单 —— 宁可这轮不派，
// 也不能派出一张没有留痕的单。
func auditEntryConfirmed(req DispatchRequest, key string, at time.Time) audit.Entry {
	confirmedAt := req.ConfirmedAt
	if confirmedAt.IsZero() {
		confirmedAt = at
	}
	return audit.Entry{
		Event:               audit.EventConfirmed,
		DeviceCode:          req.DeviceCode,
		AssetNo:             req.AssetNo,
		RuleSetID:           req.RuleSetID,
		RuleSetVersion:      req.RuleSetVersion,
		RuleID:              req.RuleID,
		Expr:                req.Expr,
		For:                 req.ForDuration,
		BaselineAlgorithm:   req.BaselineAlgorithm,
		BaselineVersion:     req.BaselineVersion,
		Threshold:           req.Threshold,
		FactRowRefs:         append([]string(nil), req.EvidenceRows...),
		EntityBindingSource: req.EntityBindingSource,
		StateTransition:     audit.TransitionHitPendingToConfirmed,
		ConfirmedBy:         req.ConfirmedBy,
		ConfirmedAt:         confirmedAt,
		IdempotencyKey:      key,
		WindowStart:         req.WindowStart,
		WindowEnd:           req.WindowEnd,
		Note:                "人工确认后请求派单",
	}
}

// auditEntryDispatched 派单成功那条留痕（取回工单号之后落）。
func auditEntryDispatched(req DispatchRequest, key, ticketNo string, at time.Time) audit.Entry {
	e := auditEntryConfirmed(req, key, at)
	e.Event = audit.EventDispatched
	e.StateTransition = audit.TransitionConfirmedToDispatched
	e.TicketNo = ticketNo
	e.DispatchedAt = at
	e.Note = "工单已派出，工单号 " + ticketNo
	return e
}

// auditEntryFailed 派单失败那条留痕。
//
// 失败也要留痕：「派过没有」这个问题，派单台账答的是「现在什么状态」，
// 审计链答的是「这一路发生过什么」—— 半夜查「昨晚到底派出去没有」，
// 靠的是后者。
func auditEntryFailed(req DispatchRequest, key string, at time.Time, cause error) audit.Entry {
	e := auditEntryConfirmed(req, key, at)
	e.Event = audit.EventDispatchFailed
	e.Note = "派单未成功: " + cause.Error()
	return e
}
