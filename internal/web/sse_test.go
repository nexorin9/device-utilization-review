package web

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 推流测试。
//
// 四件事必须成立：
//
//  1. 四类事件（事实到达 / 命中产生 / 采集失败 / 派单结果）都能被客户端收到。
//  2. 连接数有上限，超了给 503 + 结构化错误码（不是干等着）。
//  3. 慢客户端丢事件，**不阻塞**服务端。
//  4. 客户端断开后订阅清理干净（不留僵尸连接）。

// sseEvent 收到的一条事件。
type sseEvent struct {
	Type string
	Data map[string]any
}

// readSSE 读一条 SSE 事件。
func readSSE(r *bufio.Reader) (sseEvent, error) {
	ev := sseEvent{}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return ev, err
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "event: "):
			ev.Type = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev.Data); err != nil {
				return ev, err
			}
			if ev.Type != "" {
				return ev, nil
			}
		}
	}
}

// openSSE 连一条推流，返回取消函数、事件通道与响应。
//
// 只能走真连接：推流是长连接，用响应记录器（httptest.NewRecorder）调进来
// 会一直挂着 —— 记录器的请求上下文永远不会结束。
func openSSE(t *testing.T, baseURL string, headers map[string]string) (context.CancelFunc, chan sseEvent, *http.Response) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/v1/events", nil)
	if err != nil {
		cancel()
		t.Fatalf("构造推流请求失败: %v", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("连推流失败: %v", err)
	}
	events := make(chan sseEvent, 32)
	go func() {
		defer close(events)
		r := bufio.NewReader(resp.Body)
		for {
			ev, err := readSSE(r)
			if err != nil {
				return
			}
			events <- ev
		}
	}()
	return cancel, events, resp
}

// waitEvent 等一类事件。
func waitEvent(t *testing.T, events chan sseEvent, want string) sseEvent {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatalf("事件流已关闭，没等到 %q 事件", want)
			}
			if ev.Type == want {
				return ev
			}
		case <-deadline:
			t.Fatalf("等 %q 事件超时", want)
		}
	}
}

func TestSSEDeliversFourEventTypes(t *testing.T) {
	hub := NewHub(HubOptions{})
	srv := newTestServerWith(t, &fakeProvider{snap: testSnapshot()}, WithHub(hub))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cancel, events, resp := openSSE(t, ts.URL, nil)
	defer cancel()
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("推流状态码 = %d, 期望 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Errorf("Content-Type = %q, 期望 text/event-stream", ct)
	}

	// 连接建立后先收到一条 stream.ready —— 界面据此从加载态切到可用态。
	ready := waitEvent(t, events, "stream.ready")
	if ready.Data == nil {
		t.Error("stream.ready 没有负载")
	}

	hub.PublishFactArrived(41, "厂商流水投递目录")
	ev := waitEvent(t, events, EventFactArrived)
	if ev.Data["rows"] != float64(41) {
		t.Errorf("事实到达事件的行数 = %v, 期望 41", ev.Data["rows"])
	}

	hub.PublishHitCreated(HitRow{DeviceCode: "MD-0032", AssetNo: "ZC-2022-0308", Verdict: "idle"})
	ev = waitEvent(t, events, EventHitCreated)
	if ev.Data["device_code"] != "MD-0032" {
		t.Errorf("命中产生事件的设备 = %v, 期望 MD-0032", ev.Data["device_code"])
	}

	hub.PublishIngestFailed("UPSTREAM_UNAVAILABLE", "连不上上游")
	ev = waitEvent(t, events, EventIngestFailed)
	if ev.Data["code"] != "UPSTREAM_UNAVAILABLE" {
		t.Errorf("采集失败事件的错误码 = %v, 期望 UPSTREAM_UNAVAILABLE", ev.Data["code"])
	}

	hub.PublishDispatchResult(ConfirmResult{TicketNo: "TK-1", DispatchState: DispatchStateDispatched}, "")
	ev = waitEvent(t, events, EventDispatchResult)
	if ev.Data["ticket_no"] != "TK-1" {
		t.Errorf("派单结果的工单号 = %v, 期望 TK-1", ev.Data["ticket_no"])
	}
}

