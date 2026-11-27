package forstate

import (
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/errcode"
)

// 这一组测试钉的是状态机的**边界**：命中刚满期、保留期刚到期、复位之后
// 又命中、采集断了十天、评估时点往回走。
//
// 主干语义（命中就 pending、满期就 firing、缺席就移除）在 forstate_test.go
// 里对着源产品 `app/vmalert/rule/alerting.go` 的行号逐条钉过了；这里钉的是
// 「容易写错的那几步」—— 每一条都对应院内真实会发生的一种情况：
// 采集断档、厂商补数、评估重跑、结论自动撤销。

// boundaryMachine 造一台带间隔策略的状态机。
func boundaryMachine(t *testing.T, forD, keepD time.Duration, policy GapPolicy, maxGap time.Duration) *Machine {
	t.Helper()
	m, err := New(Options{
		Params:    []Params{{RuleID: ruleID, For: forD, KeepFiringFor: keepD}},
		Store:     NewMemoryStore(),
		GapPolicy: policy,
		MaxGap:    maxGap,
	})
	if err != nil {
		t.Fatalf("建状态机失败：%v", err)
	}
	return m
}

// deviceKey 本组测试用的设备实体键。
const deviceKey = "ZC-2022-0308"

// ——————————————————————————————————————————————————————————————
// 边界一：保留期内条件消失
// ——————————————————————————————————————————————————————————————

// TestBoundaryRetentionKeepsConclusionWhileInsideWindow 保留期内条件消失：
// 结论保持成立、不复位、不写撤销时点，依据里写明还剩多久。
func TestBoundaryRetentionKeepsConclusionWhileInsideWindow(t *testing.T) {
	m := boundaryMachine(t, 0, 3*24*time.Hour, GapPolicyContinuous, 0)
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target(deviceKey, baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	// 条件消失：本轮不再命中
	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 1),
		Targets:  nil,
	})
	if err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	if !hasAction(ts, ActionKeepFiring) {
		t.Fatalf("保留期内应记 keep_firing，实际动作 %v", actionsOf(ts))
	}
	if hasAction(ts, ActionResolved) {
		t.Errorf("保留期内不应复位，实际动作 %v", actionsOf(ts))
	}
	a, _ := m.Alert(ruleID, deviceKey)
	if a.State != StateFiring {
		t.Errorf("状态 = %s, 期望仍是 firing", a.State)
	}
	if !a.ResolvedAt.IsZero() {
		t.Errorf("保留期内不应写撤销时点，实际 %s", a.ResolvedAt)
	}
	if !a.KeepFiringSince.Equal(baseTime.AddDate(0, 0, 1)) {
		t.Errorf("保留期起点 = %s, 期望 %s（第一次没命中的那一轮）",
			a.KeepFiringSince, baseTime.AddDate(0, 0, 1))
	}
	// 依据里要写明还剩多久
	found := false
	for _, tr := range ts {
		if tr.Action == ActionKeepFiring && strings.Contains(tr.Detail, "还剩") {
			found = true
		}
	}
	if !found {
		t.Errorf("依据里应写明保留期还剩多久，实际 %v", ts)
	}
}

// TestBoundaryRetentionExpiresExactlyOnBoundary 保留期**恰好**到期即复位。
//
// 边界口径是「到点就复位」（>= 而非 >）：保留 2 天，第 3 天（距起点整
// 2 天）就该撤销，不能多挂一天 —— 挂着就意味着又派了一张多余的工单。
func TestBoundaryRetentionExpiresExactlyOnBoundary(t *testing.T) {
	m := boundaryMachine(t, 0, 2*24*time.Hour, GapPolicyContinuous, 0)
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target(deviceKey, baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	// 第 2 天：第一次没命中 → 保留期计时起点
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 1),
		Targets:  nil,
	}); err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	// 第 3 天：距起点整 2 天 → 到点复位
	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 3),
		Targets:  nil,
	})
	if err != nil {
		t.Fatalf("第 3 轮失败：%v", err)
	}
	if !hasAction(ts, ActionResolved) {
		t.Fatalf("保留期到点应复位，实际动作 %v", actionsOf(ts))
	}
	a, _ := m.Alert(ruleID, deviceKey)
	if a.State != StateInactive {
		t.Errorf("状态 = %s, 期望 inactive", a.State)
	}
	if !a.ResolvedAt.Equal(baseTime.AddDate(0, 0, 3)) {
		t.Errorf("撤销时点 = %s, 期望 %s", a.ResolvedAt, baseTime.AddDate(0, 0, 3))
	}
}

