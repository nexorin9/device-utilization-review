// Package doctor 是**运行环境体检**。
//
// 它回答另一个问题：**这套东西现在跑不跑得起来？**
//
// 为什么单列一条命令：医院信息科部署这套系统时，最耗时的不是装，是「装完
// 之后不知道哪里没配对」。配置项二十几个、目录四个、凭据位四个凭据 ——
// 靠人对着 YAML 一行行对，比对一处漏了、跑到半夜才发现「凭据没配」。
// 体检表把「缺什么写什么」一次性摆出来，贴进工单就能开工。
//
// 与 rulecheck 的分工：
//
//	doctor     看**环境**：配置、目录、凭据位、存储、规则集能不能装
//	rulecheck  看**口径**：改完的规则还认不认当初认下的那批用例
//
// 两条命令都只读现场，不改任何东西 —— 体检不是修复，修复要人来定。
//
// 三条纪律：
//
//  1. **缺什么写什么，不猜**：没配就说没配，不替科室填默认值。
//  2. **凭据只报「已设置 / 未设置」**：体检表是要贴进工单、发到群里的
//     东西，里面出现令牌等于发事故。
//  3. **不因为缺凭据就判死刑**：没配凭据只是 warn —— 厂商还没开放接口的
//     医院照样可以先跑文件投递那一路。真正判 fail 的只有「跑不起来」的
//     东西：配置文件读不出来、目录不存在、存储写不进去、规则装载不上。
package doctor

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"device-utilization-review/internal/config"
	"device-utilization-review/internal/rules/ruleset"
)

// Status 一条体检项的状态。
type Status string

const (
	// StatusOK 这项没问题。
	StatusOK Status = "ok"
	// StatusWarn 这项没配好，但不影响跑起来（缺凭据、上游还没接）。
	StatusWarn Status = "warn"
	// StatusFail 这项会让系统跑不起来。
	StatusFail Status = "fail"
)

// Check 一条体检项。
type Check struct {
	// Category 分类（配置 / 目录 / 凭据位 / 存储 / 规则集）。
	Category string `json:"category"`
	// Name 检查项名称。
	Name string `json:"name"`
	// Status 状态。
	Status Status `json:"status"`
	// Detail 说明：这一项现在是什么样、该怎么处理。
	Detail string `json:"detail"`
}

// Report 体检表。
type Report struct {
	// Checks 逐条体检项。
	Checks []Check `json:"checks"`
}

// OK 是否没有 fail 项。
func (r *Report) OK() bool {
	if r == nil {
		return false
	}
	for _, c := range r.Checks {
		if c.Status == StatusFail {
			return false
		}
	}
	return true
}

// Counts 三种状态的条数。
func (r *Report) Counts() (ok, warn, fail int) {
	if r == nil {
		return 0, 0, 0
	}
	for _, c := range r.Checks {
		switch c.Status {
		case StatusOK:
			ok++
		case StatusWarn:
			warn++
		case StatusFail:
			fail++
		}
	}
	return ok, warn, fail
}

// Failed 列出 fail 项。
func (r *Report) Failed() []Check {
	if r == nil {
		return nil
	}
	var out []Check
	for _, c := range r.Checks {
		if c.Status == StatusFail {
			out = append(out, c)
		}
	}
	return out
}

// Options 体检入参。
type Options struct {
	// ConfigPath 配置文件路径；为空则用默认路径，不存在时用内置默认值。
	ConfigPath string
	// LookupEnv 环境变量查询（凭据位只看键在不在，不看真值）。
	LookupEnv func(string) (string, bool)
	// RulesDir 规则集目录；为空则取配置里的 rules.dir。
	RulesDir string
}

// DefaultConfigPath 默认配置文件路径。
const DefaultConfigPath = "config/config.yaml"

