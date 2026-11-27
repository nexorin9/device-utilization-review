package main

// collect 子命令：按配置真跑一轮取数 —— 设备采集接口（入站形态一）、
// 资产台账接口（入站形态三，权威实体源）与 HIS 检查台次（入站形态一之
// 二：只读视图优先、聚合计数接口回退）。
//
// 这一条命令的用处是「让接口这条路径真的能跑」：它按配置的基址、凭据位、
// 超时与重投参数发真实 HTTP 请求，把取回来的行归一成统一事实行，并把
// 接入统计打印出来。上游不可达时报结构化错误码，不静默吞掉 ——
// 信息科排查时要的就是「哪一环断了、能不能重试」。

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/ingest/assetapi"
	"device-utilization-review/internal/ingest/devicegw"
	"device-utilization-review/internal/ingest/his"
	"device-utilization-review/internal/ingest/httpclient"
	"device-utilization-review/internal/ingest/queue"
)

// runCollect 跑一轮取数并打印接入统计。
func runCollect(args []string) error {
	fs := flag.NewFlagSet("collect", flag.ContinueOnError)
	configPath := fs.String("config", "", "配置文件路径（缺省 config/config.yaml，不存在则用内置默认值）")
	source := fs.String("source", "all", "取数来源：device_gateway | asset_ledger | his | all")
	devices := fs.String("devices", "", "厂商侧设备编号（逗号分隔）；缺省取台账别名列")
	from := fs.String("from", "", "窗口起（RFC3339）；缺省不限")
	to := fs.String("to", "", "窗口止（RFC3339）；缺省不限")
	dept := fs.String("dept", "", "台账科室筛选")
	category := fs.String("category", "", "台账类别筛选")
	queueDir := fs.String("queue-dir", "", "写入队列落盘目录；给了就把事实行先过背压队列（内存装不下时落盘兜底）")
	queueMem := fs.Int("queue-memory", 50000, "写入队列内存上限（条）；超出部分落盘兜底")
	queueMaxRows := fs.Int("queue-max-rows", 0, "写入队列总上限（条）；0 表示不限。达到上限时事实行不受理，报可重试的 QUEUE_FULL")
	if err := fs.Parse(args); err != nil {
		return err
	}

	switch *source {
	case "device_gateway", "asset_ledger", "his", "all":
	default:
		return fmt.Errorf("未知的取数来源 %q（可选 device_gateway / asset_ledger / his / all）", *source)
	}

	cfg, err := loadRuntimeConfig(*configPath)
	if err != nil {
		return err
	}
	store := cfg.CredentialStore(os.LookupEnv)

	// 写入队列：给了落盘目录就启用背压 —— 队列满时报可重试错误码，
	// 事实行不丢（内存装不下的落盘兜底）。
	var sink ingest.FactSink
	var q *queue.Queue
	if *queueDir != "" {
		q, err = queue.New(queue.Options{MaxInMemory: *queueMem, SpillDir: *queueDir, MaxRows: *queueMaxRows})
		if err != nil {
			return fmt.Errorf("建写入队列失败: %w", err)
		}
		sink = q
		fmt.Printf("写入队列: 内存上限 %d 条 / 落盘兜底 %s / 总上限 %d 条\n", *queueMem, *queueDir, *queueMaxRows)
	}

	timeout := time.Duration(cfg.Ingest.RequestTimeout)
	if timeout <= 0 {
		timeout = 10 * time.Second
	}

	window := ingest.Window{}
	if *from != "" {
		t, err := time.Parse(time.RFC3339, *from)
		if err != nil {
			return fmt.Errorf("无法解析窗口起 %q（用 RFC3339）", *from)
		}
		window.From = t.UTC()
	}
	if *to != "" {
		t, err := time.Parse(time.RFC3339, *to)
		if err != nil {
			return fmt.Errorf("无法解析窗口止 %q（用 RFC3339）", *to)
		}
		window.To = t.UTC()
	}

	ctx := context.Background()

	// 台账这一路：权威实体源。取回的行直接建实体索引，
	// 厂商侧的设备编号（别名）就是从这儿来的。
	var ledger *entity.Ledger
	if *source == "asset_ledger" || *source == "all" {
		fmt.Printf("资产台账接口: %s\n", cfg.Ingest.AssetBaseURL)
		src := assetapi.NewSource(assetapi.Options{
			BaseURL:       cfg.Ingest.AssetBaseURL,
			TokenProvider: store,
			TokenEnv:      cfg.Credentials.AssetTokenEnv,
			Timeout:       timeout,
			MaxRetries:    cfg.Ingest.MaxRetries,
			MaxBodyBytes:  httpclient.DefaultMaxBodyBytes,
			PageSize:      cfg.Ingest.PageSize,
			Dept:          *dept,
			Category:      *category,
		})
		rows, err := src.Fetch(ctx, ingest.Window{})
		if err != nil {
			return fmt.Errorf("资产台账取数失败: %w", err)
		}
		ledger = entity.LedgerFromRawRows(rows)
		aliases := 0
		for _, a := range ledger.Assets() {
			aliases += len(a.Aliases)
		}
		fmt.Printf("  台账: %d 台设备 / %d 行 / 缺权威实体键 %d 条 / 厂商侧编号 %d 个 / 翻页 %d 次\n",
			len(ledger.Assets()), src.Stats().Rows, src.Stats().MissingAssetNo, aliases, src.Stats().Pages)
	}

	// 设备采集这一路：使用事实。
	if *source == "device_gateway" || *source == "all" {
		codes := splitCodes(*devices)
		if len(codes) == 0 && ledger != nil {
			for _, a := range ledger.Assets() {
				codes = append(codes, a.Aliases...)
			}
		}
		if len(codes) == 0 {
			return fmt.Errorf("没有可取数的设备编号：请用 --devices 指定，或先取到资产台账（台账别名列给出厂商侧编号）")
		}
		fmt.Printf("设备采集接口: %s（%d 台设备）\n", cfg.Ingest.DeviceGatewayBaseURL, len(codes))
		src := devicegw.NewSource(devicegw.Options{
			BaseURL:       cfg.Ingest.DeviceGatewayBaseURL,
			TokenProvider: store,
			TokenEnv:      cfg.Credentials.DeviceGatewayTokenEnv,
			Timeout:       timeout,
			MaxRetries:    cfg.Ingest.MaxRetries,
			MaxBodyBytes:  httpclient.DefaultMaxBodyBytes,
			PageSize:      cfg.Ingest.PageSize,
		}, codes)
		col, err := src.Collect(ctx, sink, window)
		if err != nil {
			return fmt.Errorf("设备采集取数失败: %w", err)
		}
		fmt.Printf("  事实行: %d 条 / 跳过 %d 行（指标码未登记 %d / 时间非法 %d / 数量非法 %d）\n",
			col.Stats.Facts, col.Stats.Skipped, col.Stats.Unmapped, col.Stats.BadTime, col.Stats.BadQty)
		fmt.Printf("  采样点: %d 个 / 窗口外 %d 个 / 翻页 %d 次 / 批数 %d\n",
			src.Stats().Points, src.Stats().OutOfWindow, src.Stats().Pages, col.Stats.Batches)
		for i, f := range col.Facts {
			if i >= 5 {
				fmt.Printf("  …… 另有 %d 条事实行\n", len(col.Facts)-i)
				break
			}
			fmt.Printf("  %s %s %s 值 %.2f 证据 %s\n",
				f.EntityKey, f.Metric, f.TS.Format(time.RFC3339), f.Value, f.RowRef.String())
		}
	}

	// HIS 检查台次这一路：只读视图优先，视图不可用时回退聚合计数接口。
	if *source == "his" || *source == "all" {
		fmt.Printf("HIS 检查台次: 视图 %s（驱动 %s）/ 接口 %s\n",
			cfg.Ingest.HISView, cfg.Ingest.HISSQLDriver, cfg.Ingest.HISBaseURL)
		src := his.NewSource(his.Options{
			SQL: his.SQLOptions{
				Driver:        cfg.Ingest.HISSQLDriver,
				DSN:           cfg.Ingest.HISDSN,
				View:          cfg.Ingest.HISView,
				TokenProvider: store,
				TokenEnv:      cfg.Credentials.HISTokenEnv,
				Timeout:       timeout,
				MaxRetries:    cfg.Ingest.MaxRetries,
				Columns:       his.DefaultColumnMap(),
				Devices:       splitCodes(*devices),
			},
			HTTP: his.HTTPOptions{
				BaseURL:       cfg.Ingest.HISBaseURL,
				TokenProvider: store,
				TokenEnv:      cfg.Credentials.HISTokenEnv,
				Timeout:       timeout,
				MaxRetries:    cfg.Ingest.MaxRetries,
				MaxBodyBytes:  httpclient.DefaultMaxBodyBytes,
				PageSize:      cfg.Ingest.PageSize,
				Devices:       splitCodes(*devices),
			},
		})
		col, err := src.Collect(ctx, sink, window)
		if err != nil {
			return fmt.Errorf("HIS 检查台次取数失败: %w", err)
		}
		stats := src.Stats()
		fmt.Printf("  生效取法: %s / 事实行 %d 条 / 跳过 %d 行（时间非法 %d / 数量非法 %d）\n",
			stats.Mode, col.Stats.Facts, col.Stats.Skipped, col.Stats.BadTime, col.Stats.BadQty)
		fmt.Printf("  计数为空的行 %d（不当 0 处理）/ 窗口外 %d 行 / 翻页 %d 次\n",
			stats.NullCounts, stats.OutOfWindow, stats.Pages)
		if stats.Fallback {
			fmt.Printf("  已从只读视图回退：%s\n", stats.FallbackReason)
		}
		for i, f := range col.Facts {
			if i >= 5 {
				fmt.Printf("  …… 另有 %d 条事实行\n", len(col.Facts)-i)
				break
			}
			fmt.Printf("  %s %s %s 值 %.2f 证据 %s\n",
				f.EntityKey, f.Metric, f.TS.Format(time.RFC3339), f.Value, f.RowRef.String())
		}
	}
	if q != nil {
		st := q.Stats()
		fmt.Printf("写入队列: 受理 %d 条（内存 %d 条 / 落盘 %d 条、%d 个文件）/ 队列满拒收 %d 批 %d 条\n",
			st.Pushed, st.InMemory, st.Spilled, st.SpillFiles, st.RejectedBatches, st.RejectedRows)
	}
	return nil
}

// splitCodes 拆逗号分隔的设备编号。
func splitCodes(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
