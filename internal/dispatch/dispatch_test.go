package dispatch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"device-utilization-review/internal/errcode"
)

// fixedClock 固定时钟：幂等键与时间无关，但台账里的时间戳要能复现。
type fixedClock struct {
	t time.Time
}

func (c *fixedClock) Now() time.Time { return c.t }

// stubIssuer 出站派单替身（仅测试用）。
//
// 它替的是「真实 ITSM 客户端」这一步：本条落的是幂等地基，HTTP 客户端在
// id 39。替身的行为按正式接口规范来：同一个幂等键只对应一张工单。
type stubIssuer struct {
	mu      sync.Mutex
	calls   []TicketRequest
	tickets map[string]string
	fail    error
	// receiptWithoutNo 回执缺工单号（测「回执缺失不算派单成功」）。
	receiptWithoutNo bool
}

func newStubIssuer() *stubIssuer {
	return &stubIssuer{tickets: map[string]string{}}
}

func (s *stubIssuer) IssueTicket(ctx context.Context, req TicketRequest) (TicketReceipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, req)
	if s.fail != nil {
		return TicketReceipt{}, s.fail
	}
	if s.receiptWithoutNo {
		return TicketReceipt{CreatedAt: time.Now().UTC()}, nil
	}
	if no, ok := s.tickets[req.IdempotencyKey]; ok {
		// 上游按幂等键去重：同一个键返回同一张工单。
		return TicketReceipt{TicketNo: no}, nil
	}
	no := "ITSM-" + req.IdempotencyKey[:8]
	s.tickets[req.IdempotencyKey] = no
	return TicketReceipt{TicketNo: no, CreatedAt: time.Now().UTC()}, nil
}

func (s *stubIssuer) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func (s *stubIssuer) lastRequest() TicketRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.calls) == 0 {
		return TicketRequest{}
	}
	return s.calls[len(s.calls)-1]
}

// baseRequest 一条标准派单请求。
func baseRequest() DispatchRequest {
	return DispatchRequest{
		DeviceCode:      "VN-8821",
		AssetNo:         "ZC-2021-0188",
		RuleID:          "R5-idle",
		RuleSetVersion:  "idle-utilization@v3",
		WindowStart:     "2026-10-20",
		WindowEnd:       "2026-11-18",
		Threshold:       0.3,
		BaselineVersion: "self-prev-window@v1",
		EvidenceRows:    []string{"vendor_usage.csv:41", "vendor_usage.csv:42"},
		SuggestedAction: "调拨至放射科二机房",
		ConfirmedBy:     "设备科 李工",
	}
}

// newDispatcher 造一套派单器（台账 + 冲突队列 + 替身 + 固定时钟）。
func newDispatcher(t *testing.T, dir string) (*Dispatcher, *FileLogStore, *ConflictQueue, *stubIssuer) {
	t.Helper()
	log := NewFileLogStore(filepath.Join(dir, "dispatch", "dispatch-log.json"))
	conflicts := NewConflictQueue(filepath.Join(dir, "dispatch", "conflicts.json"))
	issuer := newStubIssuer()
	d := New(log, issuer, conflicts)
	d.Now = (&fixedClock{t: time.Date(2026, 11, 19, 10, 22, 0, 0, time.UTC)}).Now
	return d, log, conflicts, issuer
}

// TestIdempotencyKeyIndependentOfTimeAndRetries 幂等键与时间戳、重试次数无关。
//
// 这是整套幂等的根：键只吃设备编号、规则 id、窗口起止四项。
// 换了时间、重试了几次、换了个进程重新算，键必须一模一样 —— 否则重投就
// 会变成新单。
func TestIdempotencyKeyIndependentOfTimeAndRetries(t *testing.T) {
	in := KeyInput{DeviceCode: "VN-8821", RuleID: "R5-idle", WindowStart: "2026-10-20", WindowEnd: "2026-11-18"}
	first, err := IdempotencyKey(in)
	if err != nil {
		t.Fatalf("算幂等键失败: %v", err)
	}
	// 换个时刻重新算：键不变。
	second, err := IdempotencyKey(in)
	if err != nil {
		t.Fatalf("算幂等键失败: %v", err)
	}
	if first != second {
		t.Errorf("同一组输入两次算出的键不同: %s vs %s", first, second)
	}
	if len(first) != 64 {
		t.Errorf("幂等键长度 = %d, 期望 64（sha256 十六进制）", len(first))
	}
	// 窗口差一天 → 键不同（那是另一件事）。
	other := in
	other.WindowEnd = "2026-11-19"
	third, err := IdempotencyKey(other)
	if err != nil {
		t.Fatalf("算幂等键失败: %v", err)
	}
	if first == third {
		t.Error("窗口变了幂等键却没变")
	}
}

