package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"device-utilization-review/internal/errcode"
)

// ITSM 出站派单接缝的常量。
const (
	// ITSMStage 出站派单接缝的阶段名（进错误信息）。
	ITSMStage = "itsm"
	// TicketsPath 工单端点路径。
	TicketsPath = "/api/v1/tickets"
	// DefaultITSMTokenEnv 工单令牌的环境变量键名（缺省）。
	DefaultITSMTokenEnv = "ITSM_TOKEN"
	// DefaultITSMTicketTimeout 单次派单的整体超时（含读超时）。
	DefaultITSMTicketTimeout = 10 * time.Second
	// DefaultITSMConnectTimeout 连接超时（TCP 建连阶段）。
	DefaultITSMConnectTimeout = 3 * time.Second
	// DefaultITSMTicketRetries 可重试错误的最大重投次数。
	DefaultITSMTicketRetries = 3
	// DefaultITSMMaxBodyBytes 响应体字节上限（1MB：回执只有几行字）。
	DefaultITSMMaxBodyBytes int64 = 1 << 20
	// DefaultITSMTicketUserAgent 请求标识。
	DefaultITSMTicketUserAgent = "device-utilization-review/1.0"
	// maxBodySnippet 错误信息里带出的上游响应片段长度上限。
	maxBodySnippet = 300
)

// TokenProvider 按环境变量键名取凭据真值。
//
// 与 internal/ingest/httpclient.TokenProvider 同形（Go 的接口按方法集匹配，
// config.CredentialStore 直接满足它）：出站层不依赖入站层的包，但凭据读取
// 口径必须一致 —— 真值只在启动时从环境变量读一次，不落盘、不进日志、不进
// 错误信息。
type TokenProvider interface {
	// Get 按环境变量键名取真值；键名不存在或取值为空时返回错误。
	Get(envName string) (string, error)
}

// ITSMOptions ITSM 客户端的可调参数。
type ITSMOptions struct {
	// BaseURL 工单服务基址，如 https://itsm.医院内部域名。
	BaseURL string
	// TokenProvider 凭据读取器（按环境变量键名取真值）。
	TokenProvider TokenProvider
	// TokenEnv 凭据环境变量键名 —— 只用于错误信息里指名，不含真值。
	TokenEnv string
	// Timeout 单次请求的整体超时（含读超时）。
	Timeout time.Duration
	// ConnectTimeout 连接超时。
	ConnectTimeout time.Duration
	// MaxRetries 可重试错误的最大重投次数；0 表示不重投。
	MaxRetries int
	// Retry 退避重投策略（指数 + 可复现抖动 + 种子）。
	//
	// 零值表示用默认策略（无抖动）。要换种子或换重投上限时给一份自定义的。
	Retry RetryPolicy
	// MaxBodyBytes 响应体字节上限，超出即报错（不撑爆内存）。
	MaxBodyBytes int64
	// UserAgent 请求标识。
	UserAgent string
	// Sleep 退避等待；测试可注入空实现让重投瞬间完成。
	Sleep func(time.Duration)
	// HTTPClient 自定义 HTTP 客户端；为空时按 Timeout / ConnectTimeout 自建。
	HTTPClient *http.Client
}

// ITSMClient ITSM 工单客户端，实现 TicketIssuer。
//
// 它是本产品主路径的终点之一：**真实协议**（HTTP POST + JSON）、
// **真实字段规范**（docs/interfaces.md §6 逐字段对齐）、**真实凭据位**
// （Authorization: Bearer $ITSM_TOKEN，真值只从环境变量读）。
//
// 与源产品出站主路径的关系（只借鉴语义，不抄代码）：源产品的服务发现出站
// 客户端把「令牌 → 秘密包装 → 拼基址 → 建 HTTP 客户端 → 发请求 → 解响应
// → 裹错误」这条链走了一遍，错误信息里只留可定位的上下文、不留令牌。本包
// 把这条链换成院内的「令牌 → 拼地址 → POST 工单 → 解回执 → 分类错误」：
// 令牌同样用秘密包装（只出现在请求头里），错误同样只带接缝名与设备键。
//
// 出站层不 import 入站层的 HTTP 骨架：入站三条形态是 GET 取数，语义是
// 「拉回来」；出站是 POST 写回，语义是「写出去」，还额外要处理幂等键、
// 409（同一把键已派过）与 422（上游拒绝）—— 这些入站骨架没有的概念，
// 硬塞进同一个包只会让两边都变形。
type ITSMClient struct {
	opts   ITSMOptions
	http   *http.Client
	sleep  func(time.Duration)
	policy RetryPolicy
}

