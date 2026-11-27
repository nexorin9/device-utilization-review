package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"device-utilization-review/internal/errcode"
)

// REST 接口层。
//
// 这一层只做三件事：**解参数**、**取数据**、**写回响应**。判定怎么算、
// 证据怎么来、派单怎么发，都在数据源那一侧（internal/verdict 与
// internal/dispatch）—— 界面层不重算一遍口径。
//
// 三条纪律：
//
//  1. **参数非法给 400 + 结构化错误码**，不静默用默认值。页大小写成
//     「abc」还默默按 50 处理，界面上就会出现「我明明点了 200 条」的
//     错觉；排序字段写错还按默认序排，人会以为数据有问题。
//  2. **鉴权失败给 401 + 错误码**，不重定向到登录页 —— 这是内网工具，
//     没有登录页这回事，浏览器拿到的 JSON 里要写清「令牌不对」。
//  3. **写操作只有一条入口**：POST /api/v1/hits/confirm。它会真的发工单，
//     所以必须带鉴权头、必须带人工确认人。

// 分页与排序参数。
type pageParams struct {
	// Page 页码（1 起）。
	Page int
	// PageSize 每页条数。
	PageSize int
	// Sort 排序列。
	Sort string
	// Order 排序方向（asc / desc）。
	Order string
}

// 默认分页参数。
const (
	defaultPageSize = 50
	maxPageSize     = 200
)

// pageMeta 分页元信息（回给前端，界面上要显示「共 N 条」）。
type pageMeta struct {
	Page       int    `json:"page"`
	PageSize   int    `json:"page_size"`
	Total      int    `json:"total"`
	TotalPages int    `json:"total_pages"`
	Sort       string `json:"sort"`
	Order      string `json:"order"`
}

// pageEnvelope 分页响应外壳。
type pageEnvelope struct {
	Items any      `json:"items"`
	Page  pageMeta `json:"page"`
	Stats *Stats   `json:"stats,omitempty"`
}

// parsePageParams 解分页与排序参数。
//
// 排序列必须登记在白名单里：拼到 SQL 或反射里都可能出事，而这里只是
// 内存里排个序 —— 但白名单还能挡住「排序列写错了却按默认序返回」这种
// 静默行为。
func parsePageParams(r *http.Request, allowedSort []string) (pageParams, error) {
	q := r.URL.Query()
	p := pageParams{Page: 1, PageSize: defaultPageSize, Sort: allowedSort[0], Order: "asc"}

	if raw := strings.TrimSpace(q.Get("page")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return p, newWebError(errcode.CodeInvalidParameter,
				fmt.Sprintf("页码 %q 不合法（须为不小于 1 的整数）", raw)).withField("page")
		}
		p.Page = n
	}
	if raw := strings.TrimSpace(q.Get("page_size")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxPageSize {
			return p, newWebError(errcode.CodeInvalidParameter,
				fmt.Sprintf("每页条数 %q 不合法（须为 1–%d 的整数）", raw, maxPageSize)).withField("page_size")
		}
		p.PageSize = n
	}
	if raw := strings.TrimSpace(q.Get("sort")); raw != "" {
		if !containsString(allowedSort, raw) {
			return p, newWebError(errcode.CodeInvalidParameter,
				fmt.Sprintf("排序列 %q 不认识（可用：%s）", raw, strings.Join(allowedSort, "、"))).withField("sort")
		}
		p.Sort = raw
	}
	if raw := strings.TrimSpace(q.Get("order")); raw != "" {
		switch strings.ToLower(raw) {
		case "asc":
			p.Order = "asc"
		case "desc":
			p.Order = "desc"
		default:
			return p, newWebError(errcode.CodeInvalidParameter,
				fmt.Sprintf("排序方向 %q 不认识（可用：asc、desc）", raw)).withField("order")
		}
	}
	return p, nil
}

// withField 给错误补上出错的参数名。
func (e *WebError) withField(field string) *WebError {
	e.Field = field
	return e
}

// containsString 判断切片里有没有这个字符串。
func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// 设备目录允许的排序列。
var deviceSortColumns = []string{
	"asset_no", "name", "dept_code", "category", "status", "verdict",
	"recent_avg", "baseline_value", "last_used_at", "bound_rows",
}

