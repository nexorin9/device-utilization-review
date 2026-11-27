// Command assetstub 是资产台账接口的本地协议替身（**只用于验证**）。
//
// 它不是最终对接方式，也不是产品的一部分 —— 产品代码里没有任何地方引用
// 它。它的唯一用途是：在没有院内台账服务与令牌的情况下，把「真实协议」
// 那条链路真跑一遍 —— 真的发 HTTP PATCH、真的带 Idempotency-Key、真的
// 取回远端状态、真的把状态落进台账接口。
//
// 替身按 docs/interfaces.md §7 的规范说话：
//
//	PATCH /api/v1/assets/{asset_no}
//	  请求头：Authorization: Bearer $ASSET_TOKEN、Idempotency-Key、Content-Type
//	  请求体：status / status_reason / evidence_refs / rule_set_version /
//	          status_source
//	  响应：  {"asset_no":"...","status":"...","status_source":"..."}
//
//	GET /api/v1/assets/{asset_no}
//	  响应：  {"asset_no":"...","status":"...","status_source":"..."}
//
// 行为：
//
//   - 同一把 Idempotency-Key 永远返回同一个状态（幂等语义）；
//   - 缺 Authorization 头 → 401；缺必填字段 → 422；
//   - --conflict-status "资产编号:状态" 让某个资产固定回 409（测冲突路径）；
//   - --fail-status N 可以让替身固定回某个状态码（测失败路径）。
//
// 用法：
//
//	go run ./tests/assetstub --addr 127.0.0.1:9102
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
	addr := flag.String("addr", "127.0.0.1:9102", "监听地址")
	failStatus := flag.Int("fail-status", 0, "固定回这个状态码（0 = 按正常流程回执）")
	conflict := flag.String("conflict-status", "",
		"让某个资产固定回 409，格式「资产编号:远端状态」（如 ZC-2021-0188:返修）")
	seed := flag.String("seed", "",
		"预置台账状态，格式「资产编号:状态」，逗号分隔（如 ZC-2021-0188:在用）")
	flag.Parse()

	conflictAsset, conflictStatus := "", "返修"
	if s := strings.TrimSpace(*conflict); s != "" {
		parts := strings.SplitN(s, ":", 2)
		conflictAsset = strings.TrimSpace(parts[0])
		if len(parts) == 2 && strings.TrimSpace(parts[1]) != "" {
			conflictStatus = strings.TrimSpace(parts[1])
		}
	}

	st := &stub{
		failStatus:     *failStatus,
		conflictAsset:  conflictAsset,
		conflictStatus: conflictStatus,
		assets:         map[string]*assetState{},
		byKey:          map[string]string{},
	}
	// 预置台账：让「回写前的原状态」在演示与验证里取得到。
	for _, item := range strings.Split(*seed, ",") {
		parts := strings.SplitN(strings.TrimSpace(item), ":", 2)
		if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" {
			continue
		}
		st.assets[strings.TrimSpace(parts[0])] = &assetState{
			status: strings.TrimSpace(parts[1]),
			source: "ledger_admin",
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/assets/", st.handleAsset)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"status":"ok"}`)
	})

	fmt.Printf("资产台账协议替身已启动：http://%s/api/v1/assets/{asset_no}\n", *addr)
	fmt.Println("（这是验证用替身，不是最终对接方式；不接受也不校验令牌真值）")
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		log.Printf("替身退出: %v", err)
		os.Exit(1)
	}
}

// assetState 一台设备在替身里的台账状态。
type assetState struct {
	status string
	source string
}

// stub 替身状态。
type stub struct {
	mu             sync.Mutex
	failStatus     int
	conflictAsset  string
	conflictStatus string
	seq            int
	// assets 资产编号 → 台账状态。
	assets map[string]*assetState
	// byKey 幂等键 → 该次回写落到哪个状态（幂等语义）。
	byKey map[string]string
}

// assetRequest 台账回写请求体。
type assetRequest struct {
	Status         string   `json:"status"`
	StatusReason   string   `json:"status_reason"`
	EvidenceRefs   []string `json:"evidence_refs"`
	RuleSetVersion string   `json:"rule_set_version"`
	StatusSource   string   `json:"status_source"`
}

// handleAsset 处理台账回写（PATCH）与状态查询（GET）。
func (s *stub) handleAsset(w http.ResponseWriter, r *http.Request) {
	assetNo := strings.TrimPrefix(r.URL.Path, "/api/v1/assets/")
	if assetNo == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "缺资产编号"})
		return
	}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"message": "缺少 Authorization 头"})
		return
	}

	switch r.Method {
	case http.MethodGet:
		s.mu.Lock()
		st := s.assets[assetNo]
		s.mu.Unlock()
		if st == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"message": "资产不存在"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"asset_no":      assetNo,
			"status":        st.status,
			"status_source": st.source,
		})
	case http.MethodPatch:
		s.handlePatch(w, r, assetNo)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"message": "只接受 PATCH 与 GET"})
	}
}

// handlePatch 处理台账状态回写。
func (s *stub) handlePatch(w http.ResponseWriter, r *http.Request, assetNo string) {
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		writeJSON(w, http.StatusUnprocessableEntity,
			map[string]string{"message": "缺少 Idempotency-Key 头", "reason": "idempotency_key_required"})
		return
	}
	var req assetRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity,
			map[string]string{"message": "请求体不是合法 JSON", "reason": "bad_json"})
		return
	}
	missing := make([]string, 0, 5)
	if req.Status == "" {
		missing = append(missing, "status")
	}
	if req.StatusReason == "" {
		missing = append(missing, "status_reason")
	}
	if req.RuleSetVersion == "" {
		missing = append(missing, "rule_set_version")
	}
	if req.StatusSource == "" {
		missing = append(missing, "status_source")
	}
	if len(req.EvidenceRefs) == 0 {
		missing = append(missing, "evidence_refs")
	}
	if len(missing) > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"message": "缺必填字段：" + strings.Join(missing, "、"),
			"reason":  "required_field_missing",
		})
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.failStatus != 0 {
		writeJSON(w, s.failStatus, map[string]string{"message": "替身按 --fail-status 固定回错"})
		return
	}
	if s.conflictAsset != "" && assetNo == s.conflictAsset {
		writeJSON(w, http.StatusConflict, map[string]string{
			"message":        "台账已被他人改动",
			"current_status": s.conflictStatus,
		})
		return
	}
	if prev, ok := s.byKey[key]; ok {
		// 同一把键 → 同一个状态（幂等语义）。
		writeJSON(w, http.StatusOK, map[string]string{
			"asset_no":      assetNo,
			"status":        prev,
			"status_source": req.StatusSource,
		})
		return
	}
	s.byKey[key] = req.Status
	if _, ok := s.assets[assetNo]; !ok {
		s.seq++
	}
	s.assets[assetNo] = &assetState{status: req.Status, source: req.StatusSource}
	fmt.Printf("[替身] 回写台账：资产 %s → 状态 %s（来源 %s / 幂等键 %s / 证据 %d 行）\n",
		assetNo, req.Status, req.StatusSource, shortKey(key), len(req.EvidenceRefs))
	writeJSON(w, http.StatusOK, map[string]string{
		"asset_no":      assetNo,
		"status":        req.Status,
		"status_source": req.StatusSource,
		"updated_at":    time.Now().UTC().Format(time.RFC3339),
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