// NewITSMClient 建 ITSM 工单客户端。
func NewITSMClient(opts ITSMOptions) *ITSMClient {
	if opts.TokenEnv == "" {
		opts.TokenEnv = DefaultITSMTokenEnv
	}
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultITSMTicketTimeout
	}
	if opts.ConnectTimeout <= 0 {
		opts.ConnectTimeout = DefaultITSMConnectTimeout
	}
	if opts.MaxRetries < 0 {
		opts.MaxRetries = 0
	}
	// 退避策略：给了就用给的（种子可配），没给按 MaxRetries 拼一份默认的。
	// 传输层默认**不抖动** —— 一次调用只有一条链路，齐步走的问题不在这里；
	// 抖动留给写回层（几十台设备一起被上游打中时错开重投）。
	policy := opts.Retry
	if policy.MaxAttempts <= 0 {
		policy.MaxAttempts = opts.MaxRetries + 1
	}
	opts.Retry = policy.Normalized()
	if opts.MaxBodyBytes <= 0 {
		opts.MaxBodyBytes = DefaultITSMMaxBodyBytes
	}
	if opts.UserAgent == "" {
		opts.UserAgent = DefaultITSMTicketUserAgent
	}
	c := &ITSMClient{opts: opts, sleep: opts.Sleep, policy: opts.Retry}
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
				// 每个连接最多复用 90 秒，避免长驻进程攥着死连接。
				IdleConnTimeout: 90 * time.Second,
			},
		}
	}
	return c
}

// Options 返回生效后的参数（测试用）。
func (c *ITSMClient) Options() ITSMOptions { return c.opts }

// IssueTicket 派一张工单并取回回执。
//
// 流程：校验请求体必填字段 → 取凭据（缺失即返回，不发请求）→ 组装请求体
// → 带重投地 POST → 按状态码归类 → 解回执。
//
// 状态码语义（docs/interfaces.md §6）：
//
//	2xx    → 解回执；缺 ticket_no 落 TICKET_RECEIPT_MISSING（可重试）
//	409    → 视为成功（同一把幂等键已派过单）；回执里带 ticket_no 就用它
//	422    → TICKET_REJECTED，不重试，进冲突队列人工裁决
//	401/403 → AUTH_FAILED，不重试
//	5xx / 超时 / 连不上 → 可重试，退避后带**同一把**幂等键重投
//
// 重投时幂等键不变：上游据此保证重投不会产生第二张工单。
func (c *ITSMClient) IssueTicket(ctx context.Context, req TicketRequest) (TicketReceipt, error) {
	if err := validateTicketRequest(req); err != nil {
		return TicketReceipt{}, err
	}
	tok, err := c.token()
	if err != nil {
		return TicketReceipt{}, err
	}
	u, err := c.url()
	if err != nil {
		return TicketReceipt{}, err
	}
	payload, err := json.Marshal(buildTicketPayload(req))
	if err != nil {
		return TicketReceipt{}, &errcode.Error{
			Code:      errcode.CodeTicketRequestInvalid,
			Stage:     ITSMStage,
			DeviceKey: req.DeviceCode,
			Retryable: false,
			Message:   "组装工单请求体失败: " + err.Error(),
			Err:       err,
		}
	}

	var lastErr error
	for attempt := 0; attempt < c.policy.Attempts(); attempt++ {
		if attempt > 0 {
			c.sleep(c.policy.Backoff(attempt))
		}
		receipt, err := c.do(ctx, u, tok, payload, req)
		if err == nil {
			return receipt, nil
		}
		lastErr = err
		if !errcode.RetryableOf(err) {
			return TicketReceipt{}, err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return TicketReceipt{}, ctxErr
		}
	}
	return TicketReceipt{}, lastErr
}

