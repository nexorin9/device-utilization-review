package benchmark

// 基准集（benchmark corpus）：给对照跑输入的合成数据集。
//
// 基准集干什么用：把「人工拼表 vs 本产品」的耗时与识别差异测成可复现的
// 数字 —— 「惊艳点」不能只写在文档里。
//
// 它与 tests/gold 的分工必须写死，否则容易混成自己给自己判卷：
//
//	tests/gold/       人工标注的用例集 —— 参与通过判定（precision / recall）
//	tests/stress/     生成器造的压力集 —— 只做鲁棒性，不参与通过判定
//	本基准集          合成基准集 —— 只做计时与识别能力对照，不参与通过判定
//
// 基准集里的「真值」来自**数据构造本身**：每台设备的使用量按档位生成
// （高频 / 中频 / 低频 / 边界 / 排除态 / 采集缺口 …），真值标签写的是
// 「按构造它应该是什么」，不是拿判定引擎算一遍再抄回去。边界档（贴着
// 阈值线的那些）单独归一类，既不记误报也不记漏报 —— 它们的结论本来就
// 取决于口径，不该拿来给任何一方记功或记过。

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 基准集文件名。
const (
	// UsageFileName 厂商流水导出文件名（与真实样例同名同形）。
	UsageFileName = "vendor_usage.csv"
	// LedgerFileName 资产台账导出文件名。
	LedgerFileName = "asset_ledger.csv"
	// TruthFileName 真值标签文件名。
	TruthFileName = "truth.csv"
)

// Tier 基准集的设备档位。
type Tier string

// 档位定义。
const (
	// TierHigh 高频：近期日均约为基线的 1.4–1.8 倍。
	TierHigh Tier = "high"
	// TierMid 中频：近期日均约为基线的 0.55–0.85 倍。
	TierMid Tier = "mid"
	// TierLow 低频：近期日均约为基线的 0.05–0.20 倍。
	TierLow Tier = "low"
	// TierBorderline 边界档：近期日均约为基线的 0.26–0.34 倍，贴着阈值线。
	TierBorderline Tier = "borderline"
	// TierRepair 返修停机：低使用量，但按 R6 排除态不该进闲置清单。
	TierRepair Tier = "repair"
	// TierSeasonal 季节性停用：低使用量，但按 R6 排除态不该进闲置清单。
	TierSeasonal Tier = "seasonal"
	// TierNew 新装未满观察期：低使用量，但按 R6 排除态不该进闲置清单。
	TierNew Tier = "new"
	// TierGap 采集缺口：近期窗口只有零星几天有流水，按 R7 判数据不全。
	TierGap Tier = "gap"
	// TierAliasDrift 台账别名写法与厂商编号不一致：Excel 按字面查表查不到。
	TierAliasDrift Tier = "alias_drift"
	// TierUnbound 台账查无此机：厂商流水里有这台机器，台账里没有。
	TierUnbound Tier = "unbound"
)

// 真值标签。
const (
	// TruthIdle 真值：闲置（应当进闲置清单）。
	TruthIdle = "idle"
	// TruthNotIdle 真值：使用强度正常（不该进闲置清单）。
	TruthNotIdle = "not_idle"
	// TruthBorderline 边界档：贴着阈值线，不计误报也不计漏报。
	TruthBorderline = "borderline"
	// TruthExcluded 真值：按 R6 排除态应当弃判（返修 / 季节停用 / 观察期未满）。
	TruthExcluded = "excluded"
	// TruthIncomplete 真值：数据不全，应当弃判（R7）。
	TruthIncomplete = "incomplete"
	// TruthUndecidable 真值：谁都判不了（台账查无此机）。
	TruthUndecidable = "undecidable"
)

