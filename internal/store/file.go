package store

// 纯标准库文件后端：事实按日分片落成追加式 JSONL，旁挂一个索引文件。
//
// 为什么要有这一套：院内不少机器装不上依赖 —— 离线内网、没有 cgo、没有
// 驱动包。SQLite 后端要带 modernc.org/sqlite，file 后端只用标准库。
// 两套放在同一个 Store 接口后面，部署时按机器情况选，业务代码一行不改。
//
// 三条纪律：
//
//  1. 数据文件是唯一真源，索引文件只是派生加速器 —— 索引坏了就重建，
//     绝不因为索引坏了就说「这批数据没了」。索引与数据不一致时以数据为准。
//  2. 整批要么全落要么全不落：提交前写回滚日志（各分片写前大小），
//     提交中途失败按日志把分片截回写前大小；进程被杀则下次启动按日志回滚。
//  3. 幂等去重按 (实体键, 指标, 事实时间, 来源) 的 sha256 键 —— 与 SQLite
//     后端同一套键，两套后端的 WriteStats 必须能对上。
//
// 磁盘布局（<store.path>/ 下）：
//
//	facts_YYYYMMDD.jsonl   数据分片：追加式，一行一条事实
//	facts_YYYYMMDD.idx     索引：定长头 + 一行一条（实体键, 指标, 时间 → 偏移）
//	watermarks.json        水位表（来源 → 读到第几行 / 游标）
//	tmp/journal.json       提交回滚日志（提交成功后删除）
//
// 索引头是定长的 38 字节，这样更新头可以原地覆写，不必重排整个索引文件；
// 头里记着数据文件大小与行数 —— 两者对不上就说明索引过期，需要重建。

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"device-utilization-review/internal/errcode"
	"device-utilization-review/internal/ingest"
)

// fileStage 文件后端的阶段名（错误码里的接缝名）。
const fileStage = "store_file"

// 磁盘布局常量。
const (
	// fileDataSuffix 数据分片文件后缀。
	fileDataSuffix = ".jsonl"
	// fileIndexSuffix 索引文件后缀。
	fileIndexSuffix = ".idx"
	// fileWatermarksName 水位表文件名。
	fileWatermarksName = "watermarks.json"
	// fileTmpDir 临时文件目录（批次临时件与回滚日志）。
	fileTmpDir = "tmp"
	// fileJournalName 回滚日志文件名。
	fileJournalName = "journal.json"
)

// 索引头格式：#v1 d=<16 位数据大小> r=<12 位行数>\n。
const (
	indexHeaderPrefix = "#v1 d="
	indexHeaderSize   = 38
)

// defaultMaxLineBytes 单行长度上限（字节）。超过按坏行处理，不撑爆内存。
const defaultMaxLineBytes = 4 << 20

// 两类分片级故障：索引过期（可重建）与数据损坏（只能跳过并报警）。
var (
	// errShardNeedsRebuild 索引与数据对不上：重建索引后重读。
	errShardNeedsRebuild = errors.New("分片索引与数据不一致")
	// errShardCorrupt 分片数据本身坏了：跳过该分片并计数报警。
	errShardCorrupt = errors.New("分片数据损坏")
)

// FileOptions 文件后端的参数。
type FileOptions struct {
	// Dir 存储目录；分片文件落在 <Dir>/facts_YYYYMMDD.jsonl。目录不存在会被创建。
	Dir string
	// ShardDays 分片粒度（天）；<=0 表示按日分片。
	ShardDays int
	// MaxLineBytes 单行长度上限（字节）；<=0 用 4MB。
	MaxLineBytes int
}

// FileStore 纯标准库文件后端。
type FileStore struct {
	// dir 存储目录。
	dir string
	// shardDays 分片粒度（天）。
	shardDays int
	// maxLineBytes 单行长度上限（字节）。
	maxLineBytes int

	// mu 串行化写操作与索引缓存。
	mu sync.Mutex

	// keys 各分片已入库的事实幂等键，按分片缓存。
	keys map[string]map[string]bool
	// corrupt 损坏分片与原因（报警用）。
	corrupt map[string]string
	// corruptOrder 损坏分片的出现顺序。
	corruptOrder []string
	// rebuilt 索引被重建过的分片（自愈计数）。
	rebuilt map[string]bool
	// alarms 坏分片报警流水（发生顺序）。
	alarms []CorruptionAlarm

	// deleting 正在被清理的分片。
	//
	// 清理把删文件放到写锁外面做（慢操作不能堵住写入），这期间写同一片
	// 的请求必须等一下 —— 不等就会把刚写进去的数据删掉。写别的片的请求
	// 不受影响。
	deleting map[string]bool
	// cond deleting 状态变化时唤醒等待的写入。
	cond *sync.Cond
}

// 编译期断言：文件后端必须满足 Store 接口。
var _ Store = (*FileStore)(nil)

// fileFact 磁盘上的一条事实行。
//
// 时间存毫秒整数（与 SQLite 后端一致），量值存 JSON 浮点 —— Go 的 JSON
// 编码写出的是能原样读回的最短表示，float64 往返不丢精度。
type fileFact struct {
	EntityKey string            `json:"entity_key"`
	Metric    string            `json:"metric"`
	TS        int64             `json:"ts"`
	Value     float64           `json:"value"`
	Source    string            `json:"source"`
	RowSource string            `json:"row_source"`
	RowLine   int               `json:"row_line"`
	RowRaw    string            `json:"row_raw"`
	Dims      map[string]string `json:"dims,omitempty"`
	FactKey   string            `json:"fact_key"`
}

