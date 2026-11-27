package web

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"device-utilization-review/internal/audit"
)

// 命中项处置、待绑定区与歧义队列的测试。
//
// 这组测试守的是「人做过的动作」那条线：
//
//  1. **驳回必填原因与驳回人**：缺一就不驳回（400 + INVALID_PARAMETER）。
//  2. **四处人工处置都写审计链**：驳回 / 确认绑定 / 裁决歧义各留一条，
//     留痕里有处置人、理由、证据行。
//  3. **没装审计链就不做**：没有留痕的处置等于没处置。
//  4. **处置完状态要回显**：驳回过的行显示「已驳回 + 原因」，不是
//     「待确认」—— 否则人刷新一下就会再点一次。
//  5. **写接口的鉴权纪律**：配了令牌就必须带令牌，没配令牌写接口 fail-closed。

// testToken 测试用的界面令牌（真值只从环境变量读，这条链路在测试里注入）。
const testToken = "test-token"

// newAuditedProvider 造一个带审计链的数据源（链只在内存里，不落盘）。
func newAuditedProvider(t *testing.T) (*LiveProvider, *audit.Chain) {
	t.Helper()
	// 链落临时文件：头指针是链外的锚点，落盘才有（内存链没有锚点，
	// 校验会报 head_missing —— 那不是篡改，是压根没落盘）。
	chain := audit.NewChain(filepath.Join(t.TempDir(), "chain.jsonl"))
	p := NewLiveProvider(LiveOptions{
		Samples:         samplesDir(t),
		DeptNamesFile:   samplesDir(t) + "/dept_names.csv",
		RosterFile:      "vendor_roster.csv",
		WindowDays:      30,
		Threshold:       0.3,
		MinCoverage:     25,
		ObservationDays: 60,
	})
	p.SetAudit(chain)
	return p, chain
}

// newActionServer 造一个配了令牌的服务：写接口在没配令牌时 fail-closed，
// 所以测试写路径必须带令牌 —— 这正是生产上的纪律。
func newActionServer(t *testing.T, p Provider) *Server {
	t.Helper()
	return newTestServerWith(t, p, WithAuthToken(testToken))
}

// authHeaders 带鉴权头的请求头。
func authHeaders() map[string]string {
	return map[string]string{"Authorization": "Bearer " + testToken}
}

// TestPendingEndpointListsEntries 待绑定区列出条目与候选。
func TestPendingEndpointListsEntries(t *testing.T) {
	p, _ := newAuditedProvider(t)
	srv := newActionServer(t, p)
	rec := doRequest(srv, http.MethodGet, "/api/v1/pending", "", authHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("待绑定区状态码 = %d, 期望 200（正文 %s）", rec.Code, rec.Body.String())
	}
	var env pendingEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("待绑定区响应不是合法 JSON: %v", err)
	}
	if env.Total == 0 {
		t.Fatal("待绑定区一个条目都没有：样例里 VN-7777 应当进待绑定区")
	}
	found := false
	for _, it := range env.Items {
		if it.VendorCode == "VN-7777" {
			found = true
			if it.RowCount <= 0 {
				t.Errorf("VN-7777 的流水行数 = %d, 期望 > 0", it.RowCount)
			}
			if len(it.RowRefs) == 0 {
				t.Error("VN-7777 没有行引用：界面上点不回原始流水")
			}
			if len(it.Candidates) == 0 {
				t.Error("VN-7777 没有候选：一键确认要有可选项")
			}
			for _, c := range it.Candidates {
				if c.AssetNo == "" {
					t.Error("候选缺资产编号")
				}
				if c.Reason == "" {
					t.Error("候选缺人话理由：界面上要看得懂「为什么是这台」")
				}
			}
		}
	}
	if !found {
		t.Errorf("待绑定区里没有 VN-7777（实际条目：%d 条）", env.Total)
	}
}

