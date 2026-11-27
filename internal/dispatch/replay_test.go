package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"device-utilization-review/internal/errcode"
)

// flakyIssuer 出站派单替身：前 failTimes 次失败，之后成功。
//
// 它替的是「真实 ITSM 客户端」这一步；替身按正式接口规范来：同一个
// 幂等键只对应一张工单，且每次外呼都被记下来 —— 「重投有没有多发外呼」
// 这件事只能靠数外呼次数来证。
type flakyIssuer struct {
	mu        sync.Mutex
	calls     []TicketRequest
	tickets   map[string]string
	failTimes int
	failErr   error
}

func newFlakyIssuer(failTimes int) *flakyIssuer {
	return &flakyIssuer{
		tickets:   map[string]string{},
		failTimes: failTimes,
		failErr: errcode.New(errcode.CodeUpstream5xx, ITSMStage, "VN-8821",
			"上游返回异常状态（HTTP 503）：服务正在重启"),
	}
}

func (f *flakyIssuer) IssueTicket(ctx context.Context, req TicketRequest) (TicketReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req)
	if len(f.calls) <= f.failTimes {
		return TicketReceipt{}, f.failErr
	}
	if no, ok := f.tickets[req.IdempotencyKey]; ok {
		return TicketReceipt{TicketNo: no}, nil
	}
	no := "ITSM-" + req.IdempotencyKey[:8]
	f.tickets[req.IdempotencyKey] = no
	return TicketReceipt{TicketNo: no, CreatedAt: time.Now().UTC()}, nil
}

func (f *flakyIssuer) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *flakyIssuer) keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.calls))
	for _, c := range f.calls {
		out = append(out, c.IdempotencyKey)
	}
	return out
}

// noSleep 重投器用的空等待实现：退避不真睡，测试要快。
func noSleep(d time.Duration) {}

// testPolicy 测试用的退避策略：基数 10ms、上限 40ms、种子固定。
//
// 种子固定是「序列可复现」的断言前提 —— 两次跑必须拿到同一串时刻。
func testPolicy() RetryPolicy {
	return RetryPolicy{
		MaxAttempts: 3,
		BaseDelay:   10 * time.Millisecond,
		MaxDelay:    40 * time.Millisecond,
		Seed:        20261126,
		JitterRatio: 0.2,
	}
}

// TestReplayRetriesWithSameIdempotencyKey 重投全程用同一把幂等键。
//
// 这是「重投不产生第二张工单」的根：键只吃设备编号 / 规则 id / 窗口起止，
// 与重投次数无关。上游按这把键去重，重投三次也只对应一张单。
func TestReplayRetriesWithSameIdempotencyKey(t *testing.T) {
	dir := t.TempDir()
	log := NewFileLogStore(filepath.Join(dir, "dispatch-log.json"))
	conflicts := NewConflictQueue(filepath.Join(dir, "conflicts.json"))
	issuer := newFlakyIssuer(2) // 前两次 503，第三次成功
	d := New(log, issuer, conflicts)
	d.Now = (&fixedClock{t: time.Date(2026, 11, 19, 10, 22, 0, 0, time.UTC)}).Now

	r := NewReplayer(d, ReplayOptions{Policy: testPolicy(), Sleep: noSleep})

	res, err := r.Replay(context.Background(), baseRequest())
	if err != nil {
		t.Fatalf("重投失败: %v", err)
	}
	if !res.Succeeded() {
		t.Fatalf("重投后没有工单号: %+v", res)
	}
	if issuer.callCount() != 3 {
		t.Errorf("外呼次数 = %d，期望 3（两次 503 + 一次成功）", issuer.callCount())
	}
	keys := issuer.keys()
	for i, k := range keys {
		if k != keys[0] {
			t.Errorf("第 %d 次外呼的幂等键 = %q，与第 1 次的 %q 不同", i, k, keys[0])
		}
	}
	if keys[0] != res.IdempotencyKey {
		t.Errorf("外呼用的键 = %q，与结果里的键 %q 不一致", keys[0], res.IdempotencyKey)
	}
	if len(res.Backoffs) != 2 {
		t.Errorf("退避次数 = %d，期望 2", len(res.Backoffs))
	}
	// 退避序列与策略算出来的完全一致（可复现）。
	want := testPolicy().Sequence()
	for i, d := range want {
		if res.Backoffs[i] != d {
			t.Errorf("第 %d 次退避 = %s，期望 %s", i+1, res.Backoffs[i], d)
		}
	}
	// 台账里只有一条记录（同一把键）。
	recs, err := log.List(context.Background())
	if err != nil {
		t.Fatalf("读派单台账失败: %v", err)
	}
	if len(recs) != 1 {
		t.Errorf("派单台账行数 = %d，期望 1", len(recs))
	}
}

