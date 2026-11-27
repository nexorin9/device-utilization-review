package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/audit"
)

// TestReportWritesVerdictAuditChain report 把这一期的判定写进审计链。
//
// 端到端：真实形态的厂商投递目录 → 判定 → 审计链落盘 → 链上有几条留痕、
// 每条带规则 id 与证据行引用。这是「结论怎么来的」的凭据起点。
func TestReportWritesVerdictAuditChain(t *testing.T) {
	dir := t.TempDir()
	chainPath := filepath.Join(dir, "audit", "chain.jsonl")
	outPath := filepath.Join(dir, "reports", "verdicts.csv")

	_, err := captureOutput(t, func() error {
		return runReport([]string{
			"--samples", "../../tests/samples",
			"--out", outPath,
			"--audit-chain", chainPath,
		})
	})
	if err != nil {
		t.Fatalf("跑 report 失败: %v", err)
	}

	chain := audit.NewChain(chainPath)
	if err := chain.Load(); err != nil {
		t.Fatalf("读审计链失败: %v", err)
	}
	if chain.Len() == 0 {
		t.Fatal("审计链上一条留痕都没有")
	}
	// 每条留痕都要能回答「凭什么这么说」：规则 id + 证据行引用。
	for _, e := range chain.Entries() {
		if e.Event != audit.EventVerdictHit && e.Event != audit.EventVerdictCleared {
			t.Errorf("留痕事件是 %s，应为判定类事件", e.Event)
		}
		if e.RuleID == "" {
			t.Errorf("留痕没有规则 id: %+v", e)
		}
		if e.WindowStart == "" || e.WindowEnd == "" {
			t.Errorf("留痕没有判定窗口: %+v", e)
		}
	}
	// 校验必须通过。
	if res := chain.Verify(); !res.OK {
		t.Errorf("新写的链校验没过: %+v", res.Issues)
	}

	// 同一份数据再跑一遍：链不该变长（同一件事只留一条）。
	before := chain.Len()
	if _, err := captureOutput(t, func() error {
		return runReport([]string{
			"--samples", "../../tests/samples",
			"--out", filepath.Join(dir, "reports", "verdicts2.csv"),
			"--audit-chain", chainPath,
		})
	}); err != nil {
		t.Fatalf("第二次跑 report 失败: %v", err)
	}
	chain2 := audit.NewChain(chainPath)
	if err := chain2.Load(); err != nil {
		t.Fatalf("读审计链失败: %v", err)
	}
	if chain2.Len() != before {
		t.Errorf("同一份数据跑两遍，链从 %d 条变成 %d 条 —— 去重没生效", before, chain2.Len())
	}
}

// TestAuditCommandReplaysTrajectory 回放命令能还原一台设备的完整轨迹。
func TestAuditCommandReplaysTrajectory(t *testing.T) {
	dir := t.TempDir()
	chainPath := filepath.Join(dir, "audit", "chain.jsonl")
	chain := audit.NewChain(chainPath)
	at := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)

	steps := []audit.Entry{
		{Event: audit.EventVerdictHit, DeviceCode: "VN-8821", AssetNo: "ZC-2021-0188",
			RuleID: "R5-idle", Verdict: "idle", FactRowRefs: []string{"vendor_usage.csv:41"},
			WindowStart: "2026-10-20", WindowEnd: "2026-11-18", At: at},
		{Event: audit.EventConfirmed, DeviceCode: "VN-8821", AssetNo: "ZC-2021-0188",
			RuleID: "R5-idle", ConfirmedBy: "设备科 李工", StateTransition: audit.TransitionHitPendingToConfirmed,
			FactRowRefs: []string{"vendor_usage.csv:41"}, WindowStart: "2026-10-20", WindowEnd: "2026-11-18",
			At: at.Add(time.Hour)},
		{Event: audit.EventDispatched, DeviceCode: "VN-8821", AssetNo: "ZC-2021-0188",
			RuleID: "R5-idle", TicketNo: "ITSM-000001", StateTransition: audit.TransitionConfirmedToDispatched,
			FactRowRefs: []string{"vendor_usage.csv:41"}, WindowStart: "2026-10-20", WindowEnd: "2026-11-18",
			At: at.Add(2 * time.Hour)},
		{Event: audit.EventReverted, DeviceCode: "VN-8821", AssetNo: "ZC-2021-0188",
			RuleID: "R5-idle", StateTransition: audit.TransitionDispatchedToReverted,
			Note: "经核实设备在正常使用", FactRowRefs: []string{"vendor_usage.csv:41"},
			WindowStart: "2026-10-20", WindowEnd: "2026-11-18", At: at.Add(3 * time.Hour)},
	}
	for _, e := range steps {
		if _, err := chain.Append(e); err != nil {
			t.Fatalf("追加留痕失败: %v", err)
		}
	}

	out, err := captureOutput(t, func() error {
		return runAudit([]string{"--chain", chainPath, "--device", "VN-8821"})
	})
	if err != nil {
		t.Fatalf("回放失败: %v", err)
	}
	for _, want := range []string{"verdict_hit", "confirmed", "dispatched", "reverted",
		"设备科 李工", "ITSM-000001", "vendor_usage.csv:41", "最终状态: reverted"} {
		if !strings.Contains(out, want) {
			t.Errorf("回放输出里没有 %q:\n%s", want, out)
		}
	}
}

// TestAuditCommandDetectsTamperedChain 校验命令能检出被改过的链。
func TestAuditCommandDetectsTamperedChain(t *testing.T) {
	dir := t.TempDir()
	chainPath := filepath.Join(dir, "audit", "chain.jsonl")
	chain := audit.NewChain(chainPath)
	at := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		day := at.Add(time.Duration(i) * 24 * time.Hour)
		if _, err := chain.Append(audit.Entry{
			Event: audit.EventVerdictHit, DeviceCode: "VN-8821", AssetNo: "ZC-2021-0188",
			RuleID: "R5-idle", WindowStart: day.Format("2006-01-02"),
			WindowEnd: day.Add(24 * time.Hour).Format("2006-01-02"),
			At:        day,
		}); err != nil {
			t.Fatalf("追加留痕失败: %v", err)
		}
	}

	// 砍掉最后一行：链被截短。
	data, err := os.ReadFile(chainPath)
	if err != nil {
		t.Fatalf("读链失败: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if err := os.WriteFile(chainPath, []byte(strings.Join(lines[:1], "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("写截断链失败: %v", err)
	}

	out, runErr := captureOutput(t, func() error {
		return runAudit([]string{"--chain", chainPath, "--verify"})
	})
	if runErr == nil {
		t.Fatal("链被截断了，校验却通过了 —— 这正是不能静默接受的情况")
	}
	if !strings.Contains(out, "truncated") && !strings.Contains(out, "截掉") {
		t.Errorf("校验输出没点明截断:\n%s", out)
	}
	if !strings.Contains(runErr.Error(), "审计链校验没通过") {
		t.Errorf("错误说明不对: %v", runErr)
	}
}

// TestAuditCommandRequiresCondition 不给条件就报错，不刷屏。
func TestAuditCommandRequiresCondition(t *testing.T) {
	dir := t.TempDir()
	chainPath := filepath.Join(dir, "audit", "chain.jsonl")
	if _, err := captureOutput(t, func() error {
		return runAudit([]string{"--chain", chainPath})
	}); err == nil {
		t.Fatal("不给任何条件却没报错 —— 链一大就刷屏")
	}
}