// Run 跑一次体检。
//
// **体检不返回 error**：跑不起来也是一条体检结果（fail 项），不是一次异常。
// 让调用方拿到一份完整的表，比让它在中途报错退出强。
func Run(opts Options) *Report {
	rep := &Report{}
	lookup := opts.LookupEnv
	if lookup == nil {
		lookup = os.LookupEnv
	}

	// 一、配置文件。
	path := opts.ConfigPath
	if strings.TrimSpace(path) == "" {
		path = DefaultConfigPath
	}
	source := path
	if _, err := os.Stat(path); err != nil {
		source = path + "（不存在，按内置默认值体检）"
	}
	cfg, err := config.Load(path)
	if err != nil {
		// 配置文件不存在 → 退回内置默认值继续体检（warn，不是 fail）：
		// 「还没配」和「配错了」是两回事，后者才是部署事故。
		var ce *config.Error
		if errors.As(err, &ce) && ce.Code == config.CodeFileNotFound {
			def := config.Default()
			cfg = &def
			rep.add("配置", "配置文件", StatusWarn,
				fmt.Sprintf("%s 不存在，先按内置默认值体检；上线前请拷一份 config/config.example.yaml 过来", path))
		} else {
			rep.add("配置", "配置文件", StatusFail,
				fmt.Sprintf("装载 %s 失败: %v", path, err))
			return rep
		}
	} else {
		rep.add("配置", "配置文件", StatusOK, fmt.Sprintf("已装载 %s", source))
	}

	// 二、配置内容。
	rep.add("配置", "监听地址", StatusOK,
		fmt.Sprintf("%s（默认只听本机，对外暴露由院内反向代理承担）", cfg.Server.Addr))
	rep.checkBaseURL("设备采集接口", cfg.Ingest.DeviceGatewayBaseURL, "DEVICE_GATEWAY_TOKEN")
	rep.checkBaseURL("资产台账接口", cfg.Ingest.AssetBaseURL, "ASSET_TOKEN")
	rep.checkBaseURL("工单接口（出站写回）", cfg.Ingest.ITSMBaseURL, "ITSM_TOKEN")
	rep.checkBaseURL("HIS 检查台次接口", cfg.Ingest.HISBaseURL, "HIS_TOKEN")
	if strings.TrimSpace(cfg.Ingest.HISDSN) == "" {
		rep.add("配置", "HIS 只读视图", StatusWarn,
			"未配置 his_dsn：HIS 检查台次只能走 HTTP 聚合计数接口；配了只读视图才走视图优先")
	} else {
		rep.add("配置", "HIS 只读视图", StatusOK,
			fmt.Sprintf("视图 %s（驱动 %s）", orNone(cfg.Ingest.HISView), orNone(cfg.Ingest.HISSQLDriver)))
	}
	rep.add("配置", "判定口径", StatusOK,
		fmt.Sprintf("窗口 %d 天 / 阈值 %.2f / 持续 %d 天 / 基线 %s / 观察期 %d 天 / 评估周期 %s",
			cfg.Evaluation.WindowDays, cfg.Evaluation.Threshold, cfg.Evaluation.ForDays,
			orNone(cfg.Evaluation.BaselineAlgorithm), cfg.Evaluation.ObservationDays,
			cfg.Evaluation.Interval.String()))

	// 三、目录（存在 + 可写）。
	//
	// 运行期目录（投递 / 存储 / 导出）由服务启动时自动创建，所以「不存在」
	// 只是 warn —— 除非连上级目录都写不进去，那才是真跑不起来。
	rep.checkDir("投递目录", cfg.Ingest.UsageInboxDir, "ingest.usage_inbox_dir", true)
	rep.checkDir("事实存储目录", cfg.Store.Path, "store.path", true)
	rep.checkDir("导出目录", cfg.Report.OutDir, "report.out_dir", true)

	// 四、存储可写性：真写一个临时文件再删掉。
	rep.checkWritable("事实存储目录可写", cfg.Store.Path)

	// 五、规则集可加载。
	rulesDir := opts.RulesDir
	if strings.TrimSpace(rulesDir) == "" {
		rulesDir = cfg.Rules.Dir
	}
	rep.checkRules(rulesDir)

	// 六、凭据位：只报键名与「已设置 / 未设置」。
	store := cfg.CredentialStore(lookup)
	for _, c := range []struct {
		name string
		env  string
	}{
		{"设备采集令牌", cfg.Credentials.DeviceGatewayTokenEnv},
		{"资产台账令牌", cfg.Credentials.AssetTokenEnv},
		{"工单令牌", cfg.Credentials.ITSMTokenEnv},
		{"HIS 令牌", cfg.Credentials.HISTokenEnv},
	} {
		if store.Present(c.env) {
			rep.add("凭据位", c.name, StatusOK, fmt.Sprintf("%s 已设置", c.env))
			continue
		}
		rep.add("凭据位", c.name, StatusWarn,
			fmt.Sprintf("%s 未设置：这一路取数会落 CONFIG_MISSING_CREDENTIAL，接入前必须配上", c.env))
	}
	return rep
}

// add 追加一条体检项。
func (r *Report) add(category, name string, status Status, detail string) {
	r.Checks = append(r.Checks, Check{
		Category: category,
		Name:     name,
		Status:   status,
		Detail:   detail,
	})
}

// checkBaseURL 检查一个上游基址。
//
// 没配基址只是 warn：厂商接口还没开放、只跑文件投递那一路，都是常态。
// 配了基址但凭据没配，才是要盯着的事 —— 单独在凭据位那一栏报。
func (r *Report) checkBaseURL(name, baseURL, envName string) {
	if strings.TrimSpace(baseURL) == "" {
		r.add("配置", name, StatusWarn,
			fmt.Sprintf("未配置基址：这一路取数会落 CONFIG_PATH_NOT_FOUND；凭据位是 %s", envName))
		return
	}
	r.add("配置", name, StatusOK, baseURL)
}

