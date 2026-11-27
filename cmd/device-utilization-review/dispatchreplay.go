package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"device-utilization-review/internal/config"
	"device-utilization-review/internal/dispatch"
)

// defaultPendingQueuePath 待写回队列默认路径。
//
// 与派单台账、冲突队列放同一目录：这三样是一套「写回腿」的东西 ——
// 派过哪些单、哪些卡着等人裁决、哪些等下一轮重投。
const defaultPendingQueuePath = "data/dispatch/pending.json"

// runDispatchReplay 重投待写回队列里到点的任务。
//
// 这是退避重投的**出口**：管理员点过确认的写回请求，上游抖动没派出去的，
// 落在待写回队列里；本命令按退避时刻表到点重投，带的是**同一把幂等键**
// —— 上游据此保证不会派出第二张单。
//
// 三条纪律：
//
//  1. **只投到点的**：没到下一次可重投时刻的任务原样留着。提前重投等于
//     把上游刚缓过来的一口气又压一遍。
//  2. **重投用尽不丢**：仍失败的留在队列里，记失败原因并算下一次时刻。
//  3. **上游拒绝不重投**：422（内容被拒）与 409（台账被改）会进冲突队列
//     等人裁决 —— 这两件事重投一百次还是同样的结果。
func runDispatchReplay(args []string) error {
	fs := flag.NewFlagSet("dispatch-replay", flag.ContinueOnError)
	configPath := fs.String("config", "", "配置文件路径（缺省 config/config.yaml，不存在则用内置默认值）")
	logPath := fs.String("log", defaultDispatchLogPath, "派单台账路径（JSON）")
	conflictsPath := fs.String("conflicts", defaultConflictQueuePath, "冲突队列路径（JSON）")
	pendingPath := fs.String("pending", "", "待写回队列路径（JSON；缺省取配置 dispatch.pending_queue_path）")
	dryRun := fs.Bool("dry-run", false, "只列出到点可重投的任务，不真发外呼")
	nowStr := fs.String("now", "", "按哪个时刻判断「到点」（RFC3339 或 2006-01-02 15:04:05）；缺省取当前时刻")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := loadRuntimeConfig(*configPath)
	if err != nil {
		return err
	}
	// 待写回队列路径：**先看命令行参数，再看配置，最后才用内置默认值**。
	//
	// 顺序反了会出事：`dispatch-ticket` 往队列里写、`dispatch-replay` 从队列里
	// 读，两边路径必须一致 —— 配置里改了 `dispatch.pending_queue_path` 却只
	// 有其中一个命令认，重投就会去读一个空队列，昨晚没派出去的工单永远补不上。
	pending := strings.TrimSpace(*pendingPath)
	if pending == "" {
		pending = strings.TrimSpace(cfg.Dispatch.PendingQueuePath)
	}
	if pending == "" {
		pending = defaultPendingQueuePath
	}
	queue := dispatch.NewPendingQueue(pending, cfg.Dispatch.PendingQueueCapacity)

	now := time.Now().UTC()
	if strings.TrimSpace(*nowStr) != "" {
		t, err := parseEvalTime(*nowStr)
		if err != nil {
			return err
		}
		now = t
	}

	all, err := queue.List(context.Background())
	if err != nil {
		return err
	}
	due, err := queue.Due(context.Background(), now)
	if err != nil {
		return err
	}
	fmt.Printf("待写回队列: %s\n", queue.Path())
	fmt.Printf("队列条数: %d（到点可重投 %d 条）\n", len(all), len(due))
	for _, t := range due {
		next := "（未排下一次）"
		if !t.NextAttemptAt.IsZero() {
			next = t.NextAttemptAt.Format("2006-01-02 15:04:05")
		}
		fmt.Printf("  %s %s 规则 %s 窗口 %s~%s 已重投 %d 次｜下一次 %s\n",
			t.DeviceCode, t.AssetNo, t.RuleID, t.WindowStart, t.WindowEnd, t.Attempts, next)
		if len(t.EvidenceRows) > 0 {
			fmt.Printf("    证据行 %s\n", strings.Join(t.EvidenceRows, " "))
		}
		if t.LastError != "" {
			fmt.Printf("    最近一次失败: %s\n", t.LastError)
		}
	}

	if *dryRun {
		fmt.Println("干跑：未发外呼。")
		return nil
	}
	if len(due) == 0 {
		fmt.Println("没有到点的任务，本轮不重投。")
		return nil
	}

	if strings.TrimSpace(cfg.Ingest.ITSMBaseURL) == "" {
		return errors.New("工单接口地址没配（ingest.itsm_base_url）：没有地址就发不出工单")
	}
	store := cfg.CredentialStore(lookupEnv)
	client := dispatch.NewITSMClient(dispatch.ITSMOptions{
		BaseURL:        cfg.Ingest.ITSMBaseURL,
		TokenProvider:  store,
		TokenEnv:       cfg.Credentials.ITSMTokenEnv,
		Timeout:        time.Duration(cfg.Ingest.RequestTimeout),
		ConnectTimeout: 3 * time.Second,
		// 重投由重投器统一管：传输层不再自己重试，两层叠着重投会把上游
		// 打扰得比必要的多（每一次外呼都是一次真请求）。
		MaxRetries: 0,
	})
	log := dispatch.NewFileLogStore(*logPath)
	conflicts := dispatch.NewConflictQueue(*conflictsPath)
	d := dispatch.New(log, client, conflicts)
	replayer := dispatch.NewReplayer(d, dispatch.ReplayOptions{
		Policy: retryPolicyFromConfig(cfg),
		Queue:  queue,
		Now:    func() time.Time { return time.Now().UTC() },
	})

	out, err := replayer.Drain(context.Background(), now)
	if err != nil {
		return err
	}
	fmt.Printf("本轮重投: 到点 %d 条 / 派出 %d 条 / 仍失败留队 %d 条 / 进冲突队列 %d 条 / 出错 %d 条\n",
		out.Due, out.Succeeded, out.Deferred, out.Conflicts, out.Failed)
	for _, e := range out.Errors {
		fmt.Printf("  %s\n", e)
	}
	if out.Failed > 0 {
		return fmt.Errorf("本轮有 %d 条重投没成功（详见待写回队列 %s）", out.Failed, queue.Path())
	}
	return nil
}