// ——————————————————————————————————————————————————————————————
// 边界二：复位之后又命中
// ——————————————————————————————————————————————————————————————

// TestBoundaryAfterResetPendingRecountsFromZero 复位之后又命中：
// 重新累计持续时长（不能拿上一段的连续天数接着算），并且不再挂着
// 上一条结论的成立时点。
func TestBoundaryAfterResetPendingRecountsFromZero(t *testing.T) {
	m := boundaryMachine(t, 3*24*time.Hour, 2*24*time.Hour, GapPolicyContinuous, 0)
	// 第 1 天命中 → pending
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target(deviceKey, baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	// 第 4 天命中 → 满 3 天，转 firing
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 3),
		Targets:  []Target{target(deviceKey, baseTime.AddDate(0, 0, 3))},
	}); err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	a, _ := m.Alert(ruleID, deviceKey)
	if a.State != StateFiring {
		t.Fatalf("前置条件不成立：状态 = %s, 期望 firing", a.State)
	}
	oldFiredAt := a.FiredAt
	// 第 5 天第一次没命中 → 保留期计时开始；第 7 天到期复位
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 4),
		Targets:  nil,
	}); err != nil {
		t.Fatalf("第 3 轮失败：%v", err)
	}
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 6),
		Targets:  nil,
	}); err != nil {
		t.Fatalf("第 4 轮失败：%v", err)
	}
	a, _ = m.Alert(ruleID, deviceKey)
	if a.State != StateInactive {
		t.Fatalf("前置条件不成立：状态 = %s, 期望 inactive", a.State)
	}
	// 第 8 天再次命中 → 回到 pending，重新累计
	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 7),
		Targets:  []Target{target(deviceKey, baseTime.AddDate(0, 0, 7))},
	})
	if err != nil {
		t.Fatalf("第 5 轮失败：%v", err)
	}
	if !hasAction(ts, ActionReactivated) {
		t.Fatalf("复位后再次命中应记 reactivated，实际动作 %v", actionsOf(ts))
	}
	if hasAction(ts, ActionActivated) {
		t.Errorf("for 未满不应重新成立，实际动作 %v", actionsOf(ts))
	}
	a, _ = m.Alert(ruleID, deviceKey)
	if a.State != StatePending {
		t.Errorf("状态 = %s, 期望 pending", a.State)
	}
	if !a.ActiveAt.Equal(baseTime.AddDate(0, 0, 7)) {
		t.Errorf("计数起点 = %s, 期望重置为 %s", a.ActiveAt, baseTime.AddDate(0, 0, 7))
	}
	if a.PendingRounds != 1 {
		t.Errorf("连续轮数 = %d, 期望重置为 1", a.PendingRounds)
	}
	// 上一条结论的成立时点不能还挂着：它已经撤销了
	if !a.FiredAt.IsZero() {
		t.Errorf("复位后重新观察不应挂着上一条结论的成立时点，实际 %s（上一条是 %s）",
			a.FiredAt, oldFiredAt)
	}
	// 但撤销时点要留着 —— 那是这段空窗的历史
	if a.ResolvedAt.IsZero() {
		t.Error("复位后重新观察应保留上一条结论的撤销时点")
	}
	// 依据里点名上一条结论什么时候撤销的
	found := false
	for _, tr := range ts {
		if tr.Action == ActionReactivated && strings.Contains(tr.Detail, "撤销") {
			found = true
		}
	}
	if !found {
		t.Errorf("依据里应说明上一条结论已撤销，实际 %v", ts)
	}
}

