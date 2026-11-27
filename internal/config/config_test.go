package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// validYAML 一份合法的最小配置：三个入站地址 + 目录 + 存储 + 规则目录 + 导出目录。
const validYAML = `
server:
  addr: "127.0.0.1:8420"
ingest:
  device_gateway_base_url: "http://device-gateway.local:8080"
  asset_base_url: "http://asset.local:8080"
  itsm_base_url: "http://itsm.local:8080"
  usage_inbox_dir: "data/usage-inbox"
store:
  backend: "file"
  path: "data/facts"
rules:
  dir: "config/rules"
report:
  out_dir: "reports"
`

// writeTemp 写临时文件并返回路径。
func writeTemp(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("写临时文件失败: %v", err)
	}
	return p
}

// lookupMap 造一个查环境变量的函数。
func lookupMap(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

// complete 造一份必填项齐备的配置，供「只测某一个字段」的用例打底。
// 默认值刻意不含对端地址 —— 缺地址要报错，不能靠默认值蒙混过去。
func complete() Config {
	c := Default()
	c.Ingest.DeviceGatewayBaseURL = "http://device-gateway.local:8080"
	c.Ingest.AssetBaseURL = "http://asset.local:8080"
	c.Ingest.ITSMBaseURL = "http://itsm.local:8080"
	return c
}

// TestLoadMissingCredential 缺环境变量 → 结构化错误码，且不泄露真值。
func TestLoadMissingCredential(t *testing.T) {
	cfg := Default()
	secrets, err := cfg.LoadSecrets(lookupMap(map[string]string{
		DefaultDeviceGatewayTokenEnv: "dg-real-value",
		DefaultAssetTokenEnv:         "asset-real-value",
		// ITSM_TOKEN 与 HIS_TOKEN 故意不给
	}))
	if err == nil {
		t.Fatal("缺 ITSM_TOKEN 时应当报错")
	}
	var ce *Error
	if !errors.As(err, &ce) {
		t.Fatalf("错误类型不对，应为 *config.Error，实际 %T", err)
	}
	if ce.Code != CodeMissingCredential {
		t.Fatalf("错误码不对：期望 %s，实际 %s", CodeMissingCredential, ce.Code)
	}
	if ce.Field != "credentials.itsm_token_env" {
		t.Fatalf("错误字段不对：期望 credentials.itsm_token_env，实际 %s", ce.Field)
	}
	if !strings.Contains(ce.Message, DefaultITSMTokenEnv) {
		t.Fatalf("错误说明应指明缺哪个环境变量，实际：%s", ce.Message)
	}
	// 已取到的凭据不得因后续失败而回吐给调用方
	if secrets.AssetToken() != "" || secrets.DeviceGatewayToken() != "" {
		t.Fatal("出错时不应返回任何凭据真值")
	}
}

// TestLoadSecretsNeverLeaksValue 凭据真值不得出现在任何可打印形态里。
func TestLoadSecretsNeverLeaksValue(t *testing.T) {
	cfg := Default()
	secret := "super-secret-token-value"
	secrets, err := cfg.LoadSecrets(lookupMap(map[string]string{
		DefaultDeviceGatewayTokenEnv: secret,
		DefaultAssetTokenEnv:         secret,
		DefaultITSMTokenEnv:          secret,
		DefaultHISTokenEnv:           secret,
	}))
	if err != nil {
		t.Fatalf("凭据齐备时不应报错：%v", err)
	}
	if secrets.DeviceGatewayToken() != secret {
		t.Fatal("取凭据的访问器应返回真值给调用方使用")
	}
	if strings.Contains(secrets.String(), secret) {
		t.Fatalf("Secrets 的字符串形态泄露了真值：%s", secrets.String())
	}
	if !strings.Contains(secrets.String(), "已设置") {
		t.Fatalf("Secrets 的字符串形态应体现是否已设置：%s", secrets.String())
	}
}

// TestParseInvalidYAML YAML 非法 → 结构化错误码。
func TestParseInvalidYAML(t *testing.T) {
	_, err := Parse([]byte("server:\n  addr: [未闭合\n    bad: :\n"))
	if err == nil {
		t.Fatal("非法 YAML 应当报错")
	}
	var ce *Error
	if !errors.As(err, &ce) {
		t.Fatalf("错误类型不对，应为 *config.Error，实际 %T", err)
	}
	if ce.Code != CodeInvalidYAML {
		t.Fatalf("错误码不对：期望 %s，实际 %s", CodeInvalidYAML, ce.Code)
	}
}

// TestParseUnknownField 未知配置项 → 结构化错误码，不静默忽略。
func TestParseUnknownField(t *testing.T) {
	_, err := Parse([]byte(validYAML + "\nnot_a_real_section:\n  x: 1\n"))
	if err == nil {
		t.Fatal("未知配置项应当报错")
	}
	var ce *Error
	if !errors.As(err, &ce) {
		t.Fatalf("错误类型不对，应为 *config.Error，实际 %T", err)
	}
	if ce.Code != CodeUnknownField {
		t.Fatalf("错误码不对：期望 %s，实际 %s", CodeUnknownField, ce.Code)
	}
}

// TestValidatePathsNotFound 路径不存在 → 结构化错误码。
func TestValidatePathsNotFound(t *testing.T) {
	cfg := Default()
	cfg.Ingest.UsageInboxDir = filepath.Join(t.TempDir(), "no-such-inbox")
	cfg.Rules.Dir = "config/rules"
	err := cfg.ValidatePaths()
	if err == nil {
		t.Fatal("投递目录不存在时应当报错")
	}
	var ce *Error
	if !errors.As(err, &ce) {
		t.Fatalf("错误类型不对，应为 *config.Error，实际 %T", err)
	}
	if ce.Code != CodePathNotFound {
		t.Fatalf("错误码不对：期望 %s，实际 %s", CodePathNotFound, ce.Code)
	}
	if ce.Field != "ingest.usage_inbox_dir" {
		t.Fatalf("错误字段不对：期望 ingest.usage_inbox_dir，实际 %s", ce.Field)
	}
	if !strings.Contains(ce.Message, "不存在") {
		t.Fatalf("错误说明应写清是路径不存在，实际：%s", ce.Message)
	}
}

// TestEnsureDirsCreatesRuntimeDirs 运行期目录由服务自己建；规则目录不建。
func TestEnsureDirsCreatesRuntimeDirs(t *testing.T) {
	root := t.TempDir()
	cfg := Default()
	cfg.Ingest.UsageInboxDir = filepath.Join(root, "inbox")
	cfg.Store.Path = filepath.Join(root, "facts")
	cfg.Report.OutDir = filepath.Join(root, "reports")
	cfg.Rules.Dir = filepath.Join(root, "rules")

	if err := cfg.EnsureDirs(); err != nil {
		t.Fatalf("建运行期目录不应报错：%v", err)
	}
	for _, d := range []string{cfg.Ingest.UsageInboxDir, cfg.Store.Path, cfg.Report.OutDir} {
		if info, err := os.Stat(d); err != nil || !info.IsDir() {
			t.Fatalf("运行期目录 %s 未建出来", d)
		}
	}
	// 规则目录不该被悄悄建出来 —— 规则集缺失要报错，不能拿空规则集开跑
	if _, err := os.Stat(cfg.Rules.Dir); !os.IsNotExist(err) {
		t.Fatalf("规则目录不该由 EnsureDirs 建出：%s", cfg.Rules.Dir)
	}
	// 规则目录缺失 → ValidatePaths 报错
	err := cfg.ValidatePaths()
	if err == nil {
		t.Fatal("规则目录缺失时应当报错")
	}
	var ce *Error
	if !errors.As(err, &ce) || ce.Code != CodePathNotFound || ce.Field != "rules.dir" {
		t.Fatalf("错误码/字段不对：期望 %s[rules.dir]，实际 %v", CodePathNotFound, err)
	}
}

// TestValidatePathsOK 目录都在时不应报错；文件占位不算目录也要报错。
func TestValidatePathsOK(t *testing.T) {
	root := t.TempDir()
	inbox := filepath.Join(root, "inbox")
	rules := filepath.Join(root, "rules")
	facts := filepath.Join(root, "facts")
	reports := filepath.Join(root, "reports")
	for _, d := range []string{inbox, rules, facts, reports} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("建目录失败: %v", err)
		}
	}
	cfg := Default()
	cfg.Ingest.UsageInboxDir = inbox
	cfg.Rules.Dir = rules
	cfg.Store.Path = facts
	cfg.Report.OutDir = reports
	if err := cfg.ValidatePaths(); err != nil {
		t.Fatalf("目录齐备时不应报错：%v", err)
	}

	// 路径存在但是个文件 → 同样是路径问题
	f := filepath.Join(root, "not-a-dir")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatalf("写文件失败: %v", err)
	}
	cfg.Rules.Dir = f
	err := cfg.ValidatePaths()
	if err == nil {
		t.Fatal("路径是文件而非目录时应当报错")
	}
	var ce *Error
	if !errors.As(err, &ce) || ce.Code != CodePathNotFound {
		t.Fatalf("错误码不对：期望 %s，实际 %v", CodePathNotFound, err)
	}
}

