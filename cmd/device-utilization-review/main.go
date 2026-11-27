// Command device-utilization-review 是医学装备科设备使用强度判定系统的入口。
//
// 子命令（完整清单见 usage()）：
//
//	report       厂商流水 → 事实行 → 实体绑定 → 窄口径判定 → 带证据的判定清单
//	serve        常驻服务：浏览器实时页（应用外壳 + 设计令牌 + 图标 sprite）
//	collect      按配置真跑一轮取数（设备采集 / 资产台账 / HIS 聚合计数）
//	facts        厂商流水落进本地事实库（按日分片 + 水位续跑）
//	bindrate     绑定率体检表（覆盖了几台设备、哪家厂商编号最乱）
//	dispatch-log 查派单台账与键冲突队列（这台设备这一期派过单没有）
//	dispatch-ticket 人工确认后的幂等派单（真发 ITSM 工单，工单号落派单台账）
//	dispatch-replay 重投待写回队列里到点的任务（上游抖动没派出去的那批）
//	audit          查审计链：校验完整性 / 回放一台设备的判定与派单轨迹
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"device-utilization-review/internal/audit"
	"device-utilization-review/internal/config"
	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/ingest/filedrop"
	"device-utilization-review/internal/rules/ruleset"
	"device-utilization-review/internal/verdict"
	"device-utilization-review/internal/web"

	// 完整二进制带 SQLite 驱动（纯标准库的 file 后端不需要它）。
	_ "device-utilization-review/internal/store/sqlitedriver"
)