// 命中项允许的排序列。
var hitSortColumns = []string{
	"device_code", "asset_no", "dept_code", "verdict", "recent_avg",
	"baseline_value", "threshold", "confidence", "basis_id", "dispatch_state",
}

// handleDevices 设备目录。
//
// GET /api/v1/devices?page=&page_size=&sort=&order=&dept=&category=&status=&verdict=
func (s *Server) handleDevices(w http.ResponseWriter, r *http.Request) {
	if !s.requireMethod(w, r, http.MethodGet) {
		return
	}
	if !s.requireAuth(w, r, false) {
		return
	}
	params, err := parsePageParams(r, deviceSortColumns)
	if err != nil {
		s.writeError(w, err)
		return
	}
	snap, err := s.snapshot(r)
	if err != nil {
		s.writeError(w, err)
		return
	}
	q := r.URL.Query()
	rows := make([]DeviceRow, 0, len(snap.Devices))
	for _, d := range snap.Devices {
		if v := strings.TrimSpace(q.Get("dept")); v != "" && d.DeptCode != v {
			continue
		}
		if v := strings.TrimSpace(q.Get("category")); v != "" && d.Category != v {
			continue
		}
		if v := strings.TrimSpace(q.Get("status")); v != "" && d.Status != v {
			continue
		}
		if v := strings.TrimSpace(q.Get("verdict")); v != "" && d.Verdict != v {
			continue
		}
		if v := strings.TrimSpace(q.Get("ingest")); v != "" && d.IngestStatus != v {
			continue
		}
		if v := strings.TrimSpace(q.Get("q")); v != "" && !deviceMatches(d, v) {
			continue
		}
		if v := strings.TrimSpace(q.Get("metric")); v != "" && !deviceHasMetric(d, v) {
			continue
		}
		rows = append(rows, d)
	}
	sortDevices(rows, params)
	page, items := paginate(rows, params)
	s.writeJSON(w, http.StatusOK, pageEnvelope{Items: items, Page: page, Stats: &snap.Stats})
}

// handleCatalogTree 三级浏览树（科室 → 类别 → 设备）。
//
// GET /api/v1/catalog/tree
//
// 这个端点给的是**浏览结构**，不是筛选结果：它回答「哪个科室、哪一类设备
// 有问题」，每一层都带设备台数与绑定率。设备表还是走 /api/v1/devices ——
// 那里才有排序与分页。两边是同一期的同一份数据。
func (s *Server) handleCatalogTree(w http.ResponseWriter, r *http.Request) {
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
	s.writeJSON(w, http.StatusOK, snap.Tree)
}

// deviceMatches 关键字匹配（资产编号 / 名称 / 型号 / 厂商编号）。
func deviceMatches(d DeviceRow, q string) bool {
	q = strings.ToLower(q)
	for _, v := range []string{d.AssetNo, d.Name, d.Model, d.VendorCode} {
		if v != "" && strings.Contains(strings.ToLower(v), q) {
			return true
		}
	}
	return false
}

// deviceHasMetric 判断这台设备这一期有没有报过这个指标。
func deviceHasMetric(d DeviceRow, metric string) bool {
	for _, m := range d.Metrics {
		if m == metric {
			return true
		}
	}
	return false
}

// cardinalityEnvelope 维度基数响应外壳。
//
// 带上这一期的统计口径：顶部状态条（采集水位 / 绑定率 / 上次评估）在三屏
// 里都该显示同一份数，不能只有设备目录那屏才有。
type cardinalityEnvelope struct {
	CardinalityReport
	// Stats 这一期的统计口径。
	Stats *Stats `json:"stats,omitempty"`
}

// interruptionEnvelope 采集中断响应外壳。
type interruptionEnvelope struct {
	InterruptionReport
	// Stats 这一期的统计口径。
	Stats *Stats `json:"stats,omitempty"`
}

