package dispatch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/errcode"
)

// writeClock 固定时钟：写回台账里的时间戳要可复现。
func writeClock() time.Time {
	return time.Date(2026, 11, 26, 10, 30, 0, 0, time.UTC)
}

// sampleWriteRequest 一条标准写回请求。
func sampleWriteRequest() WriteRequest {
	return WriteRequest{
		DeviceCode:     "VN-8821",
		AssetNo:        "ZC-2021-0188",
		RuleID:         "R5-idle",
		RuleSetVersion: "idle-utilization@v3",
		WindowStart:    "2026-10-20",
		WindowEnd:      "2026-11-18",
		EvidenceRefs:   []string{"vendor_usage.csv:41", "vendor_usage.csv:42"},
	}
}

// fakeTicketCloser 记一次关工单。
type fakeTicketCloser struct {
	closed  []string
	reasons []string
	err     error
}

func (f *fakeTicketCloser) CloseTicket(ctx context.Context, ticketNo, reason string) error {
	if f.err != nil {
		return f.err
	}
	f.closed = append(f.closed, ticketNo)
	f.reasons = append(f.reasons, reason)
	return nil
}

// newWriteBacker 造一个写回器：台账替身 + 固定时钟 + 文件后端写回台账。
func newWriteBacker(t *testing.T, baseURL string, closer TicketCloser) (*WriteBacker, *FileWriteLogStore) {
	t.Helper()
	dbl := newAssetDouble()
	srv := httptest.NewServer(dbl)
	t.Cleanup(srv.Close)

	log := NewFileWriteLogStore(filepath.Join(t.TempDir(), "write-log.json"))
	w := NewWriteBacker(log, newTestAssetClient(t, srv.URL, nil), closer, nil)
	w.Now = writeClock
	return w, log
}

// prepareConfirmed 走到「已确认」这一步。
func prepareConfirmed(t *testing.T, w *WriteBacker) WriteRecord {
	t.Helper()
	ctx := context.Background()
	if _, err := w.Register(ctx, ConfirmRequest{WriteRequest: sampleWriteRequest(), SuggestedStatus: "闲置"}); err != nil {
		t.Fatalf("登记命中失败: %v", err)
	}
	res, err := w.Confirm(ctx, ConfirmRequest{
		WriteRequest:    sampleWriteRequest(),
		ConfirmedBy:     "设备科 李工",
		SuggestedStatus: "闲置",
	})
	if err != nil {
		t.Fatalf("人工确认失败: %v", err)
	}
	return res.Record
}

// TestWriteTransitionTable 迁移表本身：表外的迁移一律不通过。
func TestWriteTransitionTable(t *testing.T) {
	allowed := [][2]string{
		{WriteStateHitPending, WriteStateConfirmed},
		{WriteStateHitPending, WriteStateDismissed},
		{WriteStateConfirmed, WriteStateDispatched},
		{WriteStateConfirmed, WriteStateDismissed},
		{WriteStateDispatched, WriteStateReverted},
	}
	for _, p := range allowed {
		if !CanTransition(p[0], p[1]) {
			t.Errorf("迁移 %s → %s 应当允许", p[0], p[1])
		}
	}
	denied := [][2]string{
		{WriteStateHitPending, WriteStateDispatched}, // 跳过人工确认
		{WriteStateHitPending, WriteStateReverted},
		{WriteStateConfirmed, WriteStateReverted}, // 没派过单没什么可撤回
		{WriteStateConfirmed, WriteStateHitPending},
		{WriteStateDispatched, WriteStateConfirmed},
		{WriteStateDispatched, WriteStateDismissed}, // 派过单只能撤回，不能驳回
		{WriteStateReverted, WriteStateDispatched},  // 撤回的结论不许自己复活
		{WriteStateDismissed, WriteStateConfirmed},
		{WriteStateDismissed, WriteStateDispatched},
		{"", WriteStateConfirmed},
	}
	for _, p := range denied {
		if CanTransition(p[0], p[1]) {
			t.Errorf("迁移 %s → %s 不该允许", p[0], p[1])
		}
	}
}

