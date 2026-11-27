package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// rulecheck / doctor 两个子命令的命令行贯通测试。
//
// 守的是「设备科改完 YAML，第一道关就能看见问题」这条纪律：
//
//  1. 随包口径跑离线用例集要**退出码 0**（全绿放行）；
//  2. 改坏一条用例后要**退出码非 0**，且诊断打印出**差异字段**；
//  3. doctor 要打印体检表，且有 fail 项时退出码非 0。
//
// 这三条是命令行层的**对外契约**：CI 与合入流程靠退出码判断，
// 靠 stdout 里的话判断就等于没有契约。

// captureRuleCheckStdout 把标准输出重定向到文件，返回读回内容的函数。
func captureRuleCheckStdout(t *testing.T) func() string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "out.txt")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("建输出文件失败: %v", err)
	}
	old := os.Stdout
	os.Stdout = f
	return func() string {
		os.Stdout = old
		f.Close()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("读输出失败: %v", err)
		}
		return string(data)
	}
}

// shippedRuleCaseDir 随包发布的离线规则用例集目录。
func shippedRuleCaseDir() string {
	return filepath.Join("..", "..", "tests", "gold", "rules")
}

// shippedRuleSetPath 随包发布的规则集文件。
func shippedRuleSetPath() string {
	return filepath.Join("..", "..", "config", "rules", "idle-utilization.yaml")
}

// TestRuleCheckCommandPassesOnShippedSuite 随包口径跑离线用例集要退出码 0。
//
// 这一条是「改口径先跑单测」这条纪律的地基：闸门本身得先是绿的，
// 否则这条命令谁也不会信。
func TestRuleCheckCommandPassesOnShippedSuite(t *testing.T) {
	restore := captureRuleCheckStdout(t)
	err := runRuleCheck([]string{"--rules", shippedRuleSetPath(), "--files", shippedRuleCaseDir()})
	out := restore()

	if err != nil {
		t.Fatalf("随包口径应当全绿（退出码 0），实际报错: %v\n%s", err, out)
	}
	if !strings.Contains(out, "全绿") {
		t.Fatalf("输出里要写明全绿：%s", out)
	}
	if !strings.Contains(out, "用例 30 条") {
		t.Fatalf("输出里要报出用例条数：%s", out)
	}
}

// TestRuleCheckCommandFailsOnBrokenCase 改坏一条用例后退出码非 0，
// 且诊断打印出差异字段。
func TestRuleCheckCommandFailsOnBrokenCase(t *testing.T) {
	// 复制一份用例集，把 R5-01 的期望阈值线从 3 改成 5 —— 复算出来是 3。
	src := shippedRuleCaseDir()
	dst := filepath.Join(t.TempDir(), "rules")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatalf("建目录失败: %v", err)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatalf("读用例集目录失败: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatalf("读用例集失败: %v", err)
		}
		body := string(data)
		if e.Name() == "r5_for_duration.yaml" {
			body = strings.Replace(body, "        threshold_line: 3\n", "        threshold_line: 5\n", 1)
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), []byte(body), 0o644); err != nil {
			t.Fatalf("写用例集失败: %v", err)
		}
	}

	restore := captureRuleCheckStdout(t)
	err = runRuleCheck([]string{"--rules", shippedRuleSetPath(), "--files", dst})
	out := restore()

	if err == nil {
		t.Fatalf("有用例没过时退出码必须非 0\n%s", out)
	}
	if !errors.Is(err, errRuleCheckFailed) {
		t.Fatalf("错误值不对：%v", err)
	}
	if !strings.Contains(out, "FAIL R5-01") {
		t.Fatalf("输出里要点名没过的是哪条用例：%s", out)
	}
	if !strings.Contains(out, "threshold_line") {
		t.Fatalf("输出里要打印出差异字段名：%s", out)
	}
	if !strings.Contains(out, "期望 5.0000") || !strings.Contains(out, "实际 3.0000") {
		t.Fatalf("输出里要打印出期望值与实际值：%s", out)
	}
}

