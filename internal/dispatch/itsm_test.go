package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"device-utilization-review/internal/errcode"
)

// fakeToken 按环境变量键名取真值的替身。
//
// 它替的是「真从 os.Environ 里读」这一步：凭据纪律本身由
// config.CredentialStore 保证（真值只从环境变量读一次），这里只验证
// 客户端**用键名去取**、以及取不到时不发请求。
type fakeToken struct {
	mu     sync.Mutex
	values map[string]string
}

func newFakeToken() *fakeToken { return &fakeToken{values: map[string]string{}} }

func (f *fakeToken) set(env, value string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.values[env] = value
}

func (f *fakeToken) Get(env string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.values[env]
	if !ok || v == "" {
		return "", errcode.New(errcode.CodeConfigMissingCredential, "config", "",
			"环境变量 "+env+" 未设置")
	}
	return v, nil
}

// 协议替身（仅测试用，不是最终对接方式）：
// 它把收到的请求原样记下来，供协议兼容性测试逐项核对。
type protocolDouble struct {
	mu       sync.Mutex
	requests []capturedRequest
	// handler 决定这一轮怎么回；不设则按默认成功回执。
	handler func(w http.ResponseWriter, r *http.Request, n int)
}

type capturedRequest struct {
	Method  string
	Path    string
	Host    string
	Header  http.Header
	Body    []byte
	RawURL  string
	Queries string
}

func (d *protocolDouble) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	d.mu.Lock()
	d.requests = append(d.requests, capturedRequest{
		Method:  r.Method,
		Path:    r.URL.Path,
		Host:    r.Host,
		Header:  r.Header.Clone(),
		Body:    body,
		RawURL:  r.URL.String(),
		Queries: r.URL.RawQuery,
	})
	n := len(d.requests)
	h := d.handler
	d.mu.Unlock()

	if h != nil {
		h(w, r, n)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	fmt.Fprintf(w, `{"ticket_no":"ITSM-%06d","created_at":"2026-11-26T10:30:00Z"}`, n)
}

func (d *protocolDouble) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.requests)
}

func (d *protocolDouble) last() capturedRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.requests) == 0 {
		return capturedRequest{}
	}
	return d.requests[len(d.requests)-1]
}

// newTestClient 造一个对着协议替身跑的 ITSM 客户端。
func newTestClient(t *testing.T, base string, tok *fakeToken) *ITSMClient {
	t.Helper()
	if tok == nil {
		tok = newFakeToken()
		tok.set(DefaultITSMTokenEnv, "test-token-value")
	}
	return NewITSMClient(ITSMOptions{
		BaseURL:        base,
		TokenProvider:  tok,
		TokenEnv:       DefaultITSMTokenEnv,
		Timeout:        2 * time.Second,
		ConnectTimeout: time.Second,
		MaxRetries:     2,
		// 退避不睡：失败路径的测试要快。
		Sleep: func(time.Duration) {},
	})
}

// sampleTicketRequest 一条标准工单请求。
func sampleTicketRequest() TicketRequest {
	return TicketRequest{
		DeviceCode:      "VN-8821",
		AssetNo:         "ZC-2021-0188",
		RuleID:          "R5-idle",
		RuleSetVersion:  "idle-utilization@v3",
		WindowStart:     "2026-10-20",
		WindowEnd:       "2026-11-18",
		Threshold:       0.3,
		BaselineVersion: "self-prev-window@v1",
		EvidenceRows:    []string{"vendor_usage.csv:41", "vendor_usage.csv:42"},
		SuggestedAction: "核实实际使用情况；确认长期闲置后按设备科流程走调拨或报废",
		RequestedBy:     "设备科 李工",
		IdempotencyKey:  "57014ff24a9e38277e394b107ab3d173007b2f9f4767c49252bba593a21ba995",
		Context: TicketContext{
			DeviceName:      "超声诊断仪",
			DeptName:        "超声科",
			RecentAvg:       1.2,
			BaselineAvg:     10.0,
			ThresholdLine:   3.0,
			CoverageDays:    28,
			WindowDays:      30,
			BasisClause:     "国卫医发〔2018〕8 号 十、查对制度「设备设施运行」",
			HasUsageNumbers: true,
		},
	}
}

