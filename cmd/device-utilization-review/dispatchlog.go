package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"device-utilization-review/internal/dispatch"
)

// defaultDispatchLogPath 派单台账默认路径。
const defaultDispatchLogPath = "data/dispatch/dispatch-log.json"

// defaultConflictQueuePath 键冲突队列默认路径。
const defaultConflictQueuePath = "data/dispatch/conflicts.json"

// runDispatchLog 查派单台账与键冲突队列。
//
// 这条命令回答的是设备科最常问的两句：
//
//	「这台设备这一期派过单没有？工单号是多少？」
//	「昨天那条口径冲突，最后是怎么裁的？」
//
// 派单台账是「哪些单真的派出去了」的唯一凭据 —— 界面上那张命中项清单
// 随时可以重算，**派过单没有**只有台账知道。所以它要能离线查：服务没起
// 起来、机器重启之后，人也得能查到「那张单到底派出去了没」。
func runDispatchLog(args []string) error {
	fs := flag.NewFlagSet("dispatch-log", flag.ContinueOnError)
	logPath := fs.String("log", defaultDispatchLogPath, "派单台账路径（JSON）")
	conflictsPath := fs.String("conflicts", "", "键冲突队列路径（JSON）；给了就列出待裁决的冲突")
	device := fs.String("device", "", "厂商侧设备编号（与 --rule / --window-start / --window-end 一起用，按幂等键查）")
	rule := fs.String("rule", "", "规则 id")
	windowStart := fs.String("window-start", "", "近期窗口起（YYYY-MM-DD）")
	windowEnd := fs.String("window-end", "", "近期窗口止（YYYY-MM-DD）")
	all := fs.Bool("all", false, "列出全部派单记录")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx := context.Background()
	log := dispatch.NewFileLogStore(*logPath)

	// 冲突队列：单独一条线，与查记录互不影响。
	if strings.TrimSpace(*conflictsPath) != "" {
		if err := printConflicts(ctx, *conflictsPath); err != nil {
			return err
		}
		if !*all && strings.TrimSpace(*device) == "" {
			return nil
		}
	}

	switch {
	case *all:
		return printAllDispatchRecords(ctx, log)
	case strings.TrimSpace(*device) != "":
		return printOneDispatchRecord(ctx, log, *device, *rule, *windowStart, *windowEnd)
	default:
		return errors.New("要给 --device（连同 --rule / --window-start / --window-end）按幂等键查，或给 --all 列全部记录")
	}
}

// printOneDispatchRecord 按幂等键查一条派单记录。
func printOneDispatchRecord(ctx context.Context, log *dispatch.FileLogStore,
	device, rule, windowStart, windowEnd string) error {

	key, err := dispatch.IdempotencyKey(dispatch.KeyInput{
		DeviceCode:  device,
		RuleID:      rule,
		WindowStart: windowStart,
		WindowEnd:   windowEnd,
	})
	if err != nil {
		return err
	}
	rec, found, err := log.Lookup(ctx, key)
	if err != nil {
		return err
	}
	fmt.Printf("派单台账: %s\n", log.Path())
	fmt.Printf("幂等键: %s\n", key)
	if !found {
		fmt.Println("查无记录: 这台设备在这个窗口上还没有派过单")
		return nil
	}
	printDispatchRecord(rec)
	return nil
}

