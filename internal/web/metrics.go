package web

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// /metrics —— 服务自身的运行指标。
//
// 与源产品的关系（形态借用，语义自建）：源产品把自身运行指标用 Prometheus
// 文本格式挂在同一个端口上（`lib/appmetrics` 注册、`app/victoria-metrics`
// 的 HTTP 层暴露），运维直接用现成的采集器抓走。本产品沿用这一暴露形态：
// 服务自己的健康度、推流连接数、丢事件数、这期判定覆盖了多少设备，用
// 同一套文本格式挂在同一端口上 —— 院内监控agent不用为它单独配一套。
//
// 指标口径写在注释里（# HELP / # TYPE），采集器抓到的就是能看懂的东西：
// `dur_sse_events_dropped_total` 不解释就是「丢事件」，解释了才知道
// 「推流太快，界面得刷新」。

// metricsCollector 收 HTTP 请求计数。
type metricsCollector struct {
	mu       sync.Mutex
	requests map[string]int64
}

// newMetricsCollector 造一个请求计数器。
func newMetricsCollector() *metricsCollector {
	return &metricsCollector{requests: map[string]int64{}}
}

// observe 记一次请求。
func (m *metricsCollector) observe(path string, status int) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests[fmt.Sprintf("%s|%d", path, status)]++
}

// snapshot 取请求计数副本。
func (m *metricsCollector) snapshot() map[string]int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]int64, len(m.requests))
	for k, v := range m.requests {
		out[k] = v
	}
	return out
}

// handleMetrics 输出服务运行指标（Prometheus 文本格式）。
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if !s.requireMethod(w, r, http.MethodGet) {
		return
	}
	var b strings.Builder

	b.WriteString("# HELP dur_uptime_seconds 服务已运行的秒数。\n")
	b.WriteString("# TYPE dur_uptime_seconds gauge\n")
	fmt.Fprintf(&b, "dur_uptime_seconds %.3f\n", time.Since(s.startedAt).Seconds())

	hub := s.hub.Stats()
	b.WriteString("# HELP dur_sse_connections_active 当前推流连接数。\n")
	b.WriteString("# TYPE dur_sse_connections_active gauge\n")
	fmt.Fprintf(&b, "dur_sse_connections_active %d\n", hub.Connections)

	b.WriteString("# HELP dur_sse_events_published_total 已发布的推流事件数。\n")
	b.WriteString("# TYPE dur_sse_events_published_total counter\n")
	fmt.Fprintf(&b, "dur_sse_events_published_total %d\n", hub.Published)

	b.WriteString("# HELP dur_sse_events_dropped_total 因客户端太慢被丢弃的推流事件数。\n")
	b.WriteString("# TYPE dur_sse_events_dropped_total counter\n")
	fmt.Fprintf(&b, "dur_sse_events_dropped_total %d\n", hub.Dropped)

	// 判定侧指标：这期覆盖了多少设备、有多少命中项。
	// 采集器看到 bind_rate 掉下来，就知道是接入出了问题而不是判定出了问题。
	if snap, err := s.snapshot(r); err == nil && snap != nil {
		st := snap.Stats
		b.WriteString("# HELP dur_devices_total 台账在册设备数（分母 = 在册且未注销）。\n")
		b.WriteString("# TYPE dur_devices_total gauge\n")
		fmt.Fprintf(&b, "dur_devices_total %d\n", st.Devices)
		b.WriteString("# HELP dur_devices_bound_total 这一期至少绑上一行流水的设备数。\n")
		b.WriteString("# TYPE dur_devices_bound_total gauge\n")
		fmt.Fprintf(&b, "dur_devices_bound_total %d\n", st.BoundDevices)
		b.WriteString("# HELP dur_binding_rate 绑定成功率（设备口径，0–1）。\n")
		b.WriteString("# TYPE dur_binding_rate gauge\n")
		fmt.Fprintf(&b, "dur_binding_rate %.6f\n", st.BindRate)
		b.WriteString("# HELP dur_hits_total 这一期的命中项（闲置嫌疑）条数。\n")
		b.WriteString("# TYPE dur_hits_total gauge\n")
		fmt.Fprintf(&b, "dur_hits_total %d\n", st.Hits)
		b.WriteString("# HELP dur_facts_total 参与判定的事实行数。\n")
		b.WriteString("# TYPE dur_facts_total gauge\n")
		fmt.Fprintf(&b, "dur_facts_total %d\n", st.Facts)
		b.WriteString("# HELP dur_dirty_rows_total 接入时跳过的脏行数。\n")
		b.WriteString("# TYPE dur_dirty_rows_total gauge\n")
		fmt.Fprintf(&b, "dur_dirty_rows_total %d\n", st.DirtyRows)
	}

	// HTTP 请求计数：按路径与状态码分组。
	b.WriteString("# HELP dur_http_requests_total HTTP 请求计数（按路径与状态码）。\n")
	b.WriteString("# TYPE dur_http_requests_total counter\n")
	reqs := s.metrics.snapshot()
	keys := make([]string, 0, len(reqs))
	for k := range reqs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		parts := strings.SplitN(k, "|", 2)
		if len(parts) != 2 {
			continue
		}
		fmt.Fprintf(&b, "dur_http_requests_total{path=%q,status=%q} %d\n",
			parts[0], parts[1], reqs[k])
	}

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(b.String()))
}
