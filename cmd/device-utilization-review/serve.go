package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"device-utilization-review/internal/audit"
	"device-utilization-review/internal/config"
	"device-utilization-review/internal/dispatch"
	"device-utilization-review/internal/web"
)

// 常驻服务的装配：把「取数 → 判定 → 界面 → 派单」接到一条链上。
//
// 这条链就是产品的完整形态，不是「跑一次导一份表」：
//
//	厂商投递目录 ─┐
//	              ├─→ 判定主路径 ─→ 快照 ─→ REST 接口 ─→ 浏览器
//	资产台账 ─────┘        │
//	                       └─→ SSE 事件 ─→ 浏览器（数据到了就刷新）
//
// 常驻服务做的事与命令行做的事**用同一批算子**（internal/verdict、
// internal/entity、internal/dispatch）：命令行出清单，常驻服务出实时页，
// 两边的「闲置」是同一个口径。

// serveOptions serve 子命令的参数。
type serveOptions struct {
	// Samples 厂商流水与台账所在目录。
	Samples string
	// LedgerFile 资产台账导出文件名（相对 Samples）。
	LedgerFile string
	// RosterFile 厂商设备名录文件名（相对 Samples）。
	RosterFile string
	// MappingFile 显式映射表路径。
	MappingFile string
	// AdjudicationsFile 历史裁决记录路径。
	AdjudicationsFile string
	// DeptNamesFile 科室名称字典路径。
	DeptNamesFile string
	// RuleSetPath 规则集文件路径。
	RuleSetPath string
	// RuleID 规则集里用哪条规则。
	RuleID string
	// RefreshInterval 判定刷新周期。
	RefreshInterval time.Duration
	// DispatchLogPath 派单台账路径。
	DispatchLogPath string
	// ConflictQueuePath 键冲突队列路径。
	ConflictQueuePath string
	// AuditChainPath 审计链路径。
	AuditChainPath string
}

// buildServeOptions 从配置与命令行参数装配服务参数。
func buildServeOptions(cfg *config.Config, samples, ledger, roster, mapping, adjudications,
	deptNames, ruleSet, ruleID string, refresh time.Duration) serveOptions {

	opts := serveOptions{
		Samples:           samples,
		LedgerFile:        ledger,
		RosterFile:        roster,
		MappingFile:       mapping,
		AdjudicationsFile: adjudications,
		DeptNamesFile:     deptNames,
		RuleSetPath:       ruleSet,
		RuleID:            ruleID,
		RefreshInterval:   refresh,
		DispatchLogPath:   defaultDispatchLogPath,
		ConflictQueuePath: defaultConflictQueuePath,
		AuditChainPath:    defaultAuditChainPath,
	}
	if opts.Samples == "" {
		opts.Samples = cfg.Ingest.UsageInboxDir
	}
	if opts.RefreshInterval <= 0 {
		opts.RefreshInterval = 60 * time.Second
	}
	return opts
}

// buildLiveProvider 装配判定数据源。
func buildLiveProvider(cfg *config.Config, opts serveOptions, hub *web.Hub, chain *audit.Chain) *web.LiveProvider {
	return web.NewLiveProvider(web.LiveOptions{
		Samples:           opts.Samples,
		LedgerFile:        opts.LedgerFile,
		RosterFile:        opts.RosterFile,
		MappingFile:       opts.MappingFile,
		AdjudicationsFile: opts.AdjudicationsFile,
		DeptNamesFile:     opts.DeptNamesFile,
		WindowDays:        cfg.Evaluation.WindowDays,
		Threshold:         cfg.Evaluation.Threshold,
		MinCoverage:       cfg.Evaluation.MinCoverageDays,
		ObservationDays:   cfg.Evaluation.ObservationDays,
		RuleSetPath:       opts.RuleSetPath,
		RuleID:            opts.RuleID,
		Hub:               hub,
		Audit:             chain,
	})
}

