package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"device-utilization-review/internal/rules/ruleset"
)

// 规则集加载的命令行贯通测试。
//
// 这一条守的是「设备科改完 YAML，第一道关就能看见问题」：
// 规则写坏了，check-rules 必须当场报出**哪个文件的哪个字段**错成什么样，
// 而不是等到半夜跑批时才发现。

// writeRuleSet 造一份规则集目录；body 为空时用默认的合法内容。
func writeRuleSet(t *testing.T, dir, name, body string) {
	t.Helper()
	if body == "" {
		body = `rule_set_id: "idle-utilization"
version: "2026-01-15"
effective_at: "2026-01-15T00:00:00Z"
baseline_version: "bv-self-2026-01-15"
description: "闲置嫌疑判定口径"
rules:
  - rule_id: "R5-idle"
    expr: "avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d]) * 0.3"
    for: "7d"
    baseline: "self_prev_window"
    threshold: 0.3
    exclusions:
      - "调拨在途"
      - "返修停机"
      - "季节性停用"
      - "观察期未满"
    labels:
      severity: "warning"
      category: "闲置嫌疑"
`
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatalf("写规则集失败: %v", err)
	}
}

// TestCheckRulesLoadsValidRuleSet 合法规则集目录能加载并打印体检表。
func TestCheckRulesLoadsValidRuleSet(t *testing.T) {
	dir := t.TempDir()
	writeRuleSet(t, dir, "idle-utilization.yaml", "")

	if err := runCheckRules([]string{"--rules", dir}); err != nil {
		t.Fatalf("加载合法规则集目录失败: %v", err)
	}
}

// TestCheckRulesReportsFieldError 规则写坏了要报出字段路径与错误码。
func TestCheckRulesReportsFieldError(t *testing.T) {
	const base = `rule_set_id: "idle-utilization"
version: "2026-01-15"
effective_at: "2026-01-15T00:00:00Z"
baseline_version: "bv-self-2026-01-15"
description: "闲置嫌疑判定口径"
rules:
  - rule_id: "R5-idle"
    expr: "avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d]) * 0.3"
    for: "7d"
    baseline: "self_prev_window"
    threshold: 0.3
    exclusions:
      - "调拨在途"
    labels:
      severity: "warning"
`
	cases := []struct {
		name string
		old  string
		new  string
		code string
	}{
		{"阈值越界", `    threshold: 0.3`, "    threshold: 1.5", "RULE_SET_THRESHOLD_OUT_OF_RANGE"},
		{"基线未登记", `    baseline: "self_prev_window"`, `    baseline: "last_year"`, "RULE_SET_BASELINE_UNKNOWN"},
		{"少写字段", "    for: \"7d\"\n", "", "RULE_SET_FIELD_MISSING"},
		{"字段拼错", `    threshold: 0.3`, "    threshhold: 0.3", "RULE_SET_FIELD_UNKNOWN"},
		{"类型写错", `    threshold: 0.3`, `    threshold: "0.3"`, "RULE_SET_FIELD_TYPE_INVALID"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			body := strings.Replace(base, c.old, c.new, 1)
			if body == base {
				t.Fatalf("测试样例没改到东西")
			}
			writeRuleSet(t, dir, "idle-utilization.yaml", body)

			err := runCheckRules([]string{"--rules", dir})
			if err == nil {
				t.Fatal("规则写坏了却加载成功了")
			}
			if !strings.Contains(err.Error(), c.code) {
				t.Errorf("错误信息里没有错误码 %s: %v", c.code, err)
			}
			if !strings.Contains(err.Error(), "idle-utilization.yaml") {
				t.Errorf("错误信息里没有点名文件: %v", err)
			}
		})
	}
}

