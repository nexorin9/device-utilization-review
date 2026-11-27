// 待写回任务队列：上游抖动时，确认过的写回请求不丢，排队等重投。
//
// 为什么写回侧也需要队列：接入侧有队列（internal/ingest/queue），写回侧
// 一直没有 —— 于是上游 ITSM 一抖，「管理员刚点确认的那批设备」就只能靠人
// 重新点一遍。这条链路的特点是**写回请求是人点的**：人点过一次，就说明
// 这条结论已经被复核过，丢掉它等于让设备科白复核一遍。
//
// 所以这里的队列语义与接入侧一致，但多了一条**重投**的语义：
//
//	队列满   → 返回 QUEUE_FULL（可重试），本条**不受理**；调用方手里仍有
//	           这条请求，退避后重投即可（不丢、不重）。
//	上游抖动 → 请求留在队列里，带上「下一次可重投时刻」（按退避策略算），
//	           到点由重投器带着**同一把幂等键**重发 —— 上游据此保证不产生
//	           第二张工单。
//
// 与源产品的对应关系（只借鉴语义，不抄代码）：源产品的接入主路径在队列满
// 时返回**可重试**错误（ErrQueueFullHTTPRetry），由调用方退避后重投，
// 绝不静默丢数据；本包把同一套语义落在医院侧的写回腿上 ——
// github_ref/victoriametrics/app/vmagent/graphite/request_handler.go:52
package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"device-utilization-review/internal/errcode"
)

// 写回任务队列的常量。
const (
	// PendingStage 待写回队列的阶段名（进错误信息）。
	PendingStage = "dispatch_pending"
	// DefaultPendingCapacity 队列默认容量（条）。
	DefaultPendingCapacity = 500
	// pendingFileVersion 队列文件格式版本。
	pendingFileVersion = 1
)

// PendingTask 一条待写回的派单任务。
//
// 字段与 DispatchRequest 对齐 —— 队列里的条目要能**独立**还原成一次外呼，
// 否则重投器还得回头去翻派单台账，而台账里没有证据行与建议动作。
type PendingTask struct {
	// IdempotencyKey 幂等键。重投时**原样**用它 —— 换了键就等于换了一件事，
	// 上游会当成新单再派一张。
	IdempotencyKey string `json:"idempotency_key"`
	// DeviceCode 厂商侧设备编号。
	DeviceCode string `json:"device_code"`
	// AssetNo 权威实体键（台账资产编号）。
	AssetNo string `json:"asset_no"`
	// RuleID 命中的规则 id。
	RuleID string `json:"rule_id"`
	// RuleSetVersion 产出该判定的规则集版本。
	RuleSetVersion string `json:"rule_set_version"`
	// WindowStart 近期窗口起（YYYY-MM-DD）。
	WindowStart string `json:"window_start"`
	// WindowEnd 近期窗口止（YYYY-MM-DD）。
	WindowEnd string `json:"window_end"`
	// Threshold 本次判定用的闲置阈值比例。
	Threshold float64 `json:"threshold"`
	// BaselineVersion 基线口径版本。
	BaselineVersion string `json:"baseline_version"`
	// EvidenceRows 证据行引用（重投时一并带上：没有依据的单子发出去没人认）。
	EvidenceRows []string `json:"evidence_rows"`
	// SuggestedAction 建议动作。
	SuggestedAction string `json:"suggested_action"`
	// ConfirmedBy 人工确认人。
	ConfirmedBy string `json:"confirmed_by"`
	// Context 工单文案素材（设备名称、近期日均与基线、命中条款）。
	//
	// 带上它是为了重投出来的工单跟第一次那张**长得一样**：少了这几个
	// 数字，临床科室收到的是一张没有依据的单子，认不了。
	Context TicketContext `json:"context"`
	// EnqueuedAt 入队时刻。
	EnqueuedAt time.Time `json:"enqueued_at"`
	// Attempts 已重投次数。
	Attempts int `json:"attempts"`
	// NextAttemptAt 下一次可重投时刻（按退避策略算）。
	NextAttemptAt time.Time `json:"next_attempt_at"`
	// LastError 最近一次失败的原因。
	LastError string `json:"last_error,omitempty"`
}

// Request 还原成派单请求（重投器用）。
func (t PendingTask) Request() DispatchRequest {
	return DispatchRequest{
		DeviceCode:      t.DeviceCode,
		AssetNo:         t.AssetNo,
		RuleID:          t.RuleID,
		RuleSetVersion:  t.RuleSetVersion,
		WindowStart:     t.WindowStart,
		WindowEnd:       t.WindowEnd,
		Threshold:       t.Threshold,
		BaselineVersion: t.BaselineVersion,
		EvidenceRows:    t.EvidenceRows,
		SuggestedAction: t.SuggestedAction,
		ConfirmedBy:     t.ConfirmedBy,
		Context:         t.Context,
	}
}

