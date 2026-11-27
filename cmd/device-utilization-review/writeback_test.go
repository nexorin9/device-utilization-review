package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"device-utilization-review/internal/dispatch"
)

// assetDoubleCLI 台账协议替身（仅测试用，不是最终对接方式）。
//
// 它维护一份「远端台账」：PATCH 改状态，GET 读状态；还能按脚本回
// 409 / 5xx 之类的状态码，用来测冲突与失败路径。
type assetDoubleCLI struct {
	mu       sync.Mutex
	requests []assetCapturedCLI
	// status 固定回这个状态码（0 = 按正常流程走）。
	status int
	// respBody 固定回这个响应体（空 = 按正常流程走）。
	respBody string
	// remote 替身里的远端台账状态。
	remote map[string]string
	// source 替身里记录的状态来源。
	source map[string]string
}

type assetCapturedCLI struct {
	Method string
	Path   string
	Header http.Header
	Body   []byte
}

func (d *assetDoubleCLI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	d.mu.Lock()
	d.requests = append(d.requests, assetCapturedCLI{
		Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Body: body,
	})
	status, respBody := d.status, d.respBody
	d.mu.Unlock()

	if status != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprint(w, respBody)
		return
	}

	assetNo := strings.TrimPrefix(r.URL.Path, "/api/v1/assets/")
	switch r.Method {
	case http.MethodPatch:
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		d.mu.Lock()
		if d.remote == nil {
			d.remote = map[string]string{}
			d.source = map[string]string{}
		}
		d.remote[assetNo] = fmt.Sprint(req["status"])
		d.source[assetNo] = fmt.Sprint(req["status_source"])
		cur := d.remote[assetNo]
		d.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, `{"asset_no":%q,"status":%q,"status_source":%q}`, assetNo, cur, req["status_source"])
	case http.MethodGet:
		d.mu.Lock()
		cur, ok := d.remote[assetNo]
		d.mu.Unlock()
		if !ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			fmt.Fprintf(w, `{"asset_no":%q,"status":"在用","status_source":""}`, assetNo)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, `{"asset_no":%q,"status":%q,"status_source":%q}`, assetNo, cur, d.source[assetNo])
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (d *assetDoubleCLI) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.requests)
}

func (d *assetDoubleCLI) last() assetCapturedCLI {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.requests) == 0 {
		return assetCapturedCLI{}
	}
	return d.requests[len(d.requests)-1]
}

func (d *assetDoubleCLI) remoteStatus(assetNo string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.remote[assetNo]
}

// writeAssetConfig 写一份指向测试台账服务的配置文件。
func writeAssetConfig(t *testing.T, dir, baseURL string) string {
	t.Helper()
	for _, sub := range []string{"rules", "usage-inbox", "facts"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatalf("建目录 %s 失败: %v", sub, err)
		}
	}
	path := filepath.Join(dir, "config.yaml")
	body := fmt.Sprintf(`server:
  addr: "127.0.0.1:0"
ingest:
  device_gateway_base_url: "http://device-gateway.test:8080"
  asset_base_url: %q
  itsm_base_url: "http://itsm.test:8080"
  his_base_url: "http://his-view.test:8080"
  usage_inbox_dir: %q
  request_timeout: "5s"
  max_retries: 1
  page_size: 200
store:
  backend: "file"
  path: %q
rules:
  dir: %q
report:
  out_dir: %q
credentials:
  device_gateway_token_env: "DEVICE_GATEWAY_TOKEN"
  asset_token_env: "ASSET_TOKEN"
  itsm_token_env: "ITSM_TOKEN"
  his_token_env: "HIS_TOKEN"
`, baseURL, filepath.Join(dir, "usage-inbox"), filepath.Join(dir, "facts"), filepath.Join(dir, "rules"), filepath.Join(dir, "reports"))
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("写配置失败: %v", err)
	}
	return path
}

// baseWritebackArgs 一组完整的写回参数。
func baseWritebackArgs() []string {
	return []string{
		"--device", "VN-8821",
		"--asset", "ZC-2021-0188",
		"--rule", "R5-idle",
		"--rule-set-version", "idle-utilization@v3",
		"--window-start", "2026-10-20",
		"--window-end", "2026-11-18",
		"--evidence", "vendor_usage.csv:41,vendor_usage.csv:42",
	}
}

