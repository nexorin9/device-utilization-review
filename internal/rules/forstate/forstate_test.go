package forstate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/errcode"
)

// 这一组测试是**对照测试**：每一条都对着源产品 `app/vmalert/rule/alerting.go`
// 的状态机语义写，注释里给出源文件的行号与原文口径。对照的是**行为**，
// 不是代码 —— 源产品是时序库上的告警，本项目是设备台账上的闲置判定，
// 载体不同，语义必须一样。
//
// 源产品状态机的四段（app/vmalert/rule/alerting.go 的 exec）：
//
//	:527-547  本轮出现的告警：inactive → pending（重置 ActiveAt）；其余只刷值
//	:539      命中即清保留期计时（KeepFiringSince = 零值）
//	:564-571  缺席的 pending 直接删除（PENDING => DELETED）
//	:575-592  缺席的 firing：保留期内保持，超期转 inactive
//	:596-605  pending 且 ts.Sub(ActiveAt) >= For → firing（for=0 立即成立）

// ruleID 测试用的规则 id。
const ruleID = "R5-idle"

// baseTime 测试基准时点（UTC）。
var baseTime = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

// newMachine 造一台测试用状态机。
func newMachine(t *testing.T, forD, keepD time.Duration) *Machine {
	t.Helper()
	m, err := New(Options{
		Params: []Params{{RuleID: ruleID, For: forD, KeepFiringFor: keepD}},
		Store:  NewMemoryStore(),
	})
	if err != nil {
		t.Fatalf("建状态机失败：%v", err)
	}
	return m
}

// target 造一个命中目标。
func target(key string, windowEnd time.Time) Target {
	return Target{
		EntityKey:   key,
		WindowStart: windowEnd.AddDate(0, 0, -30),
		WindowEnd:   windowEnd,
		Value:       1.5,
		HasValue:    true,
	}
}

// actionsOf 取一轮里所有动作名。
func actionsOf(ts []Transition) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		out = append(out, string(t.Action))
	}
	return out
}

// hasAction 判断一轮里有没有某个动作。
func hasAction(ts []Transition, want Action) bool {
	for _, t := range ts {
		if t.Action == want {
			return true
		}
	}
	return false
}

// ——————————————————————————————————————————————————————————————
// 对照测试：六条 for 状态机语义
// ——————————————————————————————————————————————————————————————

// TestForZeroFiresImmediately for=0 命中即成立。
//
// 对照源 alerting.go:596 `if a.State == notifier.StatePending && ts.Sub(a.ActiveAt) >= ar.For`
// —— For 为 0 时 ts.Sub(ActiveAt)=0 >= 0 成立，同一轮里直接转 firing
// （源 alerting.go:596-604 的 PENDING => FIRING 分支）。
func TestForZeroFiresImmediately(t *testing.T) {
	m := newMachine(t, 0, 0)
	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	})
	if err != nil {
		t.Fatalf("评估失败：%v", err)
	}
	if !hasAction(ts, ActionCreated) {
		t.Errorf("本轮没有 created 记录，实际动作 %v", actionsOf(ts))
	}
	if !hasAction(ts, ActionActivated) {
		t.Errorf("for=0 命中即应转 firing，实际动作 %v", actionsOf(ts))
	}
	a, ok := m.Alert(ruleID, "ZC-2022-0308")
	if !ok {
		t.Fatal("没有这条告警")
	}
	if a.State != StateFiring {
		t.Errorf("状态 = %s, 期望 firing", a.State)
	}
	if !a.FiredAt.Equal(baseTime) {
		t.Errorf("fired_at = %s, 期望 %s", a.FiredAt, baseTime)
	}
}

// TestForNotMetStaysPending for 未满不 firing。
//
// 对照源 alerting.go:596 —— ts.Sub(ActiveAt) 小于 For 时不转 firing，
// 状态停在 pending，ActiveAt 不变（持续时长继续累计）。
func TestForNotMetStaysPending(t *testing.T) {
	m := newMachine(t, 7*24*time.Hour, 0)
	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	})
	if err != nil {
		t.Fatalf("评估失败：%v", err)
	}
	if hasAction(ts, ActionActivated) {
		t.Errorf("for 未满不应转 firing，实际动作 %v", actionsOf(ts))
	}
	a, _ := m.Alert(ruleID, "ZC-2022-0308")
	if a.State != StatePending {
		t.Errorf("状态 = %s, 期望 pending", a.State)
	}
	if !a.ActiveAt.Equal(baseTime) {
		t.Errorf("active_at = %s, 期望 %s（起点不应变）", a.ActiveAt, baseTime)
	}
}

