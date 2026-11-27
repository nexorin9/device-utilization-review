package dispatch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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

// 资产台账出站回写接缝的常量。
const (
	// AssetStage 台账回写接缝的阶段名（进错误信息）。
	AssetStage = "asset_ledger"
	// AssetsPath 台账端点路径前缀（资源路径 = AssetsPath + asset_no）。
	AssetsPath = "/api/v1/assets/"
	// DefaultAssetTokenEnv 台账令牌的环境变量键名（缺省）。
	DefaultAssetTokenEnv = "ASSET_TOKEN"
	// DefaultAssetTimeout 单次回写的整体超时（含读超时）。
	DefaultAssetTimeout = 10 * time.Second
	// DefaultAssetConnectTimeout 连接超时（TCP 建连阶段）。
	DefaultAssetConnectTimeout = 3 * time.Second
	// DefaultAssetMaxRetries 可重试错误的最大重投次数。
	DefaultAssetMaxRetries = 3
	// DefaultAssetMaxBodyBytes 响应体字节上限（1MB：回执只有几行字）。
	DefaultAssetMaxBodyBytes int64 = 1 << 20
	// DefaultAssetUserAgent 请求标识。
	DefaultAssetUserAgent = "device-utilization-review/1.0"
)

// 台账状态来源：这次状态是谁改的。
//
// 产品与设备科各走一条路，界面上分开显示 —— 设备科一眼能看出「这条是系统
// 建议的还没人拍板」还是「这条是设备科自己改的，别再动它」。
const (
	// StatusSourceProductSuggestion 产品建议：只建议，不推进。
	//
	// 这是本产品写回台账时的**默认**来源。台账五态（在用 / 闲置 / 调拨 /
	// 返修 / 报废）由设备科推进，产品把判定结论写成一条**建议**落进台账，
	// 等设备科拍板。工单文案与状态变更原因里都写明「本条为产品建议」。
	StatusSourceProductSuggestion = "product_suggestion"
	// StatusSourceLedgerAdmin 设备科手工改的：状态由设备科推进，产品不再动它。
	StatusSourceLedgerAdmin = "ledger_admin"
)

