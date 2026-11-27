package main

// 滚动中位数基线（rolling_median）的命令行入口，与基线口径档案的读取。
//
// 为什么滚动中位数要单独一个算法：自身同期只比一段，同类设备同期比的是
// 横截面 —— 两者都比完后还剩一个盲区：一台设备的历史里有一段特别高
// （集中体检、设备升级后的密集使用），自身同期刚好撞上那段，基线被抬起来，
// 「比掉三成」永远不成立。滚动中位数取近 N 段等长窗口的中位数，抬不动。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"device-utilization-review/internal/baseline"
	"device-utilization-review/internal/errcode"
	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/store"
)

// rollingReport 滚动中位数基线的输出（--json 时打印）。
type rollingReport struct {
	// Algorithm 算法名。
	Algorithm string `json:"algorithm"`
	// Denominator 分母口径。
	Denominator string `json:"denominator"`
	// Alignment 对齐方式。
	Alignment string `json:"alignment"`
	// WindowDays 近期窗口天数。
	WindowDays int `json:"window_days"`
	// WindowCount 取近几段等长窗口。
	WindowCount int `json:"window_count"`
	// Threshold 阈值比例。
	Threshold float64 `json:"threshold"`
	// Devices 逐设备的基线。
	Devices []rollingDevice `json:"devices"`
}

// rollingDevice 一台设备的滚动中位数基线结果。
type rollingDevice struct {
	// AssetNo 权威实体键。
	AssetNo string `json:"asset_no"`
	// DeviceCode 厂商侧设备编号（回显用）。
	DeviceCode string `json:"device_code,omitempty"`
	// Usable 基线能不能用。
	Usable bool `json:"usable"`
	// Reason 不可用或降级的原因。
	Reason string `json:"reason"`
	// Basis 依据句。
	Basis string `json:"basis"`
	// BaselineDailyAvg 滚动中位数基线日均。
	BaselineDailyAvg float64 `json:"baseline_daily_avg"`
	// RecentAvg 近期日均。
	RecentAvg float64 `json:"recent_avg"`
	// ThresholdLine 阈值线。
	ThresholdLine float64 `json:"threshold_line"`
	// RecentWindow 近期窗口。
	RecentWindow string `json:"recent_window"`
	// UsedWindows 参与中位数的窗口段数。
	UsedWindows int `json:"used_windows"`
	// Windows 逐段窗口明细。
	Windows []rollingWindow `json:"windows"`
}

// rollingWindow 一段窗口的明细。
type rollingWindow struct {
	// Window 窗口范围。
	Window string `json:"window"`
	// DailyAvg 该段日均。
	DailyAvg float64 `json:"daily_avg"`
	// ValidDays 有采样的天数。
	ValidDays int `json:"valid_days"`
	// NaturalDays 窗口自然天数。
	NaturalDays int `json:"natural_days"`
	// Usable 有没有资格参与中位数。
	Usable bool `json:"usable"`
	// Reason 不参与的原因。
	Reason string `json:"reason,omitempty"`
}

// loadBaselineSelection 读口径档案里的那一版口径。
//
// 没给 --archive 就返回 nil（不读档案）；给了但档案里没有生效版本，
// 直接报「口径未选定」—— 指着档案却拿不出生效版本，说明设备科还没选过。
func loadBaselineSelection(opts baselineOptions, setFlags map[string]bool) (*baseline.Selection, error) {
	_ = setFlags
	dir := strings.TrimSpace(opts.archive)
	if dir == "" {
		return nil, nil
	}
	arch := baseline.NewSelectionArchive(dir)
	if err := arch.Load(); err != nil {
		return nil, err
	}
	if v := strings.TrimSpace(opts.selectionVersion); v != "" {
		sel, err := arch.Version(v)
		if err != nil {
			return nil, errcode.New(errcode.CodeRuleSetBaselineVersionUnknown, "baseline", "", err.Error())
		}
		return sel, nil
	}
	sel, ok := arch.Current()
	if !ok {
		return nil, errBaselineNotSelected(
			fmt.Sprintf("口径档案 %s 里没有生效的口径版本：闲置规则不启用 —— 须设备科书面选定后用 select-baseline 登记并生效", dir))
	}
	return sel, nil
}

// loadBaselineFacts 取事实行（现算路径从厂商投递目录来，落库路径从事实库来）。
func loadBaselineFacts(opts baselineOptions, req baseline.Request) ([]ingest.FactRow, map[string][]string, error) {
	if strings.TrimSpace(opts.storeDir) != "" {
		backend := opts.backend
		if backend == "" {
			backend = store.BackendSQLite
		}
		st, err := store.Open(backend, store.Options{Dir: opts.storeDir, ShardDays: 1})
		if err != nil {
			return nil, nil, err
		}
		defer st.Close()
		all, err := st.Query(context.Background(), store.Query{Metric: req.Metric})
		if err != nil {
			return nil, nil, err
		}
		var facts []ingest.FactRow
		for _, f := range all {
			if req.Source == "" || f.Source == req.Source {
				facts = append(facts, f)
			}
		}
		return facts, nil, nil
	}
	bindCtx, err := loadBindingContext(opts.samples, ledgerFileName, rosterFileName, "", "")
	if err != nil {
		return nil, nil, err
	}
	return bindCtx.Built.Facts, bindCtx.Built.CodesByAsset, nil
}