// TestLoadFileNotFound 配置文件不存在 → 结构化错误码。
func TestLoadFileNotFound(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "absent.yaml"))
	if err == nil {
		t.Fatal("配置文件不存在时应当报错")
	}
	var ce *Error
	if !errors.As(err, &ce) || ce.Code != CodeFileNotFound {
		t.Fatalf("错误码不对：期望 %s，实际 %v", CodeFileNotFound, err)
	}
}

// TestLoadValid 正常路径：读文件 → 环境变量覆盖 → 校验。
func TestLoadValid(t *testing.T) {
	path := writeTemp(t, "config.yaml", validYAML)
	env := map[string]string{
		"DUR_SERVER_ADDR":            "127.0.0.1:9999",
		"DUR_EVALUATION_WINDOW_DAYS": "45",
		"DUR_EVALUATION_THRESHOLD":   "0.25",
		"DUR_EVALUATION_INTERVAL":    "5m",
		"DUR_RULES_VERSION":          "v2026-11-01",
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("合法配置不应报错：%v", err)
	}
	// Load 不带环境变量时走空 lookup，这里单独验证覆盖逻辑
	if err := cfg.ApplyEnvOverrides(lookupMap(env)); err != nil {
		t.Fatalf("环境变量覆盖不应报错：%v", err)
	}
	if cfg.Server.Addr != "127.0.0.1:9999" {
		t.Fatalf("监听地址未被覆盖：%s", cfg.Server.Addr)
	}
	if cfg.Evaluation.WindowDays != 45 {
		t.Fatalf("窗口天数未被覆盖：%d", cfg.Evaluation.WindowDays)
	}
	if cfg.Evaluation.Threshold != 0.25 {
		t.Fatalf("阈值未被覆盖：%v", cfg.Evaluation.Threshold)
	}
	if cfg.Evaluation.Interval != Duration(5*time.Minute) {
		t.Fatalf("评估周期未被覆盖：%s", cfg.Evaluation.Interval)
	}
	if cfg.Rules.Version != "v2026-11-01" {
		t.Fatalf("规则集版本未被覆盖：%s", cfg.Rules.Version)
	}
}

