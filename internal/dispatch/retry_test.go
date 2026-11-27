package dispatch

import (
	"testing"
	"time"

	"device-utilization-review/internal/errcode"
)

// TestBackoffIsExponentialAndCapped 退避按指数增长，且有天花板。
//
// 指数而不是线性：线性增长会让每一次重投都挤在上游刚恢复的那一瞬间；
// 封顶而不是无限增长：第 10 次重投要等半小时的话，这条结论早就过期了。
func TestBackoffIsExponentialAndCapped(t *testing.T) {
	p := RetryPolicy{
		MaxAttempts: 6,
		BaseDelay:   100 * time.Millisecond,
		MaxDelay:    500 * time.Millisecond,
		Seed:        DefaultRetrySeed,
	}.Normalized()

	cases := []struct {
		attempt int
		want    time.Duration
	}{
		{1, 100 * time.Millisecond},
		{2, 200 * time.Millisecond},
		{3, 400 * time.Millisecond},
		{4, 500 * time.Millisecond}, // 800ms 越过上限 → 封顶
		{5, 500 * time.Millisecond},
	}
	for _, c := range cases {
		if got := p.Backoff(c.attempt); got != c.want {
			t.Errorf("第 %d 次退避 = %s，期望 %s", c.attempt, got, c.want)
		}
	}
}

// TestBackoffNeverExceedsMaxDelay 任何次数的退避都不越顶（且不溢出）。
//
// 第 60 次退避的 2^59 × 100ms 会溢出 int64 —— 溢出后的负数会让「等待」
// 变成「立刻重试」，比不等还糟。
func TestBackoffNeverExceedsMaxDelay(t *testing.T) {
	p := RetryPolicy{
		MaxAttempts: 100,
		BaseDelay:   100 * time.Millisecond,
		MaxDelay:    2 * time.Second,
		Seed:        DefaultRetrySeed,
	}.Normalized()

	for _, attempt := range []int{1, 10, 40, 62, 63, 64, 200} {
		got := p.Backoff(attempt)
		if got < 0 {
			t.Errorf("第 %d 次退避 = %s，溢出成负数了", attempt, got)
			continue
		}
		if got > p.MaxDelay {
			t.Errorf("第 %d 次退避 = %s，越过上限 %s", attempt, got, p.MaxDelay)
		}
	}
}

// TestBackoffJitterIsBoundedByRatio 抖动量不超过声明的比例。
//
// 抖动的作用是把几十台设备的同时重投错开，不是改写退避本身的量级。
func TestBackoffJitterIsBoundedByRatio(t *testing.T) {
	const ratio = 0.2
	p := RetryPolicy{
		MaxAttempts: 5,
		BaseDelay:   100 * time.Millisecond,
		MaxDelay:    2 * time.Second,
		Seed:        DefaultRetrySeed,
		JitterRatio: ratio,
	}.Normalized()

	// 抖动量按 (种子, 第几次退避) 哈希出来 —— 同一对入参必然同一个数。
	base := RetryPolicy{
		MaxAttempts: 5,
		BaseDelay:   100 * time.Millisecond,
		MaxDelay:    2 * time.Second,
		Seed:        DefaultRetrySeed,
	}.Normalized()

	for attempt := 1; attempt <= 4; attempt++ {
		got := p.Backoff(attempt)
		plain := base.Backoff(attempt)
		if got < plain {
			t.Errorf("第 %d 次退避 = %s，比不抖动的 %s 还短", attempt, got, plain)
		}
		if max := plain + time.Duration(float64(plain)*ratio); got > max {
			t.Errorf("第 %d 次退避 = %s，超过抖动上限 %s", attempt, got, max)
		}
	}
}

// TestBackoffSequenceIsDeterministicPerSeed 同一颗种子给出同一条序列。
//
// 这是「退避序列可复现」的地基：设备科交材料时要说清「上周三下午那几次
// 失败分别在第多少毫秒重投的」，这串时刻必须能照着重跑出来。
func TestBackoffSequenceIsDeterministicPerSeed(t *testing.T) {
	mk := func(seed int64) RetryPolicy {
		return RetryPolicy{
			MaxAttempts: 5,
			BaseDelay:   100 * time.Millisecond,
			MaxDelay:    2 * time.Second,
			Seed:        seed,
			JitterRatio: DefaultRetryJitterRatio,
		}.Normalized()
	}

	first := mk(20261126).Sequence()
	second := mk(20261126).Sequence()
	if len(first) != 4 {
		t.Fatalf("退避序列长度 = %d，期望 4（总尝试 5 次 → 等 4 次）", len(first))
	}
	for i := range first {
		if first[i] != second[i] {
			t.Errorf("第 %d 次退避两次不一致: %s vs %s", i+1, first[i], second[i])
		}
	}

	// 换种子才换序列 —— 种子是「可复现」与「可错开」之间的开关。
	other := mk(777).Sequence()
	same := true
	for i := range other {
		if other[i] != first[i] {
			same = false
			break
		}
	}
	if same {
		t.Error("换种子后退避序列与原来完全相同：种子没起作用")
	}
}

