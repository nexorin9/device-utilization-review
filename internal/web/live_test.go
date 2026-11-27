package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"device-utilization-review/internal/dispatch"
)

// 真实数据链路测试：常驻服务读厂商投递目录与资产台账，跑判定主路径，
// 把结论摆到接口上。
//
// 这组测试守的是「界面上那个数是不是真的」：数字必须与命令行那条路
// （report 子命令）算出来的一致 —— 两边用的��是同一批算子，数字不一样
// 就说明有一处算错了。

// samplesDir 样例目录（相对 internal/web）。
func samplesDir(t *testing.T) string {
	t.Helper()
	return filepath.Join("..", "..", "tests", "samples")
}

// newLiveProvider 造一个指向样例目录的实时数据源。
func newLiveProvider(t *testing.T) *LiveProvider {
	t.Helper()
	return NewLiveProvider(LiveOptions{
		Samples:         samplesDir(t),
		DeptNamesFile:   filepath.Join(samplesDir(t), "dept_names.csv"),
		WindowDays:      30,
		Threshold:       0.3,
		MinCoverage:     25,
		ObservationDays: 60,
	})
}

func TestLiveProviderBuildsSnapshotFromRealSamples(t *testing.T) {
	p := newLiveProvider(t)
	snap, err := p.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("装配快照失败: %v", err)
	}

	// 设备目录：台账在册 10 台，报废 1 台不进判定口径 → 分母 9 台。
	if snap.Stats.Devices != 9 {
		t.Errorf("在册设备数 = %d, 期望 9（台账 10 台 − 报废 1 台）", snap.Stats.Devices)
	}
	if snap.Stats.BoundDevices != 8 {
		t.Errorf("绑上流水的设备数 = %d, 期望 8", snap.Stats.BoundDevices)
	}
	if len(snap.Devices) != 10 {
		t.Errorf("设备目录行数 = %d, 期望 10（台账上每一台都要在，包括没绑上流水的那台）", len(snap.Devices))
	}

	// 判定结论：与 report 子命令同一批算子，条数必须一致。
	// 当前基线：8 条 = 闲置嫌疑 3 + 未闲置 3 + 数据不全 2。
	if snap.Stats.Hits != 3 {
		t.Errorf("闲置嫌疑条数 = %d, 期望 3", snap.Stats.Hits)
	}
	if snap.Stats.InsufficientData != 2 {
		t.Errorf("数据不全条数 = %d, 期望 2", snap.Stats.InsufficientData)
	}
	if len(snap.Hits) != 8 {
		t.Errorf("判定总条数 = %d, 期望 8（3 闲置嫌疑 + 3 未闲置 + 2 数据不全）", len(snap.Hits))
	}

	// 绑定率与拒收率：行口径与设备口径分开记。
	if snap.Stats.RowDenominator != 477 {
		t.Errorf("行口径分母 = %d, 期望 477（厂商流水总行数）", snap.Stats.RowDenominator)
	}
	if snap.Stats.RejectRate <= 0 {
		t.Errorf("拒收率 = %v, 期望大于 0（样例里有 2 行绑不上）", snap.Stats.RejectRate)
	}

	// 每台设备都要有名字与科室；科室名从科室字典来，不是编码。
	found := false
	for _, d := range snap.Devices {
		if d.DeptCode == "1002" && d.DeptName == "超声科" {
			found = true
		}
		if d.AssetNo == "" || d.Name == "" {
			t.Errorf("设备行缺资产编号或名称: %+v", d)
		}
	}
	if !found {
		t.Error("设备目录里没有「超声科」这一行 —— 科室名称字典没接上")
	}
}

func TestLiveProviderEvidencePointsBackToOriginalRows(t *testing.T) {
	p := newLiveProvider(t)
	snap, err := p.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("装配快照失败: %v", err)
	}
	if len(snap.Hits) == 0 {
		t.Fatal("这批样例一条判定都没有 —— 判定主路径坏了")
	}
	hit := snap.Hits[0]
	lines, ok := snap.Evidence[hit.DeviceCode]
	if !ok {
		t.Fatalf("命中项 %s 没有证据行", hit.DeviceCode)
	}
	if len(lines) == 0 {
		t.Fatal("证据行为空")
	}
	for _, l := range lines {
		if l.RawLine == "" {
			t.Errorf("证据行 %s 没有原始行文本", l.Ref)
		}
		if !strings.Contains(l.Ref, ":") {
			t.Errorf("证据锚点 %q 不是「文件名:行号」", l.Ref)
		}
	}
	// 界面给的证据行引用必须与证据行对得上。
	if len(hit.EvidenceRowRefs) != len(lines) {
		t.Errorf("结论里的证据行引用 %d 条，证据行 %d 条，对不上",
			len(hit.EvidenceRowRefs), len(lines))
	}
}

func TestLiveProviderRefreshPublishesEvents(t *testing.T) {
	hub := NewHub(HubOptions{Buffer: 16})
	sub, err := hub.Subscribe()
	if err != nil {
		t.Fatalf("订阅失败: %v", err)
	}
	defer sub.Close()

	p := NewLiveProvider(LiveOptions{
		Samples:    samplesDir(t),
		Hub:        hub,
		WindowDays: 30, Threshold: 0.3, MinCoverage: 25, ObservationDays: 60,
	})
	newHits, facts, err := p.Refresh(context.Background())
	if err != nil {
		t.Fatalf("刷新失败: %v", err)
	}
	if facts != 471 {
		t.Errorf("本次判定用到的事实行 = %d, 期望 471（与 report 基线一致）", facts)
	}
	if newHits == 0 {
		t.Error("首次刷新没有新增命中项 —— 命中事件推不出去")
	}

	// 推了两类事件：事实到达 + 命中产生。
	got := map[string]bool{}
	for i := 0; i < 2; i++ {
		select {
		case ev := <-sub.Events():
			got[ev.Type] = true
		case <-context.Background().Done():
		}
	}
	if !got[EventFactArrived] {
		t.Error("没收到「事实到达」事件")
	}
	if !got[EventHitCreated] {
		t.Error("没收到「命中产生」事件")
	}
}

