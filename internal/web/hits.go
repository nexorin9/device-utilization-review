package web

import (
	"encoding/json"
	"net/http"
	"strings"

	"device-utilization-review/internal/errcode"
)

// 命中项处置、待绑定区与歧义队列的接口层。
//
// 这一组端点回答的是「人看完证据之后怎么办」：
//
//	GET  /api/v1/hits            命中项列表（分组与筛选）
//	GET  /api/v1/pending         待绑定区（厂商流水与台账对不上号）
//	GET  /api/v1/ambiguity       歧义队列（命中多台设备）
//	POST /api/v1/hits/dismiss    人工驳回一条命中（原因必填）
//	POST /api/v1/pending/confirm 人工确认绑定
//	POST /api/v1/ambiguity/adjudicate 人工裁决歧义
//
// 三条纪律：
//
//  1. **写操作只有人做**。确认派单、驳回、确认绑定、裁决歧义，四件事都
//     要求「谁」—— 没人签字的处置查不到人，三个月后没人认。
//  2. **驳回必填原因**。一句「不是闲置」三个月后没法复核；原因写清楚
//     「设备调拨中」「刚换机还没攒够历史」，这条结论才站得住。
//  3. **四处人工处置都写审计链**。绑定来源、裁决过程、驳回理由都进链，
//     结论怎么来的能一路问到底。

// pendingEnvelope 待绑定区响应外壳。
type pendingEnvelope struct {
	// Items 待绑定条目。
	Items []PendingRow `json:"items"`
	// Total 条目数（按厂商编号聚合后的条数）。
	Total int `json:"total"`
	// Rows 这批待绑定流水涉及的总行数。
	Rows int `json:"rows"`
	// Stats 这一期的统计口径。
	Stats *Stats `json:"stats,omitempty"`
}

// ambiguityEnvelope 歧义队列响应外壳。
type ambiguityEnvelope struct {
	// Items 歧义条目。
	Items []AmbiguityRow `json:"items"`
	// Total 条目数。
	Total int `json:"total"`
	// Pending 还没裁决的条数。
	Pending int `json:"pending"`
	// Rows 这批歧义流水涉及的总行数。
	Rows int `json:"rows"`
	// Stats 这一期的统计口径。
	Stats *Stats `json:"stats,omitempty"`
}

// handlePending 待绑定区。
//
// GET /api/v1/pending
//
// 待绑定区里的每个厂商编号都带一批候选台账设备与候选理由 —— 界面上
// 让人能看清「这台为什么像、差在哪」，再一键确认。
func (s *Server) handlePending(w http.ResponseWriter, r *http.Request) {
	if !s.requireMethod(w, r, http.MethodGet) {
		return
	}
	if !s.requireAuth(w, r, false) {
		return
	}
	snap, err := s.snapshot(r)
	if err != nil {
		s.writeError(w, err)
		return
	}
	items := snap.Pending
	if items == nil {
		items = []PendingRow{}
	}
	rows := 0
	for _, it := range items {
		rows += it.RowCount
	}
	s.writeJSON(w, http.StatusOK, pendingEnvelope{
		Items: items,
		Total: len(items),
		Rows:  rows,
		Stats: &snap.Stats,
	})
}

// handleAmbiguity 歧义队列。
//
// GET /api/v1/ambiguity
func (s *Server) handleAmbiguity(w http.ResponseWriter, r *http.Request) {
	if !s.requireMethod(w, r, http.MethodGet) {
		return
	}
	if !s.requireAuth(w, r, false) {
		return
	}
	snap, err := s.snapshot(r)
	if err != nil {
		s.writeError(w, err)
		return
	}
	items := snap.Ambiguity
	if items == nil {
		items = []AmbiguityRow{}
	}
	rows, pending := 0, 0
	for _, it := range items {
		rows += it.RowCount
		if !it.Adjudicated {
			pending++
		}
	}
	s.writeJSON(w, http.StatusOK, ambiguityEnvelope{
		Items:   items,
		Total:   len(items),
		Pending: pending,
		Rows:    rows,
		Stats:   &snap.Stats,
	})
}

// handleDismiss 人工驳回一条命中。
//
// POST /api/v1/hits/dismiss
//
// 驳回不发外呼，但也不是「点一下就没了」：原因与驳回人进审计链，
// 处置状态从 pending 变成 dismissed。
func (s *Server) handleDismiss(w http.ResponseWriter, r *http.Request) {
	if !s.requireMethod(w, r, http.MethodPost) {
		return
	}
	if !s.requireAuth(w, r, true) {
		return
	}
	var req DismissRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := dec.Decode(&req); err != nil {
		s.writeError(w, newWebError(errcode.CodeInvalidParameter,
			"请求体不是合法 JSON："+err.Error()))
		return
	}
	if err := validateDismiss(req); err != nil {
		s.writeError(w, err)
		return
	}
	if s.provider == nil {
		s.writeError(w, newWebError(errcode.CodeProviderUnavailable,
			"这个服务没装数据源，驳回通道不可用"))
		return
	}
	res, err := s.provider.Dismiss(r.Context(), req)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}