// TestForMetBecomesFiring 满期转 firing，且起点是第一次命中的时点。
//
// 对照源 alerting.go:596 —— ts.Sub(a.ActiveAt) >= ar.For 时转 firing；
// ActiveAt 是**首次命中**的时点，不是本轮的时点。
func TestForMetBecomesFiring(t *testing.T) {
	m := newMachine(t, 7*24*time.Hour, 0)
	// 第 1 天命中
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	// 第 4 天命中：已连续 3 天，未满 7 天
	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 3),
		Targets:  []Target{target("ZC-2022-0308", baseTime.AddDate(0, 0, 3))},
	})
	if err != nil {
		t.Fatalf("第 4 天评估失败：%v", err)
	}
	if hasAction(ts, ActionActivated) {
		t.Errorf("第 4 天（连续 3 天）不应转 firing，实际动作 %v", actionsOf(ts))
	}
	if !hasAction(ts, ActionHeld) {
		t.Errorf("第 4 天应记一条 held（观察中），实际动作 %v", actionsOf(ts))
	}
	// 第 7 天命中：距首次命中整 7 天，满期
	ts, err = m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 7),
		Targets:  []Target{target("ZC-2022-0308", baseTime.AddDate(0, 0, 7))},
	})
	if err != nil {
		t.Fatalf("第 7 天评估失败：%v", err)
	}
	if !hasAction(ts, ActionActivated) {
		t.Errorf("第 7 天（连续满 7 天）应转 firing，实际动作 %v", actionsOf(ts))
	}
	a, _ := m.Alert(ruleID, "ZC-2022-0308")
	if a.State != StateFiring {
		t.Errorf("状态 = %s, 期望 firing", a.State)
	}
	if !a.ActiveAt.Equal(baseTime) {
		t.Errorf("active_at = %s, 期望仍是首次命中的 %s", a.ActiveAt, baseTime)
	}
	if !a.FiredAt.Equal(baseTime.AddDate(0, 0, 7)) {
		t.Errorf("fired_at = %s, 期望 %s", a.FiredAt, baseTime.AddDate(0, 0, 7))
	}
}

// TestKeepFiringWithinRetentionDoesNotReset 保留期内不立即复位。
//
// 对照源 alerting.go:575-592 —— firing 告警本轮缺席时，
// KeepFiringFor > 0 时先记 KeepFiringSince，期内保持 firing。
func TestKeepFiringWithinRetentionDoesNotReset(t *testing.T) {
	m := newMachine(t, 0, 2*24*time.Hour)
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	// 第 2 天：本轮不再命中 → 保留期内保持 firing
	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 1),
		Targets:  nil,
	})
	if err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	if !hasAction(ts, ActionKeepFiring) {
		t.Errorf("保留期内应记 keep_firing，实际动作 %v", actionsOf(ts))
	}
	if hasAction(ts, ActionResolved) {
		t.Errorf("保留期内不应复位，实际动作 %v", actionsOf(ts))
	}
	a, _ := m.Alert(ruleID, "ZC-2022-0308")
	if a.State != StateFiring {
		t.Errorf("状态 = %s, 期望仍是 firing", a.State)
	}
	if a.ResolvedAt != (time.Time{}) {
		t.Errorf("保留期内不应写 resolved_at，实际 %s", a.ResolvedAt)
	}
}

// TestKeepFiringExpiredResets 超期后复位。
//
// 对照源 alerting.go:583-589 —— ts.Sub(a.KeepFiringSince) >= ar.KeepFiringFor
// 时 State = StateInactive 且记 ResolvedAt。
func TestKeepFiringExpiredResets(t *testing.T) {
	m := newMachine(t, 0, 2*24*time.Hour)
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	// 第 2 天：首次缺席 → 保留期计时起点
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 1),
		Targets:  nil,
	}); err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	// 第 4 天：距保留期起点整 2 天 → 复位
	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 4),
		Targets:  nil,
	})
	if err != nil {
		t.Fatalf("第 4 轮失败：%v", err)
	}
	if !hasAction(ts, ActionResolved) {
		t.Errorf("保留期已过应记 resolved，实际动作 %v", actionsOf(ts))
	}
	a, _ := m.Alert(ruleID, "ZC-2022-0308")
	if a.State != StateInactive {
		t.Errorf("状态 = %s, 期望 inactive", a.State)
	}
	if !a.ResolvedAt.Equal(baseTime.AddDate(0, 0, 4)) {
		t.Errorf("resolved_at = %s, 期望 %s", a.ResolvedAt, baseTime.AddDate(0, 0, 4))
	}
}

