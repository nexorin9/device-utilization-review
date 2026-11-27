// Package his 是 HIS 检查台次的接入 adapter —— 取数形态清单里**唯一带两种
// 实现**的形态。
//
// 两种取法：
//
//  1. 只读 SQL 视图（HIS 侧 Oracle 只读账号 + 视图）—— 首选取法；
//  2. 等价 HTTP 聚合计数接口 —— 视图不可用时的回退取法。
//
// 两种取法必须产出**逐字段相等**的 FactRow：同一台设备的检查台次，无论从
// 视图取还是从接口取，进到事实表里必须长得一样。否则换一条取数路径就会
// 换出一批结论，设备科查「为什么这台昨天说闲置今天说没闲置」时，
// 没人说得清是哪条路径的问题。
//
// 语义对应源产品接入主路径里「一次挂多个摄入协议、按路径前缀分发请求」的
// 改写：这里是同一进程里两种取法共用一条归一主线；视图不可用时按
// 「回退但留痕」的语义降级 —— 回退原因与影响范围都要写进错误信息，
// 绝不静默换源。
//
// 一条硬边界：检查台次计数为 NULL 时**不许当 0**。0 意味着「这台设备当天
// 一台检查都没做」，而 NULL 意味着「HIS 那边没有这个数」。前者会被判成闲置，
// 后者只是数据不全 —— 错判代价远大于漏判。
package his

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/ingest/httpclient"
	"device-utilization-review/internal/normalize"
)

const (
	// SourceName 来源标识，写进事实行与审计链。
	//
	// 两种取法共用同一个来源标识：同一台设备的检查台次事实，换一条取数
	// 路径不应该换掉它的来源标签 —— 那会让「这条数据从哪来」的追溯断链。
	SourceName = "his"

	// SQLStage 只读视图取法的阶段名（进错误信息）。
	SQLStage = "his_sql_view"
	// HTTPStage HTTP 聚合计数取法的阶段名（进错误信息）。
	HTTPStage = "his_http_exams"
	// Stage 通用阶段名。
	Stage = "his_exams"

	// ExamsPathFormat HTTP 聚合计数端点模板。
	ExamsPathFormat = "/api/v1/exams"

	// DefaultSQLDriver 默认的 database/sql 驱动名。
	//
	// 院内 HIS 侧一般是 Oracle；驱动由部署方按需注册（注册驱动属于部署
	// 动作，不是产品代码里该硬写的依赖）。驱动没注册时这一路取数直接
	// 报「驱动未注册」，并按规则回退到 HTTP 取法。
	DefaultSQLDriver = "oracle"

	// DefaultView 默认只读视图名，与 config/config.example.yaml 一致。
	DefaultView = "V_DEVICE_CHECK_COUNT"

	// DefaultTokenEnv 凭据环境变量键名。
	DefaultTokenEnv = "HIS_TOKEN"

	// ModeSQLView 最终走只读视图取法。
	ModeSQLView = "sql_view"
	// ModeHTTPAPI 最终走 HTTP 聚合计数取法。
	ModeHTTPAPI = "http_api"
)

// ColumnMap 视图列名 → 本院归一列名 的映射。
//
// 各家 HIS 侧视图的列名不完全一致（有的叫 exam_count，有的叫 quantity），
// 这里让部署方按视图实际列名填一次，避免在代码里猜。
type ColumnMap struct {
	// DeviceCode 设备编号列。
	DeviceCode string
	// CheckTime 统计时间列。
	CheckTime string
	// ItemCode 检查项目列。
	ItemCode string
	// Quantity 检查台次列。
	Quantity string
	// DeptCode 科室列；留空表示视图不提供科室。
	DeptCode string
}

// DefaultColumnMap 返回默认列名映射。
func DefaultColumnMap() ColumnMap {
	return ColumnMap{
		DeviceCode: "device_code",
		CheckTime:  "check_time",
		ItemCode:   "item_code",
		Quantity:   "quantity",
		DeptCode:   "dept_code",
	}
}

// withDefaults 补齐未填的列名。
func (m ColumnMap) withDefaults() ColumnMap {
	d := DefaultColumnMap()
	if strings.TrimSpace(m.DeviceCode) == "" {
		m.DeviceCode = d.DeviceCode
	}
	if strings.TrimSpace(m.CheckTime) == "" {
		m.CheckTime = d.CheckTime
	}
	if strings.TrimSpace(m.ItemCode) == "" {
		m.ItemCode = d.ItemCode
	}
	if strings.TrimSpace(m.Quantity) == "" {
		m.Quantity = d.Quantity
	}
	return m
}

