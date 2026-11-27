package entity

import (
	"strings"
	"testing"
)

// TestStatusFiveCanonicalStates 院内五态各一条：五种写法都要归一到同一规范态。
//
// 台账状态是判定范围的第一道闸门 —— 「返修」认不出来就当成「在用」，一台
// 送修中的机器会被算成闲置。
func TestStatusFiveCanonicalStates(t *testing.T) {
	cases := []struct {
		raw  string
		want CanonicalStatus
	}{
		{"在用", StatusInUse},
		{"闲置", StatusIdle},
		{"调拨", StatusTransfer},
		{"返修", StatusRepairing},
		{"报废", StatusRetired},
	}
	for _, c := range cases {
		got, ok := NormalizeStatus(c.raw)
		if !ok {
			t.Errorf("状态 %q 应能归一", c.raw)
			continue
		}
		if got != c.want {
			t.Errorf("状态 %q 归一为 %q, 期望 %q", c.raw, got, c.want)
		}
	}
}

// TestStatusVendorVariants 厂商各套叫法归一到同一规范态。
//
// 厂商台账写英文、设备科系统写中文，两套都要认 —— 认不出来就得进未识别
// 集合让人补，而不能默认当成「在用」。
func TestStatusVendorVariants(t *testing.T) {
	cases := []struct {
		raw  string
		want CanonicalStatus
	}{
		// 在用
		{"in_use", StatusInUse},
		{"in-use", StatusInUse},
		{"IN USE", StatusInUse},
		{"Active", StatusInUse},
		{"running", StatusInUse},
		{"使用中", StatusInUse},
		{"正常在用", StatusInUse},
		// 闲置
		{"idle", StatusIdle},
		{"IDLE", StatusIdle},
		{"unused", StatusIdle},
		{"未使用", StatusIdle},
		{"空闲", StatusIdle},
		// 调拨
		{"transfer", StatusTransfer},
		{"in_transfer", StatusTransfer},
		{"transferring", StatusTransfer},
		{"调拨中", StatusTransfer},
		{"调拨在途", StatusTransfer},
		// 返修
		{"repairing", StatusRepairing},
		{"under_repair", StatusRepairing},
		{"maintenance", StatusRepairing},
		{"维修中", StatusRepairing},
		{"故障", StatusRepairing},
		// 报废
		{"retired", StatusRetired},
		{"scrapped", StatusRetired},
		{"decommissioned", StatusRetired},
		{"注销", StatusRetired},
		{"已退网", StatusRetired},
		{"停止使用", StatusRetired},
		// 季节性停用
		{"seasonal", StatusSeasonal},
		{"季节性停用", StatusSeasonal},
		{"季节停用", StatusSeasonal},
	}
	for _, c := range cases {
		got, ok := NormalizeStatus(c.raw)
		if !ok {
			t.Errorf("厂商写法 %q 应能归一", c.raw)
			continue
		}
		if got != c.want {
			t.Errorf("厂商写法 %q 归一为 %q, 期望 %q", c.raw, got, c.want)
		}
	}
}

// TestStatusFullWidthAndSpacing 全角与空格写法也要归一。
//
// 台账导出里全角空格与半角空格混着出现（「在 用」「ＩＮＵＳＥ」）。
func TestStatusFullWidthAndSpacing(t *testing.T) {
	for _, raw := range []string{"在 用", "ＩＮＵＳＥ", " 报废 ", "Idle\t"} {
		if _, ok := NormalizeStatus(raw); !ok {
			t.Errorf("写法 %q 应能归一", raw)
		}
	}
	got, ok := NormalizeStatus("ＩＮＵＳＥ")
	if !ok || got != StatusInUse {
		t.Errorf("全角 INUSE 归一为 %q (ok=%v), 期望 %q", got, ok, StatusInUse)
	}
}