// Summary 单行摘要（命令行与队列面板用）。
func (t PendingTask) Summary() string {
	return fmt.Sprintf("%s %s 规则 %s 窗口 %s~%s 已重投 %d 次",
		t.DeviceCode, t.AssetNo, t.RuleID, t.WindowStart, t.WindowEnd, t.Attempts)
}

// pendingFileJSON 队列的文件形态。
type pendingFileJSON struct {
	Version int           `json:"version"`
	Tasks   []PendingTask `json:"tasks"`
}

// PendingQueue 待写回任务队列。
type PendingQueue struct {
	path string
	cap  int
	mu   sync.Mutex
}

// NewPendingQueue 造一个文件后端待写回队列。
//
// cap <= 0 时用默认值。容量是**硬上限**：超了就报可重试错误，不静默丢。
func NewPendingQueue(path string, capacity int) *PendingQueue {
	if capacity <= 0 {
		capacity = DefaultPendingCapacity
	}
	return &PendingQueue{path: path, cap: capacity}
}

// Path 返回队列文件路径。
func (q *PendingQueue) Path() string { return q.path }

// Capacity 返回队列容量上限。
func (q *PendingQueue) Capacity() int { return q.cap }

// Enqueue 入队一条待写回任务。
//
// 队列满时返回 QUEUE_FULL（**可重试**）并且**不受理**这一条：调用方手里
// 仍然拿着这条请求，退避后重投即可 —— 既不丢，也不会重复（幂等键保证）。
func (q *PendingQueue) Enqueue(ctx context.Context, task PendingTask) error {
	if q == nil || q.path == "" {
		return errcode.New(errcode.CodeDispatchLogWriteFailed, PendingStage, task.DeviceCode,
			"待写回队列路径为空")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	q.mu.Lock()
	defer q.mu.Unlock()

	tasks, err := q.load()
	if err != nil {
		return err
	}
	// 同键已在队列里：不重复入队（重投器会按同一把键重发）。
	for _, t := range tasks {
		if t.IdempotencyKey == task.IdempotencyKey {
			return nil
		}
	}
	if len(tasks) >= q.cap {
		return &errcode.Error{
			Code:      errcode.CodeDispatchQueueFull,
			Stage:     PendingStage,
			DeviceKey: task.DeviceCode,
			Retryable: true,
			Message: fmt.Sprintf("待写回队列已满（当前 %d 条 / 上限 %d 条），本条未受理；"+
				"退避后重投，写回请求不丢", len(tasks), q.cap),
		}
	}
	if task.EnqueuedAt.IsZero() {
		task.EnqueuedAt = time.Now().UTC()
	}
	tasks = append(tasks, task)
	sortTasks(tasks)
	return q.save(tasks)
}

// List 列出全部待写回任务（按入队时刻、再按幂等键升序）。
func (q *PendingQueue) List(ctx context.Context) ([]PendingTask, error) {
	if q == nil || q.path == "" {
		return nil, nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	tasks, err := q.load()
	if err != nil {
		return nil, err
	}
	out := append([]PendingTask(nil), tasks...)
	sortTasks(out)
	return out, nil
}

// Due 列出到点可重投的任务（NextAttemptAt 不晚于 now）。
//
// 「到点」的判定只看下一次可重投时刻：没到点就不重投 —— 这就是退避策略
// 在写回腿上的落点。
func (q *PendingQueue) Due(ctx context.Context, now time.Time) ([]PendingTask, error) {
	all, err := q.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]PendingTask, 0, len(all))
	for _, t := range all {
		if t.NextAttemptAt.IsZero() || !t.NextAttemptAt.After(now) {
			out = append(out, t)
		}
	}
	return out, nil
}

// Complete 任务已写回成功：把这条任务从队列里去掉。
//
// 去掉而不是标记完成 —— 队列里的每一条都是「还没写回去的」，留着一条已
// 完成的条目，下一轮重投器会再发一次（虽然幂等键保证不会多派单，但
// 台账上会多出一条没必要的重投痕迹）。
func (q *PendingQueue) Complete(ctx context.Context, key string) error {
	return q.update(ctx, key, nil)
}

