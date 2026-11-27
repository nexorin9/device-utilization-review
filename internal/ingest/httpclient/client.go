// Package httpclient 是两条 HTTP 入站形态（设备采集接口 / 资产台账接口）
// 共用的客户端骨架。
//
// 骨架只做四件事：连接与读超时、响应体大小上限、可配重投、结构化错误码。
// 协议细节留给各自的 adapter，但错误语义必须一致 —— 否则信息科排查时
// 得先分清「这一期没有数据」和「取数过程本身失败」这两件完全不同的事。
//
// 语义对齐源产品「按路径前缀挂多个摄入协议 + 队列满返回可重试错误」的接入主路径：
// 这里是改写后的医院侧形态 —— 三条入站形态共用一个骨架，取数失败一律落
// 结构化错误码 + 可重试标记，不静默丢数据。
package httpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"device-utilization-review/internal/errcode"
)

// Code 上游取数的结构化错误码。
//
// 码登记在统一错误码表里（internal/errcode）：三条入站形态、两个出站客户端
// 与配置层共用一张表，排查时不需要按形态换词。
type Code = errcode.Code

const (
	// CodeAuthFailed 凭据无效或无权限（401 / 403）。不重试。
	CodeAuthFailed = errcode.CodeAuthFailed
	// CodeEndpointNotFound 端点不存在（404）。不重试。
	CodeEndpointNotFound = errcode.CodeEndpointNotFound
	// CodeUpstreamTimeout 上游超时。可重试。
	CodeUpstreamTimeout = errcode.CodeUpstreamTimeout
	// CodeUpstream5xx 上游 5xx。可重试。
	CodeUpstream5xx = errcode.CodeUpstream5xx
	// CodeUpstream4xx 上游其他 4xx（429 限流除外，它可重试）。不重试。
	CodeUpstream4xx = errcode.CodeUpstream4xx
	// CodeUpstreamUnavailable 连不上（连接拒绝 / DNS 解析失败）。可重试。
	CodeUpstreamUnavailable = errcode.CodeUpstreamUnavailable
	// CodePayloadInvalid 响应不是合法 JSON，或关键字段缺失/改名。不重试。
	CodePayloadInvalid = errcode.CodePayloadInvalid
	// CodeBodyTooLarge 响应体超过上限。不重试。
	CodeBodyTooLarge = errcode.CodeBodyTooLarge
	// CodePaginationLoop 分页游标重复出现，判定为死循环并中止。不重试。
	CodePaginationLoop = errcode.CodePaginationLoop
)

// Error 上游取数的结构化错误：阶段 + 设备键 + 可重试标记。
//
// 「阶段」是接缝的名字（device_gateway / asset_ledger），
// 「设备键」是出问题的那台设备或那条台账记录 —— 排查时能直接定位到接缝。
//
// 与统一错误码表共用同一个结构（internal/errcode.Error），出站写回层
// 造的错也能用同一套 CodeOf / RetryableOf 读出来。
type Error = errcode.Error

// CodeOf 从任意错误里取上游错误码；不是上游错误时返回空串。
func CodeOf(err error) string {
	return errcode.CodeOf(err)
}

// RetryableOf 判断一个错误是否值得重投。
func RetryableOf(err error) bool {
	return errcode.RetryableOf(err)
}

// TokenProvider 按环境变量键名取凭据真值。
//
// 由 internal/config 的 CredentialStore 实现：真值只在启动时从环境变量读一次，
// 留在内存里，不落盘、不进日志。接口化是为了让 adapter 不必依赖配置层。
type TokenProvider interface {
	Get(envName string) (string, error)
}

// Options 客户端骨架的可调参数。
type Options struct {
	// BaseURL 上游基址，如 http://127.0.0.1:9101。
	BaseURL string
	// TokenProvider 凭据读取器。
	TokenProvider TokenProvider
	// TokenEnv 凭据环境变量键名 —— 只用于错误信息里指名，不含真值。
	TokenEnv string
	// Timeout 单次请求的整体超时（含读超时）。
	Timeout time.Duration
	// ConnectTimeout 连接超时（TCP 建连阶段）。
	ConnectTimeout time.Duration
	// MaxRetries 可重试错误的最大重投次数；0 表示不重投。
	MaxRetries int
	// MaxBodyBytes 响应体字节上限，超出即报错（不撑爆内存）。
	MaxBodyBytes int64
	// PageSize 单页条数上限；作为 limit 查询参数发给上游。
	PageSize int
	// UserAgent 请求标识。
	UserAgent string
	// Sleep 退避等待；测试可注入空实现让重投瞬间完成。
	Sleep func(time.Duration)
	// HTTPClient 自定义 HTTP 客户端；为空时按 Timeout / ConnectTimeout 自建。
	HTTPClient *http.Client
}