// 基准集的时间与规模口径。
const (
	// CorpusDays 流水跨度天数：基线窗口 30 天 + 近期窗口 30 天 + 30 天余量。
	CorpusDays = 90
	// CorpusEndDate 最后一天（评估时点取数据的最大时间，即这一天）。
	CorpusEndDate = "2025-06-30"
	// CorpusStartDate 流水第一天。
	CorpusStartDate = "2025-04-02"
	// RecentDays 近期窗口天数。
	RecentDays = 30
	// BaselineDays 基线窗口天数（与近期窗口等长、紧邻）。
	BaselineDays = 30
	// GapCoverageDays 采集缺口档在近期窗口里有多少天有流水。
	GapCoverageDays = 8
	// NewObservedDays 新装档到评估时点为止观察了几天。
	NewObservedDays = 10
	// DefaultThreshold 基准集默认按这个阈值口径判定。
	DefaultThreshold = 0.30
	// MinCorpusDevices 基准集设备台数下限。
	MinCorpusDevices = 50
)

// tierCount 某个档位有几台。
type tierCount struct {
	// Tier 档位。
	Tier Tier
	// N 台数。
	N int
}

// groupSpec 一个「同类设备组」：同型号同科室，构成同类设备池。
type groupSpec struct {
	// Dept 科室代码。
	Dept string
	// Model 型号。
	Model string
	// Name 设备名称。
	Name string
	// Item 厂商侧指标码（前缀即指标口径）。
	Item string
	// Tiers 这一组里的各档位台数。
	Tiers []tierCount
}

// corpusGroups 基准集的设备分组。
//
// 分组的意义有两个：① 同型号同科室凑成同类设备池，换基线算法时才有
// 第二个参照系可比；② 覆盖高中低三档使用量，每档都有足够台数，结论
// 才不是个案。
var corpusGroups = []groupSpec{
	{Dept: "1001", Model: "DR-500", Name: "数字化X线摄影机", Item: "IMG-DR",
		Tiers: []tierCount{{TierHigh, 4}, {TierMid, 2}, {TierLow, 4}, {TierBorderline, 1}, {TierAliasDrift, 1}}},
	{Dept: "1001", Model: "CT-64", Name: "高端螺旋CT", Item: "IMG-CT",
		Tiers: []tierCount{{TierHigh, 4}, {TierMid, 2}, {TierLow, 4}, {TierBorderline, 1}, {TierAliasDrift, 1}}},
	{Dept: "1002", Model: "US-9", Name: "全身超声诊断仪", Item: "IMG-US",
		Tiers: []tierCount{{TierHigh, 4}, {TierMid, 2}, {TierLow, 4}, {TierBorderline, 1}, {TierRepair, 1}}},
	{Dept: "1002", Model: "EC-12", Name: "心电工作站", Item: "EC-12",
		Tiers: []tierCount{{TierHigh, 4}, {TierMid, 2}, {TierLow, 4}, {TierBorderline, 1}, {TierSeasonal, 1}}},
	{Dept: "1003", Model: "BS-200", Name: "全自动生化分析仪", Item: "LAB-BC",
		Tiers: []tierCount{{TierHigh, 2}, {TierMid, 2}, {TierLow, 2}, {TierBorderline, 1}, {TierGap, 1}, {TierNew, 1}}},
	{Dept: "1003", Model: "HEM-88", Name: "血液细胞分析仪", Item: "LAB-HB",
		Tiers: []tierCount{{TierHigh, 1}, {TierMid, 1}, {TierLow, 1}, {TierNew, 1}, {TierGap, 1}, {TierUnbound, 1}}},
	{Dept: "1004", Model: "EC-24", Name: "动态心电图机", Item: "EC-24",
		Tiers: []tierCount{{TierUnbound, 1}, {TierRepair, 1}}},
}

