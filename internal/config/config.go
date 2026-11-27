// Package config 装载运行参数与凭据位。
//
// 三条纪律：
//  1. 配置文件里只出现环境变量「键名」，不出现凭据真值 —— 见 config/config.example.yaml；
//  2. 凭据只在启动时从环境变量读一次，留在内存里，不落盘、不进日志；
//  3. 缺项与非法值一律返回带错误码的结构化错误，不 panic —— 服务起不来时
//     运维要一眼看出缺哪一项。
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config 运行期配置。凭据真值不在这个结构里 —— 见 Credentials。
type Config struct {
	// Server 服务监听参数。
	Server ServerConfig `yaml:"server"`
	// Ingest 三种入站形态的取数参数。
	Ingest IngestConfig `yaml:"ingest"`
	// Store 事实存储参数。
	Store StoreConfig `yaml:"store"`
	// Evaluation 规则评估参数（周期、窗口、阈值、基线）。
	Evaluation EvaluationConfig `yaml:"evaluation"`
	// Rules 规则集目录与版本。
	Rules RulesConfig `yaml:"rules"`
	// Report 导出产物目录。
	Report ReportConfig `yaml:"report"`
	// Dispatch 出站写回层的退避重投与待写回队列参数。
	Dispatch DispatchConfig `yaml:"dispatch"`
	// Credentials 凭据位：这里只放环境变量「键名」。
	Credentials Credentials `yaml:"credentials"`
}

// DispatchConfig 出站写回层的运行参数。
//
// 这一节管的是「上游抖了怎么办」：退避重投多少次、间隔怎么长、抖动种子
// 是多少、重投用尽后请求落到哪个队列里。种子写进配置是有意的 —— 退避
// 序列要可复现，种子就得是**设备科知道的那个值**，而不是进程启动时随
// 机取的。
type DispatchConfig struct {
	// RetryAttempts 退避重投的总尝试次数（含首次外呼）。
	RetryAttempts int `yaml:"retry_attempts"`
	// RetryBaseDelay 首次退避基数。
	RetryBaseDelay Duration `yaml:"retry_base_delay"`
	// RetryMaxDelay 单次退避上限。
	RetryMaxDelay Duration `yaml:"retry_max_delay"`
	// RetrySeed 抖动种子：同一颗种子必然给出同一条退避序列。
	RetrySeed int64 `yaml:"retry_seed"`
	// RetryJitterRatio 抖动比例（相对本次退避时长，0 ~ 1）。
	RetryJitterRatio float64 `yaml:"retry_jitter_ratio"`
	// PendingQueuePath 待写回队列文件路径（重投用尽后请求落在这里）。
	PendingQueuePath string `yaml:"pending_queue_path"`
	// PendingQueueCapacity 待写回队列容量上限（条）。满了报可重试错误。
	PendingQueueCapacity int `yaml:"pending_queue_capacity"`
}

// ServerConfig 服务监听参数。
type ServerConfig struct {
	// Addr 监听地址。默认只听 127.0.0.1，对外暴露由院内反向代理承担。
	Addr string `yaml:"addr"`
	// ReadTimeout 读超时。
	ReadTimeout Duration `yaml:"read_timeout"`
	// WriteTimeout 写超时。
	WriteTimeout Duration `yaml:"write_timeout"`
}

// IngestConfig 三种入站形态的取数参数。
type IngestConfig struct {
	// DeviceGatewayBaseURL 设备采集接口基址。
	DeviceGatewayBaseURL string `yaml:"device_gateway_base_url"`
	// AssetBaseURL 资产台账接口基址（权威实体源）。
	AssetBaseURL string `yaml:"asset_base_url"`
	// ITSMBaseURL 工单接口基址（出站写回）。
	ITSMBaseURL string `yaml:"itsm_base_url"`
	// HISBaseURL HIS 检查台次聚合计数接口基址（只读）。
	HISBaseURL string `yaml:"his_base_url"`
	// HISDSN HIS 只读 SQL 视图连接串（视图不可用时的首选取法）。
	HISDSN string `yaml:"his_dsn"`
	// HISView HIS 只读视图名。
	HISView string `yaml:"his_view"`
	// HISSQLDriver 只读视图取法使用的 database/sql 驱动名。
	//
	// 驱动由部署方注册（注册驱动属于部署动作：Oracle 驱动往往带 cgo
	// 与客户端库依赖，不适合打进产品的单一二进制）。这里只声明驱动名，
	// 驱动没注册时这一路取数报「驱动未注册」并按规则回退到 HTTP 取法。
	HISSQLDriver string `yaml:"his_sql_driver"`
	// UsageInboxDir 厂商文件投递目录。
	UsageInboxDir string `yaml:"usage_inbox_dir"`
	// RequestTimeout 上游取数超时。
	RequestTimeout Duration `yaml:"request_timeout"`
	// MaxRetries 可重试错误的最大重投次数。
	MaxRetries int `yaml:"max_retries"`
	// PageSize 上游分页拉取的每页条数。
	PageSize int `yaml:"page_size"`
}