// TestWriteIllegalTransitionRejected 非法状态迁移被拒并落
// INVALID_STATE_TRANSITION，且状态原样不动。
func TestWriteIllegalTransitionRejected(t *testing.T) {
	w, log := newWriteBacker(t, "", &fakeTicketCloser{})
	ctx := context.Background()

	// 没登记过就确认：状态都还没起步。
	_, err := w.Confirm(ctx, ConfirmRequest{WriteRequest: sampleWriteRequest(), ConfirmedBy: "设备科 李工"})
	if err == nil {
		t.Fatal("没登记就确认居然成功了")
	}
	if !IsInvalidTransition(err) {
		t.Errorf("错误码 = %v，期望 INVALID_STATE_TRANSITION", err)
	}

	prepareConfirmed(t, w)

	// 已确认 → 已派出 → 已撤回，再想拉回已派出：被拒。
	res, err := w.Apply(ctx, ApplyRequest{WriteRequest: sampleWriteRequest(), TicketNo: "ITSM-000001"})
	if err != nil {
		t.Fatalf("回写台账失败: %v", err)
	}
	if res.Record.State != WriteStateDispatched {
		t.Fatalf("状态 = %s，期望 dispatched", res.Record.State)
	}
	if _, err := w.Revert(ctx, RevertRequest{WriteRequest: sampleWriteRequest(), Reason: "经核实设备在正常使用", By: "设备科 李工"}); err != nil {
		t.Fatalf("撤回失败: %v", err)
	}
	_, err = w.Apply(ctx, ApplyRequest{WriteRequest: sampleWriteRequest(), TicketNo: "ITSM-000001"})
	if err == nil {
		t.Fatal("撤回后又被拉回已派出居然成功了")
	}
	if !IsInvalidTransition(err) {
		t.Errorf("错误码 = %v，期望 INVALID_STATE_TRANSITION", err)
	}
	if !strings.Contains(err.Error(), WriteStateReverted) || !strings.Contains(err.Error(), WriteStateDispatched) {
		t.Errorf("错误信息里没点名当前状态与目标状态: %v", err)
	}

	// 状态原样不动。
	recs, err := log.List(ctx)
	if err != nil {
		t.Fatalf("读写回台账失败: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("写回台账记录数 = %d，期望 1", len(recs))
	}
	if recs[0].State != WriteStateReverted {
		t.Errorf("状态 = %s，期望 reverted（原样不动）", recs[0].State)
	}
}

// TestWriteConfirmRequiresHuman 人工确认是唯一入口：没确认人不许往下走。
func TestWriteConfirmRequiresHuman(t *testing.T) {
	w, _ := newWriteBacker(t, "", nil)
	ctx := context.Background()
	if _, err := w.Register(ctx, ConfirmRequest{WriteRequest: sampleWriteRequest()}); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	_, err := w.Confirm(ctx, ConfirmRequest{WriteRequest: sampleWriteRequest(), ConfirmedBy: "  "})
	if err == nil {
		t.Fatal("没有确认人居然确认成功了")
	}
	if !errcode.Is(err, errcode.CodeDispatchNotConfirmed) {
		t.Errorf("错误码 = %v，期望 DISPATCH_NOT_CONFIRMED", err)
	}
}

// TestWriteApplyWritesSuggestionWithSource 回写默认是「产品建议」，
// 请求体里带 status_source=product_suggestion。
//
// 这是「产品只建议不推进」这条纪律在报文上的落点：台账上能看出这条
// 状态是系统建议的，设备科确认后再推进。
func TestWriteApplyWritesSuggestionWithSource(t *testing.T) {
	dbl := newAssetDouble()
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	log := NewFileWriteLogStore(filepath.Join(t.TempDir(), "write-log.json"))
	w := NewWriteBacker(log, newTestAssetClient(t, srv.URL, nil), nil, nil)
	w.Now = writeClock
	ctx := context.Background()

	prepareConfirmed(t, w)
	res, err := w.Apply(ctx, ApplyRequest{WriteRequest: sampleWriteRequest(), TicketNo: "ITSM-000001"})
	if err != nil {
		t.Fatalf("回写台账失败: %v", err)
	}
	if res.Record.StatusSource != StatusSourceProductSuggestion {
		t.Errorf("状态来源 = %s，期望 %s", res.Record.StatusSource, StatusSourceProductSuggestion)
	}

	// 请求体逐项核对：状态来源必须是产品建议。
	var body map[string]any
	if err := json.Unmarshal(dbl.last().Body, &body); err != nil {
		t.Fatalf("请求体不是合法 JSON: %v", err)
	}
	if body["status_source"] != StatusSourceProductSuggestion {
		t.Errorf("请求体 status_source = %v，期望 %s", body["status_source"], StatusSourceProductSuggestion)
	}
	if body["status"] != "闲置" {
		t.Errorf("请求体 status = %v，期望 闲置", body["status"])
	}
	reason, _ := body["status_reason"].(string)
	if !strings.Contains(reason, "产品建议") {
		t.Errorf("状态变更原因里没写明是产品建议: %q", reason)
	}
	if res.Record.RemoteStatus != "闲置" {
		t.Errorf("回写后远端状态 = %q，期望 闲置", res.Record.RemoteStatus)
	}
	if res.Record.PreviousStatus != "在用" {
		t.Errorf("回写前的原状态 = %q，期望 在用", res.Record.PreviousStatus)
	}
}

// TestWriteApplyIsIdempotent 同一把键重复回写只发一次外呼。
func TestWriteApplyIsIdempotent(t *testing.T) {
	dbl := newAssetDouble()
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	log := NewFileWriteLogStore(filepath.Join(t.TempDir(), "write-log.json"))
	w := NewWriteBacker(log, newTestAssetClient(t, srv.URL, nil), nil, nil)
	w.Now = writeClock
	ctx := context.Background()

	prepareConfirmed(t, w)
	if _, err := w.Apply(ctx, ApplyRequest{WriteRequest: sampleWriteRequest(), TicketNo: "ITSM-000001"}); err != nil {
		t.Fatalf("首次回写失败: %v", err)
	}
	patches := dbl.count()
	res, err := w.Apply(ctx, ApplyRequest{WriteRequest: sampleWriteRequest(), TicketNo: "ITSM-000001"})
	if err != nil {
		t.Fatalf("重复回写失败: %v", err)
	}
	if !res.Reused {
		t.Error("重复回写没有复用既有记录")
	}
	if dbl.count() != patches {
		t.Errorf("重复回写又发了外呼：请求数 %d → %d", patches, dbl.count())
	}
}

// TestWriteConflictQueuesBothStatuses 台账被他人改动（409）→ 进冲突队列，
// 本地期望状态与远端当前状态并排摆着。
func TestWriteConflictQueuesBothStatuses(t *testing.T) {
	dbl := &protocolDouble{}
	dbl.handler = func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"asset_no":"ZC-2021-0188","status":"在用"}`))
			return
		}
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"current_status":"返修","message":"台账已被他人改动"}`))
	}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	dir := t.TempDir()
	log := NewFileWriteLogStore(filepath.Join(dir, "write-log.json"))
	conflicts := NewConflictQueue(filepath.Join(dir, "conflicts.json"))
	w := NewWriteBacker(log, newTestAssetClient(t, srv.URL, nil), nil, conflicts)
	w.Now = writeClock
	ctx := context.Background()

	prepareConfirmed(t, w)
	_, err := w.Apply(ctx, ApplyRequest{WriteRequest: sampleWriteRequest(), TicketNo: "ITSM-000001"})
	if err == nil {
		t.Fatal("409 居然回写成功了")
	}
	if !IsAssetConflict(err) {
		t.Errorf("错误码 = %v，期望 ASSET_WRITE_CONFLICT", err)
	}

	pending, err := conflicts.Pending(ctx)
	if err != nil {
		t.Fatalf("读冲突队列失败: %v", err)
	}
	if len(pending) != 1 {
		t.Fatalf("待裁决冲突条数 = %d，期望 1", len(pending))
	}
	c := pending[0]
	if c.KindOf() != ConflictKindAssetWriteConflict {
		t.Errorf("冲突种类 = %s，期望 %s", c.KindOf(), ConflictKindAssetWriteConflict)
	}
	if c.ExpectedStatus != "闲置" {
		t.Errorf("冲突条目里的本地期望状态 = %q，期望 闲置", c.ExpectedStatus)
	}
	if c.RemoteStatus != "返修" {
		t.Errorf("冲突条目里的远端当前状态 = %q，期望 返修", c.RemoteStatus)
	}
	if c.AssetNo != "ZC-2021-0188" {
		t.Errorf("冲突条目里的资产编号 = %q，期望 ZC-2021-0188", c.AssetNo)
	}

	// 冲突后不能把状态记成已派出 —— 台账没写成。
	recs, _ := log.List(ctx)
	if len(recs) != 1 {
		t.Fatalf("写回台账记录数 = %d，期望 1", len(recs))
	}
	if recs[0].State == WriteStateDispatched {
		t.Error("冲突后状态被记成了 dispatched：台账根本没写成")
	}
	if recs[0].LastError == "" {
		t.Error("冲突后没有记下失败原因")
	}
}