// TestRuleCheckCommandJSONOutput --json 输出机器可读结果。
func TestRuleCheckCommandJSONOutput(t *testing.T) {
	restore := captureRuleCheckStdout(t)
	err := runRuleCheck([]string{"--rules", shippedRuleSetPath(), "--files", shippedRuleCaseDir(), "--json"})
	out := restore()

	if err != nil {
		t.Fatalf("随包口径应当全绿: %v", err)
	}
	var payload struct {
		OK       bool `json:"ok"`
		Total    int  `json:"total"`
		Passed   int  `json:"passed"`
		Failed   int  `json:"failed"`
		Skipped  int  `json:"skipped"`
		CaseFile []string
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("JSON 输出解析失败: %v\n%s", err, out)
	}
	if !payload.OK {
		t.Fatalf("随包口径应当全绿：%s", out)
	}
	if payload.Total != 30 {
		t.Fatalf("用例总数不对：%d", payload.Total)
	}
	if payload.Failed != 0 {
		t.Fatalf("没过条数不对：%d", payload.Failed)
	}
	if payload.Skipped == 0 {
		t.Fatalf("未认领条数应当大于 0（R1/R2/R4/R6/R7 由别的层保证）")
	}
}

// TestRuleCheckCommandVerbosePrintsEveryCase --verbose 逐条打印。
func TestRuleCheckCommandVerbosePrintsEveryCase(t *testing.T) {
	restore := captureRuleCheckStdout(t)
	err := runRuleCheck([]string{"--rules", shippedRuleSetPath(), "--files", shippedRuleCaseDir(), "--verbose"})
	out := restore()

	if err != nil {
		t.Fatalf("随包口径应当全绿: %v", err)
	}
	if !strings.Contains(out, "PASS R5-01") {
		t.Fatalf("--verbose 要逐条打印通过项：%s", out)
	}
	if !strings.Contains(out, "SKIP R6-01") {
		t.Fatalf("--verbose 要逐条打印未认领项（覆盖面要看得见）：%s", out)
	}
}

// TestRuleCheckCommandAcceptsPositionalCasePaths 位置参数也要能收用例集路径。
func TestRuleCheckCommandAcceptsPositionalCasePaths(t *testing.T) {
	restore := captureRuleCheckStdout(t)
	err := runRuleCheck([]string{"--rules", shippedRuleSetPath(), shippedRuleCaseDir()})
	out := restore()

	if err != nil {
		t.Fatalf("位置参数收用例集路径应当全绿: %v\n%s", err, out)
	}
}

// TestRuleCheckCommandRejectsMissingPaths 路径不存在要报错，不是静默全绿。
func TestRuleCheckCommandRejectsMissingPaths(t *testing.T) {
	restore := captureRuleCheckStdout(t)
	err := runRuleCheck([]string{"--rules", shippedRuleSetPath(), "--files", filepath.Join(t.TempDir(), "没有这个.yaml")})
	restore()

	if err == nil {
		t.Fatal("用例集路径不存在时必须报错")
	}
}

// TestDoctorCommandPrintsTable doctor 要打印体检表。
func TestDoctorCommandPrintsTable(t *testing.T) {
	base := t.TempDir()
	cfg := writeDoctorConfig(t, base)

	restore := captureRuleCheckStdout(t)
	err := runDoctor([]string{"--config", cfg})
	out := restore()

	// 规则集目录缺失 → 有 fail 项 → 退出码非 0。
	if err == nil {
		t.Fatalf("规则集目录缺失时 doctor 应当失败\n%s", out)
	}
	for _, want := range []string{"配置", "目录", "存储", "规则集", "凭据位", "DEVICE_GATEWAY_TOKEN"} {
		if !strings.Contains(out, want) {
			t.Fatalf("体检表里缺 %s 这一栏：%s", want, out)
		}
	}
	if !strings.Contains(out, "[FAIL]") || !strings.Contains(out, "[WARN]") {
		t.Fatalf("体检表要标出状态：%s", out)
	}
	// 凭据真值一个字节都不许出现在体检表里。
	if strings.Contains(out, "DEVICE_GATEWAY_TOKEN=") {
		t.Fatalf("体检表里出现了凭据赋值：%s", out)
	}
}

