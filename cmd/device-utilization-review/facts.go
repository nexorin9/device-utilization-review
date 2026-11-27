package main

// facts 子命令：把厂商投递的流水落进本地事实库，并按设备取回。
//
// 为什么要有这一步：判定要「按设备 + 按时间窗」反复取同一批流水 ——
// 近期窗口、基线窗口、观察期、证据附页各取一次。流水分片堆在目录里时，
// 每取一次都要重扫一遍 CSV；落进按日分片的库之后，取数变成一条带索引的
// 查询，而且判定结论、证据行、派工单能指着库里同一行流水说。
//
// 这一步同时记水位：每个投递文件读到第几行写进库，进程重启后按水位
// 续跑 —— 已读过的部分不重复消费，读漏的不丢。

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"device-utilization-review/internal/errcode"
	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/store"
)

// factsOptions facts 子命令的参数。
type factsOptions struct {
	// samples 样例 / 投递目录。
	samples string
	// storeDir 事实库存放目录。
	storeDir string
	// backend 存储后端：sqlite | file（缺省取配置 store.backend）。
	backend string
	// configPath 配置文件路径。
	configPath string
	// device 只看某台设备（资产编号）。
	device string
	// windowDays 回看窗口天数。
	windowDays int
	// noResume 关掉水位续跑（缺省是开的）。
	//
	// 用「关掉」而不是「打开」做字段名：零值即默认行为，命令行与测试
	// 里的默认值不会各走各的。
	noResume bool
	// jsonOutput 机器可读输出。
	jsonOutput bool
}

// factsReport facts 子命令的输出（--json 时打印）。
type factsReport struct {
	// Written 新写入行数。
	Written int `json:"written"`
	// Duplicate 幂等去重跳过行数。
	Duplicate int `json:"duplicate"`
	// Shards 本次涉及的分片数。
	Shards int `json:"shards"`
	// TotalRows 库里事实总行数。
	TotalRows int `json:"total_rows"`
	// ShardList 分片清单。
	ShardList []factsShard `json:"shard_list"`
	// Watermarks 水位清单。
	Watermarks []factsWatermark `json:"watermarks"`
	// Resume 续跑摘要。
	Resume store.ResumeSummary `json:"resume"`
	// DeviceQuery 单设备回查结果。
	DeviceQuery *factsDeviceQuery `json:"device_query,omitempty"`
}

// factsShard 分片清单里的一项。
type factsShard struct {
	Name  string `json:"name"`
	Start string `json:"start"`
	End   string `json:"end"`
	Rows  int    `json:"rows"`
}

// factsWatermark 水位清单里的一项。
type factsWatermark struct {
	Source string `json:"source"`
	Kind   string `json:"kind"`
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Cursor string `json:"cursor,omitempty"`
	At     string `json:"at"`
}

// factsDeviceQuery 单设备回查结果。
type factsDeviceQuery struct {
	AssetNo     string `json:"asset_no"`
	Rows        int    `json:"rows"`
	LatestTS    string `json:"latest_ts"`
	LatestValue string `json:"latest_value"`
	LatestRef   string `json:"latest_ref"`
	LatestSrc   string `json:"latest_source"`
}

// runFacts 落事实 + 记水位 + 回查。
func runFacts(args []string) error {
	fs := flag.NewFlagSet("facts", flag.ContinueOnError)
	samples := fs.String("samples", "tests/samples", "样例/投递目录")
	storeDir := fs.String("store", "", "事实库存放目录（缺省取配置 store.path，再缺省 data/facts）")
	backend := fs.String("backend", "", "存储后端：sqlite | file（缺省取配置 store.backend，再缺省 sqlite）")
	configPath := fs.String("config", "", "配置文件路径（缺省 config/config.yaml，不存在则用内置默认值）")
	device := fs.String("device", "", "只看某台设备（资产编号）：打印窗口内条数与最近一次使用")
	windowDays := fs.Int("window-days", 30, "回看窗口天数")
	resume := fs.Bool("resume", true, "按水位续跑：已消费过的行不再重复处理（--no-resume 强制全量重跑）")
	jsonOutput := fs.Bool("json", false, "机器可读输出（JSON）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	opts := factsOptions{
		samples:    *samples,
		storeDir:   *storeDir,
		backend:    *backend,
		configPath: *configPath,
		device:     *device,
		windowDays: *windowDays,
		noResume:   !*resume,
		jsonOutput: *jsonOutput,
	}
	return runFactsWith(opts)
}

