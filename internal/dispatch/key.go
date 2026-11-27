// Package dispatch 是出站写回层：人工确认之后的幂等派单与台账状态回写。
//
// 为什么写回层要有自己的包：判定结论本身**不改变任何业务状态** ——
// 一张清单摆在信息科面前，设备科还得自己照着清单一张张派工单、一样样改台账。
// 「这台机器闲置」这件事只有落到 ITSM 工单与资产台账上，才算真的推进了。
// 本包就是那条路径：确认 → 幂等派单 → 回写台账 → 落审计链。
//
// 本条任务落的是**幂等地基**（工单客户端在 id 39，台账回写与写回状态机在
// id 40，退避重投与冲突队列的调度在 id 41）：
//
//  1. 幂等键只吃四个字段（设备编号 / 规则 id / 窗口起止），**与时间戳、
//     重试次数无关** —— 同一台设备、同一规则、同一窗口永远算出同一个键，
//     重投不会产生第二张工单。
//  2. 派单台账（dispatch_log）在**外呼之前**就把这条键占住（预留 → 外呼 →
//     结算）。这样「工单派出去了但台账里没记录」不可能发生 —— 崩在中间也
//     只是留下一条 pending 记录，重启后重投不会多派一张。
//  3. 派单前先查台账：命中同键且内容一致就直接返回既有工单号，**不发外呼**。
//  4. 同键但内容不同（口径版本、窗口、阈值、证据行变了）不硬发：落
//     IDEMPOTENCY_KEY_CONFLICT，进冲突队列等人工裁决 —— 拿同一把幂等键
//     发两份不一样的内容，上游要么拒、要么把第一份覆盖掉。
//
// 与源产品主路径的关系（只借鉴语义，不抄代码）：源产品的出站推送是
// 「构造请求 → TryPush 进本地持久队列 → 队列满返回可重试错误 → 落盘重启
// 不丢」，本包把这条链换成院内的「算幂等键 → 查派单台账 → 台账占位 → 外呼
// ITSM → 结算台账」。差别有一处是刻意的：源产品提供了「推送失败就丢样本」
// 的开关，本产品**没有这个开关** —— 外呼失败只记失败与重试次数，不静默丢。
package dispatch

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"device-utilization-review/internal/errcode"
)

// stage 本层在统一错误码表里的阶段名。
const stage = "dispatch"

// KeyInput 幂等键的四个输入。
//
// 只有这四个字段进键：它们回答的是「**是不是同一件事**」。
// 「内容有没有变」由内容指纹（见 Content.Fingerprint）回答，两件事分开管。
type KeyInput struct {
	// DeviceCode 厂商侧设备编号。
	DeviceCode string
	// RuleID 命中的规则 id。
	RuleID string
	// WindowStart 近期窗口起（YYYY-MM-DD）。
	WindowStart string
	// WindowEnd 近期窗口止（YYYY-MM-DD）。
	WindowEnd string
}

// IdempotencyKey 计算幂等键：sha256(device_code|rule_id|window_start|window_end)。
//
// 与 docs/interfaces.md §6 的请求头规范逐字对齐：外呼时这个值原样放进
// `Idempotency-Key` 头，上游据此保证同一把键只对应一张工单。
//
// 四条纪律：
//
//  1. 只吃这四个字段 —— 时间戳与重试次数一律不进来。服务重启、同一台设备
//     明天再判一次、失败重投三次，键都是同一个。
//  2. 口径版本、阈值、确认人一律不进来 —— 那些属于「内容」。键管「同一件事」，
//     指纹管「内容变没变」，混在一起就会出现「换个口径就得重发一遍」这类错。
//  3. 四个字段缺一不可 —— 缺字段算出来的键是**另一件事**的键。与其算出一个
//     看着能用、实际会撞车的键，不如直接报错。
//  4. 键本身不保密也不需要保密：它是 sha256 摘要，不含任何患者信息。
func IdempotencyKey(in KeyInput) (string, error) {
	missing := make([]string, 0, 4)
	if strings.TrimSpace(in.DeviceCode) == "" {
		missing = append(missing, "设备编号")
	}
	if strings.TrimSpace(in.RuleID) == "" {
		missing = append(missing, "规则 id")
	}
	if strings.TrimSpace(in.WindowStart) == "" {
		missing = append(missing, "窗口起")
	}
	if strings.TrimSpace(in.WindowEnd) == "" {
		missing = append(missing, "窗口止")
	}
	if len(missing) > 0 {
		return "", errcode.New(errcode.CodeIdempotencyKeyInvalid, stage, in.DeviceCode,
			"算幂等键缺字段："+strings.Join(missing, "、"))
	}
	raw := strings.Join([]string{
		strings.TrimSpace(in.DeviceCode),
		strings.TrimSpace(in.RuleID),
		strings.TrimSpace(in.WindowStart),
		strings.TrimSpace(in.WindowEnd),
	}, "|")
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:]), nil
}

