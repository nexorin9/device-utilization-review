package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeReplayConfig 写一份带退避与待写回队列配置的配置文件。
//
// 与 writeITSMConfig 的区别：这份把 `dispatch` 一节显式写出来 ——
// 重投次数、抖动种子与待写回队列路径都要按配置生效。
func writeReplayConfig(t *testing.T, dir, baseURL string, retryAttempts int) string {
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
  asset_base_url: "http://asset-ledger.test:8080"
  itsm_base_url: %q
  his_base_url: "http://his-view.test:8080"
  usage_inbox_dir: %q
  request_timeout: "5s"
store:
  backend: "file"
  path: %q
rules:
  dir: %q
report:
  out_dir: %q
dispatch:
  retry_attempts: %d
  retry_base_delay: "10ms"
  retry_max_delay: "40ms"
  retry_seed: 20261126
  retry_jitter_ratio: 0.2
  pending_queue_path: %q
  pending_queue_capacity: 10
credentials:
  itsm_token_env: "ITSM_TOKEN"
`, baseURL, filepath.Join(dir, "usage-inbox"), filepath.Join(dir, "facts"),
		filepath.Join(dir, "rules"), filepath.Join(dir, "reports"), retryAttempts, filepath.Join(dir, "pending-demo.json"))
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("写配置失败: %v", err)
	}
	return path
}

// TestDispatchTicketAndReplaySharePendingQueue 两个写回命令认同一个队列文件。
//
// `dispatch-ticket` 往队列里写、`dispatch-replay` 从队列里读 —— 两边路径
// 必须一致。配置里改了 `dispatch.pending_queue_path` 却只让其中一个命令
// 认，重投就会去读一个空队列：昨晚没派出去的工单永远补不上，而两条命令
// 各自都「看起来正常」。
func TestDispatchTicketAndReplaySharePendingQueue(t *testing.T) {
	dir := t.TempDir()
	// 替身固定回 503：模拟上游抖动，触发「重投用尽 → 落待写回队列」。
	dbl := &itsmDouble{status: http.StatusServiceUnavailable, body: `{"message":"服务正在重启"}`}
	srv := httptest.NewServer(dbl)
	defer srv.Close()

	cfgPath := writeReplayConfig(t, dir, srv.URL, 1)
	pendingPath := filepath.Join(dir, "pending-demo.json")

	t.Setenv("ITSM_TOKEN", "test-token")

	// ① 派单：上游 503，重试用尽 → 落进配置指定的待写回队列。
	args := append([]string{
		"--config", cfgPath,
		"--log", filepath.Join(dir, "dispatch-log.json"),
		"--conflicts", filepath.Join(dir, "conflicts.json"),
	}, baseTicketArgs()...)
	if err := runDispatchTicket(args); err == nil {
		t.Fatal("上游 503 时派单应当报错")
	}
	if _, err := os.Stat(pendingPath); err != nil {
		t.Fatalf("待写回队列文件没落盘（%s）: %v", pendingPath, err)
	}

	// 队列里确实躺着那条请求，带同一把幂等键与证据行。
	data, err := os.ReadFile(pendingPath)
	if err != nil {
		t.Fatalf("读待写回队列失败: %v", err)
	}
	var f struct {
		Tasks []struct {
			IdempotencyKey string   `json:"idempotency_key"`
			DeviceCode     string   `json:"device_code"`
			EvidenceRows   []string `json:"evidence_rows"`
			Attempts       int      `json:"attempts"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatalf("待写回队列格式不对: %v", err)
	}
	if len(f.Tasks) != 1 {
		t.Fatalf("待写回队列条数 = %d，期望 1", len(f.Tasks))
	}
	if f.Tasks[0].DeviceCode != "VN-8821" {
		t.Errorf("队列条目设备编号 = %q，期望 VN-8821", f.Tasks[0].DeviceCode)
	}
	if len(f.Tasks[0].EvidenceRows) != 2 {
		t.Errorf("队列条目丢了证据行: %+v", f.Tasks[0].EvidenceRows)
	}
	if f.Tasks[0].IdempotencyKey == "" {
		t.Error("队列条目缺幂等键")
	}

	// ② 重投：同一条配置，命令读到的必须是**同一个**队列文件。
	//
	// `--now` 推到一小时后：退避时刻已过，这条任务到点了 —— 「只投到点的」
	// 这条纪律这时才真正被验到（不到点的任务原样留着）。
	out, err := captureOutput(t, func() error {
		return runDispatchReplay([]string{
			"--config", cfgPath,
			"--log", filepath.Join(dir, "dispatch-log.json"),
			"--conflicts", filepath.Join(dir, "conflicts.json"),
			"--now", time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
			"--dry-run",
		})
	})
	if err != nil {
		t.Fatalf("干跑重投失败: %v", err)
	}
	if !strings.Contains(out, pendingPath) {
		t.Errorf("重投命令读的不是配置里的队列路径:\n%s", out)
	}
	if !strings.Contains(out, "队列条数: 1") {
		t.Errorf("重投命令没读到队列里那条请求:\n%s", out)
	}
	if !strings.Contains(out, "到点可重投 1 条") {
		t.Errorf("到点后仍没把这条任务算成可重投:\n%s", out)
	}
	if !strings.Contains(out, "VN-8821") {
		t.Errorf("重投命令没列出队列里的设备:\n%s", out)
	}
}
