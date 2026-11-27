package entity

import (
	"sort"
	"time"
)

// 拒收计数 —— 命中 0 条候选的流水行。
//
// 拒收不是丢弃：这行数据没进任何设备，但它也不是垃圾 —— 大概率是厂商换号、
// 台账漏登记、或采集侧把编号写错了。设备科要据此补映射，信息科要据此找出
// 是哪一家厂商的编码最乱，所以计数必须能回答两个不同的问题：
//
//	按行计：这批数据里有多少行对不上台账；
//	按设备键计：有多少个厂商编号对不上台账（补映射要按这个补）。
//
// 两个口径分母不同，不能混着用 ——「拒收 2 行」与「2 个编号」说的不是
// 一件事，摘要与界面上分开显示。
//
// 分组键是（来源, 厂商设备编号）：同一个编号从两个来源进来要分开算 ——
// 一家厂商的编号错位不该牵连另一家。

// RejectGroup 拒收行按（来源, 厂商设备编号）分组的计数。
type RejectGroup struct {
	// Source 事实来源标识（文件名或接口标识）。
	Source string
	// EntityKey 厂商侧设备编号。
	EntityKey string
	// Rows 这个编号被拒收的行数。
	Rows int
	// Reasons 拒收原因（去重后）。同一个编号在不同批次可能命中不同原因，
	// 全都留着 —— 原因变了说明问题变了。
	Reasons []string
	// FirstTS / LastTS 这批拒收行里最早与最晚的事实时间。
	FirstTS time.Time
	// LastTS 同上。
	LastTS time.Time
}

// SourceReject 按来源聚合的拒收计数。
type SourceReject struct {
	// Source 事实来源标识。
	Source string
	// Rows 该来源被拒收的行数。
	Rows int
	// Codes 该来源被拒收的厂商编号数。
	Codes int
}

// rejectEntry 拒收分组的内部记录（带时间戳明细，供时间窗聚合用）。
type rejectEntry struct {
	source    string
	entityKey string
	rows      int
	reasons   []string
	times     []time.Time
}

// RejectCounter 拒收计数台账。
type RejectCounter struct {
	groups map[string]*rejectEntry
}

// NewRejectCounter 建一个空的拒收计数台账。
func NewRejectCounter() *RejectCounter {
	return &RejectCounter{groups: map[string]*rejectEntry{}}
}

// rejectKey 分组键：来源 + 厂商编号。
func rejectKey(source, entityKey string) string {
	return source + "\x00" + entityKey
}

// Add 记一行拒收。
//
// ts 是这行流水的事实时间 —— 时间窗聚合按它算，不是按处理时刻：厂商补传
// 三个月前的流水时，时间窗要落在流水发生的那段，而不是今天。
func (c *RejectCounter) Add(source, entityKey string, ts time.Time, reason string) {
	if c == nil {
		return
	}
	if c.groups == nil {
		c.groups = map[string]*rejectEntry{}
	}
	key := rejectKey(source, entityKey)
	g, ok := c.groups[key]
	if !ok {
		g = &rejectEntry{source: source, entityKey: entityKey}
		c.groups[key] = g
	}
	g.rows++
	g.times = append(g.times, ts)
	if reason != "" && !containsString(g.reasons, reason) {
		g.reasons = append(g.reasons, reason)
	}
}

// Total 拒收行数（按行计）。
func (c *RejectCounter) Total() int {
	if c == nil {
		return 0
	}
	n := 0
	for _, g := range c.groups {
		n += g.rows
	}
	return n
}

// Codes 拒收的厂商编号数（按设备键计，与 Total 分母不同）。
func (c *RejectCounter) Codes() int {
	if c == nil {
		return 0
	}
	return len(c.groups)
}

// Groups 返回全部分组，按（来源, 厂商编号）排序 —— 排序确定，同一份输入
// 两次跑出来的摘要逐字节一致。
func (c *RejectCounter) Groups() []RejectGroup {
	if c == nil {
		return nil
	}
	out := make([]RejectGroup, 0, len(c.groups))
	for _, g := range c.groups {
		out = append(out, g.toGroup(nil))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Source != out[j].Source {
			return out[i].Source < out[j].Source
		}
		return out[i].EntityKey < out[j].EntityKey
	})
	return out
}

// BySource 按来源聚合：谁家的数据最对不上台账。
func (c *RejectCounter) BySource() []SourceReject {
	if c == nil {
		return nil
	}
	agg := map[string]*SourceReject{}
	for _, g := range c.groups {
		s, ok := agg[g.source]
		if !ok {
			s = &SourceReject{Source: g.source}
			agg[g.source] = s
		}
		s.Rows += g.rows
		s.Codes++
	}
	out := make([]SourceReject, 0, len(agg))
	for _, s := range agg {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Source < out[j].Source })
	return out
}

// Window 时间窗聚合：只统计事实时间落在 [from, to] 区间内的拒收行。
//
// 区间两端都含。返回的分组只包含窗内有行的分组 —— 窗外为空的分组直接不出现，
// 免得界面上摆一排 0 行。
func (c *RejectCounter) Window(from, to time.Time) []RejectGroup {
	if c == nil {
		return nil
	}
	var out []RejectGroup
	for _, g := range c.groups {
		if in := g.timesInWindow(from, to); len(in) > 0 {
			out = append(out, g.toGroup(in))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Source != out[j].Source {
			return out[i].Source < out[j].Source
		}
		return out[i].EntityKey < out[j].EntityKey
	})
	return out
}

// WindowTotal 时间窗内的拒收行数。
func (c *RejectCounter) WindowTotal(from, to time.Time) int {
	n := 0
	for _, g := range c.Window(from, to) {
		n += g.Rows
	}
	return n
}

// timesInWindow 取窗内的事实时间。
func (g *rejectEntry) timesInWindow(from, to time.Time) []time.Time {
	var out []time.Time
	for _, ts := range g.times {
		if ts.Before(from) || ts.After(to) {
			continue
		}
		out = append(out, ts)
	}
	return out
}

// toGroup 把内部记录转成对外的分组视图。times 为 nil 时用全部时间。
func (g *rejectEntry) toGroup(times []time.Time) RejectGroup {
	if times == nil {
		times = g.times
	}
	out := RejectGroup{
		Source:    g.source,
		EntityKey: g.entityKey,
		// 行数按本次给的时间集合算：时间窗聚合时只数窗内的行，
		// 不能拿全量行数冒充窗口内的行数。
		Rows:    len(times),
		Reasons: append([]string(nil), g.reasons...),
	}
	if len(times) > 0 {
		first, last := times[0], times[0]
		for _, ts := range times[1:] {
			if ts.Before(first) {
				first = ts
			}
			if ts.After(last) {
				last = ts
			}
		}
		out.FirstTS = first
		out.LastTS = last
	}
	return out
}

// containsString 判断列表里有没有某个值。
func containsString(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
