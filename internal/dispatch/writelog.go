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

// writeLogVersion 写回台账文件格式版本。
const writeLogVersion = 1

// writeLogJSON 写回台账的文件形态。
type writeLogJSON struct {
	Version int           `json:"version"`
	Records []WriteRecord `json:"records"`
}

// FileWriteLogStore 纯标准库文件后端：写回台账落成一个 JSON 文件。
//
// 与派单台账（FileLogStore）同构但独立一份文件。理由是生命周期不同：
// 派单台账回答「哪些单派出去了」，写回台账回答「台账状态被谁改成了什么、
// 走到哪一步、凭什么」。两份文件各有各的保留期，混在一起会出现「派单
// 台账清理的时候把写回留痕一起清了」这类事故 —— 而写回留痕恰恰是
// 「这台设备当时为什么被标成闲置」的答案。
//
// 写入用「临时文件 + 改名」，中途断电不会留下半截文件；整个 store 一把
// 互斥锁，换来「同键并发回写只落一条记录」的硬保证。
type FileWriteLogStore struct {
	path string
	mu   sync.Mutex
}

// NewFileWriteLogStore 造一个文件后端写回台账。
func NewFileWriteLogStore(path string) *FileWriteLogStore {
	return &FileWriteLogStore{path: path}
}

// Path 返回台账文件路径。
func (s *FileWriteLogStore) Path() string { return s.path }

// Lookup 按幂等键查记录。
func (s *FileWriteLogStore) Lookup(ctx context.Context, key string) (WriteRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	recs, err := s.load()
	if err != nil {
		return WriteRecord{}, false, err
	}
	for _, r := range recs {
		if r.IdempotencyKey == key {
			return r, true, nil
		}
	}
	return WriteRecord{}, false, nil
}

// Put 写一条记录（同键覆盖）。
func (s *FileWriteLogStore) Put(ctx context.Context, rec WriteRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	recs, err := s.load()
	if err != nil {
		return err
	}
	return s.save(mergeWriteRecord(recs, rec))
}

// List 列出全部记录（按幂等键升序）。
func (s *FileWriteLogStore) List(ctx context.Context) ([]WriteRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	recs, err := s.load()
	if err != nil {
		return nil, err
	}
	out := append([]WriteRecord(nil), recs...)
	sortWriteRecords(out)
	return out, nil
}

// Tx 在一个事务边界内执行 fn。
//
// 语义与派单台账一致：fn 里的读改写全部作用在内存副本上；fn 返回 nil 才把
// 副本整体落盘，返回错误则本次改动**一条都不落**。
func (s *FileWriteLogStore) Tx(ctx context.Context, fn func(tx WriteTx) error) error {
	if fn == nil {
		return errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "", "事务回调为空")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	recs, err := s.load()
	if err != nil {
		return err
	}
	tx := &fileWriteLogTx{recs: append([]WriteRecord(nil), recs...)}
	if err := fn(tx); err != nil {
		return err
	}
	return s.save(tx.recs)
}

// fileWriteLogTx 事务句柄：改动先落在内存副本上。
type fileWriteLogTx struct {
	recs []WriteRecord
}

// Lookup 事务内查记录。
func (t *fileWriteLogTx) Lookup(ctx context.Context, key string) (WriteRecord, bool, error) {
	for _, r := range t.recs {
		if r.IdempotencyKey == key {
			return r, true, nil
		}
	}
	return WriteRecord{}, false, nil
}

// Put 事务内写记录（同键覆盖）。
func (t *fileWriteLogTx) Put(ctx context.Context, rec WriteRecord) error {
	t.recs = mergeWriteRecord(t.recs, rec)
	return nil
}

// mergeWriteRecord 把一条记录并进记录集合（同键覆盖）。
//
// 幂等键唯一：同一把键在写回台账里只能有一行 —— 状态迁移是**串行**的，
// 两次并发回写只能有一次落地，否则台账上会出现「两个 dispatched」。
func mergeWriteRecord(recs []WriteRecord, rec WriteRecord) []WriteRecord {
	out := make([]WriteRecord, 0, len(recs)+1)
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
	sortWriteRecords(out)
	return out
}

// load 读写回台账文件。
//
// 文件不存在不算错误（还没回写过）；文件在但读不出来或格式不对，报
// DISPATCH_LOG_CORRUPT —— 里面存着「台账状态被谁改成什么」，读不出来就
// 可能覆盖掉别人的改动，这种情况必须让人来修。
func (s *FileWriteLogStore) load() ([]WriteRecord, error) {
	if s.path == "" {
		return nil, errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "", "写回台账路径为空")
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return []WriteRecord{}, nil
		}
		return nil, errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "",
			fmt.Sprintf("读写回台账 %s 失败: %v", s.path, err))
	}
	var f writeLogJSON
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, errcode.New(errcode.CodeDispatchLogCorrupt, stage, "",
			fmt.Sprintf("写回台账 %s 格式不对: %v", s.path, err))
	}
	out := make([]WriteRecord, 0, len(f.Records))
	for _, r := range f.Records {
		if r.IdempotencyKey == "" {
			continue
		}
		out = append(out, r)
	}
	sortWriteRecords(out)
	return out, nil
}

// save 写写回台账文件（临时文件 + 改名）。
//
// 按幂等键排序后写：同一批记录两次写出的文件逐字节一致。
func (s *FileWriteLogStore) save(recs []WriteRecord) error {
	if s.path == "" {
		return errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "", "写回台账路径为空")
	}
	sorted := append([]WriteRecord(nil), recs...)
	sortWriteRecords(sorted)

	f := writeLogJSON{Version: writeLogVersion, Records: sorted}
	if f.Records == nil {
		f.Records = []WriteRecord{}
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "",
			fmt.Sprintf("序列化写回台账失败: %v", err))
	}
	data = append(data, '\n')

	if dir := filepath.Dir(s.path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "",
				fmt.Sprintf("创建写回台账目录 %s 失败: %v", dir, err))
		}
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "",
			fmt.Sprintf("写写回台账 %s 失败: %v", tmp, err))
	}
	if err := os.Rename(tmp, s.path); err != nil {
		os.Remove(tmp)
		return errcode.New(errcode.CodeDispatchLogWriteFailed, stage, "",
			fmt.Sprintf("落盘写回台账 %s 失败: %v", s.path, err))
	}
	return nil
}
