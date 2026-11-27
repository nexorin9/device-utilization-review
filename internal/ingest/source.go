package ingest

import (
	"context"
	"sync"
	"time"
)

// Window 取数时间窗 [From, To]。任一端为零值表示该端不设限。
type Window struct {
	From time.Time
	To   time.Time
}

// Empty 判断窗口是否完全未设定。
func (w Window) Empty() bool {
	return w.From.IsZero() && w.To.IsZero()
}

// Contains 判断时刻是否落在窗口内。窗口未设定时一律为真。
func (w Window) Contains(t time.Time) bool {
	if w.Empty() {
		return true
	}
	if !w.From.IsZero() && t.Before(w.From) {
		return false
	}
	if !w.To.IsZero() && t.After(w.To) {
		return false
	}
	return true
}

// FactSource 一条入站形态的取数接口。
//
// 三条形态（厂商文件投递 / 设备采集接口 / 资产台账接口）都实现它，
// 产出同一份 RawRow —— 归一与绑定之后不再关心数据从哪条路来。
//
// 约定：取不到数据不是错误，返回空切片与 nil；只有「取数过程本身失败」
// （连接不通、目录不可读、上游报错）才返回 error。
type FactSource interface {
	// Name 来源标识，写进事实行与审计链。
	Name() string
	// Fetch 按时间窗取原始行。
	Fetch(ctx context.Context, w Window) ([]RawRow, error)
}

// FactSink 批量接收事实行。
//
// 对应源产品「逐行构造样本后批量推入」的语义：一批里单行坏掉不影响其他行
// （构造阶段就跳过并计数），整批推入失败才算接入失败 —— 不静默丢数据。
type FactSink interface {
	Push(ctx context.Context, facts []FactRow) error
}

// MemorySink 把推入的事实行留在内存里，供本地跑批与单测使用。
type MemorySink struct {
	mu      sync.Mutex
	facts   []FactRow
	batches int
}

// Push 追加一批事实行。
func (m *MemorySink) Push(ctx context.Context, facts []FactRow) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.facts = append(m.facts, facts...)
	m.batches++
	return nil
}

// Facts 返回已推入的全部事实行（副本）。
func (m *MemorySink) Facts() []FactRow {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]FactRow, len(m.facts))
	copy(out, m.facts)
	return out
}

// Batches 返回推入批次数。
func (m *MemorySink) Batches() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.batches
}