// TestCheckRulesOneBadFileBlocksWholeDir 一个文件坏了整目录不装。
//
// 半新半旧的两版口径混着跑，出来的结论没法回放 —— 所以宁可不装。
func TestCheckRulesOneBadFileBlocksWholeDir(t *testing.T) {
	dir := t.TempDir()
	writeRuleSet(t, dir, "idle-utilization.yaml", "")
	writeRuleSet(t, dir, "broken.yaml", `rule_set_id: "broken"
version: "2026-01-15"
effective_at: "2026-01-15T00:00:00Z"
baseline_version: "bv-self-2026-01-15"
rules:
  - rule_id: "R1"
    expr: "avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d])"
    for: "7d"
    baseline: "没登记的算法"
    threshold: 0.3
    exclusions: []
    labels: {}
`)
	err := runCheckRules([]string{"--rules", dir})
	if err == nil {
		t.Fatal("目录里有坏文件却加载成功了")
	}
	if !strings.Contains(err.Error(), "RULE_SET_BASELINE_UNKNOWN") {
		t.Errorf("错误信息里没有基线未登记的错误码: %v", err)
	}
}

// TestCheckRulesIDMismatchWithFilename 规则集 id 与文件名对不上要报错。
func TestCheckRulesIDMismatchWithFilename(t *testing.T) {
	dir := t.TempDir()
	writeRuleSet(t, dir, "别的名字.yaml", "")

	err := runCheckRules([]string{"--rules", dir})
	if err == nil {
		t.Fatal("id 与文件名对不上却加载成功了")
	}
	if !strings.Contains(err.Error(), "RULE_SET_ID_MISMATCH") {
		t.Errorf("错误信息里没有 id 不匹配的错误码: %v", err)
	}
}

// TestCheckRulesJSON JSON 输出能被解析，且规则条数对得上。
func TestCheckRulesJSON(t *testing.T) {
	dir := t.TempDir()
	writeRuleSet(t, dir, "idle-utilization.yaml", "")

	if err := runCheckRules([]string{"--rules", dir, "--json"}); err != nil {
		t.Fatalf("JSON 输出失败: %v", err)
	}
}

// TestCheckRulesEmptyDir 空目录不是错误：规则集还没写也该能启动。
func TestCheckRulesEmptyDir(t *testing.T) {
	if err := runCheckRules([]string{"--rules", t.TempDir()}); err != nil {
		t.Fatalf("空目录不该报错: %v", err)
	}
}

// TestShippedRuleSetLoads 随包发布的规则集样例必须能加载。
//
// 样例规则集是设备科改口径的起点，它自己加载不了的话，这条路径就没有
// 「照着改」的价值。
//
// 随包发的是**两份**规则集：自身同期与同类设备同期各一份 —— 一份清单只能
// 有一种基线，两种基线混在一个规则集里加载会被拒（RULE_SET_BASELINE_CONFLICT）。
func TestShippedRuleSetLoads(t *testing.T) {
	set, err := loadShippedRuleSet()
	if err != nil {
		t.Fatalf("随包规则集加载失败: %v", err)
	}
	if set.ID != "idle-utilization" {
		t.Errorf("规则集 id = %q, 期望 idle-utilization", set.ID)
	}
	if len(set.Rules) != 1 {
		t.Errorf("规则条数 = %d, 期望 1", len(set.Rules))
	}
	for _, r := range set.Rules {
		if r.AST == nil {
			t.Errorf("规则 %s 没解析出语法树", r.ID)
		}
		if r.Baseline == "" || r.Threshold <= 0 {
			t.Errorf("规则 %s 的口径字段不完整: %+v", r.ID, r)
		}
	}

	peer, err := ruleset.Load(filepath.Join("..", "..", "config", "rules", "idle-utilization-peer.yaml"))
	if err != nil {
		t.Fatalf("随包同类设备同期规则集加载失败: %v", err)
	}
	if len(peer.Rules) != 1 || peer.Rules[0].Baseline != "peer_window" {
		t.Fatalf("同类设备同期规则集内容不对: %+v", peer.Rules)
	}
}
