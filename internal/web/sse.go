package web

import (
	"sync"
	"time"

	"device-utilization-review/internal/errcode"
)

// SSE 推流通道。
//
// 为什么要有推流：这套判定是**常驻服务**，数据随时会到、结论随时会翻。
// 让人守着一个页面按 F5 刷新，设备科嫌烦，页面就一直开着没人看 —— 变成
// 「装了但不用」。推流把「数据到了」这件事推到人眼前：结论一变，界面自己
// 亮起来。
//
// 三条纪律：
//
//  1. **慢客户端丢事件，不阻塞服务端**。推送路径上任何一次等待都可能
//     把整个采集腿拖死 —— 一个开着的浏览器标签页不该有本事拖住服务。
//     事件通道满了就丢这条，并在下一次推送里如实告诉客户端丢了多少。
//  2. **丢事件必须让客户端知道**。悄悄丢事件，界面就会显示一份过期的
//     结论还以为是真的 —— 比报错更坏。所以丢的数量会作为 stream.dropped
//     事件推给客户端。
//  3. **连接断开要清理干净**。浏览器刷新一次就是一个新连接；旧连接不清
//     掉，订阅表会越滚越大，最后谁也推不动。

// 推流事件类型（四类，与设备科关心的四件事一一对应）。
const (
	// EventFactArrived 事实到达：又一批设备流水进来了。
	EventFactArrived = "fact.arrived"
	// EventHitCreated 命中产生：这一期多了一条闲置嫌疑。
	EventHitCreated = "hit.created"
	// EventIngestFailed 采集失败：这一轮取数或装配没成。
	EventIngestFailed = "ingest.failed"
	// EventDispatchResult 派单结果：确认之后工单出去了没有。
	EventDispatchResult = "dispatch.result"
	// EventStreamDropped 通知客户端：这中间丢过事件（慢客户端背压）。
	EventStreamDropped = "stream.dropped"
)

// Event 一条推流事件。
type Event struct {
	// Type 事件类型（四类之一，外加 stream.dropped）。
	Type string `json:"type"`
	// At 事件发生时刻。
	At time.Time `json:"at"`
	// Payload 事件负载。
	Payload map[string]any `json:"payload"`
}

// Hub 推流中心。
//
// 订阅表只有一份，所有连接共用；发布是**非阻塞**的：给每个订阅者的通道
// 塞事件，塞不进去就丢掉并计数。
type Hub struct {
	mu   sync.Mutex
	subs map[*subscription]struct{}
	// maxConns 连接数上限；0 = 不限。
	maxConns int
	// buffer 每个订阅者的通道容量。
	buffer int
	// published 已发布的事件总数。
	published uint64
	// dropped 因慢客户端被丢弃的事件总数。
	dropped uint64
	// seq 事件序号（单调递增，客户端可据此判断有没有断档）。
	seq uint64
}

// HubOptions 推流中心参数。
type HubOptions struct {
	// MaxConns 连接数上限；0 = 不限。
	MaxConns int
	// Buffer 每个订阅者的通道容量；0 = 用默认值。
	Buffer int
}

// 默认通道容量：够装下几十条事件，又不至于把内存吃光。
const defaultHubBuffer = 64

// NewHub 造一个推流中心。
func NewHub(opts HubOptions) *Hub {
	buf := opts.Buffer
	if buf <= 0 {
		buf = defaultHubBuffer
	}
	return &Hub{
		subs:     map[*subscription]struct{}{},
		maxConns: opts.MaxConns,
		buffer:   buf,
	}
}

// subscription 一个订阅者（一条 SSE 连接）。
type subscription struct {
	hub  *Hub
	ch   chan Event
	once sync.Once
	// dropped 这个订阅者被丢掉的事件数。
	dropped uint64
	// closed 订阅是否已关闭。
	closed bool
}

// Subscribe 订阅一条事件流。
//
// 连接数超上限时返回带 SSE_CONNECTION_LIMIT 的错误 —— 让客户端知道是
// 「看的人太多了」，而不是让它干等着。
func (h *Hub) Subscribe() (*subscription, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.maxConns > 0 && len(h.subs) >= h.maxConns {
		return nil, errConnectionLimit
	}
	sub := &subscription{hub: h, ch: make(chan Event, h.buffer)}
	h.subs[sub] = struct{}{}
	return sub, nil
}

// Events 返回事件通道。
func (s *subscription) Events() <-chan Event { return s.ch }

