package store

// 存储后端的选择开关。
//
// 为什么要一个开关：院内机器情况不一样 —— 有的能装 SQLite 驱动，有的
// 离线内网装不上。配置里 store.backend = sqlite | file 决定用哪一套，
// 业务代码只认 Store 接口，不认具体后端。
//
// 两套后端的行为约定（一致性测试见 internal/store/conformance_test.go）：
//
//	写入        两套都按 (实体键, 指标, 事实时间, 来源) 幂等去重；
//	            一批要么全落要么全不落；坏行一条都不留。
//	查询        同一批事实写进两套后端，逐条查回来字段逐个相等；
//	            结果按 (事实时间, 实体键) 排序。
//	分片        都按事实时间分日分片，分片名都是 facts_YYYYMMDD。
//	水位        都按来源覆盖写，读回按来源排序。
//
// 唯一有意的差别：坏分片的处置。SQLite 后端遇到结构不对的分片直接报错
// （该分片要重建，不能靠重投糊过去）；文件后端逐行读，坏行只影响那一个
// 分片 —— 跳过该分片、计入报警、其余分片照常可读。判据相同：坏分片里的
// 数据不算数，调用方必须把这一期当成「不完整」。

import (
	"context"
	"fmt"
	"strings"
	"time"

	"device-utilization-review/internal/errcode"
)

// 后端名。
const (
	// BackendSQLite SQLite 后端（纯 Go 驱动，需引入驱动包）。
	BackendSQLite = "sqlite"
	// BackendFile 纯标准库文件后端（无依赖）。
	BackendFile = "file"
)

// Options 存储后端的通用参数。
type Options struct {
	// Dir 存储目录。
	Dir string
	// ShardDays 分片粒度（天）；<=0 表示按日分片。
	ShardDays int
	// BusyTimeout 写锁等待超时（SQLite 后端用）；<=0 用 5 秒。
	BusyTimeout time.Duration
	// MaxLineBytes 单行长度上限（文件后端用）；<=0 用 4MB。
	MaxLineBytes int
}

// Open 按后端名打开事实库。
//
// 后端名不认识时给结构化错误，不静默退回 sqlite —— 静默退回会让人以为
// 在用 SQLite，其实在用文件后端，排查方向全错。
func Open(backend string, opts Options) (Store, error) {
	switch strings.ToLower(strings.TrimSpace(backend)) {
	case "", BackendSQLite:
		return OpenSQLite(SQLiteOptions{
			Dir:         opts.Dir,
			ShardDays:   opts.ShardDays,
			BusyTimeout: opts.BusyTimeout,
		})
	case BackendFile:
		return OpenFile(FileOptions{
			Dir:          opts.Dir,
			ShardDays:    opts.ShardDays,
			MaxLineBytes: opts.MaxLineBytes,
		})
	default:
		return nil, storeError(errcode.CodeStoreUnavailable, "store", "",
			fmt.Sprintf("存储后端 %q 不认识（只认 %s / %s）", backend, BackendSQLite, BackendFile), nil)
	}
}

// Pathed 能报出自己落盘位置的后端。
//
// Store 接口里没有这个方法 —— 取数逻辑不需要知道库在哪，命令行要报给
// 用户看，所以做成可选接口，用类型断言取。
type Pathed interface {
	// Path 后端的落盘位置（文件后端是目录，SQLite 后端是库文件）。
	Path() string
}

// CorruptReporter 能报出损坏分片的后端。
//
// 文件后端逐行读：某个分片读不出来时跳过该分片、其余分片照常可读。
// 跳过了哪一片必须能报出来 —— 坏分片里的数据不算数，调用方要据此把
// 这一期当成「不完整」。
type CorruptReporter interface {
	// CorruptShards 列出读不出来的分片。
	CorruptShards(ctx context.Context) ([]Shard, error)
}

// BackendName 反查后端名（用于命令行回显配置与实际是否一致）。
func BackendName(s Store) string {
	switch s.(type) {
	case *SQLiteStore:
		return BackendSQLite
	case *FileStore:
		return BackendFile
	default:
		return "unknown"
	}
}