// fileIndexEntry 索引里的一条：实体键 + 指标 + 事实时间 → 数据文件里的偏移。
type fileIndexEntry struct {
	EntityKey string `json:"entity_key"`
	Metric    string `json:"metric"`
	TS        int64  `json:"ts"`
	Offset    int64  `json:"offset"`
	Length    int64  `json:"length"`
	FactKey   string `json:"fact_key"`
}

// fileShardPre 一个分片在写前的样子（回滚时按它截回去）。
type fileShardPre struct {
	Name       string `json:"name"`
	DataSize   int64  `json:"data_size"`
	IdxSize    int64  `json:"idx_size"`
	Header     string `json:"header"`
	DataExists bool   `json:"data_exists"`
	IdxExists  bool   `json:"idx_exists"`
}

// fileJournal 提交回滚日志。
type fileJournal struct {
	BatchID string         `json:"batch_id"`
	Shards  []fileShardPre `json:"shards"`
}

// fileWatermark 水位表里的一条。
type fileWatermark struct {
	Source  string `json:"source"`
	Kind    string `json:"kind"`
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Cursor  string `json:"cursor"`
	Horizon int64  `json:"horizon"`
	At      int64  `json:"at"`
}

// OpenFile 打开（或新建）纯标准库文件后端。
func OpenFile(opts FileOptions) (*FileStore, error) {
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		return nil, storeError(errcode.CodeStoreUnavailable, fileStage, "",
			"存储目录未配置：先在配置里给出 store.path", nil)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, storeError(errcode.CodeStoreUnavailable, fileStage, "",
			fmt.Sprintf("建不了存储目录 %s: %v", dir, err), err)
	}
	shardDays := opts.ShardDays
	if shardDays < 1 {
		shardDays = 1
	}
	maxLine := opts.MaxLineBytes
	if maxLine <= 0 {
		maxLine = defaultMaxLineBytes
	}
	if err := os.MkdirAll(filepath.Join(dir, fileTmpDir), 0o755); err != nil {
		return nil, storeError(errcode.CodeStoreUnavailable, fileStage, "",
			fmt.Sprintf("建不了临时目录 %s: %v", filepath.Join(dir, fileTmpDir), err), err)
	}

	s := &FileStore{
		dir:          dir,
		shardDays:    shardDays,
		maxLineBytes: maxLine,
		keys:         map[string]map[string]bool{},
		corrupt:      map[string]string{},
		rebuilt:      map[string]bool{},
		deleting:     map[string]bool{},
	}
	s.cond = sync.NewCond(&s.mu)
	// 崩溃恢复：上次提交写到一半进程就没了，回滚日志还在 → 截回写前大小。
	if err := s.recoverJournal(); err != nil {
		return nil, err
	}
	return s, nil
}

// Path 存储目录路径。
func (s *FileStore) Path() string { return s.dir }

// Close 关闭后端（文件后端没有需要显式关的东西）。
func (s *FileStore) Close() error { return nil }

// shardPaths 一个分片的数据文件与索引文件路径。
func (s *FileStore) shardPaths(name string) (dataPath, idxPath string) {
	return filepath.Join(s.dir, name+fileDataSuffix), filepath.Join(s.dir, name+fileIndexSuffix)
}

// Put 写入一批事实行。整批要么全落要么全不落。
func (s *FileStore) Put(ctx context.Context, rows []Fact) (WriteStats, error) {
	stats := WriteStats{}
	if len(rows) == 0 {
		return stats, nil
	}
	// 校验在落盘之前：字段不合法时一条都不写。
	for i, r := range rows {
		if err := ValidateFact(r); err != nil {
			return WriteStats{}, storeError(errcode.CodeStoreBatchRejected, fileStage, r.EntityKey,
				fmt.Sprintf("第 %d 条事实行不合法（%v），本批 %d 行一条都没落库", i+1, err, len(rows)), err)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// 按分片归组。
	byShard := map[string][]Fact{}
	for _, r := range rows {
		name := ShardName(ShardStart(r.TS, s.shardDays))
		byShard[name] = append(byShard[name], r)
	}
	names := make([]string, 0, len(byShard))
	for name := range byShard {
		names = append(names, name)
	}
	sort.Strings(names)

	// 幂等去重：同一条事实已在库里 → 跳过，不变成两倍数据。
	fresh := map[string][]Fact{}
	for _, name := range names {
		set, err := s.shardKeys(name)
		if err != nil {
			return WriteStats{}, err
		}
		for _, r := range byShard[name] {
			k := FactKey(r)
			if set[k] {
				stats.Duplicate++
				continue
			}
			set[k] = true
			fresh[name] = append(fresh[name], r)
		}
	}

	// 记下各分片写前的样子（回滚按它截回去）。
	pre := make([]fileShardPre, 0, len(names))
	for _, name := range names {
		st, err := s.shardPreState(name)
		if err != nil {
			return WriteStats{}, err
		}
		pre = append(pre, st)
	}
	// 回滚日志先落盘：进程被杀也能在下次启动时回滚。
	if err := s.writeJournal(pre); err != nil {
		return WriteStats{}, err
	}

	committed := false
	defer func() {
		if !committed {
			// 提交中途失败：把分片截回写前大小，本批一条都不留。
			_ = s.rollback(pre)
		}
	}()

	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return WriteStats{}, storeError(errcode.CodeStoreWriteFailed, fileStage, "",
				fmt.Sprintf("写事实行 %s 时被取消: %v", name, err), err)
		}
		if err := s.appendShard(name, fresh[name]); err != nil {
			return WriteStats{}, err
		}
		stats.Written += len(fresh[name])
	}
	committed = true
	_ = os.Remove(s.journalPath())
	stats.Shards = len(names)
	return stats, nil
}

