// 退避重投器：把「上游抖了一下」变成确定的行为。
//
// 这一层解决的是写回腿上最烦人的一段现实：管理员刚点确认，ITSM 恰好在
// 重启、恰好在限流、恰好网络抖了一下。没有这层的话，设备科只有两个选择
// —— 让人守着界面反复点（点一次就多一条重复请求），或者等第二天再手工
// 补一遍（结论过期了）。
//
// 三条纪律：
//
//  1. **重投用同一把幂等键**。键只吃设备编号 / 规则 id / 窗口起止四项，
//     与重投次数无关 —— 上游据此保证「重投不产生第二张工单」。
//  2. **退避序列可复现**。抖动量由 (种子, 第几次退避) 哈希出来，不碰
//     随机源：同一段失败序列跑两次得到完全相同的退避时刻表。设备科交
//     材料时说「上周三下午连着失败了几次」，交出去的是一张能照着重跑
//     的时刻表，不是「大概等了两秒」。
//  3. **重投用尽不丢请求**。请求落进待写回队列（带同一把幂等键与下一次
//     可重投时刻），下一轮重投器到点再发。队列满了报**可重试**错误且
//     本条不受理 —— 调用方手里仍有这条请求，退避后重投即可，不静默丢。
//
// 与源产品主路径的关系（只借鉴语义，不抄代码）：源产品的接入队列满时
// 返回可重试错误、由调用方退避后重投，绝不静默丢数据
// （github_ref/victoriametrics/app/vmagent/graphite/request_handler.go:62-63
// —— `if !remotewrite.TryPush(...) { return remotewrite.ErrQueueFullHTTPRetry }`）。
// 本包把同一套语义落在**出站写回腿**上：待写回队列满 → 报
// `DISPATCH_QUEUE_FULL`（可重试）且本条不受理，调用方手里仍有这条请求。
package dispatch

import (
	"context"
	"fmt"
	"strings"
	"time"

	"device-utilization-review/internal/errcode"
)

// ReplayOptions 重投器的可调参数。
type ReplayOptions struct {
	// Policy 退避策略：重投次数上限、基数、上限、抖动种子都在这里。
	// 种子可配是「序列可复现」的前提 —— 换种子才换序列。
	Policy RetryPolicy
	// Queue 待写回队列：重投用尽后请求落在这里，等下一轮重投。
	// 为 nil 时重投用尽直接报 DISPATCH_RETRY_EXHAUSTED（请求仍在调用方手里）。
	Queue *PendingQueue
	// Sleep 退避等待；测试注入空实现让重投瞬间完成。
	Sleep func(time.Duration)
	// Now 取当前时刻（测试可注入固定时钟）。
	Now func() time.Time
}

// Replayer 退避重投器。
type Replayer struct {
	// Dispatcher 派单器（幂等派单与冲突入队都在它里面）。
	Dispatcher *Dispatcher
	// Policy 退避策略。
	Policy RetryPolicy
	// Queue 待写回队列。
	Queue *PendingQueue
	sleep func(time.Duration)
	now   func() time.Time
}

// NewReplayer 造一个重投器。
func NewReplayer(d *Dispatcher, opts ReplayOptions) *Replayer {
	r := &Replayer{
		Dispatcher: d,
		Policy:     opts.Policy.Normalized(),
		Queue:      opts.Queue,
		sleep:      opts.Sleep,
		now:        opts.Now,
	}
	if r.sleep == nil {
		r.sleep = time.Sleep
	}
	if r.now == nil {
		r.now = func() time.Time { return time.Now().UTC() }
	}
	return r
}

// ReplayResult 一次重投的结果。
type ReplayResult struct {
	// IdempotencyKey 本次用的幂等键（每次重投都一样）。
	IdempotencyKey string
	// TicketNo 工单号；重投用尽且已落队列时为空。
	TicketNo string
	// Attempts 实际发出的外呼次数。
	Attempts int
	// Backoffs 每次重投前的退避时长（按发生顺序）。
	//
	// 这串东西是**结果的一部分**，不是日志里的一行 —— 交材料时能直接
	// 把它抄进「故障复现说明」。
	Backoffs []time.Duration
	// Deferred 是否已落进待写回队列（等下一轮重投）。
	Deferred bool
	// Queued 是否已入队（与 Deferred 同义，单列出来给界面用）。
	Queued bool
	// NextAttemptAt 下一次可重投时刻（落队列时给出）。
	NextAttemptAt time.Time
	// Reused 是否复用了既有工单（没有再发外呼）。
	Reused bool
	// Conflict 是否进了冲突队列（上游拒绝 / 台账被改）。
	Conflict bool
	// LastError 最近一次失败原因。
	LastError string
}