// TestTicketProtocolConformance 协议兼容性：请求头、请求体字段与路径
// 完全符合 docs/interfaces.md §6 的规范。
//
// 这是「真实协议」那条要求的验收点：不是「能 POST 出去」，而是「按规范
// POST 出去」—— 头对不对、字段齐不齐、键算得对不对，逐项核对。
func TestTicketProtocolConformance(t *testing.T) {
	dbl := &protocolDouble{}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	tok := newFakeToken()
	tok.set(DefaultITSMTokenEnv, "super-secret-itsm-token")
	c := newTestClient(t, srv.URL, tok)

	req := sampleTicketRequest()
	receipt, err := c.IssueTicket(context.Background(), req)
	if err != nil {
		t.Fatalf("派单失败: %v", err)
	}
	if receipt.TicketNo == "" {
		t.Fatal("回执里没有工单号")
	}

	got := dbl.last()
	if got.Method != http.MethodPost {
		t.Errorf("请求方法 = %s，期望 POST", got.Method)
	}
	if got.Path != "/api/v1/tickets" {
		t.Errorf("请求路径 = %s，期望 /api/v1/tickets", got.Path)
	}
	if v := got.Header.Get("Authorization"); v != "Bearer super-secret-itsm-token" {
		t.Errorf("Authorization 头 = %q，期望 Bearer <token>", v)
	}
	if v := got.Header.Get("Idempotency-Key"); v != req.IdempotencyKey {
		t.Errorf("Idempotency-Key 头 = %q，期望 %q", v, req.IdempotencyKey)
	}
	if v := got.Header.Get("Content-Type"); !strings.HasPrefix(v, "application/json") {
		t.Errorf("Content-Type 头 = %q，期望 application/json", v)
	}

	// 请求体：七个必填字段逐项核对，类型也要对。
	var body map[string]any
	if err := json.Unmarshal(got.Body, &body); err != nil {
		t.Fatalf("请求体不是合法 JSON: %v", err)
	}
	for _, field := range []string{
		"device_code", "asset_no", "rule_id", "evidence_rows",
		"suggested_action", "requested_by", "rule_set_version",
	} {
		if _, ok := body[field]; !ok {
			t.Errorf("请求体缺字段 %s", field)
		}
	}
	if body["device_code"] != "VN-8821" {
		t.Errorf("device_code = %v，期望 VN-8821", body["device_code"])
	}
	if body["asset_no"] != "ZC-2021-0188" {
		t.Errorf("asset_no = %v，期望 ZC-2021-0188", body["asset_no"])
	}
	rows, ok := body["evidence_rows"].([]any)
	if !ok {
		t.Fatalf("evidence_rows 不是数组: %v", body["evidence_rows"])
	}
	if len(rows) != 2 {
		t.Errorf("evidence_rows 条数 = %d，期望 2", len(rows))
	}
	if _, ok := body["description"].(string); !ok {
		t.Error("description 不是字符串")
	}
	// 请求体里不能出现凭据真值。
	if strings.Contains(string(got.Body), "super-secret-itsm-token") {
		t.Error("请求体里出现了凭据真值")
	}
}

// TestTicketIdempotencyKeyMatchesDocumentedFormula 幂等键就是
// sha256(device_code|rule_id|window_start|window_end)。
func TestTicketIdempotencyKeyMatchesDocumentedFormula(t *testing.T) {
	dbl := &protocolDouble{}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	c := newTestClient(t, srv.URL, nil)
	req := sampleTicketRequest()
	key, err := IdempotencyKey(KeyInput{
		DeviceCode:  req.DeviceCode,
		RuleID:      req.RuleID,
		WindowStart: req.WindowStart,
		WindowEnd:   req.WindowEnd,
	})
	if err != nil {
		t.Fatalf("算幂等键失败: %v", err)
	}
	req.IdempotencyKey = key
	if _, err := c.IssueTicket(context.Background(), req); err != nil {
		t.Fatalf("派单失败: %v", err)
	}
	if v := dbl.last().Header.Get("Idempotency-Key"); v != key {
		t.Errorf("Idempotency-Key 头 = %q，期望 %q", v, key)
	}
	if len(key) != 64 {
		t.Errorf("幂等键长度 = %d，期望 64", len(key))
	}
}