const (
	// usageFilePrefix 厂商流水投递文件的命名前缀。
	usageFilePrefix = "vendor_usage"
	// ledgerFileName 资产台账导出文件名（权威实体源）。
	ledgerFileName = "asset_ledger.csv"
	// rosterFileName 厂商设备名录文件名（待绑定候选的属性来源）。
	rosterFileName = "vendor_roster.csv"
	// defaultConfigPath 默认配置文件路径。
	defaultConfigPath = "config/config.yaml"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "report":
		err = runReport(os.Args[2:])
	case "monthly":
		err = runMonthly(os.Args[2:])
	case "appendix":
		err = runAppendix(os.Args[2:])
	case "bindrate":
		err = runBindRate(os.Args[2:])
	case "serve":
		err = runServe(os.Args[2:])
	case "collect":
		err = runCollect(os.Args[2:])
	case "facts":
		err = runFacts(os.Args[2:])
	case "baseline":
		err = runBaseline(os.Args[2:])
	case "select-baseline":
		err = runSelectBaseline(os.Args[2:])
	case "baseline-compare":
		err = runBaselineCompare(os.Args[2:])
	case "benchmark":
		err = runBenchmark(os.Args[2:])
	case "benchmark-gen":
		err = runBenchmarkGen(os.Args[2:])
	case "retention":
		err = runRetention(os.Args[2:])
	case "capacity":
		err = runCapacity(os.Args[2:])
	case "check-config":
		err = runCheckConfig(os.Args[2:])
	case "check-rules":
		err = runCheckRules(os.Args[2:])
	case "reload-rules":
		err = runReloadRules(os.Args[2:])
	case "rules-history":
		err = runRulesHistory(os.Args[2:])
	case "rulecheck":
		err = runRuleCheck(os.Args[2:])
	case "goldmatch":
		err = runGoldMatch(os.Args[2:])
	case "doctor":
		err = runDoctor(os.Args[2:])
	case "dispatch-log":
		err = runDispatchLog(os.Args[2:])
	case "dispatch-ticket":
		err = runDispatchTicket(os.Args[2:])
	case "dispatch-replay":
		err = runDispatchReplay(os.Args[2:])
	case "writeback":
		err = runWriteback(os.Args[2:])
	case "audit":
		err = runAudit(os.Args[2:])
	case "-h", "--help", "help":
		usage()
		return
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `医学装备科设备使用强度判定系统

用法:
  device-utilization-review report --samples <目录> --out <判定清单.csv> [选项]
  device-utilization-review monthly [--samples <目录>] [--out <月度清单.csv>] [--period <YYYY-MM>] [选项]
  device-utilization-review appendix [--samples <目录>] [--out <证据附页.xlsx>] [--period <YYYY-MM>] [选项]
  device-utilization-review bindrate [--samples <目录>] [--snapshot-dir <目录>] [选项]
  device-utilization-review serve [--config <配置文件>] [--addr 127.0.0.1:8420]
  device-utilization-review collect [--config <配置文件>] [--source all] [选项]
  device-utilization-review facts [--samples <目录>] [--store <目录>] [--device <资产编号>] [选项]
  device-utilization-review baseline [--samples <目录>] [--store <目录>] [--algorithm <算法>] [选项]
  device-utilization-review baseline-compare [--samples <目录>] [--out <对比表.csv>] [选项]
  device-utilization-review select-baseline --algorithm <算法> --by <署名> [选项]
  device-utilization-review select-baseline --list
  device-utilization-review retention [--store <目录>] [--days N] [--apply] [选项]
  device-utilization-review capacity [--store <目录>] [--devices N] [--days N] [选项]
  device-utilization-review check-config [--config <配置文件>]
  device-utilization-review check-rules [--rules <规则集目录>] [--json]
  device-utilization-review reload-rules [--rules <规则集文件>] [--cases <用例集目录>] --by <署名> [选项]
  device-utilization-review rules-history [--versions <版本档案目录>] [--set <规则集 id>]
  device-utilization-review rulecheck [--rules <规则集路径>] [--files <用例集路径>] [--verbose] [--json]
  device-utilization-review goldmatch [--cases <用例集路径>] [--out <报告.json>] [--override <口径覆盖.yaml>] [--json]
  device-utilization-review doctor [--config <配置文件>] [--rules <规则集目录>] [--json]
  device-utilization-review dispatch-log [--log <派单台账路径>] [--device <厂商编号> --rule <规则 id> --window-start <日期> --window-end <日期>]
  device-utilization-review dispatch-log --log <派单台账路径> --all
  device-utilization-review dispatch-log --log <派单台账路径> --conflicts <冲突队列路径>
  device-utilization-review dispatch-ticket --device <厂商编号> --asset <资产编号> --rule <规则 id> --rule-set-version <版本> --window-start <日期> --window-end <日期> --confirmed-by <确认人> --suggested-action <建议动作> --evidence <证据行> [选项]
  device-utilization-review dispatch-replay [--pending <待写回队列路径>] [--now <时刻>] [--dry-run] [选项]
  device-utilization-review writeback confirm --device <厂商编号> --asset <资产编号> --rule <规则 id> --rule-set-version <版本> --window-start <日期> --window-end <日期> --confirmed-by <确认人> --status <建议状态> --evidence <证据行> [选项]
  device-utilization-review writeback apply --device <厂商编号> --asset <资产编号> --rule <规则 id> --rule-set-version <版本> --window-start <日期> --window-end <日期> --ticket-no <工单号> --status <建议状态> --evidence <证据行> [选项]
  device-utilization-review writeback revert --device <厂商编号> --asset <资产编号> --rule <规则 id> --rule-set-version <版本> --window-start <日期> --window-end <日期> --reason <撤回原因> --by <撤回人> [选项]
  device-utilization-review writeback dismiss --device <厂商编号> --asset <资产编号> --rule <规则 id> --rule-set-version <版本> --window-start <日期> --window-end <日期> --reason <驳回原因> --by <驳回人>
  device-utilization-review writeback status --device <厂商编号> --rule <规则 id> --window-start <日期> --window-end <日期>
  device-utilization-review writeback status --all
  device-utilization-review audit --chain <审计链路径> [--verify | --device <厂商编号或资产编号> | --rule <规则 id> --from <时点> --to <时点>] [--json]
  device-utilization-review benchmark [--samples <目录>] [--out-dir <目录>] [选项]
  device-utilization-review benchmark-gen [--out <基准集目录>]

report 子命令读取厂商投递的设备流水与资产台账导出，按窄口径判定
（近 N 天日均使用量 < 自身同期基线 × 阈值），输出每行带证据行引用的判定清单。

monthly 子命令导出设备科每月要交的那份《设备使用情况与闲置设备清单》：
每行带设备名称、科室、结论、依据条款与证据行引用（点得回原始流水行），
并把确认人、工单号、处置状态（待确认 / 已派单 / 已驳回）并上。清单是
UTF-8 + BOM 的 CSV，Excel 直接打开不乱码；同一份输入两次导出逐字节一致，
归档时说得清哪份算数。

appendix 子命令导出清单的证据附页：每条命中一段（一个工作表），段里是这条
结论背后实际参与计算的原始流水行 —— 来源文件、原始行号、事实时间、数量、
归一后的维度，以及保真不改写的原始行文本。被驳回的项与「数据不全」的项
不进附页。附页是一份 xlsx（多表），Excel / WPS 直接打开。

bindrate 子命令算这套判定口径的覆盖面：绑定成功率（设备口径）与歧义率 /
拒收率 / 待绑定率（行口径），两个分母分开标注。加 --snapshot-dir 按日落一份
快照，加 --compare-with 与历史快照对比，看补完映射之后覆盖有没有上来。

serve 子命令起常驻服务：界面文件已编译进二进制，浏览器打开监听地址即见主屏。
配置来自 --config 指定的文件（缺省 config/config.yaml），可用 DUR_* 环境变量覆盖；
凭据只从环境变量读，配置文件里只放键名。

collect 子命令按配置真跑一轮取数：设备采集接口（使用事实）与资产台账接口
（权威实体源），打印接入统计与结构化错误码。加 --queue-dir <目录> 时，
事实行先过写入队列：内存装不下的落盘兜底，队列满时报可重试错误码而不丢数据。

facts 子命令把厂商投递的流水落进本地事实库（按日分片），记下各投递文件
读到第几行的水位，并可按设备回查窗口内的事实条数与最近一次使用。
判定要反复按设备、按时间窗取同一批流水，落在库里取数才走索引。
重启后按水位续跑：已消费过的行不再重复处理（幂等去重兜底）。

retention 子命令按保留期清理过期日分片：先出计划（哪几片删、哪几片留、
为什么留），加 --apply 才真删。删之前必须确认水位已经走过这一片 ——
还有来源没消费到这一天的数据，删了就补不回来。

capacity 子命令跑真实规模（默认 200 台设备 × 90 天 × 3 家厂商字段名变体）
的写入与回查，打印写入行数、查询行数与耗时，可落 reports/capacity.json。

check-config 子命令只校验配置与凭据位，打印体检表后退出（不启动服务）。

check-rules 子命令加载并校验规则集目录（声明式规则 YAML），打印口径体检表
后退出。它**只加载、只校验，不求值** —— 规则写坏了在这里就该看见，
不必等到半夜跑批。一个文件坏了整目录不装：宁可保持旧规则集不动，
也不要半新半旧的两版口径混着跑。

reload-rules 子命令是改口径的入口：改完 YAML 先 --dry-run 干跑一次，
看离线规则用例集过不过；全绿才真换。真换会把这一版归档（记谁改的、
改了哪些字段）并设为生效版本；用例没过就落 RULE_SET_TEST_FAILED，
在跑的旧版本保持不动。真换必须给 --by 署名（干跑不用）。

rules-history 子命令回看归档过的规则集版本与变更留痕：哪一版在什么时候
生效、谁改的、改了哪些字段。历史结论按版本重放靠的就是这份档案。

rulecheck 子命令是离线规则单测：把离线用例集在候选规则集上跑一遍，
逐条 pass / fail，有没过就返回非零退出码。**改口径先跑它** —— 没过就
说明这版口径的结论跟当初设备科认下的用例对不上，别合入。

doctor 子命令是运行环境体检：查配置、目录、凭据位、存储可写性与规则集
可加载性，打印体检表（缺什么写什么，不猜）。凭据一栏只报「已设置 /
未设置」，不带真值。

goldmatch 子命令是金标准对拍：把设备科人工标注的 80 条判断逐条用产品
判定内核跑一遍，产出混淆矩阵与 precision / recall / 拒判率三个数，有不过
就返回非零退出码。**判不过回改规则，不改门槛** —— 门槛写在 spec.md 里。
加 --override 可模拟「改了口径之后这批人工结论还成不成立」。

baseline 子命令把参照系摆出来：每台设备的近期日均、同期基线、阈值线、
基线窗口起止与缺口天数。三种基线算法由设备科书面选定（--algorithm
self_prev_window | peer_window | rolling_median），没选定就报「口径未选定」
—— 闲置规则不启用，产品不替科室挑一种算法默默跑起来。

select-baseline 子命令登记并选定一版基线口径：算法、窗口天数、分母口径、
对齐方式、阈值比例、滚动窗口段数都写进这一版，连同版本号、生效时间与
选定人一起归档。换算法就是换版本，谁在什么时候从哪种改成哪种、哪些参数动了，
全部落进追加式审计链（只增不改，哈希链可校验）。加 --list 只看当前生效
版本与历史留痕，不做任何改动。

baseline-compare 子命令把三种基线并排摆成一张表：同一份样例上跑自身同期、
同类设备同期与滚动中位数，每台设备一行，给出三种基线值、三种结论，并统计
结论相反的设备数（按相反类型分组）。设备科的分歧多数不是算错了，而是参照系
不同 —— 这张表就是裁定用的那张表。落盘不带墙钟时间：同一份输入两次跑出来的
文件逐字节一致，评审材料引得动。

dispatch-log 子命令查派单台账与键冲突队列：按设备 + 规则 + 窗口算出幂等键，
查这台设备这一期派过单没有、工单号是多少；--all 列全部记录；--conflicts 列
待裁决的键冲突。派单台账是「哪些单真的派出去了」的唯一凭据 —— 判定清单随时
可以重算，派没派过只有台账知道，所以它要能离线查：服务没起来、机器刚重启，
人也得查得到那张单到底出去没有。

dispatch-ticket 子命令是派单入口：设备科的人看过证据、点了确认，才走到这里
真发工单。它把确认人、规则、窗口、证据行、建议动作拼成一张工单 POST 到 ITSM
（凭据只从 ITSM_TOKEN 环境变量读），工单号落进派单台账。同一台设备、同一规则、
同一窗口永远算出同一把幂等键 —— 重投复用既有工单，不会多派一张。加 --dry-run
只打印将要发出去的工单文案，不发外呼：改口径前先看一眼单子长什么样，比发出去
再撤省事。上游抖动（5xx、超时）时按退避策略重投，重投用尽仍未派出去的请求落进
待写回队列（带同一把幂等键），不丢。

dispatch-replay 子命令重投待写回队列里**到点**的任务：按退避时刻表到点再发，
带的是同一把幂等键，上游据此保证不会派出第二张单。没到点的任务原样留着 ——
提前重投等于把上游刚缓过来的一口气又压一遍。加 --dry-run 只列到点的任务与
证据行，不发外呼。

benchmark 子命令把「设备科现在的 Excel 拼表」与本产品在同一批设备流水上各
跑一遍，比耗时、比识别出的设备数、比误报漏报差在哪几台，落 reports/benchmark.md
（十节：结论摘要 / 样例来源与对照口径 / 人工基线口径与耗时模型 / 耗时明细 /
识别设备数差异 / 误报与漏报清单 / 逐台差异 / 口径变更重算代价 / 敏感度分析 /
复现方式）与 reports/benchmark-diff.csv（逐字节可复现）。人工侧的耗时是
**成本模型推算值**（每台 / 每行 / 对不上台账 / 三项检查的工时参数都能覆盖，
报告里逐项列出并做敏感度分析），产品侧是**本机墙钟实测** —— 两类数字在
报告里分开标注，不混着用。benchmark-gen 子命令生成对照用的基准集（确定性
合成，十个档位各若干台；只用于计时与识别能力对照，不参与通过判定）。
`)
}

