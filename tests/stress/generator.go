// Package stress 生成**压力集**：规模与鲁棒性用，不参与通过判定。
//
// 压力集与金标准物理分开（两个目录互不引用），原因见
// 同目录 README.md：金标准里的标签是人工标注的，压力集里的数据是
// 生成器造出来的 —— 生成器按什么规则造数，规则就必然全过，拿它算准确率
// 是自证循环。因此本包只提供规模、脏行、编码与字段变体，不提供任何标签。
//
// 规模：200 台设备 × 90 天 × 3 家厂商字段名变体 + 30 条脏行。
package stress

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
)

// Options 生成参数。
type Options struct {
	Devices int       // 设备台数
	Days    int       // 每台设备的天数
	Dirty   int       // 脏行条数（分散投进三家厂商的导出里）
	Seed    int64     // 随机种子：同种子两次生成逐字节一致
	Start   time.Time // 起始日期（含）
	OutDir  string    // 输出目录
	DateTag string    // 投递目录名（usage-inbox/<DateTag>/）
}

// DefaultOptions 返回默认规模。
func DefaultOptions() Options {
	return Options{
		Devices: 200,
		Days:    90,
		Dirty:   30,
		Seed:    20250601,
		Start:   time.Date(2025, 3, 3, 0, 0, 0, 0, time.UTC),
		OutDir:  "data",
		DateTag: "2025-06-01",
	}
}

// Manifest 生成结果的清单，落盘供测试与人工核对。
type Manifest struct {
	Devices   int      `json:"devices"`
	Days      int      `json:"days"`
	DirtyRows int      `json:"dirty_rows"`
	Rows      int      `json:"rows"`
	Files     []string `json:"files"`
	Vendors   []string `json:"vendors"`
	Note      string   `json:"note"`
}

// 厂商导出模板：三家厂商字段名各写各的。
type vendorSpec struct {
	Name     string
	Columns  []string
	Encoding string // utf-8 | gb18030
	TimeFmt  string
	ItemCode string
}

// vendors 是三家厂商的字段名变体。
var vendors = []vendorSpec{
	{Name: "vendor_a", Columns: []string{"asset_no", "check_time", "item_code", "quantity", "device_name"}, Encoding: "utf-8", TimeFmt: "2006-01-02 15:04:05", ItemCode: "IMG-"},
	{Name: "vendor_b", Columns: []string{"device_no", "ts", "code", "qty"}, Encoding: "gb18030", TimeFmt: "2006/01/02 15:04", ItemCode: "LAB-"},
	{Name: "vendor_c", Columns: []string{"设备编号", "使用时间", "项目编码", "数量", "设备名称"}, Encoding: "utf-8", TimeFmt: "2006-01-02T15:04:05", ItemCode: "US-"},
}

// deviceProfile 描述一台设备的用量形态。
type deviceProfile struct {
	AssetNo string
	Vendor  int
	Name    string
	Model   string
	Dept    string
	Status  string
	Install time.Time
	Kind    string // normal | idle | sparse | seasonal
	Alias   string
}

