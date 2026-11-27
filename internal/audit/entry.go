// Package audit 判定审计链：只增不改的留痕、完整性校验与查询回放。
//
// 为什么要有这条链：一条「闲置嫌疑」结论要能被追问三个月后仍然答得上来 ——
//
//	哪一版口径算的   → RuleSetVersion / BaselineVersion
//	哪条规则、什么表达式 → RuleID / Expr / For
//	阈值几成         → Threshold / ThresholdLine
//	拿哪几行原始流水算的 → FactRowRefs
//	这台设备是怎么绑上的 → EntityBindingSource
//	谁确认的         → ConfirmedBy
//	工单派出去了没有 → TicketNo / DispatchedAt
//	中途撤没撤       → StateTransition
//
// 缺任何一项，结论就只是一句话 —— 三个月后没人能说清「当时为什么判它闲置」。
//
// 三条纪律：
//
//  1. **只增不改**：已落盘的条目不许改写。要改结论就追加一条新的。
//  2. **哈希链**：每条把上一条的哈希写进自己的哈希里 —— 改一条历史记录，
//     后面所有条目的哈希都对不上，篡改可被发现。
//  3. **外部锚点**：链尾之外另存一份「头指针」（链尾序号 + 链尾哈希）。
//     留在链外的那份记录能证明链本身没被截短 —— 链被截断、序号跳号
//     都能当场检出，而不是等到有人来问才发现中间少了几条。
//
// 这一层与 internal/baseline 的口径变更留痕是**两条链**（那条记的是「口径
// 怎么改的」，这条记的是「结论怎么来的」），但字段名对齐：baseline_algorithm、
// confirmed_by、at 三个位置同名，两条链并排看时不用人工翻译。
package audit

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// 审计事件名。
//
// 事件名是「发生了什么」，状态迁移是「从哪个状态到哪个状态」——
// 两者分开记：同一个事件可能落在不同的迁移上（派单请求被上游拒了，
// 事件还是派单请求，迁移却没走完）。
const (
	// EventVerdictHit 命中闲置嫌疑（待人工确认）。
	EventVerdictHit = "verdict_hit"
	// EventVerdictCleared 这一期判为未闲置 / 数据不全 / 绑定歧义未决。
	//
	// 这类结论同样留痕：它们也是「这一期怎么下的结论」，同样要能回指。
	EventVerdictCleared = "verdict_cleared"
	// EventConfirmed 人工确认（人工确认是唯一入口）。
	EventConfirmed = "confirmed"
	// EventDismissed 人工驳回（确认这条不算闲置）。
	EventDismissed = "dismissed"
	// EventDispatchRequested 派单请求已发出（外呼之前先落审计）。
	EventDispatchRequested = "dispatch_requested"
	// EventDispatched 派单成功，取回了工单号。
	EventDispatched = "dispatched"
	// EventDispatchFailed 派单失败（原因在 Note 里）。
	EventDispatchFailed = "dispatch_failed"
	// EventLedgerWritten 台账状态回写成功。
	EventLedgerWritten = "ledger_written"
	// EventReverted 撤回：关工单 + 台账状态回退。
	EventReverted = "reverted"
	// EventBindingConfirmed 人工确认绑定：待绑定区里点「确认绑定」。
	//
	// 与「确认派单」是两件事：确认绑定只回答「这批厂商流水属于哪台设备」，
	// 不发任何外呼、不改台账状态 —— 但它同样要留痕，因为绑定来源决定了
	// 这台设备的闲置结论建立在谁的手上。
	EventBindingConfirmed = "binding_confirmed"
	// EventAmbiguityAdjudicated 人工裁决歧义：在候选里选定一台设备。
	EventAmbiguityAdjudicated = "ambiguity_adjudicated"
)

// 状态迁移串（从 → 到）。
//
// 与 internal/dispatch 的写回状态机同一套状态名：hit_pending / confirmed /
// dispatched / reverted / dismissed。审计链里的迁移串是这个状态机的**留痕**，
// 不是另一套状态 —— 两边对不上就说明有一处状态推进了没留痕。
const (
	// TransitionHitPendingToConfirmed 命中待确认 → 人工确认。
	TransitionHitPendingToConfirmed = "hit_pending→confirmed"
	// TransitionHitPendingToDismissed 命中待确认 → 人工驳回。
	TransitionHitPendingToDismissed = "hit_pending→dismissed"
	// TransitionConfirmedToDispatched 人工确认 → 派单成功。
	TransitionConfirmedToDispatched = "confirmed→dispatched"
	// TransitionDispatchedToReverted 派单成功 → 撤回。
	TransitionDispatchedToReverted = "dispatched→reverted"
)

