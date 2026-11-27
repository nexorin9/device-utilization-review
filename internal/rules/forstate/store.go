package forstate

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"device-utilization-review/internal/errcode"
)

// Store 告警状态的持久化。
//
// 这一层存在的理由只有一条：**进程重启后，「这台机器已经连续闲置了
// 三周」不能变成「刚开始观察」**。持续时长的计数起点（ActiveAt）必须
// 落到磁盘上，服务重启、机器重启、发布新版本之后都还在。
type Store interface {
	// Load 读回全部状态；从没存过时返回空列表而不是错误。
	Load() ([]Alert, error)
	// Save 覆盖式保存全部状态。
	Save(alerts []Alert) error
}

// MemoryStore 内存实现：状态只在进程内存里，退出即丢。
//
// 用于「不需要跨重启保持连续时长」的场景（比如一次性回放），以及
// 单元测试里的默认存储。
type MemoryStore struct {
	mu     sync.Mutex
	alerts []Alert
}

// NewMemoryStore 创建一个内存存储。
func NewMemoryStore() *MemoryStore { return &MemoryStore{} }

// Load 读回状态副本。
func (s *MemoryStore) Load() ([]Alert, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Alert, len(s.alerts))
	copy(out, s.alerts)
	return out, nil
}

// Save 覆盖式保存状态副本。
func (s *MemoryStore) Save(alerts []Alert) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.alerts = make([]Alert, len(alerts))
	copy(s.alerts, alerts)
	return nil
}

// stateFile 状态文件在磁盘上的样子。
type stateFile struct {
	// Version 文件格式版本。
	Version int `json:"version"`
	// SavedAt 落盘时点。
	SavedAt time.Time `json:"saved_at"`
	// Alerts 全部告警状态。
	Alerts []Alert `json:"alerts"`
}

// stateFileVersion 当前状态文件格式版本。
const stateFileVersion = 1

// FileStore 文件实现：一个 JSON 文件，写临时文件再改名（原子替换）。
//
// 用纯标准库：院内服务器常常没有外网，装不上驱动；这一层不能因为一个
// 存储实现把整个二进制拖到装不上依赖的地步。
type FileStore struct {
	mu   sync.Mutex
	path string
}

// NewFileStore 创建一个文件存储。
func NewFileStore(path string) *FileStore { return &FileStore{path: path} }

// Path 返回状态文件路径。
func (s *FileStore) Path() string { return s.path }

// Load 读回状态。
//
// 文件不存在不算错（还没存过）；文件在但读不出来或不是合法 JSON 才算错 ——
// 那种情况必须让人知道，而不是当成「没有状态」从头数天数。
func (s *FileStore) Load() ([]Alert, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, errorfWithCause(errcode.CodeRuleStateStoreCorrupt, "",
			fmt.Sprintf("告警状态文件读不出来：%v", err), err)
	}
	if len(data) == 0 {
		return nil, nil
	}
	var f stateFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, errorfWithCause(errcode.CodeRuleStateStoreCorrupt, "",
			fmt.Sprintf("告警状态文件不是合法 JSON：%v（文件 %s 坏了要人来修）", err, s.path), err)
	}
	if f.Version != stateFileVersion {
		return nil, errorfWithCause(errcode.CodeRuleStateStoreCorrupt, "",
			fmt.Sprintf("告警状态文件版本是 %d，本程序只认 %d（文件 %s 坏了要人来修）",
				f.Version, stateFileVersion, s.path), nil)
	}
	return f.Alerts, nil
}

// Save 覆盖式保存状态：先写临时文件，再改名替换。
//
// 改名替换是原子的：进程在写的过程中被杀，磁盘上要么是旧文件、要么是
// 新文件，不会留下半截 JSON 把状态写坏。
func (s *FileStore) Save(alerts []Alert) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	dir := filepath.Dir(s.path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return errorfWithCause(errcode.CodeRuleStateStoreWriteFailed, "",
				fmt.Sprintf("状态目录建不出来：%v", err), err)
		}
	}
	f := stateFile{
		Version: stateFileVersion,
		SavedAt: time.Now().UTC(),
		Alerts:  alerts,
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return errorfWithCause(errcode.CodeRuleStateStoreWriteFailed, "",
			fmt.Sprintf("状态序列化失败：%v", err), err)
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return errorfWithCause(errcode.CodeRuleStateStoreWriteFailed, "",
			fmt.Sprintf("状态写不进临时文件：%v", err), err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		// 改名失败就把临时文件清掉，别留下半截文件躺在数据目录里。
		_ = os.Remove(tmp)
		return errorfWithCause(errcode.CodeRuleStateStoreWriteFailed, "",
			fmt.Sprintf("状态文件替换失败：%v", err), err)
	}
	return nil
}