// TestAmbiguityEndpointListsCandidates 歧义队列列出候选与理由。
func TestAmbiguityEndpointListsCandidates(t *testing.T) {
	p, _ := newAuditedProvider(t)
	srv := newActionServer(t, p)
	rec := doRequest(srv, http.MethodGet, "/api/v1/ambiguity", "", authHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("歧义队列状态码 = %d, 期望 200（正文 %s）", rec.Code, rec.Body.String())
	}
	var env ambiguityEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("歧义队列响应不是合法 JSON: %v", err)
	}
	if env.Total == 0 {
		t.Fatal("歧义队列一个条目都没有：样例里 VN-9100 应当进歧义队列")
	}
	found := false
	for _, it := range env.Items {
		if it.VendorCode != "VN-9100" {
			continue
		}
		found = true
		if len(it.Candidates) < 2 {
			t.Errorf("VN-9100 的候选数 = %d, 期望 ≥2（歧义就是命中多台）", len(it.Candidates))
		}
		if it.Adjudicated {
			t.Error("VN-9100 还没裁决，处置状态却已是已裁决")
		}
	}
	if !found {
		t.Errorf("歧义队列里没有 VN-9100（实际条目：%d 条）", env.Total)
	}
}

// TestDismissRequiresReasonAndBy 驳回必填原因与驳回人。
func TestDismissRequiresReasonAndBy(t *testing.T) {
	srv := newActionServer(t, &fakeProvider{snap: testSnapshot()})
	cases := []struct {
		name string
		body string
		want string
	}{
		{"缺原因", `{"device_code":"MD-0032","by":"设备科 李工"}`, "reason"},
		{"缺驳回人", `{"device_code":"MD-0032","reason":"设备调拨中"}`, "by"},
		{"缺设备编号", `{"reason":"设备调拨中","by":"设备科 李工"}`, "device_code"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doRequest(srv, http.MethodPost, "/api/v1/hits/dismiss", tc.body, authHeaders())
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("状态码 = %d, 期望 400（正文 %s）", rec.Code, rec.Body.String())
			}
			env := decodeError(t, rec)
			if env.Error.Code != "INVALID_PARAMETER" {
				t.Errorf("错误码 = %q, 期望 INVALID_PARAMETER", env.Error.Code)
			}
			if !strings.Contains(env.Error.Message, tc.want) {
				t.Errorf("错误信息 %q 里没有点名缺哪个字段（%s）", env.Error.Message, tc.want)
			}
		})
	}
}

// TestDismissWritesAuditAndEchoesState 驳回落审计链，状态回显为已驳回。
func TestDismissWritesAuditAndEchoesState(t *testing.T) {
	p, chain := newAuditedProvider(t)
	srv := newActionServer(t, p)

	// 先取一条闲置嫌疑（界面上点的那一条）。
	rec := doRequest(srv, http.MethodGet, "/api/v1/hits?verdict=idle", "", authHeaders())
	var list struct {
		Items []HitRow `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("命中项响应不是合法 JSON: %v", err)
	}
	if len(list.Items) == 0 {
		t.Fatal("这一期没有闲置嫌疑：驳回无从谈起")
	}
	target := list.Items[0]

	body := `{"device_code":"` + target.DeviceCode + `","asset_no":"` + target.AssetNo +
		`","rule_id":"` + target.RuleID + `","rule_set_version":"` + target.RuleSetVersion +
		`","window_start":"` + target.WindowStart + `","window_end":"` + target.WindowEnd +
		`","reason":"设备调拨到放射科，本期不算闲置","by":"设备科 李工"}`
	rec = doRequest(srv, http.MethodPost, "/api/v1/hits/dismiss", body, authHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("驳回状态码 = %d, 期望 200（正文 %s）", rec.Code, rec.Body.String())
	}
	var res DismissResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("驳回响应不是合法 JSON: %v", err)
	}
	if res.DispatchState != DispatchStateDismissed {
		t.Errorf("驳回后的处置状态 = %q, 期望 dismissed", res.DispatchState)
	}
	if res.Reason == "" || res.By == "" {
		t.Errorf("驳回结果缺原因或驳回人: %+v", res)
	}

	// 审计链里必须有这一条：事件、驳回人、原因、证据行都在。
	entries := chain.Entries()
	found := false
	for _, e := range entries {
		if e.Event != audit.EventDismissed {
			continue
		}
		found = true
		if e.ConfirmedBy != "设备科 李工" {
			t.Errorf("审计条目里的驳回人 = %q, 期望 设备科 李工", e.ConfirmedBy)
		}
		if !strings.Contains(e.Note, "调拨") {
			t.Errorf("审计条目里的驳回原因 = %q, 期望含「调拨」", e.Note)
		}
		if e.StateTransition != audit.TransitionHitPendingToDismissed {
			t.Errorf("状态迁移 = %q, 期望 %s", e.StateTransition, audit.TransitionHitPendingToDismissed)
		}
		if e.DeviceCode != target.DeviceCode {
			t.Errorf("审计条目里的设备 = %q, 期望 %q", e.DeviceCode, target.DeviceCode)
		}
	}
	if !found {
		t.Fatalf("审计链里没有驳回留痕（共 %d 条）", len(entries))
	}

	// 状态回显：再取一次命中项，那一条应当是「已驳回」并带原因。
	rec = doRequest(srv, http.MethodGet, "/api/v1/hits", "", authHeaders())
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("命中项响应不是合法 JSON: %v", err)
	}
	echoed := false
	for _, h := range list.Items {
		if h.DeviceCode != target.DeviceCode {
			continue
		}
		echoed = true
		if h.DispatchState != DispatchStateDismissed {
			t.Errorf("驳回后界面读到的处置状态 = %q, 期望 dismissed", h.DispatchState)
		}
		if h.DismissReason == "" {
			t.Error("驳回后界面读到的处置状态没有回显原因")
		}
	}
	if !echoed {
		t.Fatal("驳回后命中项列表里找不到那台设备了")
	}
}

