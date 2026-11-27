package forstate

import (
	"fmt"
	"time"
)

// 这一份文件放的是状态机的**边界**行为：间隔策略怎么落到依据里、
// 保留期还剩多久、断档怎么锚定、时点回拨怎么挡。
//
// 为什么要单独一份：状态机的「主干」（命中就 pending、满期就 firing、
// 缺席就移除或保留）容易懂，也最容易写对；难的是**边界** ——
//
//	命中刚满期，结论要等保留期过才复位；
//	复位之后又命中，重新计数，不能拿上一段的连续天数接着算；
//	采集断了十天，这十天里到底算不算「连续」；
//	评估时点往回走，计数不能倒退，也不能凭空多出一条 firing。
//
// 这些边界在真实院内天天发生（采集断档、厂商补数、评估重跑），
// 每一条都要有确定的行为和能点回去的依据。

// gapNoteLocked 生成间隔说明，写进依据。
//
// **每一条依据都要说清三件事**：走的哪条间隔策略、这一轮隔了多久、
// 有没有断档。「这台设备连续 7 天没动」这句话要能站住，评审的人得
// 看得见这 7 天里有没有采不到数的盲区 —— 有盲区就得写出来，不能
// 让它藏在计数器里。
//
// 两条策略：
//
//	连续计（continuous）  按真实经过时间计，与源产品一致
//	                      （源 alerting.go:596 `ts.Sub(a.ActiveAt) >= ar.For`）。
//	                      断档期间照样计时，但依据里注明「断档天数未采集」。
//	重新计数（recount）    间隔超过采样周期（MaxGap）就把计数起点重置
//	                      到本轮 —— 采集断档就别声称「连续」。
//
// 第二个返回值是「这一轮是否断档」（间隔超过 MaxGap）。
func (m *Machine) gapNoteLocked(prev, cur time.Time) (string, bool) {
	if prev.IsZero() {
		return fmt.Sprintf("；间隔策略：%s（首轮评估，无上一轮间隔）", m.gapPolicy), false
	}
	gap, exceeded := m.gapExceeded(prev, cur)
	switch m.gapPolicy {
	case GapPolicyRecount:
		if exceeded {
			return fmt.Sprintf("；间隔策略：重新计数（距上一轮评估 %s，超过采样周期 %s，按重新计数处理，计数起点已重置到本轮）",
				humanDuration(gap), humanDuration(m.maxGap)), true
		}
		return fmt.Sprintf("；间隔策略：重新计数（距上一轮评估 %s，未超过采样周期 %s）",
			humanDuration(gap), humanDuration(m.maxGap)), false
	default:
		if exceeded {
			return fmt.Sprintf("；间隔策略：连续计（距上一轮评估 %s，超过采样周期 %s，采集断档，按真实经过时间计，断档天数未采集）",
				humanDuration(gap), humanDuration(m.maxGap)), true
		}
		return fmt.Sprintf("；间隔策略：连续计（距上一轮评估 %s）", humanDuration(gap)), false
	}
}

// gapExceeded 判断两轮之间是否**断档**：间隔超过采样周期（MaxGap）。
//
// MaxGap 为 0 表示「不判断档」—— 这时两条计时都按源产品的口径走
// （保留期从第一次没命中起算、for 按真实经过时间计）。
//
// 返回的两个值分别是：真实间隔、是否断档。
func (m *Machine) gapExceeded(prev, cur time.Time) (time.Duration, bool) {
	if prev.IsZero() {
		return 0, false
	}
	gap := cur.Sub(prev)
	return gap, m.maxGap > 0 && gap > m.maxGap
}

// RetentionInfo 保留期状态：界面要回答的那句「这条结论还剩多久自动撤销」。
type RetentionInfo struct {
	// State 告警当前状态。
	State State `json:"state"`
	// InRetention 是否处在保留期窗口内（结论仍然成立，但已经不命中了）。
	InRetention bool `json:"in_retention"`
	// Since 保留期计时起点。
	Since time.Time `json:"since"`
	// ExpiresAt 保留期到期的时点（到期即自动复位）。
	ExpiresAt time.Time `json:"expires_at"`
	// Remaining 到期还剩多久（已到期为 0）。
	Remaining time.Duration `json:"remaining"`
	// LastHitTime 最近一次实际命中的时点。
	LastHitTime time.Time `json:"last_hit_time"`
	// Reason 一句话说明当前处于什么情况。
	Reason string `json:"reason"`
}

// RetentionInfo 取一条告警的保留期状态。
//
// 界面用它回答三件事：结论还成立吗？还剩多久自动撤销？为什么？
// 设备科最怕的是「这条闲置结论什么时候自己消失」说不清 ——
// 说不清就只能一直挂着，或者被人工忘掉。
func (m *Machine) RetentionInfo(ruleID, entityKey string, at time.Time) (RetentionInfo, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	a, ok := m.alerts[Key(ruleID, entityKey)]
	if !ok {
		return RetentionInfo{}, false
	}
	info := RetentionInfo{
		State:       a.State,
		Since:       a.KeepFiringSince,
		LastHitTime: a.LastHitTime,
	}
	p, hasParams := m.params[ruleID]
	switch {
	case a.State != StateFiring:
		info.Reason = fmt.Sprintf("结论不在保留期（当前状态 %s）", a.State)
		return info, true
	case !hasParams:
		info.Reason = "规则没有登记保留期参数"
		return info, true
	case p.KeepFiringFor <= 0:
		info.Reason = "该规则未登记保留期，本轮不命中即复位"
		return info, true
	case a.KeepFiringSince.IsZero():
		// 本轮还在命中：保留期计时已清零，随时可能开始计。
		info.InRetention = true
		info.ExpiresAt = at.Add(p.KeepFiringFor)
		info.Remaining = p.KeepFiringFor
		info.Reason = "本轮仍在命中，保留期计时已清零"
		return info, true
	default:
		info.InRetention = true
		info.ExpiresAt = a.KeepFiringSince.Add(p.KeepFiringFor)
		info.Remaining = info.ExpiresAt.Sub(at)
		if info.Remaining < 0 {
			info.Remaining = 0
		}
		info.Reason = fmt.Sprintf("保留期 %s，从 %s 起算，到 %s 复位",
			humanDuration(p.KeepFiringFor), formatTime(a.KeepFiringSince), formatTime(info.ExpiresAt))
		return info, true
	}
}

// GapPolicyName 返回间隔策略的中文名（配置体检表与界面用）。
func GapPolicyName(p GapPolicy) string {
	switch p {
	case GapPolicyRecount:
		return "重新计数"
	case GapPolicyContinuous:
		return "连续计"
	default:
		return string(p)
	}
}
