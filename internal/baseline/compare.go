package baseline

// 三基线横向对比：把「基线定义分歧」从口头争论变成一张可看的表。
//
// 为什么需要这张表：设备科对「这台到底算不算闲置」的分歧，多数不是算错了，
// 而是**参照系不同** —— 跟自己的上一段比、跟同科室同型号的他机比、跟己
// 历史多段窗口的中位数比，同一台机器能得出三种结论。争论口头化永远争不出
// 结果；把三种参照系并排摆成一张表，主管当场就能裁定，评审材料也引得动。
//
// 源产品侧的可核路径：`github_ref/victoriametrics/lib/protoparser/zabbixconnector/parser_test.go`
// 的 `compareRows()` / `compareSingleRow()` —— 先比行数再逐行比字段，差异位置
// 报出来（"unexpected row at position #%d"）。对比表的形态照这个来：**按行定位**，
// 差异落在**具体哪两列**，而不是只给一个「有差异」。

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"device-utilization-review/internal/ingest"
)

// 三基线横向对比的结论。
const (
	// CompareConclusionIdle 判闲置（待人工确认）。
	CompareConclusionIdle = "idle"
	// CompareConclusionNotIdle 判不闲置。
	CompareConclusionNotIdle = "not_idle"
	// CompareConclusionInsufficientData 数据不全，不出闲置结论。
	CompareConclusionInsufficientData = "insufficient_data"
)

// 结论相反的类型。
const (
	// OppositeTypeShouldIdle 规范顺序里靠前的那一种基线判闲置、靠后的判不闲置。
	//
	// 读法：「按前者口径该判闲置，按后者口径不该判闲置」—— 这类差异通常是
	// **横向参照比纵向参照更狠**，比如同类设备同期：同池里别人都在用，只有
	// 这台几乎不动，自身同期却看不出来。
	OppositeTypeShouldIdle = "should_idle"

	// OppositeTypeShouldNotIdle 规范顺序里靠前的那一种基线判不闲置、靠后的判闲置。
	//
	// 读法：「按前者口径不该判闲置，按后者口径该判闲置」—— 这类差异通常是
	// **纵向参照比横向参照更狠**，比如自身同期：上一段这台还在满负荷，
	// 最近掉下来，同池他机却都慢下来了。
	OppositeTypeShouldNotIdle = "should_not_idle"
)

// CompareAlgorithms 三种基线算法的规范顺序。
//
// 顺序是**固定的**：对比表的列顺序、相反类型的方向判定都按它来，不随 map
// 遍历顺序变 —— 否则同一份输入两次跑出来的列序会不一样，就没法逐字节比对，
// 也说不清「该用不该」里「该」指的是哪一种口径。
var CompareAlgorithms = []string{
	AlgorithmSelfPrevWindow,
	AlgorithmPeerWindow,
	AlgorithmRollingMedian,
}

// CompareAlgorithmDisplayName 各算法的中文显示名。
var CompareAlgorithmDisplayName = map[string]string{
	AlgorithmSelfPrevWindow: "自身同期基线",
	AlgorithmPeerWindow:     "同类设备同期基线",
	AlgorithmRollingMedian:  "滚动中位数基线",
}

// CompareOptions 三基线横向对比的参数。
//
// 三种算法共用同一段「近期窗口」与同一套分母 / 对齐口径 —— 只有参照系不同。
// 口径不一致时对比出来的差异就不是「基线定义分歧」，而是「窗口口径分歧」，
// 两件事混在一张表里就没法裁定了。
type CompareOptions struct {
	// Self 自身同期基线参数。
	Self Options
	// Peer 同类设备同期基线参数。
	Peer PeerOptions
	// Rolling 滚动中位数基线参数。
	Rolling RollingOptions
	// MinCoverageDays 近期窗口至少要有多少天的流水；不足判数据不全。
	// 0 = 不设下限。
	MinCoverageDays int
}

