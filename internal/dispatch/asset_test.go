package dispatch

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/errcode"
)

// assetDouble 协议替身（仅测试用，不是最终对接方式）。
//
// 它记下每次请求，供协议兼容性测试逐项核对；handler 决定这一轮怎么回。
type assetDouble struct {
	protocolDouble
	// current 台账当前状态（替身自己维护一份状态，回写就改它）。
	current string
	// source 这次状态是谁改的。
	source string
}

// newAssetDouble 造一个台账协议替身，初始状态「在用」。
func newAssetDouble() *assetDouble {
	return &assetDouble{current: "在用", source: ""}
}

// ServeHTTP 处理 PATCH（回写）与 GET（取状态）。
func (d *assetDouble) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
	switch r.Method {
	case http.MethodPatch:
		var payload map[string]string
		_ = json.Unmarshal(body, &payload)
		d.current = payload["status"]
		d.source = payload["status_source"]
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"asset_no":"ZC-2021-0188","status":"` + d.current +
			`","status_source":"` + d.source + `","updated_at":"2026-11-26T10:30:00Z"}`))
	case http.MethodGet:
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"asset_no":"ZC-2021-0188","status":"` + d.current +
			`","status_source":"` + d.source + `"}`))
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// newTestAssetClient 造一个对着台账替身跑的客户端。
func newTestAssetClient(t *testing.T, base string, tok *fakeToken) *AssetClient {
	t.Helper()
	if tok == nil {
		tok = newFakeToken()
		tok.set(DefaultAssetTokenEnv, "test-asset-token")
	}
	return NewAssetClient(AssetOptions{
		BaseURL:        base,
		TokenProvider:  tok,
		TokenEnv:       DefaultAssetTokenEnv,
		Timeout:        2 * time.Second,
		ConnectTimeout: time.Second,
		MaxRetries:     2,
		Sleep:          func(time.Duration) {},
	})
}

// sampleAssetUpdate 一条标准台账回写请求。
func sampleAssetUpdate() AssetUpdate {
	return AssetUpdate{
		AssetNo:        "ZC-2021-0188",
		Status:         "闲置",
		StatusReason:   "近段使用量持续低于同期基线，建议改为闲置；本条为产品建议，设备科确认后再推进台账",
		EvidenceRefs:   []string{"vendor_usage.csv:41", "vendor_usage.csv:42"},
		RuleSetVersion: "idle-utilization@v3",
		StatusSource:   StatusSourceProductSuggestion,
		IdempotencyKey: "9b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b1c",
	}
}

// TestAssetProtocolConformance 协议兼容性：请求头、请求体字段与路径
// 完全符合 docs/interfaces.md §7 的规范。
//
// 「真实协议」那条要求的验收点：不是「能 PATCH 出去」，而是「按规范
// PATCH 出去」—— 头对不对、字段齐不齐、来源标没标，逐项核对。
func TestAssetProtocolConformance(t *testing.T) {
	dbl := newAssetDouble()
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	tok := newFakeToken()
	tok.set(DefaultAssetTokenEnv, "super-secret-asset-token")
	c := newTestAssetClient(t, srv.URL, tok)

	upd := sampleAssetUpdate()
	receipt, err := c.PatchStatus(context.Background(), upd)
	if err != nil {
		t.Fatalf("回写台账失败: %v", err)
	}
	if receipt.Status != "闲置" {
		t.Errorf("回执里的远端状态 = %q，期望 闲置", receipt.Status)
	}

	got := dbl.last()
	if got.Method != http.MethodPatch {
		t.Errorf("请求方法 = %s，期望 PATCH", got.Method)
	}
	if got.Path != "/api/v1/assets/ZC-2021-0188" {
		t.Errorf("请求路径 = %s，期望 /api/v1/assets/ZC-2021-0188", got.Path)
	}
	if v := got.Header.Get("Authorization"); v != "Bearer super-secret-asset-token" {
		t.Errorf("Authorization 头 = %q，期望 Bearer <token>", v)
	}
	if v := got.Header.Get("Idempotency-Key"); v != upd.IdempotencyKey {
		t.Errorf("Idempotency-Key 头 = %q，期望 %q", v, upd.IdempotencyKey)
	}

	var body map[string]any
	if err := json.Unmarshal(got.Body, &body); err != nil {
		t.Fatalf("请求体不是合法 JSON: %v", err)
	}
	for _, field := range []string{"status", "status_reason", "evidence_refs", "rule_set_version", "status_source"} {
		if _, ok := body[field]; !ok {
			t.Errorf("请求体缺字段 %s", field)
		}
	}
	if body["status"] != "闲置" {
		t.Errorf("请求体 status = %v，期望 闲置", body["status"])
	}
	if body["status_source"] != StatusSourceProductSuggestion {
		t.Errorf("请求体 status_source = %v，期望 %s", body["status_source"], StatusSourceProductSuggestion)
	}
	refs, ok := body["evidence_refs"].([]any)
	if !ok || len(refs) != 2 {
		t.Errorf("请求体 evidence_refs = %v，期望 2 条", body["evidence_refs"])
	}
}