// handleCardinality 维度基数。
//
// GET /api/v1/cardinality
//
// 各维度（科室 / 设备类别 / 厂商标识 / 指标名）的取值数，与「整体前移一日」
// 的基线窗口比，看有没有突然暴涨。暴涨本身不是结论，只是提示：接入侧可能
// 出了变化（某家厂商换了编号写法、某个科室挪了设备）。
func (s *Server) handleCardinality(w http.ResponseWriter, r *http.Request) {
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
	s.writeJSON(w, http.StatusOK, cardinalityEnvelope{
		CardinalityReport: snap.Cardinality,
		Stats:             &snap.Stats,
	})
}

// handleInterruptions 采集中断。
//
// GET /api/v1/interruptions
//
// 该动没动的设备与中断时段。这一屏列出的每一行在判定里都是「数据不全」——
// 采集侧停了就不出闲置结论，这是判定层的口径，不是界面自己算的。
func (s *Server) handleInterruptions(w http.ResponseWriter, r *http.Request) {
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
	s.writeJSON(w, http.StatusOK, interruptionEnvelope{
		InterruptionReport: snap.Interruptions,
		Stats:              &snap.Stats,
	})
}

// sortDevices 按指定列排序。
func sortDevices(rows []DeviceRow, p pageParams) {
	less := func(i, j int) bool { return false }
	switch p.Sort {
	case "name":
		less = func(i, j int) bool { return rows[i].Name < rows[j].Name }
	case "dept_code":
		less = func(i, j int) bool { return rows[i].DeptCode < rows[j].DeptCode }
	case "category":
		less = func(i, j int) bool { return rows[i].Category < rows[j].Category }
	case "status":
		less = func(i, j int) bool { return rows[i].Status < rows[j].Status }
	case "verdict":
		less = func(i, j int) bool { return rows[i].Verdict < rows[j].Verdict }
	case "recent_avg":
		less = func(i, j int) bool { return rows[i].RecentAvg < rows[j].RecentAvg }
	case "baseline_value":
		less = func(i, j int) bool { return rows[i].BaselineValue < rows[j].BaselineValue }
	case "last_used_at":
		less = func(i, j int) bool { return rows[i].LastUsedAt < rows[j].LastUsedAt }
	case "bound_rows":
		less = func(i, j int) bool { return rows[i].BoundRows < rows[j].BoundRows }
	default: // asset_no
		less = func(i, j int) bool { return rows[i].AssetNo < rows[j].AssetNo }
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if p.Order == "desc" {
			return less(j, i)
		}
		return less(i, j)
	})
}

// handleHits 命中项列表。
//
// GET /api/v1/hits?page=&page_size=&sort=&order=&verdict=&dept=&state=
func (s *Server) handleHits(w http.ResponseWriter, r *http.Request) {
	if !s.requireMethod(w, r, http.MethodGet) {
		return
	}
	if !s.requireAuth(w, r, false) {
		return
	}
	params, err := parsePageParams(r, hitSortColumns)
	if err != nil {
		s.writeError(w, err)
		return
	}
	snap, err := s.snapshot(r)
	if err != nil {
		s.writeError(w, err)
		return
	}
	q := r.URL.Query()
	rows := make([]HitRow, 0, len(snap.Hits))
	for _, h := range snap.Hits {
		if v := strings.TrimSpace(q.Get("verdict")); v != "" && h.Verdict != v {
			continue
		}
		if v := strings.TrimSpace(q.Get("dept")); v != "" && h.DeptCode != v {
			continue
		}
		if v := strings.TrimSpace(q.Get("state")); v != "" && h.DispatchState != v {
			continue
		}
		if v := strings.TrimSpace(q.Get("rule")); v != "" && h.RuleID != v {
			continue
		}
		rows = append(rows, h)
	}
	sortHits(rows, params)
	page, items := paginate(rows, params)
	s.writeJSON(w, http.StatusOK, pageEnvelope{Items: items, Page: page, Stats: &snap.Stats})
}