// token 取凭据真值。
//
// 凭据缺失时返回配置层的结构化错误（CONFIG_MISSING_CREDENTIAL），
// 错误信息里只有环境变量键名，没有真值。
func (c *ITSMClient) token() (string, error) {
	if c.opts.TokenProvider == nil {
		return "", &errcode.Error{
			Code:      errcode.CodeConfigMissingCredential,
			Stage:     ITSMStage,
			Retryable: false,
			Message:   fmt.Sprintf("未配置凭据读取器，无法取环境变量 %s", c.opts.TokenEnv),
		}
	}
	tok, err := c.opts.TokenProvider.Get(c.opts.TokenEnv)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(tok) == "" {
		return "", &errcode.Error{
			Code:      errcode.CodeConfigMissingCredential,
			Stage:     ITSMStage,
			Retryable: false,
			Message:   fmt.Sprintf("环境变量 %s 的取值为空", c.opts.TokenEnv),
		}
	}
	return tok, nil
}

// url 拼出工单端点的完整地址。
func (c *ITSMClient) url() (string, error) {
	base := strings.TrimRight(strings.TrimSpace(c.opts.BaseURL), "/")
	if base == "" {
		return "", &errcode.Error{
			Code:      errcode.CodeEndpointNotFound,
			Stage:     ITSMStage,
			Retryable: false,
			Message:   "工单服务基址未配置",
		}
	}
	return base + TicketsPath, nil
}

// do 发一次 POST 并按状态码归类。
func (c *ITSMClient) do(ctx context.Context, u, tok string, payload []byte, req TicketRequest) (TicketReceipt, error) {
	reqCtx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, u, bytes.NewReader(payload))
	if err != nil {
		return TicketReceipt{}, &errcode.Error{
			Code:      errcode.CodeEndpointNotFound,
			Stage:     ITSMStage,
			DeviceKey: req.DeviceCode,
			Retryable: false,
			Message:   "构造工单请求失败: " + err.Error(),
			Err:       err,
		}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("User-Agent", c.opts.UserAgent)
	// 幂等键原样传给上游：同一台设备、同一规则、同一窗口永远是同一把键，
	// 重投不会多派一张单。
	httpReq.Header.Set("Idempotency-Key", req.IdempotencyKey)
	if tok != "" {
		// 只放真值进请求头，绝不进错误信息与日志。
		httpReq.Header.Set("Authorization", "Bearer "+tok)
	}

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return TicketReceipt{}, itsmTransportError(err, req.DeviceCode)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, c.opts.MaxBodyBytes+1))
	if err != nil {
		return TicketReceipt{}, &errcode.Error{
			Code:      errcode.CodeUpstreamUnavailable,
			Stage:     ITSMStage,
			DeviceKey: req.DeviceCode,
			Retryable: true,
			Message:   "读工单回执失败: " + err.Error(),
			Err:       err,
		}
	}
	if int64(len(body)) > c.opts.MaxBodyBytes {
		return TicketReceipt{}, &errcode.Error{
			Code:      errcode.CodeBodyTooLarge,
			Stage:     ITSMStage,
			DeviceKey: req.DeviceCode,
			Retryable: false,
			Message:   fmt.Sprintf("工单回执超过上限 %d 字节", c.opts.MaxBodyBytes),
		}
	}

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return parseTicketReceipt(body, req.DeviceCode)
	case resp.StatusCode == http.StatusConflict:
		// 409 = 同一把幂等键已经派过单 —— 视为成功。
		// 但回执里必须带得出工单号：带不出就等于「派了但不知道派到哪张单」，
		// 那不能算成功。
		receipt, err := parseTicketReceipt(body, req.DeviceCode)
		if err != nil {
			return TicketReceipt{}, err
		}
		return receipt, nil
	case resp.StatusCode == http.StatusUnprocessableEntity:
		return TicketReceipt{}, &errcode.Error{
			Code:      errcode.CodeTicketRejected,
			Stage:     ITSMStage,
			DeviceKey: req.DeviceCode,
			Retryable: false,
			Message:   "上游拒绝这张工单（HTTP 422）：" + upstreamReason(body),
		}
	default:
		code, retryable := errcode.ClassifyStatus(resp.StatusCode)
		if code == "" {
			code = errcode.CodeUpstream4xx
			retryable = false
		}
		return TicketReceipt{}, &errcode.Error{
			Code:      code,
			Stage:     ITSMStage,
			DeviceKey: req.DeviceCode,
			Retryable: retryable,
			Message:   fmt.Sprintf("上游返回异常状态（HTTP %d）%s", resp.StatusCode, upstreamReason(body)),
		}
	}
}

