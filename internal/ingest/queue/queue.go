// Package queue 是写入侧的背压队列：内存有上限，超出的部分落盘兜底。
//
// 为什么要有它：常驻服务一轮采集能拿到几万行事实，若下游存储一时写不进去，
// 只有两种选择 —— 硬塞（撑爆内存）或丢掉（数据没了）。两个都不能要。
// 这里的做法是第三种：内存装不下的先落盘，同时给调用方一个「可重试」的
// 错误码，让它退避后重投，而不是让数据悄悄消失。
//
// 语义对齐源产品的接入主路径：请求进来后批量推入写入队列，队列满时返回
// 一个「可重试」的错误（源产品返回 ErrQueueFullHTTPRetry），由调用方退避
// 后重投 —— 绝不静默丢数据。本包把同一套语义落在医院侧的写入侧。
//
// 三条不变量：
//  1. 队列满时返回 QUEUE_FULL（可重试），本批数据**不受理** —— 调用方手里
//     仍然拿着这批数据，重投不会产生重复。
//  2. 落盘兜底的文件按序号命名，先进先出，取回时顺序与写入顺序一致。
//  3. 落盘用「先写临时文件再改名」：进程被强杀时不会留下半截文件冒充完整批次。
package queue

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"device-utilization-review/internal/errcode"
	"device-utilization-review/internal/ingest"
)

const (
	// Stage 阶段名，进错误信息。
	Stage = "ingest_queue"
	// DefaultMaxInMemory 内存队列默认上限（条）。
	DefaultMaxInMemory = 50000
)

// Options 队列的可调参数。
type Options struct {
	// MaxInMemory 内存里最多留多少条事实行。超出部分落盘（配了 SpillDir 时）。
	MaxInMemory int
	// SpillDir 落盘兜底目录。为空表示不落盘，内存装不下即报队列满。
	SpillDir string
	// MaxRows 队列总上限（内存 + 落盘）。0 表示不限。
	MaxRows int
	// Now 取当前时间（只用于落盘文件名），测试可注入固定值。
	Now func() time.Time
}

// Stats 队列的统计口径。
type Stats struct {
	// Pushed 累计受理条数。
	Pushed int
	// Resident 当前还留在队列里的条数（内存 + 落盘）。
	Resident int
	// InMemory 当前留在内存里的条数。
	InMemory int
	// Spilled 累计落盘条数。
	Spilled int
	// SpillFiles 累计落盘文件数。
	SpillFiles int
	// SpillBytes 累计落盘字节数。
	SpillBytes int64
	// RejectedBatches 因队列满被拒的批次数。
	RejectedBatches int
	// RejectedRows 因队列满被拒的条数。
	RejectedRows int
}

// Queue 带背压的写入队列，实现 ingest.FactSink。
type Queue struct {
	mu   sync.Mutex
	opts Options

	mem    []ingest.FactRow
	spills []spillFile
	seq    int

	// spilling 一旦开始落盘，后续批次继续落盘 —— 保证取回时顺序不乱。
	spilling bool

	stats Stats
}

// spillFile 一个落盘批次文件。
type spillFile struct {
	seq  int
	path string
	rows int
}

// New 建队列。SpillDir 非空时会把它建出来。
func New(opts Options) (*Queue, error) {
	if opts.MaxInMemory <= 0 {
		opts.MaxInMemory = DefaultMaxInMemory
	}
	if opts.SpillDir != "" {
		if err := os.MkdirAll(opts.SpillDir, 0o755); err != nil {
			return nil, fmt.Errorf("建落盘目录 %s 失败: %w", opts.SpillDir, err)
		}
	}
	return &Queue{opts: opts}, nil
}

// Name 来源标识。
func (q *Queue) Name() string { return Stage }

// Stats 返回统计口径（副本）。
func (q *Queue) Stats() Stats {
	q.mu.Lock()
	defer q.mu.Unlock()
	s := q.stats
	s.InMemory = len(q.mem)
	return s
}

