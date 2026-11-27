package ingest

import (
	"context"
	"fmt"

	"device-utilization-review/internal/normalize"
)

// CollectOptions 采集管线参数。
type CollectOptions struct {
	// BatchSize 批量推入的行数；<=0 表示整批一次推入。
	BatchSize int
	// Resolver 指标名归一器；为空时用本院默认归一器（别名表 + 模板规则）。
	Resolver *normalize.Resolver
	// Scope 规则显式声明的口径；留空表示接入层不做口径隔离。
	Scope normalize.Scope
}

// 一次采集的状态标记。
const (
	// StatusOk 整批入库，没有被拒的事实行。
	StatusOk = "ok"
	// StatusPartial 部分成功：成功的已入库，被拒的单独计数并可重放。
	StatusPartial = "partial"
)

// CollectStats 一次采集的计数口径。
type CollectStats struct {
	Rows     int // 取到的原始行数
	Facts    int // 构造成功的事实行数
	Skipped  int // 构造失败被跳过的行数
	Unmapped int // 其中指标码未登记
	BadTime  int // 其中时间无法解析
	BadQty   int // 其中数量不是数字
	Excluded int // 因口径隔离被排除的事实行数（不在声明口径内，不静默丢弃）
	Batches  int // 推入批次数
	Rejected int // 被下游拒收的事实行数（部分成功语义下 > 0）
}

// Collection 一次采集的产出。
type Collection struct {
	Source  string
	Facts   []FactRow
	Skipped []Skip
	// Rejected 被下游拒收的事实行：带原始行引用与错误码，可写进重放文件。
	Rejected []Rejection
	// Excluded 因口径隔离被排除的事实行：不在规则声明的口径内，单独留着可查。
	Excluded []FactRow
	// Status 采集状态：ok / partial。
	Status string
	Stats  CollectStats
}

// Partial 判断这轮采集是不是「部分成功」。
func (c *Collection) Partial() bool {
	return c != nil && len(c.Rejected) > 0
}

// Collect 走「取数 → 逐行构造事实行 → 批量推入」的主路径。
//
// 取数源只负责把原始行交上来；构造与推入在这里统一做，三条入站形态共用同一条
// 主线，因此产出结构天然一致（一致性断言见 conformance_test.go）。
//
// 单行构造失败只跳过该行并计数，不中断整批；整批推入失败才算接入失败并返回错误
// —— 不静默丢数据。
//
// 下游实现了 RowSink 时走「部分成功」语义：这批里成功的照常入库，被拒的单独
// 计数并留在 Collection.Rejected 里（可写重放文件），不把成功的那部分也一起
// 判成失败。下游只有 FactSink 时仍是「整批要么全落要么全不落」。
func Collect(ctx context.Context, src FactSource, sink FactSink, w Window, opts CollectOptions) (*Collection, error) {
	rows, err := src.Fetch(ctx, w)
	if err != nil {
		return nil, fmt.Errorf("取数 %s 失败: %w", src.Name(), err)
	}
	size := opts.BatchSize
	if size <= 0 {
		size = len(rows)
		if size == 0 {
			size = 1
		}
	}
	col := &Collection{Source: src.Name(), Status: StatusOk}
	// 指标名归一器：别名表 + 模板规则都在这里生效，未登记的指标名单独计数。
	resolver := opts.Resolver
	if resolver == nil {
		resolver = normalize.NewResolver()
	}
	// 能逐条给结果的下游走部分成功语义；这里只探测一次。
	rowSink, _ := sink.(RowSink)
	for start := 0; start < len(rows); start += size {
		end := start + size
		if end > len(rows) {
			end = len(rows)
		}
		chunk := rows[start:end]
		built := NormalizeRows(chunk, NormalizeOptions{Resolver: resolver, Scope: opts.Scope})
		col.Skipped = append(col.Skipped, built.Skipped...)
		col.Excluded = append(col.Excluded, built.Excluded...)
		col.Stats.Rows += len(chunk)
		col.Stats.Skipped += len(built.Skipped)
		col.Stats.Excluded += len(built.Excluded)
		for _, sk := range built.Skipped {
			switch sk.Kind {
			case SkipUnmappedMetric:
				col.Stats.Unmapped++
			case SkipBadTime:
				col.Stats.BadTime++
			case SkipBadQuantity:
				col.Stats.BadQty++
			}
		}
		switch {
		case sink == nil || len(built.Facts) == 0:
			col.Facts = append(col.Facts, built.Facts...)
		case rowSink != nil:
			accepted, rejected, err := rowSink.PushRows(ctx, built.Facts)
			if err != nil {
				return nil, fmt.Errorf("推入第 %d 批事实行失败: %w", col.Stats.Batches+1, err)
			}
			col.Facts = append(col.Facts, accepted...)
			col.Rejected = append(col.Rejected, rejected...)
			col.Stats.Rejected += len(rejected)
			if len(rejected) > 0 {
				// 部分成功：成功的已入库，被拒的单独留着，不改数据。
				col.Status = StatusPartial
			}
		default:
			if err := sink.Push(ctx, built.Facts); err != nil {
				return nil, fmt.Errorf("推入第 %d 批事实行失败: %w", col.Stats.Batches+1, err)
			}
			col.Facts = append(col.Facts, built.Facts...)
		}
		col.Stats.Batches++
	}
	col.Stats.Facts = len(col.Facts)
	return col, nil
}