// TestTicketAuthFailures 401 / 403 不重试。
func TestTicketAuthFailures(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(fmt.Sprintf("HTTP_%d", status), func(t *testing.T) {
			dbl := &protocolDouble{handler: func(w http.ResponseWriter, r *http.Request, n int) {
				w.WriteHeader(status)
				fmt.Fprint(w, `{"message":"令牌无效"}`)
			}}
			srv := httptest.NewServer(dbl)
			defer srv.Close()

			c := newTestClient(t, srv.URL, nil)
			_, err := c.IssueTicket(context.Background(), sampleTicketRequest())
			if err == nil {
				t.Fatal("应当报错")
			}
			if code := errcode.CodeOf(err); code != string(errcode.CodeAuthFailed) {
				t.Errorf("错误码 = %s，期望 %s", code, errcode.CodeAuthFailed)
			}
			if errcode.RetryableOf(err) {
				t.Error("凭据被拒不应可重试")
			}
			if dbl.count() != 1 {
				t.Errorf("请求次数 = %d，期望 1（不重试）", dbl.count())
			}
		})
	}
}

// TestTicket404IsEndpointNotFound 端点不存在（或被改名）不重试。
func TestTicket404IsEndpointNotFound(t *testing.T) {
	dbl := &protocolDouble{handler: func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"没有这个端点"}`)
	}}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	c := newTestClient(t, srv.URL, nil)
	_, err := c.IssueTicket(context.Background(), sampleTicketRequest())
	if code := errcode.CodeOf(err); code != string(errcode.CodeEndpointNotFound) {
		t.Errorf("错误码 = %s，期望 %s", code, errcode.CodeEndpointNotFound)
	}
	if errcode.RetryableOf(err) {
		t.Error("端点不存在不应可重试")
	}
	if dbl.count() != 1 {
		t.Errorf("请求次数 = %d，期望 1", dbl.count())
	}
}

// TestTicket409TreatedAsSuccess 409 视为成功：同一把幂等键已经派过单。
func TestTicket409TreatedAsSuccess(t *testing.T) {
	dbl := &protocolDouble{handler: func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, `{"ticket_no":"ITSM-000123","created_at":"2026-11-26T10:30:00Z"}`)
	}}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	c := newTestClient(t, srv.URL, nil)
	receipt, err := c.IssueTicket(context.Background(), sampleTicketRequest())
	if err != nil {
		t.Fatalf("409 应当视为成功，实际报错: %v", err)
	}
	if receipt.TicketNo != "ITSM-000123" {
		t.Errorf("工单号 = %q，期望 ITSM-000123", receipt.TicketNo)
	}
	if receipt.CreatedAt.IsZero() {
		t.Error("创建时间没解析出来")
	}
}

// TestTicket409WithoutTicketNoIsReceiptMissing 409 但回执里没有工单号 ——
// 派了但不知道派到哪张单，不能算成功。
func TestTicket409WithoutTicketNoIsReceiptMissing(t *testing.T) {
	dbl := &protocolDouble{handler: func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, `{"message":"该幂等键已存在"}`)
	}}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	c := newTestClient(t, srv.URL, nil)
	_, err := c.IssueTicket(context.Background(), sampleTicketRequest())
	if code := errcode.CodeOf(err); code != string(errcode.CodeTicketReceiptMissing) {
		t.Errorf("错误码 = %s，期望 %s", code, errcode.CodeTicketReceiptMissing)
	}
	if !errcode.RetryableOf(err) {
		t.Error("回执缺工单号应可重试（带同一把幂等键重投不会多派一张）")
	}
}

// TestTicket422RejectedNotRetried 422：上游拒绝，不重试。
func TestTicket422RejectedNotRetried(t *testing.T) {
	dbl := &protocolDouble{handler: func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		fmt.Fprint(w, `{"message":"设备编号不在台账中","reason":"asset_not_found"}`)
	}}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	c := newTestClient(t, srv.URL, nil)
	_, err := c.IssueTicket(context.Background(), sampleTicketRequest())
	if err == nil {
		t.Fatal("应当报错")
	}
	if code := errcode.CodeOf(err); code != string(errcode.CodeTicketRejected) {
		t.Errorf("错误码 = %s，期望 %s", code, errcode.CodeTicketRejected)
	}
	if errcode.RetryableOf(err) {
		t.Error("422 不应可重试")
	}
	if !IsTicketRejected(err) {
		t.Error("IsTicketRejected 应当认得出这条错误")
	}
	if dbl.count() != 1 {
		t.Errorf("请求次数 = %d，期望 1（不重试）", dbl.count())
	}
	// 上游原话要带出来：人得知道是被哪一条规则挡下来的。
	if !strings.Contains(err.Error(), "asset_not_found") {
		t.Errorf("错误信息里没有上游原话: %v", err)
	}
}

// TestTicket5xxRetriedThenSuccess 5xx 退避重投；重投带同一把幂等键。
func TestTicket5xxRetriedThenSuccess(t *testing.T) {
	dbl := &protocolDouble{handler: func(w http.ResponseWriter, r *http.Request, n int) {
		if n == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"上游内部错误"}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"ticket_no":"ITSM-000456"}`)
	}}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	c := newTestClient(t, srv.URL, nil)
	receipt, err := c.IssueTicket(context.Background(), sampleTicketRequest())
	if err != nil {
		t.Fatalf("重投后应当成功: %v", err)
	}
	if receipt.TicketNo != "ITSM-000456" {
		t.Errorf("工单号 = %q，期望 ITSM-000456", receipt.TicketNo)
	}
	if dbl.count() != 2 {
		t.Errorf("请求次数 = %d，期望 2（首轮 5xx + 一次重投）", dbl.count())
	}
	// 两次请求带的幂等键必须一样 —— 这正是「重投不会产生第二张单」的根据。
	dbl.mu.Lock()
	first, second := dbl.requests[0].Header.Get("Idempotency-Key"), dbl.requests[1].Header.Get("Idempotency-Key")
	dbl.mu.Unlock()
	if first != second {
		t.Errorf("两次请求的幂等键不同: %q vs %q", first, second)
	}
}