// Generate 生成压力集并落盘，返回清单。
func Generate(opts Options) (Manifest, error) {
	if opts.Devices <= 0 || opts.Days <= 0 {
		return Manifest{}, fmt.Errorf("设备台数与天数必须为正")
	}
	if opts.DateTag == "" {
		opts.DateTag = opts.Start.AddDate(0, 0, opts.Days-1).Format("2006-01-02")
	}
	rng := rand.New(rand.NewSource(opts.Seed))

	devices := buildDevices(opts, rng)
	usage := buildUsage(devices, opts, rng)

	inbox := filepath.Join(opts.OutDir, "usage-inbox", opts.DateTag)
	if err := os.MkdirAll(inbox, 0o755); err != nil {
		return Manifest{}, err
	}

	man := Manifest{Devices: opts.Devices, Days: opts.Days, DirtyRows: opts.Dirty, Note: "压力集：生成器造数，不参与通过判定，不得用于计算准确率"}

	// 三家厂商各导一份；脏行按厂商轮转投进去。
	dirtyBudget := opts.Dirty
	for vi, spec := range vendors {
		var sb strings.Builder
		sb.WriteString(strings.Join(spec.Columns, ","))
		sb.WriteString("\n")
		rows := 0
		for di, dev := range devices {
			if dev.Vendor != vi && !(di%10 == 0 && dev.Vendor == (vi+1)%len(vendors)) {
				continue
			}
			series := usage[dev.AssetNo]
			for day := 0; day < opts.Days; day++ {
				v := series[day]
				ts := opts.Start.AddDate(0, 0, day).Add(9 * time.Hour)
				sb.WriteString(formatRow(spec, dev, ts, v))
				sb.WriteString("\n")
				rows++
			}
		}
		// 脏行：分散投进各厂商导出，行号与内容都不同形态。
		for k := 0; k < dirtyBudget && k < dirtyPerVendor(opts.Dirty, len(vendors), vi); k++ {
			sb.WriteString(dirtyRow(len(sb.String())/40, k))
			sb.WriteString("\n")
			rows++
		}
		dirtyBudget -= dirtyPerVendor(opts.Dirty, len(vendors), vi)

		path := filepath.Join(inbox, spec.Name+".csv")
		if err := writeFile(path, []byte(sb.String()), spec.Encoding); err != nil {
			return Manifest{}, err
		}
		man.Files = append(man.Files, path)
		man.Rows += rows
		man.Vendors = append(man.Vendors, spec.Name+"/"+spec.Encoding)
	}

	// 资产台账：权威实体源，alias 列给出厂商侧编号。
	var lb strings.Builder
	lb.WriteString("asset_no,name,model,reg_cert_no,udi_di,dept_code,status,purchase_date,install_date,device_alias\n")
	for _, d := range devices {
		lb.WriteString(strings.Join([]string{
			d.AssetNo, d.Name, d.Model,
			"国械注准2020" + fmt.Sprintf("%06d", rng.Intn(900000)+100000),
			"(69)1081400" + fmt.Sprintf("%07d", rng.Intn(9000000)+1000000),
			d.Dept, d.Status,
			d.Install.AddDate(0, 0, -720).Format("2006-01-02"),
			d.Install.Format("2006-01-02"),
			d.Alias,
		}, ","))
		lb.WriteString("\n")
	}
	ledgerPath := filepath.Join(opts.OutDir, "asset_ledger.csv")
	if err := os.WriteFile(ledgerPath, []byte(lb.String()), 0o644); err != nil {
		return Manifest{}, err
	}
	man.Files = append(man.Files, ledgerPath)

	manPath := filepath.Join(opts.OutDir, "manifest.json")
	buf, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		return Manifest{}, err
	}
	if err := os.WriteFile(manPath, append(buf, '\n'), 0o644); err != nil {
		return Manifest{}, err
	}
	man.Files = append(man.Files, manPath)
	return man, nil
}

// dirtyPerVendor 把脏行条数分给各家厂商，余数留给前几家。
func dirtyPerVendor(total, vendors, idx int) int {
	base := total / vendors
	if idx < total%vendors {
		return base + 1
	}
	return base
}

// buildDevices 造设备台账。
func buildDevices(opts Options, rng *rand.Rand) []deviceProfile {
	models := []string{"DR-500", "US-9", "CT-64", "BA-800", "HD-400", "MDR-1", "ESU-300", "VENT-200", "HL-100", "BMD-2"}
	names := []string{"数字化X线摄影机", "全身超声诊断仪", "64排螺旋CT", "全自动生化分析仪", "血液透析机",
		"移动式DR", "高频电刀", "呼吸机", "钬激光碎石机", "超声骨密度仪"}
	statuses := []string{"在用", "在用", "在用", "在用", "闲置", "返修", "调拨"}
	kinds := []string{"normal", "normal", "normal", "normal", "idle", "sparse", "seasonal"}

	devices := make([]deviceProfile, 0, opts.Devices)
	for i := 0; i < opts.Devices; i++ {
		mi := rng.Intn(len(models))
		devices = append(devices, deviceProfile{
			AssetNo: fmt.Sprintf("ZC-2015-2%03d", i+1),
			Vendor:  i % len(vendors),
			Name:    names[mi],
			Model:   models[mi],
			Dept:    fmt.Sprintf("%d", 1001+rng.Intn(12)),
			Status:  statuses[rng.Intn(len(statuses))],
			Install: opts.Start.AddDate(0, 0, -rng.Intn(2000)-365),
			Kind:    kinds[rng.Intn(len(kinds))],
			Alias:   fmt.Sprintf("VN-%05d", 8000+i),
		})
	}
	return devices
}