// Entry 审计链上的一条留痕。
//
// 字段分三组：**谁 / 哪条结论**（规则、版本、表达式、阈值）、**凭什么**
// （证据行引用、绑定来源）、**后来怎么了**（确认人、派单时间、工单号、状态迁移）。
type Entry struct {
	// Seq 序号（从 1 起，链内连续）。
	Seq int `json:"seq"`
	// At 事件时点（UTC）。
	At time.Time `json:"at"`
	// Event 事件名（见上面的事件常量）。
	Event string `json:"event"`
	// DeviceCode 厂商侧设备编号。
	DeviceCode string `json:"device_code,omitempty"`
	// AssetNo 权威实体键（台账资产编号）。
	AssetNo string `json:"asset_no,omitempty"`
	// RuleSetID 产出该判定的规则集 id。
	RuleSetID string `json:"rule_set_id,omitempty"`
	// RuleSetVersion 产出该判定的规则集版本。
	RuleSetVersion string `json:"rule_set_version,omitempty"`
	// RuleID 命中的规则 id。
	RuleID string `json:"rule_id,omitempty"`
	// Expr 判定表达式原文。
	//
	// 表达式要跟结论一起留着：结论说「低于阈值线」，表达式说的是
	// 「跟哪一段比、比的是哪个指标、阈值几成」。
	Expr string `json:"expr,omitempty"`
	// For 持续时长要求（如 7d：连续多少天才算命中）。
	For string `json:"for,omitempty"`
	// BaselineAlgorithm 基线算法（自身同期 / 同类设备同期 / 滚动中位数）。
	BaselineAlgorithm string `json:"baseline_algorithm,omitempty"`
	// BaselineVersion 基线口径版本。
	BaselineVersion string `json:"baseline_version,omitempty"`
	// Threshold 本次判定用的闲置阈值比例。
	Threshold float64 `json:"threshold,omitempty"`
	// ThresholdLine 本次判定用的阈值线（基线 × 阈值，单位与使用量一致）。
	ThresholdLine float64 `json:"threshold_line,omitempty"`
	// FactRowRefs 证据行引用（每条指回原始流水行号）。
	FactRowRefs []string `json:"fact_row_refs,omitempty"`
	// EntityBindingSource 实体绑定来源（一级显式映射 / 一级规则匹配 / 人工确认）。
	EntityBindingSource string `json:"entity_binding_source,omitempty"`
	// StateTransition 状态迁移串（从 → 到）。
	StateTransition string `json:"state_transition,omitempty"`
	// ConfirmedBy 人工确认人。
	ConfirmedBy string `json:"confirmed_by,omitempty"`
	// ConfirmedAt 人工确认时间。
	ConfirmedAt time.Time `json:"confirmed_at,omitempty"`
	// DispatchedAt 派单时间。
	DispatchedAt time.Time `json:"dispatched_at,omitempty"`
	// TicketNo ITSM 工单号。
	TicketNo string `json:"ticket_no,omitempty"`
	// IdempotencyKey 幂等键（把审计条目与派单台账对上）。
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	// WindowStart 近期窗口起（YYYY-MM-DD）。
	WindowStart string `json:"window_start,omitempty"`
	// WindowEnd 近期窗口止（YYYY-MM-DD）。
	WindowEnd string `json:"window_end,omitempty"`
	// Verdict 结论取值（idle / not_idle / insufficient_data / ambiguous）。
	Verdict string `json:"verdict,omitempty"`
	// Note 一句话说明（人写的话：为什么撤回、为什么驳回）。
	Note string `json:"note,omitempty"`
	// DedupKey 幂等去重键（同一件事只留一条）。
	DedupKey string `json:"dedup_key,omitempty"`
	// PrevHash 上一条的哈希（链首为空）。
	PrevHash string `json:"prev_hash,omitempty"`
	// Hash 本条的哈希。
	Hash string `json:"hash"`
}

// canonical 渲染参与哈希计算的规范串。
//
// 字段顺序固定、分隔符固定 —— 哈希算的是**同一条记录的唯一写法**：
// 换台机器、换个 Go 版本都要算出同一个值，否则「校验通过」就成了空话。
func (e Entry) canonical() string {
	refs := append([]string(nil), e.FactRowRefs...)
	return strings.Join([]string{
		strconv.Itoa(e.Seq),
		e.At.UTC().Format(time.RFC3339Nano),
		e.Event,
		e.DeviceCode,
		e.AssetNo,
		e.RuleSetID,
		e.RuleSetVersion,
		e.RuleID,
		e.Expr,
		e.For,
		e.BaselineAlgorithm,
		e.BaselineVersion,
		strconv.FormatFloat(e.Threshold, 'f', -1, 64),
		strconv.FormatFloat(e.ThresholdLine, 'f', -1, 64),
		strings.Join(refs, ","),
		e.EntityBindingSource,
		e.StateTransition,
		e.ConfirmedBy,
		e.ConfirmedAt.UTC().Format(time.RFC3339Nano),
		e.DispatchedAt.UTC().Format(time.RFC3339Nano),
		e.TicketNo,
		e.IdempotencyKey,
		e.WindowStart,
		e.WindowEnd,
		e.Verdict,
		e.Note,
		e.DedupKey,
		e.PrevHash,
	}, "|")
}

// computeHash 算本条的哈希。
func (e Entry) computeHash() string {
	sum := sha256.Sum256([]byte(e.canonical()))
	return hex.EncodeToString(sum[:])
}

// DedupKeyOf 算一件事的去重键。
//
// 「同一件事」= 同一事件 + 同一台设备 + 同一规则 + 同一窗口。
//
// 为什么需要它：同一份流水反复跑 report、同一张单反复重投，审计链不该
// 越堆越长。同一件事只留第一条，后来的重跑靠去重键认出来是**同一件事**，
// 直接返回既有条目（链不动）。但「派单失败 → 重投 → 派单成功」不是同一件事
// （事件名不同），两条都要留 —— 失败过这件事本身就该查得到。
func DedupKeyOf(event, deviceCode, assetNo, ruleID, windowStart, windowEnd string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{
		event, deviceCode, assetNo, ruleID, windowStart, windowEnd,
	}, "|")))
	return hex.EncodeToString(sum[:])
}

// summary 一行摘要（命令行与冲突队列用）。
func (e Entry) summary() string {
	key := e.AssetNo
	if key == "" {
		key = e.DeviceCode
	}
	return fmt.Sprintf("#%d %s %s %s", e.Seq, e.At.UTC().Format(time.RFC3339), e.Event, key)
}