// TestWritebackConfirmThenApply 人工确认 → 回写台账：真发 PATCH，
// 请求体逐项核对，写回台账落盘。
//
// 这是本条任务的端到端验收点：不是「客户端函数能跑」，而是**一条命令**
// 真的把状态写进台账、真的把「谁改的」记进写回台账。
func TestWritebackConfirmThenApply(t *testing.T) {
	dbl := &assetDoubleCLI{}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	dir := t.TempDir()
	cfg := writeAssetConfig(t, dir, srv.URL)
	t.Setenv("ASSET_TOKEN", "real-asset-token-for-test")

	logPath := filepath.Join(dir, "write-log.json")
	conflictsPath := filepath.Join(dir, "conflicts.json")

	// 先确认：hit_pending → confirmed。
	confirmArgs := append([]string{"confirm"}, baseWritebackArgs()...)
	confirmArgs = append(confirmArgs,
		"--config", cfg, "--log", logPath, "--conflicts", conflictsPath,
		"--confirmed-by", "设备科 李工", "--status", "闲置")
	if err := runWriteback(confirmArgs); err != nil {
		t.Fatalf("人工确认失败: %v", err)
	}
	if dbl.count() != 0 {
		t.Errorf("确认阶段发了 %d 次外呼，期望 0 次（确认不碰外部系统）", dbl.count())
	}

	// 再回写：confirmed → dispatched。
	applyArgs := append([]string{"apply"}, baseWritebackArgs()...)
	applyArgs = append(applyArgs,
		"--config", cfg, "--log", logPath, "--conflicts", conflictsPath,
		"--ticket-no", "ITSM-2026-000123", "--status", "闲置")
	if err := runWriteback(applyArgs); err != nil {
		t.Fatalf("回写台账失败: %v", err)
	}

	// 请求头逐项核对。
	patch := dbl.last()
	if patch.Method != http.MethodPatch || patch.Path != "/api/v1/assets/ZC-2021-0188" {
		t.Errorf("请求 = %s %s，期望 PATCH /api/v1/assets/ZC-2021-0188", patch.Method, patch.Path)
	}
	if v := patch.Header.Get("Authorization"); v != "Bearer real-asset-token-for-test" {
		t.Errorf("Authorization 头 = %q，期望 Bearer <token>", v)
	}
	if v := patch.Header.Get("Idempotency-Key"); len(v) != 64 {
		t.Errorf("Idempotency-Key 头 = %q，期望 64 位 sha256", v)
	}

	// 请求体逐项核对 —— 含 status_source。
	var body map[string]any
	if err := json.Unmarshal(patch.Body, &body); err != nil {
		t.Fatalf("请求体不是合法 JSON: %v", err)
	}
	for _, f := range []string{"status", "status_reason", "evidence_refs", "rule_set_version", "status_source"} {
		if _, ok := body[f]; !ok {
			t.Errorf("请求体缺字段 %s", f)
		}
	}
	if body["status"] != "闲置" {
		t.Errorf("status = %v，期望 闲置", body["status"])
	}
	if body["status_source"] != dispatch.StatusSourceProductSuggestion {
		t.Errorf("status_source = %v，期望 %s（产品只建议不推进）",
			body["status_source"], dispatch.StatusSourceProductSuggestion)
	}
	reason, _ := body["status_reason"].(string)
	if !strings.Contains(reason, "产品建议") {
		t.Errorf("status_reason 里没写明是产品建议: %q", reason)
	}

	// 远端状态确实变了。
	if got := dbl.remoteStatus("ZC-2021-0188"); got != "闲置" {
		t.Errorf("替身里的远端状态 = %q，期望 闲置", got)
	}

	// 写回台账落盘了 —— 「台账状态被谁改成什么」只有写回台账知道。
	log := dispatch.NewFileWriteLogStore(logPath)
	recs, err := log.List(context.Background())
	if err != nil {
		t.Fatalf("读写回台账失败: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("写回台账条数 = %d，期望 1", len(recs))
	}
	if recs[0].State != dispatch.WriteStateDispatched {
		t.Errorf("写回状态 = %s，期望 %s", recs[0].State, dispatch.WriteStateDispatched)
	}
	if recs[0].StatusSource != dispatch.StatusSourceProductSuggestion {
		t.Errorf("状态来源 = %s，期望 %s", recs[0].StatusSource, dispatch.StatusSourceProductSuggestion)
	}
	if recs[0].ConfirmedBy != "设备科 李工" {
		t.Errorf("确认人 = %q，期望 设备科 李工", recs[0].ConfirmedBy)
	}
	if recs[0].TicketNo != "ITSM-2026-000123" {
		t.Errorf("关联工单号 = %q，期望 ITSM-2026-000123", recs[0].TicketNo)
	}
}

// TestWritebackApplyIsIdempotentAtCLI 同一把键重复回写只发一次外呼。
func TestWritebackApplyIsIdempotentAtCLI(t *testing.T) {
	dbl := &assetDoubleCLI{}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	dir := t.TempDir()
	cfg := writeAssetConfig(t, dir, srv.URL)
	t.Setenv("ASSET_TOKEN", "real-asset-token-for-test")
	logPath := filepath.Join(dir, "write-log.json")
	conflictsPath := filepath.Join(dir, "conflicts.json")

	confirmArgs := append([]string{"confirm"}, baseWritebackArgs()...)
	confirmArgs = append(confirmArgs, "--config", cfg, "--log", logPath, "--conflicts", conflictsPath,
		"--confirmed-by", "设备科 李工", "--status", "闲置")
	if err := runWriteback(confirmArgs); err != nil {
		t.Fatalf("人工确认失败: %v", err)
	}

	applyArgs := append([]string{"apply"}, baseWritebackArgs()...)
	applyArgs = append(applyArgs, "--config", cfg, "--log", logPath, "--conflicts", conflictsPath,
		"--ticket-no", "ITSM-2026-000123", "--status", "闲置")
	if err := runWriteback(applyArgs); err != nil {
		t.Fatalf("首次回写失败: %v", err)
	}
	patches := dbl.count()
	if err := runWriteback(applyArgs); err != nil {
		t.Fatalf("重复回写失败: %v", err)
	}
	if dbl.count() != patches {
		t.Errorf("重复回写又发了外呼：请求数 %d → %d", patches, dbl.count())
	}
}

// TestWritebackConflictGoesToQueue 台账被他人改动（409）→ 命令报错、
// 冲突队列里两个状态并排摆着。
func TestWritebackConflictGoesToQueue(t *testing.T) {
	dbl := &assetDoubleCLI{
		status:   http.StatusConflict,
		respBody: `{"message":"台账已被他人改动","current_status":"返修"}`,
	}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	dir := t.TempDir()
	cfg := writeAssetConfig(t, dir, srv.URL)
	t.Setenv("ASSET_TOKEN", "real-asset-token-for-test")
	logPath := filepath.Join(dir, "write-log.json")
	conflictsPath := filepath.Join(dir, "conflicts.json")

	confirmArgs := append([]string{"confirm"}, baseWritebackArgs()...)
	confirmArgs = append(confirmArgs, "--config", cfg, "--log", logPath, "--conflicts", conflictsPath,
		"--confirmed-by", "设备科 李工", "--status", "闲置")
	if err := runWriteback(confirmArgs); err != nil {
		t.Fatalf("人工确认失败: %v", err)
	}

	applyArgs := append([]string{"apply"}, baseWritebackArgs()...)
	applyArgs = append(applyArgs, "--config", cfg, "--log", logPath, "--conflicts", conflictsPath,
		"--ticket-no", "ITSM-2026-000123", "--status", "闲置")
	if err := runWriteback(applyArgs); err == nil {
		t.Fatal("409 居然回写成功了")
	}

	pending, err := dispatch.NewConflictQueue(conflictsPath).Pending(context.Background())
	if err != nil {
		t.Fatalf("读冲突队列失败: %v", err)
	}
	if len(pending) != 1 {
		t.Fatalf("待裁决冲突条数 = %d，期望 1", len(pending))
	}
	if pending[0].ExpectedStatus != "闲置" {
		t.Errorf("冲突里的本地期望状态 = %q，期望 闲置", pending[0].ExpectedStatus)
	}
	if pending[0].RemoteStatus != "返修" {
		t.Errorf("冲突里的远端当前状态 = %q，期望 返修", pending[0].RemoteStatus)
	}
}

// TestWritebackRevertRestoresStatus 撤回：关工单 + 台账状态回退到原值。
func TestWritebackRevertRestoresStatus(t *testing.T) {
	assetSrv := httptest.NewServer(&assetDoubleCLI{})
	defer assetSrv.Close()

	itsmDbl := &itsmDouble{}
	itsmSrv := httptest.NewServer(itsmDbl)
	defer itsmSrv.Close()

	dir := t.TempDir()
	cfg := writeAssetConfig(t, dir, assetSrv.URL)
	// 工单地址换成测试替身。
	cfgBody, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatalf("读配置失败: %v", err)
	}
	cfgBody = []byte(strings.Replace(string(cfgBody), `itsm_base_url: "http://itsm.test:8080"`,
		`itsm_base_url: "`+itsmSrv.URL+`"`, 1))
	if err := os.WriteFile(cfg, cfgBody, 0o644); err != nil {
		t.Fatalf("写配置失败: %v", err)
	}
	t.Setenv("ASSET_TOKEN", "real-asset-token-for-test")
	t.Setenv("ITSM_TOKEN", "real-itsm-token-for-test")
	logPath := filepath.Join(dir, "write-log.json")
	conflictsPath := filepath.Join(dir, "conflicts.json")

	confirmArgs := append([]string{"confirm"}, baseWritebackArgs()...)
	confirmArgs = append(confirmArgs, "--config", cfg, "--log", logPath, "--conflicts", conflictsPath,
		"--confirmed-by", "设备科 李工", "--status", "闲置")
	if err := runWriteback(confirmArgs); err != nil {
		t.Fatalf("人工确认失败: %v", err)
	}
	applyArgs := append([]string{"apply"}, baseWritebackArgs()...)
	applyArgs = append(applyArgs, "--config", cfg, "--log", logPath, "--conflicts", conflictsPath,
		"--ticket-no", "ITSM-2026-000123", "--status", "闲置")
	if err := runWriteback(applyArgs); err != nil {
		t.Fatalf("回写台账失败: %v", err)
	}

	revertArgs := append([]string{"revert"}, baseWritebackArgs()...)
	revertArgs = append(revertArgs, "--config", cfg, "--log", logPath, "--conflicts", conflictsPath,
		"--reason", "经核实设备在正常使用", "--by", "设备科 李工")
	if err := runWriteback(revertArgs); err != nil {
		t.Fatalf("撤回失败: %v", err)
	}

	// 工单被关了。
	closed := false
	for _, r := range itsmDbl.requests {
		if r.Method == http.MethodPatch && r.Path == "/api/v1/tickets/ITSM-2026-000123" {
			closed = true
		}
	}
	if !closed {
		t.Error("撤回没有关工单")
	}

	// 写回台账：状态 reverted，原状态被记住。
	log := dispatch.NewFileWriteLogStore(logPath)
	recs, err := log.List(context.Background())
	if err != nil {
		t.Fatalf("读写回台账失败: %v", err)
	}
	if recs[0].State != dispatch.WriteStateReverted {
		t.Errorf("写回状态 = %s，期望 %s", recs[0].State, dispatch.WriteStateReverted)
	}
	if recs[0].RevertReason == "" {
		t.Error("撤回原因没记下来")
	}
	if !recs[0].TicketClosed {
		t.Error("工单关闭状态没记下来")
	}
}

