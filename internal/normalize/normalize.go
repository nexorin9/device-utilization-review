// Package normalize 负责把各厂商的原始取值归一到本院口径：
// 时间戳 → UTC 毫秒、量值 → 数值、厂商指标码 → 本院指标名。
//
// 归一层的三条硬规矩：
//  1. 认不出的指标码不进规则算子，单独计数（见 metric.go）；
//  2. 归一后的量值一律带口径分区 (指标名, 来源)，跨口径不得混算（见 scope.go）；
//  3. 解析不了的时间按脏行计，原始行文本保留，不静默改成 0。
package normalize

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// timestampLayouts 厂商流水里出现过的几种时间写法。
// 无时区信息的时间按 UTC 解释；带时区的按其自身时区解析后转 UTC。
var timestampLayouts = []string{
	"2006-01-02 15:04:05",
	"2006-01-02 15:04",
	"2006-01-02",
	"2006/01/02 15:04:05",
	"2006/01/02 15:04",
	"2006/01/02",
	time.RFC3339,
	"2006-01-02T15:04:05",
	"2006-01-02T15:04",
}

// Unix 时间戳的量级分界（绝对值）。
const (
	// unixSecondsFloor 秒级时间戳的下界：小于它无法判断是秒还是毫秒。
	unixSecondsFloor = 1e9  // 2001-09-09 之后的秒级时间戳
	unixMillisFloor  = 1e11 // 毫秒级时间戳的下界
	unixMicrosFloor  = 1e14 // 微秒级时间戳的下界
)

// ParseTimestampMillis 解析厂商流水里的时间戳，统一成 UTC 毫秒。
//
// 三类输入：Unix 秒、Unix 毫秒、字符串时间。数值时间戳按**量级**判定单位，
// 不按位数判定 —— 位数判定会把 9 位秒值、带前导零的数值判错，那种错一旦
// 发生就是整批时间全废。
func ParseTimestampMillis(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("时间为空")
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		ms, ok := unixToMillis(n)
		if !ok {
			return 0, fmt.Errorf("时间戳数值 %d 过小，无法判定是秒还是毫秒", n)
		}
		return ms, nil
	}
	for _, layout := range timestampLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC().UnixMilli(), nil
		}
	}
	return 0, fmt.Errorf("无法解析时间 %q", s)
}

// unixToMillis 按量级把 Unix 时间戳统一成毫秒；数值过小时返回 ok=false。
func unixToMillis(n int64) (int64, bool) {
	abs := n
	if abs < 0 {
		abs = -abs
	}
	switch {
	case abs >= unixMicrosFloor:
		return n / 1e3, true // 微秒
	case abs >= unixMillisFloor:
		return n, true // 毫秒
	case abs >= unixSecondsFloor:
		return n * 1e3, true // 秒
	default:
		return 0, false
	}
}

// ParseTimestamp 解析厂商流水里的时间戳，支持常见文本写法与 Unix 秒/毫秒。
func ParseTimestamp(s string) (time.Time, error) {
	ms, err := ParseTimestampMillis(s)
	if err != nil {
		return time.Time{}, err
	}
	return time.UnixMilli(ms).UTC(), nil
}

// ParseQuantity 解析用量数值。空值与非数字都返回错误，交由调用方计脏行。
func ParseQuantity(s string) (float64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("数量为空")
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("数量 %q 不是数字", s)
	}
	return v, nil
}