// runServe 起常驻服务：单进程同时挂摄入与浏览器实时页，收到中断信号后优雅退出。
func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", "", "监听地址（缺省取配置文件；无配置文件时用 127.0.0.1:8420）")
	configPath := fs.String("config", "", "配置文件路径（缺省 config/config.yaml，不存在则用内置默认值）")
	readTimeout := fs.Duration("read-timeout", 0, "读超时（缺省取配置文件）")
	samples := fs.String("samples", "", "厂商流水与台账目录（缺省取配置 ingest.usage_inbox_dir）")
	ledger := fs.String("ledger", "asset_ledger.csv", "资产台账导出文件名（相对 --samples）")
	roster := fs.String("roster", "vendor_roster.csv", "厂商设备名录文件名（相对 --samples）")
	mapping := fs.String("mapping", "", "显式映射表路径")
	adjudications := fs.String("adjudications", "", "历史裁决记录文件路径")
	deptNames := fs.String("dept-names", "dept_names.csv", "科室名称字典路径（相对 --samples；缺省取 dept_names.csv）")
	ruleSet := fs.String("rule-set", "", "规则集文件路径（留空 = 窄口径直算）")
	ruleID := fs.String("rule-id", "", "规则集里用哪条规则")
	refresh := fs.Duration("refresh-interval", 60*time.Second, "判定刷新周期：到点重跑一遍判定并把变化推给界面")
	maxConns := fs.Int("max-sse-conns", 32, "推流连接数上限")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := loadRuntimeConfig(*configPath)
	if err != nil {
		return err
	}

	listenAddr := *addr
	if listenAddr == "" {
		listenAddr = cfg.Server.Addr
	}
	if listenAddr == "" {
		listenAddr = "127.0.0.1:8420"
	}
	read := *readTimeout
	if read == 0 {
		read = time.Duration(cfg.Server.ReadTimeout)
	}
	if read == 0 {
		read = 15 * time.Second
	}

	opts := buildServeOptions(cfg, *samples, *ledger, *roster, *mapping, *adjudications,
		*deptNames, *ruleSet, *ruleID, *refresh)

	// 推流中心：事件从这里出去，界面订阅它。
	hub := web.NewHub(web.HubOptions{MaxConns: *maxConns})

	// 审计链：派单、驳回、确认绑定、裁决歧义四处人工处置都往这一条链上
	// 追加。链要先装载（重启后旧条目仍在），再交给数据源与派单器共用。
	chain := audit.NewChain(opts.AuditChainPath)
	if err := chain.Load(); err != nil {
		return fmt.Errorf("装载审计链: %w", err)
	}

	// 判定数据源：常驻服务自己跑判定主路径，界面读的是判定层算出来的那一份。
	provider := buildLiveProvider(cfg, opts, hub, chain)

	// 派单通道：工单服务基址没配就不装 —— 界面上的确认按钮会明确报
	// 「派单通道没就位」，而不是假装派成功了。
	sender, err := buildTicketSender(cfg, opts, chain)
	if err != nil {
		return err
	}
	if sender == nil {
		fmt.Printf("提示: 未配置 ingest.itsm_base_url，界面上不能派单（其余功能照常）\n")
	} else {
		provider.SetSender(sender)
	}

	srv, err := web.New(
		web.WithProvider(provider),
		web.WithHub(hub),
		web.WithAuthTokenFromEnv(web.DefaultWebTokenEnv),
	)
	if err != nil {
		return fmt.Errorf("装载界面资源: %w", err)
	}
	httpSrv := &http.Server{
		Addr:              listenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       read,
		// 写超时不设：SSE 推流需要长连接。
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 刷新循环：到点重跑判定，把「事实到达」「命中产生」推给界面。
	startRefreshLoop(ctx, provider, opts.RefreshInterval)

	errCh := make(chan error, 1)
	go func() {
		fmt.Printf("设备使用强度判定服务已启动：http://%s/\n", listenAddr)
		fmt.Printf("健康检查：http://%s/healthz\n", listenAddr)
		fmt.Printf("运行指标：http://%s/metrics\n", listenAddr)
		fmt.Printf("设备目录：http://%s/api/v1/devices\n", listenAddr)
		fmt.Printf("三级浏览：http://%s/api/v1/catalog/tree\n", listenAddr)
		fmt.Printf("命中项：http://%s/api/v1/hits\n", listenAddr)
		fmt.Printf("实时事件：http://%s/api/v1/events\n", listenAddr)
		fmt.Printf("判定数据目录: %s\n", opts.Samples)
		if token := strings.TrimSpace(os.Getenv(web.DefaultWebTokenEnv)); token != "" {
			fmt.Printf("界面令牌: 已从环境变量 %s 读取（真值不打印）\n", web.DefaultWebTokenEnv)
		} else {
			fmt.Printf("界面令牌: 未设置（%s）—— 读接口开放，派单接口会被拒绝\n", web.DefaultWebTokenEnv)
		}
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		fmt.Println("\n收到中断信号，正在优雅退出……")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("关闭服务: %w", err)
		}
		return nil
	}
}