// TestReplayBackoffSequenceIsReproducible 同一段失败序列两次运行得到完全相同的退避时刻表。
//
// 交材料时要能说清「上周三下午那几次失败分别在第 200ms / 400ms / 800ms
// 重投的」—— 这串时刻必须能照着重跑出来，所以退避里不能有随机源。
func TestReplayBackoffSequenceIsReproducible(t *testing.T) {
	run := func() []time.Duration {
		dir := t.TempDir()
		log := NewFileLogStore(filepath.Join(dir, "dispatch-log.json"))
		conflicts := NewConflictQueue(filepath.Join(dir, "conflicts.json"))
		issuer := newFlakyIssuer(99) // 一直失败
		d := New(log, issuer, conflicts)
		d.Now = (&fixedClock{t: time.Date(2026, 11, 19, 10, 22, 0, 0, time.UTC)}).Now
		r := NewReplayer(d, ReplayOptions{
			Policy: testPolicy(),
			Queue:  NewPendingQueue(filepath.Join(dir, "pending.json"), 10),
			Sleep:  noSleep,
		})
		res, err := r.Replay(context.Background(), baseRequest())
		if err != nil {
			t.Fatalf("重投失败（应落待写回队列而不是报错）: %v", err)
		}
		if !res.Deferred {
			t.Fatalf("一直失败却没有落队列: %+v", res)
		}
		return res.Backoffs
	}

	first := run()
	second := run()
	if len(first) == 0 {
		t.Fatal("第一次运行没有退避记录")
	}
	if len(first) != len(second) {
		t.Fatalf("两次运行的退避次数不同: %d vs %d", len(first), len(second))
	}
	for i := range first {
		if first[i] != second[i] {
			t.Errorf("第 %d 次退避两次运行不一致: %s vs %s", i+1, first[i], second[i])
		}
	}
	// 换种子才换序列 —— 种子是「可复现」与「可错开」之间的开关。
	other := RetryPolicy{MaxAttempts: 3, BaseDelay: 10 * time.Millisecond, MaxDelay: 40 * time.Millisecond,
		Seed: 777, JitterRatio: 0.2}.Sequence()
	same := true
	for i := range other {
		if other[i] != first[i] {
			same = false
			break
		}
	}
	if same {
		t.Error("换种子后退避序列与原来完全相同：种子没起作用")
	}
}