// Device 基准集里的一台设备。
type Device struct {
	// AssetNo 台账资产编号（台账查无此机的档位为空）。
	AssetNo string
	// VendorCode 厂商侧设备编号（流水文件里出现的那一列）。
	VendorCode string
	// LedgerAlias 台账里登记的厂商侧编号写法。
	//
	// alias_drift 档刻意写成与厂商编号不同（空格换连字符）—— Excel 按
	// 字面查表就查不到，这正是那批设备被人工拼表漏掉的真实原因。
	LedgerAlias string
	// Name 设备名称。
	Name string
	// Model 型号。
	Model string
	// RegCertNo 注册证号。
	RegCertNo string
	// UDI 唯一标识。
	UDI string
	// Dept 科室代码。
	Dept string
	// Status 台账状态原文。
	Status string
	// InstallDate 装入日期。
	InstallDate string
	// PurchaseDate 购入日期。
	PurchaseDate string
	// Tier 档位。
	Tier Tier
	// Truth 真值标签。
	Truth string
	// Note 一句话说明这台为什么在这个档位。
	Note string
	// BaselineDaily 基线窗口的日均使用量（构造值）。
	BaselineDaily int
	// RecentDaily 近期窗口的日均使用量（构造值）。
	RecentDaily int
	// Item 厂商侧指标码。
	Item string
	// CoveredDays 近期窗口里有流水的天数（采集缺口档少于 30）。
	CoveredDays int
}

// Corpus 基准集。
type Corpus struct {
	// Devices 全部设备（含台账查无此机的）。
	Devices []Device
	// Start 流水第一天。
	Start time.Time
	// End 流水最后一天（评估时点）。
	End time.Time
	// Rows 流水数据行数（不含脏行与表头）。
	Rows int
	// DirtyRows 故意掺进去的脏行数。
	DirtyRows int
	// Truth 真值标签表。
	Truth []TruthRow
}

// TruthRow 真值标签表的一行。
type TruthRow struct {
	// VendorCode 厂商侧设备编号。
	VendorCode string
	// AssetNo 台账资产编号（台账查无此机时为空）。
	AssetNo string
	// Tier 档位。
	Tier Tier
	// Truth 真值标签。
	Truth string
	// BaselineDaily 构造的基线日均。
	BaselineDaily int
	// RecentDaily 构造的近期日均。
	RecentDaily int
	// Note 说明。
	Note string
}

// corpusRNG 确定性伪随机数发生器。
//
// 不用 math/rand：基准集必须同一种子永远长成同一个样子，换 Go 版本也不能变。
type corpusRNG struct {
	state uint64
}

// next 取下一个 64 位随机数（线性同余）。
func (r *corpusRNG) next() uint64 {
	r.state = r.state*6364136223846793005 + 1442695040888963407
	return r.state >> 11
}

// intn 取 [0, n) 的整数。
func (r *corpusRNG) intn(n int) int {
	if n <= 0 {
		return 0
	}
	return int(r.next() % uint64(n))
}

// tierRatio 档位对应的「近期日均 ÷ 基线日均」。
func tierRatio(t Tier) float64 {
	switch t {
	case TierHigh:
		return 1.4
	case TierMid:
		return 0.55
	case TierLow:
		return 0.05
	case TierBorderline:
		return 0.22
	case TierRepair, TierSeasonal, TierNew, TierGap:
		return 0.08
	case TierAliasDrift:
		return 0.10
	case TierUnbound:
		return 0.10
	}
	return 0.5
}

// BuildCorpus 按规格构造基准集（不落盘）。
func BuildCorpus() (*Corpus, error) {
	start, err := time.Parse("2006-01-02", CorpusStartDate)
	if err != nil {
		return nil, fmt.Errorf("基准集起始日期不合法: %w", err)
	}
	end, err := time.Parse("2006-01-02", CorpusEndDate)
	if err != nil {
		return nil, fmt.Errorf("基准集结束日期不合法: %w", err)
	}
	corpus := &Corpus{Start: start, End: end}
	r := &corpusRNG{state: 20250630}

	seq := 0
	for gi, g := range corpusGroups {
		for _, tc := range g.Tiers {
			for k := 0; k < tc.N; k++ {
				seq++
				dev := buildCorpusDevice(seq, gi, g, tc.Tier, k, r, start, end)
				corpus.Devices = append(corpus.Devices, dev)
			}
		}
	}
	if len(corpus.Devices) < MinCorpusDevices {
		return nil, fmt.Errorf("基准集只有 %d 台设备，少于 %d 台下限", len(corpus.Devices), MinCorpusDevices)
	}
	corpus.Truth = corpusTruthRows(corpus.Devices)
	return corpus, nil
}