// TestDismissTwiceKeepsOneAuditEntry 重复驳回只留一条留痕（幂等）。
func TestDismissTwiceKeepsOneAuditEntry(t *testing.T) {
	p, chain := newAuditedProvider(t)
	srv := newActionServer(t, p)

	rec := doRequest(srv, http.MethodGet, "/api/v1/hits?verdict=idle", "", authHeaders())
	var list struct {
		Items []HitRow `json:"items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list.Items) == 0 {
		t.Fatal("这一期没有闲置嫌疑")
	}
	target := list.Items[0]
	body := `{"device_code":"` + target.DeviceCode + `","asset_no":"` + target.AssetNo +
		`","reason":"设备调拨中","by":"设备科 李工"}`
	for i := 0; i < 2; i++ {
		rec = doRequest(srv, http.MethodPost, "/api/v1/hits/dismiss", body, authHeaders())
		if rec.Code != http.StatusOK {
			t.Fatalf("第 %d 次驳回状态码 = %d, 期望 200（正文 %s）", i+1, rec.Code, rec.Body.String())
		}
	}
	count := 0
	for _, e := range chain.Entries() {
		if e.Event == audit.EventDismissed {
			count++
		}
	}
	if count != 1 {
		t.Errorf("驳回留痕条数 = %d, 期望 1（重复驳回不该堆留痕）", count)
	}
}

// TestDismissRejectsNonIdleVerdict 只有闲置嫌疑能驳回。
func TestDismissRejectsNonIdleVerdict(t *testing.T) {
	p, _ := newAuditedProvider(t)
	srv := newActionServer(t, p)
	body := `{"device_code":"VN-8821","asset_no":"ZC-2023-0417","reason":"随便","by":"设备科 李工"}`
	rec := doRequest(srv, http.MethodPost, "/api/v1/hits/dismiss", body, authHeaders())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("状态码 = %d, 期望 400（正文 %s）", rec.Code, rec.Body.String())
	}
	env := decodeError(t, rec)
	if !strings.Contains(env.Error.Message, "闲置嫌疑") {
		t.Errorf("错误信息 %q 里没说明只有闲置嫌疑能驳回", env.Error.Message)
	}
}

// TestConfirmBindingWritesAuditAndRemovesEntry 确认绑定落审计链并把条目移出待绑定区。
func TestConfirmBindingWritesAuditAndRemovesEntry(t *testing.T) {
	p, chain := newAuditedProvider(t)
	srv := newActionServer(t, p)

	rec := doRequest(srv, http.MethodGet, "/api/v1/pending", "", authHeaders())
	var env pendingEnvelope
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	var target PendingRow
	for _, it := range env.Items {
		if it.VendorCode == "VN-7777" {
			target = it
		}
	}
	if target.VendorCode == "" {
		t.Fatal("待绑定区里没有 VN-7777")
	}
	if len(target.Candidates) == 0 {
		t.Fatal("VN-7777 没有候选，无法测试确认绑定")
	}
	asset := target.Candidates[0].AssetNo

	body := `{"vendor_code":"VN-7777","asset_no":"` + asset +
		`","by":"设备科 李工","note":"核对铭牌与台账一致"}`
	rec = doRequest(srv, http.MethodPost, "/api/v1/pending/confirm", body, authHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("确认绑定状态码 = %d, 期望 200（正文 %s）", rec.Code, rec.Body.String())
	}
	var res BindingResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("确认绑定响应不是合法 JSON: %v", err)
	}
	if res.AssetNo != asset {
		t.Errorf("确认绑定的资产编号 = %q, 期望 %q", res.AssetNo, asset)
	}
	if res.BindingSource != "manual_confirm" {
		t.Errorf("绑定来源 = %q, 期望 manual_confirm", res.BindingSource)
	}

	found := false
	for _, e := range chain.Entries() {
		if e.Event == audit.EventBindingConfirmed {
			found = true
			if e.ConfirmedBy != "设备科 李工" {
				t.Errorf("留痕里的确认人 = %q, 期望 设备科 李工", e.ConfirmedBy)
			}
			if e.EntityBindingSource != "manual_confirm" {
				t.Errorf("留痕里的绑定来源 = %q, 期望 manual_confirm", e.EntityBindingSource)
			}
			if !strings.Contains(e.Note, "铭牌") {
				t.Errorf("留痕里的确认依据 = %q, 期望含「铭牌」", e.Note)
			}
		}
	}
	if !found {
		t.Fatalf("审计链里没有确认绑定的留痕（共 %d 条）", len(chain.Entries()))
	}

	// 确认之后，待绑定区里不该再有这个编号（人已经拍过板了）。
	rec = doRequest(srv, http.MethodGet, "/api/v1/pending", "", authHeaders())
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	for _, it := range env.Items {
		if it.VendorCode == "VN-7777" {
			t.Error("确认绑定之后 VN-7777 还在待绑定区里：拍过板的事不该再等人拍一次")
		}
	}
}