// SQLOptions 只读 SQL 视图取法的参数。
type SQLOptions struct {
	// Driver database/sql 驱动名；缺省 oracle。
	Driver string
	// DSN 连接串模板。
	//
	// 模板里的 ${ENV_NAME} 占位在**连接时**才从环境变量取真值替换，
	// 因此配置文件里可以写连接串而不落口令。
	DSN string
	// View 只读视图名；缺省 V_DEVICE_CHECK_COUNT。
	View string
	// TokenProvider 凭据读取器（按环境变量键名取真值）。
	TokenProvider httpclient.TokenProvider
	// TokenEnv 凭据环境变量键名；缺省 HIS_TOKEN。
	TokenEnv string
	// Timeout 单次连接与查询的整体超时。
	Timeout time.Duration
	// MaxRetries 可重试错误的最大重投次数。
	MaxRetries int
	// Columns 视图列名映射。
	Columns ColumnMap
	// Devices 设备编号筛选；留空表示取窗口内全部设备。
	Devices []string
}

// HTTPOptions HTTP 聚合计数取法的参数。
type HTTPOptions struct {
	// BaseURL HIS 聚合计数接口基址。
	BaseURL string
	// TokenProvider 凭据读取器。
	TokenProvider httpclient.TokenProvider
	// TokenEnv 凭据环境变量键名；缺省 HIS_TOKEN。
	TokenEnv string
	// Timeout 单次请求整体超时。
	Timeout time.Duration
	// ConnectTimeout 连接超时。
	ConnectTimeout time.Duration
	// MaxRetries 可重试错误的最大重投次数。
	MaxRetries int
	// MaxBodyBytes 响应体上限。
	MaxBodyBytes int64
	// PageSize 单页条数上限。
	PageSize int
	// Devices 设备编号筛选；留空表示取窗口内全部设备。
	//
	// 多个设备编号在查询参数里用逗号分隔（?device=A,B），与院内部
	// 接口常见的筛选取法一致。
	Devices []string
}

// Options 两种取法共用的参数。
type Options struct {
	// SQL 只读视图取法。
	SQL SQLOptions
	// HTTP HTTP 聚合计数取法。
	HTTP HTTPOptions
	// DisableSQL 置 true 时只用 HTTP 取法（视图这条路完全不可用时用）。
	DisableSQL bool
}

// Stats 这一路的接入统计。
type Stats struct {
	// Mode 最终生效的取法：sql_view | http_api。
	Mode string
	// SQLRows 只读视图取法取到的原始行数。
	SQLRows int
	// HTTPRows HTTP 取法取到的原始行数。
	HTTPRows int
	// Pages HTTP 取法翻过的页数。
	Pages int
	// NullCounts 计数为空的行数（不当 0 处理）。
	NullCounts int
	// OutOfWindow 落在请求窗口之外、被本地过滤掉的行数。
	OutOfWindow int
	// Fallback 是否发生了回退。
	Fallback bool
	// FallbackReason 回退原因：视图取法失败的具体原因与影响范围。
	FallbackReason string
}

// Source HIS 检查台次取数源，实现 ingest.FactSource。
type Source struct {
	opts  Options
	sql   *sqlReader
	http  *httpReader
	stats Stats
}

// NewSource 建 HIS 取数源。
//
// 两条路都配了就优先走只读视图，视图不可用（视图被改名、账号无权限、
// 连不上）时回退到 HTTP 聚合计数取法，并在回退原因里写清影响范围。
func NewSource(opts Options) *Source {
	s := &Source{opts: opts}
	if !opts.DisableSQL && strings.TrimSpace(opts.SQL.DSN) != "" {
		s.sql = newSQLReader(opts.SQL)
	}
	if strings.TrimSpace(opts.HTTP.BaseURL) != "" {
		s.http = newHTTPReader(opts.HTTP)
	}
	return s
}

// Name 来源标识，写进事实行与审计链。
func (s *Source) Name() string { return SourceName }

// Stats 返回这一路的接入统计。
func (s *Source) Stats() Stats { return s.stats }