// parseTicketReceipt 解工单回执。
//
// 回执里没有工单号就是「派了但不知道派到哪张单」—— 落
// TICKET_RECEIPT_MISSING（可重试：带同一把幂等键重投，上游不会多派一张）。
func parseTicketReceipt(body []byte, deviceCode string) (TicketReceipt, error) {
	var resp ticketResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return TicketReceipt{}, &errcode.Error{
			Code:      errcode.CodePayloadInvalid,
			Stage:     ITSMStage,
			DeviceKey: deviceCode,
			Retryable: false,
			Message:   "工单回执不是合法 JSON: " + err.Error(),
			Err:       err,
		}
	}
	if strings.TrimSpace(resp.TicketNo) == "" {
		return TicketReceipt{}, &errcode.Error{
			Code:      errcode.CodeTicketReceiptMissing,
			Stage:     ITSMStage,
			DeviceKey: deviceCode,
			Retryable: true,
			Message:   "工单回执里没有工单号，不算派单成功：" + upstreamReason(body),
		}
	}
	receipt := TicketReceipt{TicketNo: strings.TrimSpace(resp.TicketNo)}
	if strings.TrimSpace(resp.CreatedAt) != "" {
		if t, err := parseTicketTime(resp.CreatedAt); err == nil {
			receipt.CreatedAt = t
		}
	}
	return receipt, nil
}

// ticketResponse 工单回执。
type ticketResponse struct {
	// TicketNo 工单号。必填 —— 缺了不算派单成功。
	TicketNo string `json:"ticket_no"`
	// CreatedAt 创建时间（可选）。
	CreatedAt string `json:"created_at"`
	// Message 上游给的说明（可选）。
	Message string `json:"message"`
	// Error 上游给的错误说明（可选）。
	Error string `json:"error"`
	// Reason 上游给的拒绝原因（可选）。
	Reason string `json:"reason"`
}

// upstreamReason 从上游响应里取一句人话说明。
//
// 只取短片段：错误信息是要贴进工单与群里的，里面带上一大段上游 HTML
// 反而看不清发生了什么。片段里也不带凭据 —— 凭据只在请求头里出现过。
//
// message 与 reason 都带：message 是给人看的中文说明，reason 是机器可读
// 的原因码（设备科据此查上游是哪一条规则挡下来的）。只留一个就要靠猜。
func upstreamReason(body []byte) string {
	text := strings.TrimSpace(string(body))
	if text == "" {
		return ""
	}
	var resp ticketResponse
	if err := json.Unmarshal(body, &resp); err == nil {
		msg := strings.TrimSpace(resp.Message)
		if msg == "" {
			msg = strings.TrimSpace(resp.Error)
		}
		reason := strings.TrimSpace(resp.Reason)
		switch {
		case msg != "" && reason != "":
			return truncate(fmt.Sprintf("%s（%s）", msg, reason), maxBodySnippet)
		case msg != "":
			return truncate(msg, maxBodySnippet)
		case reason != "":
			return truncate(reason, maxBodySnippet)
		}
	}
	return truncate(text, maxBodySnippet)
}

// truncate 截断文本到指定长度（按字符，不切碎多字节字符）。
func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// parseTicketTime 解析回执里的创建时间。
//
// RFC3339 与「2006-01-02 15:04:05」两种写法都收；解析不出来就当没有
// —— 时间是可选字段，认不出不能把整张回执判成坏。
func parseTicketTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("无法解析工单创建时间 %q", s)
}

// validateTicketRequest 校验工单请求体的必填字段。
//
// 字段规范见 docs/interfaces.md §6：缺一项就不发请求 —— 发了也是被上游
// 拒，还会在失败记录里留下一条看不懂的 422。
func validateTicketRequest(req TicketRequest) error {
	missing := make([]string, 0, 8)
	if strings.TrimSpace(req.DeviceCode) == "" {
		missing = append(missing, "device_code")
	}
	if strings.TrimSpace(req.AssetNo) == "" {
		missing = append(missing, "asset_no")
	}
	if strings.TrimSpace(req.RuleID) == "" {
		missing = append(missing, "rule_id")
	}
	if strings.TrimSpace(req.RuleSetVersion) == "" {
		missing = append(missing, "rule_set_version")
	}
	if strings.TrimSpace(req.SuggestedAction) == "" {
		missing = append(missing, "suggested_action")
	}
	if strings.TrimSpace(req.RequestedBy) == "" {
		missing = append(missing, "requested_by")
	}
	if len(req.EvidenceRows) == 0 {
		missing = append(missing, "evidence_rows")
	}
	if strings.TrimSpace(req.IdempotencyKey) == "" {
		missing = append(missing, "Idempotency-Key")
	}
	if len(missing) > 0 {
		return &errcode.Error{
			Code:      errcode.CodeTicketRequestInvalid,
			Stage:     ITSMStage,
			DeviceKey: req.DeviceCode,
			Retryable: false,
			Message:   "工单请求体缺必填字段：" + strings.Join(missing, "、"),
		}
	}
	return nil
}

