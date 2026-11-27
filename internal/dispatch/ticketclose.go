package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"device-utilization-review/internal/errcode"
)

// TicketClosePath 工单关闭端点路径前缀（资源路径 = TicketClosePath + ticket_no）。
const TicketClosePath = "/api/v1/tickets/"

// CloseTicket 关闭一张工单（撤回路径用）。
//
// 撤回不只是把台账状态退回去 —— 临床科室那边还挂着一张「这台设备疑似
// 闲置」的核查单。不关它，科室会照着单子去查一台其实在正常使用的设备。
//
// 请求体字段（docs/interfaces.md §7.1）：
//
//	close_reason  string  是  关闭原因（撤回原因原文）
//	closed_by     string  是  撤回人
//
// 状态码语义：
//
//	2xx    → 关闭成功
//	409    → 视为成功（这张单已经关过了 —— 撤回重试不重复报错）
//	404    → ENDPOINT_NOT_FOUND，不重试
//	422    → TICKET_REJECTED，不重试
//	401/403 → AUTH_FAILED，不重试
//	5xx / 超时 / 连不上 → 可重试
func (c *ITSMClient) CloseTicket(ctx context.Context, ticketNo, reason string) error {
	no := strings.TrimSpace(ticketNo)
	if no == "" {
		return &errcode.Error{
			Code:      errcode.CodeTicketRequestInvalid,
			Stage:     ITSMStage,
			Retryable: false,
			Message:   "关工单缺工单号",
		}
	}
	if strings.TrimSpace(reason) == "" {
		return &errcode.Error{
			Code:      errcode.CodeAssetRequestInvalid,
			Stage:     ITSMStage,
			DeviceKey: no,
			Retryable: false,
			Message:   "关工单必须写关闭原因：没原因的撤回等于把一条结论悄悄抹掉",
		}
	}
	tok, err := c.token()
	if err != nil {
		return err
	}
	base := strings.TrimRight(strings.TrimSpace(c.opts.BaseURL), "/")
	if base == "" {
		return &errcode.Error{
			Code:      errcode.CodeEndpointNotFound,
			Stage:     ITSMStage,
			DeviceKey: no,
			Retryable: false,
			Message:   "工单服务基址未配置",
		}
	}
	u := base + TicketClosePath + no
	payload, err := json.Marshal(map[string]string{
		"close_reason": strings.TrimSpace(reason),
		"closed_by":    "设备科",
	})
	if err != nil {
		return &errcode.Error{
			Code:      errcode.CodeTicketRequestInvalid,
			Stage:     ITSMStage,
			DeviceKey: no,
			Retryable: false,
			Message:   "组装关工单请求体失败: " + err.Error(),
			Err:       err,
		}
	}

	reqCtx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPatch, u, bytes.NewReader(payload))
	if err != nil {
		return &errcode.Error{
			Code:      errcode.CodeEndpointNotFound,
			Stage:     ITSMStage,
			DeviceKey: no,
			Retryable: false,
			Message:   "构造关工单请求失败: " + err.Error(),
			Err:       err,
		}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("User-Agent", c.opts.UserAgent)
	// 关单也带同一把幂等键：撤回重试不会重复关、也不会误伤别张单。
	httpReq.Header.Set("Idempotency-Key", no)
	if tok != "" {
		httpReq.Header.Set("Authorization", "Bearer "+tok)
	}

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return itsmTransportError(err, no)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, c.opts.MaxBodyBytes+1))
	if err != nil {
		return &errcode.Error{
			Code:      errcode.CodeUpstreamUnavailable,
			Stage:     ITSMStage,
			DeviceKey: no,
			Retryable: true,
			Message:   "读关工单回执失败: " + err.Error(),
			Err:       err,
		}
	}
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusConflict:
		// 已经关过了 —— 撤回重试时按成功处理。
		return nil
	case resp.StatusCode == http.StatusUnprocessableEntity:
		return &errcode.Error{
			Code:      errcode.CodeTicketRejected,
			Stage:     ITSMStage,
			DeviceKey: no,
			Retryable: false,
			Message:   "上游拒绝关闭这张工单（HTTP 422）：" + upstreamReason(body),
		}
	default:
		code, retryable := errcode.ClassifyStatus(resp.StatusCode)
		if code == "" {
			code = errcode.CodeUpstream4xx
			retryable = false
		}
		return &errcode.Error{
			Code:      code,
			Stage:     ITSMStage,
			DeviceKey: no,
			Retryable: retryable,
			Message:   fmt.Sprintf("关工单时上游返回异常状态（HTTP %d）%s", resp.StatusCode, upstreamReason(body)),
		}
	}
}
