package httpclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"device-utilization-review/internal/config"
	"device-utilization-review/internal/ingest/httpclient"
)

// tokenStore 按环境变量键名给凭据；缺失的键返回 false。
func tokenStore(values map[string]string) *config.CredentialStore {
	return config.NewCredentialStore(func(name string) (string, bool) {
		v, ok := values[name]
		return v, ok
	})
}

// noSleep 记录退避序列但不真的等。
func noSleep(record *[]time.Duration) func(time.Duration) {
	return func(d time.Duration) {
		*record = append(*record, d)
	}
}

// TestGetJSONSendsBearerAndQuery 取数请求要带对鉴权头与查询参数。
func TestGetJSONSendsBearerAndQuery(t *testing.T) {
	var gotAuth, gotPath, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	c := httpclient.New(httpclient.Options{
		BaseURL:       srv.URL,
		TokenProvider: tokenStore(map[string]string{"TEST_TOKEN": "tok-secret"}),
		TokenEnv:      "TEST_TOKEN",
	})
	var out struct {
		OK bool `json:"ok"`
	}
	q := url.Values{}
	q.Set("from", "2025-05-01T00:00:00Z")
	q.Set("step", "1d")
	if err := c.GetJSON(context.Background(), "/api/v1/devices/X/usage", q, "device_gateway", "X", &out); err != nil {
		t.Fatalf("取数失败: %v", err)
	}
	if gotAuth != "Bearer tok-secret" {
		t.Errorf("鉴权头 = %q, 期望 Bearer tok-secret", gotAuth)
	}
	if gotPath != "/api/v1/devices/X/usage" {
		t.Errorf("路径 = %q", gotPath)
	}
	if !strings.Contains(gotQuery, "step=1d") || !strings.Contains(gotQuery, "from=") {
		t.Errorf("查询参数 = %q", gotQuery)
	}
	if !out.OK {
		t.Error("响应未解出 ok=true")
	}
}

// TestMissingCredentialNoRequestIssued 凭据缺失时不发请求 ——
// 一条都发不出去，才谈得上「没取到 ≠ 取错了」。
func TestMissingCredentialNoRequestIssued(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := httpclient.New(httpclient.Options{
		BaseURL:       srv.URL,
		TokenProvider: tokenStore(map[string]string{}),
		TokenEnv:      "DEVICE_GATEWAY_TOKEN",
	})
	var out map[string]any
	err := c.GetJSON(context.Background(), "/api/v1/assets", nil, "asset_ledger", "", &out)
	if err == nil {
		t.Fatal("凭据缺失时应报错")
	}
	if got := config.CodeOf(err); got != string(config.CodeMissingCredential) {
		t.Errorf("错误码 = %q, 期望 CONFIG_MISSING_CREDENTIAL", got)
	}
	if atomic.LoadInt32(&hits) != 0 {
		t.Errorf("凭据缺失仍发了 %d 次请求", hits)
	}
}