// TestWriteRevertRestoresPreviousStatus 撤回路径：关工单 + 台账状态回退到
// 回写前的值 + 记录原因（必填）。
func TestWriteRevertRestoresPreviousStatus(t *testing.T) {
	dbl := newAssetDouble()
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	closer := &fakeTicketCloser{}
	log := NewFileWriteLogStore(filepath.Join(t.TempDir(), "write-log.json"))
	w := NewWriteBacker(log, newTestAssetClient(t, srv.URL, nil), closer, nil)
	w.Now = writeClock
	ctx := context.Background()

	prepareConfirmed(t, w)
	if _, err := w.Apply(ctx, ApplyRequest{WriteRequest: sampleWriteRequest(), TicketNo: "ITSM-000001"}); err != nil {
		t.Fatalf("回写台账失败: %v", err)
	}
	if dbl.current != "闲置" {
		t.Fatalf("回写后台账状态 = %q，期望 闲置", dbl.current)
	}

	res, err := w.Revert(ctx, RevertRequest{
		WriteRequest: sampleWriteRequest(),
		Reason:       "经核实设备在正常使用（临床科室反馈本周有排班）",
		By:           "设备科 李工",
	})
	if err != nil {
		t.Fatalf("撤回失败: %v", err)
	}
	if res.Record.State != WriteStateReverted {
		t.Errorf("状态 = %s，期望 reverted", res.Record.State)
	}
	if dbl.current != "在用" {
		t.Errorf("撤回后台账状态 = %q，期望回退到 在用", dbl.current)
	}
	if res.Record.RevertReason == "" {
		t.Error("撤回原因没记下来")
	}
	if len(closer.closed) != 1 || closer.closed[0] != "ITSM-000001" {
		t.Errorf("关掉的工单 = %v，期望 [ITSM-000001]", closer.closed)
	}
	if len(closer.reasons) != 1 || !strings.Contains(closer.reasons[0], "正常使用") {
		t.Errorf("关单原因 = %v，期望含撤回原因", closer.reasons)
	}
	// 迁移留痕：从 dispatched 到 reverted，且带原因。
	last := res.Record.Transitions[len(res.Record.Transitions)-1]
	if last.From != WriteStateDispatched || last.To != WriteStateReverted {
		t.Errorf("最后一条迁移 = %s → %s，期望 dispatched → reverted", last.From, last.To)
	}
	if last.Reason == "" {
		t.Error("迁移留痕里没有原因")
	}
	if last.StatusAfter != "在用" {
		t.Errorf("迁移留痕里的目标状态 = %q，期望 在用", last.StatusAfter)
	}
}