// StoreConfig 事实存储参数。
type StoreConfig struct {
	// Backend 存储后端：sqlite | file（file 为纯标准库降级后端）。
	Backend string `yaml:"backend"`
	// Path 存储路径。
	Path string `yaml:"path"`
	// RetentionDays 分片保留期（天）。
	RetentionDays int `yaml:"retention_days"`
	// ShardDays 分片粒度（天）。
	ShardDays int `yaml:"shard_days"`
	// MinKeepShards 保底保留的最新分片数；<=0 用 2。
	//
	// 基线要跟上一期比，全清了就没得算了 —— 所以最新两片一律留着。
	MinKeepShards int `yaml:"min_keep_shards"`
}

// EvaluationConfig 规则评估参数。
type EvaluationConfig struct {
	// Interval 持续评估周期。
	Interval Duration `yaml:"interval"`
	// WindowDays 近期窗口天数（基线窗口等长）。
	WindowDays int `yaml:"window_days"`
	// MinCoverageDays 近期窗口最少有效天数，不足判为数据不全。
	MinCoverageDays int `yaml:"min_coverage_days"`
	// Threshold 闲置阈值比例：近期日均 < 基线 × 阈值。
	Threshold float64 `yaml:"threshold"`
	// ForDays 持续天数下限：命中须连续满足才进 firing。
	ForDays int `yaml:"for_days"`
	// KeepFiringFor 命中消失后的保留期。
	KeepFiringFor Duration `yaml:"keep_firing_for"`
	// BaselineAlgorithm 基线算法名（self_prev_window | peer_window | rolling_median）。
	// 缺省不启用闲置规则 —— 不替设备科选口径。
	BaselineAlgorithm string `yaml:"baseline_algorithm"`
	// BaselineDenominator 基线日均的分母口径。
	//
	// valid_days：缺采样的日子不进分母（采集缺口不当成零使用）。
	// natural_days：缺采样的日子按 0 计入分母（采集越差基线越低）。
	//
	// 由设备科书面选定后写入；两种口径的差别见 docs/architecture.md §15.3。
	BaselineDenominator string `yaml:"baseline_denominator"`
	// BaselineAlignment 基线窗口的对齐方式。
	//
	// weekday：与近期窗口逐日同星期几（工作日跟工作日比）。
	// adjacent：紧邻的上一段等长窗口（与规则引擎 baseline_self 同口径）。
	//
	// 两种口径在同一批数据上可能给出**相反的结论**，见 docs/architecture.md §15.7。
	BaselineAlignment string `yaml:"baseline_alignment"`
	// ObservationDays 新装设备观察期天数，未满不判闲置。
	ObservationDays int `yaml:"observation_days"`
	// MaxEvidence 每条判定最多列出的证据行数。
	MaxEvidence int `yaml:"max_evidence"`
}

// RulesConfig 规则集参数。
type RulesConfig struct {
	// Dir 规则集目录。
	Dir string `yaml:"dir"`
	// Version 当前规则集版本号。
	Version string `yaml:"version"`
}

// ReportConfig 导出产物参数。
type ReportConfig struct {
	// OutDir 导出目录。
	OutDir string `yaml:"out_dir"`
}

// Credentials 凭据位：只记录环境变量键名，真值不落配置。
type Credentials struct {
	// DeviceGatewayTokenEnv 设备采集接口令牌的环境变量名。
	DeviceGatewayTokenEnv string `yaml:"device_gateway_token_env"`
	// AssetTokenEnv 资产台账令牌的环境变量名。
	AssetTokenEnv string `yaml:"asset_token_env"`
	// ITSMTokenEnv 工单接口令牌的环境变量名。
	ITSMTokenEnv string `yaml:"itsm_token_env"`
	// HISTokenEnv HIS 访问令牌的环境变量名。
	HISTokenEnv string `yaml:"his_token_env"`
}