// Fetch 按时间窗取 HIS 检查台次的原始行。
//
// 视图取法失败时回退到 HTTP 取法：回退成功就把行交出去，同时把回退原因
// 留在 Stats 里；回退也失败就把两条原因一起报错 —— 不能只报最后一条，
// 否则信息科看到的是「HTTP 挂了」，而真实原因是「视图没了」，
// 去查错了方向。
func (s *Source) Fetch(ctx context.Context, w ingest.Window) ([]ingest.RawRow, error) {
	if s.sql != nil {
		rows, err := s.sql.Fetch(ctx, w)
		if err == nil {
			s.stats.Mode = ModeSQLView
			s.stats.SQLRows = len(rows)
			s.stats.NullCounts = s.sql.stats.NullCounts
			s.stats.OutOfWindow = s.sql.stats.OutOfWindow
			return rows, nil
		}
		if s.http == nil {
			// 只有一条路：失败就是失败，不做静默降级。
			return nil, err
		}
		s.stats.Fallback = true
		s.stats.FallbackReason = fallbackReason(err, s.sql.viewName())
	}
	if s.http == nil {
		return nil, &httpclient.Error{
			Code:      httpclient.CodeEndpointNotFound,
			Stage:     Stage,
			Retryable: false,
			Message:   "HIS 检查台次取数未配置任何可用取法（既无只读视图连接串，也无聚合计数接口基址）",
		}
	}
	rows, err := s.http.Fetch(ctx, w)
	if err != nil {
		if s.stats.Fallback {
			return nil, fmt.Errorf("HIS 检查台次取数失败：%s；回退到 HTTP 聚合计数取法后仍失败：%w",
				s.stats.FallbackReason, err)
		}
		return nil, err
	}
	s.stats.Mode = ModeHTTPAPI
	s.stats.HTTPRows = len(rows)
	s.stats.NullCounts = s.http.stats.NullCounts
	s.stats.OutOfWindow = s.http.stats.OutOfWindow
	s.stats.Pages = s.http.stats.Pages
	return rows, nil
}

// Collect 走完整主路径：取数 → 逐行构造事实行 → 批量推入 sink。
func (s *Source) Collect(ctx context.Context, sink ingest.FactSink, w ingest.Window) (*ingest.Collection, error) {
	return ingest.Collect(ctx, s, sink, w, ingest.CollectOptions{BatchSize: 500})
}

// fallbackReason 拼出回退原因：视图取法为什么不行 + 影响范围。
func fallbackReason(err error, view string) string {
	code := httpclient.CodeOf(err)
	if code == "" {
		code = "取数失败"
	}
	return fmt.Sprintf("只读视图 %s 取数失败（%s）；回退到 HTTP 聚合计数取法，影响范围 = 本次窗口内 HIS 检查台次数据",
		view, code)
}

// examRow 一条 HIS 检查台次记录 —— 两种取法共用的中间结构。
//
// 这是「两种取法逐字段相等」的关键：两条路各自负责把各自的原始载荷
// 归到这个结构上，之后的渲染与过滤只有一份实现，不可能走偏。
type examRow struct {
	// DeviceCode 设备编号。
	DeviceCode string
	// CheckTime 统计时间（文本）。
	CheckTime string
	// ItemCode 检查项目码。
	ItemCode string
	// Quantity 检查台次；空字符串表示计数为 NULL（不当 0）。
	Quantity string
	// DeptCode 科室；可空。
	DeptCode string
	// NullQuantity 计数是否为 NULL。
	NullQuantity bool
}

// rowStats 一条取法在归一过程中的计数。
type rowStats struct {
	// NullCounts 计数为空的行数。
	NullCounts int
	// OutOfWindow 窗口外被过滤掉的行数。
	OutOfWindow int
	// Pages HTTP 取法翻过的页数（视图取法恒为 0）。
	Pages int
}

