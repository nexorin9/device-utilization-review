// Command itsmstub 是 ITSM 工单接口的本地协议替身（**只用于验证**）。
//
// 它不是最终对接方式，也不是产品的一部分 —— 产品代码里没有任何地方引用
// 它。它的唯一用途是：在没有院内工单服务与令牌的情况下，把「真实协议」
// 那条链路真跑一遍 —— 真的发 HTTP POST、真的带 Idempotency-Key、真的收
// 回执、真的把工单号落进派单台账。
//
// 替身按 docs/interfaces.md §6 的规范说话：
//
//	POST /api/v1/tickets
//	  请求头：Authorization: Bearer $ITSM_TOKEN、Idempotency-Key、Content-Type
//	  请求体：device_code / asset_no / rule_id / evidence_rows /
//	          suggested_action / requested_by / rule_set_version / description
//	  响应：  {"ticket_no":"...","created_at":"..."}
//
// 行为：
//
//   - 同一个 Idempotency-Key 永远返回同一张工单（幂等语义）；
//   - 缺 Authorization 头 → 401；缺必填字段 → 422；
//   - --fail-status N 可以让替身固定回某个状态码（测失败路径）。
//
// 用法：
//
//	go run ./tests/itsmstub --addr 127.0.0.1:9101
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:9101", "监听地址")
	failStatus := flag.Int("fail-status", 0, "固定回这个状态码（0 = 按正常流程回执）")
	flag.Parse()

	st := &stub{
		failStatus: *failStatus,
		tickets:    map[string]string{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/tickets", st.handleTickets)
	mux.HandleFunc("/api/v1/tickets/", st.handleTicketClose)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"status":"ok"}`)
	})

	fmt.Printf("ITSM 协议替身已启动：http://%s/api/v1/tickets\n", *addr)
	fmt.Println("（这是验证用替身，不是最终对接方式；不接受也不校验令牌真值）")
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		log.Printf("替身退出: %v", err)
		os.Exit(1)
	}
}

// stub 替身状态。
type stub struct {
	mu         sync.Mutex
	failStatus int
	seq        int
	// tickets 幂等键 → 工单号。
	tickets map[string]string
}

// ticketRequest 工单请求体。
type ticketRequest struct {
	DeviceCode      string   `json:"device_code"`
	AssetNo         string   `json:"asset_no"`
	RuleID          string   `json:"rule_id"`
	EvidenceRows    []string `json:"evidence_rows"`
	SuggestedAction string   `json:"suggested_action"`
	RequestedBy     string   `json:"requested_by"`
	RuleSetVersion  string   `json:"rule_set_version"`
	Description     string   `json:"description"`
}

// handleTickets 处理工单派发。
func (s *stub) handleTickets(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"message": "只接受 POST"})
		return
	}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"message": "缺少 Authorization 头"})
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		writeJSON(w, http.StatusUnprocessableEntity,
			map[string]string{"message": "缺少 Idempotency-Key 头", "reason": "idempotency_key_required"})
		return
	}

	var req ticketRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity,
			map[string]string{"message": "请求体不是合法 JSON", "reason": "bad_json"})
		return
	}
	missing := make([]string, 0, 7)
	if req.DeviceCode == "" {
		missing = append(missing, "device_code")
	}
	if req.AssetNo == "" {
		missing = append(missing, "asset_no")
	}
	if req.RuleID == "" {
		missing = append(missing, "rule_id")
	}
	if req.RuleSetVersion == "" {
		missing = append(missing, "rule_set_version")
	}
	if req.SuggestedAction == "" {
		missing = append(missing, "suggested_action")
	}
	if req.RequestedBy == "" {
		missing = append(missing, "requested_by")
	}
	if len(req.EvidenceRows) == 0 {
		missing = append(missing, "evidence_rows")
	}
	if len(missing) > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"message": "缺必填字段：" + strings.Join(missing, "、"),
			"reason":  "required_field_missing",
		})
		return
	}

	if s.failStatus != 0 {
		writeJSON(w, s.failStatus, map[string]string{"message": "替身按 --fail-status 固定回错"})
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if no, ok := s.tickets[key]; ok {
		// 同一把键 → 同一张单。
		writeJSON(w, http.StatusOK, map[string]string{
			"ticket_no":  no,
			"created_at": time.Now().UTC().Format(time.RFC3339),
		})
		return
	}
	s.seq++
	no := fmt.Sprintf("ITSM-%06d", s.seq)
	s.tickets[key] = no
	fmt.Printf("[替身] 收到工单：设备 %s / 资产 %s / 规则 %s / 证据 %d 行 / 幂等键 %s → 工单 %s\n",
		req.DeviceCode, req.AssetNo, req.RuleID, len(req.EvidenceRows), shortKey(key), no)
	writeJSON(w, http.StatusCreated, map[string]string{
		"ticket_no":  no,
		"created_at": time.Now().UTC().Format(time.RFC3339),
	})
}

// handleTicketClose 关工单（撤回路径用）。
//
// 替身不校验工单存不存在 —— 它只回执「这张单已关闭」。真实 ITSM 会不会
// 这么宽松由对方决定；替身只管把链路跑通。
func (s *stub) handleTicketClose(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPatch {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"message": "只接受 PATCH"})
		return
	}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"message": "缺少 Authorization 头"})
		return
	}
	ticketNo := strings.TrimPrefix(r.URL.Path, "/api/v1/tickets/")
	if ticketNo == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "缺工单号"})
		return
	}
	var body map[string]string
	_ = json.NewDecoder(r.Body).Decode(&body)
	if strings.TrimSpace(body["close_reason"]) == "" {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"message": "缺 close_reason",
			"reason":  "close_reason_required",
		})
		return
	}
	fmt.Printf("[替身] 关闭工单：%s（原因：%s）\n", ticketNo, body["close_reason"])
	writeJSON(w, http.StatusOK, map[string]string{
		"ticket_no": ticketNo,
		"status":    "closed",
	})
}

// writeJSON 回一个 JSON 响应。
func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// shortKey 幂等键缩略显示（完整键进日志太长）。
func shortKey(key string) string {
	if len(key) <= 12 {
		return key
	}
	return key[:12] + "…"
}
