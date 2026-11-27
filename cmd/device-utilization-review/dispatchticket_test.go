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

// 协议替身（仅测试用，不是最终对接方式）：记下收到的请求并按脚本回话。
type itsmDouble struct {
	mu       sync.Mutex
	requests []itsmCaptured
	status   int
	body     string
}

type itsmCaptured struct {
	Method string
	Path   string
	Header http.Header
	Body   []byte
}

func (d *itsmDouble) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	d.mu.Lock()
	d.requests = append(d.requests, itsmCaptured{
		Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Body: body,
	})
	status, respBody := d.status, d.body
	d.mu.Unlock()

	if status == 0 {
		status = http.StatusCreated
	}
	if respBody == "" {
		respBody = `{"ticket_no":"ITSM-2026-000123","created_at":"2026-11-26T10:30:00Z"}`
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprint(w, respBody)
}

func (d *itsmDouble) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.requests)
}

func (d *itsmDouble) last() itsmCaptured {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.requests) == 0 {
		return itsmCaptured{}
	}
	return d.requests[len(d.requests)-1]
}

// writeITSMConfig 写一份指向测试工单服务的配置文件。
func writeITSMConfig(t *testing.T, dir, baseURL string) string {
	t.Helper()
	// 配置里声明的目录要先建出来：配置路径校验会拒绝不存在的目录
	// （「配置写了但没生效」要在启动阶段就报出来）。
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
  asset_base_url: "http://asset-ledger.test:8080"
  itsm_base_url: %q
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

// baseTicketArgs 一组完整的派单参数。
func baseTicketArgs() []string {
	return []string{
		"--device", "VN-8821",
		"--asset", "ZC-2021-0188",
		"--rule", "R5-idle",
		"--rule-set-version", "idle-utilization@v3",
		"--window-start", "2026-10-20",
		"--window-end", "2026-11-18",
		"--confirmed-by", "设备科 李工",
		"--suggested-action", "核实实际使用情况；确认长期闲置后按设备科流程走调拨或报废",
		"--evidence", "vendor_usage.csv:41,vendor_usage.csv:42",
		"--baseline-version", "self-prev-window@v1",
		"--device-name", "超声诊断仪",
		"--dept-name", "超声科",
		"--recent-avg", "1.2",
		"--baseline-avg", "10",
		"--threshold-line", "3",
		"--coverage-days", "28",
		"--window-days", "30",
		"--basis-clause", "国卫医发〔2018〕8 号 十、查对制度「设备设施运行」",
	}
}

// TestDispatchTicketSendsRealRequest 派单命令真发工单：
// 请求头、请求体字段与派单台账逐项核对。
//
// 这是本条任务的端到端验收点：不是「客户端函数能跑」，而是**一条命令**
// 真的把工单发出去、真的把工单号落进派单台账。
func TestDispatchTicketSendsRealRequest(t *testing.T) {
	dbl := &itsmDouble{}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	dir := t.TempDir()
	cfg := writeITSMConfig(t, dir, srv.URL)
	t.Setenv("ITSM_TOKEN", "real-token-value-for-test")

	args := append(baseTicketArgs(),
		"--config", cfg,
		"--log", filepath.Join(dir, "dispatch-log.json"),
		"--conflicts", filepath.Join(dir, "conflicts.json"),
	)
	if err := runDispatchTicket(args); err != nil {
		t.Fatalf("派单失败: %v", err)
	}

	if dbl.count() != 1 {
		t.Fatalf("上游收到请求 %d 次，期望 1", dbl.count())
	}
	got := dbl.last()
	if got.Method != http.MethodPost || got.Path != "/api/v1/tickets" {
		t.Errorf("请求 = %s %s，期望 POST /api/v1/tickets", got.Method, got.Path)
	}
	if v := got.Header.Get("Authorization"); v != "Bearer real-token-value-for-test" {
		t.Errorf("Authorization 头 = %q，期望 Bearer <token>", v)
	}
	if v := got.Header.Get("Idempotency-Key"); len(v) != 64 {
		t.Errorf("Idempotency-Key 头 = %q，期望 64 位 sha256", v)
	}

	var body map[string]any
	if err := json.Unmarshal(got.Body, &body); err != nil {
		t.Fatalf("请求体不是合法 JSON: %v", err)
	}
	for _, f := range []string{"device_code", "asset_no", "rule_id", "evidence_rows",
		"suggested_action", "requested_by", "rule_set_version", "description"} {
		if _, ok := body[f]; !ok {
			t.Errorf("请求体缺字段 %s", f)
		}
	}
	if body["requested_by"] != "设备科 李工" {
		t.Errorf("requested_by = %v，期望 设备科 李工", body["requested_by"])
	}

	// 派单台账：工单号落盘了 —— 「派没派过」只有台账知道。
	log := dispatch.NewFileLogStore(filepath.Join(dir, "dispatch-log.json"))
	recs, err := log.List(context.Background())
	if err != nil {
		t.Fatalf("读派单台账失败: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("派单台账条数 = %d，期望 1", len(recs))
	}
	if recs[0].TicketNo != "ITSM-2026-000123" {
		t.Errorf("台账里的工单号 = %q，期望 ITSM-2026-000123", recs[0].TicketNo)
	}
	if recs[0].Status != dispatch.StatusDispatched {
		t.Errorf("台账状态 = %s，期望 %s", recs[0].Status, dispatch.StatusDispatched)
	}
	if recs[0].ConfirmedBy != "设备科 李工" {
		t.Errorf("台账里的确认人 = %q，期望 设备科 李工", recs[0].ConfirmedBy)
	}
}

// TestDispatchTicketSecondRunReusesTicket 同一把幂等键重跑：
// 复用既有工单，不再发外呼。
func TestDispatchTicketSecondRunReusesTicket(t *testing.T) {
	dbl := &itsmDouble{}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	dir := t.TempDir()
	cfg := writeITSMConfig(t, dir, srv.URL)
	t.Setenv("ITSM_TOKEN", "real-token-value-for-test")

	args := append(baseTicketArgs(),
		"--config", cfg,
		"--log", filepath.Join(dir, "dispatch-log.json"),
		"--conflicts", filepath.Join(dir, "conflicts.json"),
	)
	if err := runDispatchTicket(args); err != nil {
		t.Fatalf("首次派单失败: %v", err)
	}
	if err := runDispatchTicket(args); err != nil {
		t.Fatalf("重投失败: %v", err)
	}
	if dbl.count() != 1 {
		t.Errorf("上游收到请求 %d 次，期望 1（重投复用既有工单，不发外呼）", dbl.count())
	}
	log := dispatch.NewFileLogStore(filepath.Join(dir, "dispatch-log.json"))
	recs, _ := log.List(context.Background())
	if len(recs) != 1 {
		t.Errorf("派单台账条数 = %d，期望 1", len(recs))
	}
}

// TestDispatchTicketRejectedGoesToConflictQueue 上游拒绝（422）：
// 命令报错、冲突队列里挂一条待裁决、派单台账留失败记录。
func TestDispatchTicketRejectedGoesToConflictQueue(t *testing.T) {
	dbl := &itsmDouble{
		status: http.StatusUnprocessableEntity,
		body:   `{"message":"设备编号不在台账中","reason":"asset_not_found"}`,
	}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	dir := t.TempDir()
	cfg := writeITSMConfig(t, dir, srv.URL)
	t.Setenv("ITSM_TOKEN", "real-token-value-for-test")

	args := append(baseTicketArgs(),
		"--config", cfg,
		"--log", filepath.Join(dir, "dispatch-log.json"),
		"--conflicts", filepath.Join(dir, "conflicts.json"),
	)
	err := runDispatchTicket(args)
	if err == nil {
		t.Fatal("上游拒绝时应当报错")
	}
	if !dispatch.IsTicketRejected(err) {
		t.Errorf("错误不是 422 拒绝: %v", err)
	}
	conflicts := dispatch.NewConflictQueue(filepath.Join(dir, "conflicts.json"))
	pending, cerr := conflicts.Pending(context.Background())
	if cerr != nil {
		t.Fatalf("读冲突队列失败: %v", cerr)
	}
	if len(pending) != 1 {
		t.Fatalf("冲突队列条数 = %d，期望 1", len(pending))
	}
	if pending[0].KindOf() != dispatch.ConflictKindRejected {
		t.Errorf("冲突种类 = %s，期望 %s", pending[0].KindOf(), dispatch.ConflictKindRejected)
	}
	log := dispatch.NewFileLogStore(filepath.Join(dir, "dispatch-log.json"))
	recs, _ := log.List(context.Background())
	if len(recs) != 1 || recs[0].Status != dispatch.StatusFailed {
		t.Errorf("派单台账应当留一条失败记录，实际 %d 条", len(recs))
	}
}

// TestDispatchTicketRequiresConfirmation 没确认人不派单，且不发外呼。
func TestDispatchTicketRequiresConfirmation(t *testing.T) {
	dbl := &itsmDouble{}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	dir := t.TempDir()
	cfg := writeITSMConfig(t, dir, srv.URL)
	t.Setenv("ITSM_TOKEN", "real-token-value-for-test")

	args := baseTicketArgs()
	// 去掉 --confirmed-by 及其取值。
	filtered := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == "--confirmed-by" {
			i++
			continue
		}
		filtered = append(filtered, args[i])
	}
	filtered = append(filtered, "--config", cfg,
		"--log", filepath.Join(dir, "dispatch-log.json"),
		"--conflicts", filepath.Join(dir, "conflicts.json"))

	err := runDispatchTicket(filtered)
	if err == nil {
		t.Fatal("没有确认人时应当报错")
	}
	if !strings.Contains(err.Error(), "--confirmed-by") {
		t.Errorf("错误信息里没点名缺哪个参数: %v", err)
	}
	if dbl.count() != 0 {
		t.Errorf("上游收到请求 %d 次，期望 0", dbl.count())
	}
}

// TestDispatchTicketRequiresEvidence 没有证据行不派单。
func TestDispatchTicketRequiresEvidence(t *testing.T) {
	dbl := &itsmDouble{}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	dir := t.TempDir()
	cfg := writeITSMConfig(t, dir, srv.URL)
	t.Setenv("ITSM_TOKEN", "real-token-value-for-test")

	args := baseTicketArgs()
	filtered := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == "--evidence" {
			i++
			continue
		}
		filtered = append(filtered, args[i])
	}
	filtered = append(filtered, "--config", cfg,
		"--log", filepath.Join(dir, "dispatch-log.json"),
		"--conflicts", filepath.Join(dir, "conflicts.json"))

	err := runDispatchTicket(filtered)
	if err == nil {
		t.Fatal("没有证据行时应当报错")
	}
	if !strings.Contains(err.Error(), "证据") {
		t.Errorf("错误信息里没说明缺证据: %v", err)
	}
	if dbl.count() != 0 {
		t.Errorf("上游收到请求 %d 次，期望 0", dbl.count())
	}
}