// DefaultCompareOptions 返回三基线横向对比的缺省参数。
func DefaultCompareOptions() CompareOptions {
	self := DefaultOptions()
	return CompareOptions{
		Self:    self,
		Peer:    PeerOptions{Options: self, MinPoolSize: DefaultPeerMinPool, TrimQuantile: DefaultPeerTrimQuantile, MinPoolForTrim: DefaultPeerMinPoolForTrim, PeerMinValidDays: DefaultPeerMinValidDays},
		Rolling: RollingOptions{Options: self, WindowCount: DefaultRollingWindowCount, MinWindows: DefaultRollingMinWindows},
	}
}

// CompareArm 一种基线在对比表里的一列。
type CompareArm struct {
	// Algorithm 算法名。
	Algorithm string `json:"algorithm"`
	// Usable 基线能不能用。
	Usable bool `json:"usable"`
	// BaselineDailyAvg 基线日均。
	BaselineDailyAvg float64 `json:"baseline_daily_avg"`
	// ThresholdLine 阈值线 = 基线日均 × 阈值。
	ThresholdLine float64 `json:"threshold_line"`
	// RecentAvg 近期日均。
	RecentAvg float64 `json:"recent_avg"`
	// Conclusion 结论：idle / not_idle / insufficient_data。
	Conclusion string `json:"conclusion"`
	// Reason 结论的依据说明（数据不全 / 降级时非空）。
	Reason string `json:"reason,omitempty"`
	// ReasonCode 不可用原因的机器可读标识。
	ReasonCode string `json:"reason_code,omitempty"`
}

// ComparePair 一对结论相反的基线。
type ComparePair struct {
	// From 规范顺序里靠前的算法。
	From string `json:"from"`
	// To 规范顺序里靠后的算法。
	To string `json:"to"`
	// Type 相反类型：should_idle / should_not_idle。
	Type string `json:"type"`
}

// CompareDevice 一台设备在三种基线下的对照结果。
type CompareDevice struct {
	// AssetNo 权威实体键（台账资产编号）。
	AssetNo string `json:"asset_no"`
	// DeviceCode 厂商侧设备编号（回显用）。
	DeviceCode string `json:"device_code,omitempty"`
	// Window 近期窗口（三者共用）。
	Window string `json:"window"`
	// WindowStart 近期窗口起点（YYYY-MM-DD）。
	WindowStart string `json:"window_start"`
	// WindowEnd 近期窗口终点（YYYY-MM-DD）。
	WindowEnd string `json:"window_end"`
	// RecentAvg 近期日均（三者同窗口同分母时一致；不一致时以各列自带的为准）。
	RecentAvg float64 `json:"recent_avg"`
	// Self 自身同期基线那一列。
	Self CompareArm `json:"self_prev_window"`
	// Peer 同类设备同期基线那一列。
	Peer CompareArm `json:"peer_window"`
	// Rolling 滚动中位数基线那一列。
	Rolling CompareArm `json:"rolling_median"`
	// Opposite 三者里有没有结论相反的。
	Opposite bool `json:"conclusions_opposite"`
	// OppositePairs 结论相反的算法对（按规范顺序）。
	OppositePairs []ComparePair `json:"opposite_pairs,omitempty"`
}

// arm 取该设备在某种基线下的那一列。
func (d CompareDevice) arm(algorithm string) CompareArm {
	switch algorithm {
	case AlgorithmSelfPrevWindow:
		return d.Self
	case AlgorithmPeerWindow:
		return d.Peer
	case AlgorithmRollingMedian:
		return d.Rolling
	}
	return CompareArm{}
}