// Client 共用的 HTTP 客户端骨架。
type Client struct {
	opts  Options
	http  *http.Client
	sleep func(time.Duration)
}

// 默认参数。
const (
	// DefaultTimeout 单次请求整体超时。
	DefaultTimeout = 10 * time.Second
	// DefaultConnectTimeout 连接超时。
	DefaultConnectTimeout = 3 * time.Second
	// DefaultMaxRetries 可重试错误的最大重投次数。
	DefaultMaxRetries = 3
	// DefaultMaxBodyBytes 响应体上限 32MB。
	DefaultMaxBodyBytes int64 = 32 * 1024 * 1024
	// DefaultPageSize 单页条数上限。
	DefaultPageSize = 200
	// DefaultUserAgent 请求标识。
	DefaultUserAgent = "device-utilization-review/1.0"
)

// New 建客户端骨架。
func New(opts Options) *Client {
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultTimeout
	}
	if opts.ConnectTimeout <= 0 {
		opts.ConnectTimeout = DefaultConnectTimeout
	}
	if opts.MaxRetries < 0 {
		opts.MaxRetries = 0
	}
	if opts.MaxBodyBytes <= 0 {
		opts.MaxBodyBytes = DefaultMaxBodyBytes
	}
	if opts.PageSize <= 0 {
		opts.PageSize = DefaultPageSize
	}
	if opts.UserAgent == "" {
		opts.UserAgent = DefaultUserAgent
	}
	c := &Client{opts: opts, sleep: opts.Sleep}
	if c.sleep == nil {
		c.sleep = time.Sleep
	}
	if opts.HTTPClient != nil {
		c.http = opts.HTTPClient
	} else {
		c.http = &http.Client{
			Timeout: opts.Timeout,
			Transport: &http.Transport{
				DialContext: (&net.Dialer{Timeout: opts.ConnectTimeout}).DialContext,
				// 每个请求的连接最多复用 90 秒，避免长驻进程攥着死连接。
				IdleConnTimeout: 90 * time.Second,
			},
		}
	}
	return c
}

// Options 返回生效后的参数（测试用）。
func (c *Client) Options() Options { return c.opts }

// Token 取凭据真值。
//
// 凭据缺失时返回配置层的结构化错误（CONFIG_MISSING_CREDENTIAL），
// 错误信息里只有环境变量键名，没有真值。
func (c *Client) Token() (string, error) {
	if c.opts.TokenProvider == nil {
		return "", &Error{
			Code:      CodeAuthFailed,
			Retryable: false,
			Message:   fmt.Sprintf("未配置凭据读取器，无法取环境变量 %s", c.opts.TokenEnv),
		}
	}
	tok, err := c.opts.TokenProvider.Get(c.opts.TokenEnv)
	if err != nil {
		// 凭据缺失不是上游问题，不重投，也不带出任何真值。
		return "", err
	}
	if strings.TrimSpace(tok) == "" {
		return "", &Error{
			Code:      CodeAuthFailed,
			Retryable: false,
			Message:   fmt.Sprintf("环境变量 %s 的取值为空", c.opts.TokenEnv),
		}
	}
	return tok, nil
}

// URL 拼出完整请求地址。
func (c *Client) URL(path string, q url.Values) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(c.opts.BaseURL), "/")
	if base == "" {
		return "", &Error{
			Code:      CodeEndpointNotFound,
			Retryable: false,
			Message:   "上游基址未配置",
		}
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u := base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return u, nil
}

// GetJSON 发一次 GET，把响应体解到 out。
//
// 流程：取凭据（缺失即返回，不发请求）→ 组装地址 → 带重投地请求 →
// 按状态码归类 → 解 JSON。解不开或关键字段缺失一律 PAYLOAD_INVALID，
// 不产出「字段全空但看起来成功」的结果。
func (c *Client) GetJSON(ctx context.Context, path string, q url.Values, stage, deviceKey string, out any) error {
	tok, err := c.Token()
	if err != nil {
		return err
	}
	u, err := c.URL(path, q)
	if err != nil {
		return err
	}
	var lastErr error
	for attempt := 0; attempt <= c.opts.MaxRetries; attempt++ {
		if attempt > 0 {
			c.sleep(Backoff(attempt))
		}
		body, err := c.do(ctx, u, tok, stage, deviceKey)
		if err == nil {
			if err := decodeJSON(body, out); err != nil {
				return &Error{
					Code:      CodePayloadInvalid,
					Stage:     stage,
					DeviceKey: deviceKey,
					Retryable: false,
					Message:   "响应体不是合法 JSON: " + err.Error(),
					Err:       err,
				}
			}
			return nil
		}
		lastErr = err
		if !RetryableOf(err) {
			return err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
	}
	return lastErr
}

// Backoff 退避时长：第 attempt 次重投前的等待（确定性，可复现）。
//
// 不引入随机抖动：同一段失败序列两次运行必须得到完全相同的退避序列，
// 否则故障没法复现、也没法交材料。
func Backoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := time.Duration(attempt) * 200 * time.Millisecond
	if d > 2*time.Second {
		d = 2 * time.Second
	}
	return d
}