// AssetOptions 台账回写客户端的可调参数。
type AssetOptions struct {
	// BaseURL 资产台账服务基址，如 https://asset.医院内部域名。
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

// AssetUpdate 一次台账状态回写的内容。
//
// 字段与 docs/interfaces.md §7 的请求体字段表逐项对齐。
type AssetUpdate struct {
	// AssetNo 权威实体键（台账资产编号）。必填。
	AssetNo string
	// Status 建议的台账状态（在用 / 闲置 / 调拨 / 返修 / 报废）。必填。
	Status string
	// StatusReason 状态变更原因。必填 —— 没有原因的台账改动没人敢认。
	StatusReason string
	// EvidenceRefs 证据行引用。必填。
	EvidenceRefs []string
	// RuleSetVersion 产出该判定的规则集版本。必填。
	RuleSetVersion string
	// StatusSource 状态来源：product_suggestion（产品建议）/ ledger_admin
	//（设备科手工改）。必填。
	StatusSource string
	// IdempotencyKey 幂等键 —— 原样放进 Idempotency-Key 请求头。
	IdempotencyKey string
}

// AssetReceipt 台账回写回执。
type AssetReceipt struct {
	// AssetNo 资产编号。
	AssetNo string
	// Status 远端确认的当前状态。缺失就算回写没落地（见 ParseReceipt）。
	Status string
	// StatusSource 远端记录的这次状态来源。
	StatusSource string
	// UpdatedAt 远端记录的更新时间（可空）。
	UpdatedAt time.Time
}

// AssetSnapshot 远端台账当前状态的一帧快照。
//
// 用途有两个：回写后取回来确认「远端确实写成这样了」，以及 409 冲突时把
// 远端当前状态与本地期望状态并排摆给人看。
type AssetSnapshot struct {
	// AssetNo 资产编号。
	AssetNo string
	// Status 远端当前状态。
	Status string
	// StatusSource 远端记录的这次状态来源。
	StatusSource string
	// UpdatedAt 更新时间。
	UpdatedAt time.Time
}

// AssetWriter 台账回写接口。
//
// 真实实现见 AssetClient；测试可注入替身。
type AssetWriter interface {
	// PatchStatus 回写台账状态并取回回执。
	PatchStatus(ctx context.Context, upd AssetUpdate) (AssetReceipt, error)
	// GetAsset 取远端台账当前状态。
	GetAsset(ctx context.Context, assetNo string) (AssetSnapshot, error)
}

// AssetClient 资产台账客户端，实现 AssetWriter。
//
// 它是本产品主路径的终点之二：**真实协议**（HTTP PATCH + JSON）、
// **真实字段规范**（docs/interfaces.md §7 逐字段对齐）、**真实凭据位**
// （Authorization: Bearer $ASSET_TOKEN，真值只从环境变量读）。
//
// 与 ITSM 客户端同形但语义不同：工单是「新建」，台账是「改状态」——
// 所以要处理 409（别人先改了）、状态取值合法性、以及回执里远端状态是否
// 真写进去了。这些概念在 GET 取数的入站骨架里没有。
type AssetClient struct {
	opts   AssetOptions
	http   *http.Client
	sleep  func(time.Duration)
	policy RetryPolicy
}

// NewAssetClient 建台账客户端。
func NewAssetClient(opts AssetOptions) *AssetClient {
	if opts.TokenEnv == "" {
		opts.TokenEnv = DefaultAssetTokenEnv
	}
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultAssetTimeout
	}
	if opts.ConnectTimeout <= 0 {
		opts.ConnectTimeout = DefaultAssetConnectTimeout
	}
	if opts.MaxRetries < 0 {
		opts.MaxRetries = 0
	}
	// 退避策略：给了就用给的（种子可配），没给按 MaxRetries 拼一份默认的。
	policy := opts.Retry
	if policy.MaxAttempts <= 0 {
		policy.MaxAttempts = opts.MaxRetries + 1
	}
	opts.Retry = policy.Normalized()
	if opts.MaxBodyBytes <= 0 {
		opts.MaxBodyBytes = DefaultAssetMaxBodyBytes
	}
	if opts.UserAgent == "" {
		opts.UserAgent = DefaultAssetUserAgent
	}
	c := &AssetClient{opts: opts, sleep: opts.Sleep, policy: opts.Retry}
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
func (c *AssetClient) Options() AssetOptions { return c.opts }

// PatchStatus 回写台账状态。
//
// 状态码语义（docs/interfaces.md §7）：
//
//	2xx    → 解回执；缺远端状态落 ASSET_RECEIPT_MISSING（可重试）
//	409    → ASSET_WRITE_CONFLICT（不可重试）：台账被他人改动，
//	         错误里带上远端当前状态，供冲突队列并排显示
//	422    → ASSET_REJECTED，不重试（状态取值不在台账五态内等）
//	401/403 → AUTH_FAILED，不重试
//	5xx / 超时 / 连不上 → 可重试，退避后带**同一把**幂等键重投
func (c *AssetClient) PatchStatus(ctx context.Context, upd AssetUpdate) (AssetReceipt, error) {
	if err := validateAssetUpdate(upd); err != nil {
		return AssetReceipt{}, err
	}
	tok, err := c.token()
	if err != nil {
		return AssetReceipt{}, err
	}
	u, err := c.url(upd.AssetNo)
	if err != nil {
		return AssetReceipt{}, err
	}
	payload, err := json.Marshal(buildAssetPayload(upd))
	if err != nil {
		return AssetReceipt{}, &errcode.Error{
			Code:      errcode.CodeAssetRequestInvalid,
			Stage:     AssetStage,
			DeviceKey: upd.AssetNo,
			Retryable: false,
			Message:   "组装台账回写请求体失败: " + err.Error(),
			Err:       err,
		}
	}

	var lastErr error
	for attempt := 0; attempt < c.policy.Attempts(); attempt++ {
		if attempt > 0 {
			c.sleep(c.policy.Backoff(attempt))
		}
		receipt, err := c.do(ctx, u, tok, payload, upd)
		if err == nil {
			return receipt, nil
		}
		lastErr = err
		if !errcode.RetryableOf(err) {
			return AssetReceipt{}, err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return AssetReceipt{}, ctxErr
		}
	}
	return AssetReceipt{}, lastErr
}

// GetAsset 取远端台账当前状态。
//
// 这个 GET 只有两个用途：回写后确认「远端确实写成这样了」，以及 409 冲突时
// 看清远端到底被改成了什么。两条都需要**取回来**而不是假设成功。
func (c *AssetClient) GetAsset(ctx context.Context, assetNo string) (AssetSnapshot, error) {
	if strings.TrimSpace(assetNo) == "" {
		return AssetSnapshot{}, &errcode.Error{
			Code:      errcode.CodeAssetRequestInvalid,
			Stage:     AssetStage,
			Retryable: false,
			Message:   "取台账状态缺资产编号",
		}
	}
	tok, err := c.token()
	if err != nil {
		return AssetSnapshot{}, err
	}
	u, err := c.url(assetNo)
	if err != nil {
		return AssetSnapshot{}, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return AssetSnapshot{}, &errcode.Error{
			Code:      errcode.CodeEndpointNotFound,
			Stage:     AssetStage,
			DeviceKey: assetNo,
			Retryable: false,
			Message:   "构造台账查询请求失败: " + err.Error(),
			Err:       err,
		}
	}
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("User-Agent", c.opts.UserAgent)
	if tok != "" {
		httpReq.Header.Set("Authorization", "Bearer "+tok)
	}

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return AssetSnapshot{}, assetTransportError(err, assetNo)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, c.opts.MaxBodyBytes+1))
	if err != nil {
		return AssetSnapshot{}, &errcode.Error{
			Code:      errcode.CodeUpstreamUnavailable,
			Stage:     AssetStage,
			DeviceKey: assetNo,
			Retryable: true,
			Message:   "读台账响应失败: " + err.Error(),
			Err:       err,
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		code, retryable := errcode.ClassifyStatus(resp.StatusCode)
		if code == "" {
			code = errcode.CodeUpstream4xx
			retryable = false
		}
		return AssetSnapshot{}, &errcode.Error{
			Code:      code,
			Stage:     AssetStage,
			DeviceKey: assetNo,
			Retryable: retryable,
			Message:   fmt.Sprintf("台账接口返回异常状态（HTTP %d）%s", resp.StatusCode, upstreamReason(body)),
		}
	}
	return parseAssetSnapshot(body, assetNo)
}

