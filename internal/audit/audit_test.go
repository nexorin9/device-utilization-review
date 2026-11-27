package audit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fixedClock 固定时钟。
type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }

// entry 一条标准留痕。
func entry(ev, device, asset, rule string, at time.Time) Entry {
	return Entry{
		Event:               ev,
		DeviceCode:          device,
		AssetNo:             asset,
		RuleID:              rule,
		RuleSetVersion:      "idle-utilization@v3",
		Expr:                "usage_count[30d] < baseline_self[30d] * 0.3",
		For:                 "7d",
		BaselineAlgorithm:   "self_prev_window",
		BaselineVersion:     "self-prev-window@v1",
		Threshold:           0.3,
		FactRowRefs:         []string{"vendor_usage.csv:41", "vendor_usage.csv:42"},
		EntityBindingSource: "device_alias",
		WindowStart:         at.Format("2006-01-02"),
		WindowEnd:           at.Add(24 * time.Hour).Format("2006-01-02"),
		At:                  at,
	}
}

// newChain 建一条落盘审计链（临时目录内）。
func newChain(t *testing.T) (*Chain, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "audit", "chain.jsonl")
	c := NewChain(path)
	c.SetClock(func() time.Time { return time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC) })
	return c, path
}

// TestAppendIsAppendOnly 追加式：后来写的条目不改前面任何一条。
func TestAppendIsAppendOnly(t *testing.T) {
	c, path := newChain(t)
	at := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)

	e1, err := c.Append(entry(EventVerdictHit, "VN-8821", "ZC-2021-0188", "R5-idle", at))
	if err != nil {
		t.Fatalf("追加第一条失败: %v", err)
	}
	firstBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读链文件失败: %v", err)
	}

	e2, err := c.Append(entry(EventConfirmed, "VN-8821", "ZC-2021-0188", "R5-idle", at.Add(time.Minute)))
	if err != nil {
		t.Fatalf("追加第二条失败: %v", err)
	}
	e3, err := c.Append(entry(EventDispatched, "VN-8821", "ZC-2021-0188", "R5-idle", at.Add(2*time.Minute)))
	if err != nil {
		t.Fatalf("追加第三条失败: %v", err)
	}

	// 前面那条的哈希不能变。
	if e1.Hash != c.Entries()[0].Hash {
		t.Errorf("第一条的哈希被后面的追加改了: %s → %s", e1.Hash, c.Entries()[0].Hash)
	}
	// 链文件里第一行的内容不能变（只增不改 = 老字节不动）。
	nowBytes := mustRead(t, path)
	if !strings.HasPrefix(string(nowBytes), string(firstBytes)) {
		t.Errorf("追加之后链文件开头的字节变了 —— 这不是追加式写入")
	}
	lines := strings.Split(strings.TrimSpace(string(nowBytes)), "\n")
	if len(lines) != 3 {
		t.Fatalf("链上有 %d 行，应为 3 行", len(lines))
	}
	var reread Entry
	if err := json.Unmarshal([]byte(lines[0]), &reread); err != nil {
		t.Fatalf("第一行不是合法 JSON: %v", err)
	}
	if reread.Hash != e1.Hash || reread.Seq != 1 {
		t.Errorf("第一行被改过: seq=%d hash=%s", reread.Seq, reread.Hash)
	}
	if e2.Seq != 2 || e3.Seq != 3 {
		t.Errorf("序号不连续: %d, %d", e2.Seq, e3.Seq)
	}
	if e2.PrevHash != e1.Hash || e3.PrevHash != e2.Hash {
		t.Errorf("哈希链没接上: %s / %s", e2.PrevHash, e3.PrevHash)
	}
	if res := c.Verify(); !res.OK {
		t.Errorf("健康的链校验没过: %+v", res.Issues)
	}
}

// TestTruncatedChainIsDetected 链被截断时校验要检出并告警。
//
// 这是「有人把中间几条删了」的防线：链外锚点记着链尾是第 N 条，
// 链上只剩 M 条（M < N）—— 一对就知道少了。
func TestTruncatedChainIsDetected(t *testing.T) {
	c, path := newChain(t)
	at := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 4; i++ {
		if _, err := c.Append(entry(EventVerdictHit, "VN-8821", "ZC-2021-0188", "R5-idle", at.Add(time.Duration(i)*24*time.Hour))); err != nil {
			t.Fatalf("追加第 %d 条失败: %v", i+1, err)
		}
	}
	if res := c.Verify(); !res.OK {
		t.Fatalf("追加完就该是完好的: %+v", res.Issues)
	}

	// 人为截断：把链文件砍掉最后两行（模拟链被截短）。
	lines := strings.Split(strings.TrimSpace(string(mustRead(t, path))), "\n")
	truncated := strings.Join(lines[:2], "\n") + "\n"
	if err := os.WriteFile(path, []byte(truncated), 0o644); err != nil {
		t.Fatalf("写截断后的链失败: %v", err)
	}

	c2 := NewChain(path)
	if err := c2.Load(); err != nil {
		t.Fatalf("读截断后的链失败: %v", err)
	}
	res := c2.Verify()
	if res.OK {
		t.Fatal("链被截断了，校验却说是好的 —— 这正是不能静默接受的情况")
	}
	if !hasIssue(res, "truncated") {
		t.Errorf("没检出截断: %+v", res.Issues)
	}
	for _, is := range res.Issues {
		if is.Kind == "truncated" && !strings.Contains(is.Detail, "截掉") {
			t.Errorf("截断的说明没点明少了多少条: %s", is.Detail)
		}
	}
}

