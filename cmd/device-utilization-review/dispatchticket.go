package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"device-utilization-review/internal/audit"
	"device-utilization-review/internal/config"
	"device-utilization-review/internal/dispatch"
)

// runDispatchTicket 人工确认后的幂等派单：真发 ITSM 工单。
//
// 这是本产品主路径的终点。前面所有的判定、证据、绑定率都只是「建议」；
// 只有走到这一步 —— 设备科的人看过证据、点了确认 —— 才真的改变业务状态：
// 工单发到 ITSM，工单号落进派单台账。
//
// 三条纪律在这条命令上都能看见：
//
//  1. **人工确认是唯一入口**：不给 --confirmed-by 就不派。
//  2. **幂等**：同一台设备、同一规则、同一窗口永远算出同一把键；
//     重投复用既有工单，不再发外呼。
//  3. **失败不静默**：工单没派出去时派单台账里留一条 failed 记录，
//     带上重试次数与原因，人查得到「到底出去没有」。
func runDispatchTicket(args []string) error {
	fs := flag.NewFlagSet("dispatch-ticket", flag.ContinueOnError)
	configPath := fs.String("config", "", "配置文件路径（缺省 config/config.yaml，不存在则用内置默认值）")
	logPath := fs.String("log", defaultDispatchLogPath, "派单台账路径（JSON）")
	conflictsPath := fs.String("conflicts", defaultConflictQueuePath, "冲突队列路径（JSON）")
	device := fs.String("device", "", "厂商侧设备编号（必填）")
	asset := fs.String("asset", "", "权威实体键：台账资产编号（必填）")
	rule := fs.String("rule", "", "命中的规则 id（必填）")
	ruleSetVersion := fs.String("rule-set-version", "", "产出该判定的规则集版本（必填）")
	windowStart := fs.String("window-start", "", "近期窗口起（YYYY-MM-DD，必填）")
	windowEnd := fs.String("window-end", "", "近期窗口止（YYYY-MM-DD，必填）")
	threshold := fs.Float64("threshold", 0.3, "本次判定用的闲置阈值比例")
	baselineVersion := fs.String("baseline-version", "", "基线口径版本")
	confirmedBy := fs.String("confirmed-by", "", "人工确认人（必填：人工确认是唯一入口）")
	evidence := fs.String("evidence", "", "证据行引用，逗号分隔（如 vendor_usage.csv:41,vendor_usage.csv:42）")
	suggested := fs.String("suggested-action", "", "建议动作（必填）")
	deviceName := fs.String("device-name", "", "设备名称（写进工单文案）")
	deptName := fs.String("dept-name", "", "科室名称（写进工单文案）")
	recentAvg := fs.Float64("recent-avg", 0, "近期日均使用量（写进工单文案；与 --baseline-avg / --threshold-line 一起给才写对比）")
	baselineAvg := fs.Float64("baseline-avg", 0, "同期基线日均（写进工单文案）")
	thresholdLine := fs.Float64("threshold-line", 0, "阈值线（写进工单文案）")
	coverageDays := fs.Int("coverage-days", 0, "近期窗口里的有效采样天数（写进工单文案）")
	windowDays := fs.Int("window-days", 0, "近期窗口天数（写进工单文案）")
	basisClause := fs.String("basis-clause", "", "命中条款来源（写进工单文案）")
	pendingPath := fs.String("pending", "", "待写回队列路径（JSON；缺省取配置 dispatch.pending_queue_path；给了就启用退避重投）")
	auditChain := fs.String("audit-chain", "",
		"审计链路径（给了就在派单前后写审计留痕；审计写不进去就不派单 —— 不派比没留痕强）")
	expr := fs.String("expr", "", "判定表达式原文（写审计留痕用）")
	baselineAlgo := fs.String("baseline-algorithm", "", "基线算法（写审计留痕用）")
	forDur := fs.String("for", "", "持续时长要求，如 7d（写审计留痕用）")
	retryAttempts := fs.Int("retry-attempts", 0, "退避重投的总尝试次数（含首次外呼；缺省取配置 dispatch.retry_attempts）")
	retrySeed := fs.Int64("retry-seed", 0, "退避抖动种子（缺省取配置 dispatch.retry_seed；同种子必然给出同一串退避时刻）")
	dryRun := fs.Bool("dry-run", false, "只打印将要发出的工单请求体，不发外呼")
	if err := fs.Parse(args); err != nil {
		return err
	}

	// 必填项：缺一项就报清楚缺哪个，不发半张单。
	missing := make([]string, 0, 8)
	for _, c := range []struct {
		val  string
		name string
	}{
		{*device, "--device"},
		{*asset, "--asset"},
		{*rule, "--rule"},
		{*ruleSetVersion, "--rule-set-version"},
		{*windowStart, "--window-start"},
		{*windowEnd, "--window-end"},
		{*confirmedBy, "--confirmed-by"},
		{*suggested, "--suggested-action"},
	} {
		if strings.TrimSpace(c.val) == "" {
			missing = append(missing, c.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("派单缺必填参数：%s", strings.Join(missing, "、"))
	}

	rows := splitEvidence(*evidence)
	if len(rows) == 0 {
		return errors.New("派单必须给证据行（--evidence）：没有依据的单子发出去，临床科室不会认")
	}

	// 工单文案素材：三个数字齐了才写对比结论 —— 宁可少写一句，
	// 也不要写「近期日均 0.00 次/天」（那是把「没采到数据」说成「一次没用过」）。
	hasNumbers := *baselineAvg > 0 && *thresholdLine > 0
	ctx := dispatch.TicketContext{
		DeviceName:      *deviceName,
		DeptName:        *deptName,
		RecentAvg:       *recentAvg,
		BaselineAvg:     *baselineAvg,
		ThresholdLine:   *thresholdLine,
		CoverageDays:    *coverageDays,
		WindowDays:      *windowDays,
		BasisClause:     *basisClause,
		HasUsageNumbers: hasNumbers,
	}

	key, err := dispatch.IdempotencyKey(dispatch.KeyInput{
		DeviceCode:  *device,
		RuleID:      *rule,
		WindowStart: *windowStart,
		WindowEnd:   *windowEnd,
	})
	if err != nil {
		return err
	}

	req := dispatch.DispatchRequest{
		DeviceCode:        *device,
		AssetNo:           *asset,
		RuleID:            *rule,
		RuleSetVersion:    *ruleSetVersion,
		WindowStart:       *windowStart,
		WindowEnd:         *windowEnd,
		Threshold:         *threshold,
		BaselineVersion:   *baselineVersion,
		EvidenceRows:      rows,
		SuggestedAction:   *suggested,
		ConfirmedBy:       *confirmedBy,
		Context:           ctx,
		Expr:              *expr,
		ForDuration:       *forDur,
		BaselineAlgorithm: *baselineAlgo,
	}

	fmt.Printf("幂等键: %s\n", key)
	fmt.Printf("设备: %s（资产 %s）｜规则 %s｜窗口 %s~%s\n",
		*device, *asset, *rule, *windowStart, *windowEnd)
	fmt.Printf("确认人: %s\n", *confirmedBy)

	if *dryRun {
		// 干跑：把将要发出去的请求体原样打出来。改口径前先看一眼单子长什么样，
		// 比发出去再撤省事。
		text := dispatch.BuildTicketText(dispatch.TicketRequest{
			DeviceCode:      req.DeviceCode,
			AssetNo:         req.AssetNo,
			RuleID:          req.RuleID,
			RuleSetVersion:  req.RuleSetVersion,
			WindowStart:     req.WindowStart,
			WindowEnd:       req.WindowEnd,
			Threshold:       req.Threshold,
			BaselineVersion: req.BaselineVersion,
			EvidenceRows:    req.EvidenceRows,
			SuggestedAction: req.SuggestedAction,
			RequestedBy:     req.ConfirmedBy,
			IdempotencyKey:  key,
			Context:         ctx,
		})
		fmt.Println("--- 工单文案（干跑，未发出）---")
		fmt.Println(text)
		fmt.Println("--- 证据行 ---")
		for _, r := range rows {
			fmt.Println("  " + r)
		}
		return nil
	}

	cfg, err := loadRuntimeConfig(*configPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(cfg.Ingest.ITSMBaseURL) == "" {
		return errors.New("工单接口地址没配（ingest.itsm_base_url）：没有地址就发不出工单")
	}

	// 凭据只从环境变量读一次，不落盘、不进日志。
	store := cfg.CredentialStore(lookupEnv)
	client := dispatch.NewITSMClient(dispatch.ITSMOptions{
		BaseURL:        cfg.Ingest.ITSMBaseURL,
		TokenProvider:  store,
		TokenEnv:       cfg.Credentials.ITSMTokenEnv,
		Timeout:        time.Duration(cfg.Ingest.RequestTimeout),
		ConnectTimeout: 3 * time.Second,
		// 重投由重投器统一管（见下面）：传输层不再自己重试。两层叠着
		// 重投会把上游打扰得比必要的多 —— 每一次外呼都是一次真请求。
		MaxRetries: 0,
	})

	log := dispatch.NewFileLogStore(*logPath)
	conflicts := dispatch.NewConflictQueue(*conflictsPath)
	d := dispatch.New(log, client, conflicts)

	// 审计链：接上之后，派单前后都留痕，且**审计写不进去就不派单**。
	if strings.TrimSpace(*auditChain) != "" {
		chain := audit.NewChain(*auditChain)
		if err := chain.Load(); err != nil {
			return err
		}
		d.Audit = chain
	}

	// 待写回队列：重投用尽后请求落在这里，等下一轮重投器到点再发。
	// 没配队列路径就只发一次（失败即失败，不落盘）。
	queuePath := strings.TrimSpace(*pendingPath)
	if queuePath == "" {
		queuePath = strings.TrimSpace(cfg.Dispatch.PendingQueuePath)
	}
	var queue *dispatch.PendingQueue
	if queuePath != "" {
		queue = dispatch.NewPendingQueue(queuePath, cfg.Dispatch.PendingQueueCapacity)
	}

	policy := retryPolicyFromConfig(cfg)
	if *retryAttempts > 0 {
		policy.MaxAttempts = *retryAttempts
	}
	if *retrySeed != 0 {
		policy.Seed = *retrySeed
	}
	policy = policy.Normalized()

	replayer := dispatch.NewReplayer(d, dispatch.ReplayOptions{Policy: policy, Queue: queue})

	res, err := replayer.Replay(context.Background(), req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "派单失败: %v\n", err)
		fmt.Fprintf(os.Stderr, "派单台账: %s（失败记录已落盘，可查这次到底出去没有）\n", log.Path())
		if dispatch.IsTicketRejected(err) {
			fmt.Fprintf(os.Stderr, "上游明确拒绝了这张工单，已挂进冲突队列待裁决: %s\n", conflicts.Path())
		}
		printReplayOutcome(res, queuePath)
		return err
	}

	printReplayOutcome(res, queuePath)
	if res.Succeeded() {
		fmt.Printf("工单号: %s\n", res.TicketNo)
	}
	fmt.Printf("幂等键: %s\n", res.IdempotencyKey)
	fmt.Printf("派单台账: %s\n", log.Path())
	if !res.Succeeded() {
		// 没派出去：退出码非零 —— 脚本与值班的人都要看见「单还没出去」。
		return fmt.Errorf("工单未派出（%s）", res.Outcome())
	}
	return nil
}

// splitEvidence 拆证据行参数：逗号分隔，去掉空项。
func splitEvidence(s string) []string {
	out := make([]string, 0, 8)
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// lookupEnv 查环境变量（凭据真值只从这里来）。
func lookupEnv(key string) (string, bool) { return os.LookupEnv(key) }

// 编译期断言：配置层的凭据读取器满足写回层的凭据读取接口。
var _ dispatch.TokenProvider = (*config.CredentialStore)(nil)
