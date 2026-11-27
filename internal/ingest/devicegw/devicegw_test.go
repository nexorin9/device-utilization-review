package devicegw_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"device-utilization-review/internal/config"
	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/ingest/devicegw"
	"device-utilization-review/internal/ingest/httpclient"
)

const okUsageBody = `{
  "device_code": "VN-8821",
  "dept_code": "1001",
  "points": [
    {"metric_name": "usage_count", "value": 6, "ts": "2025-05-02T09:30:00Z", "dept_code": "1001"},
    {"metric_name": "usage_count", "value": 6, "ts": "2025-05-03T08:00:00Z", "dept_code": "1001"}
  ],
  "next_cursor": ""
}`

// tokenStore 给凭据；缺失的键返回 false。
func tokenStore(values map[string]string) *config.CredentialStore {
	return config.NewCredentialStore(func(name string) (string, bool) {
		v, ok := values[name]
		return v, ok
	})
}

// newSource 建一个指向测试服务器的取数源。
func newSource(baseURL string, codes []string) *devicegw.Source {
	return devicegw.NewSource(devicegw.Options{
		BaseURL:       baseURL,
		TokenProvider: tokenStore(map[string]string{"DEVICE_GATEWAY_TOKEN": "gw-token"}),
		TokenEnv:      "DEVICE_GATEWAY_TOKEN",
		Sleep:         func(time.Duration) {},
	}, codes)
}

// TestFetchDeviceProducesCanonicalRows 取到的点要落成统一原始行。
func TestFetchDeviceProducesCanonicalRows(t *testing.T) {
	var gotPath, gotQuery, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery, gotAuth = r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")
		_, _ = w.Write([]byte(okUsageBody))
	}))
	defer srv.Close()

	src := newSource(srv.URL, []string{"VN-8821"})
	rows, err := src.FetchDevice(context.Background(), "VN-8821", ingest.Window{})
	if err != nil {
		t.Fatalf("取数失败: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("原始行数 = %d, 期望 2", len(rows))
	}
	if gotPath != "/api/v1/devices/VN-8821/usage" {
		t.Errorf("路径 = %q", gotPath)
	}
	if !strings.Contains(gotQuery, "step=1d") {
		t.Errorf("查询参数缺 step: %q", gotQuery)
	}
	if gotAuth != "Bearer gw-token" {
		t.Errorf("鉴权头 = %q", gotAuth)
	}
	r0 := rows[0]
	if r0.Fields[ingest.ColAssetNo] != "VN-8821" {
		t.Errorf("设备编号 = %q", r0.Fields[ingest.ColAssetNo])
	}
	if r0.Fields[ingest.ColItemCode] != "usage_count" {
		t.Errorf("指标名 = %q", r0.Fields[ingest.ColItemCode])
	}
	if r0.Fields[ingest.ColQuantity] != "6" {
		t.Errorf("数量 = %q", r0.Fields[ingest.ColQuantity])
	}
	if r0.Fields[ingest.ColCheckTime] != "2025-05-02T09:30:00Z" {
		t.Errorf("时间 = %q", r0.Fields[ingest.ColCheckTime])
	}
	if r0.Fields[ingest.ColDeptCode] != "1001" {
		t.Errorf("科室 = %q", r0.Fields[ingest.ColDeptCode])
	}
	// 证据锚点要能定位到具体设备与具体点。
	if !strings.Contains(r0.Source, "VN-8821") || r0.Line != 1 {
		t.Errorf("证据锚点 = %s:%d", r0.Source, r0.Line)
	}
	if !strings.Contains(r0.RawLine, "usage_count") {
		t.Errorf("原始文本应保留: %q", r0.RawLine)
	}
}

// TestFetchDeviceProducesFactRows 这一路要能走公共管线产出事实行。
func TestFetchDeviceProducesFactRows(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(okUsageBody))
	}))
	defer srv.Close()

	src := newSource(srv.URL, []string{"VN-8821"})
	col, err := src.Collect(context.Background(), nil, ingest.Window{})
	if err != nil {
		t.Fatalf("采集失败: %v", err)
	}
	if col.Stats.Facts != 2 || col.Stats.Skipped != 0 {
		t.Fatalf("事实行 %d / 跳过 %d, 期望 2 / 0", col.Stats.Facts, col.Stats.Skipped)
	}
	f := col.Facts[0]
	if f.EntityKey != "VN-8821" || f.Metric != "usage_count" || f.Value != 6 {
		t.Errorf("事实行 = %+v", f)
	}
	if f.TS.Format("2006-01-02T15:04:05Z") != "2025-05-02T09:30:00Z" {
		t.Errorf("事实时间 = %s", f.TS.Format(time.RFC3339))
	}
}