// TestSeqGapIsDetected 序号跳号要检出。
func TestSeqGapIsDetected(t *testing.T) {
	c, path := newChain(t)
	at := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		if _, err := c.Append(entry(EventVerdictHit, "VN-8821", "ZC-2021-0188", "R5-idle", at.Add(time.Duration(i)*24*time.Hour))); err != nil {
			t.Fatalf("追加失败: %v", err)
		}
	}
	// 删掉中间一行：序号从 1,2,3 变成 1,3（锚点还指着第 3 条）。
	lines := strings.Split(strings.TrimSpace(string(mustRead(t, path))), "\n")
	kept := []string{lines[0], lines[2]}
	if err := os.WriteFile(path, []byte(strings.Join(kept, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("写链失败: %v", err)
	}
	c2 := NewChain(path)
	if err := c2.Load(); err != nil {
		t.Fatalf("读链失败: %v", err)
	}
	res := c2.Verify()
	if res.OK {
		t.Fatal("序号跳号了，校验却说是好的")
	}
	if !hasIssue(res, "seq_gap") {
		t.Errorf("没检出序号跳号: %+v", res.Issues)
	}
	if !hasIssue(res, "prev_hash_mismatch") {
		t.Errorf("没检出哈希接不上: %+v", res.Issues)
	}
}

// TestTamperedEntryIsDetected 被改过的条目要检出。
func TestTamperedEntryIsDetected(t *testing.T) {
	c, path := newChain(t)
	at := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		if _, err := c.Append(entry(EventVerdictHit, "VN-8821", "ZC-2021-0188", "R5-idle", at.Add(time.Duration(i)*24*time.Hour))); err != nil {
			t.Fatalf("追加失败: %v", err)
		}
	}
	// 把第一条的确认人改成别人（典型的「事后改记录」）。
	lines := strings.Split(strings.TrimSpace(string(mustRead(t, path))), "\n")
	var first Entry
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("解析第一行失败: %v", err)
	}
	first.ConfirmedBy = "设备科 王工"
	patched, _ := json.Marshal(first)
	lines[0] = string(patched)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("写链失败: %v", err)
	}
	c2 := NewChain(path)
	if err := c2.Load(); err != nil {
		t.Fatalf("读链失败: %v", err)
	}
	res := c2.Verify()
	if res.OK {
		t.Fatal("有人改过记录，校验却说是好的")
	}
	if !hasIssue(res, "hash_mismatch") {
		t.Errorf("没检出被改过的条目: %+v", res.Issues)
	}
}

// TestMissingHeadPointerIsDetected 链外锚点没了要报出来。
func TestMissingHeadPointerIsDetected(t *testing.T) {
	c, path := newChain(t)
	at := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	if _, err := c.Append(entry(EventVerdictHit, "VN-8821", "ZC-2021-0188", "R5-idle", at)); err != nil {
		t.Fatalf("追加失败: %v", err)
	}
	if err := os.Remove(c.HeadPath()); err != nil {
		t.Fatalf("删锚点失败: %v", err)
	}
	c2 := NewChain(path)
	if err := c2.Load(); err != nil {
		t.Fatalf("读链失败: %v", err)
	}
	res := c2.Verify()
	if res.OK {
		t.Fatal("锚点没了，校验却说是好的")
	}
	if !hasIssue(res, "head_missing") {
		t.Errorf("没检出锚点缺失: %+v", res.Issues)
	}
}