func TestLiveProviderReportsMissingInputAsError(t *testing.T) {
	p := NewLiveProvider(LiveOptions{Samples: filepath.Join(t.TempDir(), "空目录")})
	if _, err := p.Snapshot(context.Background()); err == nil {
		t.Fatal("目录不存在时装配却成功了 —— 界面会显示一份空的设备目录冒充「这期没设备」")
	}
}

func TestLiveProviderConfirmGoesThroughDispatchLayer(t *testing.T) {
	p := newLiveProvider(t)
	snap, err := p.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("装配快照失败: %v", err)
	}
	var idle *HitRow
	for i := range snap.Hits {
		if snap.Hits[i].Verdict == "idle" {
			idle = &snap.Hits[i]
			break
		}
	}
	if idle == nil {
		t.Fatal("这批样例没有闲置嫌疑项，派单路径没法验")
	}

	// 派单通道：记录请求、回一个固定工单号。
	sender := &recordingSender{}
	p.SetSender(sender)

	res, err := p.Confirm(context.Background(), ConfirmRequest{
		DeviceCode:      idle.DeviceCode,
		AssetNo:         idle.AssetNo,
		RuleID:          idle.RuleID,
		RuleSetVersion:  idle.RuleSetVersion,
		WindowStart:     idle.WindowStart,
		WindowEnd:       idle.WindowEnd,
		Threshold:       idle.Threshold,
		Evidence:        idle.EvidenceRowRefs,
		SuggestedAction: "核实近期使用情况",
		ConfirmedBy:     "设备科 李工",
	})
	if err != nil {
		t.Fatalf("派单失败: %v", err)
	}
	if res.TicketNo != "TK-TEST-0001" {
		t.Errorf("工单号 = %q, 期望 TK-TEST-0001", res.TicketNo)
	}
	if res.DispatchState != DispatchStateDispatched {
		t.Errorf("处置状态 = %q, 期望 %s", res.DispatchState, DispatchStateDispatched)
	}
	if len(sender.reqs) != 1 {
		t.Fatalf("派单请求条数 = %d, 期望 1", len(sender.reqs))
	}
	got := sender.reqs[0]
	if got.ConfirmedBy != "设备科 李工" {
		t.Errorf("确认人 = %q, 期望 设备科 李工", got.ConfirmedBy)
	}
	if len(got.EvidenceRows) == 0 {
		t.Error("派单请求没带证据行")
	}
	if got.DeviceCode != idle.DeviceCode || got.AssetNo != idle.AssetNo {
		t.Errorf("派单请求的设备不对: %+v", got)
	}
}

func TestLiveProviderRejectsConfirmForNonIdleVerdict(t *testing.T) {
	p := newLiveProvider(t)
	snap, err := p.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("装配快照失败: %v", err)
	}
	var other *HitRow
	for i := range snap.Hits {
		if snap.Hits[i].Verdict != "idle" {
			other = &snap.Hits[i]
			break
		}
	}
	if other == nil {
		t.Skip("这批样例没有非闲置结论")
	}
	p.SetSender(&recordingSender{})
	_, err = p.Confirm(context.Background(), ConfirmRequest{
		DeviceCode: other.DeviceCode, AssetNo: other.AssetNo,
		RuleID: other.RuleID, RuleSetVersion: other.RuleSetVersion,
		WindowStart: other.WindowStart, WindowEnd: other.WindowEnd,
		Evidence: other.EvidenceRowRefs, SuggestedAction: "核实", ConfirmedBy: "设备科 李工",
	})
	if err == nil {
		t.Fatal("非闲置结论也派单了 —— 只有闲置嫌疑才能派")
	}
}

func TestServerServesRealDataOverHTTP(t *testing.T) {
	p := newLiveProvider(t)
	srv := newTestServerWith(t, p)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/v1/devices?page_size=200")
	if err != nil {
		t.Fatalf("取设备目录失败: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("设备目录状态码 = %d, 期望 200", resp.StatusCode)
	}
	var env struct {
		Items []DeviceRow `json:"items"`
		Page  pageMeta    `json:"page"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		t.Fatalf("设备目录响应不是合法 JSON: %v", err)
	}
	if len(env.Items) != 10 {
		t.Errorf("设备目录行数 = %d, 期望 10", len(env.Items))
	}
	if env.Page.Total != 10 {
		t.Errorf("分页总数 = %d, 期望 10", env.Page.Total)
	}
}

// recordingSender 记录派单请求的假通道。
type recordingSender struct {
	reqs []dispatch.DispatchRequest
}

// Send 记录请求并回一个固定工单号。
func (s *recordingSender) Send(_ context.Context, req dispatch.DispatchRequest) (TicketResult, error) {
	s.reqs = append(s.reqs, req)
	return TicketResult{
		TicketNo:       "TK-TEST-0001",
		IdempotencyKey: "sha256:test",
	}, nil
}