// PutOne 写入单条事实行。
func (s *FileStore) PutOne(ctx context.Context, row Fact) (WriteStats, error) {
	return s.Put(ctx, []Fact{row})
}

// appendShard 把一批行追加进一个分片（数据 + 索引 + 索引头）。
//
// 调用方持有 s.mu。
func (s *FileStore) appendShard(name string, rows []Fact) error {
	if len(rows) == 0 {
		return nil
	}
	// 这一片正在被清理：等删完再写。不等就等于把刚写进去的数据删掉。
	// 等的只是同一片，写别的片不受影响。
	for s.deleting[name] {
		s.cond.Wait()
	}
	dataPath, idxPath := s.shardPaths(name)

	dataSize := int64(0)
	if st, err := os.Stat(dataPath); err == nil {
		dataSize = st.Size()
	} else if !os.IsNotExist(err) {
		return storeError(errcode.CodeStoreWriteFailed, fileStage, "",
			fmt.Sprintf("看不了分片 %s 的大小: %v", name, err), err)
	}

	var dataBuf bytes.Buffer
	entries := make([]fileIndexEntry, 0, len(rows))
	off := dataSize
	for _, r := range rows {
		b, err := json.Marshal(toFileFact(r))
		if err != nil {
			return storeError(errcode.CodeStoreBatchRejected, fileStage, r.EntityKey,
				fmt.Sprintf("事实行序列化失败: %v", err), err)
		}
		entries = append(entries, fileIndexEntry{
			EntityKey: r.EntityKey,
			Metric:    r.Metric,
			TS:        r.TS.UTC().UnixMilli(),
			Offset:    off,
			Length:    int64(len(b)),
			FactKey:   FactKey(r),
		})
		dataBuf.Write(b)
		dataBuf.WriteByte('\n')
		off += int64(len(b)) + 1
	}

	// 1) 追加数据行。
	if err := appendFile(dataPath, dataBuf.Bytes()); err != nil {
		return err
	}
	// 2) 追加索引行（索引文件不存在时先落一个空头）。
	idxSize, idxRows, err := s.ensureIndexHeader(idxPath)
	if err != nil {
		return err
	}
	var idxBuf bytes.Buffer
	for _, e := range entries {
		b, err := json.Marshal(e)
		if err != nil {
			return storeError(errcode.CodeStoreBatchRejected, fileStage, e.EntityKey,
				fmt.Sprintf("索引条目序列化失败: %v", err), err)
		}
		idxBuf.Write(b)
		idxBuf.WriteByte('\n')
	}
	if err := appendFile(idxPath, idxBuf.Bytes()); err != nil {
		return err
	}
	// 3) 原地更新索引头：数据大小 + 行数（头是定长的，覆写不影响后面的条目）。
	if err := writeAt(idxPath, encodeIndexHeader(off, idxRows+int64(len(entries))), 0); err != nil {
		return err
	}
	_ = idxSize
	return nil
}

// Query 按设备与时间窗取事实行。
//
// 某个分片读不出来时：跳过该分片、计入报警，其余分片的结果照常返回。
// 返回值里同时带上错误 —— 坏分片里的数据不算数，调用方必须把这一期的
// 数据当成「不完整」，不能据此出闲置结论。
func (s *FileStore) Query(ctx context.Context, q Query) ([]Fact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	shards, err := s.shardsLocked()
	if err != nil {
		return nil, err
	}
	var (
		out     []Fact
		corrupt []string
	)
	for _, sh := range shards {
		if !q.From.IsZero() && sh.End.Before(q.From) {
			continue
		}
		if !q.To.IsZero() && sh.Start.After(q.To) {
			continue
		}
		rows, err := s.queryShard(sh.Name, q)
		if err != nil {
			if errors.Is(err, errShardCorrupt) {
				corrupt = append(corrupt, sh.Name)
				continue
			}
			return nil, err
		}
		out = append(out, rows...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].TS.Equal(out[j].TS) {
			return out[i].TS.Before(out[j].TS)
		}
		return out[i].EntityKey < out[j].EntityKey
	})
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	if len(corrupt) > 0 {
		return out, storeError(errcode.CodeStoreShardCorrupt, fileStage, "",
			fmt.Sprintf("分片 %s 读不出来，已跳过并计数；其余分片的结果照常返回", strings.Join(corrupt, ", ")), nil)
	}
	return out, nil
}

// queryShard 查一个分片；索引过期时重建后重读一次。
func (s *FileStore) queryShard(name string, q Query) ([]Fact, error) {
	entries, err := s.ensureIndex(name)
	if err != nil {
		return nil, err
	}
	facts, err := s.readPicked(name, entries, q)
	if err == nil {
		return facts, nil
	}
	if !errors.Is(err, errShardNeedsRebuild) {
		return nil, err
	}
	// 索引条目与数据对不上：以数据为准，重建索引后重读一次。
	if rbErr := s.rebuildIndex(name); rbErr != nil {
		s.markCorrupt(name, rbErr.Error())
		return nil, errShardCorrupt
	}
	s.rebuilt[name] = true
	entries, err = s.ensureIndex(name)
	if err != nil {
		return nil, err
	}
	facts, err = s.readPicked(name, entries, q)
	if err != nil {
		s.markCorrupt(name, err.Error())
		return nil, errShardCorrupt
	}
	return facts, nil
}