// TestReplayRestoresFullTrajectory 回放要能还原「命中 → 确认 → 派单 → 撤回」。
func TestReplayRestoresFullTrajectory(t *testing.T) {
	c, _ := newChain(t)
	at := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)

	hit := entry(EventVerdictHit, "VN-8821", "ZC-2021-0188", "R5-idle", at)
	hit.Verdict = "idle"
	if _, err := c.Append(hit); err != nil {
		t.Fatalf("追加命中留痕失败: %v", err)
	}
	conf := entry(EventConfirmed, "VN-8821", "ZC-2021-0188", "R5-idle", at.Add(time.Hour))
	conf.StateTransition = TransitionHitPendingToConfirmed
	conf.ConfirmedBy = "设备科 李工"
	conf.ConfirmedAt = at.Add(time.Hour)
	if _, err := c.Append(conf); err != nil {
		t.Fatalf("追加确认留痕失败: %v", err)
	}
	disp := entry(EventDispatched, "VN-8821", "ZC-2021-0188", "R5-idle", at.Add(2*time.Hour))
	disp.StateTransition = TransitionConfirmedToDispatched
	disp.TicketNo = "ITSM-000001"
	disp.DispatchedAt = at.Add(2 * time.Hour)
	if _, err := c.Append(disp); err != nil {
		t.Fatalf("追加派单留痕失败: %v", err)
	}
	rev := entry(EventReverted, "VN-8821", "ZC-2021-0188", "R5-idle", at.Add(3*time.Hour))
	rev.StateTransition = TransitionDispatchedToReverted
	rev.Note = "经核实设备在正常使用"
	if _, err := c.Append(rev); err != nil {
		t.Fatalf("追加撤回留痕失败: %v", err)
	}

	traj := c.Replay("VN-8821")
	if len(traj.Steps) != 4 {
		t.Fatalf("轨迹有 %d 步，应为 4 步", len(traj.Steps))
	}
	wantEvents := []string{EventVerdictHit, EventConfirmed, EventDispatched, EventReverted}
	for i, want := range wantEvents {
		if traj.Steps[i].Event != want {
			t.Errorf("第 %d 步是 %s，应为 %s", i+1, traj.Steps[i].Event, want)
		}
	}
	if traj.ConfirmedBy != "设备科 李工" {
		t.Errorf("轨迹里没有确认人: %+v", traj)
	}
	if traj.TicketNo != "ITSM-000001" {
		t.Errorf("轨迹里没有工单号: %+v", traj)
	}
	if traj.FinalState != "reverted" {
		t.Errorf("最终状态是 %s，应为 reverted", traj.FinalState)
	}
	if len(traj.EvidenceRefs) == 0 {
		t.Error("轨迹里没有证据行引用")
	}
	if traj.RuleID != "R5-idle" {
		t.Errorf("轨迹里没有规则 id: %+v", traj)
	}
	// 用资产编号查也要能查到同一台设备（院内两套编码并存）。
	traj2 := c.Replay("ZC-2021-0188")
	if len(traj2.Steps) != 4 {
		t.Errorf("按资产编号查轨迹有 %d 步，应为 4 步", len(traj2.Steps))
	}
	// 别的设备查不到。
	if got := len(c.Replay("VN-0000").Steps); got != 0 {
		t.Errorf("没这台设备却回了 %d 步", got)
	}
}

// TestDedupKeepsChainShort 同一件事反复追加只留一条。
func TestDedupKeepsChainShort(t *testing.T) {
	c, _ := newChain(t)
	at := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	e1, err := c.Append(entry(EventVerdictHit, "VN-8821", "ZC-2021-0188", "R5-idle", at))
	if err != nil {
		t.Fatalf("追加失败: %v", err)
	}
	e2, err := c.Append(entry(EventVerdictHit, "VN-8821", "ZC-2021-0188", "R5-idle", at.Add(time.Hour)))
	if err != nil {
		t.Fatalf("重复追加失败: %v", err)
	}
	if c.Len() != 1 {
		t.Errorf("同一件事写了 %d 条，应为 1 条", c.Len())
	}
	if e1.Seq != e2.Seq || e1.Hash != e2.Hash {
		t.Errorf("重复追加返回的不是同一条: %+v vs %+v", e1, e2)
	}
	// 换台设备就是另一件事。
	if _, err := c.Append(entry(EventVerdictHit, "VN-9100", "ZC-2021-0189", "R5-idle", at)); err != nil {
		t.Fatalf("追加另一台失败: %v", err)
	}
	if c.Len() != 2 {
		t.Errorf("链上有 %d 条，应为 2 条", c.Len())
	}
}