// token 取凭据真值。
//
// 凭据缺失时返回配置层的结构化错误（CONFIG_MISSING_CREDENTIAL），
// 错误信息里只有环境变量键名，没有真值。
func (c *AssetClient) token() (string, error) {
	if c.opts.TokenProvider == nil {
		return "", &errcode.Error{
			Code:      errcode.CodeConfigMissingCredential,
			Stage:     AssetStage,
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
			Stage:     AssetStage,
			Retryable: false,
			Message:   fmt.Sprintf("环境变量 %s 的取值为空", c.opts.TokenEnv),
		}
	}
	return tok, nil
}

// url 拼出台账端点的完整地址。
func (c *AssetClient) url(assetNo string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(c.opts.BaseURL), "/")
	if base == "" {
		return "", &errcode.Error{
			Code:      errcode.CodeEndpointNotFound,
			Stage:     AssetStage,
			Retryable: false,
			Message:   "资产台账服务基址未配置",
		}
	}
	no := strings.TrimSpace(assetNo)
	if no == "" {
		return "", &errcode.Error{
			Code:      errcode.CodeAssetRequestInvalid,
			Stage:     AssetStage,
			Retryable: false,
			Message:   "台账端点缺资产编号",
		}
	}
	return base + AssetsPath + no, nil
}