// TestBoundaryReactivatedForNotMetDoesNotFire 复位后 for 未满，攒不满
// 就不重新成立 —— 「连续」这句话不能靠两段拼起来。
func TestBoundaryReactivatedForNotMetDoesNotFire(t *testing.T) {
	m := boundaryMachine(t, 5*24*time.Hour, 1*24*time.Hour, GapPolicyContinuous, 0)
	// 第 1 天命中 → pending
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target(deviceKey, baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	// 第 6 天命中 → 满 5 天，转 firing
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 5),
		Targets:  []Target{target(deviceKey, baseTime.AddDate(0, 0, 5))},
	}); err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	// 第 7 天没命中（保留期 1 天计时开始）→ 第 8 天复位
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 6),
		Targets:  nil,
	}); err != nil {
		t.Fatalf("第 3 轮失败：%v", err)
	}
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 7),
		Targets:  nil,
	}); err != nil {
		t.Fatalf("第 4 轮失败：%v", err)
	}
	// 第 9 天再次命中 → 重新 pending，但只连续了 1 天，for=5 天未满
	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 8),
		Targets:  []Target{target(deviceKey, baseTime.AddDate(0, 0, 8))},
	})
	if err != nil {
		t.Fatalf("第 5 轮失败：%v", err)
	}
	if hasAction(ts, ActionActivated) {
		t.Errorf("for 未满不应重新成立，实际动作 %v", actionsOf(ts))
	}
	a, _ := m.Alert(ruleID, deviceKey)
	if a.State != StatePending {
		t.Errorf("状态 = %s, 期望 pending", a.State)
	}
	if !a.ActiveAt.Equal(baseTime.AddDate(0, 0, 8)) {
		t.Errorf("计数起点 = %s, 期望重置为 %s", a.ActiveAt, baseTime.AddDate(0, 0, 8))
	}
}

// ——————————————————————————————————————————————————————————————
// 边界三：评估跳空（采集断档）
// ——————————————————————————————————————————————————————————————

// TestBoundaryEvalGapRecountResetsCounter 跳空 + 重新计数策略：
// 间隔超过采样周期就重新累计，依据里注明走的哪条策略、隔了多久。
func TestBoundaryEvalGapRecountResetsCounter(t *testing.T) {
	m := boundaryMachine(t, 7*24*time.Hour, 0, GapPolicyRecount, 24*time.Hour)
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target(deviceKey, baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	// 第 4 天才再评估（隔了 3 天 > 采样周期 1 天）
	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 3),
		Targets:  []Target{target(deviceKey, baseTime.AddDate(0, 0, 3))},
	})
	if err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	a, _ := m.Alert(ruleID, deviceKey)
	if !a.ActiveAt.Equal(baseTime.AddDate(0, 0, 3)) {
		t.Errorf("计数起点 = %s, 期望重置为 %s", a.ActiveAt, baseTime.AddDate(0, 0, 3))
	}
	if a.PendingRounds != 1 {
		t.Errorf("连续轮数 = %d, 期望重置为 1", a.PendingRounds)
	}
	if a.LastGap != 3*24*time.Hour {
		t.Errorf("记录的间隔 = %s, 期望 3 天", a.LastGap)
	}
	if !a.LastGapExceeded {
		t.Error("间隔超过采样周期应标记为断档")
	}
	// 依据里要写明策略与间隔
	found := false
	for _, tr := range ts {
		if tr.Action == ActionHeld &&
			strings.Contains(tr.Detail, "重新计数") &&
			strings.Contains(tr.Detail, "3 天") {
			found = true
		}
	}
	if !found {
		t.Errorf("依据里应注明重新计数与间隔天数，实际 %v", ts)
	}
}

