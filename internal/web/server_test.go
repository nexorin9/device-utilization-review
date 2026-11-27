package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newTestServer 构造被测服务；嵌入资源缺失时直接判失败。
func newTestServer(t *testing.T) *Server {
	t.Helper()
	srv, err := New()
	if err != nil {
		t.Fatalf("构造服务失败: %v", err)
	}
	return srv
}

func TestIndexServesAppShell(t *testing.T) {
	srv := newTestServer(t)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("首页状态码 = %d, 期望 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("首页 Content-Type = %q, 期望以 text/html 开头", ct)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"/tokens.css",              // 令牌先行
		"/static/styles.css",       // 样式层
		"/static/icons/lucide.svg", // 本地图标 sprite
		"设备目录",                     // 左侧三视图导航
		"维度基数",
		"采集中断",
		"判定证据", // 右侧证据抽屉
	} {
		if !strings.Contains(body, want) {
			t.Errorf("首页缺少 %q", want)
		}
	}
}

func TestTokensCSSIsServedFromDesignSystem(t *testing.T) {
	srv := newTestServer(t)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/tokens.css", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("令牌状态码 = %d, 期望 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/css") {
		t.Errorf("令牌 Content-Type = %q, 期望以 text/css 开头", ct)
	}
	body := rec.Body.String()
	for _, want := range []string{"--color-primary", "--color-bg", "--focus-ring-width", "prefers-reduced-motion"} {
		if !strings.Contains(body, want) {
			t.Errorf("令牌文件缺少 %q", want)
		}
	}
}

func TestStaticAssetsAreServed(t *testing.T) {
	srv := newTestServer(t)
	cases := []struct {
		path string
		want string
	}{
		{"/static/styles.css", "--color-primary"},
		{"/static/app.js", "renderTree"},
		{"/static/icons/lucide.svg", "<symbol"},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, c.path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("%s 状态码 = %d, 期望 200", c.path, rec.Code)
			continue
		}
		if !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s 内容缺少 %q", c.path, c.want)
		}
	}
}

func TestHealthzReportsOK(t *testing.T) {
	srv := newTestServer(t)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("健康检查状态码 = %d, 期望 200", rec.Code)
	}
	var payload struct {
		Status  string `json:"status"`
		Service string `json:"service"`
		Time    string `json:"time"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("健康检查返回不是合法 JSON: %v", err)
	}
	if payload.Status != "ok" {
		t.Errorf("健康检查 status = %q, 期望 ok", payload.Status)
	}
	if payload.Service != "device-utilization-review" {
		t.Errorf("健康检查 service = %q", payload.Service)
	}
	if payload.Time == "" {
		t.Error("健康检查缺少 time 字段")
	}
}

func TestUnknownPathIs404(t *testing.T) {
	srv := newTestServer(t)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/not-exist", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("未知路径状态码 = %d, 期望 404", rec.Code)
	}
}

func TestNonGetMethodRejected(t *testing.T) {
	srv := newTestServer(t)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/healthz", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /healthz 状态码 = %d, 期望 405", rec.Code)
	}
}

func TestSecurityHeadersPresent(t *testing.T) {
	srv := newTestServer(t)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	h := rec.Header()
	if h.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("缺少 X-Content-Type-Options: nosniff")
	}
	csp := h.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "script-src 'self'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP 缺少 %q，实际 %q", want, csp)
		}
	}
}