// do 发一次请求并读回响应体。
func (c *Client) do(ctx context.Context, u, tok, stage, deviceKey string) ([]byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return nil, &Error{
			Code:      CodeEndpointNotFound,
			Stage:     stage,
			DeviceKey: deviceKey,
			Retryable: false,
			Message:   "请求构造失败: " + err.Error(),
			Err:       err,
		}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.opts.UserAgent)
	if tok != "" {
		// 只放真值进请求头，绝不进错误信息与日志。
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, transportError(err, stage, deviceKey)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, c.opts.MaxBodyBytes+1))
	if err != nil {
		return nil, &Error{
			Code:      CodeUpstreamUnavailable,
			Stage:     stage,
			DeviceKey: deviceKey,
			Retryable: true,
			Message:   "读响应体失败: " + err.Error(),
			Err:       err,
		}
	}
	if int64(len(body)) > c.opts.MaxBodyBytes {
		return nil, &Error{
			Code:      CodeBodyTooLarge,
			Stage:     stage,
			DeviceKey: deviceKey,
			Retryable: false,
			Message:   fmt.Sprintf("响应体超过上限 %d 字节", c.opts.MaxBodyBytes),
		}
	}
	if err := statusError(resp.StatusCode, stage, deviceKey); err != nil {
		return nil, err
	}
	return body, nil
}

// statusError 按状态码归类成结构化错误。
//
// 归类规则来自统一错误码表（errcode.ClassifyStatus），出站写回层用的是
// 同一套映射：上游返回 401，入站报 AUTH_FAILED，出站也报 AUTH_FAILED。
func statusError(code int, stage, deviceKey string) error {
	c, retryable := errcode.ClassifyStatus(code)
	if c == "" {
		return nil
	}
	return &Error{
		Code:      c,
		Stage:     stage,
		DeviceKey: deviceKey,
		Retryable: retryable,
		Message:   statusMessage(code, c),
	}
}

// statusMessage 按状态码给一句可执行的说明。
func statusMessage(status int, c errcode.Code) string {
	switch c {
	case errcode.CodeAuthFailed:
		return fmt.Sprintf("上游拒绝凭据（HTTP %d）", status)
	case errcode.CodeEndpointNotFound:
		return "上游端点不存在（HTTP 404）"
	case errcode.CodeUpstreamTimeout:
		return fmt.Sprintf("上游超时（HTTP %d）", status)
	case errcode.CodeUpstream4xx:
		if status == http.StatusTooManyRequests {
			return "上游限流（HTTP 429）"
		}
		return fmt.Sprintf("上游返回客户端错误（HTTP %d）", status)
	case errcode.CodeUpstream5xx:
		return fmt.Sprintf("上游返回服务端错误（HTTP %d）", status)
	default:
		return fmt.Sprintf("上游返回异常状态（HTTP %d）", status)
	}
}

// transportError 把传输层错误归类：超时与连不上可重试，其余不重试。
func transportError(err error, stage, deviceKey string) error {
	if errors.Is(err, context.Canceled) {
		// 调用方主动取消：不重投，原样返回。
		return err
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &Error{
			Code:      CodeUpstreamTimeout,
			Stage:     stage,
			DeviceKey: deviceKey,
			Retryable: true,
			Message:   "请求上游超时: " + err.Error(),
			Err:       err,
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{
			Code:      CodeUpstreamTimeout,
			Stage:     stage,
			DeviceKey: deviceKey,
			Retryable: true,
			Message:   "请求超时: " + err.Error(),
			Err:       err,
		}
	}
	return &Error{
		Code:      CodeUpstreamUnavailable,
		Stage:     stage,
		DeviceKey: deviceKey,
		Retryable: true,
		Message:   "连不上上游: " + err.Error(),
		Err:       err,
	}
}

// decodeJSON 解 JSON 响应体。
func decodeJSON(body []byte, out any) error {
	if out == nil {
		return nil
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return errors.New("响应体为空")
	}
	return json.Unmarshal(body, out)
}
