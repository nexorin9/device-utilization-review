// Package web 提供常驻服务的浏览器面：应用外壳静态资源、REST 接口与 SSE 推流。
//
// 一个进程同时干两件事：把判定结果按接口发出去（REST），把「数据到了」
// 按事件推出去（SSE）。界面上看到的每一个数都来自判定层算出来的那一份 ——
// 界面层不重算口径。
//
// 路由约定：
//
//	GET  /                       应用外壳 index.html
//	GET  /tokens.css             设计令牌（唯一真源 design-system/tokens.css）
//	GET  /static/{path}          样式表、脚本与本地图标 sprite
//	GET  /healthz                健康检查（JSON）
//	GET  /metrics                 服务自身运行指标（Prometheus 文本格式）
//	GET  /api/v1/devices          设备目录（分页 + 排序 + 筛选）
//	GET  /api/v1/hits             命中项（分页 + 排序 + 筛选）
//	GET  /api/v1/evidence         证据查询（?device=）
//	POST /api/v1/hits/confirm     人工确认后派单（唯一改变业务状态的入口）
//	POST /api/v1/hits/dismiss     人工驳回一条命中（原因必填）
//	GET  /api/v1/pending          待绑定区（厂商流水与台账对不上号）
//	POST /api/v1/pending/confirm  人工确认绑定
//	GET  /api/v1/ambiguity        歧义队列（命中多台设备）
//	POST /api/v1/ambiguity/adjudicate 人工裁决歧义
//	GET  /api/v1/events           SSE 推流（四类事件）
package web

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"time"

	assets "device-utilization-review"
	"device-utilization-review/internal/errcode"
)

// DefaultWebTokenEnv 界面令牌的环境变量键名。
//
// 令牌只从环境变量读 —— 与其余四个凭据位同一套纪律：配置文件里只放键名，
// 真值不进文件、不进日志、不进命令行历史。
const DefaultWebTokenEnv = "DUR_WEB_TOKEN"

// 默认心跳间隔：25 秒。
//
// 短于常见的反向代理空闲超时（60 秒），也短于浏览器自动重连的等待 ——
// 心跳断了，客户端知道该重连，而不是对着一个死连接等。
const defaultHeartbeat = 25 * time.Second

// Server 是常驻服务的 HTTP 门面。
type Server struct {
	static    fs.FS
	tokens    []byte
	startedAt time.Time

	// provider 判定数据源；为空时界面显示「没装数据源」。
	provider Provider
	// hub 推流中心。
	hub *Hub
	// metrics HTTP 请求计数。
	metrics *metricsCollector
	// authToken 界面令牌（真值只从环境变量读）。
	authToken string
	// authTokenEnv 令牌来自哪个环境变量（只用于错误信息里指名）。
	authTokenEnv string
	// heartbeat 心跳间隔。
	heartbeat time.Duration
}

// Option 是服务构造选项。
type Option func(*Server)

// WithProvider 装上判定数据源。
func WithProvider(p Provider) Option {
	return func(s *Server) { s.provider = p }
}

// WithHub 装上推流中心（缺省自建一个）。
func WithHub(h *Hub) Option {
	return func(s *Server) { s.hub = h }
}

// WithAuthToken 装上界面令牌（真值由调用方从环境变量读好后传进来）。
func WithAuthToken(token string) Option {
	return func(s *Server) { s.authToken = token }
}

// WithAuthTokenEnv 指定令牌来自哪个环境变量（只用于错误信息里指名）。
func WithAuthTokenEnv(name string) Option {
	return func(s *Server) { s.authTokenEnv = name }
}

// WithAuthTokenFromEnv 从环境变量读界面令牌。
//
// 变量没设置或为空 → 令牌为空 → 服务进入「本机模式」：读接口开放，
// 写接口（派单）直接拒。宁可派不出去，也不让一个裸界面改院里的业务状态。
func WithAuthTokenFromEnv(name string) Option {
	return func(s *Server) {
		if name == "" {
			name = DefaultWebTokenEnv
		}
		s.authTokenEnv = name
		s.authToken = strings.TrimSpace(os.Getenv(name))
	}
}

// WithHeartbeat 设置推流心跳间隔。
func WithHeartbeat(d time.Duration) Option {
	return func(s *Server) { s.heartbeat = d }
}

// WithMaxSSEConns 设置推流连接数上限。
func WithMaxSSEConns(n int) Option {
	return func(s *Server) {
		if s.hub == nil {
			s.hub = NewHub(HubOptions{MaxConns: n})
			return
		}
		s.hub.maxConns = n
	}
}