// TestStatusUnrecognizedCounted 未登记的取值进未识别集合并计数。
//
// 认不出来的状态如果只是被忽略，设备科永远不知道自己漏登了什么 ——
// 计数是这个机制存在的意义。
func TestStatusUnrecognizedCounted(t *testing.T) {
	r := NewStatusResolver()
	if _, ok := r.Resolve("在用", "ZC-1"); !ok {
		t.Fatal("在用应能识别")
	}
	if _, ok := r.Resolve("待处置", "ZC-2"); ok {
		t.Error("待处置不在映射表里, 不应识别")
	}
	if _, ok := r.Resolve("待处置", "ZC-3"); ok {
		t.Error("待处置不在映射表里, 不应识别")
	}
	if _, ok := r.Resolve("", "ZC-4"); ok {
		t.Error("空状态不应识别")
	}

	unrec := r.Unrecognized()
	if len(unrec) != 2 {
		t.Fatalf("未识别取值 %d 种, 期望 2（待处置 / 空串）", len(unrec))
	}
	// 按台数从多到少：待处置 2 台排第一。
	if unrec[0].Value != "待处置" || unrec[0].Count != 2 {
		t.Errorf("未识别集合首项 = %+v, 期望 待处置×2", unrec[0])
	}
	if unrec[1].Value != "" || unrec[1].Count != 1 {
		t.Errorf("未识别集合次项 = %+v, 期望 空串×1", unrec[1])
	}
	if r.UnrecognizedTotal() != 3 {
		t.Errorf("未识别台数 = %d, 期望 3", r.UnrecognizedTotal())
	}
	devices := r.UnrecognizedDevices()
	if len(devices["ZC-2"]) != 1 || len(devices["ZC-3"]) != 1 {
		t.Errorf("未识别设备定位 = %v, 期望 ZC-2 与 ZC-3 各 1 台", devices)
	}
	counts := r.RecognizedCounts()
	if counts[StatusInUse] != 1 {
		t.Errorf("在用计数 = %d, 期望 1", counts[StatusInUse])
	}
}

// TestStatusUnrecognizedNotSilentlyTreatedAsInUse 未识别取值绝不能被当成「在用」。
//
// 猜错的后果不对称：把「维修中」当成「在用」，会给一台送修的机器算出闲置
// 结论并派工单。
func TestStatusUnrecognizedNotSilentlyTreatedAsInUse(t *testing.T) {
	for _, raw := range []string{"待处置", "在用？", "xxx", "资产待确认"} {
		got, ok := NormalizeStatus(raw)
		if ok {
			t.Errorf("写法 %q 不应被识别（识别为 %q）", raw, got)
		}
	}
}

// TestStatusCompositeFallsBackConservatively 复合写法按保守方向兜底。
//
// 「在用（待维修）」这类写法没进映射表，但含「维修」——按排除态处理：
// 宁可先排除让人复核，也不要给一台待修的机器算出闲置结论。
func TestStatusCompositeFallsBackConservatively(t *testing.T) {
	got, ok := NormalizeStatus("在用（待维修）")
	if !ok {
		t.Fatal("复合写法应能兜底识别")
	}
	if got != StatusRepairing {
		t.Errorf("在用（待维修）归一为 %q, 期望 %q（保守兜底）", got, StatusRepairing)
	}
	got, ok = NormalizeStatus("季节性停用（冬季）")
	if !ok || got != StatusSeasonal {
		t.Errorf("季节性停用（冬季）归一为 %q (ok=%v), 期望 %q", got, ok, StatusSeasonal)
	}
}

// TestRetiredStatusUsesCanonicalMapping 「什么算已注销」与状态映射表同源。
//
// 绑定判定、绑定率分母与 R6 排除三处口径必须一致：认不出「停止使用」是
// 注销，就会把一台报废设备算进绑定率分母。
func TestRetiredStatusUsesCanonicalMapping(t *testing.T) {
	for _, raw := range []string{"报废", "已报废", "注销", "退网", "停止使用", "RETIRED", "SCRAPPED"} {
		if !retiredAsset(Asset{Status: raw}) {
			t.Errorf("状态 %q 应算已注销", raw)
		}
	}
	// 返修与调拨是「暂时不用」，不是注销 —— 它们归 R6 排除态处理。
	for _, raw := range []string{"返修", "维修中", "调拨", "调拨中", "在用", "闲置"} {
		if retiredAsset(Asset{Status: raw}) {
			t.Errorf("状态 %q 不该算已注销", raw)
		}
	}
}

// TestStatusResolverDeterministic 同一组取值两次解析结果一致。
func TestStatusResolverDeterministic(t *testing.T) {
	raws := []string{"在用", "idle", "维修中", "待处置", "报废"}
	first := NewStatusResolver()
	for _, raw := range raws {
		first.Resolve(raw, "ZC-1")
	}
	second := NewStatusResolver()
	for _, raw := range raws {
		second.Resolve(raw, "ZC-1")
	}
	a, b := first.Unrecognized(), second.Unrecognized()
	if len(a) != len(b) {
		t.Fatalf("两次未识别集合长度不同: %d / %d", len(a), len(b))
	}
	for i := range a {
		if a[i] != b[i] {
			t.Errorf("第 %d 项两次不一致: %+v / %+v", i, a[i], b[i])
		}
	}
	if !strings.Contains(a[0].Value, "待处置") {
		t.Errorf("未识别首项 = %q, 期望含 待处置", a[0].Value)
	}
}