func TestSSEConnectionLimit(t *testing.T) {
	hub := NewHub(HubOptions{MaxConns: 1})
	srv := newTestServerWith(t, &fakeProvider{snap: testSnapshot()}, WithHub(hub))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cancel, _, resp := openSSE(t, ts.URL, nil)
	defer cancel()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("第一条连接状态码 = %d, 期望 200", resp.StatusCode)
	}

	// 第二条连接超上限：给 503 + 结构化错误码。
	rec := doRequest(srv, http.MethodGet, "/api/v1/events", "", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("超限连接的状态码 = %d, 期望 503", rec.Code)
	}
	env := decodeError(t, rec)
	if env.Error.Code != "SSE_CONNECTION_LIMIT" {
		t.Errorf("错误码 = %q, 期望 SSE_CONNECTION_LIMIT", env.Error.Code)
	}
}

func TestSlowClientDropsEventsWithoutBlockingServer(t *testing.T) {
	hub := NewHub(HubOptions{Buffer: 1})
	sub, err := hub.Subscribe()
	if err != nil {
		t.Fatalf("订阅失败: %v", err)
	}
	defer sub.Close()

	// 客户端不读：通道很快满。发布 50 条事件，服务端不能被卡住。
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 50; i++ {
			hub.Publish(Event{Type: EventFactArrived, Payload: map[string]any{"i": i}})
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("发布事件被慢客户端卡住了 —— 背压没生效")
	}

	stats := hub.Stats()
	if stats.Dropped == 0 {
		t.Errorf("丢事件计数 = %d, 期望大于 0（慢客户端不该被无限拖住）", stats.Dropped)
	}
	if stats.Published != 50 {
		t.Errorf("发布计数 = %d, 期望 50", stats.Published)
	}
	// 客户端来读时，丢的数量要能取出来 —— 界面据此提示「需要刷新」。
	drained := 0
	for {
		select {
		case <-sub.Events():
			drained++
			continue
		default:
		}
		break
	}
	if got := sub.TakeDropped(); got == 0 {
		t.Error("取不到丢事件的数量 —— 客户端会以为事件没丢")
	}
}

func TestSubscriptionCleanedUpOnDisconnect(t *testing.T) {
	hub := NewHub(HubOptions{})
	srv := newTestServerWith(t, &fakeProvider{snap: testSnapshot()}, WithHub(hub))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cancel, _, resp := openSSE(t, ts.URL, nil)
	// 等连接真正建立。
	deadline := time.Now().Add(3 * time.Second)
	for hub.Stats().Connections == 0 {
		if time.Now().After(deadline) {
			t.Fatal("连接没建立起来")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if hub.Stats().Connections != 1 {
		t.Fatalf("连接数 = %d, 期望 1", hub.Stats().Connections)
	}

	// 断开（取消请求上下文即模拟浏览器关标签页）。
	cancel()
	resp.Body.Close()

	deadline = time.Now().Add(3 * time.Second)
	for hub.Stats().Connections != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("断开后连接数仍是 %d —— 订阅没清理干净", hub.Stats().Connections)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSSEHeartbeatKeepsConnectionAlive(t *testing.T) {
	hub := NewHub(HubOptions{})
	srv := newTestServerWith(t, &fakeProvider{snap: testSnapshot()}, WithHub(hub), WithHeartbeat(50*time.Millisecond))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("连推流失败: %v", err)
	}
	defer resp.Body.Close()

	r := bufio.NewReader(resp.Body)
	deadline := time.Now().Add(5 * time.Second)
	found := false
	for time.Now().Before(deadline) {
		line, err := r.ReadString('\n')
		if err != nil {
			break
		}
		if strings.HasPrefix(line, ": keepalive") {
			found = true
			break
		}
	}
	if !found {
		t.Error("没收到心跳注释行 —— 长连接可能被中间设备当成空闲连接掐掉")
	}
}

func TestSSERequiresTokenWhenConfigured(t *testing.T) {
	hub := NewHub(HubOptions{})
	srv := newTestServerWith(t, &fakeProvider{snap: testSnapshot()}, WithHub(hub), WithAuthToken("s3cret-token"))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 浏览器 EventSource 不能自定义请求头，所以推流端点也认查询参数。
	// 成功的那条必须走真连接：推流是长连接，用响应记录器调会一直挂着。
	cancel, _, resp := openSSE(t, ts.URL, nil)
	cancel()
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("缺令牌的状态码 = %d, 期望 401", resp.StatusCode)
	}

	ctx, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/events?token=s3cret-token", nil)
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("带查询参数令牌连推流失败: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("带查询参数令牌的状态码 = %d, 期望 200", resp2.StatusCode)
	}
}
