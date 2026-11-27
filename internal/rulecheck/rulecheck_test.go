package rulecheck

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 离线规则单测执行层的测试。
//
// 这一层守的是「改口径先跑单测」这条纪律有没有真的落地：
//
//  1. 全绿时报告放行；
//  2. 有一条没过时报告不放行，且**差异落到字段**（不是只说一句「没过」）；
//  3. 诊断里带得上「哪条用例、哪台设备、哪个时点」——
////     没有这三样，设备科拿着报告去查要重跑一遍才知道问题在哪。

// defaultCaseBody 默认的规则用例集正文。
//
// 单独提成常量：测试要能对它做定点替换（把期望值改坏），
// 写在函数体里就没法替换了。
const defaultCaseBody = `rule_set: "rules/idle-v1.yaml"
cases:
  - case_id: "RC-01"
    eval_time: "2025-06-01T00:00:00Z"
    group_name: "device"
    alertname: "R5-idle"
    device_code: "VN-7001"
    metric: "usage_count"
    rule:
      window_days: 14
      threshold: 0.3
      for_days: 0
      baseline_algorithm: "self_prev_window"
    window:
      days: 14
      start: "2025-05-19"
      end: "2025-06-01"
      baseline_start: "2025-05-05"
      baseline_end: "2025-05-18"
    ledger:
      status: "在用"
      install_date: "2019-06-20"
    daily:
      recent_start: "2025-05-19"
      recent: [0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0]
      baseline_start: "2025-05-05"
      baseline: [10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10]
    exp_alerts:
      - verdict: "idle"
        basis_rule: "R5"
        recent_avg: 0
        baseline_avg: 10
        threshold_line: 3
    exp_basis:
      rule_id: "R5"
      metric: "usage_count"
      baseline_algorithm: "self_prev_window"
      threshold: 0.3
      threshold_line: 3
      trailing_below_days: 14
      basis: "for=0 直接判定"
`

// writeCaseSet 写一份规则用例集；body 为空时用默认的合法内容。
func writeCaseSet(t *testing.T, dir, name, body string) string {
	t.Helper()
	if body == "" {
		body = defaultCaseBody
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建目录失败: %v", err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatalf("写用例集失败: %v", err)
	}
	return p
}

// defaultRuleBody 默认的规则集正文。
const defaultRuleBody = `rule_set_id: "idle-utilization"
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
      basis: "R5"
`

// writeRuleSetFile 写一份规则集文件。
func writeRuleSetFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	if body == "" {
		body = defaultRuleBody
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建目录失败: %v", err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatalf("写规则集失败: %v", err)
	}
	return p
}

// TestRunGreenCaseSuitePasses 全绿时报告放行，且逐条都记了结果。
func TestRunGreenCaseSuitePasses(t *testing.T) {
	caseDir := t.TempDir()
	writeCaseSet(t, caseDir, "rc.yaml", "")
	ruleDir := t.TempDir()
	writeRuleSetFile(t, ruleDir, "idle-utilization.yaml", "")

	rep, err := Run(Options{
		CasePaths: []string{caseDir},
		RulePaths: []string{ruleDir},
	})
	if err != nil {
		t.Fatalf("跑离线单测失败: %v", err)
	}
	if !rep.OK() {
		t.Fatalf("全绿用例集应当放行，实际没过 %d 条", rep.Failed())
	}
	if rep.Total() != 1 || rep.Passed() != 1 {
		t.Fatalf("用例计数不对：total=%d passed=%d", rep.Total(), rep.Passed())
	}
	if len(rep.Sets) != 1 {
		t.Fatalf("应当只有一段规则集结果，实际 %d 段", len(rep.Sets))
	}
	c := rep.Sets[0].Cases[0]
	if c.Status != StatusPass {
		t.Fatalf("用例状态不对：%s（%s）", c.Status, c.Reason)
	}
	if !c.Bound {
		t.Fatal("用例应当被规则集认领")
	}
}