// 凭据环境变量的默认键名。配置文件可改键名，但真值永远只来自环境变量。
const (
	DefaultDeviceGatewayTokenEnv = "DEVICE_GATEWAY_TOKEN"
	DefaultAssetTokenEnv         = "ASSET_TOKEN"
	DefaultITSMTokenEnv          = "ITSM_TOKEN"
	DefaultHISTokenEnv           = "HIS_TOKEN"
)

// Default 返回带默认值的配置。
func Default() Config {
	return Config{
		Server: ServerConfig{
			Addr:         "127.0.0.1:8420",
			ReadTimeout:  Duration(15 * time.Second),
			WriteTimeout: Duration(30 * time.Second),
		},
		Ingest: IngestConfig{
			UsageInboxDir:  "data/usage-inbox",
			RequestTimeout: Duration(10 * time.Second),
			MaxRetries:     3,
			PageSize:       200,
			HISSQLDriver:   "oracle",
		},
		Store: StoreConfig{
			// SQLite 为主：纯 Go 驱动，无 cgo，内网装得上。
			// file 是纯标准库降级后端，内网无外网装不上驱动时用。
			Backend:       "sqlite",
			Path:          "data/facts",
			RetentionDays: 180,
			ShardDays:     1,
			MinKeepShards: 2,
		},
		Evaluation: EvaluationConfig{
			Interval:            Duration(10 * time.Minute),
			WindowDays:          30,
			MinCoverageDays:     25,
			Threshold:           0.3,
			ForDays:             7,
			KeepFiringFor:       Duration(2 * time.Hour),
			BaselineAlgorithm:   "",
			BaselineDenominator: "valid_days",
			BaselineAlignment:   "weekday",
			ObservationDays:     60,
			MaxEvidence:         8,
		},
		Rules: RulesConfig{
			Dir:     "config/rules",
			Version: "",
		},
		Report: ReportConfig{
			OutDir: "reports",
		},
		Dispatch: DispatchConfig{
			RetryAttempts:        3,
			RetryBaseDelay:       Duration(200 * time.Millisecond),
			RetryMaxDelay:        Duration(2 * time.Second),
			RetrySeed:            20261126,
			RetryJitterRatio:     0.2,
			PendingQueuePath:     "data/dispatch/pending.json",
			PendingQueueCapacity: 500,
		},
		Credentials: Credentials{
			DeviceGatewayTokenEnv: DefaultDeviceGatewayTokenEnv,
			AssetTokenEnv:         DefaultAssetTokenEnv,
			ITSMTokenEnv:          DefaultITSMTokenEnv,
			HISTokenEnv:           DefaultHISTokenEnv,
		},
	}
}

// Load 读取 YAML 配置文件，应用环境变量覆盖，校验后返回配置。
//
// 顺序刻意如此：先读文件 → 再覆盖 → 再校验 → 最后才取凭据。
// 凭据放在最后取，是为了让「配置写错了」这种可当场修好的问题先报出来，
// 而不是让运维对着「凭据缺失」去翻文件。
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, &Error{
				Code:    CodeFileNotFound,
				Field:   "config",
				Message: fmt.Sprintf("找不到配置文件 %s", path),
				Err:     err,
			}
		}
		return nil, &Error{
			Code:    CodeFileNotFound,
			Field:   "config",
			Message: fmt.Sprintf("读配置文件 %s 失败: %v", path, err),
			Err:     err,
		}
	}
	cfg, err := Parse(raw)
	if err != nil {
		return nil, err
	}
	if err := cfg.ApplyEnvOverrides(os.LookupEnv); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Parse 解析 YAML 文本为配置（不读文件、不做环境变量覆盖）。
//
// 未知字段直接判错：配置项名拼错时静默忽略最容易被忽略过去，
// 到线上才发现某个参数没生效。
func Parse(raw []byte) (*Config, error) {
	cfg := Default()
	dec := yaml.NewDecoder(strings.NewReader(string(raw)))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		if strings.Contains(err.Error(), "field ") && strings.Contains(err.Error(), "not found") {
			return nil, &Error{
				Code:    CodeUnknownField,
				Field:   "config",
				Message: fmt.Sprintf("配置里有不认识的字段: %v", err),
				Err:     err,
			}
		}
		return nil, &Error{
			Code:    CodeInvalidYAML,
			Field:   "config",
			Message: fmt.Sprintf("配置文件不是合法 YAML: %v", err),
			Err:     err,
		}
	}
	return &cfg, nil
}

// envOverride 一条环境变量覆盖规则：环境变量名 → 配置字段写入函数。
type envOverride struct {
	env   string
	desc  string
	apply func(c *Config, raw string) error
}