// Succeeded 是否真的派出了工单。
func (r ReplayResult) Succeeded() bool { return strings.TrimSpace(r.TicketNo) != "" }

// Outcome 返回本次重投的结果口径（一行中文，命令行与界面都用它）。
//
// 分四种，措辞刻意分开：「派出去了」「复用既有的」「没派出去但安全落队列」
// 「上游拒绝等人裁决」—— 最后两种都不是成功，界面不能混着显示。
func (r ReplayResult) Outcome() string {
	switch {
	case r.Succeeded() && r.Reused:
		return "复用既有工单（未再发外呼）"
	case r.Succeeded():
		return "工单已派出"
	case r.Conflict:
		return "上游拒绝 / 台账被改，已进冲突队列待裁决"
	case r.Deferred:
		return "未派出，已落待写回队列等下一轮重投"
	default:
		return "未派出"
	}
}

// BackoffText 把退避序列渲染成一行人话（写进工单与材料里）。
//
// 格式：200ms → 400ms → 800ms（种子 20261126）。
func (r ReplayResult) BackoffText() string {
	if len(r.Backoffs) == 0 {
		return "（未退避）"
	}
	parts := make([]string, 0, len(r.Backoffs))
	for _, d := range r.Backoffs {
		parts = append(parts, d.String())
	}
	return strings.Join(parts, " → ")
}

// Replay 派一张工单，失败时按退避策略重投，重投用尽落待写回队列。
//
// 流程：
//
//	第 1 次：派单（幂等键一次算好，全程不变）
//	  ├─ 成功          → 返回工单号
//	  ├─ 不可重试      → 原样返回错误（422 / 409 已由派单器挂进冲突队列）
//	  └─ 可重试        → 退避后重投（同一把键）
//	第 n 次仍失败 → 落待写回队列（带同一把键 + 下一次可重投时刻）
//
// 落队列时**不返回错误**，但 Deferred=true：请求**没有**派出去，只是安全
// 存着了。调用方必须看 Deferred —— 把「落队列」当成「派成功了」，设备科
// 会拿着一张不存在的工单去催临床科室。
//
// 队列满时返回**可重试**错误且本条不受理：调用方手里仍有这条请求。
func (r *Replayer) Replay(ctx context.Context, req DispatchRequest) (ReplayResult, error) {
	if r == nil || r.Dispatcher == nil {
		return ReplayResult{}, errcode.New(errcode.CodeDispatchLogWriteFailed, stage, req.DeviceCode,
			"重投器没有派单器")
	}
	// 幂等键一次算好：重投全程不变 —— 这是「重投不产生第二张工单」的根。
	key, err := IdempotencyKey(req.KeyInput())
	if err != nil {
		return ReplayResult{}, err
	}
	policy := r.Policy.Normalized()
	res := ReplayResult{IdempotencyKey: key}

	for attempt := 1; attempt <= policy.Attempts(); attempt++ {
		if attempt > 1 {
			wait := policy.Backoff(attempt - 1)
			res.Backoffs = append(res.Backoffs, wait)
			r.sleep(wait)
		}
		out, err := r.Dispatcher.Dispatch(ctx, req)
		res.Attempts = attempt
		if err == nil {
			res.TicketNo = out.TicketNo
			res.Reused = out.Reused
			return res, nil
		}
		res.LastError = err.Error()
		if !errcode.RetryableOf(err) {
			// 不可重试：上游拒绝（422）与台账被改（409）已由派单器与写回器
			// 挂进冲突队列，这里把原始错误原样抛回去 —— 人要看到的是
			// 「上游拒绝了什么」，不是「重投用完了」。
			res.Conflict = IsTicketRejected(err) || IsAssetConflict(err) || IsAssetRejected(err)
			return res, err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return res, ctxErr
		}
	}

	// 重投用尽：请求落进待写回队列，等下一轮重投器到点再发。
	if r.Queue == nil {
		return res, errcode.New(errcode.CodeDispatchRetryExhausted, stage, req.DeviceCode,
			fmt.Sprintf("重投 %d 次仍失败且没有待写回队列：%s；本条未写回，请人工重试",
				policy.Attempts(), res.LastError))
	}
	now := r.now()
	task := PendingTask{
		IdempotencyKey:  key,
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
		ConfirmedBy:     req.ConfirmedBy,
		Context:         req.Context,
		EnqueuedAt:      now,
		Attempts:        policy.Attempts(),
		NextAttemptAt:   now.Add(policy.Backoff(policy.Attempts())),
		LastError:       res.LastError,
	}
	// 队列满 → 可重试错误（DISPATCH_QUEUE_FULL），本条**不受理**：
	// 调用方手里仍有这条请求，退避后重投即可。
	if err := r.Queue.Enqueue(ctx, task); err != nil {
		return res, err
	}
	res.Deferred = true
	res.Queued = true
	res.NextAttemptAt = task.NextAttemptAt
	return res, nil
}