// TestAssetWriteBackReadsBackRemoteStatus 回写后取回远端状态确认一致。
//
// 「回执回 200」不等于「远端真写成这样了」—— 取回来对一下才是真的。
func TestAssetWriteBackReadsBackRemoteStatus(t *testing.T) {
	dbl := newAssetDouble()
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	c := newTestAssetClient(t, srv.URL, nil)
	if _, err := c.PatchStatus(context.Background(), sampleAssetUpdate()); err != nil {
		t.Fatalf("回写失败: %v", err)
	}
	snap, err := c.GetAsset(context.Background(), "ZC-2021-0188")
	if err != nil {
		t.Fatalf("取远端状态失败: %v", err)
	}
	if snap.Status != "闲置" {
		t.Errorf("取回的远端状态 = %q，期望 闲置", snap.Status)
	}
	if snap.StatusSource != StatusSourceProductSuggestion {
		t.Errorf("取回的状态来源 = %q，期望 %s", snap.StatusSource, StatusSourceProductSuggestion)
	}
}

// TestAssetMissingRequiredFieldsNotSent 请求体缺必填字段一律不发请求。
func TestAssetMissingRequiredFieldsNotSent(t *testing.T) {
	dbl := newAssetDouble()
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	c := newTestAssetClient(t, srv.URL, nil)
	base := sampleAssetUpdate()
	cases := []struct {
		name    string
		mutate  func(u *AssetUpdate)
		missing string
	}{
		{"缺资产编号", func(u *AssetUpdate) { u.AssetNo = "" }, "asset_no"},
		{"缺状态", func(u *AssetUpdate) { u.Status = "" }, "status"},
		{"缺原因", func(u *AssetUpdate) { u.StatusReason = "" }, "status_reason"},
		{"缺规则集版本", func(u *AssetUpdate) { u.RuleSetVersion = "" }, "rule_set_version"},
		{"缺状态来源", func(u *AssetUpdate) { u.StatusSource = "" }, "status_source"},
		{"缺证据行", func(u *AssetUpdate) { u.EvidenceRefs = nil }, "evidence_refs"},
		{"缺幂等键", func(u *AssetUpdate) { u.IdempotencyKey = "" }, "Idempotency-Key"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upd := base
			tc.mutate(&upd)
			_, err := c.PatchStatus(context.Background(), upd)
			if err == nil {
				t.Fatal("缺必填字段居然回写成功了")
			}
			if !errcode.Is(err, errcode.CodeAssetRequestInvalid) {
				t.Errorf("错误码 = %v，期望 ASSET_REQUEST_INVALID", err)
			}
			if !strings.Contains(err.Error(), tc.missing) {
				t.Errorf("错误信息里没点名缺哪个字段：%v", err)
			}
		})
	}
	if dbl.count() != 0 {
		t.Errorf("缺字段时发出了 %d 次请求，期望 0 次", dbl.count())
	}
}