// printAllDispatchRecords 列全部派单记录。
func printAllDispatchRecords(ctx context.Context, log *dispatch.FileLogStore) error {
	recs, err := log.List(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("派单台账: %s\n", log.Path())
	if len(recs) == 0 {
		fmt.Println("（还没有派过单）")
		return nil
	}
	fmt.Printf("%-16s %-14s %-11s %-20s %-8s %s\n", "设备", "规则", "状态", "工单号", "重试", "窗口")
	for _, r := range recs {
		fmt.Printf("%-16s %-14s %-11s %-20s %-8d %s~%s\n",
			r.DeviceCode, r.RuleID, r.Status, orDash(r.TicketNo), r.RetryCount, r.WindowStart, r.WindowEnd)
	}
	pending := 0
	for _, r := range recs {
		if !r.Dispatched() {
			pending++
		}
	}
	fmt.Printf("合计: %d 条（已派 %d 条 / 未拿到工单号 %d 条）\n",
		len(recs), len(recs)-pending, pending)
	return nil
}

// printDispatchRecord 打印一条派单记录。
func printDispatchRecord(r dispatch.Record) {
	fmt.Printf("状态: %s\n", dispatchStatusText(r.Status))
	fmt.Printf("工单号: %s\n", orDash(r.TicketNo))
	fmt.Printf("设备: %s（资产 %s）\n", r.DeviceCode, orDash(r.AssetNo))
	fmt.Printf("规则: %s（规则集 %s）\n", r.RuleID, orDash(r.RuleSetVersion))
	fmt.Printf("窗口: %s ~ %s\n", r.WindowStart, r.WindowEnd)
	fmt.Printf("首次派单: %s\n", formatDispatchTime(r.FirstDispatchAt))
	fmt.Printf("最近尝试: %s\n", formatDispatchTime(r.LastAttemptAt))
	fmt.Printf("重试次数: %d\n", r.RetryCount)
	fmt.Printf("确认人: %s\n", orDash(r.ConfirmedBy))
	if r.LastError != "" {
		fmt.Printf("最近失败: %s\n", r.LastError)
	}
}

// printConflicts 列键冲突队列。
func printConflicts(ctx context.Context, path string) error {
	q := dispatch.NewConflictQueue(path)
	conflicts, err := q.List(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("键冲突队列: %s\n", path)
	if len(conflicts) == 0 {
		fmt.Println("（没有键冲突）")
		return nil
	}
	pending := 0
	for _, c := range conflicts {
		if c.Status == dispatch.ConflictPending {
			pending++
		}
	}
	fmt.Printf("合计: %d 条（待裁决 %d 条）\n", len(conflicts), pending)
	for i, c := range conflicts {
		state := "待裁决"
		if c.Status == dispatch.ConflictResolved {
			state = fmt.Sprintf("已裁决（%s，%s）", c.ResolvedBy, formatDispatchTime(c.ResolvedAt))
		}
		fmt.Printf("冲突 %d｜幂等键 %s｜%s｜%s\n", i+1, c.IdempotencyKey, conflictKindText(c.KindOf()), state)
		if c.KindOf() == dispatch.ConflictKindAssetWriteConflict {
			// 台账写回冲突：两个状态并排摆出来 —— 一眼看得出「我以为是闲置、
			// 那边已经是返修」。
			fmt.Printf("  资产: %s\n", orDash(c.AssetNo))
			fmt.Printf("  本地期望状态: %s\n", orDash(c.ExpectedStatus))
			fmt.Printf("  远端当前状态: %s\n", orDash(c.RemoteStatus))
		} else {
			fmt.Printf("  既有: 工单 %s｜规则集 %s｜窗口 %s~%s\n",
				orDash(c.Existing.TicketNo), orDash(c.Existing.RuleSetVersion),
				c.Existing.WindowStart, c.Existing.WindowEnd)
			fmt.Printf("  新来: %s\n", c.IncomingSummary)
		}
		if c.UpstreamReason != "" {
			fmt.Printf("  上游原话: %s\n", c.UpstreamReason)
		}
		if c.ResolutionNote != "" {
			fmt.Printf("  裁决理由: %s\n", c.ResolutionNote)
		}
	}
	return nil
}

// conflictKindText 冲突种类的中文说法。
//
// 三类冲突要分开看：键冲突是「同一把钥匙开了两把锁」（口径变了），
// 工单被拒是「上游不收这张单」（内容或规则对不上），台账写回冲突是
// 「别人先改了台账」（两个状态对不上）。处置办法不一样。
func conflictKindText(kind string) string {
	switch kind {
	case dispatch.ConflictKindRejected:
		return "上游拒绝了这张工单"
	case dispatch.ConflictKindAssetWriteConflict:
		return "台账被他人改动（本地期望状态与远端当前状态对不上）"
	default:
		return "同一把幂等键上内容不同"
	}
}

// dispatchStatusText 派单状态的中文说法。
func dispatchStatusText(status string) string {
	switch status {
	case dispatch.StatusDispatched:
		return "已派单（工单号已取回）"
	case dispatch.StatusPending:
		return "已占位待外呼（还没拿到工单号）"
	case dispatch.StatusFailed:
		return "外呼失败（可重试）"
	case "":
		return "（未登记）"
	default:
		return status
	}
}

// formatDispatchTime 统一时间格式：YYYY-MM-DD HH:mm。
func formatDispatchTime(t time.Time) string {
	if t.IsZero() {
		return "（无）"
	}
	return t.UTC().Format("2006-01-02 15:04")
}

// orDash 空串给个占位符：表格里空着看不出来。
func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}
