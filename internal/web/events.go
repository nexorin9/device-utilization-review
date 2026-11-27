package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// 推流端点：GET /api/v1/events
//
// SSE（Server-Sent Events）而不是 WebSocket：这条流是**单向**的（服务端
// → 浏览器），SSE 走普通 HTTP，自带断线重连，还能穿过院内的反向代理。
// WebSocket 那套双向能力在这儿一条都用不上，却要多背一个协议依赖。
//
// 连接生命周期：
//
//	订阅 → 推事件 → 客户端断开 → 清理订阅
//
// 断开靠请求上下文感知（r.Context().Done()）：浏览器一关标签页、一次刷新
// 都会立刻断掉，旧订阅随之摘掉，不会越滚越多。

// handleEvents 推流端点。
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if !s.requireMethod(w, r, http.MethodGet) {
		return
	}
	if !s.requireAuth(w, r, false) {
		return
	}
	sub, err := s.hub.Subscribe()
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer sub.Close()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	// 反向代理缓冲会把事件攒着不发 —— 显式关掉，事件才能实时到界面。
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, ok := w.(http.Flusher)
	if !ok {
		// 没有 Flush 能力的响应体撑不住长连接：老实退回，让客户端重试。
		return
	}
	flusher.Flush()

	// 先给一条「连上了」事件：客户端据此把界面从加载态切到可用态，
	// 不用再等第一条业务事件。
	s.writeEvent(w, flusher, "", Event{
		Type: "stream.ready",
		At:   time.Now(),
		Payload: map[string]any{
			"connections": s.hub.Stats().Connections,
		},
	})

	heartbeat := s.heartbeat
	if heartbeat <= 0 {
		heartbeat = defaultHeartbeat
	}
	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			// 客户端断开：退出去，defer 会把订阅摘掉。
			return
		case ev, open := <-sub.Events():
			if !open {
				return
			}
			// 慢客户端背压：这中间丢过事件，要如实告诉客户端，
			// 否则界面会拿一份过期结论当真。
			if dropped := sub.TakeDropped(); dropped > 0 {
				s.writeEvent(w, flusher, "", Event{
					Type: EventStreamDropped,
					At:   time.Now(),
					Payload: map[string]any{
						"dropped": dropped,
						"message": "推流太快，这一段有事件被丢掉，界面已标为需要刷新",
					},
				})
			}
			s.writeEvent(w, flusher, "", ev)
		case <-ticker.C:
			// 心跳：注释行。浏览器不把它当事件，但能保住连接不被中间
			// 设备当成空闲连接掐掉。
			if _, err := fmt.Fprintf(w, ": keepalive %s\n\n",
				time.Now().UTC().Format(time.RFC3339)); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// writeEvent 写一条 SSE 事件。
func (s *Server) writeEvent(w http.ResponseWriter, flusher http.Flusher, id string, ev Event) {
	payload, err := json.Marshal(ev.Payload)
	if err != nil {
		return
	}
	if id != "" {
		_, _ = fmt.Fprintf(w, "id: %s\n", id)
	}
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, payload)
	flusher.Flush()
}