func runReport(args []string) error {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	samples := fs.String("samples", "tests/samples", "样例/投递目录")
	out := fs.String("out", "reports/verdicts.csv", "判定清单输出路径")
	windowDays := fs.Int("window-days", 30, "近期窗口天数（基线窗口等长）")
	threshold := fs.Float64("threshold", 0.3, "闲置阈值：近期日均 < 基线 × 阈值")
	minCoverage := fs.Int("min-coverage", 25, "近期窗口最少有效天数，不足判为数据不全")
	at := fs.String("at", "", "评估时点（2006-01-02 或 RFC3339），缺省取数据最大时间")
	ledger := fs.String("ledger", ledgerFileName, "资产台账导出文件名（相对 --samples）")
	roster := fs.String("roster", rosterFileName, "厂商设备名录文件名（相对 --samples），缺省不启用")
	mapping := fs.String("mapping", "", "显式映射表路径（CSV：厂商设备编号,资产编号），缺省不启用")
	adjudications := fs.String("adjudications", "", "裁决记录文件路径（JSON；读入历史裁决，裁决后写回）")
	adjudicate := fs.String("adjudicate", "", "本次裁决，格式 厂商编号=资产编号（可重复，用逗号分隔多个）")
	adjudicatedBy := fs.String("adjudicated-by", "", "裁决人（用了 --adjudicate 时必填）")
	adjudicationNote := fs.String("adjudication-note", "", "裁决理由（可选，写进审计链）")
	observationDays := fs.Int("observation-days", 60, "新装设备观察期天数，未满不判闲置（0 = 不启用观察期过滤）")
	ruleSetPath := fs.String("rule-set", "", "规则集文件（可选）：给了就把判定绑定到该规则集的版本上，阈值与依据规则取自规则集")
	ruleID := fs.String("rule-id", "", "规则集里用哪条规则（缺省取唯一一条自身同期基线的规则）")
	includeAmbiguous := fs.Bool("include-ambiguous", false,
		"把待裁决的歧义设备也列进判定清单（结论为 ambiguous；默认不列 —— 判定清单默认只放已绑定到台账的设备）")
	auditChain := fs.String("audit-chain", "",
		"审计链路径（给了就把这一期的判定写进审计链：只增不改，同一设备同一规则同一窗口不重复写）")
	if err := fs.Parse(args); err != nil {
		return err
	}

	// 判定主路径只跑一次：report（判定明细）与 monthly（月度清单）共用同一批
	// 判定 —— 两边的口径不能漂移。
	res, err := evaluate(evaluationInput{
		Samples:          *samples,
		Ledger:           *ledger,
		Roster:           *roster,
		Mapping:          *mapping,
		Adjudications:    *adjudications,
		Adjudicate:       *adjudicate,
		AdjudicatedBy:    *adjudicatedBy,
		AdjudicationNote: *adjudicationNote,
		WindowDays:       *windowDays,
		Threshold:        *threshold,
		MinCoverage:      *minCoverage,
		At:               *at,
		ObservationDays:  *observationDays,
		RuleSetPath:      *ruleSetPath,
		RuleID:           *ruleID,
		IncludeAmbiguous: *includeAmbiguous,
	})
	if err != nil {
		return err
	}
	led := res.Ledger
	ledgerStats := res.LedgerStats
	fd := res.FileDrop
	catalog := res.Catalog
	mappingTable := res.Mapping
	rosterPath := res.RosterPath
	built := res.Built
	vs := res.Verdicts
	exclusions := res.Exclusions
	rate := res.BindingRate
	dropped := res.DroppedFacts

	if err := verdict.WriteCSV(*out, vs); err != nil {
		return fmt.Errorf("写判定清单: %w", err)
	}

	// 审计链：这一期的每条判定都留一条痕（只增不改）。
	//
	// 同一台设备、同一规则、同一窗口反复跑 report 不会把链堆成一片 ——
	// 去重键认得出「这是同一件事」。
	if strings.TrimSpace(*auditChain) != "" {
		written, err := appendVerdictAudit(*auditChain, vs, bindingSourceByAsset(built))
		if err != nil {
			return fmt.Errorf("写审计链: %w", err)
		}
		fmt.Printf("审计链: %s（新增 %d 条留痕，共 %d 条）\n", *auditChain, written, auditChainLen(*auditChain))
	}

	// 排除清单：这一期为什么没判这些设备。跟判定清单放同一个目录 ——
	// 两份文件对着看，才知道「这台机器为什么不在清单里」。
	exclusionsOut := filepath.Join(filepath.Dir(*out), "exclusions.csv")
	if err := entity.WriteExclusionCSV(exclusionsOut, exclusions); err != nil {
		return fmt.Errorf("写排除清单: %w", err)
	}

	// 绑定率：这套判定口径覆盖了多少设备。判定清单干净不等于覆盖面广 ——
	// 绑定成功率低意味着闲置结论只覆盖了全院设备的一小部分。（evaluate 里已算好）

	printSummary(*samples, *out, led, ledgerStats, fd, built, vs, catalog, mappingTable, rosterPath, rate, exclusions, dropped)
	return nil
}