// TestFieldRenameRejected 上游把字段改名要报错，不能产出空事实行。
func TestFieldRenameRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"points":[{"metric":"usage_count","value":6,"ts":"2025-05-02T09:30:00Z"}]}`))
	}))
	defer srv.Close()

	src := newSource(srv.URL, []string{"VN-8821"})
	_, err := src.FetchDevice(context.Background(), "VN-8821", ingest.Window{})
	if err == nil {
		t.Fatal("字段改名应报错")
	}
	if httpclient.CodeOf(err) != string(httpclient.CodePayloadInvalid) {
		t.Errorf("错误码 = %q, 期望 PAYLOAD_INVALID", httpclient.CodeOf(err))
	}
	if !strings.Contains(err.Error(), "metric_name") {
		t.Errorf("错误信息应指出缺哪个字段: %s", err.Error())
	}
}

// TestMissingValueRejected 缺 value 字段要报错（0 是合法值，不能混）。
func TestMissingValueRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"points":[{"metric_name":"usage_count","ts":"2025-05-02T09:30:00Z"}]}`))
	}))
	defer srv.Close()

	src := newSource(srv.URL, []string{"VN-8821"})
	_, err := src.FetchDevice(context.Background(), "VN-8821", ingest.Window{})
	if err == nil {
		t.Fatal("缺 value 应报错")
	}
	if httpclient.CodeOf(err) != string(httpclient.CodePayloadInvalid) {
		t.Errorf("错误码 = %q", httpclient.CodeOf(err))
	}
}

// TestZeroValueAccepted 量值为 0 是合法的（设备真的一次都没用）。
func TestZeroValueAccepted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"points":[{"metric_name":"usage_count","value":0,"ts":"2025-05-02T09:30:00Z"}]}`))
	}))
	defer srv.Close()

	src := newSource(srv.URL, []string{"VN-8821"})
	rows, err := src.FetchDevice(context.Background(), "VN-8821", ingest.Window{})
	if err != nil {
		t.Fatalf("取数失败: %v", err)
	}
	if len(rows) != 1 || rows[0].Fields[ingest.ColQuantity] != "0" {
		t.Errorf("量值为 0 应被接受: %+v", rows)
	}
}

// TestNonJSONRejected 响应不是 JSON 要报错。
func TestNonJSONRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html>网关错误</html>"))
	}))
	defer srv.Close()

	src := newSource(srv.URL, []string{"VN-8821"})
	_, err := src.FetchDevice(context.Background(), "VN-8821", ingest.Window{})
	if err == nil {
		t.Fatal("非 JSON 应报错")
	}
	if httpclient.CodeOf(err) != string(httpclient.CodePayloadInvalid) {
		t.Errorf("错误码 = %q", httpclient.CodeOf(err))
	}
}

// TestUnixMillisTimestamp ts 给 Unix 毫秒也要能解。
func TestUnixMillisTimestamp(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"points":[{"metric_name":"usage_count","value":6,"ts":1746171000000}]}`))
	}))
	defer srv.Close()

	src := newSource(srv.URL, []string{"VN-8821"})
	rows, err := src.FetchDevice(context.Background(), "VN-8821", ingest.Window{})
	if err != nil {
		t.Fatalf("取数失败: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("行数 = %d", len(rows))
	}
	ts, err := time.Parse(time.RFC3339, rows[0].Fields[ingest.ColCheckTime])
	if err == nil {
		t.Fatalf("原始时间应保持原样以便统一解析: %q", rows[0].Fields[ingest.ColCheckTime])
	}
	_ = ts
}

// TestStatusCodesFailurePaths 401 / 404 / 5xx 各自的错误语义。
func TestStatusCodesFailurePaths(t *testing.T) {
	cases := []struct {
		status   int
		wantCode httpclient.Code
	}{
		{401, httpclient.CodeAuthFailed},
		{404, httpclient.CodeEndpointNotFound},
		{500, httpclient.CodeUpstream5xx},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
		}))
		src := newSource(srv.URL, []string{"VN-8821"})
		_, err := src.FetchDevice(context.Background(), "VN-8821", ingest.Window{})
		if err == nil {
			srv.Close()
			t.Fatalf("HTTP %d 应报错", tc.status)
		}
		if httpclient.CodeOf(err) != string(tc.wantCode) {
			t.Errorf("HTTP %d 错误码 = %q, 期望 %q", tc.status, httpclient.CodeOf(err), tc.wantCode)
		}
		// 错误信息要能定位到接缝与设备。
		if !strings.Contains(err.Error(), "VN-8821") {
			t.Errorf("HTTP %d 错误信息缺设备键: %s", tc.status, err.Error())
		}
		srv.Close()
	}
}

// TestPaginationPullsAllPages 有游标就翻到最后一页。
func TestPaginationPullsAllPages(t *testing.T) {
	var pages int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&pages, 1)
		if n == 1 {
			_, _ = w.Write([]byte(`{"points":[{"metric_name":"usage_count","value":6,"ts":"2025-05-02T09:30:00Z"}],"next_cursor":"c2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"points":[{"metric_name":"usage_count","value":3,"ts":"2025-05-03T08:00:00Z"}]}`))
	}))
	defer srv.Close()

	src := newSource(srv.URL, []string{"VN-8821"})
	rows, err := src.FetchDevice(context.Background(), "VN-8821", ingest.Window{})
	if err != nil {
		t.Fatalf("取数失败: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("行数 = %d, 期望 2", len(rows))
	}
	if atomic.LoadInt32(&pages) != 2 {
		t.Errorf("请求次数 = %d, 期望 2", pages)
	}
	if rows[1].Line != 2 {
		t.Errorf("跨页行号应连续: %d", rows[1].Line)
	}
}

