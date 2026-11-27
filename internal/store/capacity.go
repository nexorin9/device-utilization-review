package store

// 容量用例：真实规模的事实写入与取数。
//
// 为什么要有这一层：判定要按设备、按时间窗反复取同一批流水，一轮评估
// 之后还要回查证据行。库里躺着多少行、取一次要多久，决定了「常驻服务」
// 是不是真的能用 —— 一台三甲医院在册设备两千多台，每台每天几条使用
// 流水，一个季度就是几十万行。行数太少时索引快是假象。
//
// 这里的规模按现场口径给：200 台设备 × 90 天 × 3 家厂商字段名变体，
// 每天每台每厂商 4 个采样点 —— 二十一万行上下。厂商字段名变体在归一
// 层已经抹平（都落在同一个指标名上），在存储层留下的痕迹是「来源不同」：
// 三家厂商各写各的来源标识，取数时不能把它们混算成一条流水。
//
// 两条纪律：
//
//  1. 数据是造出来的，但不是随手造的 —— 用固定种子的伪随机数，同一个
//     种子两次生成逐行一致，容量数字才可复现、可引用。
//  2. 容量数字不带准确率 —— 这套数据是压力集，不参与通过判定。它回答
//     「跑不跑得动」，不回答「判得准不准」。后者由金标准夹具回答。

import (
	"context"
	"fmt"
	"math/rand"
	"time"

	"device-utilization-review/internal/ingest"
)

// 容量用例的默认规模。
const (
	// CapacityDevices 默认设备台数。
	CapacityDevices = 200
	// CapacityDays 默认覆盖天数。
	CapacityDays = 90
	// CapacityVendors 默认厂商家数（字段名变体的家数）。
	CapacityVendors = 3
	// CapacitySamplesPerDay 默认每台设备每天的采样点数。
	//
	// 一台设备一天可以用很多次（检查、开单、治疗），不是一个设备一天
	// 一条流水。采样点数是这个量级的来源。
	CapacitySamplesPerDay = 4
	// CapacitySeed 默认随机种子（固定 → 可复现）。
	CapacitySeed = 20261126
)

// 容量用的来源名（对应三家厂商各自的字段名变体）。
var capacityVendors = []string{"vendor_a", "vendor_b", "vendor_c"}

// CapacityOptions 容量用例的规模参数。
type CapacityOptions struct {
	// Devices 设备台数；<=0 用 CapacityDevices。
	Devices int `json:"devices"`
	// Days 覆盖天数；<=0 用 CapacityDays。
	Days int `json:"days"`
	// Vendors 厂商家数；<=0 用 CapacityVendors（上限 3）。
	Vendors int `json:"vendors"`
	// SamplesPerDay 每台设备每天的采样点数；<=0 用 CapacitySamplesPerDay。
	SamplesPerDay int `json:"samples_per_day"`
	// Seed 伪随机种子（固定 → 两次生成逐行一致）。
	Seed int64 `json:"seed"`
	// Start 覆盖窗口的起点；零值用 2025-01-01 UTC。
	Start time.Time `json:"start"`
}