// TestReplayParksRequestInPendingQueue 重投用尽后请求落进待写回队列。
//
// 不丢是硬要求：管理员点过确认的请求，掉了就等于让人白复核一遍。
func TestReplayParksRequestInPendingQueue(t *testing.T) {
	dir := t.TempDir()
	log := NewFileLogStore(filepath.Join(dir, "dispatch-log.json"))
	conflicts := NewConflictQueue(filepath.Join(dir, "conflicts.json"))
	issuer := newFlakyIssuer(99)
	d := New(log, issuer, conflicts)
	now := time.Date(2026, 11, 19, 10, 22, 0, 0, time.UTC)
	d.Now = func() time.Time { return now }
	queue := NewPendingQueue(filepath.Join(dir, "pending.json"), 10)
	r := NewReplayer(d, ReplayOptions{Policy: testPolicy(), Queue: queue, Sleep: noSleep, Now: func() time.Time { return now }})

	res, err := r.Replay(context.Background(), baseRequest())
	if err != nil {
		t.Fatalf("重投用尽应落队列而不是报错: %v", err)
	}
	if !res.Deferred || !res.Queued {
		t.Errorf("结果没有标记为已落队列: %+v", res)
	}
	if res.Succeeded() {
		t.Error("重投用尽却报成功")
	}
	tasks, err := queue.List(context.Background())
	if err != nil {
		t.Fatalf("读待写回队列失败: %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("待写回队列条数 = %d，期望 1", len(tasks))
	}
	if tasks[0].IdempotencyKey != res.IdempotencyKey {
		t.Errorf("队列里的键 = %q，与本次重投的键 %q 不一致", tasks[0].IdempotencyKey, res.IdempotencyKey)
	}
	if len(tasks[0].EvidenceRows) != len(baseRequest().EvidenceRows) {
		t.Errorf("队列条目丢了证据行: %+v", tasks[0])
	}
	if !tasks[0].NextAttemptAt.After(now) {
		t.Errorf("下一次可重投时刻 = %s，应在 %s 之后", tasks[0].NextAttemptAt, now)
	}
	// 落队列的条目能还原成一次外呼：重投时不该缺字段。
	back := tasks[0].Request()
	if back.DeviceCode != baseRequest().DeviceCode || back.AssetNo != baseRequest().AssetNo {
		t.Errorf("队列条目还原出的请求不对: %+v", back)
	}
	if back.Context.DeviceName != baseRequest().Context.DeviceName {
		t.Errorf("队列条目还原出的工单文案素材不对: %+v", back.Context)
	}
}

// TestReplayQueueFullReturnsRetryableError 队列满时返回可重试错误且本条不受理。
//
// 这是写回腿上的背压：宁可让调用方拿着请求退避后重投，也不能静默丢。
func TestReplayQueueFullReturnsRetryableError(t *testing.T) {
	dir := t.TempDir()
	log := NewFileLogStore(filepath.Join(dir, "dispatch-log.json"))
	conflicts := NewConflictQueue(filepath.Join(dir, "conflicts.json"))
	issuer := newFlakyIssuer(99)
	d := New(log, issuer, conflicts)
	queue := NewPendingQueue(filepath.Join(dir, "pending.json"), 1)
	// 先占满队列。
	if err := queue.Enqueue(context.Background(), PendingTask{
		IdempotencyKey: "occupied", DeviceCode: "VN-0001", RuleID: "R5-idle",
	}); err != nil {
		t.Fatalf("占位入队失败: %v", err)
	}
	r := NewReplayer(d, ReplayOptions{Policy: testPolicy(), Queue: queue, Sleep: noSleep})

	res, err := r.Replay(context.Background(), baseRequest())
	if err == nil {
		t.Fatalf("队列满时应报错: %+v", res)
	}
	if !errcode.Is(err, errcode.CodeDispatchQueueFull) {
		t.Errorf("错误码 = %s，期望 %s", errcode.CodeOf(err), errcode.CodeDispatchQueueFull)
	}
	if !errcode.RetryableOf(err) {
		t.Error("队列满的错误必须标为可重试：调用方手里还有这条请求")
	}
	tasks, err := queue.List(context.Background())
	if err != nil {
		t.Fatalf("读待写回队列失败: %v", err)
	}
	if len(tasks) != 1 || tasks[0].IdempotencyKey != "occupied" {
		t.Errorf("队列内容被改动了: %+v", tasks)
	}
}

// TestConcurrentSameKeyDispatchSendsOnlyOneOutboundCall 同键并发派单只发一次外呼。
//
// 两个人同时点同一台设备时，只有一张工单、一次外呼。台账行数与外呼次数
// 都必须对得上 —— 只看「拿到同一个工单号」不够（上游按键去重也会给出
// 同一个号，但那已经是两次外呼了）。
func TestConcurrentSameKeyDispatchSendsOnlyOneOutboundCall(t *testing.T) {
	dir := t.TempDir()
	d, log, _, issuer := newDispatcher(t, dir)

	const n = 8
	var wg sync.WaitGroup
	results := make([]DispatchResult, n)
	errs := make([]error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], errs[i] = d.Dispatch(context.Background(), baseRequest())
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("第 %d 个并发派单报错: %v", i, err)
		}
	}
	if got := issuer.callCount(); got != 1 {
		t.Errorf("外呼次数 = %d，期望 1（%d 个 goroutine 同键并发）", got, n)
	}
	for i := 1; i < n; i++ {
		if results[i].TicketNo != results[0].TicketNo {
			t.Errorf("第 %d 个并发派单拿到不同工单号: %q vs %q", i, results[i].TicketNo, results[0].TicketNo)
		}
	}
	recs, err := log.List(context.Background())
	if err != nil {
		t.Fatalf("读派单台账失败: %v", err)
	}
	if len(recs) != 1 {
		t.Errorf("派单台账行数 = %d，期望 1", len(recs))
	}
}

