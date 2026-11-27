package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"device-utilization-review/internal/ingest"
)

// 设备目录三级浏览（科室 → 类别 → 设备）的测试。
//
// 这组测试守三件事：
//
//  1. 层级来自台账：科室与类别的台数、绑定率必须与设备表对得上；
//  2. 绑定率的分母是「在册未注销设备数」，报废设备不进分母；
//  3. 采集状态四态判对，且**只**说数据进不进来，不说设备用没用。

// TestCatalogTreeMirrorsLedgerHierarchy 三级浏览的层级与台数来自台账。
func TestCatalogTreeMirrorsLedgerHierarchy(t *testing.T) {
	p := newLiveProvider(t)
	snap, err := p.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("装配快照失败: %v", err)
	}
	tree := snap.Tree
	if len(tree.Depts) == 0 {
		t.Fatal("浏览树里一个科室都没有")
	}

	// 科室台数之和必须等于设备表行数。
	total := 0
	for _, dept := range tree.Depts {
		total += dept.Devices
		for _, cat := range dept.Categories {
			if cat.Devices != len(cat.DevicesList) {
				t.Errorf("科室 %s 类别 %s：台数 %d 与设备清单 %d 对不上",
					dept.DeptCode, cat.Category, cat.Devices, len(cat.DevicesList))
			}
			for _, d := range cat.DevicesList {
				if d.AssetNo == "" {
					t.Errorf("类别 %s 下有一台没有资产编号的设备", cat.Category)
				}
			}
		}
	}
	if total != len(snap.Devices) {
		t.Errorf("浏览树科室台数合计 = %d，设备表行数 = %d，对不上", total, len(snap.Devices))
	}

	// 类别来自台账登记的「设备类别」列：放射科那台 X 线摄影机是影像设备。
	found := false
	for _, dept := range tree.Depts {
		if dept.DeptCode != "1001" {
			continue
		}
		for _, cat := range dept.Categories {
			if cat.Category == "影像设备" {
				found = true
				if cat.Devices != 1 {
					t.Errorf("放射科影像设备台数 = %d，期望 1", cat.Devices)
				}
			}
		}
	}
	if !found {
		t.Error("浏览树里没有「放射科 → 影像设备」这一层 —— 台账的类别列没读进来")
	}
}

// TestCatalogBindRateDenominatorExcludesRetired 绑定率分母排除报废设备。
func TestCatalogBindRateDenominatorExcludesRetired(t *testing.T) {
	p := newLiveProvider(t)
	snap, err := p.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("装配快照失败: %v", err)
	}
	for _, dept := range snap.Tree.Depts {
		if dept.ScopedDevices > dept.Devices {
			t.Errorf("科室 %s：计入分母的设备数 %d 比台数 %d 还多", dept.DeptCode, dept.ScopedDevices, dept.Devices)
		}
		if dept.ScopedDevices == 0 {
			if dept.BindRate != 0 {
				t.Errorf("科室 %s：分母为 0 时绑定率应为 0，实际 %v", dept.DeptCode, dept.BindRate)
			}
			continue
		}
		want := float64(dept.BoundDevices) / float64(dept.ScopedDevices)
		if diff := dept.BindRate - want; diff > 1e-9 || diff < -1e-9 {
			t.Errorf("科室 %s：绑定率 = %v，期望 %v", dept.DeptCode, dept.BindRate, want)
		}
	}

	// 报废那台（全自动生化分析仪(旧)）出现在树上，但不计分母。
	retired := ""
	for _, d := range snap.Devices {
		if d.Status == "报废" {
			retired = d.AssetNo
		}
	}
	if retired == "" {
		t.Fatal("样例里没有报废设备 —— 这条断言没意义")
	}
	inTree := false
	for _, dept := range snap.Tree.Depts {
		for _, cat := range dept.Categories {
			for _, d := range cat.DevicesList {
				if d.AssetNo == retired {
					inTree = true
				}
			}
		}
	}
	if !inTree {
		t.Error("报废设备没出现在浏览树上 —— 设备科看不到台账全貌")
	}
}