// TestConfirmBindingRejectsUnknownVendorCode 确认绑定只能确认待绑定区里的编号。
func TestConfirmBindingRejectsUnknownVendorCode(t *testing.T) {
	p, _ := newAuditedProvider(t)
	srv := newActionServer(t, p)
	body := `{"vendor_code":"VN-0000","asset_no":"ZC-2022-0308","by":"设备科 李工"}`
	rec := doRequest(srv, http.MethodPost, "/api/v1/pending/confirm", body, authHeaders())
	if rec.Code != http.StatusNotFound {
		t.Fatalf("状态码 = %d, 期望 404（正文 %s）", rec.Code, rec.Body.String())
	}
	env := decodeError(t, rec)
	if env.Error.Code != "NOT_FOUND" {
		t.Errorf("错误码 = %q, 期望 NOT_FOUND", env.Error.Code)
	}
}

// TestAdjudicateWritesAuditAndClearsQueue 裁决歧义落审计链并把条目移出歧义队列。
func TestAdjudicateWritesAuditAndClearsQueue(t *testing.T) {
	p, chain := newAuditedProvider(t)
	srv := newActionServer(t, p)

	rec := doRequest(srv, http.MethodGet, "/api/v1/ambiguity", "", authHeaders())
	var env ambiguityEnvelope
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	var target AmbiguityRow
	for _, it := range env.Items {
		if it.VendorCode == "VN-9100" {
			target = it
		}
	}
	if target.VendorCode == "" {
		t.Fatal("歧义队列里没有 VN-9100")
	}
	// 选一台在册的候选（报废那台会被绑定器拒掉）。
	asset := ""
	for _, c := range target.Candidates {
		if c.AssetNo == "ZC-2021-0188" {
			asset = c.AssetNo
		}
	}
	if asset == "" {
		t.Fatalf("候选里没有 ZC-2021-0188（实际候选：%d 台）", len(target.Candidates))
	}

	body := `{"vendor_code":"VN-9100","asset_no":"` + asset +
		`","by":"设备科 李工","note":"核对科室与注册证，确认是 CT"}`
	rec = doRequest(srv, http.MethodPost, "/api/v1/ambiguity/adjudicate", body, authHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("裁决状态码 = %d, 期望 200（正文 %s）", rec.Code, rec.Body.String())
	}
	var res AdjudicationResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("裁决响应不是合法 JSON: %v", err)
	}
	if res.AssetNo != asset {
		t.Errorf("裁决到的资产编号 = %q, 期望 %q", res.AssetNo, asset)
	}
	if res.MergedRows <= 0 {
		t.Errorf("本次并入的行数 = %d, 期望 > 0", res.MergedRows)
	}

	found := false
	for _, e := range chain.Entries() {
		if e.Event == audit.EventAmbiguityAdjudicated {
			found = true
			if e.AssetNo != asset {
				t.Errorf("留痕里的资产编号 = %q, 期望 %q", e.AssetNo, asset)
			}
			if e.ConfirmedBy != "设备科 李工" {
				t.Errorf("留痕里的裁决人 = %q, 期望 设备科 李工", e.ConfirmedBy)
			}
			if !strings.Contains(e.Note, "CT") {
				t.Errorf("留痕里的裁决依据 = %q, 期望含「CT」", e.Note)
			}
		}
	}
	if !found {
		t.Fatalf("审计链里没有裁决的留痕（共 %d 条）", len(chain.Entries()))
	}

	// 裁决之后，歧义队列里不该再有这个编号。
	rec = doRequest(srv, http.MethodGet, "/api/v1/ambiguity", "", authHeaders())
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	for _, it := range env.Items {
		if it.VendorCode == "VN-9100" && !it.Adjudicated {
			t.Error("裁决之后 VN-9100 仍在待裁决状态")
		}
	}
}

