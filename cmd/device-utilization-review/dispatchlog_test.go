package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/dispatch"
)

// cliStubIssuer 出站派单替身（仅测试用；真实 ITSM 客户端在 id 39）。
type cliStubIssuer struct {
	calls int
}

func (s *cliStubIssuer) IssueTicket(ctx context.Context, req dispatch.TicketRequest) (dispatch.TicketReceipt, error) {
	s.calls++
	return dispatch.TicketReceipt{TicketNo: "ITSM-2026-000123", CreatedAt: time.Now().UTC()}, nil
}

// captureOutput 跑一段代码并把它打到 stdout 的内容抓回来。
func captureOutput(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("建管道失败: %v", err)
	}
	os.Stdout = w
	runErr := fn()
	w.Close()
	os.Stdout = old
	data, readErr := io.ReadAll(r)
	r.Close()
	if readErr != nil {
		t.Fatalf("读输出失败: %v", readErr)
	}
	return string(data), runErr
}

// TestDispatchLogCommandReadsRealDispatchLog 派单台账查询命令读的是真台账。
//
// 端到端：派单器写出台账 → 命令行按幂等键查得到工单号 → --all 列全部记录。
// 这条链证明「派过单没有」在服务没起来时也查得到 —— 判定清单随时可以重算，
// 派没派过只有台账知道。
func TestDispatchLogCommandReadsRealDispatchLog(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "dispatch", "dispatch-log.json")
	conflictPath := filepath.Join(dir, "dispatch", "conflicts.json")

	log := dispatch.NewFileLogStore(logPath)
	conflicts := dispatch.NewConflictQueue(conflictPath)
	issuer := &cliStubIssuer{}
	d := dispatch.New(log, issuer, conflicts)
	d.Now = func() time.Time { return time.Date(2026, 11, 19, 10, 22, 0, 0, time.UTC) }

	req := dispatch.DispatchRequest{
		DeviceCode:      "VN-8821",
		AssetNo:         "ZC-2021-0188",
		RuleID:          "R5-idle",
		RuleSetVersion:  "idle-utilization@v3",
		WindowStart:     "2026-10-20",
		WindowEnd:       "2026-11-18",
		Threshold:       0.3,
		BaselineVersion: "self-prev-window@v1",
		EvidenceRows:    []string{"vendor_usage.csv:41"},
		SuggestedAction: "调拨至放射科二机房",
		ConfirmedBy:     "设备科 李工",
	}
	res, err := d.Dispatch(context.Background(), req)
	if err != nil {
		t.Fatalf("派单失败: %v", err)
	}

	// 按幂等键查：应当看得到工单号。
	out, err := captureOutput(t, func() error {
		return runDispatchLog([]string{"--log", logPath,
			"--device", "VN-8821", "--rule", "R5-idle",
			"--window-start", "2026-10-20", "--window-end", "2026-11-18"})
	})
	if err != nil {
		t.Fatalf("查派单台账失败: %v", err)
	}
	for _, want := range []string{res.IdempotencyKey, "ITSM-2026-000123", "已派单", "设备科 李工"} {
		if !strings.Contains(out, want) {
			t.Errorf("查询输出里缺少 %q:\n%s", want, out)
		}
	}

	// --all：列全部记录。
	out, err = captureOutput(t, func() error {
		return runDispatchLog([]string{"--log", logPath, "--all"})
	})
	if err != nil {
		t.Fatalf("列全部记录失败: %v", err)
	}
	if !strings.Contains(out, "VN-8821") || !strings.Contains(out, "合计: 1 条") {
		t.Errorf("--all 输出不对:\n%s", out)
	}

	// 查一把没派过单的键：应当明说查无记录，而不是报错。
	out, err = captureOutput(t, func() error {
		return runDispatchLog([]string{"--log", logPath,
			"--device", "VN-9999", "--rule", "R5-idle",
			"--window-start", "2026-10-20", "--window-end", "2026-11-18"})
	})
	if err != nil {
		t.Fatalf("查未派单设备失败: %v", err)
	}
	if !strings.Contains(out, "查无记录") {
		t.Errorf("未派单的设备应打印「查无记录」:\n%s", out)
	}
}

// TestDispatchLogCommandRequiresLookupArgs 什么都不给时报错并说清怎么用。
func TestDispatchLogCommandRequiresLookupArgs(t *testing.T) {
	dir := t.TempDir()
	_, err := captureOutput(t, func() error {
		return runDispatchLog([]string{"--log", filepath.Join(dir, "dispatch-log.json")})
	})
	if err == nil {
		t.Fatal("既不给 --device 也不给 --all 应当报错")
	}
	if !strings.Contains(err.Error(), "--device") || !strings.Contains(err.Error(), "--all") {
		t.Errorf("报错没说清怎么用: %v", err)
	}
}

// TestDispatchLogCommandRejectsMissingKeyFields 查记录的参数缺字段时报错。
func TestDispatchLogCommandRejectsMissingKeyFields(t *testing.T) {
	dir := t.TempDir()
	_, err := captureOutput(t, func() error {
		return runDispatchLog([]string{"--log", filepath.Join(dir, "dispatch-log.json"),
			"--device", "VN-8821"})
	})
	if err == nil {
		t.Fatal("缺规则 id 与窗口应当报错")
	}
	if !strings.Contains(err.Error(), "IDEMPOTENCY_KEY_INVALID") {
		t.Errorf("错误码不对: %v", err)
	}
}

// TestDispatchLogCommandListsConflicts 冲突队列能列出来。
func TestDispatchLogCommandListsConflicts(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "dispatch-log.json")
	conflictPath := filepath.Join(dir, "dispatch", "conflicts.json")

	log := dispatch.NewFileLogStore(logPath)
	conflicts := dispatch.NewConflictQueue(conflictPath)
	issuer := &cliStubIssuer{}
	d := dispatch.New(log, issuer, conflicts)
	d.Now = func() time.Time { return time.Date(2026, 11, 19, 10, 22, 0, 0, time.UTC) }

	req := dispatch.DispatchRequest{
		DeviceCode: "VN-8821", AssetNo: "ZC-2021-0188", RuleID: "R5-idle",
		RuleSetVersion: "idle-utilization@v3", WindowStart: "2026-10-20", WindowEnd: "2026-11-18",
		Threshold: 0.3, EvidenceRows: []string{"vendor_usage.csv:41"},
		SuggestedAction: "调拨", ConfirmedBy: "设备科 李工",
	}
	if _, err := d.Dispatch(context.Background(), req); err != nil {
		t.Fatalf("首次派单失败: %v", err)
	}
	// 同一把键换口径版本 → 键冲突。
	changed := req
	changed.RuleSetVersion = "idle-utilization@v4"
	if _, err := d.Dispatch(context.Background(), changed); err == nil {
		t.Fatal("同键不同内容应当报键冲突")
	}

	out, err := captureOutput(t, func() error {
		return runDispatchLog([]string{"--log", logPath, "--conflicts", conflictPath})
	})
	if err != nil {
		t.Fatalf("列冲突失败: %v", err)
	}
	if !strings.Contains(out, "待裁决 1 条") {
		t.Errorf("冲突队列输出不对:\n%s", out)
	}
	if !strings.Contains(out, "v4") {
		t.Errorf("冲突输出里应看得出新口径版本:\n%s", out)
	}
}