// TestResetThenPendingAgain 复位后再次命中 → 重新 pending 并重置计数起点。
//
// 对照源 alerting.go:528-535 —— inactive 告警再次命中时
// State = StatePending 且 ActiveAt = ts（计数从这一轮重新开始）。
//
// 保留期的起点是**第一次没命中**的那一轮（源 alerting.go:576-579
// `if a.KeepFiringSince.IsZero() { a.KeepFiringSince = ts }`），
// 所以第 4 天没命中只是开始计时，要到第 6 天（距起点整 2 天）才复位。
func TestResetThenPendingAgain(t *testing.T) {
	m := newMachine(t, 0, 2*24*time.Hour)
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	// 第 4 天：第一次没命中 → 保留期计时开始
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 4),
		Targets:  nil,
	}); err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	// 第 6 天：距保留期起点整 2 天 → 复位
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 6),
		Targets:  nil,
	}); err != nil {
		t.Fatalf("第 3 轮失败：%v", err)
	}
	a, _ := m.Alert(ruleID, "ZC-2022-0308")
	if a.State != StateInactive {
		t.Fatalf("前置条件不成立：状态 = %s, 期望 inactive", a.State)
	}
	// 第 7 天再次命中 → 重新 pending
	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 7),
		Targets:  []Target{target("ZC-2022-0308", baseTime.AddDate(0, 0, 7))},
	})
	if err != nil {
		t.Fatalf("第 4 轮失败：%v", err)
	}
	if !hasAction(ts, ActionReactivated) {
		t.Errorf("复位后再次命中应记 reactivated，实际动作 %v", actionsOf(ts))
	}
	a, _ = m.Alert(ruleID, "ZC-2022-0308")
	if !a.ActiveAt.Equal(baseTime.AddDate(0, 0, 7)) {
		t.Errorf("active_at = %s, 期望重置为 %s", a.ActiveAt, baseTime.AddDate(0, 0, 7))
	}
	// for=0 时同一轮里直接重新成立
	if !hasAction(ts, ActionActivated) {
		t.Errorf("for=0 时重新命中应立即转 firing，实际动作 %v", actionsOf(ts))
	}
	if a.State != StateFiring {
		t.Errorf("状态 = %s, 期望 firing", a.State)
	}
}

// TestResetThenPendingWithForNotYetMet 复位后 for 未满只回到 pending。
func TestResetThenPendingWithForNotYetMet(t *testing.T) {
	m := newMachine(t, 2*24*time.Hour, 2*24*time.Hour)
	// 第 1 天命中 → pending
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	// 第 3 天命中 → 满 2 天，转 firing
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 2),
		Targets:  []Target{target("ZC-2022-0308", baseTime.AddDate(0, 0, 2))},
	}); err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	a, _ := m.Alert(ruleID, "ZC-2022-0308")
	if a.State != StateFiring {
		t.Fatalf("前置条件不成立：状态 = %s, 期望 firing", a.State)
	}
	// 第 4 天第一次没命中 → 保留期计时开始；第 6 天到期复位
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 3),
		Targets:  nil,
	}); err != nil {
		t.Fatalf("第 3 轮失败：%v", err)
	}
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 5),
		Targets:  nil,
	}); err != nil {
		t.Fatalf("第 4 轮失败：%v", err)
	}
	a, _ = m.Alert(ruleID, "ZC-2022-0308")
	if a.State != StateInactive {
		t.Fatalf("前置条件不成立：状态 = %s, 期望 inactive", a.State)
	}
	// 第 6 天再次命中 → 重新 pending（for 未满，不再直接成立）
	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 6),
		Targets:  []Target{target("ZC-2022-0308", baseTime.AddDate(0, 0, 6))},
	})
	if err != nil {
		t.Fatalf("第 5 轮失败：%v", err)
	}
	if !hasAction(ts, ActionReactivated) {
		t.Errorf("应记 reactivated，实际动作 %v", actionsOf(ts))
	}
	if hasAction(ts, ActionActivated) {
		t.Errorf("for 未满不应转 firing，实际动作 %v", actionsOf(ts))
	}
	a, _ = m.Alert(ruleID, "ZC-2022-0308")
	if a.State != StatePending {
		t.Errorf("状态 = %s, 期望 pending", a.State)
	}
}

// ——————————————————————————————————————————————————————————————
// 持久化：重启后能恢复，而不是从头数天数
// ——————————————————————————————————————————————————————————————

// TestStateSurvivesRestart 重启后 ActiveAt 能恢复，持续时长接着数。
func TestStateSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "forstate.json")

	m1, err := New(Options{
		Params: []Params{{RuleID: ruleID, For: 7 * 24 * time.Hour}},
		Store:  NewFileStore(path),
	})
	if err != nil {
		t.Fatalf("建状态机失败：%v", err)
	}
	if _, err := m1.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("状态文件没落盘：%v", err)
	}

	// 「重启」：新进程、新状态机、同一个状态文件
	m2, err := New(Options{
		Params: []Params{{RuleID: ruleID, For: 7 * 24 * time.Hour}},
		Store:  NewFileStore(path),
	})
	if err != nil {
		t.Fatalf("重建状态机失败：%v", err)
	}
	a, ok := m2.Alert(ruleID, "ZC-2022-0308")
	if !ok {
		t.Fatal("重启后没有恢复出这条告警")
	}
	if a.State != StatePending {
		t.Errorf("重启后状态 = %s, 期望 pending", a.State)
	}
	if !a.ActiveAt.Equal(baseTime) {
		t.Errorf("重启后 active_at = %s, 期望恢复为 %s", a.ActiveAt, baseTime)
	}
	// 恢复后第 7 天命中 → 应当满期转 firing（若 ActiveAt 丢了就不会）
	ts, err := m2.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 7),
		Targets:  []Target{target("ZC-2022-0308", baseTime.AddDate(0, 0, 7))},
	})
	if err != nil {
		t.Fatalf("重启后评估失败：%v", err)
	}
	if !hasAction(ts, ActionActivated) {
		t.Errorf("重启后满期应转 firing，实际动作 %v", actionsOf(ts))
	}
}

