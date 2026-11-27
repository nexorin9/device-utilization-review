package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"strings"
	"time"

	"device-utilization-review/internal/entity"
)

// bindrate 子命令：算绑定率、按日落快照、与历史快照对比。
//
// 绑定率是这套判定口径的覆盖面指标 —— 绑定成功率低，闲置结论就只覆盖了
// 全院设备的一小部分，判定清单看着干净其实代表性不足。设备科据此判断
// 这套口径能不能用，也据此决定下一步是补映射还是停用某家厂商的数据。
//
// 两个分母，分开标注，绝不混用：
//
//	设备口径分母 = 台账在册且未注销的设备数（绑定成功率用它）；
//	行口径分母   = 参与绑定的流水行数（歧义率 / 拒收率 / 待绑定率用它）。
//
// 输出里每个比率都带自己的分母 —— 只给一个 92%，读者猜不出说的是 92% 的
// 设备还是 92% 的行。

func runBindRate(args []string) error {
	fs := flag.NewFlagSet("bindrate", flag.ContinueOnError)
	samples := fs.String("samples", "tests/samples", "样例/投递目录")
	ledgerFile := fs.String("ledger", ledgerFileName, "资产台账导出文件名（相对 --samples）")
	rosterFile := fs.String("roster", rosterFileName, "厂商设备名录文件名（相对 --samples），缺省不启用")
	mappingFile := fs.String("mapping", "", "显式映射表路径（CSV：厂商设备编号,资产编号），缺省不启用")
	adjudicationsFile := fs.String("adjudications", "", "裁决记录文件路径（JSON；读入历史裁决）")
	snapshotDir := fs.String("snapshot-dir", "", "绑定率快照目录（给了就按日落一份快照）")
	date := fs.String("date", "", "快照日期 YYYY-MM-DD（缺省取今天）")
	compareWith := fs.String("compare-with", "", "对比日期 YYYY-MM-DD（与该日快照比，看这周有没有上来）")
	from := fs.String("from", "", "时间窗起点（YYYY-MM-DD 或 RFC3339），缺省不限定")
	to := fs.String("to", "", "时间窗终点（YYYY-MM-DD 或 RFC3339），缺省不限定")
	asJSON := fs.Bool("json", false, "以 JSON 输出（机器可读）")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, err := loadBindingContext(*samples, *ledgerFile, *rosterFile, *mappingFile, *adjudicationsFile)
	if err != nil {
		return err
	}

	rep := entity.BuildBindingRateReport(ctx.Ledger, ctx.Built.Outcomes)

	// 时间窗口径：窗外的行不计入这次绑定率。窗口给了才筛。
	windowFrom, windowTo, err := parseBindingRateWindow(*from, *to)
	if err != nil {
		return err
	}
	windowed := false
	if !windowFrom.IsZero() || !windowTo.IsZero() {
		rep.Overall = rep.Window(windowFrom, windowTo)
		windowed = true
	}

	snapshotDate := *date
	if snapshotDate == "" {
		snapshotDate = time.Now().UTC().Format("2006-01-02")
	}
	if _, err := time.Parse("2006-01-02", snapshotDate); err != nil {
		return fmt.Errorf("快照日期 %q 不是 YYYY-MM-DD", snapshotDate)
	}

	// 快照：给了目录就落一份。不给目录时只算不落 —— 免得随手跑一次命令
	// 就把设备科的快照目录写脏。
	var store *entity.SnapshotStore
	var snapPath string
	if *snapshotDir != "" {
		store = entity.NewSnapshotStore(*snapshotDir)
		snap := entity.SnapshotOf(rep, snapshotDate, time.Now().UTC())
		if err := store.Save(snap); err != nil {
			return err
		}
		snapPath = store.Path(snapshotDate)
	}

	var delta entity.BindingRateDelta
	var deltaErr error
	if *compareWith != "" {
		if store == nil {
			return fmt.Errorf("要比对历史快照就得给 --snapshot-dir")
		}
		if _, err := time.Parse("2006-01-02", *compareWith); err != nil {
			return fmt.Errorf("对比日期 %q 不是 YYYY-MM-DD", *compareWith)
		}
		delta, deltaErr = store.Compare(*compareWith, snapshotDate)
		if deltaErr != nil {
			return deltaErr
		}
	}

	if *asJSON {
		out := map[string]any{
			"date":                     snapshotDate,
			"windowed":                 windowed,
			"ledger_devices":           rep.LedgerDevices,
			"retired_devices":          rep.RetiredDevices,
			"rate":                     rep.Overall,
			"by_source":                rep.BySource,
			"by_device_key":            rep.ByDeviceKey,
			"uncovered":                rep.UncoveredDevices(),
			"device_denominator_label": entity.DenominatorDeviceLabel,
			"row_denominator_label":    entity.DenominatorRowLabel,
		}
		if snapPath != "" {
			out["snapshot"] = snapPath
		}
		if *compareWith != "" {
			out["delta"] = delta
		}
		data, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			return fmt.Errorf("序列化绑定率: %w", err)
		}
		fmt.Println(string(data))
		return nil
	}

	printBindingRate(rep, ctx, *samples, snapshotDate, windowed, windowFrom, windowTo, snapPath, *compareWith, delta, store)
	return nil
}