// envOverrides 环境变量覆盖表。
//
// 院内部署常见做法是「配置文件给默认值，环境变量按机器覆盖」，
// 这样同一份配置文件能跑在多台机器上而不用各自改文件。
var envOverrides = []envOverride{
	{"DUR_SERVER_ADDR", "服务监听地址", func(c *Config, v string) error {
		c.Server.Addr = v
		return nil
	}},
	{"DUR_INGEST_DEVICE_GATEWAY_BASE_URL", "设备采集接口基址", func(c *Config, v string) error {
		c.Ingest.DeviceGatewayBaseURL = v
		return nil
	}},
	{"DUR_INGEST_ASSET_BASE_URL", "资产台账接口基址", func(c *Config, v string) error {
		c.Ingest.AssetBaseURL = v
		return nil
	}},
	{"DUR_INGEST_ITSM_BASE_URL", "工单接口基址", func(c *Config, v string) error {
		c.Ingest.ITSMBaseURL = v
		return nil
	}},
	{"DUR_INGEST_HIS_BASE_URL", "HIS 聚合计数接口基址", func(c *Config, v string) error {
		c.Ingest.HISBaseURL = v
		return nil
	}},
	{"DUR_INGEST_USAGE_INBOX_DIR", "厂商文件投递目录", func(c *Config, v string) error {
		c.Ingest.UsageInboxDir = v
		return nil
	}},
	{"DUR_INGEST_HIS_SQL_DRIVER", "HIS 只读视图取法的数据库驱动名", func(c *Config, v string) error {
		c.Ingest.HISSQLDriver = v
		return nil
	}},
	{"DUR_INGEST_REQUEST_TIMEOUT", "上游取数超时", func(c *Config, v string) error {
		d, err := ParseDuration(v)
		if err != nil {
			return err
		}
		c.Ingest.RequestTimeout = d
		return nil
	}},
	{"DUR_STORE_BACKEND", "存储后端", func(c *Config, v string) error {
		c.Store.Backend = v
		return nil
	}},
	{"DUR_STORE_PATH", "存储路径", func(c *Config, v string) error {
		c.Store.Path = v
		return nil
	}},
	{"DUR_STORE_RETENTION_DAYS", "分片保留期天数", func(c *Config, v string) error {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return fmt.Errorf("DUR_STORE_RETENTION_DAYS 不是整数: %q", v)
		}
		c.Store.RetentionDays = n
		return nil
	}},
	{"DUR_STORE_MIN_KEEP_SHARDS", "保底保留的分片数", func(c *Config, v string) error {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return fmt.Errorf("DUR_STORE_MIN_KEEP_SHARDS 不是整数: %q", v)
		}
		c.Store.MinKeepShards = n
		return nil
	}},
	{"DUR_EVALUATION_INTERVAL", "评估周期", func(c *Config, v string) error {
		d, err := ParseDuration(v)
		if err != nil {
			return err
		}
		c.Evaluation.Interval = d
		return nil
	}},
	{"DUR_EVALUATION_WINDOW_DAYS", "近期窗口天数", func(c *Config, v string) error {
		n, err := parseInt(v)
		if err != nil {
			return err
		}
		c.Evaluation.WindowDays = n
		return nil
	}},
	{"DUR_EVALUATION_THRESHOLD", "闲置阈值比例", func(c *Config, v string) error {
		f, err := parseFloat(v)
		if err != nil {
			return err
		}
		c.Evaluation.Threshold = f
		return nil
	}},
	{"DUR_EVALUATION_FOR_DAYS", "持续天数下限", func(c *Config, v string) error {
		n, err := parseInt(v)
		if err != nil {
			return err
		}
		c.Evaluation.ForDays = n
		return nil
	}},
	{"DUR_EVALUATION_BASELINE_ALGORITHM", "基线算法", func(c *Config, v string) error {
		c.Evaluation.BaselineAlgorithm = v
		return nil
	}},
	{"DUR_EVALUATION_BASELINE_DENOMINATOR", "基线分母口径", func(c *Config, v string) error {
		c.Evaluation.BaselineDenominator = v
		return nil
	}},
	{"DUR_EVALUATION_BASELINE_ALIGNMENT", "基线对齐方式", func(c *Config, v string) error {
		c.Evaluation.BaselineAlignment = v
		return nil
	}},
	{"DUR_RULES_DIR", "规则集目录", func(c *Config, v string) error {
		c.Rules.Dir = v
		return nil
	}},
	{"DUR_RULES_VERSION", "规则集版本号", func(c *Config, v string) error {
		c.Rules.Version = v
		return nil
	}},
	{"DUR_REPORT_OUT_DIR", "导出目录", func(c *Config, v string) error {
		c.Report.OutDir = v
		return nil
	}},
	{"DUR_DISPATCH_RETRY_ATTEMPTS", "退避重投的总尝试次数", func(c *Config, v string) error {
		n, err := parseInt(v)
		if err != nil {
			return err
		}
		c.Dispatch.RetryAttempts = n
		return nil
	}},
	{"DUR_DISPATCH_RETRY_BASE_DELAY", "退避重投的首次退避基数", func(c *Config, v string) error {
		d, err := ParseDuration(v)
		if err != nil {
			return err
		}
		c.Dispatch.RetryBaseDelay = d
		return nil
	}},
	{"DUR_DISPATCH_RETRY_MAX_DELAY", "退避重投的单次退避上限", func(c *Config, v string) error {
		d, err := ParseDuration(v)
		if err != nil {
			return err
		}
		c.Dispatch.RetryMaxDelay = d
		return nil
	}},
	{"DUR_DISPATCH_RETRY_SEED", "退避重投的抖动种子", func(c *Config, v string) error {
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return fmt.Errorf("无法解析整数 %q", v)
		}
		c.Dispatch.RetrySeed = n
		return nil
	}},
	{"DUR_DISPATCH_RETRY_JITTER_RATIO", "退避重投的抖动比例", func(c *Config, v string) error {
		f, err := parseFloat(v)
		if err != nil {
			return err
		}
		c.Dispatch.RetryJitterRatio = f
		return nil
	}},
	{"DUR_DISPATCH_PENDING_QUEUE_PATH", "待写回队列文件路径", func(c *Config, v string) error {
		c.Dispatch.PendingQueuePath = v
		return nil
	}},
	{"DUR_DISPATCH_PENDING_QUEUE_CAPACITY", "待写回队列容量上限（条）", func(c *Config, v string) error {
		n, err := parseInt(v)
		if err != nil {
			return err
		}
		c.Dispatch.PendingQueueCapacity = n
		return nil
	}},
}