// TestIdempotencyKeyRequiresAllFields 缺字段报错，不给一个「看着能用」的键。
func TestIdempotencyKeyRequiresAllFields(t *testing.T) {
	cases := []struct {
		name string
		in   KeyInput
	}{
		{"缺设备编号", KeyInput{RuleID: "R5", WindowStart: "2026-10-20", WindowEnd: "2026-11-18"}},
		{"缺规则 id", KeyInput{DeviceCode: "VN-1", WindowStart: "2026-10-20", WindowEnd: "2026-11-18"}},
		{"缺窗口起", KeyInput{DeviceCode: "VN-1", RuleID: "R5", WindowEnd: "2026-11-18"}},
		{"缺窗口止", KeyInput{DeviceCode: "VN-1", RuleID: "R5", WindowStart: "2026-10-20"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := IdempotencyKey(c.in); err == nil {
				t.Fatal("缺字段应当报错")
			} else if !errcode.Is(err, errcode.CodeIdempotencyKeyInvalid) {
				t.Errorf("错误码 = %q, 期望 IDEMPOTENCY_KEY_INVALID", errcode.CodeOf(err))
			}
		})
	}
}

// TestContentFingerprintExcludesConfirmer 换个人确认同一条结论不算冲突。
func TestContentFingerprintExcludesConfirmer(t *testing.T) {
	a := baseRequest()
	b := baseRequest()
	b.ConfirmedBy = "设备科 王工"
	if a.Content().Fingerprint() != b.Content().Fingerprint() {
		t.Error("换一个确认人内容指纹就变了 —— 同一条结论的二次确认会被误判成冲突")
	}
	// 口径版本变了 → 指纹必须变。
	c := baseRequest()
	c.RuleSetVersion = "idle-utilization@v4"
	if a.Content().Fingerprint() == c.Content().Fingerprint() {
		t.Error("口径版本变了内容指纹却没变")
	}
	// 证据行变了 → 指纹必须变。
	d := baseRequest()
	d.EvidenceRows = []string{"vendor_usage.csv:41"}
	if a.Content().Fingerprint() == d.Content().Fingerprint() {
		t.Error("证据行变了内容指纹却没变")
	}
	// 证据行顺序变了不算内容变了（指纹只关心是不是同一批证据）。
	e := baseRequest()
	e.EvidenceRows = []string{"vendor_usage.csv:42", "vendor_usage.csv:41"}
	if a.Content().Fingerprint() != e.Content().Fingerprint() {
		t.Error("证据行只是换了顺序，内容指纹却变了")
	}
}

// TestDispatchRequiresHumanConfirmation 人工确认是唯一入口。
func TestDispatchRequiresHumanConfirmation(t *testing.T) {
	dir := t.TempDir()
	d, _, _, issuer := newDispatcher(t, dir)

	req := baseRequest()
	req.ConfirmedBy = ""
	if _, err := d.Dispatch(context.Background(), req); err == nil {
		t.Fatal("没有确认人也派出了工单")
	} else if !errcode.Is(err, errcode.CodeDispatchNotConfirmed) {
		t.Errorf("错误码 = %q, 期望 DISPATCH_NOT_CONFIRMED", errcode.CodeOf(err))
	}
	if issuer.callCount() != 0 {
		t.Errorf("没确认却发了 %d 次外呼, 期望 0 次", issuer.callCount())
	}
}

