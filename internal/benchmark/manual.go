// Package benchmark 把「人工拼表 vs 本产品」测成可复现的数字。
//
// 本文件是**人工基线**：照着设备科现在的做法一步步模拟，并把每一步的耗时
// 折算成秒。模拟的是「现有做法」，不是「理想做法」—— 理想做法当然快，
// 但拿理想做法当基线，这笔账就是自己给自己做平的。
//
// 人工基线的现有做法（八步，一步不多）：
//
//	S1 按设备编号在流水表里筛选，定位本台设备的行区间
//	S2 逐行核对日期与数量，把异常行剔掉
//	S3 汇总近 30 天用量，除以 30 得近期日均
//	S4 汇总上 30 天用量，除以 30 得基线日均
//	S5 近期日均与「基线 × 阈值」比较，打标「闲置 / 正常」
//	S6 与台账表比设备编号，对不上就人工查型号、科室、UDI
//	S7 写进《设备使用情况与闲置设备清单》草表
//	S8 口径一改（阈值或基线算法），整表重做一遍
//
// 现有做法**不做**的三件事，各有理由，理由写在这里，设备科可以直接反驳：
//
//	① 不查数据完备度 —— 从流水导出里看不出「应该有却没有」。除非另有一份
//	   设备侧应有台次，现有做法没有这份数据。
//	② 不按台账状态过滤 —— 台账状态字段常年不更新（返修、调拨常挂着旧值），
//	   设备科的做法是不按它过滤。**这一条是假设，须由设备科确认**。
//	③ 不算新装观察期 —— 观察期要与评估时点做日期差，现有流程里没有这个
//	   时点概念。
//
// 这三件事正是本产品多出来的能力。benchmark 的任务不是证明「人比机器慢」，
// 而是把「慢多少」和「差在哪几台」测出来。
//
// 耗时是**成本模型推算值**，不是现场实测工时。模型参数在 ManualCostModel
// 里声明，报告里逐项列出并做敏感度分析：设备科若认为参数不对，改参数
// 重跑即可。
package benchmark

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/normalize"
)

// 人工口径的处置结论。
const (
	// ManualIdle 人工判为闲置。
	ManualIdle = "idle"
	// ManualNotIdle 人工判为使用强度正常。
	ManualNotIdle = "not_idle"
	// ManualUnresolved 人工判不出：编号与台账对不上。
	ManualUnresolved = "unresolved"
	// ManualNoBaseline 人工判不出：没有上一段可比（基线为零）。
	ManualNoBaseline = "no_baseline"
	// ManualIncomplete 人工判不出：数据不全（仅在启用完备度检查时出现）。
	ManualIncomplete = "incomplete"
	// ManualExcluded 人工排除：按台账状态或观察期排除（仅在启用对应检查时出现）。
	ManualExcluded = "excluded"
)

// ManualCostModel 人工拼表路径的耗时模型参数。
//
// 三个参数都写成**可覆盖**：报告里的每个耗时数字都随这组参数走，设备科
// 不同意某个取值，改参数重跑即可，不必重写代码。
type ManualCostModel struct {
	// SecondsPerDevice 每台设备的固定开销：筛选定位、两次汇总、阈值比较、
	// 写清单草表（S1 / S3 / S4 / S5 / S7）。
	SecondsPerDevice float64
	// SecondsPerRow 每行流水的核对开销（S2）。
	SecondsPerRow float64
	// SecondsPerUnresolved 编号对不上台账时的人工查找开销（S6）：翻台账表、
	// 按型号与科室找候选、逐个比注册证号与 UDI。
	SecondsPerUnresolved float64
	// SecondsPerCompletenessCheck 查数据完备度的额外开销（每台）。
	//
	// 人工查完备度不是白得的：要在流水表里数一遍近期窗口有多少天有流水，
	// 还要跟设备侧的应有台次对一次账。这笔工时必须算进去 —— 否则「把口径
	// 做全」看起来不要钱，人就真的会以为人工做全套更划算。
	SecondsPerCompletenessCheck float64
	// SecondsPerStatusCheck 查台账状态的额外开销（每台）。
	SecondsPerStatusCheck float64
	// SecondsPerObservationCheck 算新装观察期的额外开销（每台）。
	SecondsPerObservationCheck float64
	// RerunFactor 口径变更后整表重做的耗时系数（相对首次拼表）。
	//
	// 默认 1.0 = 全量重做，是**保守上界**：改阈值在 Excel 里其实可以只改
	// 一列公式，但那一列公式本身也是逐台算出来的，而且改完还要重标清单。
	RerunFactor float64
}