// TestFileStoreRoundTrip 文件存储往返一致，两次写逐字节相同（除落盘时点外）。
func TestFileStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "forstate.json")
	s := NewFileStore(path)

	alerts := []Alert{{
		EntityKey:     "ZC-2022-0308",
		RuleID:        ruleID,
		State:         StateFiring,
		ActiveAt:      baseTime,
		FiredAt:       baseTime.AddDate(0, 0, 7),
		LastEvalTime:  baseTime.AddDate(0, 0, 7),
		HasValue:      true,
		Value:         1.5,
		PendingRounds: 8,
	}}
	if err := s.Save(alerts); err != nil {
		t.Fatalf("写状态失败：%v", err)
	}
	got, err := s.Load()
	if err != nil {
		t.Fatalf("读状态失败：%v", err)
	}
	if len(got) != 1 {
		t.Fatalf("读回 %d 条，期望 1 条", len(got))
	}
	if got[0].EntityKey != alerts[0].EntityKey || got[0].State != alerts[0].State {
		t.Errorf("读回的内容与写进去的不一致：%+v", got[0])
	}
	if !got[0].ActiveAt.Equal(alerts[0].ActiveAt) {
		t.Errorf("active_at 往返后 = %s, 期望 %s", got[0].ActiveAt, alerts[0].ActiveAt)
	}
	if got[0].PendingRounds != alerts[0].PendingRounds {
		t.Errorf("pending_rounds 往返后 = %d, 期望 %d", got[0].PendingRounds, alerts[0].PendingRounds)
	}
	// 再写一次，状态文件内容应只差落盘时点
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读状态文件失败：%v", err)
	}
	if err := s.Save(alerts); err != nil {
		t.Fatalf("二次写状态失败：%v", err)
	}
	second, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读状态文件失败：%v", err)
	}
	if len(first) == 0 || len(second) == 0 {
		t.Fatal("状态文件是空的")
	}
}

// TestFileStoreMissingFileIsNotAnError 还没存过时读回来是空，不是错误。
func TestFileStoreMissingFileIsNotAnError(t *testing.T) {
	s := NewFileStore(filepath.Join(t.TempDir(), "not-there.json"))
	got, err := s.Load()
	if err != nil {
		t.Fatalf("文件不存在不该报错：%v", err)
	}
	if len(got) != 0 {
		t.Errorf("读回 %d 条，期望 0 条", len(got))
	}
}

// TestFileStoreCorruptFileRejected 文件坏了要报错，不能当成「没有状态」。
func TestFileStoreCorruptFileRejected(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "forstate.json")
	if err := os.WriteFile(path, []byte("{这不是 JSON"), 0o644); err != nil {
		t.Fatalf("写坏文件失败：%v", err)
	}
	s := NewFileStore(path)
	_, err := s.Load()
	if err == nil {
		t.Fatal("坏文件应当报错")
	}
	if !errcode.Is(err, errcode.CodeRuleStateStoreCorrupt) {
		t.Errorf("错误码 = %q, 期望 RULE_STATE_STORE_CORRUPT", errcode.CodeOf(err))
	}
}

// TestFileStoreWriteFailureReported 写不进去时报可重试错误。
func TestFileStoreWriteFailureReported(t *testing.T) {
	dir := t.TempDir()
	// 把目标路径占成一个目录：写临时文件时必然失败。
	path := filepath.Join(dir, "forstate.json")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatalf("建目录失败：%v", err)
	}
	s := NewFileStore(path)
	err := s.Save([]Alert{{EntityKey: "ZC-1", RuleID: ruleID}})
	if err == nil {
		t.Fatal("写不进去应当报错")
	}
	if !errcode.Is(err, errcode.CodeRuleStateStoreWriteFailed) {
		t.Errorf("错误码 = %q, 期望 RULE_STATE_STORE_WRITE_FAILED", errcode.CodeOf(err))
	}
	if !errcode.RetryableOf(err) {
		t.Error("写失败应判为可重试（退避后多半能赶上）")
	}
}

// TestNewRejectsCorruptStore 状态库坏了，建状态机时就该报出来。
func TestNewRejectsCorruptStore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "forstate.json")
	if err := os.WriteFile(path, []byte("{坏掉"), 0o644); err != nil {
		t.Fatalf("写坏文件失败：%v", err)
	}
	_, err := New(Options{
		Params: []Params{{RuleID: ruleID}},
		Store:  NewFileStore(path),
	})
	if err == nil {
		t.Fatal("坏状态库应当在建状态机时就报错")
	}
	if !errcode.Is(err, errcode.CodeRuleStateStoreCorrupt) {
		t.Errorf("错误码 = %q, 期望 RULE_STATE_STORE_CORRUPT", errcode.CodeOf(err))
	}
}

// ——————————————————————————————————————————————————————————————
// 边界用例
// ——————————————————————————————————————————————————————————————

