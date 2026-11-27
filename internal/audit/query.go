package audit

import (
	"sort"
	"strings"
	"time"
)

// Filter 审计链查询条件（各项之间是「与」关系；空值 = 不限）。
type Filter struct {
	// DeviceCode 厂商侧设备编号。
	DeviceCode string
	// AssetNo 权威实体键（台账资产编号）。
	AssetNo string
	// RuleID 规则 id。
	RuleID string
	// Event 事件名。
	Event string
	// From 起始时点（含）。
	From time.Time
	// To 截止时点（含）。
	To time.Time
	// Limit 最多返回多少条（0 = 不限）。
	Limit int
}

// Query 按条件查审计链，返回的条目按序号升序。
//
// 查询口径是「链上顺序」而不是「时点顺序」：链序号是唯一可信的先后关系
// （时点可以写错，序号改不了 —— 改了哈希就对不上）。
func (c *Chain) Query(f Filter) []Entry {
	c.mu.Lock()
	defer c.mu.Unlock()

	out := make([]Entry, 0, len(c.entries))
	for _, e := range c.entries {
		if !matchDevice(*e, f) {
			continue
		}
		if f.RuleID != "" && e.RuleID != f.RuleID {
			continue
		}
		if f.Event != "" && e.Event != f.Event {
			continue
		}
		if !f.From.IsZero() && e.At.Before(f.From) {
			continue
		}
		if !f.To.IsZero() && e.At.After(f.To) {
			continue
		}
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out
}

// matchDevice 判断条目是否命中设备条件（厂商编号与资产编号认其一即可）。
func matchDevice(e Entry, f Filter) bool {
	if f.DeviceCode == "" && f.AssetNo == "" {
		return true
	}
	if f.DeviceCode != "" && e.DeviceCode == f.DeviceCode {
		return true
	}
	if f.AssetNo != "" && e.AssetNo == f.AssetNo {
		return true
	}
	return false
}

// Step 轨迹上的一步。
type Step struct {
	// Seq 链上序号。
	Seq int `json:"seq"`
	// At 事件时点。
	At time.Time `json:"at"`
	// Event 事件名。
	Event string `json:"event"`
	// StateTransition 状态迁移串。
	StateTransition string `json:"state_transition,omitempty"`
	// RuleID 规则 id。
	RuleID string `json:"rule_id,omitempty"`
	// RuleSetVersion 规则集版本。
	RuleSetVersion string `json:"rule_set_version,omitempty"`
	// Verdict 结论取值。
	Verdict string `json:"verdict,omitempty"`
	// ConfirmedBy 确认人。
	ConfirmedBy string `json:"confirmed_by,omitempty"`
	// TicketNo 工单号。
	TicketNo string `json:"ticket_no,omitempty"`
	// EvidenceRefs 证据行引用。
	EvidenceRefs []string `json:"evidence_refs,omitempty"`
	// Note 一句话说明。
	Note string `json:"note,omitempty"`
}

// Trajectory 一台设备的完整判定与派单轨迹。
//
// 回答的是设备科最会问的那句：「这台设备这一期到底怎么回事？」——
// 从哪条规则判的、拿哪几行算的、谁确认的、工单号多少、中途撤没撤。
type Trajectory struct {
	// DeviceKey 查的时候用的设备键（厂商编号或资产编号）。
	DeviceKey string `json:"device_key"`
	// Steps 轨迹上的每一步（按链上序号升序）。
	Steps []Step `json:"steps"`
	// FinalState 最后一步的状态迁移终点。
	FinalState string `json:"final_state,omitempty"`
	// RuleID 这条轨迹涉及的规则 id。
	RuleID string `json:"rule_id,omitempty"`
	// RuleSetVersion 这条轨迹涉及的规则集版本。
	RuleSetVersion string `json:"rule_set_version,omitempty"`
	// Verdict 这条轨迹的结论。
	Verdict string `json:"verdict,omitempty"`
	// ConfirmedBy 确认人。
	ConfirmedBy string `json:"confirmed_by,omitempty"`
	// TicketNo 工单号。
	TicketNo string `json:"ticket_no,omitempty"`
	// EvidenceRefs 证据行引用（去重后按链上顺序）。
	EvidenceRefs []string `json:"evidence_refs,omitempty"`
	// FirstAt 轨迹起点时点。
	FirstAt time.Time `json:"first_at,omitempty"`
	// LastAt 轨迹终点时点。
	LastAt time.Time `json:"last_at,omitempty"`
}

// Replay 回放一台设备的完整轨迹。
//
// deviceKey 可以是厂商编号，也可以是资产编号 —— 院内两套编码并存，
// 人记得住哪套就报哪套。
//
// 轨迹里没有的设备返回一条空轨迹（不报错）：「这台设备这一期没有留痕」
// 本身就是一个结论，命令层会把它说清楚。
func (c *Chain) Replay(deviceKey string) Trajectory {
	c.mu.Lock()
	defer c.mu.Unlock()

	traj := Trajectory{DeviceKey: deviceKey, Steps: []Step{}}
	seen := map[string]bool{}
	for _, e := range c.entries {
		if e.DeviceCode != deviceKey && e.AssetNo != deviceKey {
			continue
		}
		step := Step{
			Seq:             e.Seq,
			At:              e.At,
			Event:           e.Event,
			StateTransition: e.StateTransition,
			RuleID:          e.RuleID,
			RuleSetVersion:  e.RuleSetVersion,
			Verdict:         e.Verdict,
			ConfirmedBy:     e.ConfirmedBy,
			TicketNo:        e.TicketNo,
			EvidenceRefs:    append([]string(nil), e.FactRowRefs...),
			Note:            e.Note,
		}
		traj.Steps = append(traj.Steps, step)
		if traj.FirstAt.IsZero() {
			traj.FirstAt = e.At
		}
		traj.LastAt = e.At
		if traj.RuleID == "" {
			traj.RuleID = e.RuleID
		}
		if traj.RuleSetVersion == "" {
			traj.RuleSetVersion = e.RuleSetVersion
		}
		if traj.Verdict == "" && e.Verdict != "" {
			traj.Verdict = e.Verdict
		}
		if e.ConfirmedBy != "" {
			traj.ConfirmedBy = e.ConfirmedBy
		}
		if e.TicketNo != "" {
			traj.TicketNo = e.TicketNo
		}
		for _, r := range e.FactRowRefs {
			if r == "" || seen[r] {
				continue
			}
			seen[r] = true
			traj.EvidenceRefs = append(traj.EvidenceRefs, r)
		}
		if e.StateTransition != "" {
			parts := strings.Split(e.StateTransition, "→")
			traj.FinalState = parts[len(parts)-1]
		}
	}
	return traj
}

// CountByEvent 统计各事件的条数（体检用）。
func (c *Chain) CountByEvent() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]int{}
	for _, e := range c.entries {
		out[e.Event]++
	}
	return out
}