// runFactsWith 真正的执行逻辑（与命令行参数解耦，便于测试）。
func runFactsWith(opts factsOptions) error {
	ctx, err := loadBindingContext(opts.samples, ledgerFileName, rosterFileName, "", "")
	if err != nil {
		return err
	}

	dir, backend := opts.storeDir, opts.backend
	if dir == "" || backend == "" {
		cfgDir, cfgBackend := storeTargetFromConfig(opts.configPath)
		if dir == "" {
			dir = cfgDir
		}
		if backend == "" {
			backend = cfgBackend
		}
	}
	if backend == "" {
		backend = store.BackendSQLite
	}

	st, err := store.Open(backend, store.Options{Dir: dir, ShardDays: 1})
	if err != nil {
		return fmt.Errorf("打开事实库失败: %w", err)
	}
	defer st.Close()

	facts := ctx.Built.Facts

	// 水位续跑：读回各来源已消费到的位置，丢掉已消费过的行。
	//
	// 常驻服务不是跑一次就退的脚本 —— 收数据、评估、写回都在一个进程里，
	// 进程随时可能重启（发版、机器重启、内存回收）。重启后如果从头再消费
	// 一遍，同一批流水会被处理两次。
	//
	// 两道防线：水位（本层，主防线）+ 事实行幂等键（兜底）。水位可能
	// 没记或记错，幂等去重保证同一批流水重投一次不会变成两倍数据。
	bg := context.Background()
	points, err := store.ResumePoints(bg, st)
	if err != nil {
		return fmt.Errorf("读续跑位置失败: %w", err)
	}
	keptRows, skipped := ctx.FileDrop.Rows, 0
	if !opts.noResume {
		keptRows, skipped = store.FilterResumedRows(points, ctx.FileDrop.Rows)
		if skipped > 0 {
			// 只处理还没消费过的行。
			facts = ctx.Binder.BuildFacts(keptRows).Facts
		}
	}

	stats, err := st.Put(bg, facts)
	if err != nil {
		return fmt.Errorf("写入事实库失败: %w", err)
	}

	// 水位：每个投递文件记到「读到第几行」，并记下覆盖到的事实时点。
	//
	// 覆盖时点是清理的依据：只有水位走过这一天的分片，那一片才可以删。
	now := time.Now().UTC()
	for _, f := range ctx.FileDrop.PerFile {
		source := filepath.Base(f.Path)
		w := store.NextWatermark(points, source, f.Path,
			maxLineOf(keptRows, f.Path), maxTSOf(facts, f.Path), now)
		if err := st.SaveWatermark(bg, w); err != nil {
			return fmt.Errorf("记水位失败: %w", err)
		}
	}

	shards, err := st.Shards(context.Background())
	if err != nil {
		return fmt.Errorf("列分片失败: %w", err)
	}
	total := 0
	for _, sh := range shards {
		total += sh.Rows
	}
	wms, err := st.Watermarks(context.Background())
	if err != nil {
		return fmt.Errorf("读水位失败: %w", err)
	}

	report := factsReport{
		Written:    stats.Written,
		Duplicate:  stats.Duplicate,
		Shards:     stats.Shards,
		TotalRows:  total,
		ShardList:  make([]factsShard, 0, len(shards)),
		Watermarks: make([]factsWatermark, 0, len(wms)),
		Resume:     store.SummarizeResume(points, len(keptRows), skipped),
	}
	for _, sh := range shards {
		report.ShardList = append(report.ShardList, factsShard{
			Name:  sh.Name,
			Start: sh.Start.Format("2006-01-02"),
			End:   sh.End.Add(-time.Second).Format("2006-01-02"),
			Rows:  sh.Rows,
		})
	}
	for _, w := range wms {
		report.Watermarks = append(report.Watermarks, factsWatermark{
			Source: w.Source,
			Kind:   w.Kind,
			Path:   w.Path,
			Line:   w.Line,
			Cursor: w.Cursor,
			At:     w.At.Format("2006-01-02 15:04"),
		})
	}

	// 单设备回查：窗口内多少条、最近一次用在哪一行。
	var degraded error
	if opts.device != "" {
		to := latestFactTime(facts)
		from := to.AddDate(0, 0, -opts.windowDays)
		rows, err := st.Query(context.Background(), store.Query{
			EntityKey: opts.device,
			From:      from,
			To:        to,
		})
		if err != nil {
			// 坏分片：能读到的行仍然有效，但这一期数据不完整 —— 记下来，
			// 报告照常打印，退出码非零。
			if !isShardCorrupt(err) {
				return fmt.Errorf("查设备事实失败: %w", err)
			}
			degraded = err
		}
		q := &factsDeviceQuery{AssetNo: opts.device, Rows: len(rows)}
		latest, ok, err := st.LatestUsage(context.Background(), opts.device)
		if err != nil {
			return fmt.Errorf("查最近一次使用失败: %w", err)
		}
		if ok {
			q.LatestTS = latest.TS.Format("2006-01-02 15:04")
			q.LatestValue = fmt.Sprintf("%.2f", latest.Value)
			q.LatestRef = latest.RowRef.String()
			q.LatestSrc = latest.Source
		}
		report.DeviceQuery = q
	}

	if opts.jsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}

	fmt.Printf("事实库: %s（后端 %s）\n", storePath(st), store.BackendName(st))
	fmt.Printf("写入: %d 行（幂等去重 %d 行，涉及 %d 个日分片）\n", stats.Written, stats.Duplicate, stats.Shards)
	if !opts.noResume {
		fmt.Printf("续跑: %d 个来源有水位记录，本轮跳过已消费 %d 行，还需处理 %d 行\n",
			report.Resume.Sources, report.Resume.SkippedRows, report.Resume.KeptRows)
	} else {
		fmt.Printf("续跑: 已关闭（--no-resume），本轮全量重跑 %d 行\n", len(keptRows))
	}
	fmt.Printf("库内事实总行数: %d\n", total)
	fmt.Printf("日分片:\n")
	for _, sh := range report.ShardList {
		fmt.Printf("  %s（%s ~ %s）%d 行\n", sh.Name, sh.Start, sh.End, sh.Rows)
	}
	fmt.Printf("水位（各来源已消费到的位置）:\n")
	for _, w := range report.Watermarks {
		if w.Kind == store.WatermarkKindCursor {
			fmt.Printf("  %s：游标 %s（%s）\n", w.Source, w.Cursor, w.At)
			continue
		}
		fmt.Printf("  %s：读到第 %d 行（%s）\n", w.Source, w.Line, w.At)
	}
	if q := report.DeviceQuery; q != nil {
		fmt.Printf("设备 %s：窗口内 %d 条事实\n", q.AssetNo, q.Rows)
		if q.LatestTS != "" {
			fmt.Printf("  最近一次使用：%s（量值 %s，来源 %s，证据行 %s）\n",
				q.LatestTS, q.LatestValue, q.LatestSrc, q.LatestRef)
		} else {
			fmt.Printf("  最近一次使用：库里没有这台设备的流水\n")
		}
	}
	// 坏分片报警：坏分片里的数据不算数，这期数据不能据此出闲置结论。
	if cr, ok := st.(store.CorruptReporter); ok {
		corrupt, err := cr.CorruptShards(context.Background())
		if err != nil {
			return fmt.Errorf("读坏分片清单失败: %w", err)
		}
		for _, sh := range corrupt {
			fmt.Printf("⚠ 分片 %s 读不出来，已跳过并计数；这期数据不完整\n", sh.Name)
			if degraded == nil {
				degraded = fmt.Errorf("分片 %s 读不出来，这期数据不完整", sh.Name)
			}
		}
	}
	if degraded != nil {
		return degraded
	}
	return nil
}