// DefaultManualCostModel 返回默认的耗时模型参数。
//
// 这三个数值是**假设值**，报告里明写并做敏感度分析：
//
//	每台 45 秒 —— 按设备筛选定位 + 两次透视汇总 + 阈值比较 + 填清单，
//	              是「一个人在一张表上做一台机器」的经验量级；
//	每行 0.9 秒 —— 读一行日期、读一行数量、心里比一次异常；
//	对不上台账 120 秒 —— 翻台账表 + 按型号科室找候选 + 比注册证号与 UDI。
//
// 与「月末 2–3 小时」的量级是否对得上，看基准集跑出来的总秒数；
// 若设备科给的经验值不同，改这三个数重跑即可。
func DefaultManualCostModel() ManualCostModel {
	return ManualCostModel{
		SecondsPerDevice:            45,
		SecondsPerRow:               0.9,
		SecondsPerUnresolved:        120,
		SecondsPerCompletenessCheck: 10,
		SecondsPerStatusCheck:       8,
		SecondsPerObservationCheck:  12,
		RerunFactor:                 1.0,
	}
}

// ManualOptions 人工基线的口径参数。
type ManualOptions struct {
	// Cost 耗时模型参数。
	Cost ManualCostModel
	// Threshold 闲置阈值比例。
	Threshold float64
	// WindowDays 近期窗口天数（基线窗口与之等长、紧邻）。
	WindowDays int
	// MinCoverageDays 启用完备度检查时的最少有效天数。
	MinCoverageDays int
	// ObservationDays 启用观察期检查时的观察期天数。
	ObservationDays int
	// CheckCompleteness 是否查数据完备度（现有做法：不查）。
	CheckCompleteness bool
	// FilterLedgerStatus 是否按台账状态过滤（现有做法：不按）。
	FilterLedgerStatus bool
	// ApplyObservationPeriod 是否算新装观察期（现有做法：不算）。
	ApplyObservationPeriod bool
	// MatchAliasNormalized 是否按归一后的编号查表（现有做法：按字面查表）。
	MatchAliasNormalized bool
}

// DefaultManualOptions 返回「现有做法」档的人工基线口径。
func DefaultManualOptions() ManualOptions {
	return ManualOptions{
		Cost:            DefaultManualCostModel(),
		Threshold:       DefaultThreshold,
		WindowDays:      RecentDays,
		MinCoverageDays: 25,
		ObservationDays: 60,
	}
}

// ManualDevice 人工基线里一台设备的处置。
type ManualDevice struct {
	// VendorCode 厂商侧设备编号。
	VendorCode string
	// AssetNo 台账资产编号（对不上时为空）。
	AssetNo string
	// Outcome 处置结论。
	Outcome string
	// Reason 一句话说明为什么是这个结论。
	Reason string
	// RecentAvg 近期日均。
	RecentAvg float64
	// BaselineAvg 基线日均。
	BaselineAvg float64
	// Rows 本台设备的流水行数（含脏行）。
	Rows int
	// KeptRows 人工核对后保留的行数。
	KeptRows int
	// SkippedRows 人工核对后剔掉的行数。
	SkippedRows int
	// CoveredDays 近期窗口里有流水的天数。
	CoveredDays int
	// Seconds 这台设备耗掉的秒数。
	Seconds float64
}

// ManualResult 人工基线跑完一遍的结果。
type ManualResult struct {
	// Devices 逐台处置（按厂商编号排序）。
	Devices []ManualDevice
	// TotalSeconds 总耗时（秒）。
	TotalSeconds float64
	// TotalRows 看过的流水行数。
	TotalRows int
	// KeptRows 核对后保留的行数。
	KeptRows int
	// SkippedRows 核对后剔掉的行数。
	SkippedRows int
	// EvalDay 评估时点（数据的最大日期）。
	EvalDay time.Time
	// WindowStart 近期窗口起。
	WindowStart string
	// WindowEnd 近期窗口止。
	WindowEnd string
	// IdleCount 判为闲置的台数。
	IdleCount int
	// NotIdleCount 判为使用强度正常的台数。
	NotIdleCount int
	// UnresolvedCount 判不出的台数（编号对不上 + 没有上一段可比）。
	UnresolvedCount int
	// UnresolvedCodes 编号与台账对不上的台数（Excel 按字面查表查不到）。
	UnresolvedCodes int
	// NoBaselineCodes 没有上一段可比、判不出基线的台数。
	NoBaselineCodes int
	// ExcludedCount 按状态或观察期排除的台数。
	ExcludedCount int
}