// pickNarrowRule 从规则集里挑一条窄口径直算能用的规则。
//
// 窄口径直算只支持**自身同期基线**：同类设备同期与滚动中位数要等声明式
// 引擎接上后才谈得上。挑不出来就报错，不猜 —— 口径含糊了，结论就没法回放。
func pickNarrowRule(set *ruleset.Set, ruleID string) (ruleset.Rule, error) {
	if strings.TrimSpace(ruleID) != "" {
		r, ok := set.Rule(ruleID)
		if !ok {
			return ruleset.Rule{}, fmt.Errorf("规则集 %s 里没有规则 %s", set.ID, ruleID)
		}
		if r.Baseline != verdict.BaselineSelfPrevWindow {
			return ruleset.Rule{}, fmt.Errorf("规则 %s 的基线算法是 %s，窄口径直算只支持自身同期基线", r.ID, r.Baseline)
		}
		return r, nil
	}
	var found []ruleset.Rule
	for _, r := range set.Rules {
		if r.Baseline == verdict.BaselineSelfPrevWindow {
			found = append(found, r)
		}
	}
	switch len(found) {
	case 0:
		return ruleset.Rule{}, fmt.Errorf("规则集 %s 里没有自身同期基线的规则，窄口径直算不支持这份规则集", set.ID)
	case 1:
		return found[0], nil
	default:
		ids := make([]string, 0, len(found))
		for _, r := range found {
			ids = append(ids, r.ID)
		}
		return ruleset.Rule{}, fmt.Errorf("规则集 %s 里有多条自身同期基线的规则（%s），用 --rule-id 指定用哪一条",
			set.ID, strings.Join(ids, " / "))
	}
}

// adjudicateSpec 一条待裁决的指定：厂商编号 → 台账资产编号。
type adjudicateSpec struct {
	code    string
	assetNo string
}

// parseAdjudicateSpecs 解析 --adjudicate 参数：厂商编号=资产编号，多个用逗号分隔。
func parseAdjudicateSpecs(s string) ([]adjudicateSpec, error) {
	var out []adjudicateSpec
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		code, assetNo, ok := strings.Cut(part, "=")
		code = strings.TrimSpace(code)
		assetNo = strings.TrimSpace(assetNo)
		if !ok || code == "" || assetNo == "" {
			return nil, fmt.Errorf("裁决写法不对：%q，应为 厂商编号=资产编号", part)
		}
		out = append(out, adjudicateSpec{code: code, assetNo: assetNo})
	}
	if len(out) == 0 {
		return nil, errors.New("没有可执行的裁决")
	}
	return out, nil
}

