package store

// 坏分片报警。
//
// 为什么要有这一层：判定结论要能说清「这一期的数据全不全」。库里某个
// 日分片读不出来时，结论必须是「数据不全，不出闲置结论」，而不是默默
// 少算几台设备 —— 少算的那几台会被当成「没使用过」。
//
// 报警与错误的分工：
//
//	错误 —— 这一期整体失败（整批拒收、磁盘写不进去），命令该退出非零。
//	报警 —— 局部降级（一个分片坏了），其余分片照常可读，但这一期不完整。
//
// 两者不能混：把局部降级当错误，运维会以为服务挂了；把整体失败当报警，
// 就会拿一份缺数据的结论去派工单。

import (
	"sort"
	"time"
)

// CorruptionAlarm 一条坏分片报警。
type CorruptionAlarm struct {
	// Shard 出问题的分片名（facts_YYYYMMDD）。
	Shard string
	// Reason 原因（读不出来 / 结构不对 / 索引重建失败 …）。
	Reason string
	// At 报警时点。
	At time.Time
}

// Alarmer 能报出坏分片报警的后端。
//
// 报警流水与 CorruptReporter 的清单是一回事的两个视角：清单回答
// 「现在哪些分片是坏的」，报警流水回答「一路上撞见过几次、分别因为什么」——
// 后者用来判断是数据本身坏了还是我们的读取逻辑变了。
type Alarmer interface {
	// CorruptionAlarms 报警流水（按发生顺序）。
	CorruptionAlarms() []CorruptionAlarm
}

// AlarmsOf 取后端的坏分片报警流水；后端不支持报警时返回空切片。
func AlarmsOf(st Store) []CorruptionAlarm {
	if a, ok := st.(Alarmer); ok {
		return a.CorruptionAlarms()
	}
	return nil
}

// AlarmCounts 报警流水的统计：分片数、条数、按原因分组。
type AlarmCounts struct {
	// Shards 报过警的分片数（去重）。
	Shards int `json:"shards"`
	// Total 报警条数。
	Total int `json:"total"`
	// ByReason 按原因分组的条数。
	ByReason map[string]int `json:"by_reason"`
}

// CountAlarms 统计报警流水。
func CountAlarms(alarms []CorruptionAlarm) AlarmCounts {
	out := AlarmCounts{ByReason: map[string]int{}}
	seen := map[string]bool{}
	for _, a := range alarms {
		out.Total++
		out.ByReason[a.Reason]++
		if !seen[a.Shard] {
			seen[a.Shard] = true
			out.Shards++
		}
	}
	return out
}

// SortedAlarms 按分片名与时点排序报警流水（便于两次运行逐字节比对）。
func SortedAlarms(alarms []CorruptionAlarm) []CorruptionAlarm {
	out := append([]CorruptionAlarm(nil), alarms...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Shard != out[j].Shard {
			return out[i].Shard < out[j].Shard
		}
		return out[i].At.Before(out[j].At)
	})
	return out
}
