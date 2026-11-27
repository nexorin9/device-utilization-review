// Package dispatch 的退避重投策略。
//
// 为什么退避序列要「可复现」：写回失败往往是上游 ITSM 或台账的一次抖动
// （5xx、超时）。设备科交材料时会说「上周三下午派单连着失败了好几次」，
// 这时候最有用的不是日志里那串时间，而是「同样的失败序列再跑一遍，拿到
// 同样的退避时刻表」—— 交材料的人能照着复现，不必解释「当时大概等了
// 两秒左右」。
//
// 所以这里的退避**不用随机源**：
//
//  1. 不引入 `math/rand` 的全局源 —— 它的种子是进程级的，两次运行拿到的
//     序列不一样，「可复现」就是空话。
//  2. 抖动量由 (种子, 第几次退避) 哈希出来 —— 同一个种子必然给出同一条
//     序列，换种子才换序列。
//
// 抖动本身不是装饰：几十台设备同时被拒、同时重投，没有抖动就是**齐步走**
// —— 上游刚缓过来就被同一批请求再压一遍。抖动把重投时刻错开，而种子让它
// 依然可复现。
//
// 三条纪律：
//
//  1. **指数增长**：第 n 次退避等 base × 2^(n-1)，封顶在 MaxDelay。
//     线性增长会让重投一直挤在上游刚恢复的那一瞬间。
//  2. **封顶**：再大的指数也得有个天花板 —— 不然第 10 次重投要等半小时，
//     半小时后这条结论早就过期了。
//  3. **只有可重试的错才退避**：凭据缺失、字段改名、422 拒绝这类错误
//     重投一百次还是同样的结果（见 errcode 表里的可重试标记）。
package dispatch

import (
	"time"

	"device-utilization-review/internal/errcode"
)

// 退避策略的默认值。
const (
	// DefaultRetryAttempts 默认总尝试次数（含首次外呼）。
	DefaultRetryAttempts = 3
	// DefaultRetryBaseDelay 默认首次退避基数。
	DefaultRetryBaseDelay = 200 * time.Millisecond
	// DefaultRetryMaxDelay 默认单次退避上限。
	DefaultRetryMaxDelay = 2 * time.Second
	// DefaultRetrySeed 默认抖动种子。
	//
	// 固定值而不是零值：零也是合法种子，但写死一个「看得出来的」默认值，
	// 交材料时能直接说「种子 20261126」。
	DefaultRetrySeed int64 = 20261126
	// DefaultRetryJitterRatio 默认抖动比例（相对本次退避时长）。
	//
	// 0.2 = 抖动量在 [0, 20%] 之间。太大就失去「指数增长」的意义，
	// 太小又压不住齐步走。
	DefaultRetryJitterRatio = 0.2
)

// RetryPolicy 退避重投策略。
//
// 一份策略 = 四个可配项 + 一个抖动种子。策略本身是**值**（不含随机状态），
// 拷一份出去照样给出同样的序列 —— 这是「可复现」的实现方式。
type RetryPolicy struct {
	// MaxAttempts 总尝试次数（含首次外呼）。1 表示不重投。
	MaxAttempts int
	// BaseDelay 首次退避基数。
	BaseDelay time.Duration
	// MaxDelay 单次退避上限。
	MaxDelay time.Duration
	// Seed 抖动种子。同种子 → 同序列；换种子 → 换序列。
	Seed int64
	// JitterRatio 抖动比例（相对本次退避时长，0 ~ 1）。0 表示不抖动。
	JitterRatio float64
}

// DefaultRetryPolicy 返回默认策略。
//
// **无抖动**：传输层重投（客户端内部）走的是这份。客户端的退避时刻不对外
// 承诺，也没有齐步走的问题（一次调用只有一条链路）。写回层的策略见
// DefaultWriteBackPolicy —— 那份带抖动。
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{
		MaxAttempts: DefaultRetryAttempts,
		BaseDelay:   DefaultRetryBaseDelay,
		MaxDelay:    DefaultRetryMaxDelay,
		Seed:        DefaultRetrySeed,
		JitterRatio: 0,
	}
}