// readPicked 按索引挑出命中的条目，按偏移回数据文件里读回事实行。
func (s *FileStore) readPicked(name string, entries []fileIndexEntry, q Query) ([]Fact, error) {
	dataPath, _ := s.shardPaths(name)
	f, err := os.Open(dataPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, storeError(errcode.CodeStoreQueryFailed, fileStage, "",
			fmt.Sprintf("打开分片 %s 失败: %v", name, err), err)
	}
	defer f.Close()

	out := make([]Fact, 0, len(entries))
	for _, e := range entries {
		if q.EntityKey != "" && e.EntityKey != q.EntityKey {
			continue
		}
		if q.Metric != "" && e.Metric != q.Metric {
			continue
		}
		if !q.From.IsZero() && e.TS < q.From.UTC().UnixMilli() {
			continue
		}
		if !q.To.IsZero() && e.TS > q.To.UTC().UnixMilli() {
			continue
		}
		buf := make([]byte, e.Length)
		if _, err := f.ReadAt(buf, e.Offset); err != nil {
			return nil, fmt.Errorf("%w: 分片 %s 偏移 %d 读不出来: %v", errShardNeedsRebuild, name, e.Offset, err)
		}
		var ff fileFact
		if err := json.Unmarshal(buf, &ff); err != nil {
			return nil, fmt.Errorf("%w: 分片 %s 偏移 %d 的行解析不出来: %v", errShardNeedsRebuild, name, e.Offset, err)
		}
		if ff.FactKey != e.FactKey || ff.EntityKey != e.EntityKey || ff.TS != e.TS {
			return nil, fmt.Errorf("%w: 分片 %s 偏移 %d 的行与索引对不上", errShardNeedsRebuild, name, e.Offset)
		}
		out = append(out, fromFileFact(ff))
	}
	return out, nil
}

// LatestUsage 取某台设备最近一条事实。
func (s *FileStore) LatestUsage(ctx context.Context, entityKey string) (Fact, bool, error) {
	if strings.TrimSpace(entityKey) == "" {
		return Fact{}, false, storeError(errcode.CodeStoreQueryFailed, fileStage, "",
			"查最近一次使用必须给实体键", nil)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	shards, err := s.shardsLocked()
	if err != nil {
		return Fact{}, false, err
	}
	var corrupt []string
	// 分片从新到旧扫：命中就停 —— 「最近一次使用」看的是最新那个分片。
	for i := len(shards) - 1; i >= 0; i-- {
		sh := shards[i]
		entries, err := s.ensureIndex(sh.Name)
		if err != nil {
			if errors.Is(err, errShardCorrupt) {
				corrupt = append(corrupt, sh.Name)
				continue
			}
			return Fact{}, false, err
		}
		var best *fileIndexEntry
		for j := range entries {
			e := entries[j]
			if e.EntityKey != entityKey {
				continue
			}
			if best == nil || e.TS > best.TS {
				cp := e
				best = &cp
			}
		}
		if best == nil {
			continue
		}
		rows, err := s.readPicked(sh.Name, []fileIndexEntry{*best}, Query{})
		if err != nil {
			s.markCorrupt(sh.Name, err.Error())
			corrupt = append(corrupt, sh.Name)
			continue
		}
		if len(rows) == 0 {
			continue
		}
		return rows[0], true, nil
	}
	if len(corrupt) > 0 {
		return Fact{}, false, storeError(errcode.CodeStoreShardCorrupt, fileStage, "",
			fmt.Sprintf("分片 %s 读不出来，已跳过并计数", strings.Join(corrupt, ", ")), nil)
	}
	return Fact{}, false, nil
}

// Shards 列出已有的日分片（按起点升序）。
func (s *FileStore) Shards(ctx context.Context) ([]Shard, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shardsLocked()
}

// shardsLocked 列出分片（调用方已持锁）。
func (s *FileStore) shardsLocked() ([]Shard, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, storeError(errcode.CodeStoreUnavailable, fileStage, "",
			fmt.Sprintf("读存储目录 %s 失败: %v", s.dir, err), err)
	}
	var out []Shard
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), shardPrefix) || !strings.HasSuffix(e.Name(), fileDataSuffix) {
			continue
		}
		name := strings.TrimSuffix(e.Name(), fileDataSuffix)
		start, ok := ParseShardName(name)
		if !ok {
			continue
		}
		rows, err := s.shardRowCount(name)
		if err != nil {
			return nil, err
		}
		out = append(out, Shard{Name: name, Start: start, End: ShardEnd(start, s.shardDays), Rows: rows})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// shardRowCount 数一个分片有多少行。
//
// 索引头新鲜就用头里的行数（O(1)）；对不上就数数据行（数据是唯一真源）。
func (s *FileStore) shardRowCount(name string) (int, error) {
	dataPath, idxPath := s.shardPaths(name)
	stat, err := os.Stat(dataPath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, storeError(errcode.CodeStoreQueryFailed, fileStage, "",
			fmt.Sprintf("看不了分片 %s 的大小: %v", name, err), err)
	}
	if b, err := os.ReadFile(idxPath); err == nil && len(b) >= indexHeaderSize {
		if dataSize, rows, ok := decodeIndexHeader(b); ok && dataSize == stat.Size() {
			return int(rows), nil
		}
	}
	n, err := countDataLines(dataPath, s.maxLineBytes)
	if err != nil {
		return 0, err
	}
	return n, nil
}

// Watermarks 读回各来源已消费到的位置（按来源排序）。
func (s *FileStore) Watermarks(ctx context.Context) ([]Watermark, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	table, err := s.readWatermarkTable()
	if err != nil {
		return nil, err
	}
	out := make([]Watermark, 0, len(table))
	for _, w := range table {
		out = append(out, fromFileWatermark(w))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Source < out[j].Source })
	return out, nil
}

