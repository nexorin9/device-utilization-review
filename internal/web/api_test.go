package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 接口层测试。
//
// 这组测试盯的是四件事：
//
//  1. **正常路径返回的是真东西**：设备目录、命中项、证据、派单结果。
//  2. **参数非法给 400 + 结构化错误码**（不静默用默认值）。
//  3. **鉴权头缺失给 401**；没配令牌时写接口给 503（fail-closed）。
//  4. **推流四类事件都能被客户端收到**；慢客户端丢事件不阻塞服务端；
//     连接断开后订阅清理干净。

// fakeProvider 测试用的数据源。
type fakeProvider struct {
	snap       *Snapshot
	confirmErr error
	requests   []ConfirmRequest
	// dismissErr 驳回时的错误（测失败路径）。
	dismissErr error
	// dismisses 记录收到的驳回请求。
	dismisses []DismissRequest
	// bindings 记录收到的确认绑定请求。
	bindings []BindingRequest
	// adjudications 记录收到的裁决请求。
	adjudications []AdjudicationRequest
}

// Snapshot 返回固定快照。
func (f *fakeProvider) Snapshot(context.Context) (*Snapshot, error) { return f.snap, nil }

// Confirm 记录请求并回一个固定结果。
func (f *fakeProvider) Confirm(_ context.Context, req ConfirmRequest) (*ConfirmResult, error) {
	f.requests = append(f.requests, req)
	if f.confirmErr != nil {
		return nil, f.confirmErr
	}
	return &ConfirmResult{
		TicketNo:       "TK-2026-0001",
		IdempotencyKey: "sha256:deadbeef",
		DispatchState:  DispatchStateDispatched,
		DispatchedAt:   time.Date(2026, 11, 26, 10, 30, 0, 0, time.UTC),
	}, nil
}

// Dismiss 记录驳回请求并回一个固定结果。
func (f *fakeProvider) Dismiss(_ context.Context, req DismissRequest) (*DismissResult, error) {
	f.dismisses = append(f.dismisses, req)
	if f.dismissErr != nil {
		return nil, f.dismissErr
	}
	return &DismissResult{
		DeviceCode:    req.DeviceCode,
		AssetNo:       req.AssetNo,
		DispatchState: DispatchStateDismissed,
		Reason:        req.Reason,
		By:            req.By,
		DismissedAt:   time.Date(2026, 11, 26, 10, 31, 0, 0, time.UTC),
		AuditSeq:      7,
	}, nil
}

// ConfirmBinding 记录确认绑定请求并回一个固定结果。
func (f *fakeProvider) ConfirmBinding(_ context.Context, req BindingRequest) (*BindingResult, error) {
	f.bindings = append(f.bindings, req)
	return &BindingResult{
		VendorCode:    req.VendorCode,
		AssetNo:       req.AssetNo,
		BindingSource: "manual_confirm",
		By:            req.By,
		BoundAt:       time.Date(2026, 11, 26, 10, 32, 0, 0, time.UTC),
		AuditSeq:      8,
	}, nil
}

// Adjudicate 记录裁决请求并回一个固定结果。
func (f *fakeProvider) Adjudicate(_ context.Context, req AdjudicationRequest) (*AdjudicationResult, error) {
	f.adjudications = append(f.adjudications, req)
	return &AdjudicationResult{
		VendorCode: req.VendorCode,
		AssetNo:    req.AssetNo,
		AssetName:  "全身超声诊断仪",
		By:         req.By,
		At:         time.Date(2026, 11, 26, 10, 33, 0, 0, time.UTC),
		MergedRows: 4,
		AuditSeq:   9,
	}, nil
}