// TestRetryPolicyNormalizedFillsZeroValues 零值策略补成可用策略。
//
// 调用方直接写结构体字面量时最容易踩这个坑：零值不是「不重投」，而是
// 「用默认值」—— 不补齐的话退避次数会变成 0，一次都不重投。
func TestRetryPolicyNormalizedFillsZeroValues(t *testing.T) {
	p := RetryPolicy{}.Normalized()
	if p.MaxAttempts != DefaultRetryAttempts {
		t.Errorf("总尝试次数 = %d，期望 %d", p.MaxAttempts, DefaultRetryAttempts)
	}
	if p.BaseDelay != DefaultRetryBaseDelay {
		t.Errorf("退避基数 = %s，期望 %s", p.BaseDelay, DefaultRetryBaseDelay)
	}
	if p.MaxDelay != DefaultRetryMaxDelay {
		t.Errorf("退避上限 = %s，期望 %s", p.MaxDelay, DefaultRetryMaxDelay)
	}
	if p.JitterRatio != 0 {
		t.Errorf("抖动比例 = %v，期望 0（零值不抖动）", p.JitterRatio)
	}
	// 越界的抖动比例夹回 [0, 1]。
	if got := (RetryPolicy{JitterRatio: 3}).Normalized().JitterRatio; got != 1 {
		t.Errorf("越界抖动比例归一后 = %v，期望 1", got)
	}
	if got := (RetryPolicy{JitterRatio: -1}).Normalized().JitterRatio; got != 0 {
		t.Errorf("负抖动比例归一后 = %v，期望 0", got)
	}
}

// TestMaxAttemptsIsConfigurable 重投次数上限可配。
//
// 「重投几次」是设备科要拍的口径：上游抖动得厉害就多给两次，上游只是
// 偶尔慢一下就别把一轮派单拖太久。序列长度跟着它走。
func TestMaxAttemptsIsConfigurable(t *testing.T) {
	one := RetryPolicy{MaxAttempts: 1, BaseDelay: 10 * time.Millisecond, MaxDelay: 40 * time.Millisecond}.Normalized()
	if got := len(one.Sequence()); got != 0 {
		t.Errorf("总尝试 1 次时的退避序列长度 = %d，期望 0（不重投就不等）", got)
	}
	if got := one.Attempts(); got != 1 {
		t.Errorf("总尝试次数 = %d，期望 1", got)
	}

	five := RetryPolicy{MaxAttempts: 5, BaseDelay: 10 * time.Millisecond, MaxDelay: 40 * time.Millisecond}.Normalized()
	if got := len(five.Sequence()); got != 4 {
		t.Errorf("总尝试 5 次时的退避序列长度 = %d，期望 4", got)
	}
}

// TestRetryableClassification 只给「重投有用」的错误退避。
//
// 凭据缺失、字段改名、上游拒绝、台账被改 —— 这几类重投一百次还是同样
// 的结果，只是把上游再打扰一遍。它们各有各的去处（冲突队列 / 报错），
// 不该混进重投。
func TestRetryableClassification(t *testing.T) {
	retryable := []errcode.Code{
		errcode.CodeUpstream5xx,
		errcode.CodeUpstreamTimeout,
		errcode.CodeUpstreamUnavailable,
	}
	for _, c := range retryable {
		err := errcode.New(c, ITSMStage, "VN-8821", "上游临时不可用")
		if !Retryable(err) {
			t.Errorf("%s 应判为可重试", c)
		}
	}

	notRetryable := []errcode.Code{
		errcode.CodeConfigMissingCredential,
		errcode.CodeAuthFailed,
		errcode.CodePayloadInvalid,
		errcode.CodeTicketRejected,
		errcode.CodeAssetWriteConflict,
		errcode.CodeAssetRejected,
		errcode.CodeIdempotencyKeyConflict,
		errcode.CodeDispatchRetryExhausted,
	}
	for _, c := range notRetryable {
		err := errcode.New(c, ITSMStage, "VN-8821", "重投也没用的错误")
		if Retryable(err) {
			t.Errorf("%s 不该判为可重试", c)
		}
	}
}