// SaveWatermark 记录某来源已消费到的位置（同一来源覆盖写）。
func (s *FileStore) SaveWatermark(ctx context.Context, w Watermark) error {
	if err := ValidateWatermark(w); err != nil {
		return storeError(errcode.CodeStoreWatermarkInvalid, fileStage, w.Source,
			fmt.Sprintf("水位不合法: %v", err), err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	table, err := s.readWatermarkTable()
	if err != nil {
		return err
	}
	at := w.At
	if at.IsZero() {
		at = time.Now().UTC()
	}
	// 覆盖时点为零时按「未知」存 0 —— 零值时间取毫秒会变成一个很老的
	// 负数，读回来会被当成「这个来源早就跟上了」，比不知道更危险。
	horizon := int64(0)
	if !w.Horizon.IsZero() {
		horizon = w.Horizon.UTC().UnixMilli()
	}
	table[w.Source] = fileWatermark{
		Source: w.Source, Kind: w.Kind, Path: w.Path, Line: w.Line, Cursor: w.Cursor,
		Horizon: horizon,
		At:      at.UTC().UnixMilli(),
	}
	return s.writeWatermarkTable(table)
}

// readWatermarkTable 读水位表。
func (s *FileStore) readWatermarkTable() (map[string]fileWatermark, error) {
	table := map[string]fileWatermark{}
	b, err := os.ReadFile(filepath.Join(s.dir, fileWatermarksName))
	if err != nil {
		if os.IsNotExist(err) {
			return table, nil
		}
		return nil, storeError(errcode.CodeStoreQueryFailed, fileStage, "",
			fmt.Sprintf("读水位表失败: %v", err), err)
	}
	if err := json.Unmarshal(b, &table); err != nil {
		return nil, storeError(errcode.CodeStoreUnavailable, fileStage, "",
			fmt.Sprintf("水位表读不出来（文件损坏）: %v", err), err)
	}
	return table, nil
}

// writeWatermarkTable 写水位表（先写临时件再改名，避免写一半被读到）。
func (s *FileStore) writeWatermarkTable(table map[string]fileWatermark) error {
	b, err := json.Marshal(table)
	if err != nil {
		return storeError(errcode.CodeStoreWriteFailed, fileStage, "",
			fmt.Sprintf("水位表序列化失败: %v", err), err)
	}
	path := filepath.Join(s.dir, fileWatermarksName)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return storeError(errcode.CodeStoreWriteFailed, fileStage, "",
			fmt.Sprintf("写水位表失败: %v", err), err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return storeError(errcode.CodeStoreWriteFailed, fileStage, "",
			fmt.Sprintf("落水位表失败: %v", err), err)
	}
	return nil
}

// DropShards 删除起点早于 before 的日分片。
//
// 删文件是慢操作，不能拿着写锁不放 —— 常驻服务正在收数据的时候做清理，
// 不能让采集停下来等磁盘。这里的做法：
//
//	锁内 —— 只算清哪些片、摘掉内存里的索引缓存，并把这一片标成「正在删」。
//	锁外 —— 真正删文件（慢的那一段）。
//	写同一片的请求 —— 等一下删完再写（不写就白写了，反正要被删掉）。
//	写别片的请求 —— 完全不受影响。
func (s *FileStore) DropShards(ctx context.Context, before time.Time) ([]Shard, error) {
	s.mu.Lock()
	shards, err := s.shardsLocked()
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	var targets []Shard
	for _, sh := range shards {
		if !sh.Start.Before(before) {
			continue
		}
		targets = append(targets, sh)
	}
	// 锁内摘缓存并标记「正在删」。
	for _, sh := range targets {
		delete(s.keys, sh.Name)
		delete(s.corrupt, sh.Name)
		s.deleting[sh.Name] = true
	}
	s.mu.Unlock()

	dropped, err := s.removeShards(targets)

	// 收尾：清掉「正在删」标记并唤醒等着写这一片的请求。
	s.mu.Lock()
	for _, sh := range targets {
		delete(s.deleting, sh.Name)
	}
	s.cond.Broadcast()
	s.mu.Unlock()
	return dropped, err
}

// removeShards 真正把分片文件删掉（调用方不持锁）。
func (s *FileStore) removeShards(targets []Shard) ([]Shard, error) {
	var dropped []Shard
	for _, sh := range targets {
		dataPath, idxPath := s.shardPaths(sh.Name)
		if err := os.Remove(dataPath); err != nil && !os.IsNotExist(err) {
			return dropped, storeError(errcode.CodeStoreWriteFailed, fileStage, "",
				fmt.Sprintf("删分片 %s 失败: %v", sh.Name, err), err)
		}
		if err := os.Remove(idxPath); err != nil && !os.IsNotExist(err) {
			return dropped, storeError(errcode.CodeStoreWriteFailed, fileStage, "",
				fmt.Sprintf("删分片索引 %s 失败: %v", sh.Name, err), err)
		}
		dropped = append(dropped, sh)
	}
	return dropped, nil
}

// CorruptShards 列出读不出来（已跳过并计数）的分片与原因。
//
// 这是降级后端的报警出口：坏分片里的数据不算数，但坏在哪要能报出来。
func (s *FileStore) CorruptShards(ctx context.Context) ([]Shard, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Shard
	for _, name := range s.corruptOrder {
		reason, ok := s.corrupt[name]
		if !ok {
			continue
		}
		start, ok := ParseShardName(name)
		if !ok {
			continue
		}
		out = append(out, Shard{Name: name, Start: start, End: ShardEnd(start, s.shardDays), Rows: -1})
		_ = reason
	}
	return out, nil
}

// RebuiltShards 列出索引被重建过的分片（索引与数据不一致时自愈过）。
func (s *FileStore) RebuiltShards(ctx context.Context) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for name := range s.rebuilt {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// markCorrupt 记一个损坏分片（同一分片只记第一次）。
//
// 报警流水与清单是同一件事的两个视角：清单说「现在哪些片是坏的」，
// 流水说「一路上撞见过几次、因为什么」——后者用来分辨是数据本身坏了
// 还是我们的读取逻辑变了。
func (s *FileStore) markCorrupt(name, reason string) {
	if _, ok := s.corrupt[name]; ok {
		return
	}
	s.corrupt[name] = reason
	s.corruptOrder = append(s.corruptOrder, name)
	s.alarms = append(s.alarms, CorruptionAlarm{
		Shard:  name,
		Reason: reason,
		At:     time.Now().UTC(),
	})
}

// CorruptionAlarms 坏分片报警流水（发生顺序）。
func (s *FileStore) CorruptionAlarms() []CorruptionAlarm {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]CorruptionAlarm(nil), s.alarms...)
}

// shardPreState 记下一个分片写前的样子。
func (s *FileStore) shardPreState(name string) (fileShardPre, error) {
	dataPath, idxPath := s.shardPaths(name)
	st := fileShardPre{Name: name}
	if info, err := os.Stat(dataPath); err == nil {
		st.DataSize = info.Size()
		st.DataExists = true
	} else if !os.IsNotExist(err) {
		return st, storeError(errcode.CodeStoreWriteFailed, fileStage, "",
			fmt.Sprintf("看不了分片 %s 的大小: %v", name, err), err)
	}
	if b, err := os.ReadFile(idxPath); err == nil {
		st.IdxSize = int64(len(b))
		st.IdxExists = true
		if len(b) >= indexHeaderSize {
			st.Header = string(b[:indexHeaderSize])
		}
	} else if !os.IsNotExist(err) {
		return st, storeError(errcode.CodeStoreWriteFailed, fileStage, "",
			fmt.Sprintf("读不了分片索引 %s: %v", name, err), err)
	}
	return st, nil
}

// journalPath 回滚日志路径。
func (s *FileStore) journalPath() string {
	return filepath.Join(s.dir, fileTmpDir, fileJournalName)
}

// writeJournal 写回滚日志。
func (s *FileStore) writeJournal(pre []fileShardPre) error {
	b, err := json.Marshal(fileJournal{BatchID: fmt.Sprintf("batch-%d", time.Now().UnixNano()), Shards: pre})
	if err != nil {
		return storeError(errcode.CodeStoreWriteFailed, fileStage, "",
			fmt.Sprintf("回滚日志序列化失败: %v", err), err)
	}
	if err := os.WriteFile(s.journalPath(), b, 0o644); err != nil {
		return storeError(errcode.CodeStoreWriteFailed, fileStage, "",
			fmt.Sprintf("写回滚日志失败: %v", err), err)
	}
	return nil
}

// rollback 把各分片截回写前大小。
//
// 一个分片回滚失败不能挡住别的分片 —— 全都截回去才谈得上「整批一条都
// 没落库」。所以这里把错误攒起来，最后返回第一个。
func (s *FileStore) rollback(pre []fileShardPre) error {
	var firstErr error
	keep := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for _, st := range pre {
		dataPath, idxPath := s.shardPaths(st.Name)
		if st.DataExists {
			if err := os.Truncate(dataPath, st.DataSize); err != nil && !os.IsNotExist(err) {
				keep(storeError(errcode.CodeStoreWriteFailed, fileStage, "",
					fmt.Sprintf("回滚分片 %s 失败: %v", st.Name, err), err))
			}
		} else {
			_ = os.Remove(dataPath)
		}
		if st.IdxExists {
			if err := os.Truncate(idxPath, st.IdxSize); err != nil && !os.IsNotExist(err) {
				keep(storeError(errcode.CodeStoreWriteFailed, fileStage, "",
					fmt.Sprintf("回滚分片索引 %s 失败: %v", st.Name, err), err))
			}
			if st.Header != "" {
				if err := writeAt(idxPath, []byte(st.Header), 0); err != nil {
					keep(err)
				}
			}
		} else {
			_ = os.Remove(idxPath)
		}
		// 键缓存作废：回滚后库里没有这批键了，下次重扫索引。
		delete(s.keys, st.Name)
	}
	return firstErr
}

// recoverJournal 启动时按回滚日志恢复（上次进程死在提交中途）。
func (s *FileStore) recoverJournal() error {
	b, err := os.ReadFile(s.journalPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return storeError(errcode.CodeStoreUnavailable, fileStage, "",
			fmt.Sprintf("读回滚日志失败: %v", err), err)
	}
	var j fileJournal
	if err := json.Unmarshal(b, &j); err != nil {
		// 日志本身坏了：删掉它，别让它挡住启动；分片状态由索引自愈。
		_ = os.Remove(s.journalPath())
		return nil
	}
	if err := s.rollback(j.Shards); err != nil {
		return err
	}
	_ = os.Remove(s.journalPath())
	return nil
}

// shardKeys 取一个分片里已入库的事实幂等键（带缓存）。
func (s *FileStore) shardKeys(name string) (map[string]bool, error) {
	if set, ok := s.keys[name]; ok {
		return set, nil
	}
	entries, err := s.ensureIndex(name)
	if err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(entries))
	for _, e := range entries {
		set[e.FactKey] = true
	}
	s.keys[name] = set
	return set, nil
}