// TestWriteRevertRequiresReason 撤回原因必填：没原因的撤回等于把一条
// 结论悄悄抹掉。
func TestWriteRevertRequiresReason(t *testing.T) {
	closer := &fakeTicketCloser{}
	w, log := newWriteBacker(t, "", closer)
	ctx := context.Background()

	prepareConfirmed(t, w)
	if _, err := w.Apply(ctx, ApplyRequest{WriteRequest: sampleWriteRequest(), TicketNo: "ITSM-000001"}); err != nil {
		t.Fatalf("回写台账失败: %v", err)
	}
	_, err := w.Revert(ctx, RevertRequest{WriteRequest: sampleWriteRequest(), Reason: "   ", By: "设备科 李工"})
	if err == nil {
		t.Fatal("没写原因居然撤回成功了")
	}
	if !errcode.Is(err, errcode.CodeAssetRequestInvalid) {
		t.Errorf("错误码 = %v，期望 ASSET_REQUEST_INVALID", err)
	}
	if len(closer.closed) != 0 {
		t.Error("没写原因就把工单关了")
	}
	recs, _ := log.List(ctx)
	if recs[0].State != WriteStateDispatched {
		t.Errorf("状态 = %s，期望 dispatched（撤回没发生，状态原样不动）", recs[0].State)
	}
}

