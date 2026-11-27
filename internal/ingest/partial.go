package ingest

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"device-utilization-review/internal/errcode"
)

// Rejection 一条被下游拒绝的事实行。
//
// 拒收不是丢弃：它带着原始行引用、错误码与原因留在这里，可以写进重放文件，
// 等下游恢复后原样再投一次。
type Rejection struct {
	// Row 被拒的事实行（含证据锚点）。
	Row FactRow
	// Code 拒收原因的错误码。
	Code errcode.Code
	// Reason 一句可读的说明。
	Reason string
}

// RowSink 可选的下游接口：能逐条给出结果的下游。
//
// 只有实现了这个接口的下游才走「部分成功」语义；普通 FactSink 仍然是
// 「整批要么全落要么全不落」。区分这两种语义的原因是：有的下游能说清
// 「这 10 条里 8 条入库了、2 条被拒」，有的下游只有一个成败信号 ——
// 对后者谎报「部分成功」比老实报错更糟。
type RowSink interface {
	PushRows(ctx context.Context, facts []FactRow) (accepted []FactRow, rejected []Rejection, err error)
}

// PartialError 部分成功错误：成功部分已入库，失败部分可重放。
//
// 它是一个「警告型」错误：调用方拿到它时不能当成整批失败去重投整批
// （重投会把已成功的部分再写一遍），而应当只重放失败的那部分。
type PartialError struct {
	// Stage 阶段：哪条接缝出的问题。
	Stage string
	// Accepted 成功入库的条数。
	Accepted int
	// Rejected 被拒的条数。
	Rejected int
	// Err 原始错误（可为 nil）。
	Err error
}

// Error 渲染成一句话。
func (e *PartialError) Error() string {
	return fmt.Sprintf("%s [阶段 %s] 一批 %d 条：成功 %d 条，被拒 %d 条（失败部分可重放）",
		errcode.CodePartialSuccess, e.Stage, e.Accepted+e.Rejected, e.Accepted, e.Rejected)
}

// Unwrap 保留原始错误。
func (e *PartialError) Unwrap() error { return e.Err }

// replayRecord 重放文件里的一条记录。
type replayRecord struct {
	EntityKey string       `json:"entity_key"`
	Metric    string       `json:"metric"`
	TS        string       `json:"ts"`
	Value     float64      `json:"value"`
	Source    string       `json:"source"`
	RowRef    replayRowRef `json:"row_ref"`
	Code      string       `json:"code"`
	Reason    string       `json:"reason"`
}

// replayRowRef 证据锚点的重放形态。
type replayRowRef struct {
	Source  string `json:"source"`
	Line    int    `json:"line"`
	RawLine string `json:"raw_line"`
}

// WriteReplayFile 把被拒的事实行写成可重放文件（JSONL，一行一条）。
//
// 写的是「原始行 + 错误码 + 原因」，不是只有行号 —— 重放时不需要回到
// 原始文件重新解析，证据锚点也在里面。
func WriteReplayFile(path string, rejected []Rejection) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("重放文件路径为空")
	}
	f, err := os.Create(path)
	if err != nil {
		return &errcode.Error{
			Code:      errcode.CodePartialSuccess,
			Stage:     "replay_file",
			Retryable: true,
			Message:   fmt.Sprintf("写重放文件 %s 失败: %v", path, err),
			Err:       err,
		}
	}
	w := bufio.NewWriter(f)
	for _, r := range rejected {
		rec := replayRecord{
			EntityKey: r.Row.EntityKey,
			Metric:    r.Row.Metric,
			TS:        r.Row.TS.UTC().Format(time.RFC3339Nano),
			Value:     r.Row.Value,
			Source:    r.Row.Source,
			RowRef: replayRowRef{
				Source:  r.Row.RowRef.Source,
				Line:    r.Row.RowRef.Line,
				RawLine: r.Row.RowRef.RawLine,
			},
			Code:   string(r.Code),
			Reason: r.Reason,
		}
		line, err := json.Marshal(rec)
		if err != nil {
			f.Close()
			return &errcode.Error{
				Code:      errcode.CodePartialSuccess,
				Stage:     "replay_file",
				Retryable: false,
				Message:   fmt.Sprintf("序列化重放记录失败: %v", err),
				Err:       err,
			}
		}
		if _, err := w.Write(append(line, '\n')); err != nil {
			f.Close()
			return &errcode.Error{
				Code:      errcode.CodePartialSuccess,
				Stage:     "replay_file",
				Retryable: true,
				Message:   fmt.Sprintf("写重放文件 %s 失败: %v", path, err),
				Err:       err,
			}
		}
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return &errcode.Error{
			Code:      errcode.CodePartialSuccess,
			Stage:     "replay_file",
			Retryable: true,
			Message:   fmt.Sprintf("刷重放文件 %s 失败: %v", path, err),
			Err:       err,
		}
	}
	if err := f.Close(); err != nil {
		return &errcode.Error{
			Code:      errcode.CodePartialSuccess,
			Stage:     "replay_file",
			Retryable: true,
			Message:   fmt.Sprintf("关重放文件 %s 失败: %v", path, err),
			Err:       err,
		}
	}
	return nil
}

// ReadReplayFile 读回一个可重放文件。
func ReadReplayFile(path string) ([]Rejection, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, &errcode.Error{
			Code:      errcode.CodePartialSuccess,
			Stage:     "replay_file",
			Retryable: true,
			Message:   fmt.Sprintf("读重放文件 %s 失败: %v", path, err),
			Err:       err,
		}
	}
	defer f.Close()

	var out []Rejection
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	line := 0
	for sc.Scan() {
		line++
		text := strings.TrimSpace(sc.Text())
		if text == "" {
			continue
		}
		var rec replayRecord
		if err := json.Unmarshal([]byte(text), &rec); err != nil {
			return nil, &errcode.Error{
				Code:      errcode.CodePayloadInvalid,
				Stage:     "replay_file",
				Retryable: false,
				Message:   fmt.Sprintf("重放文件 %s 第 %d 行内容损坏: %v", path, line, err),
				Err:       err,
			}
		}
		ts, err := time.Parse(time.RFC3339Nano, rec.TS)
		if err != nil {
			return nil, &errcode.Error{
				Code:      errcode.CodePayloadInvalid,
				Stage:     "replay_file",
				Retryable: false,
				Message:   fmt.Sprintf("重放文件 %s 第 %d 行时间无法解析 %q: %v", path, line, rec.TS, err),
				Err:       err,
			}
		}
		out = append(out, Rejection{
			Row: FactRow{
				EntityKey: rec.EntityKey,
				Metric:    rec.Metric,
				TS:        ts.UTC(),
				Value:     rec.Value,
				Source:    rec.Source,
				RowRef: RowRef{
					Source:  rec.RowRef.Source,
					Line:    rec.RowRef.Line,
					RawLine: rec.RowRef.RawLine,
				},
			},
			Code:   errcode.Code(rec.Code),
			Reason: rec.Reason,
		})
	}
	if err := sc.Err(); err != nil {
		return nil, &errcode.Error{
			Code:      errcode.CodePayloadInvalid,
			Stage:     "replay_file",
			Retryable: false,
			Message:   fmt.Sprintf("读重放文件 %s 失败: %v", path, err),
			Err:       err,
		}
	}
	return out, nil
}