// buildUsage 造每台设备每天的用量。
func buildUsage(devices []deviceProfile, opts Options, rng *rand.Rand) map[string][]float64 {
	out := map[string][]float64{}
	for _, d := range devices {
		series := make([]float64, opts.Days)
		base := float64(rng.Intn(16) + 4)
		for day := 0; day < opts.Days; day++ {
			switch d.Kind {
			case "idle":
				if day >= opts.Days/2 {
					series[day] = 0
				} else {
					series[day] = base
				}
			case "sparse":
				if day%3 == 0 {
					series[day] = base
				}
			case "seasonal":
				if (day+int(d.Install.Weekday()))%7 >= 5 {
					series[day] = 0
				} else {
					series[day] = base
				}
			default:
				series[day] = base + float64(rng.Intn(3))
			}
		}
		out[d.AssetNo] = series
	}
	return out
}

// formatRow 按厂商模板拼一行。
func formatRow(spec vendorSpec, d deviceProfile, ts time.Time, qty float64) string {
	timeText := ts.Format(spec.TimeFmt)
	switch spec.Name {
	case "vendor_a":
		return strings.Join([]string{d.Alias, timeText, spec.ItemCode + fmt.Sprintf("%03d", 1), fmt.Sprintf("%d", int(qty)), d.Name}, ",")
	case "vendor_b":
		return strings.Join([]string{d.Alias, timeText, spec.ItemCode + fmt.Sprintf("%03d", 2), fmt.Sprintf("%d", int(qty))}, ",")
	default:
		return strings.Join([]string{d.Alias, timeText, spec.ItemCode + fmt.Sprintf("%03d", 3), fmt.Sprintf("%d", int(qty)), d.Name}, ",")
	}
}

// dirtyRow 造一条脏行：缺列、空值、非法数值、非法时间、空编号、重复表头、超长字段。
func dirtyRow(seed, k int) string {
	forms := []string{
		"VN-08001,2025-05-01 08:00:00",                                                       // 缺列
		"VN-08002,2025-05-01 08:00:00,IMG-001,,数字X线摄影机",                                      // 空数量
		"VN-08003,2025-05-01 08:00:00,IMG-001,--,数字X线摄影机",                                    // 非法数量
		"VN-08004,昨天 08:00:00,IMG-001,3,数字X线摄影机",                                             // 非法时间
		",2025-05-01 08:00:00,IMG-001,3,数字X线摄影机",                                             // 空设备编号
		"asset_no,check_time,item_code,quantity,device_name",                                 // 重复表头
		"VN-08007,2025-05-01 08:00:00,IMG-001,3," + strings.Repeat("超长字段", 900) + ",数字X线摄影机", // 超长字段
		"VN-08008", // 只有一列
	}
	form := forms[k%len(forms)]
	if k >= len(forms) {
		// 重复形态但换内容，保证脏行条数可控、内容不重复。
		form = strings.Replace(form, "VN-08", fmt.Sprintf("VN-%02d", 100+k), 1)
	}
	return form
}

// writeFile 按指定编码落盘（GB18030 用于验证编码探测与回退）。
func writeFile(path string, data []byte, encoding string) error {
	if encoding == "gb18030" {
		enc := simplifiedchinese.GB18030.NewEncoder()
		out, _, err := transform.Bytes(enc, data)
		if err != nil {
			return err
		}
		data = out
	}
	return os.WriteFile(path, data, 0o644)
}