// TestWriteRevertFailsWhenTicketCloseFails 关工单失败时不回退台账 ——
// 台账先退回去会让临床科室拿着一张指向「在用」设备的闲置核查单。
func TestWriteRevertFailsWhenTicketCloseFails(t *testing.T) {
	closer := &fakeTicketCloser{err: errcode.New(errcode.CodeUpstream5xx, ITSMStage, "ITSM-000001", "上游故障")}
	w, log := newWriteBacker(t, "", closer)
	ctx := context.Background()

	prepareConfirmed(t, w)
	if _, err := w.Apply(ctx, ApplyRequest{WriteRequest: sampleWriteRequest(), TicketNo: "ITSM-000001"}); err != nil {
		t.Fatalf("回写台账失败: %v", err)
	}
	_, err := w.Revert(ctx, RevertRequest{WriteRequest: sampleWriteRequest(), Reason: "经核实设备在正常使用", By: "设备科 李工"})
	if err == nil {
		t.Fatal("关单失败居然撤回成功了")
	}
	recs, _ := log.List(ctx)
	if recs[0].State != WriteStateDispatched {
		t.Errorf("状态 = %s，期望 dispatched（撤回没发生）", recs[0].State)
	}
	if recs[0].LastError == "" {
		t.Error("没有记下关单失败的原因")
	}
}

// TestWriteDismissIsBypass 驳回是旁路：没派单、没写台账。
func TestWriteDismissIsBypass(t *testing.T) {
	dbl := newAssetDouble()
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	log := NewFileWriteLogStore(filepath.Join(t.TempDir(), "write-log.json"))
	w := NewWriteBacker(log, newTestAssetClient(t, srv.URL, nil), nil, nil)
	w.Now = writeClock
	ctx := context.Background()

	if _, err := w.Register(ctx, ConfirmRequest{WriteRequest: sampleWriteRequest(), SuggestedStatus: "闲置"}); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	res, err := w.Dismiss(ctx, DismissRequest{
		WriteRequest: sampleWriteRequest(),
		Reason:       "设备临时调拨到外科借用，台账那边已另有人处理",
		By:           "设备科 王工",
	})
	if err != nil {
		t.Fatalf("驳回失败: %v", err)
	}
	if res.Record.State != WriteStateDismissed {
		t.Errorf("状态 = %s，期望 dismissed", res.Record.State)
	}
	if dbl.count() != 0 {
		t.Errorf("驳回却发了 %d 次外呼，期望 0 次（旁路不碰外部系统）", dbl.count())
	}
	if res.Record.DismissReason == "" {
		t.Error("驳回原因没记下来")
	}
}

// TestWriteDismissRequiresReasonAndAuthor 驳回也要追到人、写下原因。
func TestWriteDismissRequiresReasonAndAuthor(t *testing.T) {
	w, _ := newWriteBacker(t, "", nil)
	ctx := context.Background()
	if _, err := w.Register(ctx, ConfirmRequest{WriteRequest: sampleWriteRequest()}); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	if _, err := w.Dismiss(ctx, DismissRequest{WriteRequest: sampleWriteRequest(), Reason: "", By: "设备科 王工"}); err == nil {
		t.Error("没写原因居然驳回成功了")
	}
	if _, err := w.Dismiss(ctx, DismissRequest{WriteRequest: sampleWriteRequest(), Reason: "不用管", By: " "}); err == nil {
		t.Error("没人署名居然驳回成功了")
	}
}

