package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 运行环境体检的测试。
//
// 这一层守的是「部署时最耗时的不是装，是装完不知道哪里没配对」：
//
//  1. 缺什么写什么，不猜（缺配置说缺配置，不替科室填默认值）；
//  2. 凭据只报「已设置 / 未设置」，**真值一个字节都不许出现在体检表里**；
//  3. 真跑不起来的东西（配置读不出、目录建不出、规则装不上）判 fail，
//     其余（缺凭据、上游还没接）只判 warn。

// writeFile 写一个文件（父目录自动建）。
func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("建目录失败: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("写文件失败: %v", err)
	}
}

// writeConfig 写一份指向临时目录的配置文件。
//
// 体检要按**真实配置**跑：目录项、规则目录、存储路径都从配置里来，
// 用内置默认值的话，相对路径会跟着测试的工作目录跑偏。
func writeConfig(t *testing.T, base string) string {
	t.Helper()
	p := filepath.Join(base, "config.yaml")
	writeFile(t, p, `server:
  addr: "127.0.0.1:8420"
ingest:
  device_gateway_base_url: "http://device-gateway.hos.local:8080"
  asset_base_url: "http://asset-ledger.hos.local:8080"
  itsm_base_url: "http://itsm.hos.local:8080"
  his_base_url: "http://his-view.hos.local:8080"
  usage_inbox_dir: "`+filepath.Join(base, "usage-inbox")+`"
  request_timeout: "10s"
  max_retries: 3
  page_size: 200
  his_sql_driver: "oracle"
store:
  backend: "sqlite"
  path: "`+filepath.Join(base, "facts")+`"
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
  dir: "`+filepath.Join(base, "rules")+`"
  version: ""
report:
  out_dir: "`+filepath.Join(base, "reports")+`"
credentials:
  device_gateway_token_env: "DEVICE_GATEWAY_TOKEN"
  asset_token_env: "ASSET_TOKEN"
  itsm_token_env: "ITSM_TOKEN"
  his_token_env: "HIS_TOKEN"
`)
	return p
}

// findCheck 按分类与名称找一条体检项。
func findCheck(t *testing.T, rep *Report, category, name string) Check {
	t.Helper()
	for _, c := range rep.Checks {
		if c.Category == category && c.Name == name {
			return c
		}
	}
	t.Fatalf("体检表里没有 %s / %s：%+v", category, name, rep.Checks)
	return Check{}
}

// envLookup 造一个环境变量查询函数。
func envLookup(vars map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := vars[k]
		return v, ok
	}
}

// TestDoctorReportsMissingConfigAsWarn 配置不存在只是 warn ——
// 「还没配」和「配错了」是两回事。
func TestDoctorReportsMissingConfigAsWarn(t *testing.T) {
	base := t.TempDir()
	rep := Run(Options{
		ConfigPath: filepath.Join(base, "没有这个.yaml"),
		RulesDir:   filepath.Join(base, "rules"),
		LookupEnv:  envLookup(nil),
	})
	c := findCheck(t, rep, "配置", "配置文件")
	if c.Status != StatusWarn {
		t.Fatalf("配置文件不存在应判 warn，实际 %s：%s", c.Status, c.Detail)
	}
	if !strings.Contains(c.Detail, "不存在") {
		t.Fatalf("说明里要写清缺什么：%s", c.Detail)
	}
}

// TestDoctorReportsBrokenConfigAsFail 配置写坏了要判 fail，并立刻停。
func TestDoctorReportsBrokenConfigAsFail(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.yaml")
	writeFile(t, p, "server:\n  addr: 127.0.0.1:8420\n  上游: 不是合法键\n")

	rep := Run(Options{ConfigPath: p, LookupEnv: envLookup(nil)})
	c := findCheck(t, rep, "配置", "配置文件")
	if c.Status != StatusFail {
		t.Fatalf("配置非法应判 fail，实际 %s：%s", c.Status, c.Detail)
	}
	if rep.OK() {
		t.Fatal("有 fail 项时体检不得算通过")
	}
	if len(rep.Failed()) != 1 {
		t.Fatalf("fail 项数不对：%d", len(rep.Failed()))
	}
}

// TestDoctorReportsRuntimeDirsAsWarn 服务启动时会自动建运行期目录，
// 所以「不存在」是 warn，不是 fail。
func TestDoctorReportsRuntimeDirsAsWarn(t *testing.T) {
	base := t.TempDir()
	rep := Run(Options{
		ConfigPath: writeConfig(t, base),
		LookupEnv:  envLookup(nil),
	})
	c := findCheck(t, rep, "目录", "事实存储目录")
	if c.Status != StatusWarn {
		t.Fatalf("运行期目录不存在应判 warn，实际 %s：%s", c.Status, c.Detail)
	}
	if !strings.Contains(c.Detail, "自动创建") {
		t.Fatalf("说明里要写清服务启动时会建：%s", c.Detail)
	}
}

// TestDoctorReportsMissingRulesDirAsFail 规则集目录是随产品发布的，
// 缺了就是部署不完整，判 fail。
func TestDoctorReportsMissingRulesDirAsFail(t *testing.T) {
	base := t.TempDir()
	rep := Run(Options{
		ConfigPath: writeConfig(t, base),
		LookupEnv:  envLookup(nil),
	})
	c := findCheck(t, rep, "规则集", "规则集目录")
	if c.Status != StatusFail {
		t.Fatalf("规则集目录不存在应判 fail，实际 %s：%s", c.Status, c.Detail)
	}
	if rep.OK() {
		t.Fatal("有 fail 项时体检不得算通过")
	}
}