// buildCorpusDevice 构造一台设备。
func buildCorpusDevice(seq, gi int, g groupSpec, tier Tier, k int, r *corpusRNG, start, end time.Time) Device {
	dev := Device{
		AssetNo:    fmt.Sprintf("ZC-BM-%04d", seq),
		VendorCode: fmt.Sprintf("VN-BM-%04d", seq),
		Name:       g.Name,
		Model:      g.Model,
		RegCertNo:  fmt.Sprintf("国械注准2025%06d", 100000+seq),
		UDI:        fmt.Sprintf("(69)10814000%06d", 200000+seq),
		Dept:       g.Dept,
		Status:     "在用",
		Item:       g.Item,
		Tier:       tier,
	}
	// 资产编号与厂商编号的对应关系在别名漂移档刻意错开：台账里写的是
	// 「VN BM 0001」这种带空格的写法，流水里是「VN-BM-0001」。
	dev.LedgerAlias = dev.VendorCode

	base := 12 + r.intn(26) // 基线日均 12–37
	dev.BaselineDaily = base
	ratio := tierRatio(tier)
	switch tier {
	case TierHigh:
		ratio += 0.4 * float64(k) / 4.0
	case TierMid:
		ratio += 0.30 * float64(k) / 2.0
	case TierLow:
		ratio += 0.15 * float64(k) / 4.0
	case TierBorderline:
		// 边界档刻意跨在阈值线两侧：改一改阈值，这一档就会翻来覆去 ——
		// 这正是「口径一改结论就变」最直观的证据。
		ratio += 0.04 * float64(k)
	}
	dev.RecentDaily = int(float64(base)*ratio + 0.5)
	if dev.RecentDaily < 1 {
		dev.RecentDaily = 1
	}
	dev.CoveredDays = RecentDays

	install := start.AddDate(0, 0, -240)
	purchase := install.AddDate(0, 0, -30)
	switch tier {
	case TierRepair:
		dev.Status = "维修中"
		dev.Note = "台账状态 维修中：低使用量是送修停机造成的，按 R6 排除态不该进闲置清单"
	case TierSeasonal:
		dev.Status = "季节性停用"
		dev.Note = "台账状态 季节性停用：这一期本来就不该用，不属使用强度问题"
	case TierNew:
		install = end.AddDate(0, 0, -NewObservedDays)
		purchase = install.AddDate(0, 0, -30)
		dev.Note = fmt.Sprintf("装入仅 %d 天，未满观察期：低使用量是新机还没铺开", NewObservedDays)
		dev.CoveredDays = NewObservedDays
	case TierGap:
		dev.Note = "近期窗口只有零星几天有流水：缺采集不等于没人用，按 R7 应判数据不全"
		dev.CoveredDays = GapCoverageDays
	case TierAliasDrift:
		// 台账里写的是带空格的写法，流水里是带连字符的写法。
		dev.LedgerAlias = strings.Replace(dev.VendorCode, "-", " ", 1)
		dev.Note = "台账别名写法与厂商编号不一致：按字面查表对不上，按编号归一后才对得上"
	case TierUnbound:
		dev.AssetNo = ""
		dev.LedgerAlias = ""
		dev.Note = "台账查无此机：厂商流水里有这台机器，台账里没有对应资产"
	}
	dev.InstallDate = install.Format("2006-01-02")
	dev.PurchaseDate = purchase.Format("2006-01-02")
	dev.Truth = tierTruth(dev.Tier)
	return dev
}

