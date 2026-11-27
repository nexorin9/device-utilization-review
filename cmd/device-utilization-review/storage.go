package main

// 存储运维的两个子命令：retention（保留期清理）与 capacity（容量用例）。
//
// 为什么要有这两个命令：
//
//	retention —— 常驻服务天天在收数据，事实按日分片一天天堆。盘不会自己
//	             变大，过期分片必须有人删。但删之前要确认水位已经走过
//	             这一片 —— 还有来源没消费到这一天的数据，删了就补不回来。
//	             这条纪律是「宁可多留，不可删错」。
//	capacity  —— 判定要按设备、按时间窗反复取同一批流水。库里躺着多少行、
//	             取一次要多久，决定这套系统是不是真的扛得住一线的量。
//	             容量数字必须能复现、能进评审材料，所以它是一条命令，
//	             不只是测试里的一次性数字。

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"device-utilization-review/internal/store"
)

// retentionOptions retention 子命令的参数。
type retentionOptions struct {
	// storeDir 事实库存放目录。
	storeDir string
	// backend 存储后端：sqlite | file。
	backend string
	// configPath 配置文件路径。
	configPath string
	// days 保留期天数（<=0 表示只按水位卡）。
	days int
	// minKeep 至少保留几个最新分片。
	minKeep int
	// shardDays 分片粒度（天）。
	shardDays int
	// apply 是否真的删（缺省只出计划）。
	apply bool
	// jsonOutput 机器可读输出。
	jsonOutput bool
}

// retentionReport retention 子命令的输出（--json 时打印）。
type retentionReport struct {
	// Store 事实库落盘位置。
	Store string `json:"store"`
	// Backend 后端名。
	Backend string `json:"backend"`
	// RetentionDays 生效的保留期天数。
	RetentionDays int `json:"retention_days"`
	// MinKeep 生效的保底片数。
	MinKeep int `json:"min_keep"`
	// SafeHorizon 安全水位线（各来源消费时点里最落后的那个）。
	SafeHorizon string `json:"safe_horizon"`
	// HasWatermark 有没有记过水位。
	HasWatermark bool `json:"has_watermark"`
	// BlockedBy 最落后的来源。
	BlockedBy string `json:"blocked_by"`
	// Sources 参与判定的来源清单。
	Sources []string `json:"sources"`
	// Cutoff 分界点。
	Cutoff string `json:"cutoff"`
	// Eligible 计划删掉的分片。
	Eligible []retentionShard `json:"eligible"`
	// Kept 保留的分片与原因。
	Kept []retentionKept `json:"kept"`
	// Dropped 实际删掉的分片（--apply 时）。
	Dropped []retentionShard `json:"dropped"`
	// Applied 是否真的执行了删除。
	Applied bool `json:"applied"`
}

// retentionShard 分片清单里的一项。
type retentionShard struct {
	Name  string `json:"name"`
	Start string `json:"start"`
	End   string `json:"end"`
	Rows  int    `json:"rows"`
}