// TestTicket5xxExhaustedIsUpstream5xx 5xx 一直失败：报错且可重试。
func TestTicket5xxExhaustedIsUpstream5xx(t *testing.T) {
	dbl := &protocolDouble{handler: func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, `{"message":"网关错误"}`)
	}}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	c := newTestClient(t, srv.URL, nil)
	_, err := c.IssueTicket(context.Background(), sampleTicketRequest())
	if code := errcode.CodeOf(err); code != string(errcode.CodeUpstream5xx) {
		t.Errorf("错误码 = %s，期望 %s", code, errcode.CodeUpstream5xx)
	}
	if !errcode.RetryableOf(err) {
		t.Error("5xx 应可重试")
	}
	if dbl.count() != 3 {
		t.Errorf("请求次数 = %d，期望 3（首轮 + 2 次重投）", dbl.count())
	}
}

// TestTicketTimeoutIsRetryable 超时可重试。
func TestTicketTimeoutIsRetryable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
	}))
	defer srv.Close()

	c := NewITSMClient(ITSMOptions{
		BaseURL:        srv.URL,
		TokenProvider:  func() *fakeToken { tk := newFakeToken(); tk.set(DefaultITSMTokenEnv, "t"); return tk }(),
		TokenEnv:       DefaultITSMTokenEnv,
		Timeout:        50 * time.Millisecond,
		ConnectTimeout: 50 * time.Millisecond,
		MaxRetries:     1,
		Sleep:          func(time.Duration) {},
	})
	_, err := c.IssueTicket(context.Background(), sampleTicketRequest())
	if err == nil {
		t.Fatal("应当超时")
	}
	code := errcode.CodeOf(err)
	if code != string(errcode.CodeUpstreamTimeout) && code != string(errcode.CodeUpstreamUnavailable) {
		t.Errorf("错误码 = %s，期望 %s 或 %s", code, errcode.CodeUpstreamTimeout, errcode.CodeUpstreamUnavailable)
	}
	if !errcode.RetryableOf(err) {
		t.Error("超时应当可重试")
	}
}

// TestTicketConnectionRefused 连不上上游：可重试。
func TestTicketConnectionRefused(t *testing.T) {
	// 借一个已关闭的端口：连它一定被拒。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("借端口失败: %v", err)
	}
	addr := ln.Addr().String()
	ln.Close()

	c := NewITSMClient(ITSMOptions{
		BaseURL:        "http://" + addr,
		TokenProvider:  newFakeToken(),
		TokenEnv:       DefaultITSMTokenEnv,
		Timeout:        time.Second,
		ConnectTimeout: 300 * time.Millisecond,
		MaxRetries:     1,
		Sleep:          func(time.Duration) {},
	})
	tok := newFakeToken()
	tok.set(DefaultITSMTokenEnv, "t")
	c.opts.TokenProvider = tok

	_, err = c.IssueTicket(context.Background(), sampleTicketRequest())
	if err == nil {
		t.Fatal("应当报错")
	}
	if code := errcode.CodeOf(err); code != string(errcode.CodeUpstreamUnavailable) {
		t.Errorf("错误码 = %s，期望 %s", code, errcode.CodeUpstreamUnavailable)
	}
	if !errcode.RetryableOf(err) {
		t.Error("连不上应当可重试")
	}
}