// TestWritebackRevertRequiresReason 撤回没写原因 → 拒绝。
func TestWritebackRevertRequiresReason(t *testing.T) {
	assetSrv := httptest.NewServer(&assetDoubleCLI{})
	defer assetSrv.Close()

	dir := t.TempDir()
	cfg := writeAssetConfig(t, dir, assetSrv.URL)
	t.Setenv("ASSET_TOKEN", "real-asset-token-for-test")
	logPath := filepath.Join(dir, "write-log.json")
	conflictsPath := filepath.Join(dir, "conflicts.json")

	confirmArgs := append([]string{"confirm"}, baseWritebackArgs()...)
	confirmArgs = append(confirmArgs, "--config", cfg, "--log", logPath, "--conflicts", conflictsPath,
		"--confirmed-by", "设备科 李工", "--status", "闲置")
	if err := runWriteback(confirmArgs); err != nil {
		t.Fatalf("人工确认失败: %v", err)
	}
	applyArgs := append([]string{"apply"}, baseWritebackArgs()...)
	applyArgs = append(applyArgs, "--config", cfg, "--log", logPath, "--conflicts", conflictsPath,
		"--ticket-no", "ITSM-2026-000123", "--status", "闲置")
	if err := runWriteback(applyArgs); err != nil {
		t.Fatalf("回写台账失败: %v", err)
	}

	revertArgs := append([]string{"revert"}, baseWritebackArgs()...)
	revertArgs = append(revertArgs, "--config", cfg, "--log", logPath, "--conflicts", conflictsPath,
		"--by", "设备科 李工")
	if err := runWriteback(revertArgs); err == nil {
		t.Fatal("没写原因居然撤回成功了")
	}
}

