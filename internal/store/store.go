// Package store 是事实存储层：接入层归一后的 FactRow 落到本地库，
// 按设备与时间窗取回，供规则评估、判定与证据链使用。
//
// 为什么要有这一层：设备使用强度的判定要「按设备 + 按时间窗」反复取数
// —— 近期窗口、基线窗口、排除态观察期、证据附页，每一处都要回查同一批
// 流水。流水分片按天堆着时，取一次数要重扫一遍 CSV；落在库里之后，
// 取数变成一条带索引的查询，而且判定结论、证据行、派工单能指着同一行
// 流水说，不会各说各话。
//
// 三条纪律：
//
//  1. 事实行只有一种表示 —— 直接复用接入层归一后的 ingest.FactRow
//     （本包的 Fact 是它的类型别名，不是新结构）。同一批数据在接入层与
//     存储层各有一套字段，过两个月就没人说得清哪套是对的。
//  2. 一批要么全落要么全不落 —— 事务边界在批，不在行。半批数据会让
//     「这期数据全不全」变成猜谜，而数据不全的设备必须判「数据不全」，
//     不出闲置结论（R7）。
//  3. 重复写入按 (实体键, 指标, 事实时间, 来源) 幂等去重 —— 同一批
//     厂商流水重投一次不会变成两倍数据，误报率也不会跟着翻倍。
//
// 两套后端（SQLite / 纯标准库文件）实现同一个接口：内网无外网时依赖装
// 不上，文件后端兜底；两套行为必须一致（一致性测试见 internal/store）。
package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"device-utilization-review/internal/errcode"
	"device-utilization-review/internal/ingest"
)

// Fact 事实行。
//
// 类型别名，不是新结构：接入层、绑定层、存储层、规则层看到的是同一种
// 事实。谁要是另造一份「存储专用结构」，两份字段迟早对不上。
type Fact = ingest.FactRow

// 水位类型。
const (
	// WatermarkKindFile 文件型水位：记到「哪个文件、读到第几行」。
	WatermarkKindFile = "file"
	// WatermarkKindCursor 游标型水位：记到「哪个接口、游标停在哪」。
	WatermarkKindCursor = "cursor"
)

// 分片名格式：facts_<YYYYMMDD>。
//
// 分片名带日期 —— 保留期清理、导出「某期数据」、出问题时定位到某一天的
// 库表，都靠这个名字。
const (
	shardPrefix     = "facts_"
	shardDateLayout = "20060102"
)

// Store 事实存储的统一接口。
//
// 入参出参都不带存储细节：调用方不关心这批事实落在 SQLite 还是落在
// 文件分片里 —— 这正是要两套后端的原因（内网无外网时装不上依赖）。
type Store interface {
	// Put 写入一批事实行。整批要么全落要么全不落。
	Put(ctx context.Context, rows []Fact) (WriteStats, error)
	// PutOne 写入单条事实行。
	PutOne(ctx context.Context, row Fact) (WriteStats, error)
	// Query 按设备与时间窗取事实行。
	Query(ctx context.Context, q Query) ([]Fact, error)
	// LatestUsage 取某台设备最近一条事实（设备目录要显示「最近一次使用」）。
	LatestUsage(ctx context.Context, entityKey string) (Fact, bool, error)
	// Shards 列出已有的日分片及其行数。
	Shards(ctx context.Context) ([]Shard, error)
	// Watermarks 读回各来源已消费到的位置。
	Watermarks(ctx context.Context) ([]Watermark, error)
	// SaveWatermark 记录某来源已消费到的位置。
	SaveWatermark(ctx context.Context, w Watermark) error
	// DropShards 删除起始时刻早于 before 的日分片。
	DropShards(ctx context.Context, before time.Time) ([]Shard, error)
	// Close 关闭后端。
	Close() error
}

// Query 事实查询条件。
//
// From / To 留空表示该侧不设限。Metric 留空表示不限指标。
type Query struct {
	// EntityKey 权威实体键（资产台账 asset_no）；留空表示不限设备。
	EntityKey string
	// Metric 归一后的指标名；留空表示不限指标。
	Metric string
	// From 窗口起点（含）。
	From time.Time
	// To 窗口终点（含）。
	To time.Time
	// Limit 返回条数上限；<=0 表示不限。
	Limit int
}

// WriteStats 一次写入的结果。
type WriteStats struct {
	// Written 新写入的行数。
	Written int
	// Duplicate 幂等去重跳过的行数（同一条事实已在库里）。
	Duplicate int
	// Shards 本次涉及的日分片数。
	Shards int
}

// Shard 一个日分片。
type Shard struct {
	// Name 分片名，如 facts_20251119。
	Name string
	// Start 分片覆盖的起点（含）。
	Start time.Time
	// End 分片覆盖的终点（不含）。
	End time.Time
	// Rows 分片内的行数。
	Rows int
}