// DrainResult 一轮重投的结果。
type DrainResult struct {
	// Due 到点可重投的任务数。
	Due int
	// Succeeded 派成功的任务数。
	Succeeded int
	// Deferred 仍然失败、继续留在队列里的任务数。
	Deferred int
	// Conflicts 进了冲突队列的任务数。
	Conflicts int
	// Failed 重投时出了别的问题（台账写不下去之类）的任务数。
	Failed int
	// Errors 逐条错误说明。
	Errors []string
}

// Drain 把到点的待写回任务重投一遍。
//
// 只投**到点**的：没到下一次可重投时刻的任务原样留在队列里 —— 退避是
// 策略的承诺，提前重投等于把上游刚缓过来的一口气又压一遍。
//
// 成功的任务从队列里去掉；仍失败的任务记失败原因并按退避策略算下一次
// 可重投时刻，继续留在队列里。
func (r *Replayer) Drain(ctx context.Context, now time.Time) (DrainResult, error) {
	out := DrainResult{}
	if r == nil || r.Queue == nil {
		return out, errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "", "重投器没有待写回队列")
	}
	due, err := r.Queue.Due(ctx, now)
	if err != nil {
		return out, err
	}
	out.Due = len(due)
	for _, task := range due {
		res, err := r.Replay(ctx, task.Request())
		switch {
		case err == nil && res.Succeeded():
			out.Succeeded++
			if cerr := r.Queue.Complete(ctx, task.IdempotencyKey); cerr != nil {
				out.Failed++
				out.Errors = append(out.Errors,
					fmt.Sprintf("%s: 工单已派出但队列清理失败: %v", task.IdempotencyKey, cerr))
			}
		case err != nil && errcode.Is(err, errcode.CodeDispatchQueueFull):
			// 队列满：本条不受理，原样留在队列里。
			out.Failed++
			out.Errors = append(out.Errors,
				fmt.Sprintf("%s: 待写回队列已满，本条未受理，退避后重投", task.IdempotencyKey))
		case err != nil:
			if res.Conflict {
				out.Conflicts++
			} else {
				out.Failed++
			}
			out.Errors = append(out.Errors, fmt.Sprintf("%s: %v", task.IdempotencyKey, err))
			// 留在队列里并记失败原因：不可重试的（422 / 409）会一直留在
			// 队列里等人裁决 —— 人裁决完在界面上把它结掉。
			_ = r.Queue.Fail(ctx, task.IdempotencyKey, err.Error(), r.Policy, r.now())
		default:
			// 重投用尽但已落队列：继续等下一轮。
			out.Deferred++
		}
	}
	return out, nil
}

// PendingRequests 返回队列里全部待写回任务（按入队时刻排序）。
func (r *Replayer) PendingRequests(ctx context.Context) ([]PendingTask, error) {
	if r == nil || r.Queue == nil {
		return nil, nil
	}
	return r.Queue.List(ctx)
}