// buildTicketPayload 组装工单请求体。
//
// 字段与 docs/interfaces.md §6 的请求体字段表逐项对齐；description 装的是
// 工单文案全文（设备标识 + 近期使用量与基线对比 + 证据行摘要 + 命中条款），
// 让临床科室在 ITSM 里不点进原始流水就能看明白依据。
func buildTicketPayload(req TicketRequest) ticketPayload {
	return ticketPayload{
		DeviceCode:      strings.TrimSpace(req.DeviceCode),
		AssetNo:         strings.TrimSpace(req.AssetNo),
		RuleID:          strings.TrimSpace(req.RuleID),
		EvidenceRows:    req.EvidenceRows,
		SuggestedAction: strings.TrimSpace(req.SuggestedAction),
		RequestedBy:     strings.TrimSpace(req.RequestedBy),
		RuleSetVersion:  strings.TrimSpace(req.RuleSetVersion),
		Description:     BuildTicketText(req),
	}
}

// ticketPayload ITSM 工单请求体。
type ticketPayload struct {
	// DeviceCode 厂商侧设备编号。
	DeviceCode string `json:"device_code"`
	// AssetNo 权威实体键（台账资产编号）。
	AssetNo string `json:"asset_no"`
	// RuleID 命中的规则编号。
	RuleID string `json:"rule_id"`
	// EvidenceRows 证据行引用。
	EvidenceRows []string `json:"evidence_rows"`
	// SuggestedAction 建议动作。
	SuggestedAction string `json:"suggested_action"`
	// RequestedBy 发起人（人工确认人）。
	RequestedBy string `json:"requested_by"`
	// RuleSetVersion 产出该判定的规则集版本。
	RuleSetVersion string `json:"rule_set_version"`
	// Description 工单文案全文。
	Description string `json:"description"`
}

// itsmTransportError 把传输层错误归类：超时与连不上可重试，其余不重试。
func itsmTransportError(err error, deviceCode string) error {
	if errors.Is(err, context.Canceled) {
		// 调用方主动取消：不重投，原样返回。
		return err
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &errcode.Error{
			Code:      errcode.CodeUpstreamTimeout,
			Stage:     ITSMStage,
			DeviceKey: deviceCode,
			Retryable: true,
			Message:   "请求工单服务超时: " + err.Error(),
			Err:       err,
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &errcode.Error{
			Code:      errcode.CodeUpstreamTimeout,
			Stage:     ITSMStage,
			DeviceKey: deviceCode,
			Retryable: true,
			Message:   "请求工单服务超时: " + err.Error(),
			Err:       err,
		}
	}
	return &errcode.Error{
		Code:      errcode.CodeUpstreamUnavailable,
		Stage:     ITSMStage,
		DeviceKey: deviceCode,
		Retryable: true,
		Message:   "连不上工单服务: " + err.Error(),
		Err:       err,
	}
}

// itsmBackoff 退避时长：第 attempt 次重投前的等待（确定性，可复现）。
//
// 走的是共享策略（internal/dispatch/retry.go）：指数增长 + 封顶，抖动量
// 由 (种子, attempt) 哈希出来 —— 同一段失败序列两次运行得到完全相同的
// 退避时刻表，故障能复现、也能交材料。
func itsmBackoff(attempt int) time.Duration {
	return DefaultRetryPolicy().Backoff(attempt)
}

// IsTicketRejected 判断错误是否为「上游拒绝这张工单」。
func IsTicketRejected(err error) bool {
	return errcode.Is(err, errcode.CodeTicketRejected)
}

// IsReceiptMissing 判断错误是否为「回执缺工单号」。
func IsReceiptMissing(err error) bool {
	return errcode.Is(err, errcode.CodeTicketReceiptMissing)
}