// printSummary 打印接入与判定摘要：脏行、编码回退、绑定结果都要看得见。
func printSummary(samples, out string, led *entity.Ledger, ledgerStats ingest.CSVStats,
	fd *filedrop.Result, built entity.BuildResult, vs []verdict.Verdict,
	catalog *entity.Catalog, mappingTable *entity.Mapping, rosterPath string,
	rate entity.BindingRateReport, exclusions entity.ExclusionReport, droppedFacts int) {

	fmt.Printf("读取目录: %s\n", samples)
	fmt.Printf("资产台账: %d 台设备 / %d 行 / 脏行 %d\n", len(led.Assets()), ledgerStats.RowsRead, ledgerStats.DirtyRows)
	fmt.Printf("厂商流水: %d 个文件 / %d 行 / 脏行 %d / 说明行 %d / 重复表头 %d / GB18030 回退 %d 行\n",
		fd.Stats.Files, fd.Stats.Rows, fd.Stats.DirtyRows, fd.Stats.PreambleRows,
		fd.Stats.RepeatHeaders, fd.Stats.GB18030Lines)
	if len(fd.Stats.MissingColumns) > 0 {
		fmt.Printf("缺列(取值补空): %s\n", strings.Join(fd.Stats.MissingColumns, ", "))
	}
	fmt.Printf("绑定: 成功 %d 行 / 拒收 %d 行 / 歧义 %d 行 / 无效 %d 行 / 指标码未登记 %d 行 / 绑定设备 %d 台\n",
		built.Stats.Bound, built.Stats.Unbound, built.Stats.Ambiguous, built.Stats.Invalid,
		built.Stats.UnmappedItem, built.Stats.BoundDevices)
	fmt.Printf("绑定来源: %s\n", bindingSourceSummary(built.Bindings))
	if len(built.Stats.RejectedCodes) > 0 {
		codes := append([]string(nil), built.Stats.RejectedCodes...)
		sort.Strings(codes)
		fmt.Printf("拒收设备编号: %s\n", strings.Join(codes, ", "))
	}
	for _, amb := range built.Ambiguous {
		assets := make([]string, 0, len(amb.Binding.Candidates))
		for _, c := range amb.Binding.Candidates {
			assets = append(assets, c.Asset.AssetNo)
		}
		fmt.Printf("歧义待裁决: %s → 候选 %s（%s:%d）\n", amb.Binding.VendorCode,
			strings.Join(assets, " / "), amb.Row.Source, amb.Row.Line)
	}

	// 歧义队列：按厂商编号聚合，每条带全部候选与候选理由 + 证据行。
	// 裁决之前这些行不并入任何设备。
	if built.Queue != nil && built.Queue.Codes() > 0 {
		fmt.Printf("歧义队列: %d 个厂商编号 / %d 行（裁决前不并入任何设备）\n",
			built.Queue.Codes(), built.Queue.Rows())
		for _, e := range built.Queue.Entries() {
			assets := make([]string, 0, len(e.Candidates))
			for _, c := range e.Candidates {
				assets = append(assets, c.Asset.AssetNo)
			}
			refs := make([]string, 0, len(e.RowRefs))
			for _, r := range e.RowRefs {
				refs = append(refs, r.String())
			}
			state := "待裁决"
			if e.Adjudication != nil {
				state = fmt.Sprintf("已裁决 → %s（%s，%s）", e.Adjudication.AssetNo,
					e.Adjudication.By, e.Adjudication.At.Format("2006-01-02 15:04"))
			}
			fmt.Printf("  %s → 候选 %s（%s）：%s\n", e.VendorCode,
				strings.Join(assets, " / "), state, e.Reason)
			for _, c := range e.Candidates {
				fmt.Printf("    候选 %s（%s）：%s\n", c.Asset.AssetNo, c.MatchedBy, c.Reason)
			}
			fmt.Printf("    证据行 %s（共 %d 行）\n", strings.Join(refs, " "), e.RowCount)
			if e.RowRefsTruncated {
				fmt.Printf("    （行引用已截断，实际 %d 行）\n", e.RowCount)
			}
		}
	}

	// 拒收计数：两个口径分开显示 —— 按行计与按厂商编号计说的不是一回事。
	if built.Rejects != nil && built.Rejects.Total() > 0 {
		fmt.Printf("拒收: %d 行 / %d 个厂商编号（命中 0 条，均未并入任何设备）\n",
			built.Rejects.Total(), built.Rejects.Codes())
		for _, s := range built.Rejects.BySource() {
			fmt.Printf("  来源 %s：%d 行 / %d 个编号\n", s.Source, s.Rows, s.Codes)
		}
		for _, g := range built.Rejects.Groups() {
			fmt.Printf("  %s / %s → %d 行：%s\n", g.Source, g.EntityKey, g.Rows,
				strings.Join(g.Reasons, "；"))
		}
	}
	if built.Stats.Invalid > 0 {
		fmt.Printf("无效绑定: %d 行（命中的设备已注销，映射失效）\n", built.Stats.Invalid)
		for _, inv := range built.Invalid {
			fmt.Printf("  无效绑定 %s → %s：%s（%s:%d）\n", inv.Binding.VendorCode,
				inv.Binding.AssetNo, inv.Binding.Reason, inv.Row.Source, inv.Row.Line)
		}
	}

	// 待绑定区：映射缺失的行没被丢弃，等人确认。候选按匹配度排序。
	if catalog != nil {
		fmt.Printf("厂商设备名录: %s / %d 台设备\n", rosterPath, catalog.Len())
	} else {
		fmt.Printf("厂商设备名录: 未找到 %s，待绑定区给不出候选\n", rosterPath)
	}
	if mappingTable != nil {
		fmt.Printf("显式映射表: %d 条\n", mappingTable.Len())
		for _, e := range mappingTable.MissingAssets(led) {
			fmt.Printf("  映射表条目失效: 厂商编号 %s → 资产编号 %s（台账里查无此机）\n", e.VendorCode, e.AssetNo)
		}
	}
	fmt.Printf("待绑定: %d 个厂商编号 / %d 行（等人工确认，不并入任何设备）\n",
		built.Stats.PendingCodes, built.Stats.PendingRows)
	for _, p := range built.Pending {
		cands := make([]string, 0, len(p.Candidates))
		for _, c := range p.Candidates {
			cands = append(cands, fmt.Sprintf("%s(%d 维命中)", c.Asset.AssetNo, c.Score))
		}
		refs := make([]string, 0, len(p.RowRefs))
		for _, r := range p.RowRefs {
			refs = append(refs, r.String())
		}
		fmt.Printf("  待绑定 %s → %d 行，候选 %s；证据行 %s\n", p.VendorCode, p.RowCount,
			strings.Join(cands, " / "), strings.Join(refs, " "))
		if p.ResolutionReason != "" {
			fmt.Printf("    二次归并: %s\n", p.ResolutionReason)
		}
		for _, c := range p.Candidates {
			fmt.Printf("    候选 %s: %s\n", c.Asset.AssetNo, c.Reason)
		}
		for _, ex := range p.ExcludedCandidates {
			fmt.Printf("    已排除 %s: %s\n", ex.Asset.AssetNo, ex.Reason)
		}
		if p.RowRefsTruncated {
			fmt.Printf("    （行引用已截断，实际 %d 行）\n", p.RowCount)
		}
	}

	counts := map[string]int{}
	for _, v := range vs {
		counts[v.Verdict]++
	}

	// 绑定率：两个分母分开标注 —— 设备口径说的是「覆盖了几台设备」，
	// 行口径说的是「这批数据里有多少行绑不上」。混成一句话就说不清了。
	fmt.Printf("绑定率: 成功率 %.2f%%（%d/%d 台设备，分母=%s）｜歧义率 %.2f%%（%d/%d 行，分母=%s）｜拒收率 %.2f%%（%d/%d 行）\n",
		rate.Overall.BindRate*100, rate.Overall.Counts.Bound.Devices, rate.Overall.DeviceDenominator,
		entity.DenominatorDeviceLabel,
		rate.Overall.AmbiguousRate*100, rate.Overall.Counts.Ambiguous.Rows, rate.Overall.RowDenominator,
		entity.DenominatorRowLabel,
		rate.Overall.RejectRate*100, rate.Overall.Counts.Rejected.Rows, rate.Overall.RowDenominator)
	if uncovered := rate.UncoveredDevices(); len(uncovered) > 0 {
		nos := make([]string, 0, len(uncovered))
		for _, d := range uncovered {
			nos = append(nos, d.AssetNo)
		}
		fmt.Printf("覆盖缺口: %d 台在册设备一条流水都没绑上（%s）\n", len(nos), strings.Join(nos, ", "))
	}

	fmt.Printf("判定: %d 条（闲置嫌疑 %d / 未闲置 %d / 数据不全 %d / 待裁决 %d）\n",
		len(vs), counts[verdict.VerdictIdle], counts[verdict.VerdictNotIdle],
		counts[verdict.VerdictInsufficientData], counts[verdict.VerdictAmbiguous])
	for _, v := range vs {
		switch v.Verdict {
		case verdict.VerdictIdle:
			fmt.Printf("  闲置嫌疑 %s（%s）近期日均 %.2f / 基线 %.2f，依据 %s（%s）\n",
				v.AssetNo, v.DeviceCode, v.RecentAvg, v.BaselineValue, v.Basis.ID, v.Basis.Title)
			fmt.Printf("    判定式 %s\n", v.BasisExpr)
			fmt.Printf("    证据行 %s%s\n", strings.Join(v.EvidenceRowRefs, " "), evidenceTailNote(v))
		case verdict.VerdictAmbiguous:
			fmt.Printf("  待裁决 %s：%s\n", v.DeviceCode, v.Reason)
			fmt.Printf("    证据行 %s\n", strings.Join(v.EvidenceRowRefs, " "))
		}
	}

	// R6 排除态：这一期没判哪些设备，为什么没判。
	// 排除不是「这台机器废了」，是「现在不该判」—— 所以每条都要带原因。
	printExclusions(exclusions, droppedFacts)

	fmt.Printf("产物: %s\n", out)
}