// TestRunBrokenCaseReportsFieldDifference 改坏一条用例后：
// 报告不放行，且差异要落到**字段**（不是只说一句「没过」）。
func TestRunBrokenCaseReportsFieldDifference(t *testing.T) {
	caseDir := t.TempDir()
	// 把期望的阈值线从 3 改成 5 —— 复算出来是 3，对不上。
	writeCaseSet(t, caseDir, "rc.yaml", strings.Replace(defaultCaseBody,
		"      threshold_line: 3\n    exp_basis:", "      threshold_line: 5\n    exp_basis:", 1))
	ruleDir := t.TempDir()
	writeRuleSetFile(t, ruleDir, "idle-utilization.yaml", "")

	rep, err := Run(Options{
		CasePaths: []string{caseDir},
		RulePaths: []string{ruleDir},
	})
	if err != nil {
		t.Fatalf("跑离线单测失败: %v", err)
	}
	if rep.OK() {
		t.Fatal("有用例没过时报告不得放行")
	}
	if rep.Failed() != 1 {
		t.Fatalf("没过条数不对：%d", rep.Failed())
	}
	c := rep.Sets[0].Cases[0]
	if c.Status != StatusFail {
		t.Fatalf("用例状态不对：%s", c.Status)
	}
	if len(c.Differences) == 0 {
		t.Fatal("没过时必须给出逐字段差异")
	}
	found := false
	for _, d := range c.Differences {
		if d.Field == "threshold_line" {
			found = true
			if d.Expected != "5.0000" {
				t.Fatalf("期望值不对：%s", d.Expected)
			}
			if d.Actual != "3.0000" {
				t.Fatalf("实际值不对：%s", d.Actual)
			}
		}
	}
	if !found {
		t.Fatalf("差异里没有 threshold_line 字段：%+v", c.Differences)
	}
}

// TestFailureDiagnosisCarriesDeviceAndEvalTime 诊断要带得上设备与评估时点。
//
// 没有这两样，设备科拿着报告去查还得自己翻用例集 —— 报告的价值就废了一半。
func TestFailureDiagnosisCarriesDeviceAndEvalTime(t *testing.T) {
	caseDir := t.TempDir()
	writeCaseSet(t, caseDir, "rc.yaml", strings.Replace(defaultCaseBody,
		"      threshold_line: 3\n    exp_basis:", "      threshold_line: 5\n    exp_basis:", 1))
	ruleDir := t.TempDir()
	writeRuleSetFile(t, ruleDir, "idle-utilization.yaml", "")

	rep, err := Run(Options{
		CasePaths: []string{caseDir},
		RulePaths: []string{ruleDir},
	})
	if err != nil {
		t.Fatalf("跑离线单测失败: %v", err)
	}
	c := rep.Sets[0].Cases[0]
	if c.CaseID != "RC-01" {
		t.Fatalf("用例 id 不对：%s", c.CaseID)
	}
	if c.DeviceCode != "VN-7001" {
		t.Fatalf("设备编号不对：%s", c.DeviceCode)
	}
	if c.EvalTime != "2025-06-01T00:00:00Z" {
		t.Fatalf("评估时点不对：%s", c.EvalTime)
	}
	if c.AlertName != "R5-idle" {
		t.Fatalf("规则名不对：%s", c.AlertName)
	}
	if c.RuleID != "R5-idle" {
		t.Fatalf("认领规则 id 不对：%s", c.RuleID)
	}
}

// TestRunReportsThresholdMismatchAsRuleThreshold 口径改了（规则阈值与用例不一致）
// 要单独报出来：这是「改口径忘了改用例」，与「算错了」不是一回事。
func TestRunReportsThresholdMismatchAsRuleThreshold(t *testing.T) {
	caseDir := t.TempDir()
	writeCaseSet(t, caseDir, "rc.yaml", "")
	ruleDir := t.TempDir()
	writeRuleSetFile(t, ruleDir, "idle-utilization.yaml",
		strings.Replace(defaultRuleBody, "    threshold: 0.3", "    threshold: 0.25", 1))

	rep, err := Run(Options{
		CasePaths: []string{caseDir},
		RulePaths: []string{ruleDir},
	})
	if err != nil {
		t.Fatalf("跑离线单测失败: %v", err)
	}
	if rep.OK() {
		t.Fatal("口径不一致时不得放行")
	}
	c := rep.Sets[0].Cases[0]
	found := false
	for _, d := range c.Differences {
		if d.Field == "rule_threshold" {
			found = true
			if d.Expected != "0.3000" || d.Actual != "0.2500" {
				t.Fatalf("阈值差异不对：%s / %s", d.Expected, d.Actual)
			}
		}
	}
	if !found {
		t.Fatalf("差异里没有 rule_threshold 字段：%+v", c.Differences)
	}
}

// unboundCaseBody 一条**不被规则集认领**的用例。
//
// 把 alertname 与依据条款都改成规则集里没有的 R6 —— 只改 alertname 会被
// labels.basis 认领走（那正是 R5-idle 规则的认领路径之一）。
func unboundCaseBody() string {
	body := strings.Replace(defaultCaseBody,
		`    alertname: "R5-idle"`, `    alertname: "R6-excluded"`, 1)
	body = strings.Replace(body, `      rule_id: "R5"`, `      rule_id: "R6"`, 1)
	return body
}

