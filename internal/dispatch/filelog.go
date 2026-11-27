package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"device-utilization-review/internal/errcode"
)

// fileLogVersion 派单台账文件格式版本。
const fileLogVersion = 1

// fileLogJSON 派单台账的文件形态。
type fileLogJSON struct {
	Version int      `json:"version"`
	Records []Record `json:"records"`
}

// FileLogStore 纯标准库文件后端：派单台账落成一个 JSON 文件。
//
// 为什么用文件而不是数据库：派单台账的量级是「一天几十条工单」，
// 信息科要能自己 cat 一眼、人工改一行；写入用「临时文件 + 改名」，
// 中途断电不会留下半截文件 —— 半截台账比没有台账更危险。
//
// 并发：整个 store 一把互斥锁。
//
//	派单台账天然是低频写入（人工点一次写一次），一把全局锁足够；
//	它换来的是「同键并发派单只落一条记录」的硬保证 —— 两个界面同时点了
//	同一台设备，只有一个人真的派出去了，另一个直接拿到既有工单号。
type FileLogStore struct {
	path string
	mu   sync.Mutex
}

// NewFileLogStore 造一个文件后端派单台账。
func NewFileLogStore(path string) *FileLogStore {
	return &FileLogStore{path: path}
}

// Path 返回台账文件路径。
func (s *FileLogStore) Path() string { return s.path }

// Lookup 按幂等键查记录。
func (s *FileLogStore) Lookup(ctx context.Context, key string) (Record, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	recs, err := s.load()
	if err != nil {
		return Record{}, false, err
	}
	for _, r := range recs {
		if r.IdempotencyKey == key {
			return r, true, nil
		}
	}
	return Record{}, false, nil
}

// Put 写一条记录（同键覆盖）。
func (s *FileLogStore) Put(ctx context.Context, rec Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	recs, err := s.load()
	if err != nil {
		return err
	}
	merged := mergeRecord(recs, rec)
	return s.save(merged)
}

// List 列出全部记录（按幂等键升序）。
func (s *FileLogStore) List(ctx context.Context) ([]Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	recs, err := s.load()
	if err != nil {
		return nil, err
	}
	out := append([]Record(nil), recs...)
	sortRecords(out)
	return out, nil
}

// Tx 在一个事务边界内执行 fn。
//
// 语义：fn 里的读改写全部作用在内存副本上；fn 返回 nil 才把副本整体落盘，
// 返回错误则本次改动**一条都不落**。落盘本身是「临时文件 + 改名」，
// 所以进程在写的瞬间被杀，台上要么是旧内容、要么是新内容，不会是半截。
func (s *FileLogStore) Tx(ctx context.Context, fn func(tx LogTx) error) error {
	if fn == nil {
		return errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "", "事务回调为空")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	recs, err := s.load()
	if err != nil {
		return err
	}
	tx := &fileLogTx{recs: append([]Record(nil), recs...)}
	if err := fn(tx); err != nil {
		return err
	}
	return s.save(tx.recs)
}

// fileLogTx 事务句柄：改动先落在内存副本上。
type fileLogTx struct {
	recs []Record
}

// Lookup 事务内查记录。
func (t *fileLogTx) Lookup(ctx context.Context, key string) (Record, bool, error) {
	for _, r := range t.recs {
		if r.IdempotencyKey == key {
			return r, true, nil
		}
	}
	return Record{}, false, nil
}

// Put 事务内写记录（同键覆盖）。
func (t *fileLogTx) Put(ctx context.Context, rec Record) error {
	t.recs = mergeRecord(t.recs, rec)
	return nil
}

// mergeRecord 把一条记录并进记录集合（同键覆盖）。
//
// 幂等键唯一：同一把键在台账里只能有一行。这是「同键两次派单只落一条
// dispatch_log」这条硬要求的落点 —— 不是靠调用方自觉，是数据结构本身
// 不允许出现第二行。
func mergeRecord(recs []Record, rec Record) []Record {
	out := make([]Record, 0, len(recs)+1)
	replaced := false
	for _, r := range recs {
		if r.IdempotencyKey == rec.IdempotencyKey {
			if !replaced {
				out = append(out, rec)
				replaced = true
			}
			continue
		}
		out = append(out, r)
	}
	if !replaced {
		out = append(out, rec)
	}
	sortRecords(out)
	return out
}

// load 读台账文件。
//
// 文件不存在不算错误（还没派过单）；文件在但读不出来或格式不对，报
// DISPATCH_LOG_CORRUPT —— 里面存着「哪些单已经派出去了」，读不出来就可能
// 重复派单，这种情况必须让人来修，不能当成「空的」。
func (s *FileLogStore) load() ([]Record, error) {
	if s.path == "" {
		return nil, errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "", "派单台账路径为空")
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return []Record{}, nil
		}
		return nil, errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "",
			fmt.Sprintf("读派单台账 %s 失败: %v", s.path, err))
	}
	var f fileLogJSON
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, errcode.New(errcode.CodeDispatchLogCorrupt, stage, "",
			fmt.Sprintf("派单台账 %s 格式不对: %v", s.path, err))
	}
	out := make([]Record, 0, len(f.Records))
	for _, r := range f.Records {
		if r.IdempotencyKey == "" {
			continue
		}
		out = append(out, r)
	}
	sortRecords(out)
	return out, nil
}

// save 写台账文件（临时文件 + 改名）。
//
// 按幂等键排序后写：同一批记录两次写出的文件逐字节一致。
func (s *FileLogStore) save(recs []Record) error {
	if s.path == "" {
		return errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "", "派单台账路径为空")
	}
	sorted := append([]Record(nil), recs...)
	sortRecords(sorted)

	f := fileLogJSON{Version: fileLogVersion, Records: sorted}
	if f.Records == nil {
		f.Records = []Record{}
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "",
			fmt.Sprintf("序列化派单台账失败: %v", err))
	}
	data = append(data, '\n')

	if dir := filepath.Dir(s.path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "",
				fmt.Sprintf("创建派单台账目录 %s 失败: %v", dir, err))
		}
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "",
			fmt.Sprintf("写派单台账 %s 失败: %v", tmp, err))
	}
	if err := os.Rename(tmp, s.path); err != nil {
		os.Remove(tmp)
		return errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "",
			fmt.Sprintf("落盘派单台账 %s 失败: %v", s.path, err))
	}
	return nil
}