// TestDispatchTicketDryRunSendsNothing 干跑只打印文案，不发外呼。
func TestDispatchTicketDryRunSendsNothing(t *testing.T) {
	dbl := &itsmDouble{}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	dir := t.TempDir()
	cfg := writeITSMConfig(t, dir, srv.URL)
	t.Setenv("ITSM_TOKEN", "real-token-value-for-test")

	args := append(baseTicketArgs(), "--config", cfg, "--dry-run",
		"--log", filepath.Join(dir, "dispatch-log.json"))
	if err := runDispatchTicket(args); err != nil {
		t.Fatalf("干跑失败: %v", err)
	}
	if dbl.count() != 0 {
		t.Errorf("干跑时上游收到请求 %d 次，期望 0", dbl.count())
	}
	// 干跑也不落派单台账：没派出去的单不留痕，免得查台账时以为派过。
	if _, err := os.Stat(filepath.Join(dir, "dispatch-log.json")); err == nil {
		t.Error("干跑不该写派单台账")
	}
}

// TestDispatchTicketMissingCredential 上游令牌没配：不发外呼并报配置错误。
func TestDispatchTicketMissingCredential(t *testing.T) {
	dbl := &itsmDouble{}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	dir := t.TempDir()
	cfg := writeITSMConfig(t, dir, srv.URL)
	os.Unsetenv("ITSM_TOKEN")

	args := append(baseTicketArgs(), "--config", cfg,
		"--log", filepath.Join(dir, "dispatch-log.json"),
		"--conflicts", filepath.Join(dir, "conflicts.json"))
	err := runDispatchTicket(args)
	if err == nil {
		t.Fatal("缺凭据时应当报错")
	}
	if dbl.count() != 0 {
		t.Errorf("上游收到请求 %d 次，期望 0（缺凭据不发请求）", dbl.count())
	}
	// 错误信息里只能有键名，不能有真值。
	if strings.Contains(err.Error(), "real-token-value-for-test") {
		t.Errorf("错误信息里出现了凭据真值: %v", err)
	}
}