// ApplyEnvOverrides 用环境变量覆盖配置值。
//
// 只覆盖「非空」的环境变量：空串视为未设置，否则运维在 shell 里
// `export DUR_EVALUATION_THRESHOLD=` 这种失误会把配置清零。
func (c *Config) ApplyEnvOverrides(lookup func(string) (string, bool)) error {
	for _, ov := range envOverrides {
		raw, ok := lookup(ov.env)
		if !ok || strings.TrimSpace(raw) == "" {
			continue
		}
		if err := ov.apply(c, strings.TrimSpace(raw)); err != nil {
			return &Error{
				Code:    CodeInvalidValue,
				Field:   ov.env,
				Message: fmt.Sprintf("环境变量 %s（%s）取值非法: %v", ov.env, ov.desc, err),
				Err:     err,
			}
		}
	}
	return nil
}

// 必填项：缺了就起不来。
var requiredFields = []struct {
	path string
	get  func(c *Config) string
}{
	{"server.addr", func(c *Config) string { return c.Server.Addr }},
	{"ingest.device_gateway_base_url", func(c *Config) string { return c.Ingest.DeviceGatewayBaseURL }},
	{"ingest.asset_base_url", func(c *Config) string { return c.Ingest.AssetBaseURL }},
	{"ingest.itsm_base_url", func(c *Config) string { return c.Ingest.ITSMBaseURL }},
	{"ingest.usage_inbox_dir", func(c *Config) string { return c.Ingest.UsageInboxDir }},
	{"store.backend", func(c *Config) string { return c.Store.Backend }},
	{"store.path", func(c *Config) string { return c.Store.Path }},
	{"rules.dir", func(c *Config) string { return c.Rules.Dir }},
	{"report.out_dir", func(c *Config) string { return c.Report.OutDir }},
}