// TestConcurrentSameKeyReplaySendsOnlyOneOutboundCall 同键并发重投只发一次外呼。
//
// 走的是重投器这条腿（真实场景：界面重试与定时重投撞在一起）。
func TestConcurrentSameKeyReplaySendsOnlyOneOutboundCall(t *testing.T) {
	dir := t.TempDir()
	log := NewFileLogStore(filepath.Join(dir, "dispatch-log.json"))
	conflicts := NewConflictQueue(filepath.Join(dir, "conflicts.json"))
	issuer := newFlakyIssuer(0)
	d := New(log, issuer, conflicts)
	r := NewReplayer(d, ReplayOptions{Policy: testPolicy(), Sleep: noSleep})

	const n = 6
	var wg sync.WaitGroup
	results := make([]ReplayResult, n)
	errs := make([]error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], errs[i] = r.Replay(context.Background(), baseRequest())
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("第 %d 个并发重投报错: %v", i, err)
		}
	}
	if got := issuer.callCount(); got != 1 {
		t.Errorf("外呼次数 = %d，期望 1", got)
	}
	for i := 1; i < n; i++ {
		if results[i].TicketNo != results[0].TicketNo {
			t.Errorf("第 %d 个并发重投拿到不同工单号", i)
		}
	}
}

// TestReplayDoesNotRetryRejectedTicket 上游拒绝的工单不重投，直接进冲突队列。
//
// 422 是上游对**内容**的判决：重投一百次还是同样的结果，只是把上游再
// 打扰一遍。冲突条目要带证据行与裁决入口 —— 人拿到就能裁。
func TestReplayDoesNotRetryRejectedTicket(t *testing.T) {
	dir := t.TempDir()
	log := NewFileLogStore(filepath.Join(dir, "dispatch-log.json"))
	conflicts := NewConflictQueue(filepath.Join(dir, "conflicts.json"))
	issuer := newFlakyIssuer(99)
	issuer.failErr = errcode.New(errcode.CodeTicketRejected, ITSMStage, "VN-8821",
		"上游拒绝了这张工单（HTTP 422）：设备状态字段不合法")
	d := New(log, issuer, conflicts)
	r := NewReplayer(d, ReplayOptions{Policy: testPolicy(), Sleep: noSleep})

	res, err := r.Replay(context.Background(), baseRequest())
	if err == nil {
		t.Fatalf("上游拒绝应报错: %+v", res)
	}
	if issuer.callCount() != 1 {
		t.Errorf("外呼次数 = %d，期望 1（不可重试的错误不重投）", issuer.callCount())
	}
	if !res.Conflict {
		t.Errorf("结果没有标记为冲突: %+v", res)
	}
	pending, err := conflicts.Pending(context.Background())
	if err != nil {
		t.Fatalf("读冲突队列失败: %v", err)
	}
	if len(pending) != 1 {
		t.Fatalf("冲突队列条数 = %d，期望 1", len(pending))
	}
	c := pending[0]
	if c.KindOf() != ConflictKindRejected {
		t.Errorf("冲突种类 = %s，期望 %s", c.KindOf(), ConflictKindRejected)
	}
	if len(c.EvidenceRefs) != len(baseRequest().EvidenceRows) {
		t.Errorf("冲突条目缺证据行: %+v", c.EvidenceRefs)
	}
	if c.AdjudicateHintOf() == "" {
		t.Error("冲突条目缺裁决入口说明")
	}
}