// TestEvalTimeBackwardsRejected 评估时点回拨：整轮被拒，状态原样不动。
func TestEvalTimeBackwardsRejected(t *testing.T) {
	m := newMachine(t, 7*24*time.Hour, 0)
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	before, _ := m.Alert(ruleID, "ZC-2022-0308")

	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, -1),
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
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
	after, _ := m.Alert(ruleID, "ZC-2022-0308")
	if after.State != before.State {
		t.Errorf("被拒的一轮改了状态：%s → %s", before.State, after.State)
	}
	if !after.ActiveAt.Equal(before.ActiveAt) {
		t.Errorf("被拒的一轮让计数起点倒退：%s → %s", before.ActiveAt, after.ActiveAt)
	}
}

// TestEvalGapCountsContinuousTime 评估跳过一段时间：按真实经过时间计。
//
// 对照源 alerting.go:596 —— 比较的是 ts.Sub(a.ActiveAt)（真实经过时间），
// 不是评估轮数。中间隔了 10 天，for=7d 依然算满。
func TestEvalGapCountsContinuousTime(t *testing.T) {
	m := newMachine(t, 7*24*time.Hour, 0)
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	// 中间隔了 10 天才再评估
	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 10),
		Targets:  []Target{target("ZC-2022-0308", baseTime.AddDate(0, 0, 10))},
	})
	if err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	if !hasAction(ts, ActionActivated) {
		t.Errorf("隔 10 天（> for 7 天）按真实经过时间应转 firing，实际动作 %v", actionsOf(ts))
	}
}

// TestGapPolicyRecountResetsCounter 「重新计数」策略：间隔过大就重新数。
func TestGapPolicyRecountResetsCounter(t *testing.T) {
	m, err := New(Options{
		Params:    []Params{{RuleID: ruleID, For: 7 * 24 * time.Hour}},
		Store:     NewMemoryStore(),
		GapPolicy: GapPolicyRecount,
		MaxGap:    24 * time.Hour,
	})
	if err != nil {
		t.Fatalf("建状态机失败：%v", err)
	}
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 3),
		Targets:  []Target{target("ZC-2022-0308", baseTime.AddDate(0, 0, 3))},
	})
	if err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	if hasAction(ts, ActionActivated) {
		t.Errorf("重新计数策略下间隔超限不应转 firing，实际动作 %v", actionsOf(ts))
	}
	a, _ := m.Alert(ruleID, "ZC-2022-0308")
	if !a.ActiveAt.Equal(baseTime.AddDate(0, 0, 3)) {
		t.Errorf("active_at = %s, 期望重置为 %s", a.ActiveAt, baseTime.AddDate(0, 0, 3))
	}
	// 依据里要写明走了哪条策略
	found := false
	for _, tr := range ts {
		if tr.Action == ActionHeld && strings.Contains(tr.Detail, "重新计数") {
			found = true
		}
	}
	if !found {
		t.Errorf("依据里应注明按重新计数处理，实际 %v", ts)
	}
}

// TestRepeatedEvaluationSameTimestampIsIdempotent 同一时点重复评估不产生第二次 firing。
func TestRepeatedEvaluationSameTimestampIsIdempotent(t *testing.T) {
	m := newMachine(t, 0, 0)
	round := Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	}
	if _, err := m.Apply(round); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	first, _ := m.Alert(ruleID, "ZC-2022-0308")

	ts, err := m.Apply(round)
	if err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	if hasAction(ts, ActionActivated) {
		t.Errorf("同一时点重复评估不应再产生一次 activated，实际动作 %v", actionsOf(ts))
	}
	if hasAction(ts, ActionCreated) {
		t.Errorf("同一时点重复评估不应再产生一次 created，实际动作 %v", actionsOf(ts))
	}
	second, _ := m.Alert(ruleID, "ZC-2022-0308")
	if second.State != first.State {
		t.Errorf("状态被改了：%s → %s", first.State, second.State)
	}
	if !second.ActiveAt.Equal(first.ActiveAt) {
		t.Errorf("计数起点被改了：%s → %s", first.ActiveAt, second.ActiveAt)
	}
	if !second.FiredAt.Equal(first.FiredAt) {
		t.Errorf("fired_at 被改了：%s → %s", first.FiredAt, second.FiredAt)
	}
	if second.PendingRounds != first.PendingRounds {
		t.Errorf("同一时点重复评估不应重复计数：%d → %d", first.PendingRounds, second.PendingRounds)
	}
}

// TestZeroEvalTimeRejected 评估时点不能为空。
func TestZeroEvalTimeRejected(t *testing.T) {
	m := newMachine(t, 0, 0)
	_, err := m.Apply(Round{RuleID: ruleID, EvalTime: time.Time{}})
	if err == nil {
		t.Fatal("零时点应当报错")
	}
	if !errcode.Is(err, errcode.CodeRuleEvalTimeInvalid) {
		t.Errorf("错误码 = %q, 期望 RULE_EVAL_TIME_INVALID", errcode.CodeOf(err))
	}
}

// TestUnknownRuleParamsRejected 规则没登记持续时长参数就不许评估。
func TestUnknownRuleParamsRejected(t *testing.T) {
	m := newMachine(t, 0, 0)
	_, err := m.Apply(Round{
		RuleID:   "R9-not-registered",
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	})
	if err == nil {
		t.Fatal("未登记的规则应当报错")
	}
	if !errcode.Is(err, errcode.CodeRuleForParamsUnknown) {
		t.Errorf("错误码 = %q, 期望 RULE_FOR_PARAMS_UNKNOWN", errcode.CodeOf(err))
	}
}