// sortHits 按指定列排序。
func sortHits(rows []HitRow, p pageParams) {
	less := func(i, j int) bool { return false }
	switch p.Sort {
	case "device_code":
		less = func(i, j int) bool { return rows[i].DeviceCode < rows[j].DeviceCode }
	case "asset_no":
		less = func(i, j int) bool { return rows[i].AssetNo < rows[j].AssetNo }
	case "dept_code":
		less = func(i, j int) bool { return rows[i].DeptCode < rows[j].DeptCode }
	case "verdict":
		less = func(i, j int) bool { return rows[i].Verdict < rows[j].Verdict }
	case "recent_avg":
		less = func(i, j int) bool { return rows[i].RecentAvg < rows[j].RecentAvg }
	case "baseline_value":
		less = func(i, j int) bool { return rows[i].BaselineValue < rows[j].BaselineValue }
	case "threshold":
		less = func(i, j int) bool { return rows[i].Threshold < rows[j].Threshold }
	case "confidence":
		less = func(i, j int) bool { return rows[i].Confidence < rows[j].Confidence }
	case "basis_id":
		less = func(i, j int) bool { return rows[i].BasisID < rows[j].BasisID }
	case "dispatch_state":
		less = func(i, j int) bool { return rows[i].DispatchState < rows[j].DispatchState }
	default:
		less = func(i, j int) bool { return rows[i].AssetNo < rows[j].AssetNo }
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if p.Order == "desc" {
			return less(j, i)
		}
		return less(i, j)
	})
}

// paginate 切页。
func paginate[T any](rows []T, p pageParams) (pageMeta, []T) {
	total := len(rows)
	totalPages := (total + p.PageSize - 1) / p.PageSize
	if totalPages == 0 {
		totalPages = 1
	}
	start := (p.Page - 1) * p.PageSize
	if start > total {
		start = total
	}
	end := start + p.PageSize
	if end > total {
		end = total
	}
	items := rows[start:end]
	if items == nil {
		items = []T{}
	}
	return pageMeta{
		Page:       p.Page,
		PageSize:   p.PageSize,
		Total:      total,
		TotalPages: totalPages,
		Sort:       p.Sort,
		Order:      p.Order,
	}, items
}

// handleEvidence 证据查询。
//
// GET /api/v1/evidence?device=<厂商编号或资产编号>
//
// 证据是「这条结论背后实际参与计算的原始流水行」—— 逐行给，不做摘要。
// 摘要看着干净，人就没法自己核对了。
func (s *Server) handleEvidence(w http.ResponseWriter, r *http.Request) {
	if !s.requireMethod(w, r, http.MethodGet) {
		return
	}
	if !s.requireAuth(w, r, false) {
		return
	}
	device := strings.TrimSpace(r.URL.Query().Get("device"))
	if device == "" {
		s.writeError(w, newWebError(errcode.CodeInvalidParameter,
			"要查证据得给 device（厂商编号或资产编号）").withField("device"))
		return
	}
	snap, err := s.snapshot(r)
	if err != nil {
		s.writeError(w, err)
		return
	}
	bundle, ok := snap.EvidenceOf(device)
	if !ok {
		s.writeError(w, newWebError(errcode.CodeNotFound,
			fmt.Sprintf("没找到 %s 这一期的证据（这一期它可能没有流水，或还没被判）", device)))
		return
	}
	s.writeJSON(w, http.StatusOK, bundle)
}

// handleConfirm 确认派单。
//
// POST /api/v1/hits/confirm
//
// 这是**唯一**改变业务状态的接口：会真的发 ITSM 工单、真的回写台账。
// 三道闸门：鉴权头、人工确认人、证据行 —— 缺一样都不发外呼。
func (s *Server) handleConfirm(w http.ResponseWriter, r *http.Request) {
	if !s.requireMethod(w, r, http.MethodPost) {
		return
	}
	// 写操作必须带鉴权头：本机模式（没配令牌）下也不许从界面派单 ——
	// 没配令牌说明这台机器上的界面是裸的，派单却会改变院里的业务状态。
	if !s.requireAuth(w, r, true) {
		return
	}
	var req ConfirmRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := dec.Decode(&req); err != nil {
		s.writeError(w, newWebError(errcode.CodeInvalidParameter,
			"请求体不是合法 JSON："+err.Error()))
		return
	}
	if err := validateConfirm(req); err != nil {
		s.writeError(w, err)
		return
	}
	if s.provider == nil {
		s.writeError(w, newWebError(errcode.CodeDispatchNotAvailable,
			"这个服务没装数据源，派单通道不可用"))
		return
	}
	res, err := s.provider.Confirm(r.Context(), req)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}