// runRollingBaseline 算滚动中位数基线。
func runRollingBaseline(opts baselineOptions, req baseline.Request) error {
	facts, codes, err := loadBaselineFacts(opts, req)
	if err != nil {
		return err
	}
	if len(facts) == 0 {
		return fmt.Errorf("没有事实行，算不出滚动中位数基线")
	}
	calc := baseline.RollingOptions{
		Options: baseline.Options{
			Metric:        req.Metric,
			Source:        req.Source,
			WindowDays:    req.WindowDays,
			Denominator:   req.Denominator,
			Alignment:     req.Alignment,
			MinSampleDays: req.MinSampleDays,
			MaxGapDays:    req.MaxGapDays,
			Threshold:     req.Threshold,
			EvalTime:      req.EvalTime,
		},
		WindowCount: opts.windowCount,
	}
	results := baseline.ComputeRollingAll(facts, calc)
	if req.EntityKey != "" {
		results = filterRollingByAsset(results, req.EntityKey)
	}
	if len(results) == 0 {
		return fmt.Errorf("没有匹配到设备 %s 的流水", req.EntityKey)
	}
	for i := range results {
		results[i].DeviceCode = primaryVendorCode(codes[results[i].AssetNo])
	}

	rep := rollingReport{
		Algorithm:   baseline.AlgorithmRollingMedian,
		Denominator: string(req.Denominator),
		Alignment:   string(req.Alignment),
		WindowDays:  req.WindowDays,
		WindowCount: opts.windowCount,
		Threshold:   req.Threshold,
	}
	for _, r := range results {
		d := rollingDevice{
			AssetNo:          r.AssetNo,
			DeviceCode:       r.DeviceCode,
			Usable:           r.Usable,
			Reason:           r.Reason,
			Basis:            r.Basis(),
			BaselineDailyAvg: r.BaselineDailyAvg,
			RecentAvg:        r.RecentAvg,
			ThresholdLine:    r.ThresholdLine,
			RecentWindow:     r.Recent.Window.String(),
			UsedWindows:      r.UsedWindows,
		}
		for _, w := range r.Windows {
			d.Windows = append(d.Windows, rollingWindow{
				Window:      w.Window.String(),
				DailyAvg:    w.DailyAvg,
				ValidDays:   w.ValidDays,
				NaturalDays: w.NaturalDays,
				Usable:      w.Usable,
				Reason:      w.Reason,
			})
		}
		rep.Devices = append(rep.Devices, d)
	}

	if opts.jsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	printRolling(rep)
	return nil
}

// filterRollingByAsset 按资产编号过滤结果。
func filterRollingByAsset(results []baseline.RollingResult, asset string) []baseline.RollingResult {
	out := make([]baseline.RollingResult, 0, 1)
	for _, r := range results {
		if r.AssetNo == asset {
			out = append(out, r)
		}
	}
	return out
}

// printRolling 打印滚动中位数基线表。
func printRolling(rep rollingReport) {
	fmt.Printf("基线算法: %s（滚动中位数）｜ 近 %d 段 %d 天窗口 ｜ 对齐 %s ｜ 分母 %s ｜ 阈值 %.4g\n",
		rep.Algorithm, rep.WindowCount, rep.WindowDays, rep.Alignment, rep.Denominator, rep.Threshold)
	fmt.Printf("共 %d 台设备\n\n", len(rep.Devices))
	usable := 0
	for _, d := range rep.Devices {
		if d.Usable {
			usable++
		}
	}
	fmt.Printf("基线可用 %d 台 / 不可用 %d 台\n\n", usable, len(rep.Devices)-usable)

	for _, d := range rep.Devices {
		name := d.AssetNo
		if d.DeviceCode != "" {
			name = fmt.Sprintf("%s（%s）", d.AssetNo, d.DeviceCode)
		}
		if !d.Usable {
			fmt.Printf("  %s：基线不可用 —— %s\n", name, d.Reason)
			continue
		}
		fmt.Printf("  %s：滚动中位数基线日均 %.2f ｜ 近期日均 %.2f ｜ 阈值线 %.2f\n",
			name, d.BaselineDailyAvg, d.RecentAvg, d.ThresholdLine)
		fmt.Printf("    近期窗口 %s（参与中位数 %d 段）\n", d.RecentWindow, d.UsedWindows)
		for _, w := range d.Windows {
			if w.Usable {
				fmt.Printf("    窗口 %s 日均 %.2f（有效采样 %d/%d 天）\n", w.Window, w.DailyAvg, w.ValidDays, w.NaturalDays)
				continue
			}
			fmt.Printf("    窗口 %s 不参与：%s\n", w.Window, w.Reason)
		}
	}
}