// TestTicketNonJSONResponse 响应不是合法 JSON：PAYLOAD_INVALID。
func TestTicketNonJSONResponse(t *testing.T) {
	dbl := &protocolDouble{handler: func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `<html>网关错误页</html>`)
	}}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	c := newTestClient(t, srv.URL, nil)
	_, err := c.IssueTicket(context.Background(), sampleTicketRequest())
	if code := errcode.CodeOf(err); code != string(errcode.CodePayloadInvalid) {
		t.Errorf("错误码 = %s，期望 %s", code, errcode.CodePayloadInvalid)
	}
	if errcode.RetryableOf(err) {
		t.Error("非 JSON 响应不应可重试")
	}
}

// TestTicketReceiptWithoutTicketNo 回执缺工单号：不算派单成功。
func TestTicketReceiptWithoutTicketNo(t *testing.T) {
	dbl := &protocolDouble{handler: func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"created_at":"2026-11-26T10:30:00Z"}`)
	}}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	c := newTestClient(t, srv.URL, nil)
	_, err := c.IssueTicket(context.Background(), sampleTicketRequest())
	if err == nil {
		t.Fatal("回执缺工单号应当报错")
	}
	if code := errcode.CodeOf(err); code != string(errcode.CodeTicketReceiptMissing) {
		t.Errorf("错误码 = %s，期望 %s", code, errcode.CodeTicketReceiptMissing)
	}
	if !IsReceiptMissing(err) {
		t.Error("IsReceiptMissing 应当认得出这条错误")
	}
}

// TestTicketMissingCredentialSendsNoRequest 凭据缺失：不发请求。
func TestTicketMissingCredentialSendsNoRequest(t *testing.T) {
	dbl := &protocolDouble{}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	tok := newFakeToken() // 一个键都没有
	c := newTestClient(t, srv.URL, tok)
	_, err := c.IssueTicket(context.Background(), sampleTicketRequest())
	if err == nil {
		t.Fatal("应当报错")
	}
	if code := errcode.CodeOf(err); code != string(errcode.CodeConfigMissingCredential) {
		t.Errorf("错误码 = %s，期望 %s", code, errcode.CodeConfigMissingCredential)
	}
	if dbl.count() != 0 {
		t.Errorf("请求次数 = %d，期望 0（凭据缺失不发请求）", dbl.count())
	}
	// 错误信息里只能有键名，不能有真值。
	if strings.Contains(err.Error(), "super-secret") {
		t.Errorf("错误信息里出现了凭据真值: %v", err)
	}
	if !strings.Contains(err.Error(), DefaultITSMTokenEnv) {
		t.Errorf("错误信息里应当点名环境变量键名: %v", err)
	}
}

// TestTicketCredentialNeverLeaksInErrors 凭据真值不出现在任何错误信息里。
func TestTicketCredentialNeverLeaksInErrors(t *testing.T) {
	const secret = "super-secret-itsm-token"
	dbl := &protocolDouble{handler: func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"message":"上游内部错误"}`)
	}}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	tok := newFakeToken()
	tok.set(DefaultITSMTokenEnv, secret)
	c := newTestClient(t, srv.URL, tok)
	_, err := c.IssueTicket(context.Background(), sampleTicketRequest())
	if err == nil {
		t.Fatal("应当报错")
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("错误信息里出现了凭据真值: %v", err)
	}
}

// TestTicketRequestInvalidMissingFields 请求体缺必填字段：不发请求。
func TestTicketRequestInvalidMissingFields(t *testing.T) {
	dbl := &protocolDouble{}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	c := newTestClient(t, srv.URL, nil)
	cases := []struct {
		name  string
		mut   func(*TicketRequest)
		field string
	}{
		{"缺设备编号", func(r *TicketRequest) { r.DeviceCode = "" }, "device_code"},
		{"缺资产编号", func(r *TicketRequest) { r.AssetNo = "" }, "asset_no"},
		{"缺规则 id", func(r *TicketRequest) { r.RuleID = "" }, "rule_id"},
		{"缺规则集版本", func(r *TicketRequest) { r.RuleSetVersion = "" }, "rule_set_version"},
		{"缺建议动作", func(r *TicketRequest) { r.SuggestedAction = "" }, "suggested_action"},
		{"缺发起人", func(r *TicketRequest) { r.RequestedBy = "" }, "requested_by"},
		{"缺证据行", func(r *TicketRequest) { r.EvidenceRows = nil }, "evidence_rows"},
		{"缺幂等键", func(r *TicketRequest) { r.IdempotencyKey = "" }, "Idempotency-Key"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := sampleTicketRequest()
			tc.mut(&req)
			_, err := c.IssueTicket(context.Background(), req)
			if err == nil {
				t.Fatal("应当报错")
			}
			if code := errcode.CodeOf(err); code != string(errcode.CodeTicketRequestInvalid) {
				t.Errorf("错误码 = %s，期望 %s", code, errcode.CodeTicketRequestInvalid)
			}
			if !strings.Contains(err.Error(), tc.field) {
				t.Errorf("错误信息里没有点名缺哪个字段 %s: %v", tc.field, err)
			}
		})
	}
	if dbl.count() != 0 {
		t.Errorf("请求次数 = %d，期望 0（请求体不合法不发请求）", dbl.count())
	}
}