// printExclusions 打印 R6 排除态摘要。
//
// 四种处置分开报：被排除的、观察期判不了的、状态写法认不出来的、已注销的。
// 「判不了」与「不该判」混成一句话，设备科就不知道该补台账还是该等一等。
func printExclusions(rep entity.ExclusionReport, droppedFacts int) {
	counts := rep.CountByDisposition()
	fmt.Printf("排除(R6): %d 台设备这一期不进闲置判定（滤掉 %d 行流水）｜观察期 %d 天（%s）\n",
		rep.ExcludedCount(), droppedFacts, rep.Observation.Days, rep.Observation.Source)
	if n := counts[entity.DispositionJudged]; n > 0 {
		fmt.Printf("  正常参与本期判定: %d 台\n", n)
	}
	for _, reason := range []entity.ExclusionReason{
		entity.ReasonTransferInTransit, entity.ReasonRepairing,
		entity.ReasonSeasonal, entity.ReasonObservationPeriod,
	} {
		n := rep.ByReason[reason]
		if n == 0 {
			continue
		}
		fmt.Printf("  %s: %d 台\n", reason, n)
		for _, e := range rep.Entries {
			if e.Disposition != entity.DispositionExcluded || e.Reason != reason {
				continue
			}
			code := e.DeviceCode
			if code == "" {
				code = "（无厂商编号）"
			}
			fmt.Printf("    %s（%s）%s\n", e.AssetNo, code, e.Detail)
		}
	}
	if n := counts[entity.DispositionObservationUnknown]; n > 0 {
		fmt.Printf("  观察期判不了: %d 台（台账缺安装与购入日期，未排除）\n", n)
	}
	if n := counts[entity.DispositionStatusUnrecognized]; n > 0 {
		fmt.Printf("  台账状态写法认不出来: %d 台（未排除，请补状态映射表）\n", n)
		for _, u := range rep.Unrecognized {
			fmt.Printf("    写法「%s」%d 台\n", u.Value, u.Count)
		}
	}
	if rep.Retired > 0 {
		fmt.Printf("  已注销: %d 台（本来就不进判定，也不属 R6 排除）\n", rep.Retired)
	}
}

// evidenceTailNote 证据行的补充说明：截断了多少、合并了多少重复。
//
// 只列行数不说「还有 N 行没列出来」，看的人会以为就这么多 —— 证据链少
// 了几行却没说明，等于让人自己去猜数据是不是缺了。
func evidenceTailNote(v verdict.Verdict) string {
	var parts []string
	if v.EvidenceTruncated > 0 {
		parts = append(parts, fmt.Sprintf("（另有 %d 行因超出上限未列出）", v.EvidenceTruncated))
	}
	if v.EvidenceDeduped > 0 {
		parts = append(parts, fmt.Sprintf("（合并了 %d 条重复投递的同一事实）", v.EvidenceDeduped))
	}
	return strings.Join(parts, " ")
}

// bindingSourceSummary 按绑定来源汇总行数。
//
// 审计链字段 entity_binding_source 的口径在摘要里也要看得见：复核时一眼
// 分得出「编号本来就对得上」和「靠别名对上的」。
func bindingSourceSummary(records []entity.BindingRecord) string {
	counts := map[string]int{}
	for _, r := range records {
		counts[r.Source]++
	}
	parts := make([]string, 0, len(counts))
	for _, src := range []string{
		entity.SourceAssetNoExact, entity.SourceDeviceAlias,
		entity.SourceExplicitMapping, entity.SourceManual,
	} {
		if counts[src] > 0 {
			parts = append(parts, fmt.Sprintf("%s %d 行", src, counts[src]))
		}
	}
	if len(parts) == 0 {
		return "（无）"
	}
	return strings.Join(parts, " / ")
}