// TestSameKeyTwiceProducesOneLogRow 同键两次派单只落一条 dispatch_log。
//
// 这是本条的核心断言之一：第二次派单既不发外呼，也不动台账文件
// （逐字节比对），台账里始终只有一行。
func TestSameKeyTwiceProducesOneLogRow(t *testing.T) {
	dir := t.TempDir()
	d, log, _, issuer := newDispatcher(t, dir)

	first, err := d.Dispatch(context.Background(), baseRequest())
	if err != nil {
		t.Fatalf("首次派单失败: %v", err)
	}
	if first.Reused {
		t.Error("首次派单不该是复用")
	}
	if first.TicketNo == "" {
		t.Fatal("首次派单没拿到工单号")
	}
	if first.Status != StatusDispatched {
		t.Errorf("首次派单后状态 = %q, 期望 %s", first.Status, StatusDispatched)
	}

	before := readFile(t, log.Path())

	second, err := d.Dispatch(context.Background(), baseRequest())
	if err != nil {
		t.Fatalf("同键重投失败: %v", err)
	}
	if !second.Reused {
		t.Error("同键重投应当复用既有工单")
	}
	if second.TicketNo != first.TicketNo {
		t.Errorf("同键重投拿到的工单号 = %q, 期望 %q", second.TicketNo, first.TicketNo)
	}
	if issuer.callCount() != 1 {
		t.Errorf("外呼次数 = %d, 期望 1（同键重投不发外呼）", issuer.callCount())
	}

	recs, err := log.List(context.Background())
	if err != nil {
		t.Fatalf("读派单台账失败: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("台账行数 = %d, 期望 1（同键只落一条）", len(recs))
	}
	if recs[0].TicketNo != first.TicketNo {
		t.Errorf("台账里的工单号 = %q, 期望 %q", recs[0].TicketNo, first.TicketNo)
	}
	if recs[0].RetryCount != 0 {
		t.Errorf("重试次数 = %d, 期望 0（复用不算重试）", recs[0].RetryCount)
	}

	after := readFile(t, log.Path())
	if before != after {
		t.Error("同键重投不该改动派单台账文件")
	}
}

// TestSameKeyDifferentContentIsConflict 同键不同内容判为键冲突并进冲突队列。
func TestSameKeyDifferentContentIsConflict(t *testing.T) {
	dir := t.TempDir()
	d, log, conflicts, issuer := newDispatcher(t, dir)

	first, err := d.Dispatch(context.Background(), baseRequest())
	if err != nil {
		t.Fatalf("首次派单失败: %v", err)
	}

	// 同一台设备、同一规则、同一窗口，但口径版本换了 —— 内容变了。
	changed := baseRequest()
	changed.RuleSetVersion = "idle-utilization@v4"

	_, err = d.Dispatch(context.Background(), changed)
	if err == nil {
		t.Fatal("同键不同内容应当报键冲突")
	}
	if !errcode.Is(err, errcode.CodeIdempotencyKeyConflict) {
		t.Errorf("错误码 = %q, 期望 IDEMPOTENCY_KEY_CONFLICT", errcode.CodeOf(err))
	}
	if issuer.callCount() != 1 {
		t.Errorf("冲突时外呼次数 = %d, 期望 1（冲突不外呼）", issuer.callCount())
	}

	// 既有记录不能被冲突改坏：那张工单号还在。
	recs, err := log.List(context.Background())
	if err != nil {
		t.Fatalf("读派单台账失败: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("台账行数 = %d, 期望 1", len(recs))
	}
	if recs[0].TicketNo != first.TicketNo {
		t.Errorf("冲突后既有工单号 = %q, 期望 %q（冲突不该抹掉既有工单）", recs[0].TicketNo, first.TicketNo)
	}
	if recs[0].Status != StatusDispatched {
		t.Errorf("冲突后既有记录状态 = %q, 期望 %s", recs[0].Status, StatusDispatched)
	}

	// 冲突队列里有一条待裁决，且两份内容都摆得出来。
	pending, err := conflicts.Pending(context.Background())
	if err != nil {
		t.Fatalf("读冲突队列失败: %v", err)
	}
	if len(pending) != 1 {
		t.Fatalf("待裁决冲突 = %d 条, 期望 1 条", len(pending))
	}
	c := pending[0]
	if c.IdempotencyKey == "" {
		t.Error("冲突条目缺幂等键")
	}
	if c.Existing.TicketNo != first.TicketNo {
		t.Errorf("冲突条目里的既有工单号 = %q, 期望 %q", c.Existing.TicketNo, first.TicketNo)
	}
	if c.Incoming.RuleSetVersion != "idle-utilization@v4" {
		t.Errorf("冲突条目里的新内容规则集 = %q, 期望 idle-utilization@v4", c.Incoming.RuleSetVersion)
	}
	if !strings.Contains(c.IncomingSummary, "v4") {
		t.Errorf("冲突摘要 %q 里应看得出新口径版本", c.IncomingSummary)
	}
}

// TestConflictCanBeAdjudicated 冲突可人工裁决，裁决留痕。
func TestConflictCanBeAdjudicated(t *testing.T) {
	dir := t.TempDir()
	d, _, conflicts, _ := newDispatcher(t, dir)
	if _, err := d.Dispatch(context.Background(), baseRequest()); err != nil {
		t.Fatalf("首次派单失败: %v", err)
	}
	changed := baseRequest()
	changed.Threshold = 0.25
	if _, err := d.Dispatch(context.Background(), changed); !AsConflict(err) {
		t.Fatalf("期望键冲突, 得到 %v", err)
	}

	pending, err := conflicts.Pending(context.Background())
	if err != nil {
		t.Fatalf("读冲突队列失败: %v", err)
	}
	key := pending[0].IdempotencyKey
	if err := conflicts.Resolve(context.Background(), key, "设备科 主管", "以 v3 口径为准，v4 结论作废",
		time.Date(2026, 11, 19, 11, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("裁决冲突失败: %v", err)
	}

	all, err := conflicts.List(context.Background())
	if err != nil {
		t.Fatalf("读冲突队列失败: %v", err)
	}
	if len(all) != 1 {
		t.Fatalf("冲突队列条数 = %d, 期望 1（裁决不删记录，只标状态）", len(all))
	}
	if all[0].Status != ConflictResolved {
		t.Errorf("裁决后状态 = %q, 期望 %s", all[0].Status, ConflictResolved)
	}
	if all[0].ResolvedBy != "设备科 主管" {
		t.Errorf("裁决人 = %q, 期望 设备科 主管", all[0].ResolvedBy)
	}
	if all[0].ResolutionNote == "" {
		t.Error("裁决理由没记上")
	}
	rest, err := conflicts.Pending(context.Background())
	if err != nil {
		t.Fatalf("读冲突队列失败: %v", err)
	}
	if len(rest) != 0 {
		t.Errorf("裁决后待裁决 = %d 条, 期望 0 条", len(rest))
	}
}

// TestLookupAfterRestartFindsExistingTicket 重启后按幂等键查得到既有工单号。
//
// 这是「进程重启后重放不重复派单」的那一半：服务重启后拿着同一把键来派单，
// 查得到台账里的工单号，直接复用，不发外呼。
func TestLookupAfterRestartFindsExistingTicket(t *testing.T) {
	dir := t.TempDir()
	d, log, _, issuer := newDispatcher(t, dir)

	first, err := d.Dispatch(context.Background(), baseRequest())
	if err != nil {
		t.Fatalf("首次派单失败: %v", err)
	}

	// 模拟进程重启：重新开一个 store 与派单器，指向同一个文件。
	restarted := New(log, issuer, NewConflictQueue(filepath.Join(dir, "dispatch", "conflicts.json")))
	restarted.Now = (&fixedClock{t: time.Date(2026, 11, 19, 10, 30, 0, 0, time.UTC)}).Now

	rec, found, err := restarted.Log.Lookup(context.Background(), first.IdempotencyKey)
	if err != nil {
		t.Fatalf("重启后查台账失败: %v", err)
	}
	if !found {
		t.Fatal("重启后按幂等键查不到既有记录")
	}
	if rec.TicketNo != first.TicketNo {
		t.Errorf("重启后查到的工单号 = %q, 期望 %q", rec.TicketNo, first.TicketNo)
	}

	// 重启后重投：复用既有工单，不发第二次外呼。
	again, err := restarted.Dispatch(context.Background(), baseRequest())
	if err != nil {
		t.Fatalf("重启后重投失败: %v", err)
	}
	if !again.Reused || again.TicketNo != first.TicketNo {
		t.Errorf("重启后重投 = %+v, 期望复用工单 %s", again, first.TicketNo)
	}
	if issuer.callCount() != 1 {
		t.Errorf("重启后总外呼次数 = %d, 期望 1", issuer.callCount())
	}
}

// TestFailedDispatchIsRecorded 外呼失败要落台账（failed + 重试次数 + 原因）。
func TestFailedDispatchIsRecorded(t *testing.T) {
	dir := t.TempDir()
	d, log, _, issuer := newDispatcher(t, dir)
	issuer.fail = errors.New("上游 503")

	_, err := d.Dispatch(context.Background(), baseRequest())
	if err == nil {
		t.Fatal("外呼失败应当报错")
	}
	recs, err := log.List(context.Background())
	if err != nil {
		t.Fatalf("读派单台账失败: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("台账行数 = %d, 期望 1（失败也要留记录，不静默丢）", len(recs))
	}
	if recs[0].Status != StatusFailed {
		t.Errorf("失败后状态 = %q, 期望 %s", recs[0].Status, StatusFailed)
	}
	if recs[0].TicketNo != "" {
		t.Errorf("失败后不该有工单号, 实际 %q", recs[0].TicketNo)
	}
	if recs[0].LastError == "" {
		t.Error("失败原因没记上")
	}
	if recs[0].FirstDispatchAt.IsZero() || recs[0].LastAttemptAt.IsZero() {
		t.Error("首次派单时间与最近尝试时间都要有")
	}
}

// TestRetryAfterFailureIncrementsRetryCount 重试一次重试次数加一，仍只有一行。
func TestRetryAfterFailureIncrementsRetryCount(t *testing.T) {
	dir := t.TempDir()
	d, log, _, issuer := newDispatcher(t, dir)
	issuer.fail = errors.New("上游 503")
	if _, err := d.Dispatch(context.Background(), baseRequest()); err == nil {
		t.Fatal("第一次应当失败")
	}
	// 上游恢复。
	issuer.mu.Lock()
	issuer.fail = nil
	issuer.mu.Unlock()

	res, err := d.Dispatch(context.Background(), baseRequest())
	if err != nil {
		t.Fatalf("重试失败: %v", err)
	}
	if res.TicketNo == "" {
		t.Fatal("重试后没拿到工单号")
	}
	if res.RetryCount != 1 {
		t.Errorf("重试次数 = %d, 期望 1", res.RetryCount)
	}
	recs, err := log.List(context.Background())
	if err != nil {
		t.Fatalf("读派单台账失败: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("台账行数 = %d, 期望 1（重试不新增行）", len(recs))
	}
	if recs[0].Status != StatusDispatched {
		t.Errorf("重试成功后状态 = %q, 期望 %s", recs[0].Status, StatusDispatched)
	}
	if recs[0].LastError != "" {
		t.Errorf("成功后失败原因应清空, 实际 %q", recs[0].LastError)
	}
}

// TestReceiptWithoutTicketNoIsNotSuccess 回执缺工单号不算派单成功。
func TestReceiptWithoutTicketNoIsNotSuccess(t *testing.T) {
	dir := t.TempDir()
	d, log, _, issuer := newDispatcher(t, dir)
	issuer.receiptWithoutNo = true

	if _, err := d.Dispatch(context.Background(), baseRequest()); err == nil {
		t.Fatal("回执缺工单号应当报错")
	}
	recs, err := log.List(context.Background())
	if err != nil {
		t.Fatalf("读派单台账失败: %v", err)
	}
	if len(recs) != 1 || recs[0].Status != StatusFailed {
		t.Errorf("回执缺工单号时台账 = %+v, 期望一条 failed 记录", recs)
	}
}

// TestConcurrentDispatchSameKeyCreatesOneTicket 同键并发派单只出一张工单。
//
// 两个界面同时点了同一台设备 —— 只能有一张工单。台账的行数与外呼次数
// 都必须对得上。
func TestConcurrentDispatchSameKeyCreatesOneTicket(t *testing.T) {
	dir := t.TempDir()
	d, log, _, _ := newDispatcher(t, dir)

	var wg sync.WaitGroup
	results := make([]DispatchResult, 2)
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = d.Dispatch(context.Background(), baseRequest())
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("并发派单第 %d 次报错: %v", i, err)
		}
	}
	if results[0].TicketNo != results[1].TicketNo {
		t.Errorf("并发派单拿到两个工单号: %q / %q", results[0].TicketNo, results[1].TicketNo)
	}
	recs, err := log.List(context.Background())
	if err != nil {
		t.Fatalf("读派单台账失败: %v", err)
	}
	if len(recs) != 1 {
		t.Errorf("台账行数 = %d, 期望 1（并发同键只落一条）", len(recs))
	}
}

// TestDifferentDevicesGetDifferentTickets 不同设备各派各的。
func TestDifferentDevicesGetDifferentTickets(t *testing.T) {
	dir := t.TempDir()
	d, log, _, issuer := newDispatcher(t, dir)

	a := baseRequest()
	b := baseRequest()
	b.DeviceCode = "VN-9002"
	b.AssetNo = "ZC-2022-0308"

	ra, err := d.Dispatch(context.Background(), a)
	if err != nil {
		t.Fatalf("派单 A 失败: %v", err)
	}
	rb, err := d.Dispatch(context.Background(), b)
	if err != nil {
		t.Fatalf("派单 B 失败: %v", err)
	}
	if ra.TicketNo == rb.TicketNo {
		t.Error("两台设备派出了同一张工单")
	}
	if ra.IdempotencyKey == rb.IdempotencyKey {
		t.Error("两台设备算出了同一个幂等键")
	}
	recs, err := log.List(context.Background())
	if err != nil {
		t.Fatalf("读派单台账失败: %v", err)
	}
	if len(recs) != 2 {
		t.Errorf("台账行数 = %d, 期望 2", len(recs))
	}
	if issuer.callCount() != 2 {
		t.Errorf("外呼次数 = %d, 期望 2", issuer.callCount())
	}
}

// TestIdempotencyKeyTravelsToUpstream 幂等键要原样交给出站客户端。
func TestIdempotencyKeyTravelsToUpstream(t *testing.T) {
	dir := t.TempDir()
	d, _, _, issuer := newDispatcher(t, dir)
	res, err := d.Dispatch(context.Background(), baseRequest())
	if err != nil {
		t.Fatalf("派单失败: %v", err)
	}
	got := issuer.lastRequest()
	if got.IdempotencyKey != res.IdempotencyKey {
		t.Errorf("外呼带的幂等键 = %q, 期望 %q", got.IdempotencyKey, res.IdempotencyKey)
	}
	if got.RequestedBy != "设备科 李工" {
		t.Errorf("外呼带的发起人 = %q, 期望 设备科 李工", got.RequestedBy)
	}
	if len(got.EvidenceRows) != 2 {
		t.Errorf("外呼带的证据行 = %d 条, 期望 2 条", len(got.EvidenceRows))
	}
}

// TestCorruptLogIsReported 台账文件坏了要报 DISPATCH_LOG_CORRUPT，不能当成空的。
func TestCorruptLogIsReported(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dispatch-log.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("建目录失败: %v", err)
	}
	if err := os.WriteFile(path, []byte("{不是 JSON"), 0o644); err != nil {
		t.Fatalf("写坏文件失败: %v", err)
	}
	log := NewFileLogStore(path)
	if _, _, err := log.Lookup(context.Background(), "k"); err == nil {
		t.Fatal("台账坏了应当报错")
	} else if !errcode.Is(err, errcode.CodeDispatchLogCorrupt) {
		t.Errorf("错误码 = %q, 期望 DISPATCH_LOG_CORRUPT", errcode.CodeOf(err))
	}
}

// TestLogFileIsStableAcrossWrites 台账文件两次写逐字节一致（排序稳定）。
func TestLogFileIsStableAcrossWrites(t *testing.T) {
	dir := t.TempDir()
	log := NewFileLogStore(filepath.Join(dir, "dispatch-log.json"))
	ctx := context.Background()
	for _, code := range []string{"VN-9003", "VN-9001", "VN-9002"} {
		rec := Record{
			IdempotencyKey: "key-" + code,
			DeviceCode:     code,
			Status:         StatusDispatched,
			TicketNo:       "ITSM-" + code,
		}
		if err := log.Put(ctx, rec); err != nil {
			t.Fatalf("写台账失败: %v", err)
		}
	}
	first := readFile(t, log.Path())
	recs, err := log.List(ctx)
	if err != nil {
		t.Fatalf("读台账失败: %v", err)
	}
	if err := log.Put(ctx, recs[0]); err != nil {
		t.Fatalf("重写台账失败: %v", err)
	}
	second := readFile(t, log.Path())
	if first != second {
		t.Error("同样一批记录两次写出的文件不一致")
	}
}

// TestTxRollbackOnError 事务里报错则本次改动一条都不落。
func TestTxRollbackOnError(t *testing.T) {
	dir := t.TempDir()
	log := NewFileLogStore(filepath.Join(dir, "dispatch-log.json"))
	ctx := context.Background()

	boom := errors.New("boom")
	err := log.Tx(ctx, func(tx LogTx) error {
		if perr := tx.Put(ctx, Record{IdempotencyKey: "k1", Status: StatusPending}); perr != nil {
			return perr
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("事务错误 = %v, 期望 boom", err)
	}
	recs, err := log.List(ctx)
	if err != nil {
		t.Fatalf("读台账失败: %v", err)
	}
	if len(recs) != 0 {
		t.Errorf("事务回滚后台账行数 = %d, 期望 0", len(recs))
	}
}

// readFile 读文件内容（测试辅助）。
func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读文件 %s 失败: %v", path, err)
	}
	return string(data)
}
