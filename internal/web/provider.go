package web

import (
	"context"
	"time"

	"device-utilization-review/internal/dispatch"
)

// Provider 是实时界面的数据源。
//
// 为什么要留这道缝：界面层只管「把东西摆出来」，判定层只管「算得对不对」。
// 两边各自长出一套会漂 —— 界面上写的「闲置」和清单里写的「闲置」必须是
// 同一个口径，同一份数据、同一套规则、同一段窗口。
//
// 所以界面对数据源只有一个要求：**拿到的必须是判定层算出来的那一份**。
// 换数据源（样例目录 / 事实库 / 未来的院内实例）不换口径。
type Provider interface {
	// Snapshot 返回当前这一期的判定快照。
	//
	// 拿不到时返回带错误码的错误（PROVIDER_UNAVAILABLE），界面据此显示
	// 错态 —— 不返回空快照冒充「这一期没有设备」。
	Snapshot(ctx context.Context) (*Snapshot, error)

	// Confirm 人工确认后派单。
	//
	// 这是**唯一**改变业务状态的入口：它会真的发工单、真的回写台账。
	// 实现方必须遵守派单层的纪律（幂等键、人工确认必填、审计先于外呼）。
	Confirm(ctx context.Context, req ConfirmRequest) (*ConfirmResult, error)

	// Dismiss 人工驳回一条命中（人看过证据认为不该判闲置）。
	//
	// 驳回**必填原因**：一句「不是闲置」三个月后没人能复核。驳回不发外呼，
	// 但要落审计链 —— 谁在什么时候凭什么驳回了哪一条，都得查得到。
	Dismiss(ctx context.Context, req DismissRequest) (*DismissResult, error)

	// ConfirmBinding 人工确认绑定（待绑定区的一键确认）。
	//
	// 只回答「这批厂商流水属于哪台设备」，不发外呼、不改台账状态，
	// 但要落审计链：绑定来源决定了闲置结论建立在谁的手上。
	ConfirmBinding(ctx context.Context, req BindingRequest) (*BindingResult, error)

	// Adjudicate 人工裁决歧义（在候选里选定一台设备）。
	//
	// 幂等：同一个编号重复裁决同一台设备只生效一次；裁决到别的设备被拒
	// —— 改判要走显式流程，不靠重复点击。
	Adjudicate(ctx context.Context, req AdjudicationRequest) (*AdjudicationResult, error)
}

// TicketSender 派单通道：把一次派单请求送出去，拿回工单号。
//
// 为什么要这一层而不是直接用派单器：派单器（internal/dispatch）负责幂等、
// 审计与冲突队列；退避重投与待写回队列由重投器负责。命令行那条路走的是
// 「派单器 + 重投器」，界面这条也走同一套 —— 但界面只关心「工单号拿到了
// 没有」，不该知道重投了几次。
type TicketSender interface {
	// Send 派一张工单并拿回工单号。
	Send(ctx context.Context, req dispatch.DispatchRequest) (TicketResult, error)
}

// TicketResult 派单通道的结果。
type TicketResult struct {
	// TicketNo 工单号。
	TicketNo string
	// IdempotencyKey 本次用的幂等键。
	IdempotencyKey string
	// Reused 是否复用了既有工单（true = 这次没有再发外呼）。
	Reused bool
}

// DispatcherSender 把派单器包装成派单通道。
type DispatcherSender struct {
	// Dispatcher 派单器。
	Dispatcher *dispatch.Dispatcher
}

// Send 派一张工单。
func (s DispatcherSender) Send(ctx context.Context, req dispatch.DispatchRequest) (TicketResult, error) {
	res, err := s.Dispatcher.Dispatch(ctx, req)
	if err != nil {
		return TicketResult{}, err
	}
	return TicketResult{
		TicketNo:       res.TicketNo,
		IdempotencyKey: res.IdempotencyKey,
		Reused:         res.Reused,
	}, nil
}

// ConfirmRequest 界面上「确认派单」的入参。
//
// 字段与派单层的 DispatchRequest 一一对应 —— 界面上确认的那一条，必须
// 原样变成发出去的那张单，中间不许有第二套口径。
type ConfirmRequest struct {
	// DeviceCode 厂商侧设备编号（必填）。
	DeviceCode string `json:"device_code"`
	// AssetNo 权威实体键（必填）。
	AssetNo string `json:"asset_no"`
	// RuleID 命中的规则 id（必填）。
	RuleID string `json:"rule_id"`
	// RuleSetVersion 产出该判定的规则集版本（必填）。
	RuleSetVersion string `json:"rule_set_version"`
	// WindowStart 近期窗口起（YYYY-MM-DD，必填）。
	WindowStart string `json:"window_start"`
	// WindowEnd 近期窗口止（YYYY-MM-DD，必填）。
	WindowEnd string `json:"window_end"`
	// Threshold 本次判定用的闲置阈值比例。
	Threshold float64 `json:"threshold"`
	// BaselineVersion 基线口径版本。
	BaselineVersion string `json:"baseline_version"`
	// BaselineAlgorithm 基线算法。
	BaselineAlgorithm string `json:"baseline_algorithm"`
	// Evidence 证据行引用（必填，至少一行）。
	Evidence []string `json:"evidence"`
	// SuggestedAction 建议动作（必填）。
	SuggestedAction string `json:"suggested_action"`
	// ConfirmedBy 人工确认人（必填 —— 人工确认是唯一入口）。
	ConfirmedBy string `json:"confirmed_by"`
}