// TestWritebackIllegalTransitionAtCLI 非法状态迁移被拒。
func TestWritebackIllegalTransitionAtCLI(t *testing.T) {
	assetSrv := httptest.NewServer(&assetDoubleCLI{})
	defer assetSrv.Close()

	dir := t.TempDir()
	cfg := writeAssetConfig(t, dir, assetSrv.URL)
	t.Setenv("ASSET_TOKEN", "real-asset-token-for-test")
	logPath := filepath.Join(dir, "write-log.json")
	conflictsPath := filepath.Join(dir, "conflicts.json")

	// 没确认过就回写：非法迁移。
	applyArgs := append([]string{"apply"}, baseWritebackArgs()...)
	applyArgs = append(applyArgs, "--config", cfg, "--log", logPath, "--conflicts", conflictsPath,
		"--ticket-no", "ITSM-2026-000123", "--status", "闲置")
	if err := runWriteback(applyArgs); err == nil {
		t.Fatal("没确认就回写居然成功了")
	} else if !dispatch.IsInvalidTransition(err) {
		t.Errorf("错误码 = %v，期望 INVALID_STATE_TRANSITION", err)
	}
}

// TestWritebackStatusListsRecords 查写回台账。
func TestWritebackStatusListsRecords(t *testing.T) {
	assetSrv := httptest.NewServer(&assetDoubleCLI{})
	defer assetSrv.Close()

	dir := t.TempDir()
	cfg := writeAssetConfig(t, dir, assetSrv.URL)
	t.Setenv("ASSET_TOKEN", "real-asset-token-for-test")
	logPath := filepath.Join(dir, "write-log.json")
	conflictsPath := filepath.Join(dir, "conflicts.json")

	confirmArgs := append([]string{"confirm"}, baseWritebackArgs()...)
	confirmArgs = append(confirmArgs, "--config", cfg, "--log", logPath, "--conflicts", conflictsPath,
		"--confirmed-by", "设备科 李工", "--status", "闲置")
	if err := runWriteback(confirmArgs); err != nil {
		t.Fatalf("人工确认失败: %v", err)
	}

	statusArgs := []string{"status", "--device", "VN-8821", "--rule", "R5-idle",
		"--window-start", "2026-10-20", "--window-end", "2026-11-18",
		"--log", logPath, "--conflicts", conflictsPath}
	if err := runWriteback(statusArgs); err != nil {
		t.Fatalf("查写回台账失败: %v", err)
	}
}