// Push 推入一批事实行。实现 ingest.FactSink。
//
// 队列满时返回 QUEUE_FULL（可重试）并且**不受理**这批数据：调用方手里仍有
// 这批数据，退避后重投即可，不会重复也不会丢。
func (q *Queue) Push(ctx context.Context, facts []ingest.FactRow) error {
	if len(facts) == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	q.mu.Lock()
	defer q.mu.Unlock()

	if cap := q.capacity(); cap > 0 && q.stats.Resident+len(facts) > cap {
		return q.reject(len(facts), fmt.Sprintf(
			"写入队列已满（当前 %d 条 / 上限 %d 条），本批 %d 条未受理；退避后重投，事实行不丢",
			q.stats.Resident, cap, len(facts)))
	}

	// 内存装不下（或已经开始落盘）时落盘兜底：数据不丢，只是先在磁盘上等着。
	if q.opts.SpillDir != "" && (q.spilling || len(q.mem)+len(facts) > q.opts.MaxInMemory) {
		if err := q.spill(facts); err != nil {
			return err
		}
		q.stats.Pushed += len(facts)
		q.stats.Resident += len(facts)
		return nil
	}

	q.mem = append(q.mem, facts...)
	q.stats.Pushed += len(facts)
	q.stats.Resident += len(facts)
	return nil
}

// Drain 取回队列里的全部事实行（内存 + 落盘），按写入顺序，并清空队列。
func (q *Queue) Drain(ctx context.Context) ([]ingest.FactRow, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()

	out := make([]ingest.FactRow, 0, q.stats.Resident)
	out = append(out, q.mem...)
	for _, sp := range q.spills {
		rows, err := readSpill(sp.path)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	for _, sp := range q.spills {
		_ = os.Remove(sp.path)
	}
	q.mem = nil
	q.spills = nil
	q.spilling = false
	q.stats.Resident = 0
	return out, nil
}

// capacity 队列总容量。没配落盘目录时，内存上限就是总上限。
func (q *Queue) capacity() int {
	if q.opts.MaxRows > 0 {
		return q.opts.MaxRows
	}
	if q.opts.SpillDir == "" {
		return q.opts.MaxInMemory
	}
	return 0
}

// reject 记一次「队列满」的拒收，并给出可重试错误。
func (q *Queue) reject(rows int, msg string) error {
	q.stats.RejectedBatches++
	q.stats.RejectedRows += rows
	return &errcode.Error{
		Code:      errcode.CodeQueueFull,
		Stage:     Stage,
		Retryable: true,
		Message:   msg,
	}
}

// spill 把一批事实行落盘。
//
// 先写临时文件再改名：进程被强杀时不会留下半截文件冒充完整批次。
func (q *Queue) spill(facts []ingest.FactRow) error {
	q.seq++
	name := fmt.Sprintf("facts-%06d-%s.jsonl", q.seq, q.now().UTC().Format("20060102T150405Z"))
	final := filepath.Join(q.opts.SpillDir, name)
	tmp := final + ".tmp"

	f, err := os.Create(tmp)
	if err != nil {
		return &errcode.Error{
			Code:      errcode.CodeQueueFull,
			Stage:     Stage,
			Retryable: true,
			Message:   fmt.Sprintf("落盘兜底失败（建文件 %s）：%v；本批 %d 条未受理，退避后重投", tmp, err, len(facts)),
			Err:       err,
		}
	}
	written := int64(0)
	for _, fact := range facts {
		line, err := json.Marshal(toRecord(fact))
		if err != nil {
			f.Close()
			_ = os.Remove(tmp)
			return &errcode.Error{
				Code:      errcode.CodePayloadInvalid,
				Stage:     Stage,
				Retryable: false,
				Message:   fmt.Sprintf("落盘兜底时序列化失败: %v", err),
				Err:       err,
			}
		}
		line = append(line, '\n')
		n, err := f.Write(line)
		if err != nil {
			f.Close()
			_ = os.Remove(tmp)
			return &errcode.Error{
				Code:      errcode.CodeQueueFull,
				Stage:     Stage,
				Retryable: true,
				Message:   fmt.Sprintf("落盘兜底失败（写文件 %s）：%v；本批 %d 条未受理，退避后重投", tmp, err, len(facts)),
				Err:       err,
			}
		}
		written += int64(n)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return &errcode.Error{
			Code:      errcode.CodeQueueFull,
			Stage:     Stage,
			Retryable: true,
			Message:   fmt.Sprintf("落盘兜底失败（刷盘 %s）：%v；本批 %d 条未受理，退避后重投", tmp, err, len(facts)),
			Err:       err,
		}
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return &errcode.Error{
			Code:      errcode.CodeQueueFull,
			Stage:     Stage,
			Retryable: true,
			Message:   fmt.Sprintf("落盘兜底失败（关文件 %s）：%v；本批 %d 条未受理，退避后重投", tmp, err, len(facts)),
			Err:       err,
		}
	}
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return &errcode.Error{
			Code:      errcode.CodeQueueFull,
			Stage:     Stage,
			Retryable: true,
			Message:   fmt.Sprintf("落盘兜底失败（改名 %s）：%v；本批 %d 条未受理，退避后重投", tmp, err, len(facts)),
			Err:       err,
		}
	}

	q.spilling = true
	q.spills = append(q.spills, spillFile{seq: q.seq, path: final, rows: len(facts)})
	q.stats.Spilled += len(facts)
	q.stats.SpillFiles++
	q.stats.SpillBytes += written
	return nil
}