// TestActionsRequireAuditChain 没装审计链就不做人工处置。
func TestActionsRequireAuditChain(t *testing.T) {
	p := newLiveProvider(t) // 没装审计链
	srv := newActionServer(t, p)
	cases := []struct {
		path string
		body string
	}{
		{"/api/v1/hits/dismiss", `{"device_code":"VN-8821","reason":"随便","by":"李工"}`},
		{"/api/v1/pending/confirm", `{"vendor_code":"VN-7777","asset_no":"ZC-2022-0308","by":"李工"}`},
		{"/api/v1/ambiguity/adjudicate", `{"vendor_code":"VN-9100","asset_no":"ZC-2021-0188","by":"李工"}`},
	}
	for _, tc := range cases {
		rec := doRequest(srv, http.MethodPost, tc.path, tc.body, nil)
		if rec.Code == http.StatusOK {
			t.Errorf("%s 在没装审计链时竟然成功了：没有留痕的处置等于没处置", tc.path)
		}
	}
}

// TestWriteEndpointsRequireToken 配了令牌时写接口必须带令牌。
func TestWriteEndpointsRequireToken(t *testing.T) {
	srv := newTestServerWith(t, &fakeProvider{snap: testSnapshot()},
		WithAuthToken("secret-token"))
	cases := []struct {
		path string
		body string
	}{
		{"/api/v1/hits/dismiss", `{"device_code":"MD-0032","reason":"设备调拨中","by":"李工"}`},
		{"/api/v1/pending/confirm", `{"vendor_code":"VN-7777","asset_no":"ZC-2022-0308","by":"李工"}`},
		{"/api/v1/ambiguity/adjudicate", `{"vendor_code":"VN-9100","asset_no":"ZC-2021-0188","by":"李工"}`},
	}
	for _, tc := range cases {
		rec := doRequest(srv, http.MethodPost, tc.path, tc.body, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s 缺鉴权头的状态码 = %d, 期望 401（正文 %s）", tc.path, rec.Code, rec.Body.String())
		}
		rec = doRequest(srv, http.MethodPost, tc.path, tc.body,
			map[string]string{"Authorization": "Bearer secret-token"})
		if rec.Code != http.StatusOK {
			t.Errorf("%s 带对令牌的状态码 = %d, 期望 200（正文 %s）", tc.path, rec.Code, rec.Body.String())
		}
	}
}