// do 发一次 PATCH 并按状态码归类。
func (c *AssetClient) do(ctx context.Context, u, tok string, payload []byte, upd AssetUpdate) (AssetReceipt, error) {
	reqCtx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPatch, u, bytes.NewReader(payload))
	if err != nil {
		return AssetReceipt{}, &errcode.Error{
			Code:      errcode.CodeEndpointNotFound,
			Stage:     AssetStage,
			DeviceKey: upd.AssetNo,
			Retryable: false,
			Message:   "构造台账回写请求失败: " + err.Error(),
			Err:       err,
		}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("User-Agent", c.opts.UserAgent)
	// 幂等键原样传给上游：同一件事重投不会把台账写两次。
	httpReq.Header.Set("Idempotency-Key", upd.IdempotencyKey)
	if tok != "" {
		// 只放真值进请求头，绝不进错误信息与日志。
		httpReq.Header.Set("Authorization", "Bearer "+tok)
	}

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return AssetReceipt{}, assetTransportError(err, upd.AssetNo)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, c.opts.MaxBodyBytes+1))
	if err != nil {
		return AssetReceipt{}, &errcode.Error{
			Code:      errcode.CodeUpstreamUnavailable,
			Stage:     AssetStage,
			DeviceKey: upd.AssetNo,
			Retryable: true,
			Message:   "读台账回执失败: " + err.Error(),
			Err:       err,
		}
	}
	if int64(len(body)) > c.opts.MaxBodyBytes {
		return AssetReceipt{}, &errcode.Error{
			Code:      errcode.CodeBodyTooLarge,
			Stage:     AssetStage,
			DeviceKey: upd.AssetNo,
			Retryable: false,
			Message:   fmt.Sprintf("台账回执超过上限 %d 字节", c.opts.MaxBodyBytes),
		}
	}

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return parseAssetReceipt(body, upd.AssetNo)
	case resp.StatusCode == http.StatusConflict:
		// 409 = 台账被他人改动。本地期望状态与远端当前状态对不上，
		// 这不是重投能解决的 —— 进冲突队列人工裁决。
		remote := parseConflictRemoteStatus(body)
		msg := fmt.Sprintf("台账已被他人改动，本次回写未生效（远端当前状态：%s）", remote)
		return AssetReceipt{}, &errcode.Error{
			Code:      errcode.CodeAssetWriteConflict,
			Stage:     AssetStage,
			DeviceKey: upd.AssetNo,
			Retryable: false,
			Message:   msg,
			Fields:    map[string]string{"remote_status": remote, "expected_status": upd.Status},
		}
	case resp.StatusCode == http.StatusUnprocessableEntity:
		return AssetReceipt{}, &errcode.Error{
			Code:      errcode.CodeAssetRejected,
			Stage:     AssetStage,
			DeviceKey: upd.AssetNo,
			Retryable: false,
			Message:   "上游拒绝这次台账回写（HTTP 422）：" + upstreamReason(body),
		}
	default:
		code, retryable := errcode.ClassifyStatus(resp.StatusCode)
		if code == "" {
			code = errcode.CodeUpstream4xx
			retryable = false
		}
		return AssetReceipt{}, &errcode.Error{
			Code:      code,
			Stage:     AssetStage,
			DeviceKey: upd.AssetNo,
			Retryable: retryable,
			Message:   fmt.Sprintf("台账接口返回异常状态（HTTP %d）%s", resp.StatusCode, upstreamReason(body)),
		}
	}
}

// assetPayload 台账回写请求体。
type assetPayload struct {
	// Status 建议的台账状态。
	Status string `json:"status"`
	// StatusReason 状态变更原因。
	StatusReason string `json:"status_reason"`
	// EvidenceRefs 证据行引用。
	EvidenceRefs []string `json:"evidence_refs"`
	// RuleSetVersion 产出该判定的规则集版本。
	RuleSetVersion string `json:"rule_set_version"`
	// StatusSource 状态来源：product_suggestion / ledger_admin。
	StatusSource string `json:"status_source"`
}

// buildAssetPayload 组装台账回写请求体。
func buildAssetPayload(upd AssetUpdate) assetPayload {
	return assetPayload{
		Status:         strings.TrimSpace(upd.Status),
		StatusReason:   strings.TrimSpace(upd.StatusReason),
		EvidenceRefs:   upd.EvidenceRefs,
		RuleSetVersion: strings.TrimSpace(upd.RuleSetVersion),
		StatusSource:   strings.TrimSpace(upd.StatusSource),
	}
}

// assetResponse 台账接口的响应体。
type assetResponse struct {
	// AssetNo 资产编号。
	AssetNo string `json:"asset_no"`
	// Status 当前状态。
	Status string `json:"status"`
	// StatusSource 这次状态是谁改的。
	StatusSource string `json:"status_source"`
	// UpdatedAt 更新时间（可空）。
	UpdatedAt string `json:"updated_at"`
	// Message 上游给的说明（可空）。
	Message string `json:"message"`
	// Error 上游给的错误说明（可空）。
	Error string `json:"error"`
	// Reason 上游给的拒绝原因（可空）。
	Reason string `json:"reason"`
	// CurrentStatus 冲突响应里的远端当前状态（部分实现放在这个键上）。
	CurrentStatus string `json:"current_status"`
}