// checkDir 检查一个目录：存在吗、能写吗。
//
// autoCreate 为真表示这是运行期目录（服务启动时会自动建），「不存在」只
// 是 warn；为假表示这是随产品发布的目录（规则集目录），缺了就是部署不
// 完整，判 fail。
func (r *Report) checkDir(name, dir, field string, autoCreate bool) {
	if strings.TrimSpace(dir) == "" {
		r.add("目录", name, StatusWarn, fmt.Sprintf("%s 未配置", field))
		return
	}
	info, err := os.Stat(dir)
	if err != nil {
		if !autoCreate {
			r.add("目录", name, StatusFail, fmt.Sprintf("%s 路径不存在：%s（%s）", field, dir, err))
			return
		}
		if ancestor, ok := writableAncestor(dir); ok {
			r.add("目录", name, StatusWarn,
				fmt.Sprintf("%s 路径不存在：%s（服务启动时会自动创建；上级目录 %s 可写）", field, dir, ancestor))
			return
		}
		r.add("目录", name, StatusFail,
			fmt.Sprintf("%s 路径不存在：%s，且上级目录写不进去，服务启动时建不出来", field, dir))
		return
	}
	if !info.IsDir() {
		r.add("目录", name, StatusFail, fmt.Sprintf("%s 路径不是目录：%s", field, dir))
		return
	}
	r.add("目录", name, StatusOK, fmt.Sprintf("%s：%s", field, dir))
}

// writableAncestor 找最近一个存在的上级目录，看它能不能写。
//
// 返回 (上级目录, 能否写)。一个都找不到（路径从根起就不存在）时返回
// ("", false)。
func writableAncestor(dir string) (string, bool) {
	cur := filepath.Clean(dir)
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", false
		}
		cur = parent
		info, err := os.Stat(cur)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			return "", false
		}
		f, err := os.CreateTemp(cur, ".doctor-probe-*")
		if err != nil {
			return cur, false
		}
		name := f.Name()
		_ = f.Close()
		_ = os.Remove(name)
		return cur, true
	}
}

// checkWritable 检查目录真的能写：写一个临时文件再删掉。
//
// 只看目录存在是不够的 —— 挂载只读、属主不对、磁盘满，三种情况
// os.Stat 都看不出来，真到写事实行的时候才炸。
func (r *Report) checkWritable(name, dir string) {
	if strings.TrimSpace(dir) == "" {
		r.add("存储", name, StatusWarn, "存储目录未配置")
		return
	}
	if _, err := os.Stat(dir); err != nil {
		if ancestor, ok := writableAncestor(dir); ok {
			r.add("存储", name, StatusWarn,
				fmt.Sprintf("存储目录 %s 还不存在，服务启动时会建出来（上级目录 %s 可写）", dir, ancestor))
			return
		}
		r.add("存储", name, StatusFail,
			fmt.Sprintf("存储目录 %s 不存在，且上级目录写不进去，服务启动时建不出来", dir))
		return
	}
	f, err := os.CreateTemp(dir, ".doctor-write-*")
	if err != nil {
		r.add("存储", name, StatusFail,
			fmt.Sprintf("存储目录 %s 写不进去: %v（检查挂载权限与磁盘空间）", dir, err))
		return
	}
	name2 := f.Name()
	_ = f.Close()
	if err := os.Remove(name2); err != nil {
		r.add("存储", name, StatusWarn,
			fmt.Sprintf("存储目录 %s 能写，但临时文件 %s 删不掉（会被当成残留文件）", dir, filepath.Base(name2)))
		return
	}
	r.add("存储", name, StatusOK, fmt.Sprintf("存储目录 %s 可写", dir))
}

// checkRules 检查规则集目录能不能装上。
func (r *Report) checkRules(dir string) {
	if strings.TrimSpace(dir) == "" {
		r.add("规则集", "规则集目录", StatusWarn, "rules.dir 未配置")
		return
	}
	if _, err := os.Stat(dir); err != nil {
		r.add("规则集", "规则集目录", StatusFail,
			fmt.Sprintf("规则集目录 %s 不存在：规则集是随产品发布的，缺了就是部署不完整", dir))
		return
	}
	sets, err := ruleset.LoadDir(dir)
	if err != nil {
		r.add("规则集", "规则集目录", StatusFail, fmt.Sprintf("装载规则集目录 %s 失败: %v", dir, err))
		return
	}
	if len(sets) == 0 {
		r.add("规则集", "规则集目录", StatusWarn,
			fmt.Sprintf("规则集目录 %s 里没有 *.yaml 规则集文件：没有生效口径，闲置判定不启用", dir))
		return
	}
	r.add("规则集", "规则集目录", StatusOK,
		fmt.Sprintf("%s：%d 个规则集 / %d 条规则", dir, len(sets), countRules(sets)))
	for _, s := range sets {
		r.add("规则集", s.ID, StatusOK,
			fmt.Sprintf("版本 %s ｜ 生效 %s ｜ %d 条规则",
				s.Version, s.EffectiveAt.Format("2006-01-02"), len(s.Rules)))
	}
}

// countRules 统计规则条数。
func countRules(sets []*ruleset.Set) int {
	n := 0
	for _, s := range sets {
		n += len(s.Rules)
	}
	return n
}

// orNone 空串给个说明而不是空着。
func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "（未配置）"
	}
	return s
}
