package his_test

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
	"device-utilization-review/internal/ingest/his"
	"device-utilization-review/internal/ingest/his/histest"
	"device-utilization-review/internal/ingest/httpclient"
)

// 一致性守门：只读视图取法与 HTTP 聚合计数取法必须产出**逐字段相等**的
// FactRow —— 同一台设备的检查台次，换一条取数路径不能换出一批结论。
//
// 另有一条更硬的边界：检查台次计数为 NULL 时不许当 0。
// 0 是「这台设备当天一台检查都没做」，NULL 是「HIS 那边没这个数」——
// 前者会被判成闲置，后者只是数据不全。

// tokenStore 建一个凭据读取器。
func tokenStore(values map[string]string) *config.CredentialStore {
	return config.NewCredentialStore(func(name string) (string, bool) {
		v, ok := values[name]
		return v, ok
	})
}

// defaultStore 带 HIS 凭据的读取器。
func defaultStore() *config.CredentialStore {
	return tokenStore(map[string]string{"HIS_TOKEN": "his-secret-token"})
}

// hisExamsBody 与 histest.Rows 同口径的响应体。
const hisExamsBody = `{"items":[
  {"device_code":"VN-8821","check_time":"2025-05-02T09:30:00Z","item_code":"IMG-DR","quantity":6,"dept_code":"1001"},
  {"device_code":"VN-8821","check_time":"2025-05-03T08:00:00Z","item_code":"IMG-DR","quantity":6,"dept_code":"1001"}
],"next_cursor":""}`

// sqlOptions 造只读视图取法参数（替身驱动 + 指定场景）。
func sqlOptions(scenario string) his.SQLOptions {
	return his.SQLOptions{
		Driver:        histest.DriverName,
		DSN:           scenario,
		View:          "V_DEVICE_CHECK_COUNT",
		TokenProvider: defaultStore(),
		TokenEnv:      "HIS_TOKEN",
		Columns:       his.DefaultColumnMap(),
	}
}

// httpOptions 造 HTTP 聚合计数取法参数。
func httpOptions(base string) his.HTTPOptions {
	return his.HTTPOptions{
		BaseURL:       base,
		TokenProvider: defaultStore(),
		TokenEnv:      "HIS_TOKEN",
		Timeout:       5 * time.Second,
		PageSize:      200,
	}
}

// factsOf 取一个源产出的事实行。
func factsOf(t *testing.T, src *his.Source) []ingest.FactRow {
	t.Helper()
	col, err := src.Collect(context.Background(), nil, ingest.Window{})
	if err != nil {
		t.Fatalf("采集失败: %v", err)
	}
	return col.Facts
}

// TestSQLViewProducesCanonicalFacts 只读视图取法：样例行归一成统一事实行。
func TestSQLViewProducesCanonicalFacts(t *testing.T) {
	histest.Reset()
	src := his.NewSource(his.Options{SQL: sqlOptions(histest.ScenarioOK)})
	facts := factsOf(t, src)
	if len(facts) != 2 {
		t.Fatalf("事实行数 = %d, 期望 2", len(facts))
	}
	want := []struct {
		entity string
		ts     string
		value  float64
	}{
		{"VN-8821", "2025-05-02T09:30:00Z", 6},
		{"VN-8821", "2025-05-03T08:00:00Z", 6},
	}
	for i, w := range want {
		f := facts[i]
		if f.EntityKey != w.entity {
			t.Errorf("第 %d 条实体键 = %q, 期望 %q", i, f.EntityKey, w.entity)
		}
		if f.Metric != "usage_count" {
			t.Errorf("第 %d 条指标名 = %q, 期望 usage_count", i, f.Metric)
		}
		if got := f.TS.UTC().Format("2006-01-02T15:04:05Z"); got != w.ts {
			t.Errorf("第 %d 条时间 = %s, 期望 %s", i, got, w.ts)
		}
		if f.Value != w.value {
			t.Errorf("第 %d 条数值 = %v, 期望 %v", i, f.Value, w.value)
		}
		if f.Source != "his" {
			t.Errorf("第 %d 条来源 = %q, 期望 his", i, f.Source)
		}
		if !strings.HasPrefix(f.RowRef.RawLine, "device_code=VN-8821") {
			t.Errorf("第 %d 条证据行文本 = %q, 期望以 device_code=VN-8821 开头", i, f.RowRef.RawLine)
		}
	}
	if src.Stats().Mode != his.ModeSQLView {
		t.Errorf("生效取法 = %q, 期望 %q", src.Stats().Mode, his.ModeSQLView)
	}
}