// TestEnvOverrideEmptyIsIgnored 空环境变量不覆盖配置值。
func TestEnvOverrideEmptyIsIgnored(t *testing.T) {
	cfg := Default()
	before := cfg.Server.Addr
	if err := cfg.ApplyEnvOverrides(lookupMap(map[string]string{"DUR_SERVER_ADDR": "  "})); err != nil {
		t.Fatalf("不应报错：%v", err)
	}
	if cfg.Server.Addr != before {
		t.Fatalf("空环境变量不应覆盖配置值：%s", cfg.Server.Addr)
	}
}

// TestEnvOverrideInvalidValue 环境变量取值非法 → 结构化错误码。
func TestEnvOverrideInvalidValue(t *testing.T) {
	cfg := Default()
	err := cfg.ApplyEnvOverrides(lookupMap(map[string]string{"DUR_EVALUATION_WINDOW_DAYS": "abc"}))
	if err == nil {
		t.Fatal("非法环境变量取值应当报错")
	}
	var ce *Error
	if !errors.As(err, &ce) || ce.Code != CodeInvalidValue {
		t.Fatalf("错误码不对：期望 %s，实际 %v", CodeInvalidValue, err)
	}
}

// TestValidateRequiredFields 必填项缺失 → 结构化错误码。
func TestValidateRequiredFields(t *testing.T) {
	cases := []struct {
		name  string
		mut   func(c *Config)
		field string
	}{
		{"缺设备采集地址", func(c *Config) { c.Ingest.DeviceGatewayBaseURL = "" }, "ingest.device_gateway_base_url"},
		{"缺资产台账地址", func(c *Config) { c.Ingest.AssetBaseURL = "" }, "ingest.asset_base_url"},
		{"缺工单地址", func(c *Config) { c.Ingest.ITSMBaseURL = "" }, "ingest.itsm_base_url"},
		{"缺存储路径", func(c *Config) { c.Store.Path = "" }, "store.path"},
		{"缺规则目录", func(c *Config) { c.Rules.Dir = "" }, "rules.dir"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := complete()
			tc.mut(&cfg)
			err := cfg.Validate()
			if err == nil {
				t.Fatal("必填项缺失时应当报错")
			}
			var ce *Error
			if !errors.As(err, &ce) || ce.Code != CodeMissingField {
				t.Fatalf("错误码不对：期望 %s，实际 %v", CodeMissingField, err)
			}
			if ce.Field != tc.field {
				t.Fatalf("错误字段不对：期望 %s，实际 %s", tc.field, ce.Field)
			}
		})
	}
}