// TestDoctorCommandSucceedsWhenEverythingReady 全部就绪时退出码 0。
func TestDoctorCommandSucceedsWhenEverythingReady(t *testing.T) {
	base := t.TempDir()
	cfg := writeDoctorConfig(t, base)

	rulesDir := filepath.Join(base, "rules")
	if err := os.MkdirAll(rulesDir, 0o755); err != nil {
		t.Fatalf("建目录失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(rulesDir, "idle-utilization.yaml"), []byte(`rule_set_id: "idle-utilization"
version: "2026-01-15"
effective_at: "2026-01-15T00:00:00Z"
baseline_version: "bv-self-2026-01-15"
rules:
  - rule_id: "R5-idle"
    expr: "avg_over_time(usage_count[30d]) < baseline_self(usage_count[90d]) * 0.3"
    for: "7d"
    baseline: "self_prev_window"
    threshold: 0.3
    exclusions:
      - "调拨在途"
    labels:
      basis: "R5"
`), 0o644); err != nil {
		t.Fatalf("写规则集失败: %v", err)
	}
	for _, d := range []string{"usage-inbox", "facts", "reports"} {
		if err := os.MkdirAll(filepath.Join(base, d), 0o755); err != nil {
			t.Fatalf("建目录失败: %v", err)
		}
	}
	// 四个凭据位都配上：缺一个就会留下一条 warn，结论就不是「全部就绪」了。
	for _, env := range []string{
		"DEVICE_GATEWAY_TOKEN", "ASSET_TOKEN", "ITSM_TOKEN", "HIS_TOKEN",
	} {
		t.Setenv(env, "dummy-token-for-doctor-check")
	}

	restore := captureRuleCheckStdout(t)
	err := runDoctor([]string{"--config", cfg})
	out := restore()

	if err != nil {
		t.Fatalf("全部就绪时 doctor 应当通过（退出码 0）: %v\n%s", err, out)
	}
	if !strings.Contains(out, "全部就绪") {
		t.Fatalf("输出里要写明全部就绪：%s", out)
	}
}

// writeDoctorConfig 写一份指向临时目录的配置文件。
func writeDoctorConfig(t *testing.T, base string) string {
	t.Helper()
	cfg := filepath.Join(base, "config.yaml")
	body := `server:
  addr: "127.0.0.1:8420"
ingest:
  device_gateway_base_url: "http://device-gateway.hos.local:8080"
  asset_base_url: "http://asset-ledger.hos.local:8080"
  itsm_base_url: "http://itsm.hos.local:8080"
  his_base_url: "http://his-view.hos.local:8080"
  his_dsn: "oracle://readonly@his-view.hos.local:1521/HIS"
  his_view: "V_DEVICE_CHECK_COUNT"
  usage_inbox_dir: "` + filepath.Join(base, "usage-inbox") + `"
  request_timeout: "10s"
  max_retries: 3
  page_size: 200
  his_sql_driver: "oracle"
store:
  backend: "sqlite"
  path: "` + filepath.Join(base, "facts") + `"
  retention_days: 180
  shard_days: 1
  min_keep_shards: 2
evaluation:
  interval: "10m"
  window_days: 30
  min_coverage_days: 25
  threshold: 0.3
  for_days: 7
  keep_firing_for: "2h"
  baseline_algorithm: ""
  observation_days: 60
  max_evidence: 8
rules:
  dir: "` + filepath.Join(base, "rules") + `"
  version: ""
report:
  out_dir: "` + filepath.Join(base, "reports") + `"
credentials:
  device_gateway_token_env: "DEVICE_GATEWAY_TOKEN"
  asset_token_env: "ASSET_TOKEN"
  itsm_token_env: "ITSM_TOKEN"
  his_token_env: "HIS_TOKEN"
`
	if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
		t.Fatalf("写配置失败: %v", err)
	}
	return cfg
}