// Validate 校验配置：必填项齐不齐、取值在不在合法区间。
func (c *Config) Validate() error {
	for _, f := range requiredFields {
		if strings.TrimSpace(f.get(c)) == "" {
			return &Error{
				Code:    CodeMissingField,
				Field:   f.path,
				Message: fmt.Sprintf("必填配置项 %s 缺失", f.path),
			}
		}
	}
	switch c.Store.Backend {
	case "sqlite", "file":
	default:
		return &Error{
			Code:    CodeInvalidValue,
			Field:   "store.backend",
			Message: fmt.Sprintf("存储后端只能是 sqlite 或 file，当前为 %q", c.Store.Backend),
		}
	}
	if c.Evaluation.WindowDays <= 0 {
		return &Error{
			Code:    CodeInvalidValue,
			Field:   "evaluation.window_days",
			Message: "近期窗口天数必须为正数",
		}
	}
	if c.Evaluation.MinCoverageDays <= 0 || c.Evaluation.MinCoverageDays > c.Evaluation.WindowDays {
		return &Error{
			Code:  CodeInvalidValue,
			Field: "evaluation.min_coverage_days",
			Message: fmt.Sprintf("最少有效天数须在 1..%d 之间，当前为 %d",
				c.Evaluation.WindowDays, c.Evaluation.MinCoverageDays),
		}
	}
	if c.Evaluation.Threshold <= 0 || c.Evaluation.Threshold > 1 {
		return &Error{
			Code:    CodeInvalidValue,
			Field:   "evaluation.threshold",
			Message: fmt.Sprintf("闲置阈值须在 (0,1] 之间，当前为 %v", c.Evaluation.Threshold),
		}
	}
	if c.Evaluation.ForDays < 0 {
		return &Error{
			Code:    CodeInvalidValue,
			Field:   "evaluation.for_days",
			Message: "持续天数下限不能为负数",
		}
	}
	if c.Evaluation.MaxEvidence <= 0 {
		return &Error{
			Code:    CodeInvalidValue,
			Field:   "evaluation.max_evidence",
			Message: "证据行上限必须为正数",
		}
	}
	switch c.Evaluation.BaselineDenominator {
	case "valid_days", "natural_days":
	default:
		return &Error{
			Code:    CodeInvalidValue,
			Field:   "evaluation.baseline_denominator",
			Message: fmt.Sprintf("基线分母口径只能是 valid_days 或 natural_days，当前为 %q", c.Evaluation.BaselineDenominator),
		}
	}
	switch c.Evaluation.BaselineAlignment {
	case "weekday", "adjacent":
	default:
		return &Error{
			Code:    CodeInvalidValue,
			Field:   "evaluation.baseline_alignment",
			Message: fmt.Sprintf("基线对齐方式只能是 weekday 或 adjacent，当前为 %q", c.Evaluation.BaselineAlignment),
		}
	}
	if c.Ingest.MaxRetries < 0 {
		return &Error{
			Code:    CodeInvalidValue,
			Field:   "ingest.max_retries",
			Message: "重投次数不能为负数",
		}
	}
	// 退避重投：次数、基数、上限、抖动比例。写坏了会让重投时刻表失真 ——
	// 而那张表是要交出去当复现依据的。
	if c.Dispatch.RetryAttempts <= 0 {
		return &Error{
			Code:    CodeInvalidValue,
			Field:   "dispatch.retry_attempts",
			Message: "退避重投的总尝试次数必须为正数",
		}
	}
	if c.Dispatch.RetryBaseDelay <= 0 {
		return &Error{
			Code:    CodeInvalidValue,
			Field:   "dispatch.retry_base_delay",
			Message: "退避基数必须为正数",
		}
	}
	if c.Dispatch.RetryMaxDelay < c.Dispatch.RetryBaseDelay {
		return &Error{
			Code:  CodeInvalidValue,
			Field: "dispatch.retry_max_delay",
			Message: fmt.Sprintf("退避上限 %s 不能小于退避基数 %s",
				time.Duration(c.Dispatch.RetryMaxDelay), time.Duration(c.Dispatch.RetryBaseDelay)),
		}
	}
	if c.Dispatch.RetryJitterRatio < 0 || c.Dispatch.RetryJitterRatio > 1 {
		return &Error{
			Code:    CodeInvalidValue,
			Field:   "dispatch.retry_jitter_ratio",
			Message: fmt.Sprintf("抖动比例须在 0..1 之间，当前为 %v", c.Dispatch.RetryJitterRatio),
		}
	}
	if c.Dispatch.PendingQueueCapacity <= 0 {
		return &Error{
			Code:    CodeInvalidValue,
			Field:   "dispatch.pending_queue_capacity",
			Message: "待写回队列容量必须为正数",
		}
	}
	if c.Ingest.PageSize <= 0 {
		return &Error{
			Code:    CodeInvalidValue,
			Field:   "ingest.page_size",
			Message: "分页条数必须为正数",
		}
	}
	if c.Ingest.HISSQLDriver != "" && !sqlDriverPattern.MatchString(c.Ingest.HISSQLDriver) {
		return &Error{
			Code:    CodeInvalidValue,
			Field:   "ingest.his_sql_driver",
			Message: fmt.Sprintf("数据库驱动名 %q 不合法（只允许字母开头的字母数字与下划线）", c.Ingest.HISSQLDriver),
		}
	}
	return nil
}