// TestValidateValueRanges 取值越界 → 结构化错误码。
func TestValidateValueRanges(t *testing.T) {
	cases := []struct {
		name  string
		mut   func(c *Config)
		field string
	}{
		{"存储后端不认识", func(c *Config) { c.Store.Backend = "mysql" }, "store.backend"},
		{"窗口天数非正", func(c *Config) { c.Evaluation.WindowDays = 0 }, "evaluation.window_days"},
		{"有效天数超窗口", func(c *Config) { c.Evaluation.MinCoverageDays = 99 }, "evaluation.min_coverage_days"},
		{"阈值越界", func(c *Config) { c.Evaluation.Threshold = 1.5 }, "evaluation.threshold"},
		{"阈值非正", func(c *Config) { c.Evaluation.Threshold = 0 }, "evaluation.threshold"},
		{"持续天数为负", func(c *Config) { c.Evaluation.ForDays = -1 }, "evaluation.for_days"},
		{"证据上限非正", func(c *Config) { c.Evaluation.MaxEvidence = 0 }, "evaluation.max_evidence"},
		{"重投次数为负", func(c *Config) { c.Ingest.MaxRetries = -1 }, "ingest.max_retries"},
		{"分页条数非正", func(c *Config) { c.Ingest.PageSize = 0 }, "ingest.page_size"},
		{"基线分母口径不认识", func(c *Config) { c.Evaluation.BaselineDenominator = "avg_days" }, "evaluation.baseline_denominator"},
		{"基线对齐方式不认识", func(c *Config) { c.Evaluation.BaselineAlignment = "calendar" }, "evaluation.baseline_alignment"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := complete()
			tc.mut(&cfg)
			err := cfg.Validate()
			if err == nil {
				t.Fatal("取值越界时应当报错")
			}
			var ce *Error
			if !errors.As(err, &ce) || ce.Code != CodeInvalidValue {
				t.Fatalf("错误码不对：期望 %s，实际 %v", CodeInvalidValue, err)
			}
			if ce.Field != tc.field {
				t.Fatalf("错误字段不对：期望 %s，实际 %s", tc.field, ce.Field)
			}
		})
	}
}