// TestBoundaryEvalGapContinuousStillNotesBlindSpot 跳空 + 连续计策略：
// 计数仍按真实经过时间走（与源产品一致），但依据里必须写出「断档天数
// 未采集」—— 不写出来，评审的人就会把有盲区的 7 天当成铁板一块。
func TestBoundaryEvalGapContinuousStillNotesBlindSpot(t *testing.T) {
	m := boundaryMachine(t, 7*24*time.Hour, 0, GapPolicyContinuous, 24*time.Hour)
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target(deviceKey, baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 3),
		Targets:  []Target{target(deviceKey, baseTime.AddDate(0, 0, 3))},
	})
	if err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	a, _ := m.Alert(ruleID, deviceKey)
	if !a.ActiveAt.Equal(baseTime) {
		t.Errorf("连续计策略下计数起点不该变，实际 %s", a.ActiveAt)
	}
	if !a.LastGapExceeded {
		t.Error("间隔超过采样周期应标记为断档")
	}
	found := false
	for _, tr := range ts {
		if tr.Action == ActionHeld &&
			strings.Contains(tr.Detail, "连续计") &&
			strings.Contains(tr.Detail, "断档") {
			found = true
		}
	}
	if !found {
		t.Errorf("依据里应注明连续计与断档，实际 %v", ts)
	}
}

// TestBoundaryRetentionAnchoredToLastHitAfterGap 断档之后才发现条件消失：
// 保留期起点锚到**最近一次实际命中的时点**，不让结论白拿一整段保留期。
//
// 这是本条最容易写错的一处。若照源产品的口径（从「第一次没命中」起算），
// 采集断了 10 天，结论反而能多活 10 天 —— 采集中断越严重，闲置结论
// 活得越久，正好搞反了。
func TestBoundaryRetentionAnchoredToLastHitAfterGap(t *testing.T) {
	m := boundaryMachine(t, 0, 2*24*time.Hour, GapPolicyContinuous, 24*time.Hour)
	// 第 1 天命中 → firing（for=0）
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target(deviceKey, baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	// 第 11 天才再评估（隔了 10 天 >> 采样周期 1 天），而且这轮没命中
	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 10),
		Targets:  nil,
	})
	if err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	a, _ := m.Alert(ruleID, deviceKey)
	if !a.KeepFiringSince.Equal(baseTime) {
		t.Errorf("保留期起点 = %s, 期望锚到最近一次命中的时点 %s",
			a.KeepFiringSince, baseTime)
	}
	// 断档 10 天远超保留期 2 天 → 当场复位，不给结论白送时间
	if !hasAction(ts, ActionResolved) {
		t.Fatalf("断档这么久应复位，实际动作 %v", actionsOf(ts))
	}
	if a.State != StateInactive {
		t.Errorf("状态 = %s, 期望 inactive", a.State)
	}
	found := false
	for _, tr := range ts {
		if tr.Action == ActionResolved &&
			strings.Contains(tr.Detail, "断档") &&
			strings.Contains(tr.Detail, "锚到") {
			found = true
		}
	}
	if !found {
		t.Errorf("依据里应说明断档锚定，实际 %v", ts)
	}
}

// TestBoundaryRetentionNotAnchoredWithoutGap 没断档时不锚定：
// 保留期照源产品口径从「第一次没命中」起算。
func TestBoundaryRetentionNotAnchoredWithoutGap(t *testing.T) {
	m := boundaryMachine(t, 0, 2*24*time.Hour, GapPolicyContinuous, 30*24*time.Hour)
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target(deviceKey, baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 1),
		Targets:  nil,
	}); err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	a, _ := m.Alert(ruleID, deviceKey)
	if !a.KeepFiringSince.Equal(baseTime.AddDate(0, 0, 1)) {
		t.Errorf("保留期起点 = %s, 期望第一次没命中的那一轮 %s",
			a.KeepFiringSince, baseTime.AddDate(0, 0, 1))
	}
	if a.LastGapExceeded {
		t.Error("间隔没超过采样周期，不该标成断档")
	}
}

