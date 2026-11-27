package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// 维度基数与采集中断两屏的测试。
//
// 这组测试守四件事：
//
//  1. **口径只算一次**：基数与中断都从同一份快照算出来，界面上显示的数
//     与判定层的数必须对得上；
//  2. **「较前一日」是同长窗口整体前移一日**（拿 30 天比 1 天没有意义）；
//  3. **中断 ⇒ 数据不全**：界面上标「采集中断」的行，在判定里必须是
//     insufficient_data —— 采集停了就不出闲置结论；
//  4. **联动**：维度基数里的取值能跳到筛好的设备目录。

// TestCardinalityCountsDimensionsOverWindows 四个维度的取值数与窗口口径。
func TestCardinalityCountsDimensionsOverWindows(t *testing.T) {
	p := newLiveProvider(t)
	snap, err := p.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("装配快照失败: %v", err)
	}
	rep := snap.Cardinality

	if len(rep.Dimensions) != 4 {
		t.Fatalf("维度数 = %d, 期望 4（科室 / 设备类别 / 厂商标识 / 指标名）", len(rep.Dimensions))
	}
	want := map[string]bool{
		DimensionDept:     true,
		DimensionCategory: true,
		DimensionVendor:   true,
		DimensionMetric:   true,
	}
	for _, dim := range rep.Dimensions {
		if !want[dim.Dimension] {
			t.Errorf("维度 %q 不在四个维度里", dim.Dimension)
		}
		if dim.Label == "" {
			t.Errorf("维度 %q 没有中文名", dim.Dimension)
		}
		if dim.Current <= 0 {
			t.Errorf("维度 %q 当前窗口取值数为 %d, 期望 > 0", dim.Dimension, dim.Current)
		}
		if dim.Delta != dim.Current-dim.Baseline {
			t.Errorf("维度 %q：增量 %d 与「当前 %d − 基线 %d」对不上",
				dim.Dimension, dim.Delta, dim.Current, dim.Baseline)
		}
	}

	// 窗口口径：基线窗口必须是当前窗口整体前移一日（等长）。
	if rep.CurrentWindow.Days != rep.BaselineWindow.Days {
		t.Errorf("两个窗口长度不等：当前 %d 天、基线 %d 天", rep.CurrentWindow.Days, rep.BaselineWindow.Days)
	}
	if rep.CurrentWindow.Start <= rep.BaselineWindow.End {
		t.Errorf("基线窗口 %s~%s 没有落在当前窗口 %s~%s 之前",
			rep.BaselineWindow.Start, rep.BaselineWindow.End,
			rep.CurrentWindow.Start, rep.CurrentWindow.End)
	}

	// 科室维度的取值数不得超过在册设备台数（一个科室一台设备起步）。
	for _, dim := range rep.Dimensions {
		if dim.Dimension != DimensionDept {
			continue
		}
		if dim.Current > len(snap.Devices) {
			t.Errorf("科室维度取值数 %d 比在册设备数 %d 还多", dim.Current, len(snap.Devices))
		}
	}
}

// TestCardinalityValuesCarryCountsAndFilterKey 每个取值带行数、设备数与筛选键。
func TestCardinalityValuesCarryCountsAndFilterKey(t *testing.T) {
	p := newLiveProvider(t)
	snap, err := p.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("装配快照失败: %v", err)
	}
	for _, dim := range snap.Cardinality.Dimensions {
		if len(dim.Values) == 0 {
			t.Errorf("维度 %q 一个取值都没有", dim.Dimension)
			continue
		}
		for _, v := range dim.Values {
			if v.Value == "" {
				t.Errorf("维度 %q 有一个空取值", dim.Dimension)
			}
			if v.Rows <= 0 {
				t.Errorf("维度 %q 取值 %q 的流水行数为 %d, 期望 > 0", dim.Dimension, v.Value, v.Rows)
			}
			if v.Devices <= 0 {
				t.Errorf("维度 %q 取值 %q 的设备台数为 %d, 期望 > 0", dim.Dimension, v.Value, v.Devices)
			}
			switch v.FilterKey {
			case "dept", "category", "vendor", "metric", "q":
			default:
				t.Errorf("维度 %q 取值 %q 的筛选键 %q 不认识", dim.Dimension, v.Value, v.FilterKey)
			}
		}
		// 取值按行数降序排（界面上第一行就是权重最大的那个）。
		for i := 1; i < len(dim.Values); i++ {
			if dim.Values[i].Rows > dim.Values[i-1].Rows {
				t.Errorf("维度 %q 的取值没有按行数降序排：%d 在 %d 前面",
					dim.Dimension, dim.Values[i].Rows, dim.Values[i-1].Rows)
			}
		}
	}
}