// retentionKept 保留的分片与原因。
type retentionKept struct {
	Name   string `json:"name"`
	Start  string `json:"start"`
	Rows   int    `json:"rows"`
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

// runRetention 保留期清理：先出计划，--apply 才真删。
func runRetention(args []string) error {
	fs := flag.NewFlagSet("retention", flag.ContinueOnError)
	storeDir := fs.String("store", "", "事实库存放目录（缺省取配置 store.path，再缺省 data/facts）")
	backend := fs.String("backend", "", "存储后端：sqlite | file（缺省取配置 store.backend）")
	configPath := fs.String("config", "", "配置文件路径（缺省 config/config.yaml，不存在则用内置默认值）")
	days := fs.Int("days", 0, "保留期天数（缺省取配置 store.retention_days；0 表示只按水位卡）")
	minKeep := fs.Int("min-keep", 0, "至少保留几个最新分片（缺省取配置 store.min_keep_shards）")
	shardDays := fs.Int("shard-days", 0, "分片粒度（天）（缺省取配置 store.shard_days）")
	apply := fs.Bool("apply", false, "真的删掉过期分片（缺省只出计划，不动数据）")
	jsonOutput := fs.Bool("json", false, "机器可读输出（JSON）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	opts := retentionOptions{
		storeDir:   *storeDir,
		backend:    *backend,
		configPath: *configPath,
		days:       *days,
		minKeep:    *minKeep,
		shardDays:  *shardDays,
		apply:      *apply,
		jsonOutput: *jsonOutput,
	}
	return runRetentionWith(opts)
}

// runRetentionWith 真正的执行逻辑（与命令行参数解耦，便于测试）。
func runRetentionWith(opts retentionOptions) error {
	ctx := context.Background()

	dir, backend := opts.storeDir, opts.backend
	retentionDays, minKeep, shardDays := opts.days, opts.minKeep, opts.shardDays
	if cfg, err := loadRuntimeConfig(opts.configPath); err == nil {
		if dir == "" {
			dir = cfg.Store.Path
		}
		if backend == "" {
			backend = cfg.Store.Backend
		}
		if retentionDays == 0 {
			retentionDays = cfg.Store.RetentionDays
		}
		if minKeep == 0 {
			minKeep = cfg.Store.MinKeepShards
		}
		if shardDays == 0 {
			shardDays = cfg.Store.ShardDays
		}
	}
	if dir == "" {
		dir = "data/facts"
	}
	if backend == "" {
		backend = store.BackendSQLite
	}
	if shardDays <= 0 {
		shardDays = 1
	}

	st, err := store.Open(backend, store.Options{Dir: dir, ShardDays: shardDays})
	if err != nil {
		return fmt.Errorf("打开事实库失败: %w", err)
	}
	defer st.Close()

	policy := store.RetentionPolicy{
		Days:      retentionDays,
		MinKeep:   minKeep,
		ShardDays: shardDays,
	}

	// 计划与执行分开：先算清楚「打算删哪几片、为什么别的留下」，再决定
	// 动不动手。缺省只出计划 —— 删数据这件事要人点头。
	plan, err := store.PlanRetention(ctx, st, policy)
	if err != nil {
		return fmt.Errorf("算保留期清理计划失败: %w", err)
	}
	var dropped []store.Shard
	if opts.apply {
		_, dropped, err = store.ApplyRetention(ctx, st, policy)
		if err != nil {
			return fmt.Errorf("执行保留期清理失败: %w", err)
		}
	}

	report := retentionReport{
		Store:         storePath(st),
		Backend:       store.BackendName(st),
		RetentionDays: retentionDays,
		MinKeep:       minKeep,
		SafeHorizon:   "",
		HasWatermark:  plan.HasWatermark,
		BlockedBy:     plan.BlockedBy,
		Sources:       plan.Sources,
		Applied:       opts.apply,
	}
	if plan.HasWatermark {
		report.SafeHorizon = plan.SafeHorizon.Format("2006-01-02 15:04")
	}
	if !plan.Cutoff.IsZero() {
		report.Cutoff = plan.Cutoff.Format("2006-01-02")
	}
	for _, sh := range plan.Eligible {
		report.Eligible = append(report.Eligible, retentionShard{
			Name:  sh.Name,
			Start: sh.Start.Format("2006-01-02"),
			End:   sh.End.Add(-time.Second).Format("2006-01-02"),
			Rows:  sh.Rows,
		})
	}
	for _, k := range plan.Kept {
		report.Kept = append(report.Kept, retentionKept{
			Name:   k.Shard.Name,
			Start:  k.Shard.Start.Format("2006-01-02"),
			Rows:   k.Shard.Rows,
			Reason: k.Reason,
			Detail: k.Detail,
		})
	}
	for _, sh := range dropped {
		report.Dropped = append(report.Dropped, retentionShard{
			Name:  sh.Name,
			Start: sh.Start.Format("2006-01-02"),
			End:   sh.End.Add(-time.Second).Format("2006-01-02"),
			Rows:  sh.Rows,
		})
	}

	if opts.jsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}

	fmt.Printf("事实库: %s（后端 %s）\n", report.Store, report.Backend)
	fmt.Printf("保留期: %d 天（保底留 %d 片最新的）\n", report.RetentionDays, report.MinKeep)
	if report.HasWatermark {
		fmt.Printf("安全水位线: %s（最落后的来源 %s）\n", report.SafeHorizon, report.BlockedBy)
	} else {
		fmt.Printf("安全水位线: 还没记过水位 —— 一片都不删（来源还没消费过，删了补不回来）\n")
	}
	if len(report.Sources) > 0 {
		fmt.Printf("参与判定的来源: %v\n", report.Sources)
	}
	fmt.Printf("计划删 %d 片，保留 %d 片\n", len(report.Eligible), len(report.Kept))
	for _, k := range report.Kept {
		fmt.Printf("  留 %s（%s ~ %s）%d 行 —— %s\n", k.Name, k.Start, k.Start, k.Rows, k.Detail)
	}
	if opts.apply {
		fmt.Printf("已删 %d 片\n", len(report.Dropped))
		for _, d := range report.Dropped {
			fmt.Printf("  删 %s（%s ~ %s）%d 行\n", d.Name, d.Start, d.End, d.Rows)
		}
	} else {
		fmt.Printf("（未加 --apply，只出计划，没有动数据）\n")
	}
	return nil
}