// validateDismiss 校验驳回入参。
//
// 原因必填、驳回人必填：这两样缺一，这条驳回就查不到人、也复核不了。
func validateDismiss(req DismissRequest) error {
	missing := make([]string, 0, 4)
	if strings.TrimSpace(req.DeviceCode) == "" {
		missing = append(missing, "device_code")
	}
	if strings.TrimSpace(req.Reason) == "" {
		missing = append(missing, "reason")
	}
	if strings.TrimSpace(req.By) == "" {
		missing = append(missing, "by")
	}
	if len(missing) > 0 {
		return newWebError(errcode.CodeInvalidParameter,
			"驳回缺必填字段："+strings.Join(missing, "、")+"（驳回必须写原因与驳回人）")
	}
	return nil
}

// handleConfirmBinding 人工确认绑定。
//
// POST /api/v1/pending/confirm
//
// 一键把某个厂商编号绑到某台台账设备。只改绑定，不发外呼、不改台账状态。
func (s *Server) handleConfirmBinding(w http.ResponseWriter, r *http.Request) {
	if !s.requireMethod(w, r, http.MethodPost) {
		return
	}
	if !s.requireAuth(w, r, true) {
		return
	}
	var req BindingRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := dec.Decode(&req); err != nil {
		s.writeError(w, newWebError(errcode.CodeInvalidParameter,
			"请求体不是合法 JSON："+err.Error()))
		return
	}
	missing := make([]string, 0, 3)
	if strings.TrimSpace(req.VendorCode) == "" {
		missing = append(missing, "vendor_code")
	}
	if strings.TrimSpace(req.AssetNo) == "" {
		missing = append(missing, "asset_no")
	}
	if strings.TrimSpace(req.By) == "" {
		missing = append(missing, "by")
	}
	if len(missing) > 0 {
		s.writeError(w, newWebError(errcode.CodeInvalidParameter,
			"确认绑定缺必填字段："+strings.Join(missing, "、")))
		return
	}
	if s.provider == nil {
		s.writeError(w, newWebError(errcode.CodeProviderUnavailable,
			"这个服务没装数据源，确认绑定通道不可用"))
		return
	}
	res, err := s.provider.ConfirmBinding(r.Context(), req)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}

// handleAdjudicate 人工裁决歧义。
//
// POST /api/v1/ambiguity/adjudicate
//
// 在候选里选定一台设备。裁决幂等：同一个编号重复裁决同一台设备只生效
// 一次；裁决到别的设备被拒（改判要走显式流程）。
func (s *Server) handleAdjudicate(w http.ResponseWriter, r *http.Request) {
	if !s.requireMethod(w, r, http.MethodPost) {
		return
	}
	if !s.requireAuth(w, r, true) {
		return
	}
	var req AdjudicationRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := dec.Decode(&req); err != nil {
		s.writeError(w, newWebError(errcode.CodeInvalidParameter,
			"请求体不是合法 JSON："+err.Error()))
		return
	}
	missing := make([]string, 0, 3)
	if strings.TrimSpace(req.VendorCode) == "" {
		missing = append(missing, "vendor_code")
	}
	if strings.TrimSpace(req.AssetNo) == "" {
		missing = append(missing, "asset_no")
	}
	if strings.TrimSpace(req.By) == "" {
		missing = append(missing, "by")
	}
	if len(missing) > 0 {
		s.writeError(w, newWebError(errcode.CodeInvalidParameter,
			"裁决缺必填字段："+strings.Join(missing, "、")))
		return
	}
	if s.provider == nil {
		s.writeError(w, newWebError(errcode.CodeProviderUnavailable,
			"这个服务没装数据源，裁决通道不可用"))
		return
	}
	res, err := s.provider.Adjudicate(r.Context(), req)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}

// hitVerdictText 给界面用的一句话结论（服务端出，避免界面各写各的）。
func hitVerdictText(v string) string {
	switch v {
	case "idle":
		return "闲置嫌疑"
	case "not_idle":
		return "未闲置"
	case "insufficient_data":
		return "数据不全"
	case "ambiguous":
		return "绑定歧义"
	default:
		return v
	}
}