// TestChainSurvivesRestart 重启后旧留痕还在。
func TestChainSurvivesRestart(t *testing.T) {
	c, path := newChain(t)
	at := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		if _, err := c.Append(entry(EventConfirmed, "VN-8821", "ZC-2021-0188", "R5-idle", at.Add(time.Duration(i)*24*time.Hour))); err != nil {
			t.Fatalf("追加失败: %v", err)
		}
	}
	c2 := NewChain(path)
	if err := c2.Load(); err != nil {
		t.Fatalf("重启后读链失败: %v", err)
	}
	if c2.Len() != 3 {
		t.Fatalf("重启后链上有 %d 条，应为 3 条", c2.Len())
	}
	if res := c2.Verify(); !res.OK {
		t.Errorf("重启后校验没过: %+v", res.Issues)
	}
	// 重启后接着写，序号与哈希链继续接得上。
	e, err := c2.Append(entry(EventDispatched, "VN-8821", "ZC-2021-0188", "R5-idle", at.Add(time.Hour)))
	if err != nil {
		t.Fatalf("重启后追加失败: %v", err)
	}
	if e.Seq != 4 {
		t.Errorf("重启后追加的序号是 %d，应为 4", e.Seq)
	}
	if res := c2.Verify(); !res.OK {
		t.Errorf("重启后追加再校验没过: %+v", res.Issues)
	}
}

// TestQueryFilters 按设备 / 规则 / 时间窗查。
func TestQueryFilters(t *testing.T) {
	c, _ := newChain(t)
	base := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	mustAppend(t, c, entry(EventVerdictHit, "VN-8821", "ZC-2021-0188", "R5-idle", base))
	mustAppend(t, c, entry(EventConfirmed, "VN-8821", "ZC-2021-0188", "R5-idle", base.Add(time.Hour)))
	mustAppend(t, c, entry(EventVerdictHit, "VN-9100", "ZC-2021-0189", "R6-idle", base.Add(48*time.Hour)))

	if got := c.Query(Filter{DeviceCode: "VN-8821"}); len(got) != 2 {
		t.Errorf("按设备查有 %d 条，应为 2 条", len(got))
	}
	if got := c.Query(Filter{AssetNo: "ZC-2021-0189"}); len(got) != 1 {
		t.Errorf("按资产编号查有 %d 条，应为 1 条", len(got))
	}
	if got := c.Query(Filter{RuleID: "R6-idle"}); len(got) != 1 {
		t.Errorf("按规则查有 %d 条，应为 1 条", len(got))
	}
	if got := c.Query(Filter{Event: EventConfirmed}); len(got) != 1 {
		t.Errorf("按事件查有 %d 条，应为 1 条", len(got))
	}
	if got := c.Query(Filter{From: base.Add(24 * time.Hour)}); len(got) != 1 {
		t.Errorf("按时间窗查有 %d 条，应为 1 条", len(got))
	}
	if got := c.Query(Filter{DeviceCode: "VN-8821", Limit: 1}); len(got) != 1 {
		t.Errorf("限一条却回了 %d 条", len(got))
	}
}

// TestAppendRejectsInvalidEntry 不合法的条目要拒收并给错误码。
func TestAppendRejectsInvalidEntry(t *testing.T) {
	c, _ := newChain(t)
	at := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)

	noEvent := entry("", "VN-8821", "ZC-2021-0188", "R5-idle", at)
	if _, err := c.Append(noEvent); err == nil {
		t.Error("缺事件名的条目被收下了")
	} else if !strings.Contains(err.Error(), "AUDIT_ENTRY_INVALID") {
		t.Errorf("错误码不对: %v", err)
	}

	noDevice := entry(EventVerdictHit, "", "", "R5-idle", at)
	if _, err := c.Append(noDevice); err == nil {
		t.Error("缺设备标识的条目被收下了")
	}
	if c.Len() != 0 {
		t.Errorf("被拒的条目不该留在链上，链上有 %d 条", c.Len())
	}
}

// TestBrokenChainFileIsReported 链文件里有坏行要报错，不能静默跳过。
func TestBrokenChainFileIsReported(t *testing.T) {
	_, path := newChain(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("建目录失败: %v", err)
	}
	if err := os.WriteFile(path, []byte("{\"seq\":1}\n{这不是 JSON\n"), 0o644); err != nil {
		t.Fatalf("写坏链失败: %v", err)
	}
	c := NewChain(path)
	err := c.Load()
	if err == nil {
		t.Fatal("链里有坏行却读成功了 —— 跳过等于把被改过的那条藏起来")
	}
	if !strings.Contains(err.Error(), "AUDIT_CHAIN_BROKEN") {
		t.Errorf("错误码不对: %v", err)
	}
}

// hasIssue 判断校验结果里有没有某类问题。
func hasIssue(res VerifyResult, kind string) bool {
	for _, is := range res.Issues {
		if is.Kind == kind {
			return true
		}
	}
	return false
}

// mustAppend 追加一条（失败即测试失败）。
func mustAppend(t *testing.T, c *Chain, e Entry) {
	t.Helper()
	if _, err := c.Append(e); err != nil {
		t.Fatalf("追加留痕失败: %v", err)
	}
}

// mustRead 读文件（失败即测试失败）。
func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读 %s 失败: %v", path, err)
	}
	return data
}