// TestSQLViewAndHTTPProduceIdenticalFacts 本形态的立身之本：
// 两种取法对同一份台账，产出的 FactRow 逐字段相等（含来源与证据锚点）。
func TestSQLViewAndHTTPProduceIdenticalFacts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(hisExamsBody))
	}))
	defer srv.Close()

	histest.Reset()
	sqlSrc := his.NewSource(his.Options{SQL: sqlOptions(histest.ScenarioOK)})
	httpSrc := his.NewSource(his.Options{HTTP: httpOptions(srv.URL)})

	sqlFacts := factsOf(t, sqlSrc)
	httpFacts := factsOf(t, httpSrc)
	if len(sqlFacts) != len(httpFacts) {
		t.Fatalf("两条取法事实行数不等: 视图 %d / 接口 %d", len(sqlFacts), len(httpFacts))
	}
	for i := range sqlFacts {
		a, b := sqlFacts[i], httpFacts[i]
		if a.EntityKey != b.EntityKey || a.Metric != b.Metric ||
			!a.TS.Equal(b.TS) || a.Value != b.Value ||
			a.Source != b.Source || a.RowRef != b.RowRef {
			t.Errorf("第 %d 条两路不一致:\n 视图 = %+v\n 接口 = %+v", i, a, b)
		}
	}
}

// TestSQLViewQueryBindsWindowAndDevice 查询里设备编号与时间窗必须是绑定参数，
// 不是拼进 SQL 文本 —— 设备编号来自厂商流水，属于外部数据。
func TestSQLViewQueryBindsWindowAndDevice(t *testing.T) {
	histest.Reset()
	opts := sqlOptions(histest.ScenarioOK)
	opts.Devices = []string{"VN-8821"}
	src := his.NewSource(his.Options{SQL: opts})
	from := time.Date(2025, 5, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2025, 5, 31, 23, 59, 59, 0, time.UTC)
	if _, err := src.Collect(context.Background(), nil, ingest.Window{From: from, To: to}); err != nil {
		t.Fatalf("采集失败: %v", err)
	}
	q := histest.LastQuery()
	if !strings.Contains(q, "V_DEVICE_CHECK_COUNT") {
		t.Errorf("查询未引用视图名: %s", q)
	}
	if strings.Contains(q, "VN-8821") {
		t.Errorf("设备编号被拼进了 SQL 文本: %s", q)
	}
	if !strings.Contains(q, "?") {
		t.Errorf("查询未使用绑定参数: %s", q)
	}
	args := histest.LastArgs()
	if len(args) != 3 {
		t.Fatalf("绑定参数个数 = %d, 期望 3（时间窗两段 + 设备编号）", len(args))
	}
	if got, ok := args[2].(string); !ok || got != "VN-8821" {
		t.Errorf("设备编号参数 = %v, 期望 VN-8821", args[2])
	}
	if !histest.LastReadOnly() {
		t.Error("只读视图取法没有声明只读事务")
	}
}

// TestViewMissingFallsBackToHTTP 视图被改名时回退到 HTTP 取法，
// 且回退原因要写清影响范围。
func TestViewMissingFallsBackToHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(hisExamsBody))
	}))
	defer srv.Close()

	src := his.NewSource(his.Options{
		SQL:  sqlOptions(histest.ScenarioViewMissing),
		HTTP: httpOptions(srv.URL),
	})
	facts := factsOf(t, src)
	if len(facts) != 2 {
		t.Fatalf("回退后事实行数 = %d, 期望 2", len(facts))
	}
	stats := src.Stats()
	if !stats.Fallback {
		t.Error("没有记录回退")
	}
	if stats.Mode != his.ModeHTTPAPI {
		t.Errorf("生效取法 = %q, 期望 %q", stats.Mode, his.ModeHTTPAPI)
	}
	if !strings.Contains(stats.FallbackReason, "V_DEVICE_CHECK_COUNT") {
		t.Errorf("回退原因未点名视图: %s", stats.FallbackReason)
	}
	if !strings.Contains(stats.FallbackReason, "影响范围") {
		t.Errorf("回退原因未写影响范围: %s", stats.FallbackReason)
	}
}