// testSnapshot 造一份有两台设备、一条命中的快照。
func testSnapshot() *Snapshot {
	return &Snapshot{
		Stats: Stats{
			EvalAt:         time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC),
			Devices:        2,
			BoundDevices:   2,
			BindRate:       1,
			RowDenominator: 41,
			Facts:          41,
			Hits:           1,
			Pending:        1,
		},
		Devices: []DeviceRow{
			{
				AssetNo: "ZC-2022-0308", Name: "全身超声诊断仪", Model: "US-9",
				DeptCode: "1002", DeptName: "超声科", Status: "在用", StatusRaw: "在用",
				VendorCode: "MD-0032", Verdict: "idle", RecentAvg: 0.42, BaselineValue: 8.1,
				Threshold: 0.3, LastUsedAt: "2025-06-28 09:00", BoundRows: 20,
			},
			{
				AssetNo: "ZC-2023-0417", Name: "数字化X线摄影机", Model: "DR-500",
				DeptCode: "1001", DeptName: "放射科", Status: "在用", StatusRaw: "在用",
				VendorCode: "VN-8821", Verdict: "not_idle", RecentAvg: 6.2, BaselineValue: 7.1,
				Threshold: 0.3, LastUsedAt: "2025-06-30 08:00", BoundRows: 21,
			},
		},
		Hits: []HitRow{
			{
				DeviceCode: "MD-0032", AssetNo: "ZC-2022-0308", DeviceName: "全身超声诊断仪",
				DeptCode: "1002", DeptName: "超声科", Verdict: "idle",
				BasisID: "R5", BasisTitle: "近期使用强度显著低于同期基线",
				BasisSource: "domain/rules/医保违规负面清单.md §3.5", BasisQuote: "……",
				Threshold: 0.3, BaselineAlgo: "self_prev_window", BaselineVersion: "baseline-2026-01",
				RecentAvg: 0.42, BaselineValue: 8.1,
				WindowStart: "2026-06-01", WindowEnd: "2026-06-30",
				BaselineWindowStart: "2026-05-02", BaselineWindowEnd: "2026-05-31",
				EvidenceRowRefs:   []string{"vendor_usage.csv:310", "vendor_usage.csv:311"},
				EvidenceTruncated: 3, EvidenceDeduped: 1, Confidence: 0.83,
				Completeness: "complete", RuleSetID: "idle-rules", RuleSetVersion: "2026-01-15",
				RuleID: "R5-idle", DispatchState: DispatchStatePending,
			},
		},
		Evidence: map[string][]EvidenceLine{
			"MD-0032": {
				{Source: "vendor_usage.csv", Line: 310, Ref: "vendor_usage.csv:310",
					TS: "2025-06-30 08:00", Window: "recent", Value: 3, RawLine: "ZC-2022-0308,2025-06-30 08:00,IMG-US,3"},
			},
			"ZC-2022-0308": {
				{Source: "vendor_usage.csv", Line: 310, Ref: "vendor_usage.csv:310",
					TS: "2025-06-30 08:00", Window: "recent", Value: 3, RawLine: "ZC-2022-0308,2025-06-30 08:00,IMG-US,3"},
			},
		},
	}
}

// newTestServerWith 造一个带数据源的服务。
func newTestServerWith(t *testing.T, p Provider, opts ...Option) *Server {
	t.Helper()
	srv, err := New(append([]Option{WithProvider(p)}, opts...)...)
	if err != nil {
		t.Fatalf("构造服务失败: %v", err)
	}
	return srv
}

// doRequest 发一个请求并返回响应记录。
func doRequest(srv *Server, method, path string, body string, headers map[string]string) *httptest.ResponseRecorder {
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

// decodeError 解错误响应体。
func decodeError(t *testing.T, rec *httptest.ResponseRecorder) apiErrorEnvelope {
	t.Helper()
	var env apiErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("错误响应不是合法 JSON: %v（正文 %s）", err, rec.Body.String())
	}
	return env
}