// Close 关闭订阅并从订阅表里摘掉（幂等）。
func (s *subscription) Close() {
	s.once.Do(func() {
		s.hub.mu.Lock()
		delete(s.hub.subs, s)
		s.closed = true
		s.hub.mu.Unlock()
		close(s.ch)
	})
}

// Publish 发布一条事件。
//
// 非阻塞：订阅者的通道满就丢掉这条并计数，服务端继续往下走。丢的数量
// 记在订阅者身上，下一次写事件时一并告知客户端。
func (h *Hub) Publish(ev Event) {
	h.mu.Lock()
	h.seq++
	ev.At = ev.At.UTC()
	h.published++
	subs := make([]*subscription, 0, len(h.subs))
	for sub := range h.subs {
		subs = append(subs, sub)
	}
	h.mu.Unlock()

	for _, sub := range subs {
		select {
		case sub.ch <- ev:
		default:
			// 慢客户端：丢这一条，不等。
			h.mu.Lock()
			sub.dropped++
			h.dropped++
			h.mu.Unlock()
		}
	}
}

// HubStats 推流中心的运行计数。
type HubStats struct {
	// Connections 当前连接数。
	Connections int `json:"connections"`
	// Published 已发布事件数。
	Published uint64 `json:"published"`
	// Dropped 因慢客户端被丢弃的事件数。
	Dropped uint64 `json:"dropped"`
	// Seq 最近一次发布的事件序号。
	Seq uint64 `json:"seq"`
}

// Stats 返回推流中心的运行计数。
func (h *Hub) Stats() HubStats {
	h.mu.Lock()
	defer h.mu.Unlock()
	return HubStats{
		Connections: len(h.subs),
		Published:   h.published,
		Dropped:     h.dropped,
		Seq:         h.seq,
	}
}

// TakeDropped 取走并清零这个订阅者被丢掉的事件数。
//
// 谁来取：写事件的那一循环。它把丢的数量如实告诉客户端，客户端就知道
// 「这中间少了几条，自己再刷新一次」。
func (s *subscription) TakeDropped() uint64 {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	n := s.dropped
	s.dropped = 0
	return n
}

// PublishFactArrived 发布「事实到达」。
func (h *Hub) PublishFactArrived(rows int, source string) {
	h.Publish(Event{
		Type: EventFactArrived,
		At:   time.Now(),
		Payload: map[string]any{
			"rows":   rows,
			"source": source,
		},
	})
}

// PublishHitCreated 发布「命中产生」。
func (h *Hub) PublishHitCreated(hit HitRow) {
	h.Publish(Event{
		Type: EventHitCreated,
		At:   time.Now(),
		Payload: map[string]any{
			"device_code": hit.DeviceCode,
			"asset_no":    hit.AssetNo,
			"device_name": hit.DeviceName,
			"dept_name":   hit.DeptName,
			"verdict":     hit.Verdict,
			"recent_avg":  hit.RecentAvg,
			"baseline":    hit.BaselineValue,
			"threshold":   hit.Threshold,
			"basis_id":    hit.BasisID,
			"basis_title": hit.BasisTitle,
		},
	})
}

// PublishIngestFailed 发布「采集失败」。
func (h *Hub) PublishIngestFailed(code, message string) {
	h.Publish(Event{
		Type: EventIngestFailed,
		At:   time.Now(),
		Payload: map[string]any{
			"code":    code,
			"message": message,
		},
	})
}

// PublishDispatchResult 发布「派单结果」。
func (h *Hub) PublishDispatchResult(res ConfirmResult, code string) {
	h.Publish(Event{
		Type: EventDispatchResult,
		At:   time.Now(),
		Payload: map[string]any{
			"ticket_no":       res.TicketNo,
			"idempotency_key": res.IdempotencyKey,
			"reused":          res.Reused,
			"dispatch_state":  res.DispatchState,
			"code":            code,
		},
	})
}

// errConnectionLimit 连接数超上限。
//
// 用 errcode 包里的码，不另造词：全院排查时同一个词在哪儿出现都是同一件事。
var errConnectionLimit = newWebError(errcode.CodeSSEConnectionLimit, "推流连接数已达上限，等有人断开后再连")

// WebError 界面层的结构化错误。
type WebError struct {
	// Code 错误码。
	Code string
	// Status HTTP 状态码。
	Status int
	// Field 出错的参数名（可空）。
	Field string
	// Message 一句可执行的说明。
	Message string
}

// Error 实现 error。
func (e *WebError) Error() string { return e.Code + " " + e.Message }

// newWebError 造一个界面层错误。
func newWebError(code errcode.Code, message string) *WebError {
	return &WebError{Code: string(code), Status: statusForCode(string(code)), Message: message}
}