// parseAssetReceipt 解台账回写回执。
//
// 回执里没有远端状态就是「写是写了，但不知道写成什么样了」—— 落
// ASSET_RECEIPT_MISSING（可重试：带同一把幂等键重投，上游不会写两次）。
func parseAssetReceipt(body []byte, assetNo string) (AssetReceipt, error) {
	var resp assetResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return AssetReceipt{}, &errcode.Error{
			Code:      errcode.CodePayloadInvalid,
			Stage:     AssetStage,
			DeviceKey: assetNo,
			Retryable: false,
			Message:   "台账回执不是合法 JSON: " + err.Error(),
			Err:       err,
		}
	}
	if strings.TrimSpace(resp.Status) == "" {
		return AssetReceipt{}, &errcode.Error{
			Code:      errcode.CodeAssetReceiptMissing,
			Stage:     AssetStage,
			DeviceKey: assetNo,
			Retryable: true,
			Message:   "台账回执里没有远端状态，不算回写成功：" + upstreamReason(body),
		}
	}
	receipt := AssetReceipt{
		AssetNo:      assetNo,
		Status:       strings.TrimSpace(resp.Status),
		StatusSource: strings.TrimSpace(resp.StatusSource),
	}
	if strings.TrimSpace(resp.AssetNo) != "" {
		receipt.AssetNo = strings.TrimSpace(resp.AssetNo)
	}
	if strings.TrimSpace(resp.UpdatedAt) != "" {
		if t, err := parseTicketTime(resp.UpdatedAt); err == nil {
			receipt.UpdatedAt = t
		}
	}
	return receipt, nil
}

// parseAssetSnapshot 解远端台账快照。
func parseAssetSnapshot(body []byte, assetNo string) (AssetSnapshot, error) {
	var resp assetResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return AssetSnapshot{}, &errcode.Error{
			Code:      errcode.CodePayloadInvalid,
			Stage:     AssetStage,
			DeviceKey: assetNo,
			Retryable: false,
			Message:   "台账响应不是合法 JSON: " + err.Error(),
			Err:       err,
		}
	}
	if strings.TrimSpace(resp.Status) == "" {
		return AssetSnapshot{}, &errcode.Error{
			Code:      errcode.CodePayloadInvalid,
			Stage:     AssetStage,
			DeviceKey: assetNo,
			Retryable: false,
			Message:   "台账响应里没有当前状态",
		}
	}
	snap := AssetSnapshot{
		AssetNo:      assetNo,
		Status:       strings.TrimSpace(resp.Status),
		StatusSource: strings.TrimSpace(resp.StatusSource),
	}
	if strings.TrimSpace(resp.AssetNo) != "" {
		snap.AssetNo = strings.TrimSpace(resp.AssetNo)
	}
	if strings.TrimSpace(resp.UpdatedAt) != "" {
		if t, err := parseTicketTime(resp.UpdatedAt); err == nil {
			snap.UpdatedAt = t
		}
	}
	return snap, nil
}