// Fail 任务重投失败：记失败原因与次数，并按退避策略算下一次可重投时刻。
//
// 下一次可重投时刻 = 本次失败时刻 + 退避时长。退避时长来自策略
// （指数 + 可复现的抖动），所以同一段失败序列两次运行得到同样的时刻表。
func (q *PendingQueue) Fail(ctx context.Context, key, reason string, policy RetryPolicy, now time.Time) error {
	return q.update(ctx, key, func(t *PendingTask) {
		t.Attempts++
		t.LastError = reason
		t.NextAttemptAt = now.Add(policy.Backoff(t.Attempts))
	})
}

// update 改一条任务（按幂等键定位）。
//
// fn 为 nil 表示「把这条删掉」（已写回成功）。
func (q *PendingQueue) update(ctx context.Context, key string, fn func(*PendingTask)) error {
	if q == nil || q.path == "" {
		return errcode.New(errcode.CodeDispatchLogWriteFailed, PendingStage, "", "待写回队列路径为空")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	q.mu.Lock()
	defer q.mu.Unlock()

	tasks, err := q.load()
	if err != nil {
		return err
	}
	out := make([]PendingTask, 0, len(tasks))
	found := false
	for _, t := range tasks {
		if t.IdempotencyKey != key {
			out = append(out, t)
			continue
		}
		found = true
		if fn != nil {
			fn(&t)
			out = append(out, t)
		}
	}
	if !found {
		return errcode.New(errcode.CodeDispatchLogWriteFailed, PendingStage, key,
			"待写回队列里没有这把幂等键的条目")
	}
	sortTasks(out)
	return q.save(out)
}

// load 读队列文件。
func (q *PendingQueue) load() ([]PendingTask, error) {
	if q.path == "" {
		return nil, errcode.New(errcode.CodeDispatchLogWriteFailed, PendingStage, "", "待写回队列路径为空")
	}
	data, err := os.ReadFile(q.path)
	if err != nil {
		if os.IsNotExist(err) {
			return []PendingTask{}, nil
		}
		return nil, errcode.New(errcode.CodeDispatchLogWriteFailed, PendingStage, "",
			fmt.Sprintf("读待写回队列 %s 失败: %v", q.path, err))
	}
	var f pendingFileJSON
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, errcode.New(errcode.CodeDispatchLogCorrupt, PendingStage, "",
			fmt.Sprintf("待写回队列 %s 格式不对: %v", q.path, err))
	}
	out := make([]PendingTask, 0, len(f.Tasks))
	for _, t := range f.Tasks {
		if strings.TrimSpace(t.IdempotencyKey) == "" {
			continue
		}
		out = append(out, t)
	}
	sortTasks(out)
	return out, nil
}

// save 写队列文件（临时文件 + 改名）。
func (q *PendingQueue) save(tasks []PendingTask) error {
	if q.path == "" {
		return errcode.New(errcode.CodeDispatchLogWriteFailed, PendingStage, "", "待写回队列路径为空")
	}
	f := pendingFileJSON{Version: pendingFileVersion, Tasks: tasks}
	if f.Tasks == nil {
		f.Tasks = []PendingTask{}
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return errcode.New(errcode.CodeDispatchLogWriteFailed, PendingStage, "",
			fmt.Sprintf("序列化待写回队列失败: %v", err))
	}
	data = append(data, '\n')

	if dir := filepath.Dir(q.path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return errcode.New(errcode.CodeDispatchLogWriteFailed, PendingStage, "",
				fmt.Sprintf("创建待写回队列目录 %s 失败: %v", dir, err))
		}
	}
	tmp := q.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return errcode.New(errcode.CodeDispatchLogWriteFailed, PendingStage, "",
			fmt.Sprintf("写待写回队列 %s 失败: %v", tmp, err))
	}
	if err := os.Rename(tmp, q.path); err != nil {
		os.Remove(tmp)
		return errcode.New(errcode.CodeDispatchLogWriteFailed, PendingStage, "",
			fmt.Sprintf("落盘待写回队列 %s 失败: %v", q.path, err))
	}
	return nil
}

// sortTasks 按入队时刻升序、同刻按幂等键升序。
//
// 排序稳定：同一批任务两次写出的文件逐字节一致，重投顺序也可复现。
func sortTasks(tasks []PendingTask) {
	sort.SliceStable(tasks, func(i, j int) bool {
		if !tasks[i].EnqueuedAt.Equal(tasks[j].EnqueuedAt) {
			return tasks[i].EnqueuedAt.Before(tasks[j].EnqueuedAt)
		}
		return tasks[i].IdempotencyKey < tasks[j].IdempotencyKey
	})
}