// TestWriteEndpointsRejectWrongMethod 写端点只收 POST。
func TestWriteEndpointsRejectWrongMethod(t *testing.T) {
	srv := newActionServer(t, &fakeProvider{snap: testSnapshot()})
	for _, path := range []string{
		"/api/v1/hits/dismiss", "/api/v1/pending/confirm", "/api/v1/ambiguity/adjudicate",
	} {
		rec := doRequest(srv, http.MethodGet, path, "", nil)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET %s 的状态码 = %d, 期望 405", path, rec.Code)
		}
	}
}

// TestPendingAndAmbiguityEndpointsRejectWriteMethod 读端点不收 POST。
func TestPendingAndAmbiguityEndpointsRejectWriteMethod(t *testing.T) {
	srv := newActionServer(t, &fakeProvider{snap: testSnapshot()})
	for _, path := range []string{"/api/v1/pending", "/api/v1/ambiguity"} {
		rec := doRequest(srv, http.MethodPost, path, "{}", nil)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s 的状态码 = %d, 期望 405", path, rec.Code)
		}
	}
}

// TestConfirmRequestStillRejectsMissingEvidence 派单的既有纪律不能被放松。
func TestConfirmRequestStillRejectsMissingEvidence(t *testing.T) {
	p := &fakeProvider{snap: testSnapshot()}
	srv := newActionServer(t, p)
	body := `{"device_code":"MD-0032","asset_no":"ZC-2022-0308","rule_id":"R5-idle",` +
		`"rule_set_version":"2026-01-15","window_start":"2026-06-01","window_end":"2026-06-30",` +
		`"suggested_action":"核查使用情况","confirmed_by":"设备科 李工"}`
	rec := doRequest(srv, http.MethodPost, "/api/v1/hits/confirm", body, authHeaders())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("缺证据行的派单状态码 = %d, 期望 400（正文 %s）", rec.Code, rec.Body.String())
	}
	env := decodeError(t, rec)
	if !strings.Contains(env.Error.Message, "证据") {
		t.Errorf("错误信息 %q 里没有点名缺证据行", env.Error.Message)
	}
}

// TestAuditChainVerifyAfterActions 人工处置之后审计链仍然自洽。
func TestAuditChainVerifyAfterActions(t *testing.T) {
	p, chain := newAuditedProvider(t)
	srv := newActionServer(t, p)

	rec := doRequest(srv, http.MethodGet, "/api/v1/hits?verdict=idle", "", authHeaders())
	var list struct {
		Items []HitRow `json:"items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list.Items) == 0 {
		t.Fatal("这一期没有闲置嫌疑")
	}
	target := list.Items[0]
	body := `{"device_code":"` + target.DeviceCode + `","reason":"设备调拨中","by":"设备科 李工"}`
	rec = doRequest(srv, http.MethodPost, "/api/v1/hits/dismiss", body, authHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("驳回失败: %s", rec.Body.String())
	}
	res := chain.Verify()
	if !res.OK {
		t.Errorf("审计链校验没过: %+v", res)
	}
}

// TestSnapshotCarriesPendingAndAmbiguity 快照里带着待绑定区与歧义队列。
func TestSnapshotCarriesPendingAndAmbiguity(t *testing.T) {
	p, _ := newAuditedProvider(t)
	snap, err := p.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("装配快照失败: %v", err)
	}
	if len(snap.Pending) == 0 {
		t.Error("快照里没有待绑定区条目")
	}
	if len(snap.Ambiguity) == 0 {
		t.Error("快照里没有歧义队列条目")
	}
}
