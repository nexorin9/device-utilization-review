package dispatch

import (
	"context"
	"sort"
	"strings"
	"time"
)

// 派单台账（dispatch_log）里一条记录的状态。
//
// 状态机（写回状态机本身在 id 40 落全，本条先把状态取值与流转收住）：
//
//	（无记录） --预留--> pending --外呼成功--> dispatched
//	                     |                     |
//	                     | 外呼失败            | 同键重投（内容一致）
//	                     v                     v
//	                  failed  --重试-->   （直接返回既有工单号，不发外呼）
//
// pending 与 failed 都表示「**还没拿到工单号**」；只有 dispatched 才表示
// 这件事已经落到 ITSM 上、并且有一个能点回去的工单号。
const (
	// StatusPending 已占位等外呼结果：键已经占住，但还没拿到工单号。
	StatusPending = "pending"
	// StatusDispatched 已派单成功：工单号已取回并存进台账。
	StatusDispatched = "dispatched"
	// StatusFailed 外呼失败：可重试，重试次数记在记录里。
	StatusFailed = "failed"
)

// Record 派单台账的一条记录。
//
// 这张台账回答三个问题，缺一不可：
//
//	派过了没有      → Status + TicketNo
//	什么时候派的    → FirstDispatchAt / LastAttemptAt
//	重试了几次      → RetryCount
//
// 另外两项是「为什么这条记录长这样」的凭据：内容指纹（内容变没变）与
// 确认人（谁点的派单）。
type Record struct {
	// IdempotencyKey 幂等键（sha256 十六进制）。
	IdempotencyKey string `json:"idempotency_key"`
	// ContentFingerprint 派单内容指纹。
	ContentFingerprint string `json:"content_fingerprint"`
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
	// TicketNo ITSM 回执工单号（派单成功后才有）。
	TicketNo string `json:"ticket_no,omitempty"`
	// Status 记录状态（pending / dispatched / failed）。
	Status string `json:"status"`
	// FirstDispatchAt 首次派单时间（占位那一刻就写）。
	FirstDispatchAt time.Time `json:"first_dispatch_at"`
	// LastAttemptAt 最近一次尝试时间（外呼前就写，便于排查「卡在哪一次」）。
	LastAttemptAt time.Time `json:"last_attempt_at"`
	// RetryCount 重试次数（首次派单为 0，每重试一次加一）。
	RetryCount int `json:"retry_count"`
	// LastError 最近一次失败的原因（派单成功后清空）。
	LastError string `json:"last_error,omitempty"`
	// ConfirmedBy 首次确认人（人工确认是唯一入口，必须留名）。
	ConfirmedBy string `json:"confirmed_by"`
	// ConfirmedAt 确认时间。
	ConfirmedAt time.Time `json:"confirmed_at"`
}

// Dispatched 报这条记录是否已经派单成功。
func (r Record) Dispatched() bool { return r.Status == StatusDispatched }

// Summary 记录的单行摘要：命令行与冲突队列用。
func (r Record) Summary() string {
	ticket := r.TicketNo
	if ticket == "" {
		ticket = "（未拿到工单号）"
	}
	return r.IdempotencyKey + " " + r.Status + " 工单=" + ticket
}

// LogTx 派单台账的事务句柄。
//
// 事务边界就是「一次预留」与「一次结算」：tx 里的读改写要么全成、要么全不成。
// 跨事务的外呼不在其中 —— 外呼前先把键占住，正是为了让「工单派出去了但
// 台账里查不到」这件事不可能发生。
type LogTx interface {
	// Lookup 按幂等键查记录（事务内可见自己的写）。
	Lookup(ctx context.Context, key string) (Record, bool, error)
	// Put 写一条记录（同键覆盖）。
	Put(ctx context.Context, rec Record) error
}

// LogStore 派单台账的持久化接口。
//
// 为什么单独一个接口而不是塞进事实存储：事实存储按日分片、存的是流水；
// 派单台账按幂等键唯一、存的是「哪些单派出去了」。两者的键、生命周期与
// 保留期都不一样，混在一张库里迟早分不清。
type LogStore interface {
	// Lookup 按幂等键查记录。
	Lookup(ctx context.Context, key string) (Record, bool, error)
	// Put 写一条记录（同键覆盖）。
	Put(ctx context.Context, rec Record) error
	// List 列出全部记录（按幂等键升序，保证输出可复现）。
	List(ctx context.Context) ([]Record, error)
	// Tx 在一个事务边界内执行 fn：fn 返回错误则本次改动全部不落盘。
	Tx(ctx context.Context, fn func(tx LogTx) error) error
}

// sortRecords 按幂等键升序排。
//
// 台账文件与命令行输出都按这个顺序落：同一批记录两次写出的文件逐字节一致，
// 评审材料上引得动，也便于 diff 出「多了哪条单」。
func sortRecords(recs []Record) {
	sort.Slice(recs, func(i, j int) bool {
		if recs[i].IdempotencyKey != recs[j].IdempotencyKey {
			return recs[i].IdempotencyKey < recs[j].IdempotencyKey
		}
		return recs[i].DeviceCode < recs[j].DeviceCode
	})
}

// NewRecord 按请求造一条 pending 记录（占位那一刻的状态）。
//
// FirstDispatchAt 与 LastAttemptAt 都写占位时刻：即使外呼还没发出，
// 台账里也已经有「这一条正在派」的痕迹 —— 崩溃后重启能看出它卡在哪一步。
func NewRecord(req DispatchRequest, key, fingerprint string, now time.Time) Record {
	if req.ConfirmedAt.IsZero() {
		req.ConfirmedAt = now
	}
	return Record{
		IdempotencyKey:     key,
		ContentFingerprint: fingerprint,
		DeviceCode:         req.DeviceCode,
		AssetNo:            req.AssetNo,
		RuleID:             req.RuleID,
		RuleSetVersion:     req.RuleSetVersion,
		WindowStart:        req.WindowStart,
		WindowEnd:          req.WindowEnd,
		Status:             StatusPending,
		FirstDispatchAt:    now,
		LastAttemptAt:      now,
		RetryCount:         0,
		ConfirmedBy:        strings.TrimSpace(req.ConfirmedBy),
		ConfirmedAt:        req.ConfirmedAt,
	}
}