// TestDoctorReportsBrokenRulesDirAsFail 规则集写坏了要判 fail 并点名。
func TestDoctorReportsBrokenRulesDirAsFail(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "rules")
	writeFile(t, filepath.Join(dir, "bad.yaml"), "rule_set_id: \"bad\"\nversion: \"x\"\n")

	rep := Run(Options{
		ConfigPath: writeConfig(t, base),
		LookupEnv:  envLookup(nil),
	})
	c := findCheck(t, rep, "规则集", "规则集目录")
	if c.Status != StatusFail {
		t.Fatalf("规则集装载失败应判 fail，实际 %s：%s", c.Status, c.Detail)
	}
	if !strings.Contains(c.Detail, "bad.yaml") && !strings.Contains(c.Detail, dir) {
		t.Fatalf("说明里要点名是哪个目录：%s", c.Detail)
	}
}

// TestDoctorReportsLoadedRuleSet 规则集能装上要报出条数与版本。
func TestDoctorReportsLoadedRuleSet(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "rules")
	writeFile(t, filepath.Join(dir, "idle-utilization.yaml"), `rule_set_id: "idle-utilization"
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
`)

	rep := Run(Options{
		ConfigPath: writeConfig(t, base),
		LookupEnv:  envLookup(nil),
	})
	c := findCheck(t, rep, "规则集", "规则集目录")
	if c.Status != StatusOK {
		t.Fatalf("规则集能装上应判 ok，实际 %s：%s", c.Status, c.Detail)
	}
	if !strings.Contains(c.Detail, "1 条规则") {
		t.Fatalf("说明里要报出规则条数：%s", c.Detail)
	}
	set := findCheck(t, rep, "规则集", "idle-utilization")
	if !strings.Contains(set.Detail, "2026-01-15") {
		t.Fatalf("规则集那行要报出版本号：%s", set.Detail)
	}
}

// TestDoctorCredentialPresenceOnly 凭据只报「已设置 / 未设置」，
// 真值一个字节都不许出现在体检表里。
func TestDoctorCredentialPresenceOnly(t *testing.T) {
	const secret = "super-secret-token-value"
	base := t.TempDir()
	rep := Run(Options{
		ConfigPath: writeConfig(t, base),
		LookupEnv:  envLookup(map[string]string{"DEVICE_GATEWAY_TOKEN": secret}),
	})

	c := findCheck(t, rep, "凭据位", "设备采集令牌")
	if c.Status != StatusOK {
		t.Fatalf("凭据已设置应判 ok，实际 %s：%s", c.Status, c.Detail)
	}
	if !strings.Contains(c.Detail, "已设置") {
		t.Fatalf("说明里要写「已设置」：%s", c.Detail)
	}
	for _, ch := range rep.Checks {
		if strings.Contains(ch.Detail, secret) {
			t.Fatalf("体检表里出现了凭据真值：%s", ch.Detail)
		}
	}
	// 未设置的那几个仍要报出来，并点名环境变量键名。
	missing := findCheck(t, rep, "凭据位", "资产台账令牌")
	if missing.Status != StatusWarn {
		t.Fatalf("凭据未设置应判 warn，实际 %s", missing.Status)
	}
	if !strings.Contains(missing.Detail, "ASSET_TOKEN") {
		t.Fatalf("说明里要点名环境变量键名：%s", missing.Detail)
	}
}

// TestDoctorChecksStorageWritable 存储可写性要真写一个文件再删掉。
func TestDoctorChecksStorageWritable(t *testing.T) {
	base := t.TempDir()
	storeDir := filepath.Join(base, "facts")
	if err := os.MkdirAll(storeDir, 0o755); err != nil {
		t.Fatalf("建目录失败: %v", err)
	}
	rep := Run(Options{
		ConfigPath: writeConfig(t, base),
		LookupEnv:  envLookup(nil),
	})
	c := findCheck(t, rep, "存储", "事实存储目录可写")
	if c.Status != StatusOK {
		t.Fatalf("存储目录可写应判 ok，实际 %s：%s", c.Status, c.Detail)
	}
	// 探针文件不该留下。
	entries, err := os.ReadDir(storeDir)
	if err != nil {
		t.Fatalf("读目录失败: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("体检留下了残留文件：%d 个", len(entries))
	}
}

// TestDoctorCounts 三种状态的条数要对得上。
func TestDoctorCounts(t *testing.T) {
	base := t.TempDir()
	rep := Run(Options{
		ConfigPath: writeConfig(t, base),
		LookupEnv:  envLookup(nil),
	})
	ok, warn, fail := rep.Counts()
	if ok+warn+fail != len(rep.Checks) {
		t.Fatalf("计数与体检项数对不上：%d+%d+%d vs %d", ok, warn, fail, len(rep.Checks))
	}
	if fail == 0 {
		t.Fatal("规则集目录缺失时应当有 fail 项")
	}
	if ok == 0 {
		t.Fatal("应当有 ok 项（监听地址、判定口径等）")
	}
}