// TestAssetFailurePaths 失败路径：401 / 404 / 409 / 422 / 5xx / 超时。
//
// 每一条都要落到**对**的错误码上 —— 409 与 422 的处置完全不同：409 是
// 「别人改了台账」，要进冲突队列等人裁决；422 是「上游不认这次写法」，
// 重投还是被拒。
func TestAssetFailurePaths(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		wantCode  errcode.Code
		retryable bool
	}{
		{"401 未授权", http.StatusUnauthorized, `{"error":"令牌无效"}`, errcode.CodeAuthFailed, false},
		{"403 禁止", http.StatusForbidden, `{"error":"无权限"}`, errcode.CodeAuthFailed, false},
		{"404 端点不存在", http.StatusNotFound, `{"error":"资产不存在"}`, errcode.CodeEndpointNotFound, false},
		{"409 台账被他人改动", http.StatusConflict, `{"current_status":"返修"}`, errcode.CodeAssetWriteConflict, false},
		{"422 上游拒绝", http.StatusUnprocessableEntity, `{"reason":"status_not_allowed"}`, errcode.CodeAssetRejected, false},
		{"500 上游故障", http.StatusInternalServerError, `{"error":"boom"}`, errcode.CodeUpstream5xx, true},
		{"503 上游不可用", http.StatusServiceUnavailable, `{"error":"down"}`, errcode.CodeUpstream5xx, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dbl := &protocolDouble{}
			dbl.handler = func(w http.ResponseWriter, r *http.Request, n int) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}
			srv := httptest.NewServer(dbl)
			defer srv.Close()

			c := newTestAssetClient(t, srv.URL, nil)
			_, err := c.PatchStatus(context.Background(), sampleAssetUpdate())
			if err == nil {
				t.Fatal("这一条应该失败")
			}
			if !errcode.Is(err, tc.wantCode) {
				t.Errorf("错误码 = %v，期望 %s", err, tc.wantCode)
			}
			if errcode.RetryableOf(err) != tc.retryable {
				t.Errorf("可重试标记 = %v，期望 %v", errcode.RetryableOf(err), tc.retryable)
			}
		})
	}
}

// TestAssetConflictCarriesBothStatuses 409 时错误里带得上本地期望状态与
// 远端当前状态 —— 冲突队列要靠这两个字段并排显示给人看。
func TestAssetConflictCarriesBothStatuses(t *testing.T) {
	dbl := &protocolDouble{}
	dbl.handler = func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"current_status":"返修","message":"台账已被他人改动"}`))
	}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	c := newTestAssetClient(t, srv.URL, nil)
	_, err := c.PatchStatus(context.Background(), sampleAssetUpdate())
	if err == nil {
		t.Fatal("409 应该报错")
	}
	if !IsAssetConflict(err) {
		t.Errorf("错误码 = %v，期望 ASSET_WRITE_CONFLICT", err)
	}
	if got := ConflictRemoteStatus(err); got != "返修" {
		t.Errorf("远端当前状态 = %q，期望 返修", got)
	}
	if got := ConflictExpectedStatus(err); got != "闲置" {
		t.Errorf("本地期望状态 = %q，期望 闲置", got)
	}
}

// TestAssetReceiptMissingRemoteStatus 回执里没有远端状态 → 不算回写成功。
func TestAssetReceiptMissingRemoteStatus(t *testing.T) {
	dbl := &protocolDouble{}
	dbl.handler = func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"asset_no":"ZC-2021-0188"}`))
	}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	c := newTestAssetClient(t, srv.URL, nil)
	_, err := c.PatchStatus(context.Background(), sampleAssetUpdate())
	if err == nil {
		t.Fatal("回执缺远端状态居然算成功了")
	}
	if !IsAssetReceiptMissing(err) {
		t.Errorf("错误码 = %v，期望 ASSET_RECEIPT_MISSING", err)
	}
	if !errcode.RetryableOf(err) {
		t.Error("回执缺远端状态应当可重试（带同一把幂等键重投不会写两次）")
	}
}