// sqlDriverPattern 合法的 database/sql 驱动名。
var sqlDriverPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

// ValidatePaths 校验配置里声明的目录是否存在。
//
// 单独一个入口：部署目录由运维在启动前建好，路径不存在时要在启动阶段
// 就报出来，而不是等到第一次取数才发现接不上。
//
// 运行期目录（投递目录、存储目录、导出目录）由 EnsureDirs 先建出来；
// 规则目录不在其中 —— 规则集是随产品发布的，缺了就是部署不完整，
// 属于要当场报错的部署事故。
func (c *Config) ValidatePaths() error {
	for _, d := range []struct {
		path string
		dir  string
	}{
		{"ingest.usage_inbox_dir", c.Ingest.UsageInboxDir},
		{"rules.dir", c.Rules.Dir},
		{"store.path", c.Store.Path},
		{"report.out_dir", c.Report.OutDir},
	} {
		if strings.TrimSpace(d.dir) == "" {
			continue
		}
		info, err := os.Stat(d.dir)
		if err != nil {
			if os.IsNotExist(err) {
				return &Error{
					Code:    CodePathNotFound,
					Field:   d.path,
					Message: fmt.Sprintf("路径 %s 不存在：%s", d.path, d.dir),
					Err:     err,
				}
			}
			return &Error{
				Code:    CodePathNotFound,
				Field:   d.path,
				Message: fmt.Sprintf("读路径 %s 失败: %v", d.path, err),
				Err:     err,
			}
		}
		if !info.IsDir() {
			return &Error{
				Code:    CodePathNotFound,
				Field:   d.path,
				Message: fmt.Sprintf("路径 %s 不是目录：%s", d.path, d.dir),
			}
		}
	}
	return nil
}

// EnsureDirs 建出运行期目录：厂商投递目录、事实存储目录、导出目录。
//
// 这三个目录是服务运行时自己用的，装好就能跑，不该让运维先手工建。
// 规则目录不在其中 —— 规则集缺失要报错，不该被悄悄建成一个空目录
// 然后让服务拿着空规则集跑起来。
func (c *Config) EnsureDirs() error {
	for _, d := range []struct {
		path string
		dir  string
	}{
		{"ingest.usage_inbox_dir", c.Ingest.UsageInboxDir},
		{"store.path", c.Store.Path},
		{"report.out_dir", c.Report.OutDir},
	} {
		if strings.TrimSpace(d.dir) == "" {
			continue
		}
		if err := os.MkdirAll(d.dir, 0o755); err != nil {
			return &Error{
				Code:    CodePathNotFound,
				Field:   d.path,
				Message: fmt.Sprintf("建目录 %s（%s）失败: %v", d.path, d.dir, err),
				Err:     err,
			}
		}
	}
	return nil
}

// Secrets 凭据真值。只在启动时从环境变量读一次，留在内存里。
//
// 不实现 Stringer / Marshaler 的真值输出：任何把 Secrets 打进日志的写法
// 都会在这里被截断成「已设置 / 未设置」。
type Secrets struct {
	deviceGatewayToken string
	assetToken         string
	itsmToken          string
	hisToken           string
}

// DeviceGatewayToken 返回设备采集接口令牌。
func (s Secrets) DeviceGatewayToken() string { return s.deviceGatewayToken }

// AssetToken 返回资产台账令牌。
func (s Secrets) AssetToken() string { return s.assetToken }

// ITSMToken 返回工单接口令牌。
func (s Secrets) ITSMToken() string { return s.itsmToken }

// HISToken 返回 HIS 访问令牌。
func (s Secrets) HISToken() string { return s.hisToken }

// String 只暴露「是否已设置」，不暴露真值。
func (s Secrets) String() string {
	return fmt.Sprintf("Secrets{device_gateway=%s asset=%s itsm=%s his=%s}",
		mask(s.deviceGatewayToken), mask(s.assetToken), mask(s.itsmToken), mask(s.hisToken))
}

// mask 凭据真值 → 「已设置」/「未设置」。
func mask(v string) string {
	if v == "" {
		return "未设置"
	}
	return "已设置"
}

// CredentialStore 按需取凭据：每个环境变量只在第一次取用时读一次，之后走缓存。
//
// 分开「取某个对端的令牌」与「一次要齐四个令牌」是刻意的 ——
// 派工单要 ITSM 令牌、读台账要资产台账令牌，两者的缺失原因不同，
// 报错要指到具体那一个键，而不是笼统地说「凭据没配」。
type CredentialStore struct {
	lookup func(string) (string, bool)
	cache  map[string]string
}