// now 取当前时间。
func (q *Queue) now() time.Time {
	if q.opts.Now != nil {
		return q.opts.Now()
	}
	return time.Now()
}

// record 落盘格式：一条事实行一个 JSON 对象。
type record struct {
	EntityKey string            `json:"entity_key"`
	Metric    string            `json:"metric"`
	TS        string            `json:"ts"`
	Value     float64           `json:"value"`
	Source    string            `json:"source"`
	RowRef    rowRef            `json:"row_ref"`
	Dims      map[string]string `json:"dims,omitempty"`
}

// rowRef 证据锚点的落盘形态。
type rowRef struct {
	Source  string `json:"source"`
	Line    int    `json:"line"`
	RawLine string `json:"raw_line"`
}

// toRecord 事实行 → 落盘记录。
func toRecord(f ingest.FactRow) record {
	return record{
		EntityKey: f.EntityKey,
		Metric:    f.Metric,
		TS:        f.TS.UTC().Format(time.RFC3339Nano),
		Value:     f.Value,
		Source:    f.Source,
		RowRef: rowRef{
			Source:  f.RowRef.Source,
			Line:    f.RowRef.Line,
			RawLine: f.RowRef.RawLine,
		},
		Dims: f.Dims,
	}
}

// fromRecord 落盘记录 → 事实行。
func fromRecord(r record) (ingest.FactRow, error) {
	ts, err := time.Parse(time.RFC3339Nano, r.TS)
	if err != nil {
		return ingest.FactRow{}, fmt.Errorf("落盘记录时间无法解析 %q: %w", r.TS, err)
	}
	return ingest.FactRow{
		EntityKey: r.EntityKey,
		Metric:    r.Metric,
		TS:        ts.UTC(),
		Value:     r.Value,
		Source:    r.Source,
		RowRef: ingest.RowRef{
			Source:  r.RowRef.Source,
			Line:    r.RowRef.Line,
			RawLine: r.RowRef.RawLine,
		},
		Dims: r.Dims,
	}, nil
}

// readSpill 读回一个落盘批次文件。
func readSpill(path string) ([]ingest.FactRow, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, &errcode.Error{
			Code:      errcode.CodeQueueFull,
			Stage:     Stage,
			Retryable: true,
			Message:   fmt.Sprintf("读落盘批次 %s 失败: %v", path, err),
			Err:       err,
		}
	}
	defer f.Close()

	var out []ingest.FactRow
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	line := 0
	for sc.Scan() {
		line++
		text := strings.TrimSpace(sc.Text())
		if text == "" {
			continue
		}
		var r record
		if err := json.Unmarshal([]byte(text), &r); err != nil {
			return nil, &errcode.Error{
				Code:      errcode.CodePayloadInvalid,
				Stage:     Stage,
				Retryable: false,
				Message:   fmt.Sprintf("落盘批次 %s 第 %d 行内容损坏: %v", path, line, err),
				Err:       err,
			}
		}
		fact, err := fromRecord(r)
		if err != nil {
			return nil, &errcode.Error{
				Code:      errcode.CodePayloadInvalid,
				Stage:     Stage,
				Retryable: false,
				Message:   fmt.Sprintf("落盘批次 %s 第 %d 行记录无法还原: %v", path, line, err),
				Err:       err,
			}
		}
		out = append(out, fact)
	}
	if err := sc.Err(); err != nil {
		return nil, &errcode.Error{
			Code:      errcode.CodeQueueFull,
			Stage:     Stage,
			Retryable: true,
			Message:   fmt.Sprintf("读落盘批次 %s 失败: %v", path, err),
			Err:       err,
		}
	}
	return out, nil
}