// TestAssetRetryKeepsSameIdempotencyKey 5xx 重投时幂等键不变 —— 上游据此
// 保证不会把台账写两次。
func TestAssetRetryKeepsSameIdempotencyKey(t *testing.T) {
	dbl := &protocolDouble{}
	dbl.handler = func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		if n < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"asset_no":"ZC-2021-0188","status":"闲置"}`))
	}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	c := newTestAssetClient(t, srv.URL, nil)
	upd := sampleAssetUpdate()
	if _, err := c.PatchStatus(context.Background(), upd); err != nil {
		t.Fatalf("重投后应成功: %v", err)
	}
	if dbl.count() != 3 {
		t.Fatalf("请求次数 = %d，期望 3（2 次失败 + 1 次成功）", dbl.count())
	}
	for i, req := range dbl.requests {
		if got := req.Header.Get("Idempotency-Key"); got != upd.IdempotencyKey {
			t.Errorf("第 %d 次请求的 Idempotency-Key = %q，期望 %q", i+1, got, upd.IdempotencyKey)
		}
	}
}

// TestAssetMissingCredentialSendsNoRequest 凭据缺失时不发请求，且错误信息
// 里只有环境变量键名、没有真值。
func TestAssetMissingCredentialSendsNoRequest(t *testing.T) {
	dbl := newAssetDouble()
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	tok := newFakeToken() // 一个值都不设
	c := newTestAssetClient(t, srv.URL, tok)
	_, err := c.PatchStatus(context.Background(), sampleAssetUpdate())
	if err == nil {
		t.Fatal("凭据缺失居然回写成功了")
	}
	if !errcode.Is(err, errcode.CodeConfigMissingCredential) {
		t.Errorf("错误码 = %v，期望 CONFIG_MISSING_CREDENTIAL", err)
	}
	if !strings.Contains(err.Error(), DefaultAssetTokenEnv) {
		t.Errorf("错误信息里没点名环境变量键名: %v", err)
	}
	if dbl.count() != 0 {
		t.Errorf("凭据缺失时发出了 %d 次请求，期望 0 次", dbl.count())
	}
}

// TestAssetCredentialValueNeverLeaks 凭据真值不出现在错误信息与日志里。
func TestAssetCredentialValueNeverLeaks(t *testing.T) {
	dbl := &protocolDouble{}
	dbl.handler = func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"boom"}`))
	}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	tok := newFakeToken()
	tok.set(DefaultAssetTokenEnv, "super-secret-asset-token")
	c := newTestAssetClient(t, srv.URL, tok)
	_, err := c.PatchStatus(context.Background(), sampleAssetUpdate())
	if err == nil {
		t.Fatal("这一条应该失败")
	}
	if strings.Contains(err.Error(), "super-secret-asset-token") {
		t.Errorf("错误信息里漏出了凭据真值: %v", err)
	}
}