// tierTruth 档位对应的真值标签。
//
// 真值由**构造**决定，不由判定引擎算出来 —— 否则就是自己给自己判卷。
func tierTruth(t Tier) string {
	switch t {
	case TierHigh, TierMid:
		return TruthNotIdle
	case TierLow, TierAliasDrift:
		return TruthIdle
	case TierBorderline:
		return TruthBorderline
	case TierRepair, TierSeasonal, TierNew:
		return TruthExcluded
	case TierGap:
		return TruthIncomplete
	case TierUnbound:
		return TruthUndecidable
	}
	return TruthNotIdle
}

// corpusTruthRows 由设备档位推出真值标签。
func corpusTruthRows(devices []Device) []TruthRow {
	out := make([]TruthRow, 0, len(devices))
	for _, d := range devices {
		truth := tierTruth(d.Tier)
		out = append(out, TruthRow{
			VendorCode:    d.VendorCode,
			AssetNo:       d.AssetNo,
			Tier:          d.Tier,
			Truth:         truth,
			BaselineDaily: d.BaselineDaily,
			RecentDaily:   d.RecentDaily,
			Note:          d.Note,
		})
	}
	return out
}

// GenerateCorpus 把基准集落盘到目录。
func GenerateCorpus(dir string) (*Corpus, error) {
	corpus, err := BuildCorpus()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("建基准集目录 %s: %w", dir, err)
	}
	if err := writeCorpusUsage(filepath.Join(dir, UsageFileName), corpus); err != nil {
		return nil, err
	}
	if err := writeCorpusLedger(filepath.Join(dir, LedgerFileName), corpus); err != nil {
		return nil, err
	}
	if err := writeCorpusTruth(filepath.Join(dir, TruthFileName), corpus); err != nil {
		return nil, err
	}
	return corpus, nil
}

// writeCorpusUsage 写厂商流水导出文件。
//
// 文件形态照着真实样例：两行说明行 + 表头 + 数据行。脏行按固定间隔
// 掺在中间（不是全堆在末尾）—— 真实导出就是这样，脏行出现在哪一行
// 会影响人工逐行核对时「看到脏行要往下翻」的节奏。
func writeCorpusUsage(path string, corpus *Corpus) error {
	var b strings.Builder
	b.WriteString("厂商设备使用流水导出（基准集·合成）\n")
	b.WriteString("统计口径: 按设备自然日汇总使用台次\n")
	b.WriteString("asset_no,check_time,item_code,quantity,device_name\n")

	rows := 0
	dirty := 0
	// 脏行穿插点：每 180 行插一条，六种坏行各来几遍。
	dirtyKinds := []string{"bad_time", "bad_quantity", "empty_device", "empty_quantity", "repeat_header", "extra_field"}
	dirtyIdx := 0
	rowNo := 0

	emit := func(dev Device, day time.Time, qty int) {
		rows++
		rowNo++
		b.WriteString(fmt.Sprintf("%s,%s,%s,%d,%s\n",
			dev.VendorCode, day.Format("2006-01-02 08:00:00"), dev.Item, qty, dev.Name))
		if rowNo%180 == 0 {
			kind := dirtyKinds[dirtyIdx%len(dirtyKinds)]
			dirtyIdx++
			dirty++
			switch kind {
			case "bad_time":
				b.WriteString(fmt.Sprintf("%s,2025-13-45 99:00:00,%s,3,%s\n", dev.VendorCode, dev.Item, dev.Name))
			case "bad_quantity":
				b.WriteString(fmt.Sprintf("%s,2025-05-20 08:00:00,%s,若干,%s\n", dev.VendorCode, dev.Item, dev.Name))
			case "empty_device":
				b.WriteString(fmt.Sprintf(",2025-05-20 08:00:00,%s,3,%s\n", dev.Item, dev.Name))
			case "empty_quantity":
				b.WriteString(fmt.Sprintf("%s,2025-05-21 08:00:00,%s,,%s\n", dev.VendorCode, dev.Item, dev.Name))
			case "repeat_header":
				b.WriteString("asset_no,check_time,item_code,quantity,device_name\n")
			case "extra_field":
				b.WriteString(fmt.Sprintf("%s,2025-05-22 08:00:00,%s,3,%s,多余列\n", dev.VendorCode, dev.Item, dev.Name))
			}
		}
	}

	for _, dev := range corpus.Devices {
		for day := corpus.Start; !day.After(corpus.End); day = day.AddDate(0, 0, 1) {
			// 新装档只观察了 NewObservedDays 天：装入之前没有流水。
			if dev.Tier == TierNew && day.Before(corpus.End.AddDate(0, 0, -NewObservedDays)) {
				continue
			}
			// 采集缺口档：近期窗口里只有零星几天有流水。
			if dev.Tier == TierGap && day.After(corpus.End.AddDate(0, 0, -RecentDays)) {
				offset := int(corpus.End.Sub(day).Hours() / 24)
				if offset%4 != 0 {
					continue
				}
			}
			qty := dev.BaselineDaily
			if !day.Before(corpus.End.AddDate(0, 0, -RecentDays)) {
				qty = dev.RecentDaily
			}
			emit(dev, day, qty)
		}
	}
	corpus.Rows = rows
	corpus.DirtyRows = dirty
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		return fmt.Errorf("写基准集流水 %s: %w", path, err)
	}
	return nil
}