// TestWritebackDryRunSendsNothing 干跑不发外呼、不落台账。
func TestWritebackDryRunSendsNothing(t *testing.T) {
	dbl := &assetDoubleCLI{}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	dir := t.TempDir()
	cfg := writeAssetConfig(t, dir, srv.URL)
	t.Setenv("ASSET_TOKEN", "real-asset-token-for-test")
	logPath := filepath.Join(dir, "write-log.json")

	applyArgs := append([]string{"apply", "--dry-run"}, baseWritebackArgs()...)
	applyArgs = append(applyArgs, "--config", cfg, "--log", logPath,
		"--ticket-no", "ITSM-2026-000123", "--status", "闲置")
	if err := runWriteback(applyArgs); err != nil {
		t.Fatalf("干跑失败: %v", err)
	}
	if dbl.count() != 0 {
		t.Errorf("干跑却发了 %d 次外呼，期望 0 次", dbl.count())
	}
	if _, err := os.Stat(logPath); err == nil {
		t.Error("干跑却落了写回台账文件")
	}
}

// TestWritebackMissingCredentialNoRequest 凭据缺失 → 不发请求，报错里
// 只有环境变量键名。
func TestWritebackMissingCredentialNoRequest(t *testing.T) {
	dbl := &assetDoubleCLI{}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	dir := t.TempDir()
	cfg := writeAssetConfig(t, dir, srv.URL)
	// 故意不设 ASSET_TOKEN。
	os.Unsetenv("ASSET_TOKEN")
	logPath := filepath.Join(dir, "write-log.json")
	conflictsPath := filepath.Join(dir, "conflicts.json")

	confirmArgs := append([]string{"confirm"}, baseWritebackArgs()...)
	confirmArgs = append(confirmArgs, "--config", cfg, "--log", logPath, "--conflicts", conflictsPath,
		"--confirmed-by", "设备科 李工", "--status", "闲置")
	if err := runWriteback(confirmArgs); err != nil {
		t.Fatalf("人工确认失败: %v", err)
	}
	applyArgs := append([]string{"apply"}, baseWritebackArgs()...)
	applyArgs = append(applyArgs, "--config", cfg, "--log", logPath, "--conflicts", conflictsPath,
		"--ticket-no", "ITSM-2026-000123", "--status", "闲置")
	err := runWriteback(applyArgs)
	if err == nil {
		t.Fatal("凭据缺失居然回写成功了")
	}
	if !strings.Contains(err.Error(), "ASSET_TOKEN") {
		t.Errorf("错误信息里没点名环境变量键名: %v", err)
	}
	if dbl.count() != 0 {
		t.Errorf("凭据缺失却发了 %d 次请求，期望 0 次", dbl.count())
	}
}