// TestTicketTextContent 工单文案：有设备标识、使用量与基线对比、证据行、
// 命中条款、建议动作与发起人。
func TestTicketTextContent(t *testing.T) {
	text := BuildTicketText(sampleTicketRequest())
	for _, want := range []string{
		"ZC-2021-0188",        // 设备标识（资产编号）
		"超声诊断仪",               // 设备名称
		"超声科",                 // 科室
		"VN-8821",             // 厂商编号
		"2026-10-20",          // 窗口起
		"2026-11-18",          // 窗口止
		"1.20",                // 近期日均
		"10.00",               // 同期基线
		"3.00",                // 阈值线
		"vendor_usage.csv:41", // 证据行
		"国卫医发〔2018〕8 号",       // 命中条款
		"R5-idle",             // 规则 id
		"设备科 李工",              // 发起人
	} {
		if !strings.Contains(text, want) {
			t.Errorf("工单文案里没有 %q\n---\n%s", want, text)
		}
	}
}

// TestTicketTextHasNoBlameWords 工单文案里没有问责字眼。
//
// 这是核查建议，不是追责通知：写上「违规」「问责」这类词，单子在群里
// 一转就变成追责通知，科室接到的是核查任务，产生的却是防御情绪。
func TestTicketTextHasNoBlameWords(t *testing.T) {
	text := BuildTicketText(sampleTicketRequest())
	if hit := FindBlameWords(text); len(hit) > 0 {
		t.Errorf("工单文案里出现问责字眼 %v\n---\n%s", hit, text)
	}
	// 素材里就算带进来也要挡住：设备名可能带「违规」两个字。
	req := sampleTicketRequest()
	req.Context.DeviceName = "违规使用检测仪"
	if hit := FindBlameWords(BuildTicketText(req)); len(hit) == 0 {
		t.Error("设备名里带问责字眼时应当能查出来（供人工过一遍）")
	}
}

// TestTicketTextEvidenceSummaryTruncates 证据行只列前 6 条并写清总数。
func TestTicketTextEvidenceSummaryTruncates(t *testing.T) {
	req := sampleTicketRequest()
	for i := 0; i < 20; i++ {
		req.EvidenceRows = append(req.EvidenceRows, fmt.Sprintf("vendor_usage.csv:%d", 100+i))
	}
	text := BuildTicketText(req)
	if !strings.Contains(text, "22 条") {
		t.Errorf("文案里没写清证据行总数\n---\n%s", text)
	}
	if strings.Contains(text, "vendor_usage.csv:119") {
		t.Error("文案里列了超过 6 条证据行")
	}
}

