package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 这一组测试守的是「改口径」这条命令线的行为：
//
//	1. 干跑（--dry-run）只跑闸门，不换口径、不落档案；
//	2. 用例没过 → 报错退出，且**什么都不落地**（旧版本原样在跑）；
//	3. 换成功 → 版本进档案，rules-history 能回看；
//	4. 换口径必须署名。

// 随包规则集与离线用例集（测试的工作目录是本包目录）。
const (
	shippedRuleSet = "../../config/rules/idle-utilization.yaml"
	shippedCases   = "../../tests/gold/rules"
)

// TestReloadRulesDryRun 干跑：过闸门但不换口径。
func TestReloadRulesDryRun(t *testing.T) {
	versions := t.TempDir()
	err := runReloadRules([]string{
		"--rules", shippedRuleSet,
		"--cases", shippedCases,
		"--versions", versions,
		"--by", "设备科 李工",
		"--dry-run",
	})
	if err != nil {
		t.Fatalf("随包规则集不该被闸门挡下：%v", err)
	}
	// 干跑不落档案。
	entries, err := os.ReadDir(versions)
	if err != nil {
		t.Fatalf("读版本档案目录失败：%v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("干跑不该落档案，目录里有 %d 个文件", len(entries))
	}
}

// TestReloadRulesRejectsBrokenRule 改坏的规则集：报错退出，且什么都不落地。
func TestReloadRulesRejectsBrokenRule(t *testing.T) {
	dir := t.TempDir()
	versions := t.TempDir()

	data, err := os.ReadFile(shippedRuleSet)
	if err != nil {
		t.Fatalf("读随包规则集失败：%v", err)
	}
	broken := filepath.Join(dir, "idle-utilization.yaml")
	out := strings.Replace(string(data), "threshold: 0.3", "threshold: 0.25", 1)
	if out == string(data) {
		t.Fatal("没能在规则集里定位到阈值")
	}
	if err := os.WriteFile(broken, []byte(out), 0o644); err != nil {
		t.Fatalf("写规则集失败：%v", err)
	}

	err = runReloadRules([]string{
		"--rules", broken,
		"--cases", shippedCases,
		"--versions", versions,
		"--by", "设备科 李工",
		"--summary", "把闲置阈值调严",
	})
	if err == nil {
		t.Fatal("改坏的规则集不该被放行")
	}
	if !strings.Contains(err.Error(), "RULE_SET_TEST_FAILED") {
		t.Fatalf("错误里没有规则集测试失败这个码：%v", err)
	}
	// 被拒的口径不进档案。
	entries, err := os.ReadDir(versions)
	if err != nil {
		t.Fatalf("读版本档案目录失败：%v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("被拒的口径不该进档案，目录里有 %d 个文件", len(entries))
	}
}

// TestReloadRulesArchivesAndHistory 换成功：版本进档案，能回看。
func TestReloadRulesArchivesAndHistory(t *testing.T) {
	versions := t.TempDir()
	err := runReloadRules([]string{
		"--rules", shippedRuleSet,
		"--cases", shippedCases,
		"--versions", versions,
		"--by", "设备科 李工",
		"--summary", "首版口径",
	})
	if err != nil {
		t.Fatalf("随包规则集不该被闸门挡下：%v", err)
	}
	entries, err := os.ReadDir(versions)
	if err != nil {
		t.Fatalf("读版本档案目录失败：%v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("版本档案目录里应有 1 个文件，实际 %d 个", len(entries))
	}
	if entries[0].Name() != "idle-utilization.json" {
		t.Fatalf("版本档案文件名 = %q，期望 idle-utilization.json", entries[0].Name())
	}
	// 回看：版本号、署名、说明都要在。
	body, err := os.ReadFile(filepath.Join(versions, "idle-utilization.json"))
	if err != nil {
		t.Fatalf("读版本档案失败：%v", err)
	}
	for _, want := range []string{"2026-01-20", "设备科 李工", "首版口径"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("版本档案里没有 %q：\n%s", want, body)
		}
	}
	// rules-history 能把这一版列出来。
	if err := runRulesHistory([]string{"--versions", versions}); err != nil {
		t.Fatalf("回看历史版本失败：%v", err)
	}
}

// TestReloadRulesRequiresBy 换口径必须署名。
func TestReloadRulesRequiresBy(t *testing.T) {
	err := runReloadRules([]string{
		"--rules", shippedRuleSet,
		"--cases", shippedCases,
		"--versions", t.TempDir(),
	})
	if err == nil {
		t.Fatal("没署名不该放行换口径")
	}
	if !strings.Contains(err.Error(), "--by") {
		t.Fatalf("错误没提示要署名：%v", err)
	}
}

// TestReportBindsRuleSetVersion 判定清单记着产出它的规则集版本。
//
// 「这条结论是哪一版口径算出来的」—— 判定清单里必须能直接看到，
// 事后回放才有着落。
func TestReportBindsRuleSetVersion(t *testing.T) {
	out := filepath.Join(t.TempDir(), "verdicts.csv")
	if err := runReport([]string{
		"--samples", "../../tests/samples",
		"--out", out,
		"--rule-set", shippedRuleSet,
	}); err != nil {
		t.Fatalf("report 失败：%v", err)
	}
	body, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("读判定清单失败：%v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	if len(lines) < 2 {
		t.Fatalf("判定清单只有 %d 行", len(lines))
	}
	header := strings.Split(lines[0], ",")
	colSet := headerIndex(header, "rule_set_id")
	colVer := headerIndex(header, "rule_set_version")
	colRule := headerIndex(header, "basis_rule")
	if colSet < 0 || colVer < 0 || colRule < 0 {
		t.Fatalf("判定清单缺版本列：%v", header)
	}
	// 8 条判定（与 task 1 基线一致），每条都带版本号。
	if got := len(lines) - 1; got != 8 {
		t.Fatalf("判定条数 = %d，期望 8", got)
	}
	colVerdict := headerIndex(header, "verdict")
	for _, line := range lines[1:] {
		cols := strings.Split(line, ",")
		if cols[colSet] != "idle-utilization" {
			t.Errorf("判定 %s 的规则集 = %q，期望 idle-utilization", cols[1], cols[colSet])
		}
		if cols[colVer] != "2026-01-20" {
			t.Errorf("判定 %s 的版本 = %q，期望 2026-01-20", cols[1], cols[colVer])
		}
		// 依据规则看结论类型：数据不全的条目挂 R7（「采集缺口时不得给出
		// 闲置结论」），其余挂规则集里那条闲置规则 R5-idle。
		want := "R5-idle"
		if cols[colVerdict] == "insufficient_data" {
			want = "R7"
		}
		if cols[colRule] != want {
			t.Errorf("判定 %s（%s）的依据规则 = %q，期望 %q",
				cols[1], cols[colVerdict], cols[colRule], want)
		}
	}
}