// manualRow 人工核对后保留的一行。
type manualRow struct {
	ts  time.Time
	qty float64
}

// RunManual 跑一遍人工基线。
//
// samples 目录下要有 vendor_usage*.csv 与 asset_ledger.csv —— 与真实样例
// 同一套文件形态，所以同一份代码既能跑真实样例也能跑基准集。
func RunManual(samples string, opts ManualOptions) (*ManualResult, error) {
	if opts.WindowDays <= 0 {
		opts.WindowDays = RecentDays
	}
	files, err := ingest.DiscoverFiles(samples, "vendor_usage")
	if err != nil {
		return nil, fmt.Errorf("列厂商流水文件: %w", err)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("目录 %s 下没有匹配 vendor_usage*.csv 的厂商流水文件", samples)
	}

	// 按设备编号分组：人工就是在流水表上按编号筛选的，所以视角是
	// 「厂商编号」，不是「台账资产编号」。
	byCode := map[string][]ingest.CSVRecord{}
	order := []string{}
	var maxTS time.Time
	totalRows := 0
	orphanRows := 0 // 不属于任何一台设备、人工直接剔掉的行
	for _, path := range files {
		doc, err := ingest.ReadCSV(path, ingest.DefaultCSVOptions())
		if err != nil {
			return nil, fmt.Errorf("读厂商流水 %s: %w", path, err)
		}
		// 重复表头行在表里是看得见的 —— 人工翻到它会一眼丢开，但它占一次
		// 「看到一行要处理」的工夫，所以算进看过的行数。
		totalRows += doc.Stats.RepeatHeaderRows
		orphanRows += doc.Stats.RepeatHeaderRows
		for _, rec := range doc.Records {
			totalRows++
			if rec.Dirty {
				orphanRows++
				continue // 字段数就不对的一行，人工一眼就丢开，不占核对时间
			}
			code := strings.TrimSpace(rec.Fields[ingest.ColAssetNo])
			if code == "" {
				orphanRows++
				continue // 缺设备编号：这一行不属于任何一台设备，人工直接剔掉
			}
			if _, ok := byCode[code]; !ok {
				order = append(order, code)
			}
			byCode[code] = append(byCode[code], rec)
			if ts, err := normalize.ParseTimestamp(rec.Fields[ingest.ColCheckTime]); err == nil && ts.After(maxTS) {
				maxTS = ts
			}
		}
	}
	sort.Strings(order)
	if maxTS.IsZero() {
		return nil, fmt.Errorf("厂商流水里没有可用的时间")
	}
	evalDay := time.Date(maxTS.Year(), maxTS.Month(), maxTS.Day(), 0, 0, 0, 0, time.UTC)
	recentStart := evalDay.AddDate(0, 0, -(opts.WindowDays - 1))
	baselineEnd := evalDay.AddDate(0, 0, -opts.WindowDays)
	baselineStart := baselineEnd.AddDate(0, 0, -(opts.WindowDays - 1))

	// 台账：按厂商编号字面查表（Excel VLOOKUP 的语义）。
	ledger, err := loadManualLedger(samples, opts.MatchAliasNormalized)
	if err != nil {
		return nil, err
	}

	res := &ManualResult{
		EvalDay:     evalDay,
		WindowStart: recentStart.Format("2006-01-02"),
		WindowEnd:   evalDay.Format("2006-01-02"),
		TotalRows:   totalRows,
		SkippedRows: orphanRows,
	}
	// 孤儿行也在表里看得见：人工翻到它要处理一下，只是处理结果不是「某台设备
	// 的用量」。所以逐行核对的工时照算。
	res.TotalSeconds = opts.Cost.SecondsPerRow * float64(orphanRows)

	for _, code := range order {
		records := byCode[code]
		dev := ManualDevice{VendorCode: code, Rows: len(records)}
		dev.Seconds = opts.Cost.SecondsPerDevice + opts.Cost.SecondsPerRow*float64(len(records))

		// S2 逐行核对：时间或数量读不出来的行剔掉。
		kept := make([]manualRow, 0, len(records))
		for _, rec := range records {
			ts, err := normalize.ParseTimestamp(rec.Fields[ingest.ColCheckTime])
			if err != nil {
				dev.SkippedRows++
				continue
			}
			qty, err := normalize.ParseQuantity(rec.Fields[ingest.ColQuantity])
			if err != nil {
				dev.SkippedRows++
				continue
			}
			kept = append(kept, manualRow{ts: ts, qty: qty})
		}
		dev.KeptRows = len(kept)
		res.KeptRows += dev.KeptRows
		res.SkippedRows += dev.SkippedRows

		// S6 与台账表比编号：对不上就人工查型号、科室、UDI。
		//
		// 归一档里查询键也要归一 —— 只归一表里的别名不归一查询键，等于
		// 没归一（两边写法不同就是查不上）。
		lookupKey := code
		if opts.MatchAliasNormalized {
			lookupKey = normalizeCodeKey(code)
		}
		asset, found := ledger[lookupKey]
		if !found {
			dev.Outcome = ManualUnresolved
			dev.Reason = "厂商编号在台账表里按字面查不到，待人工核对"
			dev.Seconds += opts.Cost.SecondsPerUnresolved
			res.UnresolvedCount++
			res.UnresolvedCodes++
			res.Devices = append(res.Devices, dev)
			res.TotalSeconds += dev.Seconds
			continue
		}
		dev.AssetNo = asset.AssetNo

		// 台账状态与观察期（现有做法默认不做，开了才做）。
		//
		// 开了检查就要多花工时 —— 检查本身不是免费的。
		if opts.FilterLedgerStatus {
			dev.Seconds += opts.Cost.SecondsPerStatusCheck
			if reason, ok := manualStatusExclusion(asset.Status); ok {
				dev.Outcome = ManualExcluded
				dev.Reason = reason
				res.ExcludedCount++
				res.Devices = append(res.Devices, dev)
				res.TotalSeconds += dev.Seconds
				continue
			}
		}
		if opts.ApplyObservationPeriod && opts.ObservationDays > 0 {
			dev.Seconds += opts.Cost.SecondsPerObservationCheck
			if days, ok := manualObservedDays(asset, evalDay); ok && days < opts.ObservationDays {
				dev.Outcome = ManualExcluded
				dev.Reason = fmt.Sprintf("已观察 %d 天，未满观察期 %d 天", days, opts.ObservationDays)
				res.ExcludedCount++
				res.Devices = append(res.Devices, dev)
				res.TotalSeconds += dev.Seconds
				continue
			}
		}

		// S3 / S4 汇总近期与上一段的日均。
		var recentSum, baselineSum float64
		covered := map[string]bool{}
		for _, r := range kept {
			switch {
			case !r.ts.Before(recentStart) && !r.ts.After(evalDay):
				recentSum += r.qty
				covered[r.ts.Format("2006-01-02")] = true
			case !r.ts.Before(baselineStart) && !r.ts.After(baselineEnd):
				baselineSum += r.qty
			}
		}
		dev.RecentAvg = recentSum / float64(opts.WindowDays)
		dev.BaselineAvg = baselineSum / float64(opts.WindowDays)
		dev.CoveredDays = len(covered)

		// 完备度（现有做法不查）。
		if opts.CheckCompleteness {
			dev.Seconds += opts.Cost.SecondsPerCompletenessCheck
		}
		if opts.CheckCompleteness && dev.CoveredDays < opts.MinCoverageDays {
			dev.Outcome = ManualIncomplete
			dev.Reason = fmt.Sprintf("近期窗口只有 %d 天有流水，少于 %d 天", dev.CoveredDays, opts.MinCoverageDays)
			res.Devices = append(res.Devices, dev)
			res.TotalSeconds += dev.Seconds
			continue
		}

		// S5 阈值比较。没有上一段可比就判不出。
		if dev.BaselineAvg <= 0 {
			dev.Outcome = ManualNoBaseline
			dev.Reason = "上一段窗口没有流水，比不出基线"
			res.UnresolvedCount++
			res.NoBaselineCodes++
			res.Devices = append(res.Devices, dev)
			res.TotalSeconds += dev.Seconds
			continue
		}
		if dev.RecentAvg < dev.BaselineAvg*opts.Threshold {
			dev.Outcome = ManualIdle
			dev.Reason = fmt.Sprintf("近期日均 %.2f 低于阈值线 %.2f", dev.RecentAvg, dev.BaselineAvg*opts.Threshold)
			res.IdleCount++
		} else {
			dev.Outcome = ManualNotIdle
			dev.Reason = fmt.Sprintf("近期日均 %.2f 不低于阈值线 %.2f", dev.RecentAvg, dev.BaselineAvg*opts.Threshold)
			res.NotIdleCount++
		}
		res.Devices = append(res.Devices, dev)
		res.TotalSeconds += dev.Seconds
	}
	return res, nil
}