// normalized 补齐缺省值。
func (o CapacityOptions) normalized() CapacityOptions {
	if o.Devices <= 0 {
		o.Devices = CapacityDevices
	}
	if o.Days <= 0 {
		o.Days = CapacityDays
	}
	if o.Vendors <= 0 {
		o.Vendors = CapacityVendors
	}
	if o.Vendors > len(capacityVendors) {
		o.Vendors = len(capacityVendors)
	}
	if o.SamplesPerDay <= 0 {
		o.SamplesPerDay = CapacitySamplesPerDay
	}
	if o.Seed == 0 {
		o.Seed = CapacitySeed
	}
	if o.Start.IsZero() {
		o.Start = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	o.Start = o.Start.UTC()
	return o
}

// TotalRows 这个规模下会生成多少行事实。
func (o CapacityOptions) TotalRows() int {
	n := o.normalized()
	return n.Devices * n.Days * n.Vendors * n.SamplesPerDay
}

// CapacityDeviceKey 第 i 台设备的权威实体键（资产编号）。
func CapacityDeviceKey(i int) string {
	return fmt.Sprintf("ZC-CAP-%04d", i+1)
}

// CapacityResult 容量用例的结果。
type CapacityResult struct {
	// Options 实际生效的规模参数。
	Options CapacityOptions `json:"options"`
	// Generated 生成的事实行数。
	Generated int `json:"generated"`
	// Written 实际写入库的行数。
	Written int `json:"written"`
	// Duplicate 幂等去重跳过的行数。
	Duplicate int `json:"duplicate"`
	// Shards 涉及的日分片数。
	Shards int `json:"shards"`
	// WriteElapsed 写入耗时。
	WriteElapsed string `json:"write_elapsed"`
	// WriteRowsPerSec 写入吞吐（行/秒）。
	WriteRowsPerSec float64 `json:"write_rows_per_sec"`
	// QueryDevice 回查用的设备。
	QueryDevice string `json:"query_device"`
	// QueryWindowDays 回查窗口天数。
	QueryWindowDays int `json:"query_window_days"`
	// QueryRows 回查取到的行数。
	QueryRows int `json:"query_rows"`
	// QueryWindows 回查的窗口数（每台设备一个窗口）。
	QueryWindows int `json:"query_windows"`
	// QueryElapsed 回查总耗时。
	QueryElapsed string `json:"query_elapsed"`
	// QueryRowsPerSec 回查吞吐（行/秒）。
	QueryRowsPerSec float64 `json:"query_rows_per_sec"`
}

// GenerateCapacityFacts 生成容量用例的事实行。
//
// 同一个种子两次生成逐行一致：量值由伪随机数给出，但伪随机数的种子固定、
// 取用顺序固定，所以结果可复现。设备编号按台账口径给（ZC-CAP-0001 起），
// 三家厂商各写各的来源标识 —— 取数时按 (实体键, 时间窗) 回查，会同时
// 命中三家厂商的行，正好验证「来源不同但不混算」。
func GenerateCapacityFacts(opts CapacityOptions) []Fact {
	o := opts.normalized()
	rng := rand.New(rand.NewSource(o.Seed))
	out := make([]Fact, 0, o.TotalRows())
	line := 0
	for d := 0; d < o.Devices; d++ {
		entity := CapacityDeviceKey(d)
		for day := 0; day < o.Days; day++ {
			dayStart := o.Start.AddDate(0, 0, day)
			for v := 0; v < o.Vendors; v++ {
				source := capacityVendors[v]
				for s := 0; s < o.SamplesPerDay; s++ {
					line++
					ts := dayStart.Add(time.Duration(s) * 6 * time.Hour)
					// 每天前半天用得多、后半天用得少，让基线与近期用量的
					// 差异看得出来 —— 纯噪声的数据看不出判定差异。
					value := float64(rng.Intn(20) + 1)
					if s >= o.SamplesPerDay/2 {
						value = float64(rng.Intn(6) + 1)
					}
					out = append(out, Fact{
						EntityKey: entity,
						Metric:    "usage_count",
						TS:        ts,
						Value:     value,
						Source:    source,
						RowRef: ingest.RowRef{
							Source: source,
							Line:   line,
							RawLine: fmt.Sprintf("%s,%s,%d,%.0f",
								entity, source, ts.UnixMilli(), value),
						},
					})
				}
			}
		}
	}
	return out
}

// RunCapacity 跑一遍容量用例：写入 → 按设备与窗口回查 → 报数字。
//
// 写入与取数都走 Store 接口，两套后端都能跑 —— 内网装不上 SQLite 驱动
// 时，file 后端上这套数字依然成立（量级差异会体现在耗时上）。
func RunCapacity(ctx context.Context, st Store, opts CapacityOptions) (CapacityResult, error) {
	o := opts.normalized()
	res := CapacityResult{Options: o}

	facts := GenerateCapacityFacts(o)
	res.Generated = len(facts)

	// 写入：一批一次落，事务边界在批。
	start := time.Now()
	stats, err := st.Put(ctx, facts)
	if err != nil {
		return res, fmt.Errorf("写入容量数据失败: %w", err)
	}
	writeElapsed := time.Since(start)
	res.WriteElapsed = writeElapsed.String()
	res.Written = stats.Written
	res.Duplicate = stats.Duplicate
	res.Shards = stats.Shards
	if secs := writeElapsed.Seconds(); secs > 0 {
		res.WriteRowsPerSec = float64(stats.Written) / secs
	}

	// 回查：每台设备取一个 30 天窗口 —— 判定层真正会做的查询形状。
	res.QueryDevice = CapacityDeviceKey(0)
	res.QueryWindowDays = 30
	from := o.Start.AddDate(0, 0, o.Days-res.QueryWindowDays)
	to := o.Start.AddDate(0, 0, o.Days).Add(-time.Second)

	qStart := time.Now()
	for d := 0; d < o.Devices; d++ {
		rows, err := st.Query(ctx, Query{
			EntityKey: CapacityDeviceKey(d),
			From:      from,
			To:        to,
		})
		if err != nil {
			return res, fmt.Errorf("回查设备 %s 失败: %w", CapacityDeviceKey(d), err)
		}
		res.QueryWindows++
		res.QueryRows += len(rows)
	}
	queryElapsed := time.Since(qStart)
	res.QueryElapsed = queryElapsed.String()
	if secs := queryElapsed.Seconds(); secs > 0 {
		res.QueryRowsPerSec = float64(res.QueryRows) / secs
	}
	return res, nil
}