// TestCursorLoopAborts 游标原地打转要中止，不能死循环。
func TestCursorLoopAborts(t *testing.T) {
	var pages int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&pages, 1)
		_, _ = w.Write([]byte(`{"points":[{"metric_name":"usage_count","value":6,"ts":"2025-05-02T09:30:00Z"}],"next_cursor":"same"}`))
	}))
	defer srv.Close()

	src := newSource(srv.URL, []string{"VN-8821"})
	_, err := src.FetchDevice(context.Background(), "VN-8821", ingest.Window{})
	if err == nil {
		t.Fatal("游标死循环应报错")
	}
	if httpclient.CodeOf(err) != string(httpclient.CodePaginationLoop) {
		t.Errorf("错误码 = %q, 期望 UPSTREAM_PAGINATION_LOOP", httpclient.CodeOf(err))
	}
	if atomic.LoadInt32(&pages) > 3 {
		t.Errorf("请求次数 = %d, 死循环应被及时中止", pages)
	}
}

// TestWindowFiltering 窗口外的点要被过滤并计数。
func TestWindowFiltering(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(okUsageBody))
	}))
	defer srv.Close()

	src := newSource(srv.URL, []string{"VN-8821"})
	from, _ := time.Parse(time.RFC3339, "2025-05-03T00:00:00Z")
	to, _ := time.Parse(time.RFC3339, "2025-05-04T00:00:00Z")
	rows, err := src.FetchDevice(context.Background(), "VN-8821", ingest.Window{From: from, To: to})
	if err != nil {
		t.Fatalf("取数失败: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("窗口内行数 = %d, 期望 1", len(rows))
	}
	if src.Stats().OutOfWindow != 1 {
		t.Errorf("窗口外计数 = %d, 期望 1", src.Stats().OutOfWindow)
	}
}

// TestMissingCredentialNoRequest 凭据缺失时不发请求。
func TestMissingCredentialNoRequest(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(okUsageBody))
	}))
	defer srv.Close()

	src := devicegw.NewSource(devicegw.Options{
		BaseURL:       srv.URL,
		TokenProvider: tokenStore(map[string]string{}),
		TokenEnv:      "DEVICE_GATEWAY_TOKEN",
	}, []string{"VN-8821"})
	_, err := src.FetchDevice(context.Background(), "VN-8821", ingest.Window{})
	if err == nil {
		t.Fatal("凭据缺失应报错")
	}
	if got := config.CodeOf(err); got != string(config.CodeMissingCredential) {
		t.Errorf("错误码 = %q, 期望 CONFIG_MISSING_CREDENTIAL", got)
	}
	if atomic.LoadInt32(&hits) != 0 {
		t.Errorf("凭据缺失仍发了 %d 次请求", hits)
	}
}

// TestCredentialValueNeverLeaks 凭据真值不进错误信息。
func TestCredentialValueNeverLeaks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	src := devicegw.NewSource(devicegw.Options{
		BaseURL:       srv.URL,
		TokenProvider: tokenStore(map[string]string{"DEVICE_GATEWAY_TOKEN": "gw-super-secret"}),
		TokenEnv:      "DEVICE_GATEWAY_TOKEN",
	}, []string{"VN-8821"})
	_, err := src.FetchDevice(context.Background(), "VN-8821", ingest.Window{})
	if err == nil {
		t.Fatal("401 应报错")
	}
	if strings.Contains(err.Error(), "gw-super-secret") {
		t.Errorf("错误信息里出现了凭据真值: %s", err.Error())
	}
}

// TestFetchAcrossDevices 多台设备一次取完。
func TestFetchAcrossDevices(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(okUsageBody))
	}))
	defer srv.Close()

	src := newSource(srv.URL, []string{"VN-8821", "MD-0031"})
	rows, err := src.Fetch(context.Background(), ingest.Window{})
	if err != nil {
		t.Fatalf("取数失败: %v", err)
	}
	if len(rows) != 4 {
		t.Fatalf("行数 = %d, 期望 4", len(rows))
	}
	if src.Stats().Devices != 2 {
		t.Errorf("设备台数 = %d, 期望 2", src.Stats().Devices)
	}
}

// TestBareArrayResponse 上游直接返回数组也能解。
func TestBareArrayResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"metric_name":"usage_count","value":6,"ts":"2025-05-02T09:30:00Z"}]`))
	}))
	defer srv.Close()

	src := newSource(srv.URL, []string{"VN-8821"})
	rows, err := src.FetchDevice(context.Background(), "VN-8821", ingest.Window{})
	if err != nil {
		t.Fatalf("取数失败: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("行数 = %d, 期望 1", len(rows))
	}
}