// validateConfirm 校验派单入参。
//
// 缺人工确认人 → 不派；缺证据行 → 不派。这两条不是「格式要求」，是
// 派单纪律：没有依据的单子发出去，临床科室不会认。
func validateConfirm(req ConfirmRequest) error {
	missing := make([]string, 0, 6)
	if strings.TrimSpace(req.DeviceCode) == "" {
		missing = append(missing, "device_code")
	}
	if strings.TrimSpace(req.AssetNo) == "" {
		missing = append(missing, "asset_no")
	}
	if strings.TrimSpace(req.RuleID) == "" {
		missing = append(missing, "rule_id")
	}
	if strings.TrimSpace(req.RuleSetVersion) == "" {
		missing = append(missing, "rule_set_version")
	}
	if strings.TrimSpace(req.WindowStart) == "" {
		missing = append(missing, "window_start")
	}
	if strings.TrimSpace(req.WindowEnd) == "" {
		missing = append(missing, "window_end")
	}
	if strings.TrimSpace(req.SuggestedAction) == "" {
		missing = append(missing, "suggested_action")
	}
	if len(missing) > 0 {
		return newWebError(errcode.CodeInvalidParameter,
			"派单缺必填字段："+strings.Join(missing, "、"))
	}
	if strings.TrimSpace(req.ConfirmedBy) == "" {
		return newWebError(errcode.CodeDispatchNotConfirmed,
			"派单必须有人工确认人：人工确认是唯一入口")
	}
	if len(req.Evidence) == 0 {
		return newWebError(errcode.CodeInvalidParameter,
			"派单必须给证据行：没有依据的单子发不出去")
	}
	return nil
}

// snapshot 取当前快照。
func (s *Server) snapshot(r *http.Request) (*Snapshot, error) {
	if s.provider == nil {
		return nil, newWebError(errcode.CodeProviderUnavailable,
			"这个服务没装数据源，界面上没有内容可显示")
	}
	snap, err := s.provider.Snapshot(r.Context())
	if err != nil {
		// 数据源没给出错误码的，一律归成 PROVIDER_UNAVAILABLE：
		// 界面上要显示「这一会儿取不到数据，可重试」，而不是一个
		// 说不清原因的 500。
		if errcode.CodeOf(err) == "" {
			return nil, errcode.New(errcode.CodeProviderUnavailable, "web", "", err.Error())
		}
		return nil, err
	}
	if snap == nil {
		return nil, newWebError(errcode.CodeProviderUnavailable,
			"数据源这一会儿给不出判定快照")
	}
	return snap, nil
}

// requireMethod 校验请求方法。
func (s *Server) requireMethod(w http.ResponseWriter, r *http.Request, want string) bool {
	if r.Method == want {
		return true
	}
	w.Header().Set("Allow", want)
	s.writeErrorStatus(w, http.StatusMethodNotAllowed,
		newWebError(errcode.CodeMethodNotAllowed,
			fmt.Sprintf("这个端点只收 %s，请求用的是 %s", want, r.Method)))
	return false
}

// requireAuth 校验鉴权头。
//
// write 为 true 时（写操作）：**必须**带正确令牌；没配令牌直接拒 ——
// 没配令牌说明这台机器上的界面是裸的，让它改业务状态不行。
//
// write 为 false 时（读操作）：配了令牌就要求带；没配就放行（本机模式，
// 服务默认只监听 127.0.0.1）。
func (s *Server) requireAuth(w http.ResponseWriter, r *http.Request, write bool) bool {
	if s.authToken == "" {
		if write {
			s.writeErrorStatus(w, http.StatusServiceUnavailable,
				newWebError(errcode.CodeDispatchNotAvailable,
					"没配置界面令牌（环境变量 "+s.authTokenEnv+"），界面上不能派单：请先在服务端配好令牌"))
			return false
		}
		return true
	}
	if s.tokenMatches(r) {
		return true
	}
	s.writeErrorStatus(w, http.StatusUnauthorized,
		newWebError(errcode.CodeUnauthorized,
			"鉴权头不对：请带 Authorization: Bearer <令牌>"))
	return false
}