// parseEvalTime 解析评估时点参数。
func parseEvalTime(s string) (time.Time, error) {
	for _, layout := range []string{"2006-01-02", time.RFC3339, "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("无法解析评估时点 %q（用 2006-01-02 或 RFC3339）", s)
}

// loadRuntimeConfig 装载运行配置。
//
// 显式给了 --config 就必须能读通：配置文件有问题要在启动阶段报出来，
// 而不是悄悄退回默认值跑起来（那等于「配置写了但没生效」）。
// 没给 --config 时，若默认路径存在就用它，否则用内置默认值 ——
// 让「先跑起来看看」与「按配置跑」两条路都通。
//
// 走内置默认值这条路上，环境变量覆盖照样生效：院内部署常是「配置模板进
// 容器、按机器用环境变量指向上游」，若这条路上覆盖被跳过，容器里跑起来
// 的服务会拿着空基址去取数，报出来的却是「上游基址未配置」这种没法定位的错。
func loadRuntimeConfig(path string) (*config.Config, error) {
	if path == "" {
		path = defaultConfigPath
		if _, err := os.Stat(path); err != nil {
			cfg := config.Default()
			if err := cfg.ApplyEnvOverrides(os.LookupEnv); err != nil {
				return nil, fmt.Errorf("应用环境变量覆盖失败: %w", err)
			}
			return &cfg, nil
		}
	}
	cfg, err := config.Load(path)
	if err != nil {
		return nil, fmt.Errorf("装载配置 %s 失败: %w", path, err)
	}
	if err := cfg.EnsureDirs(); err != nil {
		return nil, fmt.Errorf("准备运行目录失败: %w", err)
	}
	if err := cfg.ValidatePaths(); err != nil {
		return nil, fmt.Errorf("配置路径校验失败: %w", err)
	}
	return cfg, nil
}

// runCheckConfig 只校验配置与凭据位，打印体检表后退出。
//
// 凭据位这一栏只报「已设置 / 未设置」，不报真值 —— 体检表是要贴进工单、
// 发到群里的东西，里面出现令牌等于发事故。
func runCheckConfig(args []string) error {
	fs := flag.NewFlagSet("check-config", flag.ContinueOnError)
	configPath := fs.String("config", "", "配置文件路径（缺省 config/config.yaml，不存在则用内置默认值）")
	if err := fs.Parse(args); err != nil {
		return err
	}

	path := *configPath
	if path == "" {
		path = defaultConfigPath
	}
	source := path
	if _, err := os.Stat(path); err != nil {
		source = path + "（不存在，改用内置默认值）"
	}

	cfg, err := loadRuntimeConfig(*configPath)
	if err != nil {
		return err
	}

	fmt.Printf("配置文件: %s\n", source)
	fmt.Printf("监听地址: %s\n", cfg.Server.Addr)
	fmt.Printf("设备采集: %s\n", cfg.Ingest.DeviceGatewayBaseURL)
	fmt.Printf("资产台账: %s\n", cfg.Ingest.AssetBaseURL)
	fmt.Printf("工单接口: %s\n", cfg.Ingest.ITSMBaseURL)
	fmt.Printf("HIS 取数: %s\n", cfg.Ingest.HISBaseURL)
	fmt.Printf("投递目录: %s\n", cfg.Ingest.UsageInboxDir)
	fmt.Printf("存储后端: %s（路径 %s）\n", cfg.Store.Backend, cfg.Store.Path)
	fmt.Printf("规则目录: %s（版本 %s）\n", cfg.Rules.Dir, cfg.Rules.Version)
	fmt.Printf("判定口径: 窗口 %d 天 / 阈值 %.2f / 持续 %d 天 / 基线 %s / 观察期 %d 天\n",
		cfg.Evaluation.WindowDays, cfg.Evaluation.Threshold, cfg.Evaluation.ForDays,
		baselineName(cfg.Evaluation.BaselineAlgorithm), cfg.Evaluation.ObservationDays)
	fmt.Printf("导出目录: %s\n", cfg.Report.OutDir)
	// 写回层的退避口径也进体检表：设备科要能一眼看到「上游抖了会重投几次、
	// 间隔怎么长、种子是多少」—— 这是他们拍的口径，不该只躺在配置文件里。
	fmt.Printf("写回退避: 重投 %d 次 / 基数 %s / 上限 %s / 抖动比例 %.2f / 种子 %d\n",
		cfg.Dispatch.RetryAttempts, time.Duration(cfg.Dispatch.RetryBaseDelay),
		time.Duration(cfg.Dispatch.RetryMaxDelay), cfg.Dispatch.RetryJitterRatio,
		cfg.Dispatch.RetrySeed)
	fmt.Printf("待写回队列: %s（上限 %d 条）\n",
		cfg.Dispatch.PendingQueuePath, cfg.Dispatch.PendingQueueCapacity)

	store := cfg.CredentialStore(os.LookupEnv)
	fmt.Println("凭据位:")
	for _, c := range []struct {
		name string
		env  string
	}{
		{"设备采集令牌", cfg.Credentials.DeviceGatewayTokenEnv},
		{"资产台账令牌", cfg.Credentials.AssetTokenEnv},
		{"工单令牌", cfg.Credentials.ITSMTokenEnv},
		{"HIS 令牌", cfg.Credentials.HISTokenEnv},
	} {
		state := "未设置"
		if store.Present(c.env) {
			state = "已设置"
		}
		fmt.Printf("  %-12s %-24s %s\n", c.name, c.env, state)
	}
	return nil
}

// baselineName 基线算法名的可读写法。
func baselineName(name string) string {
	if name == "" {
		return "未选定（闲置规则不启用）"
	}
	return name
}