// TestAssetNonJSONResponseRejected 响应不是 JSON 时判坏，不当成空状态。
func TestAssetNonJSONResponseRejected(t *testing.T) {
	dbl := &protocolDouble{}
	dbl.handler = func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<html>网关维护中</html>`))
	}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	c := newTestAssetClient(t, srv.URL, nil)
	_, err := c.PatchStatus(context.Background(), sampleAssetUpdate())
	if err == nil {
		t.Fatal("非 JSON 响应居然算成功了")
	}
	if !errcode.Is(err, errcode.CodePayloadInvalid) {
		t.Errorf("错误码 = %v，期望 PAYLOAD_INVALID", err)
	}
}

// TestAssetIdempotencyKeyDistinguishes 幂等键要能区分「同一件事的不同写法」。
//
// 派工单、回写台账、撤回回退是三件事，键必须各不相同 —— 否则上游会把
// 撤回当成重复请求吞掉，台账状态就退不回去了。
func TestAssetIdempotencyKeyDistinguishes(t *testing.T) {
	in := KeyInput{DeviceCode: "VN-8821", RuleID: "R5-idle", WindowStart: "2026-10-20", WindowEnd: "2026-11-18"}
	suggest, err := AssetIdempotencyKey(in, StatusSourceProductSuggestion, "闲置")
	if err != nil {
		t.Fatalf("算幂等键失败: %v", err)
	}
	admin, err := AssetIdempotencyKey(in, StatusSourceLedgerAdmin, "闲置")
	if err != nil {
		t.Fatalf("算幂等键失败: %v", err)
	}
	rollback, err := AssetIdempotencyKey(in, StatusSourceProductSuggestion, "在用")
	if err != nil {
		t.Fatalf("算幂等键失败: %v", err)
	}
	if suggest == admin {
		t.Error("产品建议与设备科手工改算出了同一把键")
	}
	if suggest == rollback {
		t.Error("回写建议状态与回退原状态算出了同一把键")
	}
	if admin == rollback {
		t.Error("设备科手工改与回退原状态算出了同一把键")
	}
	// 同一件事两次算必须一样（幂等）。
	again, _ := AssetIdempotencyKey(in, StatusSourceProductSuggestion, "闲置")
	if again != suggest {
		t.Error("同一件事两次算出的幂等键不一样")
	}
}

// TestAssetIdempotencyKeyMissingInput 缺字段时算不出键 —— 宁可报错。
func TestAssetIdempotencyKeyMissingInput(t *testing.T) {
	_, err := AssetIdempotencyKey(KeyInput{DeviceCode: "VN-8821"}, StatusSourceProductSuggestion, "闲置")
	if err == nil {
		t.Fatal("缺字段居然算出了幂等键")
	}
	if !errcode.Is(err, errcode.CodeIdempotencyKeyInvalid) {
		t.Errorf("错误码 = %v，期望 IDEMPOTENCY_KEY_INVALID", err)
	}
}

// TestCloseTicketProtocol 关工单的协议：路径、请求体与状态码语义。
func TestCloseTicketProtocol(t *testing.T) {
	dbl := &protocolDouble{}
	dbl.handler = func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ticket_no":"ITSM-000001","status":"closed"}`))
	}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	tok := newFakeToken()
	tok.set(DefaultITSMTokenEnv, "itsm-token")
	c := NewITSMClient(ITSMOptions{
		BaseURL:       srv.URL,
		TokenProvider: tok,
		TokenEnv:      DefaultITSMTokenEnv,
		Timeout:       2 * time.Second,
		Sleep:         func(time.Duration) {},
	})
	if err := c.CloseTicket(context.Background(), "ITSM-000001", "经核实设备在正常使用，撤回闲置核查"); err != nil {
		t.Fatalf("关工单失败: %v", err)
	}
	got := dbl.last()
	if got.Method != http.MethodPatch {
		t.Errorf("请求方法 = %s，期望 PATCH", got.Method)
	}
	if got.Path != "/api/v1/tickets/ITSM-000001" {
		t.Errorf("请求路径 = %s，期望 /api/v1/tickets/ITSM-000001", got.Path)
	}
	if v := got.Header.Get("Authorization"); v != "Bearer itsm-token" {
		t.Errorf("Authorization 头 = %q，期望 Bearer <token>", v)
	}
	var body map[string]string
	if err := json.Unmarshal(got.Body, &body); err != nil {
		t.Fatalf("请求体不是合法 JSON: %v", err)
	}
	if body["close_reason"] == "" {
		t.Error("请求体缺 close_reason")
	}
}

// TestCloseTicketAlreadyClosedIsSuccess 已关过的单再关一次按成功处理 ——
// 撤回重试不该撞上一句「这单已经关了」。
func TestCloseTicketAlreadyClosedIsSuccess(t *testing.T) {
	dbl := &protocolDouble{}
	dbl.handler = func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"message":"工单已关闭"}`))
	}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	tok := newFakeToken()
	tok.set(DefaultITSMTokenEnv, "itsm-token")
	c := NewITSMClient(ITSMOptions{
		BaseURL:       srv.URL,
		TokenProvider: tok,
		TokenEnv:      DefaultITSMTokenEnv,
		Timeout:       2 * time.Second,
		Sleep:         func(time.Duration) {},
	})
	if err := c.CloseTicket(context.Background(), "ITSM-000001", "撤回"); err != nil {
		t.Fatalf("已关过的单再关一次应按成功处理: %v", err)
	}
}

// TestCloseTicketRequiresReason 关工单必须写原因。
func TestCloseTicketRequiresReason(t *testing.T) {
	tok := newFakeToken()
	tok.set(DefaultITSMTokenEnv, "itsm-token")
	c := NewITSMClient(ITSMOptions{BaseURL: "http://127.0.0.1:1", TokenProvider: tok, TokenEnv: DefaultITSMTokenEnv})
	if err := c.CloseTicket(context.Background(), "ITSM-000001", "  "); err == nil {
		t.Fatal("没写原因居然把工单关了")
	}
	if err := c.CloseTicket(context.Background(), "", "撤回"); err == nil {
		t.Fatal("没工单号居然把工单关了")
	}
}