// writeCorpusLedger 写资产台账导出文件。
func writeCorpusLedger(path string, corpus *Corpus) error {
	var b strings.Builder
	// BOM：Excel 另存的 CSV 都带，去掉会让第一列列名认不出来。
	b.WriteString("\ufeff")
	b.WriteString("asset_no,name,model,reg_cert_no,udi_di,dept_code,status,purchase_date,install_date,device_alias\n")
	for _, dev := range corpus.Devices {
		if dev.AssetNo == "" {
			continue // 台账查无此机：台账里确实没有这台
		}
		b.WriteString(fmt.Sprintf("%s,%s,%s,%s,%s,%s,%s,%s,%s,%s\n",
			dev.AssetNo, dev.Name, dev.Model, dev.RegCertNo, dev.UDI,
			dev.Dept, dev.Status, dev.PurchaseDate, dev.InstallDate, dev.LedgerAlias))
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		return fmt.Errorf("写基准集台账 %s: %w", path, err)
	}
	return nil
}

// writeCorpusTruth 写真值标签文件。
func writeCorpusTruth(path string, corpus *Corpus) error {
	var b strings.Builder
	b.WriteString("vendor_code,asset_no,tier,truth,baseline_daily,recent_daily,note\n")
	rows := append([]TruthRow(nil), corpus.Truth...)
	sort.Slice(rows, func(i, j int) bool { return rows[i].VendorCode < rows[j].VendorCode })
	for _, t := range rows {
		b.WriteString(fmt.Sprintf("%s,%s,%s,%s,%d,%d,%s\n",
			t.VendorCode, t.AssetNo, t.Tier, t.Truth, t.BaselineDaily, t.RecentDaily, t.Note))
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		return fmt.Errorf("写基准集真值 %s: %w", path, err)
	}
	return nil
}

// LoadTruth 读真值标签文件。
func LoadTruth(path string) ([]TruthRow, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读真值 %s: %w", path, err)
	}
	lines := strings.Split(strings.TrimPrefix(string(raw), "\ufeff"), "\n")
	out := make([]TruthRow, 0, len(lines))
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if i == 0 && strings.HasPrefix(line, "vendor_code") {
			continue
		}
		parts := strings.Split(line, ",")
		if len(parts) < 6 {
			continue
		}
		base, _ := strconv.Atoi(parts[4])
		recent, _ := strconv.Atoi(parts[5])
		note := ""
		if len(parts) > 6 {
			note = strings.Join(parts[6:], ",")
		}
		out = append(out, TruthRow{
			VendorCode:    parts[0],
			AssetNo:       parts[1],
			Tier:          Tier(parts[2]),
			Truth:         parts[3],
			BaselineDaily: base,
			RecentDaily:   recent,
			Note:          note,
		})
	}
	return out, nil
}