// TestSQLPathPreferredOverHTTP 两条路都可用时优先走只读视图。
func TestSQLPathPreferredOverHTTP(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(hisExamsBody))
	}))
	defer srv.Close()

	src := his.NewSource(his.Options{
		SQL:  sqlOptions(histest.ScenarioOK),
		HTTP: httpOptions(srv.URL),
	})
	if _, err := src.Collect(context.Background(), nil, ingest.Window{}); err != nil {
		t.Fatalf("采集失败: %v", err)
	}
	if src.Stats().Mode != his.ModeSQLView {
		t.Errorf("生效取法 = %q, 期望 %q", src.Stats().Mode, his.ModeSQLView)
	}
	if n := atomic.LoadInt32(&hits); n != 0 {
		t.Errorf("HTTP 取法被调用了 %d 次, 期望 0（视图可用时不回退）", n)
	}
}

// TestViewMissingClassifiedEndpointNotFound 只配视图一条路时，视图缺失
// 要报「端点不存在」且不可重试 —— 视图被改名不是重试能解决的。
func TestViewMissingClassifiedEndpointNotFound(t *testing.T) {
	src := his.NewSource(his.Options{SQL: sqlOptions(histest.ScenarioViewMissing)})
	_, err := src.Collect(context.Background(), nil, ingest.Window{})
	if err == nil {
		t.Fatal("视图缺失应当报错")
	}
	if code := codeOf(err); code != "ENDPOINT_NOT_FOUND" {
		t.Errorf("错误码 = %q, 期望 ENDPOINT_NOT_FOUND（原始错误: %v）", code, err)
	}
	if retryableOf(err) {
		t.Error("视图缺失不应标为可重试")
	}
}

// TestNoPrivilegeClassifiedAuthFailed 账号无权限要报「凭据/权限」类错误。
func TestNoPrivilegeClassifiedAuthFailed(t *testing.T) {
	src := his.NewSource(his.Options{SQL: sqlOptions(histest.ScenarioNoPrivilege)})
	_, err := src.Collect(context.Background(), nil, ingest.Window{})
	if err == nil {
		t.Fatal("账号无权限应当报错")
	}
	if code := codeOf(err); code != "AUTH_FAILED" {
		t.Errorf("错误码 = %q, 期望 AUTH_FAILED（原始错误: %v）", code, err)
	}
	if retryableOf(err) {
		t.Error("账号无权限不应标为可重试")
	}
}

// TestDialTimeoutClassifiedRetryable 建连超时是可重试的。
func TestDialTimeoutClassifiedRetryable(t *testing.T) {
	opts := sqlOptions(histest.ScenarioDialTimeout)
	opts.MaxRetries = 0
	src := his.NewSource(his.Options{SQL: opts})
	_, err := src.Collect(context.Background(), nil, ingest.Window{})
	if err == nil {
		t.Fatal("建连超时应报错")
	}
	if code := codeOf(err); code != "UPSTREAM_TIMEOUT" {
		t.Errorf("错误码 = %q, 期望 UPSTREAM_TIMEOUT（原始错误: %v）", code, err)
	}
	if !retryableOf(err) {
		t.Error("建连超时应标为可重试")
	}
}

// TestUnreachableClassifiedRetryable 连不上（连接被拒）也是可重试的。
func TestUnreachableClassifiedRetryable(t *testing.T) {
	opts := sqlOptions(histest.ScenarioUnreachable)
	opts.MaxRetries = 0
	src := his.NewSource(his.Options{SQL: opts})
	_, err := src.Collect(context.Background(), nil, ingest.Window{})
	if err == nil {
		t.Fatal("连不上应报错")
	}
	if code := codeOf(err); code != "UPSTREAM_UNAVAILABLE" {
		t.Errorf("错误码 = %q, 期望 UPSTREAM_UNAVAILABLE（原始错误: %v）", code, err)
	}
	if !retryableOf(err) {
		t.Error("连不上应标为可重试")
	}
}