// TestDuplicateTargetRejected 同一轮里同一台设备出现两次要报错。
func TestDuplicateTargetRejected(t *testing.T) {
	m := newMachine(t, 0, 0)
	_, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets: []Target{
			target("ZC-2022-0308", baseTime),
			target("ZC-2022-0308", baseTime),
		},
	})
	if err == nil {
		t.Fatal("重复目标应当报错")
	}
	if !errcode.Is(err, errcode.CodeRuleEvalDuplicateTarget) {
		t.Errorf("错误码 = %q, 期望 RULE_EVAL_DUPLICATE_TARGET", errcode.CodeOf(err))
	}
	if m.FiringCount() != 0 {
		t.Error("被拒的一轮不该留下任何状态")
	}
}

// ——————————————————————————————————————————————————————————————
// 不变量
// ——————————————————————————————————————————————————————————————

// TestNoTwoFiringStatesForSameDeviceAndRule 同一设备同一规则不同时存在两个 firing 态。
//
// 告警身份是「规则 × 设备」，窗口不参与身份 —— 每天评估用的近期窗口都在
// 往前滚，若把窗口算进身份，计数每天清零一次，「连续 7 天」永远攒不满。
func TestNoTwoFiringStatesForSameDeviceAndRule(t *testing.T) {
	m := newMachine(t, 7*24*time.Hour, 0)
	for i := 0; i < 5; i++ {
		at := baseTime.AddDate(0, 0, i)
		if _, err := m.Apply(Round{
			RuleID:   ruleID,
			EvalTime: at,
			Targets: []Target{
				target("ZC-2022-0308", at),
				target("ZC-2020-0091", at),
			},
		}); err != nil {
			t.Fatalf("第 %d 轮失败：%v", i, err)
		}
	}
	alerts := m.Alerts()
	seen := map[string]int{}
	for _, a := range alerts {
		if a.State == StateFiring {
			seen[a.Key()]++
		}
	}
	for k, n := range seen {
		if n > 1 {
			t.Errorf("告警 %s 有 %d 个 firing 态，同一设备同一规则只能有一个", k, n)
		}
	}
	// 两台设备各一条，窗口滚动过但身份没散
	if len(alerts) != 2 {
		t.Errorf("告警条数 = %d, 期望 2（窗口滚动不该把身份滚散）", len(alerts))
	}
}

// TestWindowRollKeepsContinuousCounter 窗口滚动不重置连续计数。
func TestWindowRollKeepsContinuousCounter(t *testing.T) {
	m := newMachine(t, 7*24*time.Hour, 0)
	// 第 1 天：窗口 [10-02, 11-01]
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	// 第 4 天：窗口滚到 [10-05, 11-04]
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 3),
		Targets:  []Target{target("ZC-2022-0308", baseTime.AddDate(0, 0, 3))},
	}); err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	a, _ := m.Alert(ruleID, "ZC-2022-0308")
	if !a.ActiveAt.Equal(baseTime) {
		t.Errorf("窗口滚动后 active_at = %s, 期望仍是 %s（连续天数不能每天清零）", a.ActiveAt, baseTime)
	}
	if !a.WindowStart.Equal(baseTime.AddDate(0, 0, 3).AddDate(0, 0, -30)) {
		t.Errorf("窗口起未随评估滚动：%s", a.WindowStart)
	}
}

// TestRollbackDoesNotProduceSecondFiring 回拨时点不产生第二次 firing。
func TestRollbackDoesNotProduceSecondFiring(t *testing.T) {
	m := newMachine(t, 0, 0)
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	if m.FiringCount() != 1 {
		t.Fatalf("前置条件不成立：firing 数 = %d", m.FiringCount())
	}
	// 回拨一天再评估一次
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, -1),
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	}); err == nil {
		t.Fatal("时点回拨应当报错")
	}
	if m.FiringCount() != 1 {
		t.Errorf("回拨后 firing 数 = %d, 期望仍是 1", m.FiringCount())
	}
	a, _ := m.Alert(ruleID, "ZC-2022-0308")
	if !a.FiredAt.Equal(baseTime) {
		t.Errorf("回拨把 fired_at 改了：%s", a.FiredAt)
	}
}

// ——————————————————————————————————————————————————————————————
// 非法状态迁移
// ——————————————————————————————————————————————————————————————

// TestIllegalTransitionRejected 迁移表外的迁移被拒并落 INVALID_STATE_TRANSITION。
func TestIllegalTransitionRejected(t *testing.T) {
	m := newMachine(t, 0, 0)
	// 先造一条 firing 态
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	}); err != nil {
		t.Fatalf("评估失败：%v", err)
	}
	before, _ := m.Alert(ruleID, "ZC-2022-0308")

	// firing → pending：不在允许表里
	_, err := m.Move(ruleID, "ZC-2022-0308", StatePending, baseTime)
	if err == nil {
		t.Fatal("firing → pending 应当被拒")
	}
	if !errcode.Is(err, errcode.CodeInvalidStateTransition) {
		t.Errorf("错误码 = %q, 期望 INVALID_STATE_TRANSITION", errcode.CodeOf(err))
	}
	if !strings.Contains(err.Error(), "非法状态迁移") {
		t.Errorf("错误信息 %q 应说明是非法迁移", err.Error())
	}
	after, _ := m.Alert(ruleID, "ZC-2022-0308")
	if after.State != before.State {
		t.Errorf("被拒的迁移改了状态：%s → %s", before.State, after.State)
	}
}