// Content 一次派单的内容：键管「同一件事」，指纹管「内容有没有变」。
//
// 指纹覆盖的字段都是「变了就说明这是另一件事」的字段：口径版本、窗口、
// 阈值、基线口径版本、证据行、建议动作。
//
// **确认人不进指纹**：换一个设备科的人确认同一条结论，不是另一件事 ——
// 那是同一条结论的第二次确认，应该复用既有工单而不是报冲突。
// 台账里记的是**首次**确认人。
type Content struct {
	// RuleID 命中的规则 id。
	RuleID string `json:"rule_id"`
	// RuleSetVersion 产出该判定的规则集版本。
	RuleSetVersion string `json:"rule_set_version"`
	// WindowStart 近期窗口起（YYYY-MM-DD）。
	WindowStart string `json:"window_start"`
	// WindowEnd 近期窗口止（YYYY-MM-DD）。
	WindowEnd string `json:"window_end"`
	// Threshold 本次判定用的闲置阈值比例。
	Threshold float64 `json:"threshold"`
	// BaselineVersion 基线口径版本。
	BaselineVersion string `json:"baseline_version"`
	// EvidenceRows 证据行引用（原始文件行号或接口片段定位）。
	EvidenceRows []string `json:"evidence_rows"`
	// SuggestedAction 建议动作（调拨 / 返修 / 报废 …）。
	SuggestedAction string `json:"suggested_action"`
}

// Fingerprint 计算内容指纹：sha256(内容各字段)。
//
// 指纹与幂等键**互相独立**：键相同而指纹不同，就是「同一把钥匙开了两把锁」，
// 落 IDEMPOTENCY_KEY_CONFLICT 进冲突队列。
//
// 证据行按字典序排序后再算：证据链是同一批流水的时间序，但指纹只关心
// 「是不是同一批证据」，不关心列出来的先后 —— 否则换个采集顺序就报冲突。
func (c Content) Fingerprint() string {
	rows := make([]string, 0, len(c.EvidenceRows))
	for _, r := range c.EvidenceRows {
		if strings.TrimSpace(r) == "" {
			continue
		}
		rows = append(rows, strings.TrimSpace(r))
	}
	sort.Strings(rows)
	raw := strings.Join([]string{
		strings.TrimSpace(c.RuleID),
		strings.TrimSpace(c.RuleSetVersion),
		strings.TrimSpace(c.WindowStart),
		strings.TrimSpace(c.WindowEnd),
		strconv.FormatFloat(c.Threshold, 'f', 6, 64),
		strings.TrimSpace(c.BaselineVersion),
		strings.Join(rows, ","),
		strings.TrimSpace(c.SuggestedAction),
	}, "|")
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// Summary 内容的单行摘要：给冲突队列与命令行看。
func (c Content) Summary() string {
	return fmt.Sprintf("规则 %s（规则集 %s）/ 窗口 %s~%s / 阈值 %.4g / 基线 %s / 证据 %d 行 / 建议 %s",
		c.RuleID, c.RuleSetVersion, c.WindowStart, c.WindowEnd, c.Threshold,
		c.BaselineVersion, len(c.EvidenceRows), c.SuggestedAction)
}

// KeyInputOf 从请求里取幂等键的四个输入。
func (r DispatchRequest) KeyInput() KeyInput {
	return KeyInput{
		DeviceCode:  r.DeviceCode,
		RuleID:      r.RuleID,
		WindowStart: r.WindowStart,
		WindowEnd:   r.WindowEnd,
	}
}

// ContentOf 从请求里取派单内容。
func (r DispatchRequest) Content() Content {
	return Content{
		RuleID:          r.RuleID,
		RuleSetVersion:  r.RuleSetVersion,
		WindowStart:     r.WindowStart,
		WindowEnd:       r.WindowEnd,
		Threshold:       r.Threshold,
		BaselineVersion: r.BaselineVersion,
		EvidenceRows:    r.EvidenceRows,
		SuggestedAction: r.SuggestedAction,
	}
}