// TestCredentialValueNeverLeaks 凭据真值不出现在错误信息里。
func TestCredentialValueNeverLeaks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"denied"}`))
	}))
	defer srv.Close()

	const secret = "super-secret-token-value"
	c := httpclient.New(httpclient.Options{
		BaseURL:       srv.URL,
		TokenProvider: tokenStore(map[string]string{"TEST_TOKEN": secret}),
		TokenEnv:      "TEST_TOKEN",
	})
	var out map[string]any
	err := c.GetJSON(context.Background(), "/api/v1/assets", nil, "asset_ledger", "", &out)
	if err == nil {
		t.Fatal("401 应报错")
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("错误信息里出现了凭据真值: %s", err.Error())
	}
	if httpclient.CodeOf(err) != string(httpclient.CodeAuthFailed) {
		t.Errorf("错误码 = %q, 期望 AUTH_FAILED", httpclient.CodeOf(err))
	}
	if httpclient.RetryableOf(err) {
		t.Error("401 不该重投")
	}
}

// TestStatusCodeMapping 状态码 → 错误码与可重试标记。
func TestStatusCodeMapping(t *testing.T) {
	cases := []struct {
		status    int
		wantCode  httpclient.Code
		retryable bool
	}{
		{401, httpclient.CodeAuthFailed, false},
		{403, httpclient.CodeAuthFailed, false},
		{404, httpclient.CodeEndpointNotFound, false},
		{400, httpclient.CodeUpstream4xx, false},
		{429, httpclient.CodeUpstream4xx, true},
		{500, httpclient.CodeUpstream5xx, true},
		{503, httpclient.CodeUpstream5xx, true},
	}
	for _, tc := range cases {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			var hits int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&hits, 1)
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()

			c := httpclient.New(httpclient.Options{
				BaseURL:       srv.URL,
				TokenProvider: tokenStore(map[string]string{"TEST_TOKEN": "t"}),
				TokenEnv:      "TEST_TOKEN",
				MaxRetries:    2,
				Sleep:         func(time.Duration) {},
			})
			var out map[string]any
			err := c.GetJSON(context.Background(), "/x", nil, "device_gateway", "D1", &out)
			if err == nil {
				t.Fatal("应报错")
			}
			if httpclient.CodeOf(err) != string(tc.wantCode) {
				t.Errorf("错误码 = %q, 期望 %q", httpclient.CodeOf(err), tc.wantCode)
			}
			if httpclient.RetryableOf(err) != tc.retryable {
				t.Errorf("可重试 = %v, 期望 %v", httpclient.RetryableOf(err), tc.retryable)
			}
			wantHits := int32(1)
			if tc.retryable {
				wantHits = 3
			}
			if atomic.LoadInt32(&hits) != wantHits {
				t.Errorf("请求次数 = %d, 期望 %d", hits, wantHits)
			}
		})
	}
}

// TestRetryBackoffSequenceDeterministic 重投的退避序列可复现。
func TestRetryBackoffSequenceDeterministic(t *testing.T) {
	var sleeps []time.Duration
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits, 1) < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"ok":1}`))
	}))
	defer srv.Close()

	c := httpclient.New(httpclient.Options{
		BaseURL:       srv.URL,
		TokenProvider: tokenStore(map[string]string{"TEST_TOKEN": "t"}),
		TokenEnv:      "TEST_TOKEN",
		MaxRetries:    3,
		Sleep:         noSleep(&sleeps),
	})
	var out map[string]any
	if err := c.GetJSON(context.Background(), "/x", nil, "device_gateway", "D1", &out); err != nil {
		t.Fatalf("重投后应成功: %v", err)
	}
	if len(sleeps) != 2 {
		t.Fatalf("退避次数 = %d, 期望 2", len(sleeps))
	}
	if sleeps[0] != 200*time.Millisecond || sleeps[1] != 400*time.Millisecond {
		t.Errorf("退避序列 = %v, 期望 [200ms 400ms]", sleeps)
	}

	// 再跑一遍，序列必须完全一致（故障可复现）。
	sleeps = nil
	var hits2 int32
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits2, 1) < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"ok":1}`))
	}))
	defer srv2.Close()
	c2 := httpclient.New(httpclient.Options{
		BaseURL:       srv2.URL,
		TokenProvider: tokenStore(map[string]string{"TEST_TOKEN": "t"}),
		TokenEnv:      "TEST_TOKEN",
		MaxRetries:    3,
		Sleep:         noSleep(&sleeps),
	})
	if err := c2.GetJSON(context.Background(), "/x", nil, "device_gateway", "D1", &out); err != nil {
		t.Fatalf("重投后应成功: %v", err)
	}
	if len(sleeps) != 2 || sleeps[0] != 200*time.Millisecond || sleeps[1] != 400*time.Millisecond {
		t.Errorf("两次运行的退避序列不一致: %v", sleeps)
	}
}

// TestBodyTooLarge 响应体超上限要报错，不能撑爆内存。
func TestBodyTooLarge(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 4096)))
	}))
	defer srv.Close()

	c := httpclient.New(httpclient.Options{
		BaseURL:       srv.URL,
		TokenProvider: tokenStore(map[string]string{"TEST_TOKEN": "t"}),
		TokenEnv:      "TEST_TOKEN",
		MaxBodyBytes:  128,
	})
	var out map[string]any
	err := c.GetJSON(context.Background(), "/x", nil, "device_gateway", "D1", &out)
	if err == nil {
		t.Fatal("超限应报错")
	}
	if httpclient.CodeOf(err) != string(httpclient.CodeBodyTooLarge) {
		t.Errorf("错误码 = %q, 期望 UPSTREAM_BODY_TOO_LARGE", httpclient.CodeOf(err))
	}
}

// TestNonJSONBody 响应不是 JSON 要报 PAYLOAD_INVALID。
func TestNonJSONBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html>502 Bad Gateway</html>"))
	}))
	defer srv.Close()

	c := httpclient.New(httpclient.Options{
		BaseURL:       srv.URL,
		TokenProvider: tokenStore(map[string]string{"TEST_TOKEN": "t"}),
		TokenEnv:      "TEST_TOKEN",
	})
	var out map[string]any
	err := c.GetJSON(context.Background(), "/x", nil, "device_gateway", "D1", &out)
	if err == nil {
		t.Fatal("非 JSON 应报错")
	}
	if httpclient.CodeOf(err) != string(httpclient.CodePayloadInvalid) {
		t.Errorf("错误码 = %q, 期望 PAYLOAD_INVALID", httpclient.CodeOf(err))
	}
}

// TestTimeout 上游超时归为可重试的超时错误。
func TestTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := httpclient.New(httpclient.Options{
		BaseURL:       srv.URL,
		TokenProvider: tokenStore(map[string]string{"TEST_TOKEN": "t"}),
		TokenEnv:      "TEST_TOKEN",
		Timeout:       60 * time.Millisecond,
		MaxRetries:    1,
		Sleep:         func(time.Duration) {},
	})
	var out map[string]any
	err := c.GetJSON(context.Background(), "/x", nil, "device_gateway", "D1", &out)
	if err == nil {
		t.Fatal("超时应报错")
	}
	if httpclient.CodeOf(err) != string(httpclient.CodeUpstreamTimeout) {
		t.Errorf("错误码 = %q, 期望 UPSTREAM_TIMEOUT", httpclient.CodeOf(err))
	}
	if !httpclient.RetryableOf(err) {
		t.Error("超时应可重试")
	}
}

// TestConnectionRefused 连不上上游归为可重试的不可用错误。
func TestConnectionRefused(t *testing.T) {
	// 先占一个端口再放掉，拿到一个确定没人监听的地址。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("占端口失败: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	c := httpclient.New(httpclient.Options{
		BaseURL:       "http://" + addr,
		TokenProvider: tokenStore(map[string]string{"TEST_TOKEN": "t"}),
		TokenEnv:      "TEST_TOKEN",
		MaxRetries:    1,
		Sleep:         func(time.Duration) {},
	})
	var out map[string]any
	err = c.GetJSON(context.Background(), "/x", nil, "device_gateway", "D1", &out)
	if err == nil {
		t.Fatal("连不上应报错")
	}
	if httpclient.CodeOf(err) != string(httpclient.CodeUpstreamUnavailable) {
		t.Errorf("错误码 = %q, 期望 UPSTREAM_UNAVAILABLE", httpclient.CodeOf(err))
	}
	if !httpclient.RetryableOf(err) {
		t.Error("连不上应可重试")
	}
}

// TestErrorCarriesStageAndDeviceKey 错误要能定位到接缝与具体设备。
func TestErrorCarriesStageAndDeviceKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	c := httpclient.New(httpclient.Options{
		BaseURL:       srv.URL,
		TokenProvider: tokenStore(map[string]string{"TEST_TOKEN": "t"}),
		TokenEnv:      "TEST_TOKEN",
	})
	var out map[string]any
	err := c.GetJSON(context.Background(), "/x", nil, "device_gateway", "VN-8821", &out)
	if err == nil {
		t.Fatal("404 应报错")
	}
	msg := err.Error()
	if !strings.Contains(msg, "device_gateway") || !strings.Contains(msg, "VN-8821") {
		t.Errorf("错误信息应含阶段与设备键: %s", msg)
	}
	var ce *httpclient.Error
	if !errors.As(err, &ce) {
		t.Fatal("应能取到 *httpclient.Error")
	}
	if ce.Stage != "device_gateway" || ce.DeviceKey != "VN-8821" {
		t.Errorf("阶段/设备键 = %s/%s", ce.Stage, ce.DeviceKey)
	}
}

// TestPagerDetectsCursorLoop 游标重复出现判定为死循环并中止。
func TestPagerDetectsCursorLoop(t *testing.T) {
	p := httpclient.NewPager(0, "device_gateway")
	if _, err := p.Next("c1"); err != nil {
		t.Fatalf("首个游标应通过: %v", err)
	}
	if _, err := p.Next("c2"); err != nil {
		t.Fatalf("第二个游标应通过: %v", err)
	}
	_, err := p.Next("c1")
	if err == nil {
		t.Fatal("重复游标应报错")
	}
	if httpclient.CodeOf(err) != string(httpclient.CodePaginationLoop) {
		t.Errorf("错误码 = %q, 期望 UPSTREAM_PAGINATION_LOOP", httpclient.CodeOf(err))
	}
}

// TestPagerRespectsMaxPages 页数超限要中止（不静默截断）。
func TestPagerRespectsMaxPages(t *testing.T) {
	p := httpclient.NewPager(2, "asset_ledger")
	if _, err := p.Next("c1"); err != nil {
		t.Fatalf("第一页应通过: %v", err)
	}
	if _, err := p.Next("c2"); err != nil {
		t.Fatalf("第二页应通过: %v", err)
	}
	_, err := p.Next("c3")
	if err == nil {
		t.Fatal("超页数应报错")
	}
	if !strings.Contains(err.Error(), "上限") {
		t.Errorf("错误信息应说明上限: %s", err.Error())
	}
}

// TestBaseURLMissing 未配置基址要报错而不是发出畸形请求。
func TestBaseURLMissing(t *testing.T) {
	c := httpclient.New(httpclient.Options{
		TokenProvider: tokenStore(map[string]string{"TEST_TOKEN": "t"}),
		TokenEnv:      "TEST_TOKEN",
	})
	var out map[string]any
	err := c.GetJSON(context.Background(), "/x", nil, "device_gateway", "D1", &out)
	if err == nil {
		t.Fatal("缺基址应报错")
	}
	if httpclient.CodeOf(err) != string(httpclient.CodeEndpointNotFound) {
		t.Errorf("错误码 = %q, 期望 ENDPOINT_NOT_FOUND", httpclient.CodeOf(err))
	}
}

// TestDecodeJSONIntoTypedStruct 响应体能解进带标签的结构体。
func TestDecodeJSONIntoTypedStruct(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []int{1, 2, 3}})
	}))
	defer srv.Close()

	c := httpclient.New(httpclient.Options{
		BaseURL:       srv.URL,
		TokenProvider: tokenStore(map[string]string{"TEST_TOKEN": "t"}),
		TokenEnv:      "TEST_TOKEN",
	})
	var out struct {
		Items []int `json:"items"`
	}
	if err := c.GetJSON(context.Background(), "/x", nil, "asset_ledger", "", &out); err != nil {
		t.Fatalf("取数失败: %v", err)
	}
	if len(out.Items) != 3 {
		t.Errorf("解出 %d 条, 期望 3", len(out.Items))
	}
}

// TestBackoffIsDeterministic 退避时长函数本身是确定的。
func TestBackoffIsDeterministic(t *testing.T) {
	want := []time.Duration{200 * time.Millisecond, 400 * time.Millisecond, 600 * time.Millisecond}
	for i, w := range want {
		if got := httpclient.Backoff(i + 1); got != w {
			t.Errorf("第 %d 次退避 = %v, 期望 %v", i+1, got, w)
		}
	}
	if got := httpclient.Backoff(0); got != 200*time.Millisecond {
		t.Errorf("第 0 次退避 = %v", got)
	}
	if got := httpclient.Backoff(100); got != 2*time.Second {
		t.Errorf("退避上限 = %v, 期望 2s", got)
	}
}