// NewCredentialStore 建一个凭据读取器。
func NewCredentialStore(lookup func(string) (string, bool)) *CredentialStore {
	return &CredentialStore{lookup: lookup, cache: map[string]string{}}
}

// Get 取指定环境变量的凭据真值；缺失时给结构化错误码。
func (s *CredentialStore) Get(envName string) (string, error) {
	env := strings.TrimSpace(envName)
	if env == "" {
		return "", &Error{
			Code:    CodeMissingCredential,
			Field:   "credentials",
			Message: "凭据环境变量键名未配置",
		}
	}
	if v, ok := s.cache[env]; ok {
		if v == "" {
			return "", &Error{
				Code:    CodeMissingCredential,
				Field:   env,
				Message: fmt.Sprintf("环境变量 %s 未设置或为空", env),
			}
		}
		return v, nil
	}
	v, ok := s.lookup(env)
	if !ok || strings.TrimSpace(v) == "" {
		s.cache[env] = ""
		return "", &Error{
			Code:    CodeMissingCredential,
			Field:   env,
			Message: fmt.Sprintf("环境变量 %s 未设置或为空", env),
		}
	}
	s.cache[env] = v
	return v, nil
}

// Present 报告某个凭据位是否已设置（不暴露真值）。
func (s *CredentialStore) Present(envName string) bool {
	_, err := s.Get(envName)
	return err == nil
}

// CredentialStore 按配置里的键名建凭据读取器。
func (c *Config) CredentialStore(lookup func(string) (string, bool)) *CredentialStore {
	return NewCredentialStore(lookup)
}

// LoadSecrets 按配置里的环境变量键名一次取齐四个凭据真值。
//
// 四个里缺任一个都报错：凭据位全缺时多半是部署没注入环境变量，
// 早报比等到第一次外呼失败再报好。
func (c *Config) LoadSecrets(lookup func(string) (string, bool)) (Secrets, error) {
	store := c.CredentialStore(lookup)
	secrets := Secrets{}
	need := []struct {
		field string
		env   string
		dst   *string
	}{
		{"credentials.device_gateway_token_env", c.Credentials.DeviceGatewayTokenEnv, &secrets.deviceGatewayToken},
		{"credentials.asset_token_env", c.Credentials.AssetTokenEnv, &secrets.assetToken},
		{"credentials.itsm_token_env", c.Credentials.ITSMTokenEnv, &secrets.itsmToken},
		{"credentials.his_token_env", c.Credentials.HISTokenEnv, &secrets.hisToken},
	}
	for _, n := range need {
		v, err := store.Get(n.env)
		if err != nil {
			ce := &Error{Code: CodeMissingCredential, Field: n.field, Message: err.Error()}
			var inner *Error
			if errors.As(err, &inner) {
				ce.Message = inner.Message
				ce.Err = inner
			}
			return Secrets{}, ce
		}
		*n.dst = v
	}
	return secrets, nil
}

// Duration 可解析的时长（YAML 里写 "30s"）。
type Duration time.Duration

// UnmarshalYAML 解析时长字符串。
func (d *Duration) UnmarshalYAML(unmarshal func(interface{}) error) error {
	var s string
	if err := unmarshal(&s); err != nil {
		return fmt.Errorf("时长须写成字符串（如 \"30s\"）")
	}
	parsed, err := ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(parsed)
	return nil
}

// MarshalYAML 序列化回时长字符串。
func (d Duration) MarshalYAML() (interface{}, error) {
	return time.Duration(d).String(), nil
}

// String 渲染成 Go 时长串。
func (d Duration) String() string { return time.Duration(d).String() }

// ParseDuration 解析时长字符串。
func ParseDuration(s string) (Duration, error) {
	t, err := time.ParseDuration(strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("无法解析时长 %q", s)
	}
	return Duration(t), nil
}

// parseInt 解析整数。整串必须是数字，"12abc" 不接受。
func parseInt(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("无法解析整数 %q", s)
	}
	return n, nil
}

// parseFloat 解析浮点数。整串必须是数字，"0.3x" 不接受。
func parseFloat(s string) (float64, error) {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0, fmt.Errorf("无法解析数值 %q", s)
	}
	return f, nil
}

// AbsPath 把配置里的相对路径按工作目录展开为绝对路径。
func (c *Config) AbsPath(p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return abs
}
