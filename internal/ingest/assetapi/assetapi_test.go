package assetapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"device-utilization-review/internal/config"
	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/ingest/assetapi"
	"device-utilization-review/internal/ingest/httpclient"
)

// okAssetsBody 一份脱敏台账样例（字段名与 spec.md 的台账字段规范一致）。
const okAssetsBody = `{
  "items": [
    {"asset_no":"ZC-2023-0417","name":"数字化X线摄影机","model":"DR-500",
     "reg_cert_no":"国械注准20232060123","udi_di":"(69)10814000001234",
     "dept_code":"1001","status":"在用","purchase_date":"2023-03-15",
     "install_date":"2023-04-01","device_alias":"VN-8821;MD-0031"},
    {"asset_no":"ZC-2022-0308","name":"全身超声诊断仪","model":"US-9",
     "reg_cert_no":"国械注准20222050456","udi_di":"(69)10814000002345",
     "dept_code":"1002","status":"在用","purchase_date":"2022-06-20",
     "install_date":"2022-07-10","device_alias":"MD-0032"}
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

// newSource 建一个指向测试服务器的台账取数源。
func newSource(baseURL string) *assetapi.Source {
	return assetapi.NewSource(assetapi.Options{
		BaseURL:       baseURL,
		TokenProvider: tokenStore(map[string]string{"ASSET_TOKEN": "asset-token"}),
		TokenEnv:      "ASSET_TOKEN",
		Sleep:         func(time.Duration) {},
	})
}

// TestFetchProducesLedgerRows 台账这一路取到的条目要落成归一原始行。
func TestFetchProducesLedgerRows(t *testing.T) {
	var gotPath, gotQuery, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery, gotAuth = r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")
		_, _ = w.Write([]byte(okAssetsBody))
	}))
	defer srv.Close()

	src := assetapi.NewSource(assetapi.Options{
		BaseURL:       srv.URL,
		TokenProvider: tokenStore(map[string]string{"ASSET_TOKEN": "asset-token"}),
		TokenEnv:      "ASSET_TOKEN",
		Dept:          "1001",
		Category:      "影像",
	})
	rows, err := src.Fetch(context.Background(), ingest.Window{})
	if err != nil {
		t.Fatalf("取数失败: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("行数 = %d, 期望 2", len(rows))
	}
	if gotPath != "/api/v1/assets" {
		t.Errorf("路径 = %q", gotPath)
	}
	if !strings.Contains(gotQuery, "dept=1001") || !strings.Contains(gotQuery, "category=%E5%BD%B1%E5%83%8F") {
		t.Errorf("查询参数缺科室或类别: %q", gotQuery)
	}
	if gotAuth != "Bearer asset-token" {
		t.Errorf("鉴权头 = %q", gotAuth)
	}

	r0 := rows[0]
	if r0.Fields[ingest.ColAssetNo] != "ZC-2023-0417" {
		t.Errorf("权威实体键 = %q", r0.Fields[ingest.ColAssetNo])
	}
	if r0.Fields[ingest.ColModel] != "DR-500" {
		t.Errorf("型号 = %q", r0.Fields[ingest.ColModel])
	}
	if r0.Fields[ingest.ColRegCertNo] != "国械注准20232060123" {
		t.Errorf("注册证号 = %q", r0.Fields[ingest.ColRegCertNo])
	}
	if r0.Fields[ingest.ColUDIDI] != "(69)10814000001234" {
		t.Errorf("UDI = %q", r0.Fields[ingest.ColUDIDI])
	}
	if r0.Fields[ingest.ColStatus] != "在用" {
		t.Errorf("台账状态 = %q", r0.Fields[ingest.ColStatus])
	}
	if r0.Fields[ingest.ColPurchaseDate] != "2023-03-15" || r0.Fields[ingest.ColInstallDate] != "2023-04-01" {
		t.Errorf("采购/安装日期 = %q / %q", r0.Fields[ingest.ColPurchaseDate], r0.Fields[ingest.ColInstallDate])
	}
	if r0.Fields[ingest.ColDeviceAlias] != "VN-8821;MD-0031" {
		t.Errorf("厂商侧编号 = %q", r0.Fields[ingest.ColDeviceAlias])
	}
	// 证据锚点：原始 JSON 文本保真，行号连续。
	if r0.Line != 1 || rows[1].Line != 2 {
		t.Errorf("行号 = %d / %d", r0.Line, rows[1].Line)
	}
	if !strings.Contains(r0.RawLine, "ZC-2023-0417") {
		t.Errorf("原始文本应保留: %q", r0.RawLine)
	}
}

// TestFetchRowsFeedEntityLedger 台账这一路的产出要能直接喂给权威实体索引。
//
// 这一条是本任务的落点：asset_no 是权威实体键，台账接口是权威实体源 ——
// 它的行进了实体索引，厂商流水里的 device_code 才有地方绑。
func TestFetchRowsFeedEntityLedger(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(okAssetsBody))
	}))
	defer srv.Close()

	src := newSource(srv.URL)
	rows, err := src.Fetch(context.Background(), ingest.Window{})
	if err != nil {
		t.Fatalf("取数失败: %v", err)
	}
	ledger := entity.LedgerFromRawRows(rows)

	a, ok := ledger.Asset("ZC-2023-0417")
	if !ok {
		t.Fatal("台账里查不到 ZC-2023-0417")
	}
	if a.Name != "数字化X线摄影机" || a.Model != "DR-500" || a.DeptCode != "1001" || a.Status != "在用" {
		t.Errorf("台账记录 = %+v", a)
	}
	if len(a.Aliases) != 2 || a.Aliases[0] != "VN-8821" {
		t.Errorf("厂商侧编号 = %v", a.Aliases)
	}
	if got := len(ledger.Assets()); got != 2 {
		t.Errorf("台账条目数 = %d, 期望 2", got)
	}
}

// TestMissingAssetNoCountedNotAccepted 缺 asset_no 的条目要计数丢弃，不能进台账。
func TestMissingAssetNoCountedNotAccepted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"items":[{"name":"缺号设备","model":"DR-500"}]}`))
	}))
	defer srv.Close()

	src := newSource(srv.URL)
	rows, err := src.Fetch(context.Background(), ingest.Window{})
	if err != nil {
		t.Fatalf("取数失败: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("缺权威实体键的行不该进台账，实际 %d 行", len(rows))
	}
	if src.Stats().MissingAssetNo != 1 {
		t.Errorf("缺号计数 = %d, 期望 1", src.Stats().MissingAssetNo)
	}
	if len(src.Stats().MissingRaw) != 1 {
		t.Errorf("缺号原始条目未留痕: %v", src.Stats().MissingRaw)
	}
	if ledger := entity.LedgerFromRawRows(rows); len(ledger.Assets()) != 0 {
		t.Errorf("台账应为空，实际 %d 条", len(ledger.Assets()))
	}
}