// loadManualLedger 读台账，建立「厂商编号 → 资产」的字面查表。
//
// normalized 为真时按归一后的编号查（空格、连字符、全角都算同一个号）——
// 那是本产品的做法，不是 Excel 的做法。
func loadManualLedger(samples string, normalized bool) (map[string]entity.Asset, error) {
	path := filepath.Join(samples, LedgerFileName)
	led, _, err := entity.LoadLedger(path, ingest.DefaultCSVOptions())
	if err != nil {
		return nil, fmt.Errorf("读资产台账 %s: %w", path, err)
	}
	out := map[string]entity.Asset{}
	for _, a := range led.Assets() {
		for _, alias := range a.Aliases {
			key := strings.TrimSpace(alias)
			if normalized {
				key = normalizeCodeKey(key)
			}
			if key == "" {
				continue
			}
			if _, dup := out[key]; !dup {
				out[key] = a
			}
		}
	}
	return out, nil
}

// normalizeCodeKey 编号归一：去空格与分隔符、全角转半角、字母转大写。
//
// 与产品内部用的是同一套规则（entity 包的编号归一），两边的差异只应来自
// 「查不查这张归一表」，不该来自两套不同的归一实现。
func normalizeCodeKey(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if r == ' ' || r == '-' || r == '_' || r == '.' || r == '\t' {
			continue
		}
		if r >= 0xFF01 && r <= 0xFF5E {
			r = r - 0xFEE0
		}
		b.WriteRune(toUpperRune(r))
	}
	return b.String()
}