// ensureIndex 读一个分片的索引；索引过期或读不出来时先重建。
func (s *FileStore) ensureIndex(name string) ([]fileIndexEntry, error) {
	entries, err := s.readIndex(name)
	if err == nil {
		return entries, nil
	}
	if !errors.Is(err, errShardNeedsRebuild) {
		return nil, err
	}
	if rbErr := s.rebuildIndex(name); rbErr != nil {
		if errors.Is(rbErr, errShardCorrupt) {
			s.markCorrupt(name, rbErr.Error())
			return nil, errShardCorrupt
		}
		return nil, rbErr
	}
	s.rebuilt[name] = true
	return s.readIndex(name)
}

// readIndex 读一个分片的索引条目。
func (s *FileStore) readIndex(name string) ([]fileIndexEntry, error) {
	dataPath, idxPath := s.shardPaths(name)
	b, err := os.ReadFile(idxPath)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, storeError(errcode.CodeStoreQueryFailed, fileStage, "",
				fmt.Sprintf("读分片索引 %s 失败: %v", name, err), err)
		}
		// 没有索引文件：数据文件也不在 → 这个分片还没有数据（不是索引坏了）。
		if _, statErr := os.Stat(dataPath); os.IsNotExist(statErr) {
			return nil, nil
		}
		// 数据还在、索引没了 → 索引丢了，要重建。
		return nil, fmt.Errorf("%w: 分片 %s 没有索引文件", errShardNeedsRebuild, name)
	}
	if len(b) < indexHeaderSize {
		return nil, fmt.Errorf("%w: 分片 %s 的索引头不完整", errShardNeedsRebuild, name)
	}
	dataSize, rows, ok := decodeIndexHeader(b)
	if !ok {
		return nil, fmt.Errorf("%w: 分片 %s 的索引头读不出来", errShardNeedsRebuild, name)
	}
	stat, err := os.Stat(dataPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, storeError(errcode.CodeStoreQueryFailed, fileStage, "",
			fmt.Sprintf("看不了分片 %s 的大小: %v", name, err), err)
	}
	if stat.Size() != dataSize {
		return nil, fmt.Errorf("%w: 分片 %s 的索引记着 %d 字节，数据文件是 %d 字节", errShardNeedsRebuild, name, dataSize, stat.Size())
	}
	var entries []fileIndexEntry
	for _, line := range bytes.Split(b[indexHeaderSize:], []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var e fileIndexEntry
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, fmt.Errorf("%w: 分片 %s 的索引条目解析不出来: %v", errShardNeedsRebuild, name, err)
		}
		entries = append(entries, e)
	}
	// 头里记的行数与实际条目数对不上 → 索引少了几条（或多了），要重建。
	// 不重建就会少给数据 —— 那比报错更难发现。
	if int64(len(entries)) != rows {
		return nil, fmt.Errorf("%w: 分片 %s 的索引记着 %d 条，实际只有 %d 条", errShardNeedsRebuild, name, rows, len(entries))
	}
	return entries, nil
}