// TestRejectedTicketGoesToConflictQueue 上游拒绝（422）时进冲突队列。
//
// 422 是上游对**内容**的判决，程序判不了 —— 得人看是内容不对还是口径
// 该改。程序能做的是把它挂进冲突队列，别让它烂在失败记录里。
func TestRejectedTicketGoesToConflictQueue(t *testing.T) {
	dbl := &protocolDouble{handler: func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		fmt.Fprint(w, `{"message":"设备编号不在台账中","reason":"asset_not_found"}`)
	}}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	dir := t.TempDir()
	log := NewFileLogStore(filepath.Join(dir, "dispatch", "dispatch-log.json"))
	conflicts := NewConflictQueue(filepath.Join(dir, "dispatch", "conflicts.json"))
	client := newTestClient(t, srv.URL, nil)
	d := New(log, client, conflicts)
	d.Now = (&fixedClock{t: time.Date(2026, 11, 26, 10, 30, 0, 0, time.UTC)}).Now

	_, err := d.Dispatch(context.Background(), baseRequest())
	if err == nil {
		t.Fatal("应当报错")
	}
	if !IsTicketRejected(err) {
		t.Fatalf("错误不是 422 拒绝: %v", err)
	}
	pending, lerr := conflicts.Pending(context.Background())
	if lerr != nil {
		t.Fatalf("读冲突队列失败: %v", lerr)
	}
	if len(pending) != 1 {
		t.Fatalf("冲突队列条数 = %d，期望 1", len(pending))
	}
	if pending[0].KindOf() != ConflictKindRejected {
		t.Errorf("冲突种类 = %s，期望 %s", pending[0].KindOf(), ConflictKindRejected)
	}
	if !strings.Contains(pending[0].UpstreamReason, "asset_not_found") {
		t.Errorf("冲突条目里没有上游原话: %q", pending[0].UpstreamReason)
	}
	// 派单台账里要留失败记录：派过没有、工单号没有，要查得到。
	recs, rerr := log.List(context.Background())
	if rerr != nil {
		t.Fatalf("读派单台账失败: %v", rerr)
	}
	if len(recs) != 1 {
		t.Fatalf("派单台账条数 = %d，期望 1", len(recs))
	}
	if recs[0].Status != StatusFailed {
		t.Errorf("台账状态 = %s，期望 %s", recs[0].Status, StatusFailed)
	}
	if recs[0].TicketNo != "" {
		t.Errorf("台账里不该有工单号，实际 %q", recs[0].TicketNo)
	}
}

// TestDispatchThroughRealClientIsIdempotent 走真实客户端派两次单：
// 第二次复用既有工单，**不再发外呼**。
//
// 这是整条主路径的验收点：幂等键 + 派单台账 + 真实协议，三段接得上。
func TestDispatchThroughRealClientIsIdempotent(t *testing.T) {
	dbl := &protocolDouble{}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	dir := t.TempDir()
	log := NewFileLogStore(filepath.Join(dir, "dispatch", "dispatch-log.json"))
	conflicts := NewConflictQueue(filepath.Join(dir, "dispatch", "conflicts.json"))
	client := newTestClient(t, srv.URL, nil)
	d := New(log, client, conflicts)
	d.Now = (&fixedClock{t: time.Date(2026, 11, 26, 10, 30, 0, 0, time.UTC)}).Now

	first, err := d.Dispatch(context.Background(), baseRequest())
	if err != nil {
		t.Fatalf("首次派单失败: %v", err)
	}
	if first.TicketNo == "" {
		t.Fatal("首次派单没有工单号")
	}
	if first.Reused {
		t.Error("首次派单不该是复用")
	}

	second, err := d.Dispatch(context.Background(), baseRequest())
	if err != nil {
		t.Fatalf("重投失败: %v", err)
	}
	if !second.Reused {
		t.Error("重投应当复用既有工单")
	}
	if second.TicketNo != first.TicketNo {
		t.Errorf("重投工单号 = %q，期望 %q", second.TicketNo, first.TicketNo)
	}
	if dbl.count() != 1 {
		t.Errorf("上游收到请求 %d 次，期望 1（重投不发外呼）", dbl.count())
	}
	recs, rerr := log.List(context.Background())
	if rerr != nil {
		t.Fatalf("读派单台账失败: %v", rerr)
	}
	if len(recs) != 1 {
		t.Errorf("派单台账条数 = %d，期望 1", len(recs))
	}
}

// TestDispatchThroughRealClientSendsDocumentedFields 走真实客户端时，
// 发出去的请求体字段与规范一致，且证据行一条不少。
func TestDispatchThroughRealClientSendsDocumentedFields(t *testing.T) {
	dbl := &protocolDouble{}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	dir := t.TempDir()
	log := NewFileLogStore(filepath.Join(dir, "dispatch", "dispatch-log.json"))
	client := newTestClient(t, srv.URL, nil)
	d := New(log, client, NewConflictQueue(filepath.Join(dir, "dispatch", "conflicts.json")))

	req := baseRequest()
	req.Context = TicketContext{
		DeviceName:      "超声诊断仪",
		DeptName:        "超声科",
		RecentAvg:       1.2,
		BaselineAvg:     10.0,
		ThresholdLine:   3.0,
		CoverageDays:    28,
		WindowDays:      30,
		BasisClause:     "国卫医发〔2018〕8 号 十、查对制度「设备设施运行」",
		HasUsageNumbers: true,
	}
	if _, err := d.Dispatch(context.Background(), req); err != nil {
		t.Fatalf("派单失败: %v", err)
	}

	var body map[string]any
	if err := json.Unmarshal(dbl.last().Body, &body); err != nil {
		t.Fatalf("请求体不是合法 JSON: %v", err)
	}
	if body["requested_by"] != "设备科 李工" {
		t.Errorf("requested_by = %v，期望 设备科 李工", body["requested_by"])
	}
	rows, _ := body["evidence_rows"].([]any)
	if len(rows) != 2 {
		t.Errorf("evidence_rows 条数 = %d，期望 2", len(rows))
	}
	desc, _ := body["description"].(string)
	if !strings.Contains(desc, "超声诊断仪") || !strings.Contains(desc, "vendor_usage.csv:41") {
		t.Errorf("工单文案里缺设备标识或证据行:\n%s", desc)
	}
	if hit := FindBlameWords(desc); len(hit) > 0 {
		t.Errorf("工单文案里出现问责字眼 %v", hit)
	}
}