// TestContainerFieldRenameRejected 上游把 items 改了名要报错，不能当成空台账。
func TestContainerFieldRenameRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"asset_no":"ZC-2023-0417"}]}`))
	}))
	defer srv.Close()

	src := newSource(srv.URL)
	_, err := src.Fetch(context.Background(), ingest.Window{})
	if err == nil {
		t.Fatal("字段改名应报错")
	}
	if httpclient.CodeOf(err) != string(httpclient.CodePayloadInvalid) {
		t.Errorf("错误码 = %q, 期望 PAYLOAD_INVALID", httpclient.CodeOf(err))
	}
	if !strings.Contains(err.Error(), "items") {
		t.Errorf("错误信息应指出缺哪个字段: %s", err.Error())
	}
}

// TestEmptyItemsIsLegitimate items 为空是合法结果（筛选条件下确实没有设备）。
func TestEmptyItemsIsLegitimate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()

	src := newSource(srv.URL)
	rows, err := src.Fetch(context.Background(), ingest.Window{})
	if err != nil {
		t.Fatalf("空台账不该报错: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("行数 = %d, 期望 0", len(rows))
	}
}

// TestNonJSONRejected 响应不是 JSON 要报错。
func TestNonJSONRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html>台账服务异常</html>"))
	}))
	defer srv.Close()

	src := newSource(srv.URL)
	_, err := src.Fetch(context.Background(), ingest.Window{})
	if err == nil {
		t.Fatal("非 JSON 应报错")
	}
	if httpclient.CodeOf(err) != string(httpclient.CodePayloadInvalid) {
		t.Errorf("错误码 = %q, 期望 PAYLOAD_INVALID", httpclient.CodeOf(err))
	}
}

// TestStatusCodeFailurePaths 401 / 403 / 404 / 429 / 5xx 各自的错误语义。
func TestStatusCodeFailurePaths(t *testing.T) {
	cases := []struct {
		status      int
		wantCode    httpclient.Code
		wantRetries bool
	}{
		{401, httpclient.CodeAuthFailed, false},
		{403, httpclient.CodeAuthFailed, false},
		{404, httpclient.CodeEndpointNotFound, false},
		{429, httpclient.CodeUpstream4xx, true},
		{500, httpclient.CodeUpstream5xx, true},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
		}))
		src := newSource(srv.URL)
		_, err := src.Fetch(context.Background(), ingest.Window{})
		if err == nil {
			srv.Close()
			t.Fatalf("HTTP %d 应报错", tc.status)
		}
		if httpclient.CodeOf(err) != string(tc.wantCode) {
			t.Errorf("HTTP %d 错误码 = %q, 期望 %q", tc.status, httpclient.CodeOf(err), tc.wantCode)
		}
		if httpclient.RetryableOf(err) != tc.wantRetries {
			t.Errorf("HTTP %d 可重试标记 = %v, 期望 %v", tc.status, httpclient.RetryableOf(err), tc.wantRetries)
		}
		// 错误信息要能定位到接缝。
		if !strings.Contains(err.Error(), "asset_ledger") {
			t.Errorf("HTTP %d 错误信息缺阶段: %s", tc.status, err.Error())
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
			_, _ = w.Write([]byte(`{"items":[{"asset_no":"ZC-2023-0417"}],"next_cursor":"c2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"asset_no":"ZC-2022-0308"}]}`))
	}))
	defer srv.Close()

	src := newSource(srv.URL)
	rows, err := src.Fetch(context.Background(), ingest.Window{})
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
		_, _ = w.Write([]byte(`{"items":[{"asset_no":"ZC-2023-0417"}],"next_cursor":"same"}`))
	}))
	defer srv.Close()

	src := newSource(srv.URL)
	_, err := src.Fetch(context.Background(), ingest.Window{})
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