// TestBoundaryGapPolicyAlwaysNamedInBasis 无论走哪条策略，依据里都要写明。
func TestBoundaryGapPolicyAlwaysNamedInBasis(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy GapPolicy
		want   string
	}{
		{"连续计", GapPolicyContinuous, "间隔策略：连续计"},
		{"重新计数", GapPolicyRecount, "间隔策略：重新计数"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := boundaryMachine(t, 7*24*time.Hour, 0, tc.policy, 24*time.Hour)
			if _, err := m.Apply(Round{
				RuleID:   ruleID,
				EvalTime: baseTime,
				Targets:  []Target{target(deviceKey, baseTime)},
			}); err != nil {
				t.Fatalf("第 1 轮失败：%v", err)
			}
			ts, err := m.Apply(Round{
				RuleID:   ruleID,
				EvalTime: baseTime.AddDate(0, 0, 1),
				Targets:  []Target{target(deviceKey, baseTime.AddDate(0, 0, 1))},
			})
			if err != nil {
				t.Fatalf("第 2 轮失败：%v", err)
			}
			found := false
			for _, tr := range ts {
				if tr.Action == ActionHeld && strings.Contains(tr.Detail, tc.want) {
					found = true
				}
			}
			if !found {
				t.Errorf("依据里应写明 %q，实际 %v", tc.want, ts)
			}
		})
	}
}

// ——————————————————————————————————————————————————————————————
// 边界四：评估时点回拨
// ——————————————————————————————————————————————————————————————

// TestBoundaryEvalTimeBackwardsRejected 评估时点回拨：整轮被拒，
// 状态与计数原样不动，不产生第二条 firing。
func TestBoundaryEvalTimeBackwardsRejected(t *testing.T) {
	m := boundaryMachine(t, 0, 0, GapPolicyContinuous, 0)
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target(deviceKey, baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	before, _ := m.Alert(ruleID, deviceKey)

	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, -1),
		Targets:  []Target{target(deviceKey, baseTime)},
	})
	if err == nil {
		t.Fatal("时点回拨应当报错")
	}
	if !errcode.Is(err, errcode.CodeEvalTimeBackwards) {
		t.Errorf("错误码 = %q, 期望 EVAL_TIME_BACKWARDS", errcode.CodeOf(err))
	}
	if len(ts) != 0 {
		t.Errorf("被拒的一轮不应产生迁移记录，实际 %d 条", len(ts))
	}
	after, _ := m.Alert(ruleID, deviceKey)
	if after.State != before.State {
		t.Errorf("被拒的一轮改了状态：%s → %s", before.State, after.State)
	}
	if !after.ActiveAt.Equal(before.ActiveAt) {
		t.Errorf("被拒的一轮让计数起点倒退：%s → %s", before.ActiveAt, after.ActiveAt)
	}
	if !after.FiredAt.Equal(before.FiredAt) {
		t.Errorf("被拒的一轮改了成立时点：%s → %s", before.FiredAt, after.FiredAt)
	}
	if m.FiringCount() != 1 {
		t.Errorf("firing 数 = %d, 期望仍是 1", m.FiringCount())
	}
}