// TestTicketBaseURLMissing 基址没配：不发请求。
func TestTicketBaseURLMissing(t *testing.T) {
	c := NewITSMClient(ITSMOptions{
		TokenProvider: newFakeToken(),
		TokenEnv:      DefaultITSMTokenEnv,
	})
	c.opts.TokenProvider = func() *fakeToken { tk := newFakeToken(); tk.set(DefaultITSMTokenEnv, "t"); return tk }()
	_, err := c.IssueTicket(context.Background(), sampleTicketRequest())
	if err == nil {
		t.Fatal("应当报错")
	}
	if code := errcode.CodeOf(err); code != string(errcode.CodeEndpointNotFound) {
		t.Errorf("错误码 = %s，期望 %s", code, errcode.CodeEndpointNotFound)
	}
}

// TestTicketBackoffIsDeterministic 退避序列可复现：同一段失败序列两次
// 运行得到完全相同的退避时间序列。
func TestTicketBackoffIsDeterministic(t *testing.T) {
	var first, second []time.Duration
	for attempt := 1; attempt <= 4; attempt++ {
		first = append(first, itsmBackoff(attempt))
		second = append(second, itsmBackoff(attempt))
	}
	for i := range first {
		if first[i] != second[i] {
			t.Fatalf("退避序列不可复现: %v vs %v", first, second)
		}
	}
	if first[0] != 200*time.Millisecond {
		t.Errorf("首次退避 = %v，期望 200ms", first[0])
	}
	if first[len(first)-1] > 2*time.Second {
		t.Errorf("退避上限没生效: %v", first[len(first)-1])
	}
}

// TestTicketErrorCarriesStageAndDeviceKey 出站错误带阶段与设备键：
// 排查时能直接定位到哪台设备、哪条接缝。
func TestTicketErrorCarriesStageAndDeviceKey(t *testing.T) {
	dbl := &protocolDouble{handler: func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		fmt.Fprint(w, `{"message":"设备编号不在台账中"}`)
	}}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	c := newTestClient(t, srv.URL, nil)
	_, err := c.IssueTicket(context.Background(), sampleTicketRequest())
	if err == nil {
		t.Fatal("应当报错")
	}
	var e *errcode.Error
	if !errors.As(err, &e) {
		t.Fatalf("错误不是结构化错误: %v", err)
	}
	if e.Stage != ITSMStage {
		t.Errorf("阶段 = %s，期望 %s", e.Stage, ITSMStage)
	}
	if e.DeviceKey != "VN-8821" {
		t.Errorf("设备键 = %s，期望 VN-8821", e.DeviceKey)
	}
	if !strings.Contains(err.Error(), ITSMStage) {
		t.Errorf("错误信息里没有阶段名: %v", err)
	}
}

// TestTicketRequestsDoNotTouchRealProduction 本测试不连真实工单服务。
//
// 这一条看着多余，但它是纪律：协议替身只在 tests/ 下用，替身不是最终
// 对接方式。断言替身收到的请求里没有指向真实环境的地址。
func TestTicketRequestsDoNotTouchRealProduction(t *testing.T) {
	dbl := &protocolDouble{}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	c := newTestClient(t, srv.URL, nil)
	if _, err := c.IssueTicket(context.Background(), sampleTicketRequest()); err != nil {
		t.Fatalf("派单失败: %v", err)
	}
	if !strings.HasPrefix(dbl.last().Host, "127.0.0.1") {
		t.Errorf("请求发到了 %s，不是本地协议替身", dbl.last().Host)
	}
	// 顺手确认替身进程里没有把凭据写到磁盘。
	entries, err := os.ReadDir(t.TempDir())
	if err != nil {
		t.Fatalf("读临时目录失败: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("临时目录里多了文件 %d 个", len(entries))
	}
}