// capacityOptions capacity 子命令的参数。
type capacityOptions struct {
	// storeDir 事实库存放目录。
	storeDir string
	// backend 存储后端：sqlite | file。
	backend string
	// devices 设备台数。
	devices int
	// days 覆盖天数。
	days int
	// vendors 厂商家数（字段名变体）。
	vendors int
	// samplesPerDay 每台设备每天的采样点数。
	samplesPerDay int
	// out 报告落盘路径（空则只打印）。
	out string
	// jsonOutput 机器可读输出（JSON）。
	jsonOutput bool
}

// runCapacity 容量用例：真实规模写入 + 按设备与窗口回查，报数字。
func runCapacity(args []string) error {
	fs := flag.NewFlagSet("capacity", flag.ContinueOnError)
	storeDir := fs.String("store", "", "事实库存放目录（缺省 data/capacity）")
	backend := fs.String("backend", "", "存储后端：sqlite | file（缺省 sqlite）")
	devices := fs.Int("devices", store.CapacityDevices, "设备台数")
	days := fs.Int("days", store.CapacityDays, "覆盖天数")
	vendors := fs.Int("vendors", store.CapacityVendors, "厂商家数（字段名变体）")
	samplesPerDay := fs.Int("samples-per-day", store.CapacitySamplesPerDay, "每台设备每天的采样点数")
	out := fs.String("out", "", "报告落盘路径（JSON）")
	jsonOutput := fs.Bool("json", false, "机器可读输出（JSON，直接打到标准输出）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	opts := capacityOptions{
		storeDir:      *storeDir,
		backend:       *backend,
		devices:       *devices,
		days:          *days,
		vendors:       *vendors,
		samplesPerDay: *samplesPerDay,
		out:           *out,
		jsonOutput:    *jsonOutput,
	}
	return runCapacityWith(opts)
}

// runCapacityWith 真正的执行逻辑（与命令行参数解耦，便于测试）。
func runCapacityWith(opts capacityOptions) error {
	ctx := context.Background()
	dir := opts.storeDir
	if dir == "" {
		dir = "data/capacity"
	}
	backend := opts.backend
	if backend == "" {
		backend = store.BackendSQLite
	}

	st, err := store.Open(backend, store.Options{Dir: dir, ShardDays: 1})
	if err != nil {
		return fmt.Errorf("打开事实库失败: %w", err)
	}
	defer st.Close()

	res, err := store.RunCapacity(ctx, st, store.CapacityOptions{
		Devices:       opts.devices,
		Days:          opts.days,
		Vendors:       opts.vendors,
		SamplesPerDay: opts.samplesPerDay,
	})
	if err != nil {
		return err
	}

	if opts.out != "" {
		if err := os.MkdirAll(filepath.Dir(opts.out), 0o755); err != nil {
			return fmt.Errorf("建报告目录失败: %w", err)
		}
		body, err := json.MarshalIndent(res, "", "  ")
		if err != nil {
			return fmt.Errorf("序列化容量报告失败: %w", err)
		}
		if err := os.WriteFile(opts.out, append(body, '\n'), 0o644); err != nil {
			return fmt.Errorf("写容量报告失败: %w", err)
		}
	}

	if opts.jsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}

	o := res.Options
	fmt.Printf("容量用例（后端 %s，库 %s）\n", store.BackendName(st), storePath(st))
	fmt.Printf("规模: %d 台设备 × %d 天 × %d 家厂商字段名变体 × 每天 %d 个采样点\n",
		o.Devices, o.Days, o.Vendors, o.SamplesPerDay)
	fmt.Printf("生成事实行: %d 行\n", res.Generated)
	fmt.Printf("写入: %d 行（幂等去重 %d 行），涉及 %d 个日分片，耗时 %s（%.0f 行/秒）\n",
		res.Written, res.Duplicate, res.Shards, res.WriteElapsed, res.WriteRowsPerSec)
	fmt.Printf("回查: %d 个窗口（每台设备 %d 天）取回 %d 行，耗时 %s（%.0f 行/秒）\n",
		res.QueryWindows, res.QueryWindowDays, res.QueryRows, res.QueryElapsed, res.QueryRowsPerSec)
	if opts.out != "" {
		fmt.Printf("报告: %s\n", opts.out)
	}
	return nil
}