// TestSurgeDetection 暴涨门槛：相对增幅 ≥ 50% 且绝对增量 ≥ 2 个取值。
func TestSurgeDetection(t *testing.T) {
	cases := []struct {
		current  int
		baseline int
		want     bool
		why      string
	}{
		{2, 0, true, "基线为 0，凭空多出 2 个取值算暴涨"},
		{1, 0, false, "只多出 1 个取值不算暴涨"},
		{10, 5, true, "翻了倍且多出 5 个，算暴涨"},
		{6, 5, false, "只多出 1 个取值不算暴涨"},
		{105, 100, false, "基线很大时涨 5 个是正常波动"},
		{4, 3, false, "增幅 33% 不到门槛"},
	}
	for _, c := range cases {
		got, reason := surgeOf(c.current, c.baseline)
		if got != c.want {
			t.Errorf("surgeOf(%d, %d) = %v, 期望 %v（%s）", c.current, c.baseline, got, c.want, c.why)
		}
		if got && reason == "" {
			t.Errorf("surgeOf(%d, %d) 判了暴涨但没给原因", c.current, c.baseline)
		}
		if !got && reason != "" {
			t.Errorf("surgeOf(%d, %d) 没判暴涨却给了原因 %q", c.current, c.baseline, reason)
		}
	}
}

// TestInterruptionsMatchVerdictConsistency 中断视图与判定的一致性。
//
// 这是本条任务最要紧的一条断言：**界面上标「采集中断」的行，在判定里必须
// 是「数据不全」**。采集侧停了就不出闲置结论 —— 两边同源（判定层的
// TailGapLimitDays），所以这条不是约定而是构造出来的。
func TestInterruptionsMatchVerdictConsistency(t *testing.T) {
	p := newLiveProvider(t)
	snap, err := p.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("装配快照失败: %v", err)
	}

	// 设备目录里标了采集中断的行，一台都不能漏掉。
	interrupted := map[string]bool{}
	for _, d := range snap.Devices {
		if d.IngestStatus == IngestStatusInterrupted {
			interrupted[d.AssetNo] = true
			if !d.CollectionStopped {
				t.Errorf("设备 %s 标了采集中断，却没有停摆标记", d.AssetNo)
			}
			if d.StoppedSince == "" {
				t.Errorf("设备 %s 标了采集中断，却没有中断起点", d.AssetNo)
			}
			if d.StoppedDays <= 0 {
				t.Errorf("设备 %s 标了采集中断，已持续天数为 %d", d.AssetNo, d.StoppedDays)
			}
		}
	}
	if len(interrupted) == 0 {
		t.Fatal("样例里没有采集中断的设备 —— 这条断言没意义")
	}

	// 中断列表逐台对回判定结论。
	listed := map[string]bool{}
	for _, it := range snap.Interruptions.Items {
		listed[it.AssetNo] = true
		if it.Verdict != "insufficient_data" {
			t.Errorf("设备 %s 在中断视图里，但判定结论是 %q —— 采集停了必须显示数据不全",
				it.AssetNo, it.Verdict)
		}
		if it.GapStart == "" || it.GapEnd == "" {
			t.Errorf("设备 %s 的中断时段不完整：%s ~ %s", it.AssetNo, it.GapStart, it.GapEnd)
		}
		if it.GapDays <= 0 {
			t.Errorf("设备 %s 的已持续天数为 %d", it.AssetNo, it.GapDays)
		}
		if !interrupted[it.AssetNo] {
			t.Errorf("设备 %s 出现在中断视图里，但设备目录没标采集中断", it.AssetNo)
		}
	}
	for asset := range interrupted {
		if !listed[asset] {
			t.Errorf("设备 %s 在设备目录里标了采集中断，却没出现在中断视图里", asset)
		}
	}
	if !snap.Interruptions.Consistent {
		t.Error("中断视图自检位为 false：有一行在判定里不是数据不全")
	}
	if snap.Interruptions.Total != len(snap.Interruptions.Items) {
		t.Errorf("中断台数 %d 与清单条数 %d 对不上",
			snap.Interruptions.Total, len(snap.Interruptions.Items))
	}
}

// TestInterruptedDevicesNeverGetIdleVerdict 中断的设备永远不给闲置结论。
func TestInterruptedDevicesNeverGetIdleVerdict(t *testing.T) {
	p := newLiveProvider(t)
	snap, err := p.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("装配快照失败: %v", err)
	}
	for _, h := range snap.Hits {
		if h.Verdict != "idle" {
			continue
		}
		for _, d := range snap.Devices {
			if d.AssetNo != h.AssetNo {
				continue
			}
			if d.IngestStatus == IngestStatusInterrupted {
				t.Errorf("设备 %s 既标着采集中断，又被判成闲置嫌疑 —— 采集停了不能出闲置结论",
					d.AssetNo)
			}
		}
	}
}