// twoCaseBody 两条用例：一条被规则集认领，一条不被认领。
const twoCaseBody = `rule_set: "rules/idle-v1.yaml"
cases:
  - case_id: "RC-01"
    eval_time: "2025-06-01T00:00:00Z"
    group_name: "device"
    alertname: "R5-idle"
    device_code: "VN-7001"
    metric: "usage_count"
    rule:
      window_days: 14
      threshold: 0.3
      for_days: 0
      baseline_algorithm: "self_prev_window"
    window:
      days: 14
      start: "2025-05-19"
      end: "2025-06-01"
      baseline_start: "2025-05-05"
      baseline_end: "2025-05-18"
    ledger:
      status: "在用"
      install_date: "2019-06-20"
    daily:
      recent_start: "2025-05-19"
      recent: [0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0]
      baseline_start: "2025-05-05"
      baseline: [10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10]
    exp_alerts:
      - verdict: "idle"
        basis_rule: "R5"
        recent_avg: 0
        baseline_avg: 10
        threshold_line: 3
    exp_basis:
      rule_id: "R5"
      metric: "usage_count"
      baseline_algorithm: "self_prev_window"
      threshold: 0.3
      threshold_line: 3
      trailing_below_days: 14
      basis: "for=0 直接判定"

  - case_id: "RC-02"
    eval_time: "2025-06-01T00:00:00Z"
    group_name: "device"
    alertname: "R6-excluded"
    device_code: "VN-7002"
    metric: "usage_count"
    rule:
      window_days: 14
      threshold: 0.3
      for_days: 0
      baseline_algorithm: "self_prev_window"
    window:
      days: 14
      start: "2025-05-19"
      end: "2025-06-01"
    ledger:
      status: "返修停机"
      install_date: "2019-06-20"
    daily:
      recent_start: "2025-05-19"
      recent: [0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0]
      baseline_start: "2025-05-05"
      baseline: [10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10]
    exp_alerts:
      - verdict: "excluded"
        basis_rule: "R6"
        exclusion_reason: "返修停机"
    exp_basis:
      rule_id: "R6"
      metric: "usage_count"
      baseline_algorithm: "self_prev_window"
      threshold: 0.3
      trailing_below_days: 14
      basis: "返修停机排除"
`

// TestRunUnboundCasesAreSkippedNotFailed 没被认领的用例记「未认领」，
// 不计入失败 —— R1 / R2 / R4 / R6 / R7 考的是规则集之外的口径约束。
func TestRunUnboundCasesAreSkippedNotFailed(t *testing.T) {
	caseDir := t.TempDir()
	// 两条用例：一条被认领（R5-idle），一条不被认领（R6-excluded）。
	writeCaseSet(t, caseDir, "rc.yaml", twoCaseBody)
	ruleDir := t.TempDir()
	writeRuleSetFile(t, ruleDir, "idle-utilization.yaml", "")

	rep, err := Run(Options{
		CasePaths: []string{caseDir},
		RulePaths: []string{ruleDir},
	})
	if err != nil {
		t.Fatalf("跑离线单测失败: %v", err)
	}
	if rep.Failed() != 0 {
		t.Fatalf("未认领的用例不该算失败，实际 %d 条", rep.Failed())
	}
	if rep.Skipped() != 1 {
		t.Fatalf("未认领条数不对：%d", rep.Skipped())
	}
	if rep.Passed() != 1 {
		t.Fatalf("通过条数不对：%d", rep.Passed())
	}
	if !rep.OK() {
		t.Fatal("有被认领且全绿时应当放行")
	}
}

// TestRunNoBoundCasesIsNotAccepted 一条用例都没被认领 = 等于没设闸门：
// 必须挡住，不能放行。
func TestRunNoBoundCasesIsNotAccepted(t *testing.T) {
	caseDir := t.TempDir()
	writeCaseSet(t, caseDir, "rc.yaml", unboundCaseBody())
	ruleDir := t.TempDir()
	writeRuleSetFile(t, ruleDir, "idle-utilization.yaml", "")

	rep, err := Run(Options{
		CasePaths: []string{caseDir},
		RulePaths: []string{ruleDir},
	})
	if err != nil {
		t.Fatalf("跑离线单测失败: %v", err)
	}
	if rep.OK() {
		t.Fatal("一条用例都没被认领时不得放行")
	}
	found := false
	for _, c := range rep.Sets[0].Cases {
		if strings.Contains(c.Reason, "认领") {
			found = true
		}
	}
	if !found {
		t.Fatalf("报告里要写明「没有任何一条用例认领这份规则集」：%+v", rep.Sets[0].Cases)
	}
}