// CompareStats 三基线横向对比的统计。
type CompareStats struct {
	// Devices 参与对比的设备台数。
	Devices int `json:"devices"`
	// ConclusionByAlgorithm 每种算法下三种结论各几台。
	ConclusionByAlgorithm map[string]map[string]int `json:"conclusion_by_algorithm"`
	// OppositeDevices 有结论相反的设备台数。
	OppositeDevices int `json:"opposite_devices"`
	// OppositeByPair 每个算法对结论相反的台数（同一台设备在每个对里各计一次）。
	OppositeByPair map[string]int `json:"opposite_by_pair"`
	// OppositeByType 按相反类型分组的台数（按「设备 × 对」计）。
	OppositeByType map[string]int `json:"opposite_by_type"`
	// OppositeDevicesByType 按相反类型分组的设备台数（同一台设备在同一类型里只计一次）。
	OppositeDevicesByType map[string]int `json:"opposite_devices_by_type"`
}

// CompareSummary 对比报告（机器可读）。
//
// **不带生成时间**：落盘要可复现，同一份输入两次跑出来的文件必须逐字节一致，
// 墙钟时间戳会让这一点失效。评估时点（EvalTime）取自数据本身，可以进文件。
type CompareSummary struct {
	// Metric 指标名。
	Metric string `json:"metric"`
	// Source 来源标识（空 = 不限）。
	Source string `json:"source,omitempty"`
	// WindowDays 近期窗口天数。
	WindowDays int `json:"window_days"`
	// Denominator 日均分母口径。
	Denominator string `json:"denominator"`
	// Alignment 基线窗口对齐方式。
	Alignment string `json:"alignment"`
	// Threshold 阈值比例。
	Threshold float64 `json:"threshold"`
	// MinCoverageDays 近期窗口最少有效采样日。
	MinCoverageDays int `json:"min_coverage_days"`
	// PeerMinPool 同类设备池最少参照设备台数。
	PeerMinPool int `json:"peer_min_pool"`
	// PeerWindowDays 参照设备取数窗口天数（0 = 与近期窗口同长）。
	PeerWindowDays int `json:"peer_window_days"`
	// WindowCount 滚动中位数取近几段等长窗口。
	WindowCount int `json:"window_count"`
	// EvalTime 评估时点（RFC3339）。
	EvalTime string `json:"eval_time"`
	// Algorithms 三种算法的规范顺序。
	Algorithms []string `json:"algorithms"`
	// Stats 统计。
	Stats CompareStats `json:"stats"`
	// Devices 逐设备对照。
	Devices []CompareDevice `json:"devices"`
}