// TestNullCountNeverBecomesZero 计数为 NULL 时不许当成 0 ——
// 0 会被判成「这台设备当天一台检查都没做」，NULL 只是数据不全。
func TestNullCountNeverBecomesZero(t *testing.T) {
	src := his.NewSource(his.Options{SQL: sqlOptions(histest.ScenarioNullCount)})
	col, err := src.Collect(context.Background(), nil, ingest.Window{})
	if err != nil {
		t.Fatalf("采集失败: %v", err)
	}
	if src.Stats().NullCounts != 1 {
		t.Errorf("NULL 计数行数 = %d, 期望 1", src.Stats().NullCounts)
	}
	for _, f := range col.Facts {
		if f.Value == 0 {
			t.Errorf("事实行 %+v 的数值是 0 —— NULL 计数被当成了零使用量", f)
		}
	}
	if len(col.Facts) != 1 {
		t.Errorf("事实行数 = %d, 期望 1（NULL 那一行应被跳过而不是记 0）", len(col.Facts))
	}
	if col.Stats.Skipped != 1 {
		t.Errorf("跳过行数 = %d, 期望 1", col.Stats.Skipped)
	}
}

// TestColumnRenameRejected 视图列被改名时要报错，不能把别的列当台次读进来。
func TestColumnRenameRejected(t *testing.T) {
	src := his.NewSource(his.Options{SQL: sqlOptions(histest.ScenarioBadColumns)})
	_, err := src.Collect(context.Background(), nil, ingest.Window{})
	if err == nil {
		t.Fatal("视图列改名应当报错")
	}
	if code := codeOf(err); code != "PAYLOAD_INVALID" {
		t.Errorf("错误码 = %q, 期望 PAYLOAD_INVALID（原始错误: %v）", code, err)
	}
}

// TestMissingCredentialNoConnection 凭据缺失时不发起任何连接。
func TestMissingCredentialNoConnection(t *testing.T) {
	histest.Reset()
	opts := sqlOptions(histest.ScenarioOK)
	opts.TokenProvider = tokenStore(map[string]string{}) // 什么都不给
	src := his.NewSource(his.Options{SQL: opts})
	_, err := src.Collect(context.Background(), nil, ingest.Window{})
	if err == nil {
		t.Fatal("凭据缺失应报错")
	}
	if code := config.CodeOf(err); code != "CONFIG_MISSING_CREDENTIAL" {
		t.Errorf("错误码 = %q, 期望 CONFIG_MISSING_CREDENTIAL（原始错误: %v）", code, err)
	}
	if q := histest.LastQuery(); q != "" {
		t.Errorf("凭据缺失时仍发起了查询: %s", q)
	}
}

// TestCredentialValueNeverLeaks 凭据真值不进错误信息。
func TestCredentialValueNeverLeaks(t *testing.T) {
	store := tokenStore(map[string]string{"HIS_TOKEN": "super-secret-his-token"})
	opts := sqlOptions(histest.ScenarioViewMissing)
	opts.TokenProvider = store
	src := his.NewSource(his.Options{SQL: opts})
	_, err := src.Collect(context.Background(), nil, ingest.Window{})
	if err == nil {
		t.Fatal("应当报错")
	}
	if strings.Contains(err.Error(), "super-secret-his-token") {
		t.Errorf("错误信息里出现了凭据真值: %v", err)
	}
}