// toUpperRune 大写化一个字符（ASCII 与 Latin-1 够用）。
func toUpperRune(r rune) rune {
	if r >= 'a' && r <= 'z' {
		return r - 'a' + 'A'
	}
	return r
}

// manualStatusExclusion 按台账状态排除（仅在启用状态过滤时调用）。
func manualStatusExclusion(raw string) (string, bool) {
	status, ok := entity.NormalizeStatus(raw)
	if !ok {
		return "", false
	}
	switch status {
	case entity.StatusTransfer:
		return "台账状态 调拨在途：这一期不判闲置", true
	case entity.StatusRepairing:
		return "台账状态 返修停机：这一期不判闲置", true
	case entity.StatusSeasonal:
		return "台账状态 季节性停用：这一期不判闲置", true
	case entity.StatusRetired:
		return "台账状态 报废：已注销，不进闲置清单", true
	}
	return "", false
}

// manualObservedDays 设备到评估时点为止观察了几天。
func manualObservedDays(a entity.Asset, evalTime time.Time) (int, bool) {
	for _, raw := range []string{a.InstallDate, a.PurchaseDate} {
		d, err := time.Parse("2006-01-02", strings.TrimSpace(raw))
		if err != nil {
			continue
		}
		days := int(evalTime.Sub(d).Hours() / 24)
		if days < 0 {
			days = 0
		}
		return days, true
	}
	return 0, false
}

// ManualRerunSeconds 口径变更后人工重做一遍的耗时。
//
// 口径一改（阈值或基线算法），前面 S1–S7 全得重做：透视要重跑、每台的
// 比值要重算、清单要重新标一遍。这里按全量重做估（系数 1.0），是**保守
// 上界** —— 改阈值在 Excel 里其实可以只改一列公式，但那一列公式本身
// 也是逐台算出来的。
func ManualRerunSeconds(base ManualResult, opts ManualOptions) float64 {
	factor := opts.Cost.RerunFactor
	if factor <= 0 {
		factor = 1.0
	}
	return base.TotalSeconds * factor
}

// ManualIdleCodes 返回人工判为闲置的厂商编号集合。
func (r *ManualResult) ManualIdleCodes() map[string]bool {
	out := map[string]bool{}
	for _, d := range r.Devices {
		if d.Outcome == ManualIdle {
			out[d.VendorCode] = true
		}
	}
	return out
}

// ManualDeviceByCode 取人工对某台厂商编号的处置。
func (r *ManualResult) ManualDeviceByCode(code string) (ManualDevice, bool) {
	for _, d := range r.Devices {
		if d.VendorCode == code {
			return d, true
		}
	}
	return ManualDevice{}, false
}

// EnsureDir 建目录（基准集输出目录用）。
func EnsureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("建目录 %s: %w", dir, err)
	}
	return nil
}