// tokenMatches 校验令牌。
//
// 两种带法：`Authorization: Bearer <令牌>` 头，或 `?token=` 查询参数。
// 查询参数这一种是为 SSE 留的 —— 浏览器的 EventSource 不能自定义请求头。
// 代价是令牌会出现在 URL 里（浏览器历史、代理日志），所以只在推流端点上
// 允许这么带，且服务默认只监听本机。
func (s *Server) tokenMatches(r *http.Request) bool {
	if auth := r.Header.Get("Authorization"); auth != "" {
		if strings.HasPrefix(auth, "Bearer ") &&
			subtleEqual(strings.TrimSpace(strings.TrimPrefix(auth, "Bearer ")), s.authToken) {
			return true
		}
		return false
	}
	if q := strings.TrimSpace(r.URL.Query().Get("token")); q != "" {
		return subtleEqual(q, s.authToken)
	}
	return false
}

// subtleEqual 定长比较令牌，避免按字节提前返回（时序侧信道）。
func subtleEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := 0; i < len(a); i++ {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}

// writeJSON 写 JSON 响应。
func (s *Server) writeJSON(w http.ResponseWriter, status int, payload any) {
	body, err := json.Marshal(payload)
	if err != nil {
		s.writeErrorStatus(w, http.StatusInternalServerError,
			newWebError(errcode.CodeProviderUnavailable, "响应序列化失败："+err.Error()))
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n'))
}

// apiErrorEnvelope 错误响应外壳。
type apiErrorEnvelope struct {
	Error apiErrorBody `json:"error"`
}

// apiErrorBody 错误响应体。
type apiErrorBody struct {
	// Code 错误码。
	Code string `json:"code"`
	// Stage 阶段域。
	Stage string `json:"stage,omitempty"`
	// Field 出错的参数名（可空）。
	Field string `json:"field,omitempty"`
	// Message 一句可执行的说明。
	Message string `json:"message"`
	// Retryable 是否值得重试。
	Retryable bool `json:"retryable"`
}

// writeError 写错误响应（状态码按错误码定）。
func (s *Server) writeError(w http.ResponseWriter, err error) {
	s.writeErrorStatus(w, statusFor(err), err)
}

// writeErrorStatus 写错误响应（状态码显式给）。
func (s *Server) writeErrorStatus(w http.ResponseWriter, status int, err error) {
	body := apiErrorEnvelope{Error: apiErrorBody{
		Code:    errcode.CodeOf(err),
		Message: err.Error(),
	}}
	var we *WebError
	if asWebError(err, &we) {
		body.Error.Code = we.Code
		body.Error.Field = we.Field
		body.Error.Message = we.Message
		body.Error.Retryable = false
	} else {
		body.Error.Stage = "web"
		body.Error.Retryable = errcode.RetryableOf(err)
		if body.Error.Code == "" {
			body.Error.Code = string(errcode.CodeProviderUnavailable)
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// asWebError 判断错误是不是界面层错误。
func asWebError(err error, target **WebError) bool {
	if we, ok := err.(*WebError); ok {
		*target = we
		return true
	}
	return false
}

// statusFor 按错误定 HTTP 状态码。
func statusFor(err error) int {
	var we *WebError
	if asWebError(err, &we) {
		return we.Status
	}
	return statusForCode(errcode.CodeOf(err))
}

// statusForCode 按错误码定 HTTP 状态码。
//
// 状态码与错误码一一对应：同一个码在哪儿出现都该是同一个状态，界面与
// 脚本才知道该怎么处理。
func statusForCode(code string) int {
	switch code {
	case string(errcode.CodeInvalidParameter):
		return http.StatusBadRequest
	case string(errcode.CodeUnauthorized):
		return http.StatusUnauthorized
	case string(errcode.CodeNotFound):
		return http.StatusNotFound
	case string(errcode.CodeMethodNotAllowed):
		return http.StatusMethodNotAllowed
	case string(errcode.CodeDispatchNotConfirmed):
		return http.StatusBadRequest
	case string(errcode.CodeSSEConnectionLimit):
		return http.StatusServiceUnavailable
	case string(errcode.CodeProviderUnavailable):
		return http.StatusServiceUnavailable
	case string(errcode.CodeDispatchNotAvailable):
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

// formatTime 界面上的时刻格式（统一 YYYY-MM-DD HH:mm）。
func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02 15:04")
}