// TestInterruptionsSummarySentence 摘要句把「从未上报」与「采集中断」分开说。
func TestInterruptionsSummarySentence(t *testing.T) {
	p := newLiveProvider(t)
	snap, err := p.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("装配快照失败: %v", err)
	}
	sum := interruptionSummary(snap.Interruptions)
	if sum == "" {
		t.Fatal("摘要句是空的")
	}
	if snap.Interruptions.Total > 0 {
		if !strings.Contains(sum, snap.Interruptions.VerdictName) {
			t.Errorf("摘要句里没提结论名 %q：%s", snap.Interruptions.VerdictName, sum)
		}
	}
}

// TestDiagnosticsEndpointsOverHTTP 两个新端点真跑一遍。
func TestDiagnosticsEndpointsOverHTTP(t *testing.T) {
	srv := newTestServerWith(t, newLiveProvider(t))

	rec := doRequest(srv, http.MethodGet, "/api/v1/cardinality", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("维度基数端点状态码 = %d, 期望 200（正文 %s）", rec.Code, rec.Body.String())
	}
	var card cardinalityEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &card); err != nil {
		t.Fatalf("维度基数响应不是合法 JSON: %v", err)
	}
	if len(card.Dimensions) != 4 {
		t.Errorf("维度基数端点返回 %d 个维度, 期望 4", len(card.Dimensions))
	}
	if card.Stats == nil {
		t.Error("维度基数响应没带统计口径：顶部状态条会一直显示「待接入」")
	}

	rec = doRequest(srv, http.MethodGet, "/api/v1/interruptions", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("采集中断端点状态码 = %d, 期望 200（正文 %s）", rec.Code, rec.Body.String())
	}
	var intr interruptionEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &intr); err != nil {
		t.Fatalf("采集中断响应不是合法 JSON: %v", err)
	}
	if intr.Total != len(intr.Items) {
		t.Errorf("采集中断端点：台数 %d 与清单条数 %d 对不上", intr.Total, len(intr.Items))
	}
	if intr.Stats == nil {
		t.Error("采集中断响应没带统计口径")
	}

	// 方法纪律：只收 GET。
	for _, path := range []string{"/api/v1/cardinality", "/api/v1/interruptions"} {
		rec := doRequest(srv, http.MethodPost, path, "{}", nil)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s 用 POST 请求状态码 = %d, 期望 405", path, rec.Code)
		}
	}
}

// TestMetricFilterOnDeviceCatalog 维度基数点指标值跳过去之后，设备目录能筛。
func TestMetricFilterOnDeviceCatalog(t *testing.T) {
	srv := newTestServerWith(t, newLiveProvider(t))

	rec := doRequest(srv, http.MethodGet, "/api/v1/devices?metric=usage_count", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("按指标筛设备目录状态码 = %d, 期望 200（正文 %s）", rec.Code, rec.Body.String())
	}
	var body pageEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("设备目录响应不是合法 JSON: %v", err)
	}
	rows, ok := body.Items.([]any)
	if !ok {
		t.Fatalf("设备目录的 items 不是数组: %T", body.Items)
	}
	if len(rows) == 0 {
		t.Fatal("按 usage_count 筛不出任何设备 —— 联动跳过去是空的")
	}
	for _, raw := range rows {
		d, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("设备行不是对象: %T", raw)
		}
		metrics, _ := d["metrics"].([]any)
		found := false
		for _, m := range metrics {
			if m == "usage_count" {
				found = true
			}
		}
		if !found {
			t.Errorf("设备 %v 被筛进来了，但它这一期没有报 usage_count", d["asset_no"])
		}
	}

	// 没登记的指标名筛不出东西（而不是把全部设备放行）。
	rec = doRequest(srv, http.MethodGet, "/api/v1/devices?metric=not-a-metric", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("按不存在的指标筛状态码 = %d, 期望 200", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("设备目录响应不是合法 JSON: %v", err)
	}
	rows, _ = body.Items.([]any)
	if len(rows) != 0 {
		t.Errorf("按不存在的指标筛仍返回 %d 台设备, 期望 0", len(rows))
	}
}

// TestViewPathsServeTheShell 三个视图路径都给同一份应用外壳。
func TestViewPathsServeTheShell(t *testing.T) {
	srv := newTestServerWith(t, newLiveProvider(t))
	for _, path := range []string{"/", "/cardinality", "/interruptions"} {
		rec := doRequest(srv, http.MethodGet, path, "", nil)
		if rec.Code != http.StatusOK {
			t.Errorf("路径 %s 状态码 = %d, 期望 200", path, rec.Code)
		}
		body := rec.Body.String()
		for _, marker := range []string{`data-view="cardinality"`, `data-view="interruptions"`, "cardinality-rows", "interruption-rows"} {
			if !strings.Contains(body, marker) {
				t.Errorf("路径 %s 的外壳里缺 %s", path, marker)
			}
		}
	}
	// 未知路径仍然 404（不做前端路由兜底）。
	if rec := doRequest(srv, http.MethodGet, "/nope", "", nil); rec.Code != http.StatusNotFound {
		t.Errorf("未知路径状态码 = %d, 期望 404", rec.Code)
	}
}
