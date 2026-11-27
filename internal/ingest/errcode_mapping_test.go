package ingest_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"device-utilization-review/internal/config"
	"device-utilization-review/internal/errcode"
	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/ingest/devicegw"
	"device-utilization-review/internal/ingest/filedrop"
	"device-utilization-review/internal/ingest/queue"
)

// 错误码映射：上游返回什么，程序就报什么码，且可重试标记必须与统一表一致。
// 这一组断言是排查的底线 —— 「401 报成超时」「5xx 报成不可重试」这类错位，
// 会让信息科把时间浪费在重试上。

// gatewayStub 起一个只会回固定状态码的设备采集接口替身。
func gatewayStub(t *testing.T, status int, body string, delay time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if delay > 0 {
			time.Sleep(delay)
		}
		w.WriteHeader(status)
		if body != "" {
			_, _ = w.Write([]byte(body))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// collectGateway 用设备采集接口跑一轮取数，返回错误。
func collectGateway(t *testing.T, srv *httptest.Server, timeout time.Duration) error {
	t.Helper()
	store := config.NewCredentialStore(func(name string) (string, bool) {
		if name == "DEVICE_GATEWAY_TOKEN" {
			return "gw-token", true
		}
		return "", false
	})
	src := devicegw.NewSource(devicegw.Options{
		BaseURL:       srv.URL,
		TokenProvider: store,
		TokenEnv:      "DEVICE_GATEWAY_TOKEN",
		Timeout:       timeout,
		MaxRetries:    0,
		Sleep:         func(time.Duration) {},
	}, []string{"VN-8821"})
	_, err := src.Collect(context.Background(), nil, ingest.Window{})
	return err
}

// TestUpstream401MapsToAuthFailedNotRetryable 上游 401 → AUTH_FAILED，不可重试。
func TestUpstream401MapsToAuthFailedNotRetryable(t *testing.T) {
	srv := gatewayStub(t, http.StatusUnauthorized, `{"error":"token invalid"}`, 0)
	err := collectGateway(t, srv, 2*time.Second)
	if err == nil {
		t.Fatal("401 应报错")
	}
	if got := errcode.CodeOf(err); got != "AUTH_FAILED" {
		t.Errorf("错误码 = %q, 期望 AUTH_FAILED", got)
	}
	if errcode.RetryableOf(err) {
		t.Error("401 不可重试：重投仍会被拒")
	}
	if !errcode.Is(err, errcode.CodeAuthFailed) {
		t.Errorf("错误应能被识别为 AUTH_FAILED: %v", err)
	}
}

// TestUpstream5xxMapsToUpstream5xxRetryable 上游 5xx → UPSTREAM_5XX，可重试。
func TestUpstream5xxMapsToUpstream5xxRetryable(t *testing.T) {
	srv := gatewayStub(t, http.StatusInternalServerError, `{"error":"boom"}`, 0)
	err := collectGateway(t, srv, 2*time.Second)
	if err == nil {
		t.Fatal("5xx 应报错")
	}
	if got := errcode.CodeOf(err); got != "UPSTREAM_5XX" {
		t.Errorf("错误码 = %q, 期望 UPSTREAM_5XX", got)
	}
	if !errcode.RetryableOf(err) {
		t.Error("5xx 应可重试")
	}
}

// TestUpstreamTimeoutMapsToTimeoutRetryable 上游超时 → UPSTREAM_TIMEOUT，可重试。
func TestUpstreamTimeoutMapsToTimeoutRetryable(t *testing.T) {
	srv := gatewayStub(t, http.StatusOK, `{"points":[]}`, 300*time.Millisecond)
	err := collectGateway(t, srv, 50*time.Millisecond)
	if err == nil {
		t.Fatal("超时应报错")
	}
	if got := errcode.CodeOf(err); got != "UPSTREAM_TIMEOUT" {
		t.Errorf("错误码 = %q, 期望 UPSTREAM_TIMEOUT", got)
	}
	if !errcode.RetryableOf(err) {
		t.Error("超时应可重试")
	}
}

// TestUpstream404MapsToEndpointNotFound 上游 404 → ENDPOINT_NOT_FOUND，不可重试。
func TestUpstream404MapsToEndpointNotFound(t *testing.T) {
	srv := gatewayStub(t, http.StatusNotFound, `{"error":"not found"}`, 0)
	err := collectGateway(t, srv, 2*time.Second)
	if err == nil {
		t.Fatal("404 应报错")
	}
	if got := errcode.CodeOf(err); got != "ENDPOINT_NOT_FOUND" {
		t.Errorf("错误码 = %q, 期望 ENDPOINT_NOT_FOUND", got)
	}
	if errcode.RetryableOf(err) {
		t.Error("404 不可重试：路径错了要改配置")
	}
}

// TestQueueFullMapsToRetryableQueueFull 队列满 → QUEUE_FULL，可重试。
func TestQueueFullMapsToRetryableQueueFull(t *testing.T) {
	q, err := queue.New(queue.Options{MaxInMemory: 1})
	if err != nil {
		t.Fatalf("建队列失败: %v", err)
	}
	base := time.Date(2025, 5, 2, 9, 30, 0, 0, time.UTC)
	row := ingest.FactRow{EntityKey: "A", Metric: "usage_count", TS: base, Value: 1}
	if err := q.Push(context.Background(), []ingest.FactRow{row}); err != nil {
		t.Fatalf("第一条应受理: %v", err)
	}
	err = q.Push(context.Background(), []ingest.FactRow{row})
	if err == nil {
		t.Fatal("队列满了应报错")
	}
	if got := errcode.CodeOf(err); got != "QUEUE_FULL" {
		t.Errorf("错误码 = %q, 期望 QUEUE_FULL", got)
	}
	if !errcode.RetryableOf(err) {
		t.Error("队列满应可重试")
	}
}

// TestEncodingUnsupportedMapsToStructuredCode 厂商文件编码认不出来时，
// 报 ENCODING_UNSUPPORTED，且这份文件不混进任何判定。
func TestEncodingUnsupportedMapsToStructuredCode(t *testing.T) {
	dir := t.TempDir()
	// 一行合法表头 + 一行两种编码都解不出来的字节。
	body := []byte("asset_no,check_time,item_code,quantity\n")
	body = append(body, []byte{0xff, 0xfe, 0xff, 0xfe, 0xff, 0xfe, 0xff, 0xfe, '\n'}...)
	path := filepath.Join(dir, "vendor_usage_bad.csv")
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatalf("写样例失败: %v", err)
	}

	res, err := filedrop.ReadDir(dir, "vendor_usage", filedrop.DefaultOptions())
	if err != nil {
		t.Fatalf("读取样例失败: %v", err)
	}
	if len(res.Errors) != 1 {
		t.Fatalf("文件级错误 %d 条, 期望 1 条", len(res.Errors))
	}
	if res.Errors[0].Code != errcode.CodeEncodingUnsupported {
		t.Errorf("错误码 = %q, 期望 ENCODING_UNSUPPORTED", res.Errors[0].Code)
	}
	if res.Stats.EncodingUnsupported != 1 {
		t.Errorf("编码不支持计数 = %d, 期望 1", res.Stats.EncodingUnsupported)
	}
	if len(res.Rows) != 0 {
		t.Errorf("读不出来的文件不该产出事实行，实际 %d 行", len(res.Rows))
	}
}

// TestEveryRaisedCodeIsRegisteredInUnifiedTable 各条接缝实际报出来的码
// 都必须登记在统一错误码表里 —— 没进表的码不该被自动重投，也不该在排查时
// 变成「只有本条接缝认识的黑话」。
func TestEveryRaisedCodeIsRegisteredInUnifiedTable(t *testing.T) {
	raised := []errcode.Code{
		errcode.CodeConfigMissingCredential,
		errcode.CodeAuthFailed,
		errcode.CodeEndpointNotFound,
		errcode.CodeUpstreamTimeout,
		errcode.CodeUpstream5xx,
		errcode.CodeQueueFull,
		errcode.CodePayloadInvalid,
		errcode.CodeEncodingUnsupported,
		errcode.CodePartialSuccess,
	}
	for _, c := range raised {
		spec, ok := errcode.Lookup(c)
		if !ok {
			t.Errorf("错误码 %s 没登记在统一表里", c)
			continue
		}
		if spec.Meaning == "" {
			t.Errorf("错误码 %s 没有说明", c)
		}
	}
}