// isShardCorrupt 判断错误是不是「分片读不出来」。
func isShardCorrupt(err error) bool {
	var se *errcode.Error
	if !errors.As(err, &se) {
		return false
	}
	return se.Code == errcode.CodeStoreShardCorrupt
}

// storePath 后端的落盘位置（拿不到就报后端名，不让这一行变成空白）。
func storePath(s store.Store) string {
	if p, ok := s.(store.Pathed); ok {
		return p.Path()
	}
	return store.BackendName(s)
}

// storeTargetFromConfig 从配置里取存储目录与后端名。
//
// 拿不到就退回 data/facts + sqlite —— 让「先跑起来看看」这条路也通。
func storeTargetFromConfig(configPath string) (dir string, backend string) {
	cfg, err := loadRuntimeConfig(configPath)
	if err != nil {
		return "data/facts", "sqlite"
	}
	if cfg.Store.Path == "" {
		dir = "data/facts"
	} else {
		dir = cfg.Store.Path
	}
	return dir, cfg.Store.Backend
}

// latestFactTime 取这批事实里最晚的时间；一批都没有时取当前时间。
func latestFactTime(facts []store.Fact) time.Time {
	var latest time.Time
	for _, f := range facts {
		if f.TS.After(latest) {
			latest = f.TS
		}
	}
	if latest.IsZero() {
		return time.Now().UTC()
	}
	return latest
}

// maxLineOf 某个来源这一轮消费到的最大行号。
//
// 水位记的是「读到第几行」：这一轮真正处理过的最后一行。下次续跑从
// 这一行之后接着读。没处理过任何行时返回 0（沿用旧水位）。
func maxLineOf(rows []ingest.RawRow, path string) int {
	max := 0
	for _, r := range rows {
		if r.Source != path {
			continue
		}
		if r.Line > max {
			max = r.Line
		}
	}
	return max
}

// maxTSOf 某个来源这一轮覆盖到的事实时点。
//
// 这是保留期清理的判据：只有水位走过这一天的分片，那一片才可以删。
// 一条都没有时返回零值 —— 清理会按「还没走到」处理，宁可多留不留错。
func maxTSOf(facts []store.Fact, path string) time.Time {
	var latest time.Time
	for _, f := range facts {
		if f.Source != path {
			continue
		}
		if f.TS.After(latest) {
			latest = f.TS
		}
	}
	return latest
}