// TestWriteAdminChangePath 设备科手工改台账 —— 状态机里的第二条路径。
//
// 这条路**不发外呼**（设备科自己改好的），但本产品要能看出「这条已经
// 不是产品建议了」，并且不再拿产品建议去覆盖它。
func TestWriteAdminChangePath(t *testing.T) {
	dbl := newAssetDouble()
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	log := NewFileWriteLogStore(filepath.Join(t.TempDir(), "write-log.json"))
	w := NewWriteBacker(log, newTestAssetClient(t, srv.URL, nil), nil, nil)
	w.Now = writeClock
	ctx := context.Background()

	prepareConfirmed(t, w)
	res, err := w.SyncAdminChange(ctx, AdminChangeRequest{
		WriteRequest: sampleWriteRequest(),
		Status:       "返修",
		By:           "设备科 王工",
		Reason:       "设备送修，已在台账改为返修",
	})
	if err != nil {
		t.Fatalf("记录设备科改动失败: %v", err)
	}
	if res.Record.StatusSource != StatusSourceLedgerAdmin {
		t.Errorf("状态来源 = %s，期望 %s", res.Record.StatusSource, StatusSourceLedgerAdmin)
	}
	if res.Record.RemoteStatus != "返修" {
		t.Errorf("远端状态 = %q，期望 返修", res.Record.RemoteStatus)
	}
	if dbl.count() != 0 {
		t.Errorf("记录设备科改动却发了 %d 次外呼，期望 0 次", dbl.count())
	}
	last := res.Record.Transitions[len(res.Record.Transitions)-1]
	if last.StatusSource != StatusSourceLedgerAdmin {
		t.Errorf("迁移留痕里的状态来源 = %s，期望 %s", last.StatusSource, StatusSourceLedgerAdmin)
	}
}

// TestWriteAdminChangeRequiresAuthorAndStatus 记录设备科改动也要追到人、
// 有状态。
func TestWriteAdminChangeRequiresAuthorAndStatus(t *testing.T) {
	w, _ := newWriteBacker(t, "", nil)
	ctx := context.Background()
	prepareConfirmed(t, w)
	if _, err := w.SyncAdminChange(ctx, AdminChangeRequest{WriteRequest: sampleWriteRequest(), Status: "返修"}); err == nil {
		t.Error("没人署名居然记录成功了")
	}
	if _, err := w.SyncAdminChange(ctx, AdminChangeRequest{WriteRequest: sampleWriteRequest(), By: "设备科 王工"}); err == nil {
		t.Error("没状态居然记录成功了")
	}
}

// TestWriteApplyRejectsUnknownStatusSource 状态来源只认那两个取值 ——
// 写错来源等于台账上分不清这条是谁改的。
func TestWriteApplyRejectsUnknownStatusSource(t *testing.T) {
	w, _ := newWriteBacker(t, "", nil)
	ctx := context.Background()
	prepareConfirmed(t, w)
	// 野来源在 Apply 内部被拦 —— 写错来源等于台账上分不清这条是谁改的。
	_, err := w.Apply(ctx, ApplyRequest{
		WriteRequest: sampleWriteRequest(),
		Status:       "闲置",
		StatusSource: "随便写的",
	})
	if err == nil {
		t.Fatal("野来源居然被接受了")
	}
	if !errcode.Is(err, errcode.CodeAssetRequestInvalid) {
		t.Errorf("错误码 = %v，期望 ASSET_REQUEST_INVALID", err)
	}
}

// TestWriteApplyRequiresSuggestedStatus 没有建议状态不许写台账 ——
// 不知道该写什么就别写。
func TestWriteApplyRequiresSuggestedStatus(t *testing.T) {
	w, _ := newWriteBacker(t, "", nil)
	ctx := context.Background()
	// 登记时不带建议状态。
	if _, err := w.Register(ctx, ConfirmRequest{WriteRequest: sampleWriteRequest()}); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	if _, err := w.Confirm(ctx, ConfirmRequest{WriteRequest: sampleWriteRequest(), ConfirmedBy: "设备科 李工"}); err != nil {
		t.Fatalf("确认失败: %v", err)
	}
	_, err := w.Apply(ctx, ApplyRequest{WriteRequest: sampleWriteRequest()})
	if err == nil {
		t.Fatal("没有建议状态居然回写成功了")
	}
	if !errcode.Is(err, errcode.CodeAssetRequestInvalid) {
		t.Errorf("错误码 = %v，期望 ASSET_REQUEST_INVALID", err)
	}
}