// rebuildIndex 按数据文件重建索引（数据是唯一真源）。
func (s *FileStore) rebuildIndex(name string) error {
	dataPath, idxPath := s.shardPaths(name)
	f, err := os.Open(dataPath)
	if err != nil {
		if os.IsNotExist(err) {
			// 没有数据文件 → 索引也不该有。
			_ = os.Remove(idxPath)
			delete(s.keys, name)
			return nil
		}
		return fmt.Errorf("%w: 分片 %s 打不开: %v", errShardCorrupt, name, err)
	}
	defer f.Close()

	var entries []fileIndexEntry
	pos := int64(0)
	lineNo := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), s.maxLineBytes)
	for sc.Scan() {
		line := sc.Bytes()
		start := pos
		pos += int64(len(line)) + 1
		lineNo++
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var ff fileFact
		if err := json.Unmarshal(line, &ff); err != nil {
			return fmt.Errorf("%w: 分片 %s 第 %d 行解析不出来: %v", errShardCorrupt, name, lineNo, err)
		}
		entries = append(entries, fileIndexEntry{
			EntityKey: ff.EntityKey,
			Metric:    ff.Metric,
			TS:        ff.TS,
			Offset:    start,
			Length:    int64(len(line)),
			FactKey:   ff.FactKey,
		})
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("%w: 分片 %s 读不出来（行太长或磁盘读错）: %v", errShardCorrupt, name, err)
	}
	stat, err := f.Stat()
	if err != nil {
		return fmt.Errorf("%w: 分片 %s 取不到大小: %v", errShardCorrupt, name, err)
	}

	var buf bytes.Buffer
	buf.Write(encodeIndexHeader(stat.Size(), int64(len(entries))))
	for _, e := range entries {
		b, err := json.Marshal(e)
		if err != nil {
			return fmt.Errorf("%w: 分片 %s 索引条目序列化失败: %v", errShardCorrupt, name, err)
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	tmp := idxPath + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return fmt.Errorf("%w: 分片 %s 索引临时件写不出来: %v", errShardCorrupt, name, err)
	}
	if err := os.Rename(tmp, idxPath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("%w: 分片 %s 索引替换失败: %v", errShardCorrupt, name, err)
	}
	delete(s.keys, name)
	return nil
}

// ensureIndexHeader 保证索引文件有头；返回当前索引文件大小与行数。
func (s *FileStore) ensureIndexHeader(idxPath string) (int64, int64, error) {
	b, err := os.ReadFile(idxPath)
	if err != nil {
		if !os.IsNotExist(err) {
			return 0, 0, storeError(errcode.CodeStoreWriteFailed, fileStage, "",
				fmt.Sprintf("读分片索引失败: %v", err), err)
		}
		if err := os.WriteFile(idxPath, encodeIndexHeader(0, 0), 0o644); err != nil {
			return 0, 0, storeError(errcode.CodeStoreWriteFailed, fileStage, "",
				fmt.Sprintf("建分片索引失败: %v", err), err)
		}
		return int64(indexHeaderSize), 0, nil
	}
	if len(b) < indexHeaderSize {
		return 0, 0, storeError(errcode.CodeStoreShardCorrupt, fileStage, "",
			fmt.Sprintf("分片索引 %s 的头不完整，这个分片要重建", idxPath), nil)
	}
	_, rows, ok := decodeIndexHeader(b)
	if !ok {
		return 0, 0, storeError(errcode.CodeStoreShardCorrupt, fileStage, "",
			fmt.Sprintf("分片索引 %s 的头读不出来，这个分片要重建", idxPath), nil)
	}
	return int64(len(b)), rows, nil
}