// TestMissingCredentialNoRequest 凭据缺失时不发请求。
func TestMissingCredentialNoRequest(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(okAssetsBody))
	}))
	defer srv.Close()

	src := assetapi.NewSource(assetapi.Options{
		BaseURL:       srv.URL,
		TokenProvider: tokenStore(map[string]string{}),
		TokenEnv:      "ASSET_TOKEN",
	})
	_, err := src.Fetch(context.Background(), ingest.Window{})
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

	src := assetapi.NewSource(assetapi.Options{
		BaseURL:       srv.URL,
		TokenProvider: tokenStore(map[string]string{"ASSET_TOKEN": "asset-super-secret"}),
		TokenEnv:      "ASSET_TOKEN",
	})
	_, err := src.Fetch(context.Background(), ingest.Window{})
	if err == nil {
		t.Fatal("401 应报错")
	}
	if strings.Contains(err.Error(), "asset-super-secret") {
		t.Errorf("错误信息里出现了凭据真值: %s", err.Error())
	}
}

// TestBareArrayResponse 上游直接返回数组也能解。
func TestBareArrayResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"asset_no":"ZC-2023-0417","name":"数字化X线摄影机"}]`))
	}))
	defer srv.Close()

	src := newSource(srv.URL)
	rows, err := src.Fetch(context.Background(), ingest.Window{})
	if err != nil {
		t.Fatalf("取数失败: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("行数 = %d, 期望 1", len(rows))
	}
}

// TestTimeoutRetryable 上游超时：可重试，且错误码落在超时一类。
func TestTimeoutRetryable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write([]byte(okAssetsBody))
	}))
	defer srv.Close()

	src := assetapi.NewSource(assetapi.Options{
		BaseURL:       srv.URL,
		TokenProvider: tokenStore(map[string]string{"ASSET_TOKEN": "asset-token"}),
		TokenEnv:      "ASSET_TOKEN",
		Timeout:       20 * time.Millisecond,
		MaxRetries:    1,
		Sleep:         func(time.Duration) {},
	})
	_, err := src.Fetch(context.Background(), ingest.Window{})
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

// TestConnectionRefused 连不上上游：可重试。
func TestConnectionRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	base := srv.URL
	srv.Close() // 端口已释放，连上去必被拒绝

	src := newSource(base)
	_, err := src.Fetch(context.Background(), ingest.Window{})
	if err == nil {
		t.Fatal("连不上上游应报错")
	}
	if httpclient.CodeOf(err) != string(httpclient.CodeUpstreamUnavailable) {
		t.Errorf("错误码 = %q, 期望 UPSTREAM_UNAVAILABLE", httpclient.CodeOf(err))
	}
	if !httpclient.RetryableOf(err) {
		t.Error("连不上上游应可重试")
	}
}