// buildTicketSender 装配派单通道。
//
// 工单服务基址没配就返回 nil —— 界面上的「确认派单」会明确报
// DISPATCH_NOT_AVAILABLE，而不是让界面上的按钮假装能派。
//
// 凭据只从环境变量读：真值不进配置文件、不进日志、不进命令行历史。
func buildTicketSender(cfg *config.Config, opts serveOptions, chain *audit.Chain) (web.TicketSender, error) {
	if strings.TrimSpace(cfg.Ingest.ITSMBaseURL) == "" {
		return nil, nil
	}
	store := cfg.CredentialStore(lookupEnv)
	client := dispatch.NewITSMClient(dispatch.ITSMOptions{
		BaseURL:        cfg.Ingest.ITSMBaseURL,
		TokenProvider:  store,
		TokenEnv:       cfg.Credentials.ITSMTokenEnv,
		Timeout:        time.Duration(cfg.Ingest.RequestTimeout),
		ConnectTimeout: 3 * time.Second,
		// 传输层不再自己重试：重投由重投器统一管（幂等键跟着走，
		// 不会多派一张单）。
		MaxRetries: 0,
	})

	// 派单台账与冲突队列要落盘：目录先备好，别等第一次派单
	// 才因为目录不存在而失败。
	for _, path := range []string{opts.DispatchLogPath, opts.ConflictQueuePath, opts.AuditChainPath} {
		if err := ensureParentDir(path); err != nil {
			return nil, fmt.Errorf("准备目录 %s: %w", path, err)
		}
	}

	log := dispatch.NewFileLogStore(opts.DispatchLogPath)
	conflicts := dispatch.NewConflictQueue(opts.ConflictQueuePath)
	d := dispatch.New(log, client, conflicts)

	// 审计链接上：派单前后都留痕，且审计写不进去就不派单。
	//
	// 这条链是**共用**的：派单、驳回、确认绑定、裁决歧义都往这一条链上
	// 追加 —— 四件事发生在同一个服务进程里，分四条链就查不出「这条结论
	// 到底被谁动过手」。
	d.Audit = chain

	// 待写回队列：重投用尽后请求落在这里，等下一轮重投器到点再发。
	var queue *dispatch.PendingQueue
	if path := strings.TrimSpace(cfg.Dispatch.PendingQueuePath); path != "" {
		queue = dispatch.NewPendingQueue(path, cfg.Dispatch.PendingQueueCapacity)
	}
	policy := retryPolicyFromConfig(cfg).Normalized()
	replayer := dispatch.NewReplayer(d, dispatch.ReplayOptions{Policy: policy, Queue: queue})
	return replayerSender{replayer: replayer}, nil
}

// replayerSender 把重投器包装成界面的派单通道。
//
// 界面这条路上线的是**完整**的重投语义：幂等键、退避重投、重投用尽落
// 待写回队列 —— 与命令行那条路一模一样。
type replayerSender struct {
	replayer *dispatch.Replayer
}

// Send 派一张工单。
func (s replayerSender) Send(ctx context.Context, req dispatch.DispatchRequest) (web.TicketResult, error) {
	res, err := s.replayer.Replay(ctx, req)
	if err != nil {
		return web.TicketResult{}, err
	}
	if !res.Succeeded() {
		return web.TicketResult{}, fmt.Errorf("工单未派出（%s）", res.Outcome())
	}
	return web.TicketResult{
		TicketNo:       res.TicketNo,
		IdempotencyKey: res.IdempotencyKey,
		Reused:         res.Reused,
	}, nil
}

// startRefreshLoop 起后台刷新循环：定期重跑判定，把变化推给界面。
//
// 刷新失败不打断服务：这一轮取不到数就把错误推成「采集失败」事件，
// 界面上显示错态与错误码，下一轮再试 —— 服务不该因为一批脏数据就退出。
func startRefreshLoop(ctx context.Context, provider *web.LiveProvider, interval time.Duration) {
	if interval <= 0 {
		interval = 60 * time.Second
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, _, err := provider.Refresh(ctx); err != nil {
					fmt.Fprintf(os.Stderr, "判定刷新失败: %v\n", err)
				}
			}
		}
	}()
}

// ensureParentDir 确保父目录存在（派单台账与冲突队列落盘前要用）。
func ensureParentDir(path string) error {
	dir := filepath.Dir(path)
	if dir == "" || dir == "." {
		return nil
	}
	return os.MkdirAll(dir, 0o755)
}