// parseBindingRateWindow 解析时间窗参数。空串表示不限定。
func parseBindingRateWindow(from, to string) (time.Time, time.Time, error) {
	var f, t time.Time
	var err error
	if strings.TrimSpace(from) != "" {
		f, err = parseEvalTime(from)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("时间窗起点: %w", err)
		}
	}
	if strings.TrimSpace(to) != "" {
		t, err = parseEvalTime(to)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("时间窗终点: %w", err)
		}
	}
	if !f.IsZero() && !t.IsZero() && t.Before(f) {
		return time.Time{}, time.Time{}, fmt.Errorf("时间窗终点 %s 早于起点 %s", to, from)
	}
	return f, t, nil
}

// printBindingRate 打印绑定率体检表。
func printBindingRate(rep entity.BindingRateReport, ctx *bindingContext, samples, date string,
	windowed bool, from, to time.Time, snapPath, compareWith string,
	delta entity.BindingRateDelta, store *entity.SnapshotStore) {

	rate := rep.Overall
	fmt.Printf("读取目录: %s\n", samples)
	fmt.Printf("绑定率日期: %s\n", date)
	if windowed {
		fmt.Printf("时间窗: %s ~ %s（窗外流水不计入）\n",
			from.Format("2006-01-02 15:04"), to.Format("2006-01-02 15:04"))
	}
	fmt.Printf("台账在册设备: %d 台（其中已注销 %d 台，不计入设备口径分母）\n",
		rep.LedgerDevices, rep.RetiredDevices)

	// 两个分母分别标注 —— 这是本命令最要紧的一句。
	fmt.Printf("分母: 设备口径 %d（%s）｜行口径 %d（%s）\n",
		rate.DeviceDenominator, entity.DenominatorDeviceLabel,
		rate.RowDenominator, entity.DenominatorRowLabel)

	fmt.Printf("绑定成功率: %.2f%%（%d/%d 台设备）\n",
		rate.BindRate*100, rate.Counts.Bound.Devices, rate.DeviceDenominator)
	fmt.Printf("歧义率:     %.2f%%（%d/%d 行，待人工裁决）\n",
		rate.AmbiguousRate*100, rate.Counts.Ambiguous.Rows, rate.RowDenominator)
	fmt.Printf("拒收率:     %.2f%%（%d/%d 行，命中 0 条候选）\n",
		rate.RejectRate*100, rate.Counts.Rejected.Rows, rate.RowDenominator)
	fmt.Printf("待绑定:     %d 个厂商编号 / %d 行（等人工确认；与拒收同一批行的队列视角）\n",
		rate.Counts.Pending.Codes, rate.Counts.Pending.Rows)
	if rate.Counts.Invalid.Rows > 0 {
		fmt.Printf("无效绑定:   %d 行 / %d 个编号（命中的设备已注销）\n",
			rate.Counts.Invalid.Rows, rate.Counts.Invalid.Codes)
	}

	if len(rep.BySource) > 0 {
		fmt.Println("按来源拆分:")
		for _, s := range rep.BySource {
			fmt.Printf("  %s：%d 行 / 成功 %d / 歧义 %d / 拒收 %d / 绑定设备 %d 台 / 歧义率 %.2f%% / 拒收率 %.2f%%\n",
				s.Source, s.RowDenominator, s.Counts.Bound.Rows, s.Counts.Ambiguous.Rows,
				s.Counts.Rejected.Rows, s.BoundDevices, s.AmbiguousRate*100, s.RejectRate*100)
		}
	}

	uncovered := rep.UncoveredDevices()
	if len(uncovered) > 0 {
		fmt.Println("覆盖缺口（一条流水都没绑上的在册设备）:")
		for _, d := range uncovered {
			fmt.Printf("  %s：0 行\n", d.AssetNo)
		}
	}

	if snapPath != "" {
		fmt.Printf("快照: %s\n", snapPath)
	}
	if compareWith != "" {
		fmt.Printf("对比 %s → %s：绑定成功率 %+.2f 个百分点 / 已绑定设备 %+d 台 / 拒收编号 %+d 个 / 歧义编号 %+d 个\n",
			compareWith, date, delta.BindRateDelta*100, delta.BoundDevicesDelta,
			delta.RejectedCodesDelta, delta.AmbiguousCodesDelta)
	}
	if store != nil {
		dates, err := store.List()
		if err == nil && len(dates) > 0 {
			fmt.Printf("历史快照: %s\n", strings.Join(dates, ", "))
		}
	}
}