// TestBoundaryCrossRuleRollbackNotRejected 时点回拨按**规则**隔离：
// 规则 B 的评估时点比规则 A 早，是正常的（口径不同、取数时间不同），
// 不该被判成回拨。
//
// 这一条守的是一个真 bug：整机共用一个「上一轮时点」时，后跑的那条
// 规则只要时点早一点就会被整轮拒掉 —— 误杀，不是保护。
func TestBoundaryCrossRuleRollbackNotRejected(t *testing.T) {
	const ruleB = "R5-idle-peer"
	m, err := New(Options{
		Params: []Params{
			{RuleID: ruleID, For: 0},
			{RuleID: ruleB, For: 0},
		},
		Store: NewMemoryStore(),
	})
	if err != nil {
		t.Fatalf("建状态机失败：%v", err)
	}
	// 规则 A 在第 10 天评估
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 10),
		Targets:  []Target{target(deviceKey, baseTime.AddDate(0, 0, 10))},
	}); err != nil {
		t.Fatalf("规则 A 评估失败：%v", err)
	}
	// 规则 B 在第 5 天评估 —— 应当放行
	if _, err := m.Apply(Round{
		RuleID:   ruleB,
		EvalTime: baseTime.AddDate(0, 0, 5),
		Targets:  []Target{target(deviceKey, baseTime.AddDate(0, 0, 5))},
	}); err != nil {
		t.Fatalf("规则 B 用更早的时点评估被误拒：%v", err)
	}
	a, ok := m.Alert(ruleB, deviceKey)
	if !ok {
		t.Fatal("规则 B 的告警状态应当存在")
	}
	if a.State != StateFiring {
		t.Errorf("规则 B 的状态 = %s, 期望 firing", a.State)
	}
	// 但规则 B 自己再往回走，仍要被拒
	_, err = m.Apply(Round{
		RuleID:   ruleB,
		EvalTime: baseTime.AddDate(0, 0, 4),
		Targets:  []Target{target(deviceKey, baseTime.AddDate(0, 0, 4))},
	})
	if err == nil {
		t.Fatal("规则 B 自己的时点回拨应当被拒")
	}
	if !errcode.Is(err, errcode.CodeEvalTimeBackwards) {
		t.Errorf("错误码 = %q, 期望 EVAL_TIME_BACKWARDS", errcode.CodeOf(err))
	}
}

// TestBoundaryRollbackAfterRestartStillRejected 重启后回拨仍被拒：
// 恢复出来的时点也要参与闸门。
func TestBoundaryRollbackAfterRestartStillRejected(t *testing.T) {
	store := NewMemoryStore()
	m, err := New(Options{
		Params: []Params{{RuleID: ruleID, For: 0}},
		Store:  store,
	})
	if err != nil {
		t.Fatalf("建状态机失败：%v", err)
	}
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target(deviceKey, baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	// 重启：换一台状态机，用同一个存储
	m2, err := New(Options{
		Params: []Params{{RuleID: ruleID, For: 0}},
		Store:  store,
	})
	if err != nil {
		t.Fatalf("重启建状态机失败：%v", err)
	}
	_, err = m2.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, -2),
		Targets:  []Target{target(deviceKey, baseTime)},
	})
	if err == nil {
		t.Fatal("重启后回拨仍应当被拒")
	}
	if !errcode.Is(err, errcode.CodeEvalTimeBackwards) {
		t.Errorf("错误码 = %q, 期望 EVAL_TIME_BACKWARDS", errcode.CodeOf(err))
	}
}

// ——————————————————————————————————————————————————————————————
// 边界五：保留期可观测 + 人工迁移的卫生
// ——————————————————————————————————————————————————————————————

// TestBoundaryRetentionInfoTellsWhenConclusionExpires 界面要能回答
// 「这条结论还剩多久自动撤销」。
func TestBoundaryRetentionInfoTellsWhenConclusionExpires(t *testing.T) {
	m := boundaryMachine(t, 0, 3*24*time.Hour, GapPolicyContinuous, 0)
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target(deviceKey, baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	// 本轮不再命中 → 进入保留期
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 1),
		Targets:  nil,
	}); err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	info, ok := m.RetentionInfo(ruleID, deviceKey, baseTime.AddDate(0, 0, 1))
	if !ok {
		t.Fatal("应当取到保留期状态")
	}
	if !info.InRetention {
		t.Error("缺席一轮后应处在保留期窗口内")
	}
	if !info.ExpiresAt.Equal(baseTime.AddDate(0, 0, 1).Add(3 * 24 * time.Hour)) {
		t.Errorf("到期时点 = %s, 期望 %s",
			info.ExpiresAt, baseTime.AddDate(0, 0, 1).Add(3*24*time.Hour))
	}
	if info.Remaining != 3*24*time.Hour {
		t.Errorf("剩余 = %s, 期望 3 天", info.Remaining)
	}
	if !strings.Contains(info.Reason, "保留期") {
		t.Errorf("说明里应写明保留期，实际 %q", info.Reason)
	}
	// 已撤销的告警不再是保留期状态
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 5),
		Targets:  nil,
	}); err != nil {
		t.Fatalf("第 3 轮失败：%v", err)
	}
	info, _ = m.RetentionInfo(ruleID, deviceKey, baseTime.AddDate(0, 0, 5))
	if info.InRetention {
		t.Error("复位之后不应再算保留期")
	}
	if !strings.Contains(info.Reason, "不在保留期") {
		t.Errorf("说明里应写明不在保留期，实际 %q", info.Reason)
	}
	// 查不出来的告警不报错，返回 false
	if _, ok := m.RetentionInfo(ruleID, "ZC-不存在的设备", baseTime); ok {
		t.Error("查不到的告警应当返回 false")
	}
}