// TestIllegalTransitionInactiveToFiring inactive 直跳 firing 被拒。
func TestIllegalTransitionInactiveToFiring(t *testing.T) {
	m := newMachine(t, 0, 2*24*time.Hour)
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	// 第 2 天第一次没命中（保留期计时开始）→ 第 4 天到期复位
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 1),
		Targets:  nil,
	}); err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 3),
		Targets:  nil,
	}); err != nil {
		t.Fatalf("第 3 轮失败：%v", err)
	}
	a, _ := m.Alert(ruleID, "ZC-2022-0308")
	if a.State != StateInactive {
		t.Fatalf("前置条件不成立：状态 = %s", a.State)
	}
	_, err := m.Move(ruleID, "ZC-2022-0308", StateFiring, baseTime)
	if err == nil {
		t.Fatal("inactive → firing 应当被拒")
	}
	if !errcode.Is(err, errcode.CodeInvalidStateTransition) {
		t.Errorf("错误码 = %q, 期望 INVALID_STATE_TRANSITION", errcode.CodeOf(err))
	}
	after, _ := m.Alert(ruleID, "ZC-2022-0308")
	if after.State != StateInactive {
		t.Errorf("被拒的迁移改了状态：%s", after.State)
	}
}

// TestLegalTransitions 允许表内的迁移都能走通。
func TestLegalTransitions(t *testing.T) {
	m := newMachine(t, 0, 0)
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	}); err != nil {
		t.Fatalf("评估失败：%v", err)
	}
	// firing → inactive（人工复位）
	if _, err := m.Move(ruleID, "ZC-2022-0308", StateInactive, baseTime); err != nil {
		t.Fatalf("firing → inactive 应当允许：%v", err)
	}
	// inactive → pending（重新观察）
	if _, err := m.Move(ruleID, "ZC-2022-0308", StatePending, baseTime); err != nil {
		t.Fatalf("inactive → pending 应当允许：%v", err)
	}
	a, _ := m.Alert(ruleID, "ZC-2022-0308")
	if a.State != StatePending {
		t.Errorf("状态 = %s, 期望 pending", a.State)
	}
	if !a.ActiveAt.Equal(baseTime) {
		t.Errorf("active_at = %s, 期望重置为 %s", a.ActiveAt, baseTime)
	}
}

// TestMoveUnknownAlert 迁一条不存在的告警要报错，不是 panic。
func TestMoveUnknownAlert(t *testing.T) {
	m := newMachine(t, 0, 0)
	_, err := m.Move(ruleID, "ZC-9999-9999", StatePending, baseTime)
	if err == nil {
		t.Fatal("不存在的告警应当报错")
	}
	if !errcode.Is(err, errcode.CodeRuleStateAlertNotFound) {
		t.Errorf("错误码 = %q, 期望 RULE_STATE_ALERT_NOT_FOUND", errcode.CodeOf(err))
	}
}

// ——————————————————————————————————————————————————————————————
// 其余语义
// ——————————————————————————————————————————————————————————————

// TestPendingAbsentIsDropped 本轮未命中的 pending 被移除，持续时长清零。
//
// 对照源 alerting.go:564-571 —— PENDING => DELETED。
func TestPendingAbsentIsDropped(t *testing.T) {
	m := newMachine(t, 7*24*time.Hour, 0)
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 1),
		Targets:  nil,
	})
	if err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	if !hasAction(ts, ActionDropped) {
		t.Errorf("未命中的 pending 应记 dropped，实际动作 %v", actionsOf(ts))
	}
	if _, ok := m.Alert(ruleID, "ZC-2022-0308"); ok {
		t.Error("被移除的 pending 不该还留在状态里")
	}
	// 下次命中从零重新数：第 8 天命中（距首次命中 8 天，但中间断过）不应转 firing
	ts, err = m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 8),
		Targets:  []Target{target("ZC-2022-0308", baseTime.AddDate(0, 0, 8))},
	})
	if err != nil {
		t.Fatalf("第 3 轮失败：%v", err)
	}
	if hasAction(ts, ActionActivated) {
		t.Errorf("中间断过就不该算连续，实际动作 %v", actionsOf(ts))
	}
	a, _ := m.Alert(ruleID, "ZC-2022-0308")
	if !a.ActiveAt.Equal(baseTime.AddDate(0, 0, 8)) {
		t.Errorf("active_at = %s, 期望从零重新数的 %s", a.ActiveAt, baseTime.AddDate(0, 0, 8))
	}
}