// TestRunWithCaseFileAndRuleFile 单文件路径也要能用（设备科常只点一个文件）。
func TestRunWithCaseFileAndRuleFile(t *testing.T) {
	casePath := writeCaseSet(t, t.TempDir(), "rc.yaml", "")
	rulePath := writeRuleSetFile(t, t.TempDir(), "idle-utilization.yaml", "")

	rep, err := Run(Options{
		CasePaths: []string{casePath},
		RulePaths: []string{rulePath},
	})
	if err != nil {
		t.Fatalf("跑离线单测失败: %v", err)
	}
	if !rep.OK() {
		t.Fatalf("单文件全绿应当放行，实际没过 %d 条", rep.Failed())
	}
	if len(rep.CaseFiles) != 1 {
		t.Fatalf("用例集文件数不对：%d", len(rep.CaseFiles))
	}
}

// TestRunRejectsMissingPaths 路径不存在要报错，不静默空跑。
func TestRunRejectsMissingPaths(t *testing.T) {
	rulePath := writeRuleSetFile(t, t.TempDir(), "idle-utilization.yaml", "")

	if _, err := Run(Options{
		CasePaths: []string{filepath.Join(t.TempDir(), "不存在.yaml")},
		RulePaths: []string{rulePath},
	}); err == nil {
		t.Fatal("用例集路径不存在时必须报错")
	}

	casePath := writeCaseSet(t, t.TempDir(), "rc.yaml", "")
	if _, err := Run(Options{
		CasePaths: []string{casePath},
		RulePaths: []string{filepath.Join(t.TempDir(), "不存在.yaml")},
	}); err == nil {
		t.Fatal("规则集路径不存在时必须报错")
	}
}

// TestRunRequiresBothPaths 用例集与规则集都是必填。
func TestRunRequiresBothPaths(t *testing.T) {
	if _, err := Run(Options{RulePaths: []string{"x"}}); err == nil {
		t.Fatal("没给用例集时必须报错")
	}
	if _, err := Run(Options{CasePaths: []string{"x"}}); err == nil {
		t.Fatal("没给规则集时必须报错")
	}
}

// TestRunEmptyCaseDirRejected 空用例集目录要报错（题目是空的 = 没考）。
func TestRunEmptyCaseDirRejected(t *testing.T) {
	empty := t.TempDir()
	rulePath := writeRuleSetFile(t, t.TempDir(), "idle-utilization.yaml", "")
	if _, err := Run(Options{
		CasePaths: []string{empty},
		RulePaths: []string{rulePath},
	}); err == nil {
		t.Fatal("空用例集目录必须报错")
	}
}

// TestReportJSONIsMachineReadable 报告要能进 JSON 输出（CI 靠它读结果）。
func TestReportJSONIsMachineReadable(t *testing.T) {
	caseDir := t.TempDir()
	writeCaseSet(t, caseDir, "rc.yaml", strings.Replace(defaultCaseBody,
		"      threshold_line: 3\n    exp_basis:", "      threshold_line: 5\n    exp_basis:", 1))
	ruleDir := t.TempDir()
	writeRuleSetFile(t, ruleDir, "idle-utilization.yaml", "")

	rep, err := Run(Options{
		CasePaths: []string{caseDir},
		RulePaths: []string{ruleDir},
	})
	if err != nil {
		t.Fatalf("跑离线单测失败: %v", err)
	}
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		t.Fatalf("报告转 JSON 失败: %v", err)
	}
	s := string(data)
	for _, key := range []string{`"case_id"`, `"eval_time"`, `"device_code"`, `"differences"`, `"field"`, `"expected"`, `"actual"`} {
		if !strings.Contains(s, key) {
			t.Fatalf("JSON 输出缺字段 %s：%s", key, s)
		}
	}
}

// TestDifferenceString 一行差异渲染成人话。
func TestDifferenceString(t *testing.T) {
	d := Difference{Field: "threshold_line", Expected: "5.0000", Actual: "3.0000"}
	want := "threshold_line：期望 5.0000，实际 3.0000"
	if got := d.String(); got != want {
		t.Fatalf("差异渲染不对：%s", got)
	}
}