// TestBoundaryMoveClearsStaleTimers 人工迁移的卫生：不再成立的时点要清掉，
// 否则界面会把上一条结论的时点挂到这一条上。
func TestBoundaryMoveClearsStaleTimers(t *testing.T) {
	m := boundaryMachine(t, 0, 3*24*time.Hour, GapPolicyContinuous, 0)
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target(deviceKey, baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	// 缺席一轮 → 进入保留期（keep_firing_since 有值）
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 1),
		Targets:  nil,
	}); err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	a, _ := m.Alert(ruleID, deviceKey)
	if a.KeepFiringSince.IsZero() {
		t.Fatal("前置条件不成立：保留期计时应当已开始")
	}
	// 人工复位 → 保留期计时作废
	if _, err := m.Move(ruleID, deviceKey, StateInactive, baseTime.AddDate(0, 0, 2)); err != nil {
		t.Fatalf("人工复位失败：%v", err)
	}
	a, _ = m.Alert(ruleID, deviceKey)
	if !a.KeepFiringSince.IsZero() {
		t.Errorf("复位后保留期计时应清零，实际 %s", a.KeepFiringSince)
	}
	// 人工改回 pending → 上一条结论的成立时点也不能挂着
	if _, err := m.Move(ruleID, deviceKey, StatePending, baseTime.AddDate(0, 0, 3)); err != nil {
		t.Fatalf("人工迁移失败：%v", err)
	}
	a, _ = m.Alert(ruleID, deviceKey)
	if !a.FiredAt.IsZero() {
		t.Errorf("重新观察后不应挂着上一条结论的成立时点，实际 %s", a.FiredAt)
	}
	if !a.ActiveAt.Equal(baseTime.AddDate(0, 0, 3)) {
		t.Errorf("计数起点 = %s, 期望 %s", a.ActiveAt, baseTime.AddDate(0, 0, 3))
	}
}

// TestBoundaryGapRecordedSurvivesRestart 间隔与断档标记要落盘：
// 重启之后仍然知道「这台设备的数据断了 3 天」。
func TestBoundaryGapRecordedSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/forstate.json"
	store := NewFileStore(path)
	m, err := New(Options{
		Params:    []Params{{RuleID: ruleID, For: 7 * 24 * time.Hour}},
		Store:     store,
		GapPolicy: GapPolicyContinuous,
		MaxGap:    24 * time.Hour,
	})
	if err != nil {
		t.Fatalf("建状态机失败：%v", err)
	}
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target(deviceKey, baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 3),
		Targets:  []Target{target(deviceKey, baseTime.AddDate(0, 0, 3))},
	}); err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	m2, err := New(Options{
		Params:    []Params{{RuleID: ruleID, For: 7 * 24 * time.Hour}},
		Store:     NewFileStore(path),
		GapPolicy: GapPolicyContinuous,
		MaxGap:    24 * time.Hour,
	})
	if err != nil {
		t.Fatalf("重启建状态机失败：%v", err)
	}
	a, ok := m2.Alert(ruleID, deviceKey)
	if !ok {
		t.Fatal("重启后应当恢复这条告警")
	}
	if a.LastGap != 3*24*time.Hour {
		t.Errorf("重启后记录的间隔 = %s, 期望 3 天", a.LastGap)
	}
	if !a.LastGapExceeded {
		t.Error("重启后仍应保留断档标记")
	}
}