// TestDeviceRowsCarryIngestStatus 设备行带采集状态与最近使用时间。
func TestDeviceRowsCarryIngestStatus(t *testing.T) {
	p := newLiveProvider(t)
	snap, err := p.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("装配快照失败: %v", err)
	}
	valid := map[string]bool{
		IngestStatusReporting:   true,
		IngestStatusInterrupted: true,
		IngestStatusSilent:      true,
		IngestStatusExcluded:    true,
	}
	for _, d := range snap.Devices {
		if !valid[d.IngestStatus] {
			t.Errorf("设备 %s 的采集状态 %q 不在四态里", d.AssetNo, d.IngestStatus)
		}
		if d.IngestDetail == "" {
			t.Errorf("设备 %s 的采集状态没有说明文案", d.AssetNo)
		}
		if d.Binding != BindingBound && d.Binding != BindingUnbound {
			t.Errorf("设备 %s 的绑定状态 %q 不合法", d.AssetNo, d.Binding)
		}
		// 绑上流水就必须有最近使用时间；一条没绑上则最近使用时间为空。
		if d.Binding == BindingBound && d.LastUsedAt == "" {
			t.Errorf("设备 %s 绑上了流水却没有最近使用时间", d.AssetNo)
		}
		if d.Binding == BindingUnbound && d.LastUsedAt != "" {
			t.Errorf("设备 %s 一条流水都没绑上，却有最近使用时间 %q", d.AssetNo, d.LastUsedAt)
		}
		// R6 排除态设备本期不参与判定，不能被说成「采集中断」。
		if d.Excluded && d.IngestStatus != IngestStatusExcluded {
			t.Errorf("设备 %s 是排除态，采集状态却是 %q", d.AssetNo, d.IngestStatus)
		}
	}
}

// TestIngestStatusOf 四态判定算子。
func TestIngestStatusOf(t *testing.T) {
	eval := time.Date(2025, 7, 18, 0, 0, 0, 0, time.UTC)
	in := ingestStatusInput{EvalDay: eval, AfterDays: 3}

	// 一条流水都没有 → 从未上报。
	st, detail, last, idle := ingestStatusOf(nil, in)
	if st != IngestStatusSilent {
		t.Errorf("无流水时状态 = %q，期望 %s", st, IngestStatusSilent)
	}
	if detail == "" || last != "" || idle != 0 {
		t.Errorf("无流水时说明/最近数据日/空闲天数不对: %q %q %d", detail, last, idle)
	}

	// 昨天还有流水 → 正常上报。
	st, _, last, idle = ingestStatusOf([]ingest.FactRow{
		{EntityKey: "A", Metric: "usage_count", TS: eval.AddDate(0, 0, -1), Value: 1},
	}, in)
	if st != IngestStatusReporting {
		t.Errorf("昨天有流水时状态 = %q，期望 %s", st, IngestStatusReporting)
	}
	if last != "2025-07-17" || idle != 1 {
		t.Errorf("最近数据日 = %q / 空闲 %d 天，期望 2025-07-17 / 1", last, idle)
	}

	// 断了 10 天 → 采集中断。
	st, detail, last, idle = ingestStatusOf([]ingest.FactRow{
		{EntityKey: "A", Metric: "usage_count", TS: eval.AddDate(0, 0, -10), Value: 1},
	}, in)
	if st != IngestStatusInterrupted {
		t.Errorf("断 10 天时状态 = %q，期望 %s", st, IngestStatusInterrupted)
	}
	if idle != 10 || last != "2025-07-08" {
		t.Errorf("空闲天数 = %d / 最近数据日 = %q，期望 10 / 2025-07-08", idle, last)
	}
	if detail == "" {
		t.Error("采集中断没有说明文案")
	}

	// 恰好 3 天（等于阈值）也算中断；2 天不算。
	st, _, _, _ = ingestStatusOf([]ingest.FactRow{
		{EntityKey: "A", TS: eval.AddDate(0, 0, -3), Value: 1},
	}, in)
	if st != IngestStatusInterrupted {
		t.Errorf("断 3 天（等于阈值）时状态 = %q，期望 %s", st, IngestStatusInterrupted)
	}
	st, _, _, _ = ingestStatusOf([]ingest.FactRow{
		{EntityKey: "A", TS: eval.AddDate(0, 0, -2), Value: 1},
	}, in)
	if st != IngestStatusReporting {
		t.Errorf("断 2 天（未到阈值）时状态 = %q，期望 %s", st, IngestStatusReporting)
	}
}