// TestParseDurationYAML 时长字符串的 YAML 解析。
func TestParseDurationYAML(t *testing.T) {
	cfg, err := Parse([]byte(validYAML + "\n"))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if cfg.Server.ReadTimeout != Duration(15*time.Second) {
		t.Fatalf("读超时应取默认值 15s，实际 %s", cfg.Server.ReadTimeout)
	}
	_, err = Parse([]byte("server:\n  read_timeout: \"不是时长\"\n"))
	if err == nil {
		t.Fatal("非法时长应当报错")
	}
}

// TestCodeOf 非配置错误返回空串；配置错误返回错误码。
func TestCodeOf(t *testing.T) {
	if CodeOf(errors.New("普通错误")) != "" {
		t.Fatal("非配置错误应返回空错误码")
	}
	cfg := Default()
	cfg.Store.Path = ""
	err := cfg.Validate()
	if CodeOf(err) != string(CodeMissingField) {
		t.Fatalf("错误码不对：期望 %s，实际 %s", CodeMissingField, CodeOf(err))
	}
}

// TestBaselineCaliberDefaultsAndOverrides 基线的两个口径参数：缺省取内置
// 默认值，配置文件与环境变量都能改，改成不认识的值当场报错。
func TestBaselineCaliberDefaultsAndOverrides(t *testing.T) {
	cfg := Default()
	if cfg.Evaluation.BaselineDenominator != "valid_days" {
		t.Fatalf("基线分母口径默认值 = %q，应为 valid_days", cfg.Evaluation.BaselineDenominator)
	}
	if cfg.Evaluation.BaselineAlignment != "weekday" {
		t.Fatalf("基线对齐方式默认值 = %q，应为 weekday", cfg.Evaluation.BaselineAlignment)
	}

	// 配置文件里改口径。
	parsed, err := Parse([]byte(validYAML +
		"\nevaluation:\n  baseline_denominator: natural_days\n  baseline_alignment: adjacent\n"))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if parsed.Evaluation.BaselineDenominator != "natural_days" {
		t.Fatalf("分母口径 = %q，应为 natural_days", parsed.Evaluation.BaselineDenominator)
	}
	if parsed.Evaluation.BaselineAlignment != "adjacent" {
		t.Fatalf("对齐方式 = %q，应为 adjacent", parsed.Evaluation.BaselineAlignment)
	}

	// 环境变量覆盖。
	env := map[string]string{
		"DUR_EVALUATION_BASELINE_DENOMINATOR": "natural_days",
		"DUR_EVALUATION_BASELINE_ALIGNMENT":   "adjacent",
	}
	lookup := func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}
	if err := parsed.ApplyEnvOverrides(lookup); err != nil {
		t.Fatalf("环境变量覆盖失败: %v", err)
	}
	if parsed.Evaluation.BaselineDenominator != "natural_days" {
		t.Fatalf("环境变量覆盖后分母口径 = %q，应为 natural_days", parsed.Evaluation.BaselineDenominator)
	}
	if parsed.Evaluation.BaselineAlignment != "adjacent" {
		t.Fatalf("环境变量覆盖后对齐方式 = %q，应为 adjacent", parsed.Evaluation.BaselineAlignment)
	}
}