// retryPolicyFromConfig 按配置拼一份退避策略。
//
// 种子来自配置（设备科知道的那个值），不是进程启动时随机的 —— 退避序列
// 要可复现，交材料时才引得动。
func retryPolicyFromConfig(cfg *config.Config) dispatch.RetryPolicy {
	return dispatch.RetryPolicy{
		MaxAttempts: cfg.Dispatch.RetryAttempts,
		BaseDelay:   time.Duration(cfg.Dispatch.RetryBaseDelay),
		MaxDelay:    time.Duration(cfg.Dispatch.RetryMaxDelay),
		Seed:        cfg.Dispatch.RetrySeed,
		JitterRatio: cfg.Dispatch.RetryJitterRatio,
	}
}

// printReplayOutcome 打印一次重投的结果（供 dispatch-ticket 复用）。
//
// 措辞分四种：派出去了 / 复用既有的 / 落队列等下一轮 / 进冲突队列等人
// 裁决 —— 后两种都不是成功，不能混成一句「已处理」。
func printReplayOutcome(res dispatch.ReplayResult, queuePath string) {
	fmt.Printf("结果: %s\n", res.Outcome())
	fmt.Printf("外呼次数: %d｜退避序列: %s\n", res.Attempts, res.BackoffText())
	if res.Deferred {
		fmt.Printf("待写回队列: %s｜下一次可重投时刻: %s\n",
			queuePath, res.NextAttemptAt.Format("2006-01-02 15:04:05"))
	}
	if res.LastError != "" {
		fmt.Fprintf(os.Stderr, "最近一次失败: %s\n", res.LastError)
	}
}