// New 构造服务。嵌入资源缺失时返回错误而不是带病启动。
func New(opts ...Option) (*Server, error) {
	sub, err := fs.Sub(assets.StaticFS, "web/static")
	if err != nil {
		return nil, err
	}
	if len(assets.TokensCSS) == 0 {
		return nil, fs.ErrNotExist
	}
	s := &Server{
		static:       sub,
		tokens:       assets.TokensCSS,
		startedAt:    time.Now(),
		hub:          NewHub(HubOptions{}),
		metrics:      newMetricsCollector(),
		heartbeat:    defaultHeartbeat,
		authTokenEnv: DefaultWebTokenEnv,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s, nil
}

// Hub 返回推流中心（供数据源发布事件）。
func (s *Server) Hub() *Hub { return s.hub }

// Handler 返回路由表。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealthz)
	mux.HandleFunc("/metrics", s.handleMetrics)
	mux.HandleFunc("/tokens.css", s.handleTokens)
	mux.HandleFunc("/api/v1/devices", s.handleDevices)
	mux.HandleFunc("/api/v1/catalog/tree", s.handleCatalogTree)
	mux.HandleFunc("/api/v1/cardinality", s.handleCardinality)
	mux.HandleFunc("/api/v1/interruptions", s.handleInterruptions)
	mux.HandleFunc("/api/v1/hits", s.handleHits)
	mux.HandleFunc("/api/v1/evidence", s.handleEvidence)
	mux.HandleFunc("/api/v1/hits/confirm", s.handleConfirm)
	mux.HandleFunc("/api/v1/hits/dismiss", s.handleDismiss)
	mux.HandleFunc("/api/v1/pending", s.handlePending)
	mux.HandleFunc("/api/v1/pending/confirm", s.handleConfirmBinding)
	mux.HandleFunc("/api/v1/ambiguity", s.handleAmbiguity)
	mux.HandleFunc("/api/v1/ambiguity/adjudicate", s.handleAdjudicate)
	mux.HandleFunc("/api/v1/events", s.handleEvents)
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServerFS(s.static)))
	mux.HandleFunc("/", s.handleIndex)
	return s.withMetrics(withSecurityHeaders(mux))
}

// handleHealthz 返回服务健康状态。
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		s.writeErrorStatus(w, http.StatusMethodNotAllowed,
			newWebError(errcode.CodeMethodNotAllowed, "健康检查只收 GET"))
		return
	}
	body, err := json.Marshal(map[string]any{
		"status":          "ok",
		"service":         "device-utilization-review",
		"time":            time.Now().UTC().Format(time.RFC3339),
		"uptime":          time.Since(s.startedAt).Truncate(time.Second).String(),
		"sse_connections": s.hub.Stats().Connections,
	})
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(append(body, '\n'))
}

// handleTokens 输出设计令牌。内容类型显式指定，避免浏览器按文本下载。
func (s *Server) handleTokens(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(s.tokens)
}

// handleIndex 输出应用外壳。未知路径一律 404，不做前端路由兜底。
//
// 六个路径给同一份外壳：/（设备目录）、/cardinality（维度基数）、
// /interruptions（采集中断）、/hits（命中项）、/pending（待绑定区）、
// /ambiguity（歧义队列）。视图由前端按路径选（见 web/static/app.js），
// 所以这几屏既能点侧边栏切，也能直接把链接发给同事。
func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/", "/cardinality", "/interruptions", "/hits", "/pending", "/ambiguity":
	default:
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	page, err := fs.ReadFile(s.static, "index.html")
	if err != nil {
		http.Error(w, "应用外壳缺失", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(page)
}

// withSecurityHeaders 加上基础安全响应头。院内网虽不出网，
// 但常驻服务监听在 127.0.0.1 之外的地址时，这些头是最低成本的防护。
func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", strings.Join([]string{
			"default-src 'self'",
			"img-src 'self' data:",
			"style-src 'self'",
			"script-src 'self'",
			"connect-src 'self'",
			"base-uri 'none'",
			"form-action 'none'",
			"frame-ancestors 'none'",
		}, "; "))
		next.ServeHTTP(w, r)
	})
}

// withMetrics 记 HTTP 请求计数。
func (s *Server) withMetrics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		s.metrics.observe(r.URL.Path, rec.status)
	})
}

// statusRecorder 记状态码用的响应包装。
type statusRecorder struct {
	http.ResponseWriter
	status int
}

// WriteHeader 记下状态码。
func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// Flush 透传（推流端点要靠它实时刷）。
func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