// TestDrainReplaysOnlyDueTasks 重投器只重投到点的任务。
//
// 没到下一次可重投时刻的任务原样留着 —— 提前重投等于把上游刚缓过来的
// 一口气又压一遍。
func TestDrainReplaysOnlyDueTasks(t *testing.T) {
	dir := t.TempDir()
	log := NewFileLogStore(filepath.Join(dir, "dispatch-log.json"))
	conflicts := NewConflictQueue(filepath.Join(dir, "conflicts.json"))
	issuer := newFlakyIssuer(0)
	d := New(log, issuer, conflicts)
	queue := NewPendingQueue(filepath.Join(dir, "pending.json"), 10)

	now := time.Date(2026, 11, 19, 10, 22, 0, 0, time.UTC)
	req := baseRequest()
	key, err := IdempotencyKey(req.KeyInput())
	if err != nil {
		t.Fatalf("算幂等键失败: %v", err)
	}
	// 一条到点、一条没到点。
	if err := queue.Enqueue(context.Background(), PendingTask{
		IdempotencyKey: key, DeviceCode: req.DeviceCode, AssetNo: req.AssetNo, RuleID: req.RuleID,
		RuleSetVersion: req.RuleSetVersion, WindowStart: req.WindowStart, WindowEnd: req.WindowEnd,
		EvidenceRows: req.EvidenceRows, SuggestedAction: req.SuggestedAction, ConfirmedBy: req.ConfirmedBy,
		EnqueuedAt: now.Add(-time.Hour), NextAttemptAt: now.Add(-time.Minute),
	}); err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	if err := queue.Enqueue(context.Background(), PendingTask{
		IdempotencyKey: "later", DeviceCode: "VN-9002", AssetNo: "ZC-2022-0308", RuleID: "R5-idle",
		EnqueuedAt: now, NextAttemptAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatalf("入队失败: %v", err)
	}

	r := NewReplayer(d, ReplayOptions{Policy: testPolicy(), Queue: queue, Sleep: noSleep, Now: func() time.Time { return now }})
	out, err := r.Drain(context.Background(), now)
	if err != nil {
		t.Fatalf("重投一轮失败: %v", err)
	}
	if out.Due != 1 {
		t.Errorf("到点任务数 = %d，期望 1", out.Due)
	}
	if out.Succeeded != 1 {
		t.Errorf("派成功数 = %d，期望 1", out.Succeeded)
	}
	if issuer.callCount() != 1 {
		t.Errorf("外呼次数 = %d，期望 1（没到点的任务不该被重投）", issuer.callCount())
	}
	tasks, err := queue.List(context.Background())
	if err != nil {
		t.Fatalf("读待写回队列失败: %v", err)
	}
	if len(tasks) != 1 || tasks[0].IdempotencyKey != "later" {
		t.Errorf("队列内容不对: %+v", tasks)
	}
}

// TestReplayRetriesOnTimeout 超时按退避重投，且重投带同一把幂等键。
//
// 超时与 5xx 是同一类故障：上游没给出结论，不代表结论被否了。退避后
// 重投一把同样的键，上游那边要么补上这张单，要么告诉我们它已经有了 ——
// 不会多派一张。
func TestReplayRetriesOnTimeout(t *testing.T) {
	dir := t.TempDir()
	log := NewFileLogStore(filepath.Join(dir, "dispatch-log.json"))
	conflicts := NewConflictQueue(filepath.Join(dir, "conflicts.json"))
	issuer := newFlakyIssuer(1) // 第一次超时，第二次成功
	issuer.failErr = errcode.New(errcode.CodeUpstreamTimeout, ITSMStage, "VN-8821",
		"上游超时（HTTP 504）：工单系统响应超时")
	d := New(log, issuer, conflicts)
	r := NewReplayer(d, ReplayOptions{Policy: testPolicy(), Sleep: noSleep})

	res, err := r.Replay(context.Background(), baseRequest())
	if err != nil {
		t.Fatalf("超时后退避重投应成功: %v", err)
	}
	if !res.Succeeded() {
		t.Fatalf("重投后没有工单号: %+v", res)
	}
	if issuer.callCount() != 2 {
		t.Errorf("外呼次数 = %d，期望 2（一次超时 + 一次重投成功）", issuer.callCount())
	}
	keys := issuer.keys()
	if keys[0] != keys[1] {
		t.Errorf("重投用了不同的幂等键: %q vs %q", keys[0], keys[1])
	}
	if len(res.Backoffs) != 1 {
		t.Errorf("退避次数 = %d，期望 1", len(res.Backoffs))
	}
}

// TestReplayHonoursMaxAttemptsLimit 重投次数上限按配置生效。
//
// 设备科拍的口径是「最多试 3 次」：上游一直不行就别把这一轮派单拖成
// 十几分钟 —— 到点还不行就落队列，明早再说。
func TestReplayHonoursMaxAttemptsLimit(t *testing.T) {
	dir := t.TempDir()
	log := NewFileLogStore(filepath.Join(dir, "dispatch-log.json"))
	conflicts := NewConflictQueue(filepath.Join(dir, "conflicts.json"))
	issuer := newFlakyIssuer(99) // 一直失败
	d := New(log, issuer, conflicts)

	policy := testPolicy()
	policy.MaxAttempts = 1 // 只试一次
	r := NewReplayer(d, ReplayOptions{Policy: policy, Sleep: noSleep})

	res, err := r.Replay(context.Background(), baseRequest())
	if err == nil {
		t.Fatalf("重试用尽且无队列时应报错: %+v", res)
	}
	if !errcode.Is(err, errcode.CodeDispatchRetryExhausted) {
		t.Errorf("错误码 = %s，期望 %s", errcode.CodeOf(err), errcode.CodeDispatchRetryExhausted)
	}
	if issuer.callCount() != 1 {
		t.Errorf("外呼次数 = %d，期望 1（上限 1 次）", issuer.callCount())
	}
	if len(res.Backoffs) != 0 {
		t.Errorf("退避次数 = %d，期望 0（只有一次尝试就不等）", len(res.Backoffs))
	}
}

// TestReplayDoesNotRetryAuthFailure 令牌不对不重投。
//
// 令牌错了重投多少次都是 401 —— 每次重投都是一次无谓的上游打扰，还会
// 把真正的原因盖住。
func TestReplayDoesNotRetryAuthFailure(t *testing.T) {
	dir := t.TempDir()
	log := NewFileLogStore(filepath.Join(dir, "dispatch-log.json"))
	conflicts := NewConflictQueue(filepath.Join(dir, "conflicts.json"))
	issuer := newFlakyIssuer(99)
	issuer.failErr = errcode.New(errcode.CodeAuthFailed, ITSMStage, "VN-8821",
		"工单系统拒绝：令牌无效（HTTP 401）")
	d := New(log, issuer, conflicts)
	r := NewReplayer(d, ReplayOptions{Policy: testPolicy(), Sleep: noSleep})

	res, err := r.Replay(context.Background(), baseRequest())
	if err == nil {
		t.Fatalf("令牌无效应报错: %+v", res)
	}
	if issuer.callCount() != 1 {
		t.Errorf("外呼次数 = %d，期望 1（不可重试的错误不重投）", issuer.callCount())
	}
	if res.Conflict {
		t.Error("令牌无效不该标成冲突：它不是内容问题，是配置问题")
	}
}

// TestTicketRetryKeepsSameIdempotencyKeyHeader 传输层重投带同一把幂等键。
//
// 真实协议这一层：ITSM 收三次 500 后成功，三次请求头的 Idempotency-Key
// 必须逐字相同 —— 上游据此保证不会派三张单。
func TestTicketRetryKeepsSameIdempotencyKeyHeader(t *testing.T) {
	dbl := &protocolDouble{}
	dbl.handler = func(w http.ResponseWriter, r *http.Request, n int) {
		if n <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprintf(w, `{"message":"服务正在重启"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"ticket_no":"ITSM-000001","created_at":"2026-11-26T10:30:00Z"}`)
	}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	c := newTestClient(t, srv.URL, nil)
	req := sampleTicketRequest()
	receipt, err := c.IssueTicket(context.Background(), req)
	if err != nil {
		t.Fatalf("派单失败: %v", err)
	}
	if receipt.TicketNo != "ITSM-000001" {
		t.Errorf("工单号 = %q，期望 ITSM-000001", receipt.TicketNo)
	}
	if dbl.count() != 3 {
		t.Fatalf("请求次数 = %d，期望 3", dbl.count())
	}
	dbl.mu.Lock()
	defer dbl.mu.Unlock()
	for i, got := range dbl.requests {
		if k := got.Header.Get("Idempotency-Key"); k != req.IdempotencyKey {
			t.Errorf("第 %d 次请求的 Idempotency-Key = %q，期望 %q", i+1, k, req.IdempotencyKey)
		}
	}
}