// parseConflictRemoteStatus 从 409 响应体里取远端当前状态。
//
// 取不到就明说「未知」—— 不能拿空字符串冒充「远端状态是空」。
func parseConflictRemoteStatus(body []byte) string {
	var resp assetResponse
	if err := json.Unmarshal(body, &resp); err == nil {
		for _, s := range []string{resp.CurrentStatus, resp.Status} {
			if strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return "未知"
}

// validateAssetUpdate 校验台账回写请求体的必填字段。
//
// 字段规范见 docs/interfaces.md §7：缺一项就不发请求 —— 发了也是被上游
// 拒，还会在失败记录里留下一条看不懂的 422。
func validateAssetUpdate(upd AssetUpdate) error {
	missing := make([]string, 0, 8)
	if strings.TrimSpace(upd.AssetNo) == "" {
		missing = append(missing, "asset_no")
	}
	if strings.TrimSpace(upd.Status) == "" {
		missing = append(missing, "status")
	}
	if strings.TrimSpace(upd.StatusReason) == "" {
		missing = append(missing, "status_reason")
	}
	if strings.TrimSpace(upd.RuleSetVersion) == "" {
		missing = append(missing, "rule_set_version")
	}
	if strings.TrimSpace(upd.StatusSource) == "" {
		missing = append(missing, "status_source")
	}
	if len(upd.EvidenceRefs) == 0 {
		missing = append(missing, "evidence_refs")
	}
	if strings.TrimSpace(upd.IdempotencyKey) == "" {
		missing = append(missing, "Idempotency-Key")
	}
	if len(missing) > 0 {
		return &errcode.Error{
			Code:      errcode.CodeAssetRequestInvalid,
			Stage:     AssetStage,
			DeviceKey: upd.AssetNo,
			Retryable: false,
			Message:   "台账回写请求体缺必填字段：" + strings.Join(missing, "、"),
		}
	}
	return nil
}

// AssetIdempotencyKey 算台账回写的幂等键：
// sha256(device_code|rule_id|window_start|window_end|status_source|status)。
//
// 比工单那一把多两个字段（状态来源与目标状态），因为台账回写与派工单是
// **两件事**：同一台设备同一规则同一窗口可以先派一张单、再回写台账、后来
// 又撤回 —— 这三次写的目标状态各不相同，用同一把键会让上游把后两次当重复
// 请求直接吞掉，撤回就回不去了。
//
// 状态来源也进键：产品建议（product_suggestion）与设备科手工改
// （ledger_admin）是两条路，混在一把键里会出现「设备科自己改的台账，被
// 产品当成重复请求忽略掉」。
func AssetIdempotencyKey(in KeyInput, statusSource, status string) (string, error) {
	base, err := IdempotencyKey(in)
	if err != nil {
		return "", err
	}
	raw := strings.Join([]string{
		base,
		strings.TrimSpace(statusSource),
		strings.TrimSpace(status),
	}, "|")
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:]), nil
}

// assetTransportError 把传输层错误归类：超时与连不上可重试，其余不重试。
func assetTransportError(err error, assetNo string) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &errcode.Error{
			Code:      errcode.CodeUpstreamTimeout,
			Stage:     AssetStage,
			DeviceKey: assetNo,
			Retryable: true,
			Message:   "请求台账接口超时: " + err.Error(),
			Err:       err,
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &errcode.Error{
			Code:      errcode.CodeUpstreamTimeout,
			Stage:     AssetStage,
			DeviceKey: assetNo,
			Retryable: true,
			Message:   "请求台账接口超时: " + err.Error(),
			Err:       err,
		}
	}
	return &errcode.Error{
		Code:      errcode.CodeUpstreamUnavailable,
		Stage:     AssetStage,
		DeviceKey: assetNo,
		Retryable: true,
		Message:   "连不上台账接口: " + err.Error(),
		Err:       err,
	}
}

// assetBackoff 退避时长：第 attempt 次重投前的等待（确定性，可复现）。
//
// 与工单那条走同一份共享策略（internal/dispatch/retry.go）：指数增长 +
// 封顶 + 由 (种子, attempt) 哈希出的可复现抖动。
func assetBackoff(attempt int) time.Duration {
	return DefaultRetryPolicy().Backoff(attempt)
}

// IsAssetConflict 判断错误是否为「台账被他人改动」。
func IsAssetConflict(err error) bool {
	return errcode.Is(err, errcode.CodeAssetWriteConflict)
}

// IsAssetRejected 判断错误是否为「上游拒绝这次台账回写」。
func IsAssetRejected(err error) bool {
	return errcode.Is(err, errcode.CodeAssetRejected)
}

// IsAssetReceiptMissing 判断错误是否为「回执缺远端状态」。
func IsAssetReceiptMissing(err error) bool {
	return errcode.Is(err, errcode.CodeAssetReceiptMissing)
}

// ConflictRemoteStatus 从 409 错误里取远端当前状态（取不到返回空串）。
func ConflictRemoteStatus(err error) string {
	var e *errcode.Error
	if !errors.As(err, &e) {
		return ""
	}
	return e.Fields["remote_status"]
}

// ConflictExpectedStatus 从 409 错误里取本地期望状态（取不到返回空串）。
func ConflictExpectedStatus(err error) string {
	var e *errcode.Error
	if !errors.As(err, &e) {
		return ""
	}
	return e.Fields["expected_status"]
}