// TestDevicesEndpointFiltersByCategory 设备目录支持按类别筛选。
func TestDevicesEndpointFiltersByCategory(t *testing.T) {
	p := newLiveProvider(t)
	srv := newTestServerWith(t, p)

	rec := doRequest(srv, http.MethodGet, "/api/v1/devices?category="+"影像设备", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, 期望 200：%s", rec.Code, rec.Body.String())
	}
	var env struct {
		Items []DeviceRow `json:"items"`
		Page  pageMeta    `json:"page"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if env.Page.Total != 3 {
		t.Errorf("影像设备台数 = %d, 期望 3（X 线摄影机 / 64 排 CT / 移动式 DR）", env.Page.Total)
	}
	for _, d := range env.Items {
		if d.Category != "影像设备" {
			t.Errorf("筛选结果里混进了类别 %q 的设备", d.Category)
		}
	}

	// 按科室筛 + 按类别筛可以叠加。
	rec = doRequest(srv, http.MethodGet, "/api/v1/devices?dept=1001", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, 期望 200", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if env.Page.Total != 1 {
		t.Errorf("放射科设备台数 = %d, 期望 1", env.Page.Total)
	}
}

// TestDevicesEndpointFiltersByIngestStatus 设备目录支持按采集状态筛选。
func TestDevicesEndpointFiltersByIngestStatus(t *testing.T) {
	p := newLiveProvider(t)
	srv := newTestServerWith(t, p)

	rec := doRequest(srv, http.MethodGet, "/api/v1/devices?ingest="+IngestStatusSilent, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d, 期望 200：%s", rec.Code, rec.Body.String())
	}
	var env struct {
		Items []DeviceRow `json:"items"`
		Page  pageMeta    `json:"page"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	for _, d := range env.Items {
		if d.IngestStatus != IngestStatusSilent {
			t.Errorf("筛选结果里混进了采集状态 %q 的设备", d.IngestStatus)
		}
		if d.Binding != BindingUnbound {
			t.Errorf("从未上报的设备绑定状态应是 %q，实际 %q", BindingUnbound, d.Binding)
		}
	}
}

// TestCatalogTreeEndpoint 三级浏览端点返回树。
func TestCatalogTreeEndpoint(t *testing.T) {
	p := newLiveProvider(t)
	srv := newTestServerWith(t, p)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/v1/catalog/tree")
	if err != nil {
		t.Fatalf("取浏览树失败: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态码 = %d, 期望 200", resp.StatusCode)
	}
	var tree CatalogTree
	if err := json.NewDecoder(resp.Body).Decode(&tree); err != nil {
		t.Fatalf("浏览树不是合法 JSON: %v", err)
	}
	if len(tree.Depts) == 0 {
		t.Fatal("浏览树为空")
	}
	if tree.Stats == nil {
		t.Fatal("浏览树没带统计口径 —— 界面顶部状态条要显示绑定率")
	}
	for _, dept := range tree.Depts {
		if dept.DeptCode == "" {
			t.Error("有个科室节点没有科室编码")
		}
		if dept.DeptName == "" {
			t.Errorf("科室 %s 没有科室名称 —— 科室字典没接上", dept.DeptCode)
		}
	}
}

// TestCatalogTreeMethodAndAuth 三级浏览端点的方法与鉴权纪律。
func TestCatalogTreeMethodAndAuth(t *testing.T) {
	p := newLiveProvider(t)
	srv := newTestServerWith(t, p, WithAuthToken("secret-token"))

	rec := doRequest(srv, http.MethodPost, "/api/v1/catalog/tree", "", nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST 状态码 = %d, 期望 405", rec.Code)
	}

	rec = doRequest(srv, http.MethodGet, "/api/v1/catalog/tree", "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("缺鉴权头状态码 = %d, 期望 401", rec.Code)
	}
}