// rawRows 把中间结构转成归一原始行。
//
// 两条取法共用这一份渲染口径，所以视图取来的行与接口取来的行，
// 连证据锚点（原始行文本）都逐字相同 —— 界面与导出点回原始行时，
// 不会因为换了一条取数路径就点不到东西。
func rawRows(exams []examRow, w ingest.Window) ([]ingest.RawRow, rowStats) {
	st := rowStats{}
	out := make([]ingest.RawRow, 0, len(exams))
	for i, e := range exams {
		if e.NullQuantity {
			st.NullCounts++
		}
		// 窗口过滤：能解析出时间且落在窗口外才过滤掉；
		// 解析不出来的行保留 —— 让公共管线按「时间非法」计数，
		// 不在这一层悄悄吃掉。
		if ts, err := normalize.ParseTimestamp(e.CheckTime); err == nil && !w.Contains(ts) {
			st.OutOfWindow++
			continue
		}
		out = append(out, ingest.RawRow{
			Source:  SourceName,
			Line:    i + 1,
			RawLine: renderRow(e),
			Fields: map[string]string{
				ingest.ColAssetNo:   e.DeviceCode,
				ingest.ColCheckTime: e.CheckTime,
				ingest.ColItemCode:  e.ItemCode,
				ingest.ColQuantity:  e.Quantity,
				ingest.ColDeptCode:  e.DeptCode,
			},
		})
	}
	return out, st
}

// renderRow 渲染原始行文本（字段序固定，两条取法一致）。
func renderRow(e examRow) string {
	qty := e.Quantity
	if e.NullQuantity {
		qty = ""
	}
	return strings.Join([]string{
		"device_code=" + e.DeviceCode,
		"check_time=" + e.CheckTime,
		"item_code=" + e.ItemCode,
		"quantity=" + qty,
		"dept_code=" + e.DeptCode,
	}, "|")
}

// dsnPlaceholder 匹配 DSN 模板里的 ${ENV_NAME} 占位。
var dsnPlaceholder = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// resolveDSN 把连接串模板里的 ${ENV_NAME} 占位换成环境变量真值。
//
// 凭据缺失时直接返回配置层的结构化错误（CONFIG_MISSING_CREDENTIAL），
// 不发起任何连接 —— 错误信息里只有环境变量键名，没有真值。
func resolveDSN(dsn string, tp httpclient.TokenProvider) (string, error) {
	if tp == nil {
		return "", &httpclient.Error{
			Code:      httpclient.CodeAuthFailed,
			Stage:     SQLStage,
			Retryable: false,
			Message:   "未配置凭据读取器，无法解析连接串里的凭据占位",
		}
	}
	var firstErr error
	out := dsnPlaceholder.ReplaceAllStringFunc(dsn, func(m string) string {
		name := m[2 : len(m)-1]
		v, err := tp.Get(name)
		if err != nil || strings.TrimSpace(v) == "" {
			if firstErr == nil {
				firstErr = fmt.Errorf("连接串占位 ${%s} 对应的环境变量未设置或为空", name)
			}
			return ""
		}
		return v
	})
	if firstErr != nil {
		// 借用凭据读取器的错误码语义：缺凭据是配置问题，不是上游问题。
		if _, err := tp.Get(firstMissing(dsn)); err != nil {
			return "", err
		}
		return "", firstErr
	}
	return out, nil
}

// firstMissing 找出第一个取不到真值的占位环境变量名。
func firstMissing(dsn string) string {
	m := dsnPlaceholder.FindStringSubmatch(dsn)
	if len(m) != 2 {
		return ""
	}
	return m[1]
}

// identifierPattern 合法的 SQL 标识符：字母开头，可含数字、下划线、$、#。
var identifierPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_$#]*$`)

// viewPattern 合法的视图名：可带 schema 前缀。
var viewPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_$#]*(\.[A-Za-z][A-Za-z0-9_$#]*)?$`)

// validateIdentifier 校验列名合法性。
//
// 视图名与列名是拼进 SQL 的标识符，必须先过白名单 —— 否则配置里一个
// 逗号就能把 SQL 拼成别的东西。
func validateIdentifier(name string) error {
	if !identifierPattern.MatchString(name) {
		return fmt.Errorf("SQL 标识符 %q 不合法（只允许字母开头的字母数字下划线 $ #）", name)
	}
	return nil
}

// validateView 校验视图名合法性（允许 schema.view）。
func validateView(name string) error {
	if !viewPattern.MatchString(name) {
		return fmt.Errorf("视图名 %q 不合法（只允许字母开头的字母数字下划线 $ #，可带 schema 前缀）", name)
	}
	return nil
}

// formatQuantity 把计数格式化成可回读的十进制文本。
//
// 0 走这条路径会得到 "0"，与「计数为 NULL」的空串严格区分开 ——
// 这正是「NULL 不当 0」在代码里的落点。
func formatQuantity(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}