func TestDevicesEndpointReturnsCatalog(t *testing.T) {
	srv := newTestServerWith(t, &fakeProvider{snap: testSnapshot()})
	rec := doRequest(srv, http.MethodGet, "/api/v1/devices", "", nil)

	if rec.Code != http.StatusOK {
		t.Fatalf("设备目录状态码 = %d, 期望 200（正文 %s）", rec.Code, rec.Body.String())
	}
	var env struct {
		Items []DeviceRow `json:"items"`
		Page  pageMeta    `json:"page"`
		Stats Stats       `json:"stats"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("设备目录响应不是合法 JSON: %v", err)
	}
	if len(env.Items) != 2 {
		t.Fatalf("设备目录条数 = %d, 期望 2", len(env.Items))
	}
	if env.Items[0].AssetNo != "ZC-2022-0308" {
		t.Errorf("默认排序第一台 = %q, 期望按资产编号升序 ZC-2022-0308", env.Items[0].AssetNo)
	}
	if env.Page.Total != 2 || env.Page.TotalPages != 1 {
		t.Errorf("分页元信息不对: %+v", env.Page)
	}
	if env.Stats.Hits != 1 {
		t.Errorf("统计里的命中项条数 = %d, 期望 1", env.Stats.Hits)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, 期望 application/json", ct)
	}
}

func TestDevicesEndpointSortsAndFilters(t *testing.T) {
	srv := newTestServerWith(t, &fakeProvider{snap: testSnapshot()})

	rec := doRequest(srv, http.MethodGet, "/api/v1/devices?sort=recent_avg&order=desc", "", nil)
	var env struct {
		Items []DeviceRow `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if len(env.Items) != 2 || env.Items[0].AssetNo != "ZC-2023-0417" {
		t.Fatalf("按日均降序第一台 = %+v, 期望 ZC-2023-0417", env.Items)
	}

	rec = doRequest(srv, http.MethodGet, "/api/v1/devices?dept=1002", "", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if len(env.Items) != 1 || env.Items[0].DeptCode != "1002" {
		t.Fatalf("按科室筛选结果 = %+v, 期望只剩 1002 一台", env.Items)
	}

	rec = doRequest(srv, http.MethodGet, "/api/v1/devices?q=超声", "", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if len(env.Items) != 1 || env.Items[0].Name != "全身超声诊断仪" {
		t.Fatalf("关键字筛选结果 = %+v, 期望只剩超声诊断仪", env.Items)
	}
}

func TestHitsEndpointReturnsHits(t *testing.T) {
	srv := newTestServerWith(t, &fakeProvider{snap: testSnapshot()})
	rec := doRequest(srv, http.MethodGet, "/api/v1/hits", "", nil)

	if rec.Code != http.StatusOK {
		t.Fatalf("命中项状态码 = %d, 期望 200", rec.Code)
	}
	var env struct {
		Items []HitRow `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("命中项响应不是合法 JSON: %v", err)
	}
	if len(env.Items) != 1 {
		t.Fatalf("命中项条数 = %d, 期望 1", len(env.Items))
	}
	h := env.Items[0]
	if h.DeviceCode != "MD-0032" || h.BasisID != "R5" {
		t.Errorf("命中项内容不对: %+v", h)
	}
	if len(h.EvidenceRowRefs) != 2 || h.EvidenceRowRefs[0] != "vendor_usage.csv:310" {
		t.Errorf("证据行引用不对: %v", h.EvidenceRowRefs)
	}
}

func TestEvidenceEndpointReturnsOriginalRows(t *testing.T) {
	srv := newTestServerWith(t, &fakeProvider{snap: testSnapshot()})

	for _, key := range []string{"MD-0032", "ZC-2022-0308"} {
		rec := doRequest(srv, http.MethodGet, "/api/v1/evidence?device="+key, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("证据查询（%s）状态码 = %d, 期望 200", key, rec.Code)
		}
		var bundle EvidenceBundle
		if err := json.Unmarshal(rec.Body.Bytes(), &bundle); err != nil {
			t.Fatalf("证据响应不是合法 JSON: %v", err)
		}
		if len(bundle.Lines) != 1 {
			t.Fatalf("证据行条数 = %d, 期望 1", len(bundle.Lines))
		}
		if bundle.Lines[0].RawLine == "" {
			t.Error("证据行没有原始行文本")
		}
		if bundle.Hit.DeviceCode != "MD-0032" {
			t.Errorf("证据包里没带上结论那一行: %+v", bundle.Hit)
		}
	}

	rec := doRequest(srv, http.MethodGet, "/api/v1/evidence?device=查无此机", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("查不到的状态码 = %d, 期望 404", rec.Code)
	}
	if code := decodeError(t, rec).Error.Code; code != "NOT_FOUND" {
		t.Errorf("查不到的错误码 = %q, 期望 NOT_FOUND", code)
	}
}

func TestConfirmEndpointDispatchesWithEvidence(t *testing.T) {
	p := &fakeProvider{snap: testSnapshot()}
	srv := newTestServerWith(t, p, WithAuthToken("s3cret-token"))

	body := `{"device_code":"MD-0032","asset_no":"ZC-2022-0308","rule_id":"R5-idle",
	"rule_set_version":"2026-01-15","window_start":"2026-06-01","window_end":"2026-06-30",
	"threshold":0.3,"evidence":["vendor_usage.csv:310"],"suggested_action":"核实近期使用情况",
	"confirmed_by":"设备科 李工"}`
	rec := doRequest(srv, http.MethodPost, "/api/v1/hits/confirm", body,
		map[string]string{"Authorization": "Bearer s3cret-token"})

	if rec.Code != http.StatusOK {
		t.Fatalf("确认派单状态码 = %d, 期望 200（正文 %s）", rec.Code, rec.Body.String())
	}
	var res ConfirmResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("派单响应不是合法 JSON: %v", err)
	}
	if res.TicketNo != "TK-2026-0001" {
		t.Errorf("工单号 = %q, 期望 TK-2026-0001", res.TicketNo)
	}
	if res.DispatchState != DispatchStateDispatched {
		t.Errorf("处置状态 = %q, 期望 %s", res.DispatchState, DispatchStateDispatched)
	}
	if len(p.requests) != 1 {
		t.Fatalf("派单请求条数 = %d, 期望 1", len(p.requests))
	}
	got := p.requests[0]
	if got.ConfirmedBy != "设备科 李工" || got.DeviceCode != "MD-0032" {
		t.Errorf("派单请求内容不对: %+v", got)
	}
	if len(got.Evidence) != 1 || got.Evidence[0] != "vendor_usage.csv:310" {
		t.Errorf("派单请求没带上证据行: %v", got.Evidence)
	}
}

func TestConfirmWithoutConfirmedByIsRejected(t *testing.T) {
	p := &fakeProvider{snap: testSnapshot()}
	srv := newTestServerWith(t, p, WithAuthToken("s3cret-token"))

	body := `{"device_code":"MD-0032","asset_no":"ZC-2022-0308","rule_id":"R5-idle",
	"rule_set_version":"2026-01-15","window_start":"2026-06-01","window_end":"2026-06-30",
	"evidence":["vendor_usage.csv:310"],"suggested_action":"核实"}`
	rec := doRequest(srv, http.MethodPost, "/api/v1/hits/confirm", body,
		map[string]string{"Authorization": "Bearer s3cret-token"})

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("缺确认人的状态码 = %d, 期望 400", rec.Code)
	}
	env := decodeError(t, rec)
	if env.Error.Code != "DISPATCH_NOT_CONFIRMED" {
		t.Errorf("错误码 = %q, 期望 DISPATCH_NOT_CONFIRMED", env.Error.Code)
	}
	if len(p.requests) != 0 {
		t.Errorf("没确认人也发了派单请求 %d 条", len(p.requests))
	}
}

func TestInvalidParametersReturn400WithErrorCode(t *testing.T) {
	srv := newTestServerWith(t, &fakeProvider{snap: testSnapshot()})
	cases := []struct {
		path  string
		field string
	}{
		{"/api/v1/devices?page=abc", "page"},
		{"/api/v1/devices?page=0", "page"},
		{"/api/v1/devices?page_size=0", "page_size"},
		{"/api/v1/devices?page_size=9999", "page_size"},
		{"/api/v1/devices?sort=不存在的列", "sort"},
		{"/api/v1/devices?order=sideways", "order"},
		{"/api/v1/hits?page_size=-1", "page_size"},
		{"/api/v1/evidence", "device"},
	}
	for _, c := range cases {
		rec := doRequest(srv, http.MethodGet, c.path, "", nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s 状态码 = %d, 期望 400", c.path, rec.Code)
			continue
		}
		env := decodeError(t, rec)
		if env.Error.Code != "INVALID_PARAMETER" {
			t.Errorf("%s 错误码 = %q, 期望 INVALID_PARAMETER", c.path, env.Error.Code)
		}
		if env.Error.Field != c.field {
			t.Errorf("%s 出错字段 = %q, 期望 %q", c.path, env.Error.Field, c.field)
		}
		if env.Error.Message == "" {
			t.Errorf("%s 错误说明为空", c.path)
		}
	}
}

func TestMissingAuthHeaderReturns401(t *testing.T) {
	srv := newTestServerWith(t, &fakeProvider{snap: testSnapshot()}, WithAuthToken("s3cret-token"))

	for _, path := range []string{"/api/v1/devices", "/api/v1/hits", "/api/v1/evidence?device=MD-0032"} {
		rec := doRequest(srv, http.MethodGet, path, "", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s 缺鉴权头的状态码 = %d, 期望 401", path, rec.Code)
			continue
		}
		if code := decodeError(t, rec).Error.Code; code != "UNAUTHORIZED" {
			t.Errorf("%s 错误码 = %q, 期望 UNAUTHORIZED", path, code)
		}
	}

	// 带错的令牌同样拒。
	rec := doRequest(srv, http.MethodGet, "/api/v1/devices", "",
		map[string]string{"Authorization": "Bearer wrong-token"})
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("错令牌的状态码 = %d, 期望 401", rec.Code)
	}

	// 带对的令牌放行。
	rec = doRequest(srv, http.MethodGet, "/api/v1/devices", "",
		map[string]string{"Authorization": "Bearer s3cret-token"})
	if rec.Code != http.StatusOK {
		t.Errorf("带对令牌的状态码 = %d, 期望 200", rec.Code)
	}
}

func TestConfirmWithoutTokenConfiguredFailsClosed(t *testing.T) {
	p := &fakeProvider{snap: testSnapshot()}
	srv := newTestServerWith(t, p) // 没配令牌

	rec := doRequest(srv, http.MethodPost, "/api/v1/hits/confirm",
		`{"device_code":"MD-0032"}`, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("没配令牌时派单的状态码 = %d, 期望 503", rec.Code)
	}
	env := decodeError(t, rec)
	if env.Error.Code != "DISPATCH_NOT_AVAILABLE" {
		t.Errorf("错误码 = %q, 期望 DISPATCH_NOT_AVAILABLE", env.Error.Code)
	}
	if len(p.requests) != 0 {
		t.Errorf("没配令牌也发出了派单请求 %d 条", len(p.requests))
	}
}

func TestMethodNotAllowed(t *testing.T) {
	srv := newTestServerWith(t, &fakeProvider{snap: testSnapshot()})
	rec := doRequest(srv, http.MethodPost, "/api/v1/devices", "", nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST 设备目录的状态码 = %d, 期望 405", rec.Code)
	}
	if code := decodeError(t, rec).Error.Code; code != "METHOD_NOT_ALLOWED" {
		t.Errorf("错误码 = %q, 期望 METHOD_NOT_ALLOWED", code)
	}
}

func TestHealthzAndMetricsAreAccessible(t *testing.T) {
	srv := newTestServerWith(t, &fakeProvider{snap: testSnapshot()})

	rec := doRequest(srv, http.MethodGet, "/healthz", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("健康检查状态码 = %d, 期望 200", rec.Code)
	}
	var health struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
		t.Fatalf("健康检查不是合法 JSON: %v", err)
	}
	if health.Status != "ok" {
		t.Errorf("健康检查 status = %q, 期望 ok", health.Status)
	}

	rec = doRequest(srv, http.MethodGet, "/metrics", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("运行指标状态码 = %d, 期望 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"dur_uptime_seconds",
		"dur_sse_connections_active",
		"dur_sse_events_published_total",
		"dur_sse_events_dropped_total",
		"dur_devices_total 2",
		"dur_hits_total 1",
		"dur_binding_rate",
		"dur_http_requests_total",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("运行指标缺少 %q", want)
		}
	}
}

func TestProviderFailureReturns503(t *testing.T) {
	srv := newTestServerWith(t, &failingProvider{})
	rec := doRequest(srv, http.MethodGet, "/api/v1/devices", "", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("数据源不可用时的状态码 = %d, 期望 503", rec.Code)
	}
	env := decodeError(t, rec)
	if env.Error.Code != "PROVIDER_UNAVAILABLE" {
		t.Errorf("错误码 = %q, 期望 PROVIDER_UNAVAILABLE", env.Error.Code)
	}
}

// failingProvider 装配失败的数��源。
type failingProvider struct{}

// Snapshot 永远失败。
func (failingProvider) Snapshot(context.Context) (*Snapshot, error) {
	return nil, errors.New("装配失败：读不到台账")
}

// Confirm 永远失败。
func (failingProvider) Confirm(context.Context, ConfirmRequest) (*ConfirmResult, error) {
	return nil, errors.New("装配失败：读不到台账")
}

// Dismiss 永远失败。
func (failingProvider) Dismiss(context.Context, DismissRequest) (*DismissResult, error) {
	return nil, errors.New("装配失败：读不到台账")
}

// ConfirmBinding 永远失败。
func (failingProvider) ConfirmBinding(context.Context, BindingRequest) (*BindingResult, error) {
	return nil, errors.New("装配失败：读不到台账")
}

// Adjudicate 永远失败。
func (failingProvider) Adjudicate(context.Context, AdjudicationRequest) (*AdjudicationResult, error) {
	return nil, errors.New("装配失败：读不到台账")
}
