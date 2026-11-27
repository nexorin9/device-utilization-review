package main

import "testing"

// TestParseBindingRateWindow 时间窗参数解析。
//
// 窗口给错了要当场报出来 —— 起点晚于终点时若默默接受，绑定率会算出一个
// 没人能解释的数，而设备科只会照着这个数做决策。
func TestParseBindingRateWindow(t *testing.T) {
	// 空串 = 不限定。
	from, to, err := parseBindingRateWindow("", "")
	if err != nil {
		t.Fatalf("空窗应被接受: %v", err)
	}
	if !from.IsZero() || !to.IsZero() {
		t.Errorf("空窗 = %s / %s, 期望零值", from, to)
	}

	// 单边给也行（只限定起点）。
	from, to, err = parseBindingRateWindow("2025-05-02", "")
	if err != nil {
		t.Fatalf("单边窗应被接受: %v", err)
	}
	if from.IsZero() || !to.IsZero() {
		t.Errorf("单边窗 = %s / %s, 期望只给起点", from, to)
	}

	// 两边都给。
	from, to, err = parseBindingRateWindow("2025-05-02", "2025-06-02")
	if err != nil {
		t.Fatalf("双边窗应被接受: %v", err)
	}
	if from.IsZero() || to.IsZero() {
		t.Errorf("双边窗 = %s / %s, 期望两端都有值", from, to)
	}
}

// TestParseBindingRateWindowRejectsBadInput 写法不对时报错，不静默接受。
func TestParseBindingRateWindowRejectsBadInput(t *testing.T) {
	// 起点晚于终点。
	if _, _, err := parseBindingRateWindow("2025-06-02", "2025-05-02"); err == nil {
		t.Error("终点早于起点应报错")
	}
	// 日期根本解析不了。
	if _, _, err := parseBindingRateWindow("上个月", "2025-05-02"); err == nil {
		t.Error("无法解析的起点应报错")
	}
	if _, _, err := parseBindingRateWindow("2025-05-02", "下个月"); err == nil {
		t.Error("无法解析的终点应报错")
	}
}