// DefaultWriteBackPolicy 返回写回层的默认策略（带抖动）。
//
// 与传输层的区别只有一处：**抖动**。几十台设备被同一波抖动打中时，
// 齐步走的重投会把刚恢复的上游再压一遍；错开几毫秒就没这个问题。
func DefaultWriteBackPolicy() RetryPolicy {
	return RetryPolicy{
		MaxAttempts: DefaultRetryAttempts,
		BaseDelay:   DefaultRetryBaseDelay,
		MaxDelay:    DefaultRetryMaxDelay,
		Seed:        DefaultRetrySeed,
		JitterRatio: DefaultRetryJitterRatio,
	}
}

// Normalized 补齐零值项，返回可用的策略。
//
// 零值策略（RetryPolicy{}）不是「不重投」，而是「用默认值」—— 调用方
// 直接写结构体字面量时最容易踩这个坑。
func (p RetryPolicy) Normalized() RetryPolicy {
	if p.MaxAttempts <= 0 {
		p.MaxAttempts = DefaultRetryAttempts
	}
	if p.BaseDelay <= 0 {
		p.BaseDelay = DefaultRetryBaseDelay
	}
	if p.MaxDelay <= 0 {
		p.MaxDelay = DefaultRetryMaxDelay
	}
	if p.JitterRatio < 0 {
		p.JitterRatio = 0
	}
	if p.JitterRatio > 1 {
		p.JitterRatio = 1
	}
	return p
}

// Backoff 第 attempt 次退避的等待时长（attempt 从 1 起）。
//
// attempt = 1 → base；attempt = 2 → base × 2；依此类推，封顶 MaxDelay。
// 抖动量在 [0, JitterRatio × 本次时长] 之间，由 (种子, attempt) 决定。
//
// **幂等**：同一份策略、同一个 attempt → 同一个结果。
func (p RetryPolicy) Backoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	p = p.Normalized()

	// 指数增长。移位溢出前先封顶 —— 第 60 次退避的 2^59 × 200ms 会溢出
	// int64，溢出后的负数会让等待变成「立刻重试」。
	delay := p.BaseDelay
	if attempt > 1 {
		shift := attempt - 1
		if shift > 62 {
			shift = 62
		}
		for i := 0; i < shift; i++ {
			delay *= 2
			if delay >= p.MaxDelay {
				delay = p.MaxDelay
				break
			}
		}
	}
	if delay > p.MaxDelay {
		delay = p.MaxDelay
	}

	if p.JitterRatio <= 0 {
		return delay
	}
	frac := jitterFraction(p.Seed, attempt)
	jitter := time.Duration(float64(delay) * p.JitterRatio * frac)
	out := delay + jitter
	if out > p.MaxDelay {
		// 抖动不越顶：封顶是策略的承诺，不是「差不多」。
		out = p.MaxDelay
	}
	return out
}

// Sequence 返回这份策略在全部尝试上的退避序列。
//
// 长度 = MaxAttempts - 1（最后一次失败后不再等）。序列可复现：同一份策略
// 两次调用得到逐项相等的切片。
func (p RetryPolicy) Sequence() []time.Duration {
	p = p.Normalized()
	n := p.MaxAttempts - 1
	if n < 0 {
		n = 0
	}
	out := make([]time.Duration, 0, n)
	for attempt := 1; attempt <= n; attempt++ {
		out = append(out, p.Backoff(attempt))
	}
	return out
}

// Attempts 返回总尝试次数（含首次外呼）。
func (p RetryPolicy) Attempts() int {
	return p.Normalized().MaxAttempts
}

// jitterFraction 由 (种子, 第几次退避) 哈希出一个 [0, 1) 的小数。
//
// 用的是 splitmix64 的混合步骤 —— 纯整数运算，不碰任何随机源，
// 同一对入参必然给出同一个数。
func jitterFraction(seed int64, attempt int) float64 {
	x := uint64(seed) ^ (uint64(attempt) * 0x9E3779B97F4A7C15)
	x += 0x9E3779B97F4A7C15
	x = (x ^ (x >> 30)) * 0xBF58476D1CE4E5B9
	x = (x ^ (x >> 27)) * 0x94D049BB133111EB
	x ^= x >> 31
	// 取高 53 位映射到 [0, 1)：低位的统计性质弱一些。
	return float64(x>>11) / float64(uint64(1)<<53)
}

// Retryable 判断错误值不值得退避后重投。
//
// 判据是统一错误码表里的可重试标记 —— 凭据缺失、字段改名、422 拒绝、
// 409 冲突这些码都标了「不可重试」：重投回去还是同样的结果，只是把
// 上游再打扰一遍。
func Retryable(err error) bool {
	return errcode.RetryableOf(err)
}