// TestWriteLogStoreRoundTrip 写回台账落盘往返一致，且同键只留一行。
func TestWriteLogStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "write-log.json")
	log := NewFileWriteLogStore(path)
	ctx := context.Background()

	rec := WriteRecord{
		IdempotencyKey: "key-1",
		DeviceCode:     "VN-8821",
		AssetNo:        "ZC-2021-0188",
		RuleID:         "R5-idle",
		State:          WriteStateConfirmed,
		StatusSource:   StatusSourceProductSuggestion,
		Transitions:    []WriteTransition{{From: WriteStateHitPending, To: WriteStateConfirmed, At: writeClock()}},
	}
	if err := log.Put(ctx, rec); err != nil {
		t.Fatalf("写写回台账失败: %v", err)
	}
	// 同键再写一条不同状态：只有一行。
	rec2 := rec
	rec2.State = WriteStateDispatched
	if err := log.Put(ctx, rec2); err != nil {
		t.Fatalf("写写回台账失败: %v", err)
	}
	got, found, err := log.Lookup(ctx, "key-1")
	if err != nil {
		t.Fatalf("读写回台账失败: %v", err)
	}
	if !found {
		t.Fatal("记录没找到")
	}
	if got.State != WriteStateDispatched {
		t.Errorf("状态 = %s，期望 dispatched（同键覆盖）", got.State)
	}
	all, err := log.List(ctx)
	if err != nil {
		t.Fatalf("列写回台账失败: %v", err)
	}
	if len(all) != 1 {
		t.Errorf("记录数 = %d，期望 1", len(all))
	}

	// 两次写出的文件逐字节一致。
	data1, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读写回台账文件失败: %v", err)
	}
	if err := log.Put(ctx, rec2); err != nil {
		t.Fatalf("写写回台账失败: %v", err)
	}
	data2, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读写回台账文件失败: %v", err)
	}
	if string(data1) != string(data2) {
		t.Error("同一批记录两次写出的文件不一致")
	}
}

// TestWriteLogCorruptFile 写回台账文件坏了要报错，不能当成空的 ——
// 里面存着「台账状态被谁改成什么」，当成空的下一次就会覆盖别人的改动。
func TestWriteLogCorruptFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "write-log.json")
	if err := os.WriteFile(path, []byte("{这不是 JSON"), 0o644); err != nil {
		t.Fatalf("造坏文件失败: %v", err)
	}
	log := NewFileWriteLogStore(path)
	_, _, err := log.Lookup(context.Background(), "key-1")
	if err == nil {
		t.Fatal("坏文件居然读成功了")
	}
	if !IsWriteLogCorrupt(err) {
		t.Errorf("错误码 = %v，期望 DISPATCH_LOG_CORRUPT", err)
	}
}

// TestWriteMissingFileIsNotError 文件不存在不算错误（还没回写过）。
func TestWriteMissingFileIsNotError(t *testing.T) {
	log := NewFileWriteLogStore(filepath.Join(t.TempDir(), "not-there.json"))
	recs, err := log.List(context.Background())
	if err != nil {
		t.Fatalf("列写回台账失败: %v", err)
	}
	if len(recs) != 0 {
		t.Errorf("记录数 = %d，期望 0", len(recs))
	}
}

// TestWriteRegisterIsIdempotent 同一条命中登记两次不报错，也不产生
// 第二条记录。
func TestWriteRegisterIsIdempotent(t *testing.T) {
	w, log := newWriteBacker(t, "", nil)
	ctx := context.Background()
	req := ConfirmRequest{WriteRequest: sampleWriteRequest(), SuggestedStatus: "闲置"}
	if _, err := w.Register(ctx, req); err != nil {
		t.Fatalf("首次登记失败: %v", err)
	}
	res, err := w.Register(ctx, req)
	if err != nil {
		t.Fatalf("重复登记失败: %v", err)
	}
	if !res.Reused {
		t.Error("重复登记没有复用既有记录")
	}
	recs, _ := log.List(ctx)
	if len(recs) != 1 {
		t.Errorf("记录数 = %d，期望 1", len(recs))
	}
}
