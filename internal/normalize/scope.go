// 口径隔离：一批事实行只有落在同一个 (指标名, 来源) 分区里才谈得上「同口径」。
//
// 为什么要分区：同一台设备，厂商流水报的检查台次与设备采集接口报的检查台次
// 不是同一件事 —— 指标名一样但来源不同，相加就是重复计数；指标名不同
// （usage_count 与 on_time_minutes）更不能混算。规则 YAML 必须显式声明
// 「我用哪个指标、哪个来源」，本产品不替科室选口径。
package normalize

import (
	"errors"
	"fmt"
	"sort"
)

// Partition 口径分区键：指标名 + 来源。
type Partition struct {
	Metric string // 归一后的本院指标名
	Source string // 来源标识（厂商文件名 / 接口来源名）
}

// String 渲染成「指标名|来源」，写日志与审计链用。
func (p Partition) String() string { return p.Metric + "|" + p.Source }

// Empty 分区是否未声明。
func (p Partition) Empty() bool { return p.Metric == "" && p.Source == "" }

// Scope 规则显式声明的口径。
type Scope struct {
	Metric string `yaml:"metric"` // 本院指标名
	Source string `yaml:"source"` // 来源标识
}

// ErrScopeUndeclared 规则未声明口径。
var ErrScopeUndeclared = errors.New("口径未声明：规则必须显式写明 metric 与 source")

// Validate 校验口径声明是否完整。
//
// 缺 metric 或缺 source 都算未声明 —— 不给缺省口径。闲置判定是「近 N 天
// 日均使用量低于同期基线」这种精确算子，口径含糊等于结论含糊。
func (s Scope) Validate() error {
	if s.Metric == "" || s.Source == "" {
		return fmt.Errorf("%w: metric=%q source=%q", ErrScopeUndeclared, s.Metric, s.Source)
	}
	return nil
}

// Partition 该口径对应的分区键。
func (s Scope) Partition() Partition {
	return Partition{Metric: s.Metric, Source: s.Source}
}

// Empty 口径是否未声明。
func (s Scope) Empty() bool { return s.Metric == "" && s.Source == "" }

// ScopeSet 规则集声明的口径集合。
type ScopeSet struct {
	scopes []Scope
}

// Add 追加一条口径声明；重复声明同一分区忽略。
func (s *ScopeSet) Add(sc Scope) error {
	if err := sc.Validate(); err != nil {
		return err
	}
	for _, exist := range s.scopes {
		if exist == sc {
			return nil
		}
	}
	s.scopes = append(s.scopes, sc)
	return nil
}

// Contains 该分区是否在声明集合内。
func (s *ScopeSet) Contains(p Partition) bool {
	for _, sc := range s.scopes {
		if sc.Partition() == p {
			return true
		}
	}
	return false
}

// Scopes 返回声明集合，按 (指标名, 来源) 排序，输出稳定。
func (s *ScopeSet) Scopes() []Scope {
	out := make([]Scope, len(s.scopes))
	copy(out, s.scopes)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Metric != out[j].Metric {
			return out[i].Metric < out[j].Metric
		}
		return out[i].Source < out[j].Source
	})
	return out
}

// Len 声明条数。
func (s *ScopeSet) Len() int { return len(s.scopes) }

// ErrMixedPartition 跨口径混算。
var ErrMixedPartition = errors.New("口径混算：同一算子内不允许出现多个 (指标名, 来源) 分区")

// PartitionFacts 按分区给事实行分组。
//
// 分组是隔离的前提：算子只拿得到一个分区的事实行，就不可能跨口径相加。
func PartitionFacts[T any](facts []T, key func(T) Partition) map[Partition][]T {
	out := make(map[Partition][]T)
	for _, f := range facts {
		p := key(f)
		out[p] = append(out[p], f)
	}
	return out
}

// SinglePartition 取事实行唯一所属的分区。
//
// 跨分区时返回 ErrMixedPartition —— 这是口径隔离的硬闸门：
// 把 usage_count 与 on_time_minutes 加在一起算日均，算出来的数没有意义。
func SinglePartition[T any](facts []T, key func(T) Partition) (Partition, error) {
	if len(facts) == 0 {
		return Partition{}, nil
	}
	first := key(facts[0])
	for _, f := range facts[1:] {
		if p := key(f); p != first {
			return Partition{}, fmt.Errorf("%w: %s 与 %s", ErrMixedPartition, first, p)
		}
	}
	return first, nil
}
