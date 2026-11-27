package dispatch

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"device-utilization-review/internal/audit"
	"device-utilization-review/internal/errcode"
)

// recordingAudit 记录式审计链（仅测试用）。
//
// 它替的是 internal/audit.Chain 这一层：记录追加了什么、什么时候追加的，
// 还能故意失败，用来验证「审计写不下去就不派单」。
type recordingAudit struct {
	mu      sync.Mutex
	entries []audit.Entry
	err     error
}

func (r *recordingAudit) Append(e audit.Entry) (audit.Entry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return audit.Entry{}, r.err
	}
	r.entries = append(r.entries, e)
	return e, nil
}

func (r *recordingAudit) all() []audit.Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]audit.Entry, len(r.entries))
	copy(out, r.entries)
	return out
}

func (r *recordingAudit) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.entries)
}

// orderingIssuer 出站替身：在外呼那一刻看审计链里已经有什么。
type orderingIssuer struct {
	sink *recordingAudit
	mu   sync.Mutex
	// seenAtCall 外呼那一刻审计链里已有多少条。
	seenAtCall int
	calls      int
	fail       error
}

func (o *orderingIssuer) IssueTicket(ctx context.Context, req TicketRequest) (TicketReceipt, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.calls++
	o.seenAtCall = o.sink.count()
	if o.fail != nil {
		return TicketReceipt{}, o.fail
	}
	return TicketReceipt{TicketNo: "ITSM-000001"}, nil
}

// TestAuditEntryIsWrittenBeforeOutboundCall 审计先行：外呼之前链上已经有留痕。
//
// 这条顺序是死的。「工单派出去了但审计里查不到」是最难查的一种状态 ——
// 上游那边有单、这边没记录。所以先落审计，再调外呼。
func TestAuditEntryIsWrittenBeforeOutboundCall(t *testing.T) {
	dir := t.TempDir()
	log := NewFileLogStore(dir + "/dispatch-log.json")
	sink := &recordingAudit{}
	issuer := &orderingIssuer{sink: sink}
	d := New(log, issuer, nil)
	d.Audit = sink
	d.Now = (&fixedClock{t: time.Date(2026, 11, 19, 10, 22, 0, 0, time.UTC)}).Now

	res, err := d.Dispatch(context.Background(), baseRequest())
	if err != nil {
		t.Fatalf("派单失败: %v", err)
	}
	if res.TicketNo != "ITSM-000001" {
		t.Errorf("工单号是 %s", res.TicketNo)
	}
	// 外呼那一刻链上已经有「人工确认」那条。
	if issuer.seenAtCall != 1 {
		t.Errorf("外呼时审计链上有 %d 条，应为 1 条（确认留痕必须先落）", issuer.seenAtCall)
	}
	entries := sink.all()
	if len(entries) != 2 {
		t.Fatalf("链上有 %d 条，应为 2 条（确认 + 已派出）", len(entries))
	}
	if entries[0].Event != audit.EventConfirmed {
		t.Errorf("第一条是 %s，应为 confirmed", entries[0].Event)
	}
	if entries[0].ConfirmedBy != "设备科 李工" {
		t.Errorf("留痕里没有确认人: %+v", entries[0])
	}
	if len(entries[0].FactRowRefs) != 2 {
		t.Errorf("留痕里没有证据行: %+v", entries[0].FactRowRefs)
	}
	if entries[0].StateTransition != audit.TransitionHitPendingToConfirmed {
		t.Errorf("状态迁移是 %q", entries[0].StateTransition)
	}
	if entries[1].Event != audit.EventDispatched {
		t.Errorf("第二条是 %s，应为 dispatched", entries[1].Event)
	}
	if entries[1].TicketNo != "ITSM-000001" {
		t.Errorf("第二条没带工单号: %+v", entries[1])
	}
	if entries[1].StateTransition != audit.TransitionConfirmedToDispatched {
		t.Errorf("第二条的状态迁移是 %q", entries[1].StateTransition)
	}
}

// TestAuditFailureBlocksDispatch 审计写不进去就不派单。
func TestAuditFailureBlocksDispatch(t *testing.T) {
	dir := t.TempDir()
	log := NewFileLogStore(dir + "/dispatch-log.json")
	sink := &recordingAudit{err: errors.New("磁盘满了")}
	issuer := &orderingIssuer{sink: sink}
	d := New(log, issuer, nil)
	d.Audit = sink
	d.Now = (&fixedClock{t: time.Date(2026, 11, 19, 10, 22, 0, 0, time.UTC)}).Now

	_, err := d.Dispatch(context.Background(), baseRequest())
	if err == nil {
		t.Fatal("审计写不进去却把单派出去了 —— 不派比没留痕强")
	}
	if !errcode.Is(err, errcode.CodeAuditWriteFailed) {
		t.Errorf("错误码是 %s，应为 AUDIT_WRITE_FAILED", errcode.CodeOf(err))
	}
	if !strings.Contains(err.Error(), "没有派出去") {
		t.Errorf("错误说明没点明这单没派出去: %v", err)
	}
	if issuer.calls != 0 {
		t.Errorf("审计失败后仍发了 %d 次外呼，应为 0 次", issuer.calls)
	}
}

// TestFailedDispatchLeavesAuditEntry 派单失败也要留痕。
func TestFailedDispatchLeavesAuditEntry(t *testing.T) {
	dir := t.TempDir()
	log := NewFileLogStore(dir + "/dispatch-log.json")
	sink := &recordingAudit{}
	issuer := &orderingIssuer{sink: sink, fail: errors.New("上游 503")}
	d := New(log, issuer, nil)
	d.Audit = sink
	d.Now = (&fixedClock{t: time.Date(2026, 11, 19, 10, 22, 0, 0, time.UTC)}).Now

	if _, err := d.Dispatch(context.Background(), baseRequest()); err == nil {
		t.Fatal("上游 503 却报派单成功")
	}
	entries := sink.all()
	if len(entries) != 2 {
		t.Fatalf("链上有 %d 条，应为 2 条（确认 + 未成功）", len(entries))
	}
	if entries[1].Event != audit.EventDispatchFailed {
		t.Errorf("第二条是 %s，应为 dispatch_failed", entries[1].Event)
	}
	if !strings.Contains(entries[1].Note, "上游 503") {
		t.Errorf("失败原因没留进留痕: %+v", entries[1])
	}
}

// TestDispatchWithoutAuditStillWorks 不接审计链时派单照旧（老调用方不受影响）。
func TestDispatchWithoutAuditStillWorks(t *testing.T) {
	dir := t.TempDir()
	log := NewFileLogStore(dir + "/dispatch-log.json")
	issuer := newStubIssuer()
	d := New(log, issuer, nil)
	d.Now = (&fixedClock{t: time.Date(2026, 11, 19, 10, 22, 0, 0, time.UTC)}).Now

	res, err := d.Dispatch(context.Background(), baseRequest())
	if err != nil {
		t.Fatalf("派单失败: %v", err)
	}
	if res.TicketNo == "" {
		t.Error("没拿到工单号")
	}
}