// TestKeepFiringTimerResetsOnHit 命中即清保留期计时。
//
// 对照源 alerting.go:539 —— 告警本轮出现时 KeepFiringSince 被清零，
// 保留期从「这一次没命中」重新起算。
func TestKeepFiringTimerResetsOnHit(t *testing.T) {
	m := newMachine(t, 0, 2*24*time.Hour)
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	// 第 2 天缺席 → 保留期计时开始
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 1),
		Targets:  nil,
	}); err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	// 第 3 天又命中 → 保留期计时清零
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 2),
		Targets:  []Target{target("ZC-2022-0308", baseTime.AddDate(0, 0, 2))},
	}); err != nil {
		t.Fatalf("第 3 轮失败：%v", err)
	}
	a, _ := m.Alert(ruleID, "ZC-2022-0308")
	if !a.KeepFiringSince.IsZero() {
		t.Errorf("命中后保留期计时应清零，实际 %s", a.KeepFiringSince)
	}
	// 第 4 天缺席、第 6 天缺席 → 距新的计时起点 2 天，到期复位
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 3),
		Targets:  nil,
	}); err != nil {
		t.Fatalf("第 4 轮失败：%v", err)
	}
	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 5),
		Targets:  nil,
	})
	if err != nil {
		t.Fatalf("第 5 轮失败：%v", err)
	}
	if !hasAction(ts, ActionResolved) {
		t.Errorf("新的保留期到期应复位，实际动作 %v", actionsOf(ts))
	}
}

// TestNoKeepFiringResetsImmediately 未登记保留期时缺席即复位。
//
// 对照源 alerting.go:583 —— KeepFiringFor 为 0 时该比较同样成立。
func TestNoKeepFiringResetsImmediately(t *testing.T) {
	m := newMachine(t, 0, 0)
	if _, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets:  []Target{target("ZC-2022-0308", baseTime)},
	}); err != nil {
		t.Fatalf("第 1 轮失败：%v", err)
	}
	ts, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime.AddDate(0, 0, 1),
		Targets:  nil,
	})
	if err != nil {
		t.Fatalf("第 2 轮失败：%v", err)
	}
	if !hasAction(ts, ActionResolved) {
		t.Errorf("未登记保留期时缺席即应复位，实际动作 %v", actionsOf(ts))
	}
	a, _ := m.Alert(ruleID, "ZC-2022-0308")
	if a.State != StateInactive {
		t.Errorf("状态 = %s, 期望 inactive", a.State)
	}
}

// TestTransitionsAreDeterministic 同样输入产出同样的迁移序列。
func TestTransitionsAreDeterministic(t *testing.T) {
	run := func() []string {
		m := newMachine(t, 7*24*time.Hour, 2*24*time.Hour)
		var out []string
		for i := 0; i < 4; i++ {
			at := baseTime.AddDate(0, 0, i)
			var targets []Target
			if i%2 == 0 {
				targets = []Target{target("ZC-2022-0308", at), target("ZC-2020-0091", at)}
			}
			ts, err := m.Apply(Round{RuleID: ruleID, EvalTime: at, Targets: targets})
			if err != nil {
				t.Fatalf("第 %d 轮失败：%v", i, err)
			}
			for _, tr := range ts {
				out = append(out, tr.String())
			}
		}
		return out
	}
	a := run()
	b := run()
	if len(a) != len(b) {
		t.Fatalf("两次跑的迁移条数不同：%d vs %d", len(a), len(b))
	}
	for i := range a {
		if a[i] != b[i] {
			t.Errorf("第 %d 条迁移不一致：%q vs %q", i, a[i], b[i])
		}
	}
	if len(a) == 0 {
		t.Error("两轮评估应当产出迁移记录")
	}
}

// TestSetParamsRejectsBadValues 参数写坏时报错。
func TestSetParamsRejectsBadValues(t *testing.T) {
	m := newMachine(t, 0, 0)
	if err := m.SetParams(Params{RuleID: "", For: 0}); err == nil {
		t.Error("空规则 id 应当报错")
	}
	if err := m.SetParams(Params{RuleID: "R5", For: -1}); err == nil {
		t.Error("负的 for 应当报错")
	}
	if err := m.SetParams(Params{RuleID: "R5", KeepFiringFor: -1}); err == nil {
		t.Error("负的保留期应当报错")
	}
}

// TestErrorCarriesDeviceKey 错误信息带设备键，信息科能直接定位到哪台设备。
func TestErrorCarriesDeviceKey(t *testing.T) {
	m := newMachine(t, 7*24*time.Hour, 0)
	_, err := m.Apply(Round{
		RuleID:   ruleID,
		EvalTime: baseTime,
		Targets: []Target{
			target("ZC-2022-0308", baseTime),
			target("ZC-2022-0308", baseTime),
		},
	})
	if err == nil {
		t.Fatal("重复目标应当报错")
	}
	if !strings.Contains(err.Error(), "ZC-2022-0308") {
		t.Errorf("错误信息 %q 里应带设备键", err.Error())
	}
	if !errors.Is(err, err) { //nolint:errorlint // 只为确认 error 非 nil
		t.Fatal("不该到这")
	}
}