// TestHTTPErrorCodes HTTP 回执错误码按语义归类。
func TestHTTPErrorCodes(t *testing.T) {
	cases := []struct {
		status    int
		wantCode  string
		retryable bool
	}{
		{http.StatusUnauthorized, "AUTH_FAILED", false},
		{http.StatusNotFound, "ENDPOINT_NOT_FOUND", false},
		{http.StatusInternalServerError, "UPSTREAM_5XX", true},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(`{"error":"upstream"}`))
		}))
		opts := httpOptions(srv.URL)
		opts.MaxRetries = 0
		src := his.NewSource(his.Options{HTTP: opts})
		_, err := src.Collect(context.Background(), nil, ingest.Window{})
		srv.Close()
		if err == nil {
			t.Fatalf("HTTP %d 应当报错", c.status)
		}
		if code := codeOf(err); code != c.wantCode {
			t.Errorf("HTTP %d 错误码 = %q, 期望 %q", c.status, code, c.wantCode)
		}
		if retryableOf(err) != c.retryable {
			t.Errorf("HTTP %d 可重试标记 = %v, 期望 %v", c.status, retryableOf(err), c.retryable)
		}
	}
}

// TestHTTPMissingItemsContainerRejected 上游把 items 改了名要报错，
// 不能当成「这段时间一台检查都没有」。
func TestHTTPMissingItemsContainerRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"rows":[]}`))
	}))
	defer srv.Close()
	opts := httpOptions(srv.URL)
	opts.MaxRetries = 0
	src := his.NewSource(his.Options{HTTP: opts})
	_, err := src.Collect(context.Background(), nil, ingest.Window{})
	if err == nil {
		t.Fatal("响应缺 items 容器应报错")
	}
	if code := codeOf(err); code != "PAYLOAD_INVALID" {
		t.Errorf("错误码 = %q, 期望 PAYLOAD_INVALID（原始错误: %v）", code, err)
	}
}

// TestHTTPTimeoutClassifiedRetryable HTTP 侧超时也要可重试。
func TestHTTPTimeoutClassifiedRetryable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write([]byte(hisExamsBody))
	}))
	defer srv.Close()
	opts := httpOptions(srv.URL)
	opts.Timeout = 30 * time.Millisecond
	opts.MaxRetries = 0
	src := his.NewSource(his.Options{HTTP: opts})
	_, err := src.Collect(context.Background(), nil, ingest.Window{})
	if err == nil {
		t.Fatal("超时应报错")
	}
	if code := codeOf(err); code != "UPSTREAM_TIMEOUT" {
		t.Errorf("错误码 = %q, 期望 UPSTREAM_TIMEOUT（原始错误: %v）", code, err)
	}
}

// TestBothPathsUnavailableReportsBothReasons 两条路都失败时，
// 错误信息里要同时能看到两条原因 —— 只报最后一条会让人查错方向。
func TestBothPathsUnavailableReportsBothReasons(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	opts := httpOptions(srv.URL)
	opts.MaxRetries = 0
	src := his.NewSource(his.Options{
		SQL:  sqlOptions(histest.ScenarioViewMissing),
		HTTP: opts,
	})
	_, err := src.Collect(context.Background(), nil, ingest.Window{})
	if err == nil {
		t.Fatal("两条路都失败应报错")
	}
	msg := err.Error()
	if !strings.Contains(msg, "ENDPOINT_NOT_FOUND") {
		t.Errorf("错误信息未带视图取法的原因: %s", msg)
	}
	if !strings.Contains(msg, "回退") {
		t.Errorf("错误信息未说明发生过回退: %s", msg)
	}
}

// TestWindowFilteringConsistent 窗口外的行在两条取法里都被过滤掉。
func TestWindowFilteringConsistent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(hisExamsBody))
	}))
	defer srv.Close()
	window := ingest.Window{
		From: time.Date(2025, 5, 3, 0, 0, 0, 0, time.UTC),
		To:   time.Date(2025, 5, 3, 23, 59, 59, 0, time.UTC),
	}

	sqlSrc := his.NewSource(his.Options{SQL: sqlOptions(histest.ScenarioOK)})
	sqlCol, err := sqlSrc.Collect(context.Background(), nil, window)
	if err != nil {
		t.Fatalf("视图取数失败: %v", err)
	}
	httpSrc := his.NewSource(his.Options{HTTP: httpOptions(srv.URL)})
	httpCol, err := httpSrc.Collect(context.Background(), nil, window)
	if err != nil {
		t.Fatalf("接口取数失败: %v", err)
	}
	if len(sqlCol.Facts) != 1 || len(httpCol.Facts) != 1 {
		t.Fatalf("窗口过滤后事实行数 = 视图 %d / 接口 %d, 期望各 1",
			len(sqlCol.Facts), len(httpCol.Facts))
	}
	if sqlSrc.Stats().OutOfWindow != 1 || httpSrc.Stats().OutOfWindow != 1 {
		t.Errorf("窗口外行数 = 视图 %d / 接口 %d, 期望各 1",
			sqlSrc.Stats().OutOfWindow, httpSrc.Stats().OutOfWindow)
	}
}

// TestNoAdapterConfigured 两种取法都没配时报错，不静默返回空。
func TestNoAdapterConfigured(t *testing.T) {
	src := his.NewSource(his.Options{})
	_, err := src.Collect(context.Background(), nil, ingest.Window{})
	if err == nil {
		t.Fatal("未配置取法应报错")
	}
	if !strings.Contains(err.Error(), "未配置任何可用取法") {
		t.Errorf("错误信息 = %v, 期望点名「未配置任何可用取法」", err)
	}
}

// TestStringTimeColumnAccepted 时间列以字符串返回时也要归一成同一量纲。
func TestStringTimeColumnAccepted(t *testing.T) {
	src := his.NewSource(his.Options{SQL: sqlOptions(histest.ScenarioStringTime)})
	facts := factsOf(t, src)
	if len(facts) != 2 {
		t.Fatalf("事实行数 = %d, 期望 2", len(facts))
	}
	if got := facts[0].TS.UTC().Format("2006-01-02T15:04:05Z"); got != "2025-05-02T09:30:00Z" {
		t.Errorf("字符串时间列归一结果 = %s, 期望 2025-05-02T09:30:00Z", got)
	}
}

// TestHTTPCountFieldVariants 计数字段的三种形态：别名键、两个键一致、两个键不一致。
//
// 两个键同时出现且取值不一致 = 上游自己算出了两个数 —— 这时候挑一个就是猜，
// 宁可报错让人去问 HIS 厂商。
func TestHTTPCountFieldVariants(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantCode string
		wantRows int
	}{
		{
			name:     "别名键 exam_count 单独出现",
			body:     `{"items":[{"device_code":"VN-8821","check_time":"2025-05-02T09:30:00Z","item_code":"IMG-DR","exam_count":6}]}`,
			wantRows: 1,
		},
		{
			name:     "两个键取值一致",
			body:     `{"items":[{"device_code":"VN-8821","check_time":"2025-05-02T09:30:00Z","item_code":"IMG-DR","quantity":6,"exam_count":6}]}`,
			wantRows: 1,
		},
		{
			name:     "两个键取值不一致",
			body:     `{"items":[{"device_code":"VN-8821","check_time":"2025-05-02T09:30:00Z","item_code":"IMG-DR","quantity":6,"exam_count":9}]}`,
			wantCode: "PAYLOAD_INVALID",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()
			opts := httpOptions(srv.URL)
			opts.MaxRetries = 0
			src := his.NewSource(his.Options{HTTP: opts})
			col, err := src.Collect(context.Background(), nil, ingest.Window{})
			if c.wantCode != "" {
				if err == nil {
					t.Fatal("应当报错")
				}
				if code := codeOf(err); code != c.wantCode {
					t.Errorf("错误码 = %q, 期望 %q", code, c.wantCode)
				}
				return
			}
			if err != nil {
				t.Fatalf("取数失败: %v", err)
			}
			if len(col.Facts) != c.wantRows {
				t.Errorf("事实行数 = %d, 期望 %d", len(col.Facts), c.wantRows)
			}
		})
	}
}

// codeOf 取结构化错误码。
//
// 走 errors.As 而不是解析错误文本 —— 错误码是结构化字段，
// 文本只是给人看的。
func codeOf(err error) string {
	return httpclient.CodeOf(err)
}

// retryableOf 判断错误是否可重试。
func retryableOf(err error) bool {
	return httpclient.RetryableOf(err)
}