// Watermark 一个来源已消费到的位置。
//
// 进程重启后按它续跑：已经读过的部分不重复消费，读漏的部分不丢。
//
// 两个位置要分清：
//
//	Line / Cursor —— 「读到哪儿了」。文件型记行号，游标型记游标。续跑靠它。
//	Horizon      —— 「消费到什么事实时点为止」。它回答的是时间维度的
//	                 「这个来源的数据我是不是已经拿到最新了」，保留期清理
//	                 靠它判断某一天的库表是不是已经走过。
//
// 两者不是一回事：一份文件里可能混着半年前的数据和昨天的数据，行号走到
// 文件末尾不等于事实时点走到了最新。
type Watermark struct {
	// Source 来源标识（厂商文件名或接口名）。
	Source string
	// Kind 类型：file（文件型）或 cursor（游标型）。
	Kind string
	// Path 文件路径（Kind=file 时有值）。
	Path string
	// Line 已消费到的行号（Kind=file 时有值）。下一轮从这行之后接着读。
	Line int
	// Cursor 接口游标（Kind=cursor 时有值）。
	Cursor string
	// Horizon 已消费覆盖到的事实时点（UTC）。零值表示未知 ——
	// 清理时按「还没走到」处理，宁可多留不留错。
	Horizon time.Time
	// At 记录时点。
	At time.Time
}

// FactKey 事实行的幂等键：(实体键, 指标, 事实时间, 来源)。
//
// 注意这不是 M7 的派单幂等键 —— 那个按「设备 + 规则 + 窗口」算，管的是
// 「同一台设备同一期别派两张工单」；这里管的是「同一条流水别存两遍」。
// 两个键别混。
func FactKey(f Fact) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{
		f.EntityKey,
		f.Metric,
		strconv.FormatInt(f.TS.UTC().UnixMilli(), 10),
		f.Source,
	}, "\x1f")))
	return hex.EncodeToString(sum[:])
}

// ShardStart 计算某时刻落在哪个分片的起点。
//
// 分片粒度默认 1 天（按日分片）；shardDays > 1 时按 N 天一档分片，
// 起点落在整档的第一天。分片名带日期，保留期清理与导出都靠它定位。
func ShardStart(ts time.Time, shardDays int) time.Time {
	if shardDays < 1 {
		shardDays = 1
	}
	day := ts.UTC().Truncate(24 * time.Hour)
	if shardDays == 1 {
		return day
	}
	// Unix 天数向下取整到分片档位。
	days := int(day.Unix() / 86400)
	bucket := (days / shardDays) * shardDays
	return time.Unix(int64(bucket)*86400, 0).UTC()
}

// ShardEnd 计算分片的终点（不含）。
func ShardEnd(start time.Time, shardDays int) time.Time {
	if shardDays < 1 {
		shardDays = 1
	}
	return start.Add(time.Duration(shardDays) * 24 * time.Hour)
}

// ShardName 分片名：facts_<YYYYMMDD>。
func ShardName(start time.Time) string {
	return shardPrefix + start.UTC().Format(shardDateLayout)
}

// ParseShardName 从分片名解析出分片起点。名字不是本包生成的返回 false。
func ParseShardName(name string) (time.Time, bool) {
	if !strings.HasPrefix(name, shardPrefix) {
		return time.Time{}, false
	}
	date := strings.TrimPrefix(name, shardPrefix)
	if len(date) != 8 {
		return time.Time{}, false
	}
	t, err := time.Parse(shardDateLayout, date)
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

// ValidateFact 校验一条事实行能不能落库。
//
// 校验不通过的整批都拒收：库里只放得下完整的批。半批入库比不入库更
// 危险 —— 它会让「这期数据全不全」看不出来。
func ValidateFact(f Fact) error {
	switch {
	case strings.TrimSpace(f.EntityKey) == "":
		return fmt.Errorf("实体键为空")
	case strings.TrimSpace(f.Metric) == "":
		return fmt.Errorf("指标名为空")
	case strings.TrimSpace(f.Source) == "":
		return fmt.Errorf("来源为空")
	case f.TS.IsZero():
		return fmt.Errorf("事实时间为空")
	case math.IsNaN(f.Value) || math.IsInf(f.Value, 0):
		return fmt.Errorf("量值不是有限数（NaN / Inf）")
	}
	return nil
}

// ValidateWatermark 校验一条水位记录。
//
// 水位写错比没有水位更危险：重启后按错的水位续跑，要么重复消费，
// 要么漏掉一段。所以来源、类型、路径与游标必须自洽。
func ValidateWatermark(w Watermark) error {
	switch {
	case strings.TrimSpace(w.Source) == "":
		return fmt.Errorf("水位来源为空")
	case w.Kind == WatermarkKindFile:
		if strings.TrimSpace(w.Path) == "" {
			return fmt.Errorf("文件型水位缺路径")
		}
		if w.Line < 0 {
			return fmt.Errorf("文件型水位行号为负")
		}
	case w.Kind == WatermarkKindCursor:
		if strings.TrimSpace(w.Cursor) == "" {
			return fmt.Errorf("游标型水位缺游标")
		}
	default:
		return fmt.Errorf("水位类型 %q 不认识（只认 %s / %s）", w.Kind, WatermarkKindFile, WatermarkKindCursor)
	}
	return nil
}

// storeError 造一条存储层的结构化错误。
func storeError(code errcode.Code, stage, deviceKey, message string, err error) *errcode.Error {
	return &errcode.Error{
		Code:      code,
		Stage:     stage,
		DeviceKey: deviceKey,
		Retryable: errcode.Retryable(code),
		Message:   message,
		Err:       err,
	}
}