// CompareAll 三种基线横向对比。
//
// facts 是**全部**事实行（多台设备混在一起）：按实体键分组后各算各的。
//
// 计算是确定性的：事实行按（时间, 来源, 行号, 指标, 量值）排序后逐条累加，
// 结果按资产编号升序 —— 同一份输入两次算出来的浮点结果与顺序都逐位一致。
func CompareAll(facts []ingest.FactRow, opts CompareOptions) []CompareDevice {
	opts = normalizeCompareOptions(opts, facts)

	selfResults := ComputeAll(facts, opts.Self)
	peerResults := ComputePeerAll(facts, opts.Peer)
	rollingResults := ComputeRollingAll(facts, opts.Rolling)

	selfBy := make(map[string]Result, len(selfResults))
	for _, r := range selfResults {
		selfBy[r.AssetNo] = r
	}
	peerBy := make(map[string]PeerResult, len(peerResults))
	for _, r := range peerResults {
		peerBy[r.AssetNo] = r
	}
	rollingBy := make(map[string]RollingResult, len(rollingResults))
	for _, r := range rollingResults {
		rollingBy[r.AssetNo] = r
	}

	keys := make([]string, 0, len(selfBy)+len(peerBy)+len(rollingBy))
	seen := map[string]bool{}
	for k := range selfBy {
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	for k := range peerBy {
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	for k := range rollingBy {
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	out := make([]CompareDevice, 0, len(keys))
	for _, k := range keys {
		dev := CompareDevice{AssetNo: k}
		if r, ok := selfBy[k]; ok {
			dev.Self = compareSelfArm(r, opts.MinCoverageDays)
			dev.Window = r.Recent.Window.String()
			dev.WindowStart = r.Recent.Window.Start.Format(DateLayout)
			dev.WindowEnd = r.Recent.Window.End.AddDate(0, 0, -1).Format(DateLayout)
			dev.RecentAvg = r.RecentAvg
		} else {
			dev.Self = missingArm(AlgorithmSelfPrevWindow)
		}
		if r, ok := peerBy[k]; ok {
			dev.Peer = comparePeerArm(r, opts.MinCoverageDays)
			if dev.Window == "" {
				dev.Window = r.Recent.Window.String()
				dev.WindowStart = r.Recent.Window.Start.Format(DateLayout)
				dev.WindowEnd = r.Recent.Window.End.AddDate(0, 0, -1).Format(DateLayout)
			}
		} else {
			dev.Peer = missingArm(AlgorithmPeerWindow)
		}
		if r, ok := rollingBy[k]; ok {
			dev.Rolling = compareRollingArm(r, opts.MinCoverageDays)
			if dev.Window == "" {
				dev.Window = r.Recent.Window.String()
				dev.WindowStart = r.Recent.Window.Start.Format(DateLayout)
				dev.WindowEnd = r.Recent.Window.End.AddDate(0, 0, -1).Format(DateLayout)
			}
		} else {
			dev.Rolling = missingArm(AlgorithmRollingMedian)
		}
		dev.OppositePairs = oppositePairs(dev)
		dev.Opposite = len(dev.OppositePairs) > 0
		out = append(out, dev)
	}
	return out
}

// normalizeCompareOptions 补齐缺省参数，并把三套参数对齐到同一口径。
//
// 对齐的是**口径**（指标 / 来源 / 窗口 / 分母 / 对齐方式 / 阈值 / 评估时点），
// 不对齐的是**参照系**（跟谁比）—— 参照系不同正是这张表要照出来的东西。
func normalizeCompareOptions(opts CompareOptions, facts []ingest.FactRow) CompareOptions {
	self := normalizeOptions(opts.Self)

	peer := opts.Peer
	peer.Options = mergeCompareOptions(self, peer.Options)
	if peer.MinPoolSize <= 0 {
		peer.MinPoolSize = DefaultPeerMinPool
	}
	if peer.TrimQuantile <= 0 {
		peer.TrimQuantile = DefaultPeerTrimQuantile
	}
	if peer.MinPoolForTrim <= 0 {
		peer.MinPoolForTrim = DefaultPeerMinPoolForTrim
	}
	if peer.PeerMinValidDays <= 0 {
		peer.PeerMinValidDays = DefaultPeerMinValidDays
	}

	rolling := opts.Rolling
	rolling.Options = mergeCompareOptions(self, rolling.Options)
	if rolling.WindowCount <= 0 {
		rolling.WindowCount = DefaultRollingWindowCount
	}
	if rolling.MinWindows <= 0 {
		rolling.MinWindows = DefaultRollingMinWindows
	}

	// 评估时点：三个算法必须用同一个时点，否则「近期窗口」不是同一段，
	// 对比出来的差异就不是基线定义的分歧，而是窗口的分歧。
	evalTime := self.EvalTime
	if evalTime.IsZero() {
		evalTime = peer.Options.EvalTime
	}
	if evalTime.IsZero() {
		evalTime = rolling.Options.EvalTime
	}
	if evalTime.IsZero() && len(facts) > 0 {
		evalTime = latestTS(sortFacts(facts))
	}
	self.EvalTime = evalTime
	peer.Options.EvalTime = evalTime
	rolling.Options.EvalTime = evalTime

	opts.Self = self
	opts.Peer = peer
	opts.Rolling = rolling
	return opts
}

// mergeCompareOptions 用自身同期基线的口径补齐另两套参数里空着的字段。
func mergeCompareOptions(base Options, other Options) Options {
	if strings.TrimSpace(other.Metric) == "" {
		other.Metric = base.Metric
	}
	if strings.TrimSpace(other.Source) == "" {
		other.Source = base.Source
	}
	if other.WindowDays <= 0 {
		other.WindowDays = base.WindowDays
	}
	if other.Denominator == "" {
		other.Denominator = base.Denominator
	}
	if other.Alignment == "" {
		other.Alignment = base.Alignment
	}
	if other.Threshold <= 0 {
		other.Threshold = base.Threshold
	}
	if other.MinSampleDays <= 0 {
		other.MinSampleDays = base.MinSampleDays
	}
	if other.MaxGapDays <= 0 {
		other.MaxGapDays = base.MaxGapDays
	}
	return other
}

// compareSelfArm 自身同期基线那一列。
func compareSelfArm(r Result, minCoverageDays int) CompareArm {
	arm := CompareArm{
		Algorithm:        AlgorithmSelfPrevWindow,
		Usable:           r.Usable,
		BaselineDailyAvg: r.BaselineDailyAvg,
		ThresholdLine:    r.ThresholdLine,
		RecentAvg:        r.RecentAvg,
	}
	arm.Conclusion, arm.Reason = compareConclusion(
		r.Usable, r.Reason, "", r.ThresholdLine, r.RecentAvg,
		r.Recent.ValidDays, r.Recent.NaturalDays, minCoverageDays)
	return arm
}

// comparePeerArm 同类设备同期基线那一列。
func comparePeerArm(r PeerResult, minCoverageDays int) CompareArm {
	arm := CompareArm{
		Algorithm:        AlgorithmPeerWindow,
		Usable:           r.Usable,
		BaselineDailyAvg: r.BaselineDailyAvg,
		ThresholdLine:    r.ThresholdLine,
		RecentAvg:        r.RecentAvg,
		ReasonCode:       r.ReasonCode,
	}
	arm.Conclusion, arm.Reason = compareConclusion(
		r.Usable, r.Reason, r.ReasonCode, r.ThresholdLine, r.RecentAvg,
		r.Recent.ValidDays, r.Recent.NaturalDays, minCoverageDays)
	return arm
}

// compareRollingArm 滚动中位数基线那一列。
func compareRollingArm(r RollingResult, minCoverageDays int) CompareArm {
	arm := CompareArm{
		Algorithm:        AlgorithmRollingMedian,
		Usable:           r.Usable,
		BaselineDailyAvg: r.BaselineDailyAvg,
		ThresholdLine:    r.ThresholdLine,
		RecentAvg:        r.RecentAvg,
	}
	arm.Conclusion, arm.Reason = compareConclusion(
		r.Usable, r.Reason, "", r.ThresholdLine, r.RecentAvg,
		r.Recent.ValidDays, r.Recent.NaturalDays, minCoverageDays)
	return arm
}

// missingArm 该算法没有这台设备的结果（理论上不会发生：三者按同一组事实行
// 分组，设备集合一致；真出现了也要留一列「数据不全」，不能悄悄少一列）。
func missingArm(algorithm string) CompareArm {
	return CompareArm{
		Algorithm:  algorithm,
		Conclusion: CompareConclusionInsufficientData,
		Reason:     "该基线算法没有这台设备的结果",
	}
}

// compareConclusion 三种算法共用的结论口径。
//
// 判定顺序：基线不可用 → 采集缺口 → 阈值线无效 → 比大小。
// 前三种一律判「数据不全」而不是「闲置」—— 拿不出参照系时判闲置是误报，
// 而误报在设备科是要担责任的（科室要写回执说明设备其实在用）。
func compareConclusion(usable bool, reason, reasonCode string, thresholdLine, recentAvg float64, validDays, naturalDays, minCoverageDays int) (string, string) {
	if !usable {
		if strings.TrimSpace(reason) == "" {
			reason = "基线不可用"
		}
		return CompareConclusionInsufficientData, reason
	}
	if minCoverageDays > 0 && validDays < minCoverageDays {
		return CompareConclusionInsufficientData, fmt.Sprintf(
			"采集缺口：近期窗口仅 %d/%d 天有流水", validDays, naturalDays)
	}
	if thresholdLine <= 0 {
		return CompareConclusionInsufficientData, "基线无有效使用量"
	}
	if recentAvg < thresholdLine {
		return CompareConclusionIdle, ""
	}
	return CompareConclusionNotIdle, ""
}

// oppositePairs 找出结论相反的算法对。
//
// 只有「一判闲置、一判不闲置」才算相反。「数据不全」不参与 —— 拿不出参照系
// 与算出了不同的答案不是一回事，混在一起会把「参照系缺失」说成「口径分歧」。
func oppositePairs(dev CompareDevice) []ComparePair {
	var out []ComparePair
	for i := 0; i < len(CompareAlgorithms); i++ {
		for j := i + 1; j < len(CompareAlgorithms); j++ {
			a, b := CompareAlgorithms[i], CompareAlgorithms[j]
			ca := dev.arm(a).Conclusion
			cb := dev.arm(b).Conclusion
			if !oppositeConclusion(ca, cb) {
				continue
			}
			p := ComparePair{From: a, To: b}
			if ca == CompareConclusionIdle {
				p.Type = OppositeTypeShouldIdle
			} else {
				p.Type = OppositeTypeShouldNotIdle
			}
			out = append(out, p)
		}
	}
	return out
}

// oppositeConclusion 两种结论是否相反（一判闲置、一判不闲置）。
func oppositeConclusion(a, b string) bool {
	return (a == CompareConclusionIdle && b == CompareConclusionNotIdle) ||
		(a == CompareConclusionNotIdle && b == CompareConclusionIdle)
}

// SummarizeCompare 汇总三基线横向对比的统计。
func SummarizeCompare(devices []CompareDevice) CompareStats {
	stats := CompareStats{
		Devices:               len(devices),
		ConclusionByAlgorithm: map[string]map[string]int{},
		OppositeByPair:        map[string]int{},
		OppositeByType:        map[string]int{},
		OppositeDevicesByType: map[string]int{},
	}
	for _, algo := range CompareAlgorithms {
		stats.ConclusionByAlgorithm[algo] = map[string]int{
			CompareConclusionIdle:             0,
			CompareConclusionNotIdle:          0,
			CompareConclusionInsufficientData: 0,
		}
	}
	for _, dev := range devices {
		for _, algo := range CompareAlgorithms {
			stats.ConclusionByAlgorithm[algo][dev.arm(algo).Conclusion]++
		}
		if !dev.Opposite {
			continue
		}
		stats.OppositeDevices++
		byType := map[string]bool{}
		for _, p := range dev.OppositePairs {
			stats.OppositeByPair[pairKey(p.From, p.To)]++
			stats.OppositeByType[p.Type]++
			byType[p.Type] = true
		}
		for t := range byType {
			stats.OppositeDevicesByType[t]++
		}
	}
	return stats
}

// pairKey 算法对的键：from + "↔" + to。
func pairKey(from, to string) string {
	return from + "↔" + to
}

// CompareCSVHeader 对比表 CSV 的表头。
var CompareCSVHeader = []string{
	"device_code", "asset_no",
	"window_start", "window_end", "recent_avg",
	"self_baseline", "self_threshold_line", "self_conclusion", "self_reason",
	"peer_baseline", "peer_threshold_line", "peer_conclusion", "peer_reason",
	"rolling_baseline", "rolling_threshold_line", "rolling_conclusion", "rolling_reason",
	"conclusions_opposite", "opposite_pairs", "opposite_types", "opposite_detail",
}

// WriteCompareCSV 把三基线横向对比写成 CSV。
//
// 每行一台设备：三种基线值 + 三种结论 + 结论是否相反 + 相反的算法对。
// 写出去的文件要进评审材料，所以**同一份输入两次写出来的文件必须逐字节一致** ——
// 行序按资产编号升序，浮点固定 4 位小数，不带生成时间。
func WriteCompareCSV(path string, devices []CompareDevice) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	if err := w.Write(CompareCSVHeader); err != nil {
		return err
	}
	for _, d := range devices {
		rec := []string{
			d.DeviceCode, d.AssetNo,
			d.WindowStart, d.WindowEnd, formatCompareFloat(d.RecentAvg),
			formatCompareFloat(d.Self.BaselineDailyAvg), formatCompareFloat(d.Self.ThresholdLine),
			d.Self.Conclusion, d.Self.Reason,
			formatCompareFloat(d.Peer.BaselineDailyAvg), formatCompareFloat(d.Peer.ThresholdLine),
			d.Peer.Conclusion, d.Peer.Reason,
			formatCompareFloat(d.Rolling.BaselineDailyAvg), formatCompareFloat(d.Rolling.ThresholdLine),
			d.Rolling.Conclusion, d.Rolling.Reason,
			strconv.FormatBool(d.Opposite),
			strings.Join(comparePairLabels(d.OppositePairs), " "),
			strings.Join(comparePairTypes(d.OppositePairs), " "),
			strings.Join(comparePairDetails(d), " | "),
		}
		if err := w.Write(rec); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

// comparePairLabels 相反算法对的标签列表。
func comparePairLabels(pairs []ComparePair) []string {
	out := make([]string, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, pairKey(p.From, p.To))
	}
	return out
}

// comparePairTypes 相反类型的标签列表（与算法对一一对应）。
func comparePairTypes(pairs []ComparePair) []string {
	out := make([]string, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, p.Type)
	}
	return out
}

// comparePairDetails 相反情况的人话说明：谁判闲置、谁判不闲置。
func comparePairDetails(d CompareDevice) []string {
	out := make([]string, 0, len(d.OppositePairs))
	for _, p := range d.OppositePairs {
		out = append(out, fmt.Sprintf("%s 判%s ↔ %s 判%s",
			CompareAlgorithmDisplayName[p.From], compareConclusionLabel(d.arm(p.From).Conclusion),
			CompareAlgorithmDisplayName[p.To], compareConclusionLabel(d.arm(p.To).Conclusion)))
	}
	return out
}

// compareConclusionLabel 结论的中文说法。
func compareConclusionLabel(conclusion string) string {
	switch conclusion {
	case CompareConclusionIdle:
		return "闲置"
	case CompareConclusionNotIdle:
		return "不闲置"
	case CompareConclusionInsufficientData:
		return "数据不全"
	}
	return conclusion
}

// WriteCompareJSON 把三基线横向对比写成机器可读的 JSON。
//
// 给界面展示与评审引用用。**不带墙钟时间**：落盘必须可复现。
func WriteCompareJSON(path string, summary CompareSummary) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	data, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, 0o644)
}

// formatCompareFloat 固定小数位，保证同一份输入两次导出逐字节一致。
func formatCompareFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', 4, 64)
}

// BuildCompareSummary 组装机器可读的对比报告。
func BuildCompareSummary(devices []CompareDevice, opts CompareOptions, evalTime time.Time) CompareSummary {
	return CompareSummary{
		Metric:          opts.Self.Metric,
		Source:          opts.Self.Source,
		WindowDays:      opts.Self.WindowDays,
		Denominator:     string(opts.Self.Denominator),
		Alignment:       string(opts.Self.Alignment),
		Threshold:       opts.Self.Threshold,
		MinCoverageDays: opts.MinCoverageDays,
		PeerMinPool:     opts.Peer.MinPoolSize,
		PeerWindowDays:  opts.Peer.PeerWindowDays,
		WindowCount:     opts.Rolling.WindowCount,
		EvalTime:        evalTime.UTC().Format(time.RFC3339),
		Algorithms:      append([]string(nil), CompareAlgorithms...),
		Stats:           SummarizeCompare(devices),
		Devices:         devices,
	}
}