// toFileFact 事实行 → 磁盘表示。
func toFileFact(f Fact) fileFact {
	ff := fileFact{
		EntityKey: f.EntityKey,
		Metric:    f.Metric,
		TS:        f.TS.UTC().UnixMilli(),
		Value:     f.Value,
		Source:    f.Source,
		RowSource: f.RowRef.Source,
		RowLine:   f.RowRef.Line,
		RowRaw:    f.RowRef.RawLine,
		FactKey:   FactKey(f),
	}
	// 空维度不落盘 —— 与 SQLite 后端同一口径（读回来都是 nil）。
	if len(f.Dims) > 0 {
		ff.Dims = f.Dims
	}
	return ff
}

// fromFileFact 磁盘表示 → 事实行。
func fromFileFact(ff fileFact) Fact {
	return Fact{
		EntityKey: ff.EntityKey,
		Metric:    ff.Metric,
		TS:        time.UnixMilli(ff.TS).UTC(),
		Value:     ff.Value,
		Source:    ff.Source,
		RowRef:    ingest.RowRef{Source: ff.RowSource, Line: ff.RowLine, RawLine: ff.RowRaw},
		Dims:      ff.Dims,
	}
}

// fromFileWatermark 磁盘表示 → 水位。
func fromFileWatermark(w fileWatermark) Watermark {
	out := Watermark{
		Source: w.Source,
		Kind:   w.Kind,
		Path:   w.Path,
		Line:   w.Line,
		Cursor: w.Cursor,
		At:     time.UnixMilli(w.At).UTC(),
	}
	if w.Horizon != 0 {
		out.Horizon = time.UnixMilli(w.Horizon).UTC()
	}
	return out
}

// encodeIndexHeader 编码索引头（定长 38 字节）。
func encodeIndexHeader(dataSize, rows int64) []byte {
	return []byte(fmt.Sprintf("%s%016d r=%012d\n", indexHeaderPrefix, dataSize, rows))
}

// decodeIndexHeader 解码索引头。
func decodeIndexHeader(b []byte) (dataSize, rows int64, ok bool) {
	if len(b) < indexHeaderSize {
		return 0, 0, false
	}
	s := b[:indexHeaderSize]
	if !bytes.HasPrefix(s, []byte(indexHeaderPrefix)) {
		return 0, 0, false
	}
	rest := s[len(indexHeaderPrefix):]
	if len(rest) != 16+3+12+1 {
		return 0, 0, false
	}
	ds, err := strconv.ParseInt(string(rest[:16]), 10, 64)
	if err != nil {
		return 0, 0, false
	}
	if string(rest[16:19]) != " r=" {
		return 0, 0, false
	}
	rw, err := strconv.ParseInt(string(rest[19:31]), 10, 64)
	if err != nil {
		return 0, 0, false
	}
	return ds, rw, true
}

// appendFile 追加内容并落盘（同步写，进程被杀也不留半截文件）。
func appendFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return storeError(errcode.CodeStoreWriteFailed, fileStage, "",
			fmt.Sprintf("打开 %s 追加失败: %v", path, err), err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return storeError(errcode.CodeStoreWriteFailed, fileStage, "",
			fmt.Sprintf("写 %s 失败: %v", path, err), err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return storeError(errcode.CodeStoreWriteFailed, fileStage, "",
			fmt.Sprintf("同步 %s 失败: %v", path, err), err)
	}
	if err := f.Close(); err != nil {
		return storeError(errcode.CodeStoreWriteFailed, fileStage, "",
			fmt.Sprintf("关闭 %s 失败: %v", path, err), err)
	}
	return nil
}

// writeAt 在指定偏移覆写（索引头原地更新）。
func writeAt(path string, data []byte, offset int64) error {
	f, err := os.OpenFile(path, os.O_WRONLY, 0o644)
	if err != nil {
		return storeError(errcode.CodeStoreWriteFailed, fileStage, "",
			fmt.Sprintf("打开 %s 覆写失败: %v", path, err), err)
	}
	if _, err := f.WriteAt(data, offset); err != nil {
		f.Close()
		return storeError(errcode.CodeStoreWriteFailed, fileStage, "",
			fmt.Sprintf("覆写 %s 失败: %v", path, err), err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return storeError(errcode.CodeStoreWriteFailed, fileStage, "",
			fmt.Sprintf("同步 %s 失败: %v", path, err), err)
	}
	if err := f.Close(); err != nil {
		return storeError(errcode.CodeStoreWriteFailed, fileStage, "",
			fmt.Sprintf("关闭 %s 失败: %v", path, err), err)
	}
	return nil
}

// countDataLines 数一个数据文件有多少行（数据是唯一真源时的兜底计数）。
func countDataLines(path string, maxLine int) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, storeError(errcode.CodeStoreQueryFailed, fileStage, "",
			fmt.Sprintf("打开 %s 失败: %v", path, err), err)
	}
	defer f.Close()
	n := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), maxLine)
	for sc.Scan() {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		n++
	}
	if err := sc.Err(); err != nil {
		return 0, storeError(errcode.CodeStoreQueryFailed, fileStage, "",
			fmt.Sprintf("读 %s 失败: %v", path, err), err)
	}
	return n, nil
}