// ConfirmResult 派单结果。
type ConfirmResult struct {
	// TicketNo 工单号。
	TicketNo string `json:"ticket_no"`
	// IdempotencyKey 本次用的幂等键。
	IdempotencyKey string `json:"idempotency_key"`
	// Reused 是否复用了既有工单（true = 这次没有再发外呼）。
	Reused bool `json:"reused"`
	// DispatchState 派单后的处置状态。
	DispatchState string `json:"dispatch_state"`
	// DispatchedAt 派单时刻。
	DispatchedAt time.Time `json:"dispatched_at"`
	// ConfirmedBy 人工确认人（派单后回显：这条是谁确认的）。
	ConfirmedBy string `json:"confirmed_by"`
}

// DismissRequest 人工驳回一条命中的入参。
//
// 驳回必填两样：**原因**与**驳回人**。原因让人能复核（为什么这条不算
// 闲置），驳回人让责任可追（谁点的）。
type DismissRequest struct {
	// DeviceCode 厂商侧设备编号（必填）。
	DeviceCode string `json:"device_code"`
	// AssetNo 权威实体键。
	AssetNo string `json:"asset_no"`
	// RuleID 命中的规则 id。
	RuleID string `json:"rule_id"`
	// RuleSetVersion 产出该判定的规则集版本。
	RuleSetVersion string `json:"rule_set_version"`
	// WindowStart 近期窗口起（YYYY-MM-DD）。
	WindowStart string `json:"window_start"`
	// WindowEnd 近期窗口止（YYYY-MM-DD）。
	WindowEnd string `json:"window_end"`
	// Reason 驳回原因（必填）。
	Reason string `json:"reason"`
	// By 驳回人（必填）。
	By string `json:"by"`
}

// DismissResult 驳回结果。
type DismissResult struct {
	// DeviceCode 被驳回的设备厂商编号。
	DeviceCode string `json:"device_code"`
	// AssetNo 权威实体键。
	AssetNo string `json:"asset_no"`
	// DispatchState 驳回后的处置状态（dismissed）。
	DispatchState string `json:"dispatch_state"`
	// Reason 驳回原因（回显）。
	Reason string `json:"reason"`
	// By 驳回人（回显）。
	By string `json:"by"`
	// DismissedAt 驳回时刻。
	DismissedAt time.Time `json:"dismissed_at"`
	// AuditSeq 审计链里的条目序号（让人能直接查那条留痕）。
	AuditSeq int `json:"audit_seq"`
}

// BindingRequest 人工确认绑定的入参。
type BindingRequest struct {
	// VendorCode 厂商侧设备编号（必填）。
	VendorCode string `json:"vendor_code"`
	// AssetNo 绑到哪台台账设备（必填）。
	AssetNo string `json:"asset_no"`
	// By 确认人（必填）。
	By string `json:"by"`
	// Note 确认依据（人话：怎么核对出来的）。
	Note string `json:"note"`
}

// BindingResult 确认绑定的结果。
type BindingResult struct {
	// VendorCode 厂商侧设备编号。
	VendorCode string `json:"vendor_code"`
	// AssetNo 绑到的资产编号。
	AssetNo string `json:"asset_no"`
	// BindingSource 绑定来源（人工确认）。
	BindingSource string `json:"binding_source"`
	// By 确认人。
	By string `json:"by"`
	// BoundAt 确认时刻。
	BoundAt time.Time `json:"bound_at"`
	// MergedRows 本次并入的事实行数。
	MergedRows int `json:"merged_rows"`
	// AuditSeq 审计链里的条目序号。
	AuditSeq int `json:"audit_seq"`
}

// AdjudicationRequest 人工裁决歧义的入参。
type AdjudicationRequest struct {
	// VendorCode 厂商侧设备编号（必填）。
	VendorCode string `json:"vendor_code"`
	// AssetNo 裁决到哪台台账设备（必填）。
	AssetNo string `json:"asset_no"`
	// By 裁决人（必填）。
	By string `json:"by"`
	// Note 裁决理由（人话：怎么核对出来的）。
	Note string `json:"note"`
}

// AdjudicationResult 裁决歧义的结果。
type AdjudicationResult struct {
	// VendorCode 被裁决的厂商侧设备编号。
	VendorCode string `json:"vendor_code"`
	// AssetNo 裁决到的资产编号。
	AssetNo string `json:"asset_no"`
	// AssetName 该资产编号对应的设备名（回显）。
	AssetName string `json:"asset_name"`
	// By 裁决人。
	By string `json:"by"`
	// At 裁决时刻。
	At time.Time `json:"at"`
	// MergedRows 本次并入的事实行数（重复裁决时为 0 —— 幂等）。
	MergedRows int `json:"merged_rows"`
	// AlreadyApplied 是否命中了既有裁决（本次没有重复并入）。
	AlreadyApplied bool `json:"already_applied"`
	// AuditSeq 审计链里的条目序号。
	AuditSeq int `json:"audit_seq"`
}

// 处置状态：一条命中项走到哪一步了。
const (
	// DispatchStatePending 待确认。
	DispatchStatePending = "pending"
	// DispatchStateDispatched 已派单（工单已发出去）。
	DispatchStateDispatched = "dispatched"
	// DispatchStateDismissed 已驳回（人看过证据认为不该判）。
	DispatchStateDismissed = "dismissed"
)
