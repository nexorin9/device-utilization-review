package store

// SQLite 后端：事实按日分片落进一个本地库文件，分片表名带日期，
// 每片一个 (entity_key, ts) 索引。
//
// 为什么用 SQLite 而不是自研文件格式：
//  1. 院内部署最怕装不上依赖 —— modernc.org/sqlite 是纯 Go 实现，
//     不需要 cgo，内网机器不用装编译工具链；
//  2. 事务边界现成：一批事实要么全落要么全不落，这一条是硬要求
//     （半批数据会让「这期数据全不全」看不出来）；
//  3. 按设备 + 时间窗取数走索引，不是全表扫。
//
// 单文件库 + 按日分片表：清理某个时间段就是把那张表删掉，不用在文件
// 层面做分片裁剪；分片名带日期，保留期清理与导出定位都靠它。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"device-utilization-review/internal/errcode"
)

// 驱动不在本包里引入（见 internal/store/sqlitedriver）：事实库包的 file
// 后端只用标准库，内网装不上驱动时这个包照样能编译。引入驱动包的是完整
// 二进制与本包测试；驱动没注册时 OpenSQLite 给结构化错误，不静默失败。

// storeStage 存储层阶段名（错误码里的接缝名）。
const storeStage = "store_sqlite"

// sqliteDBFileName 库文件名。落在配置声明的存储目录里。
const sqliteDBFileName = "facts.db"

// shardColumns 分片表必须有的列。
//
// 少一列就是坏分片：往里写会写错地方，往外读会读出错值。碰到这种
// 分片宁可报 STORE_SHARD_CORRUPT，也不能装作没这列。
var shardColumns = []string{
	"entity_key", "metric", "ts", "value", "source",
	"row_source", "row_line", "row_raw", "dims", "fact_key",
}

// SQLiteOptions SQLite 后端的参数。
type SQLiteOptions struct {
	// Dir 存储目录；库文件落在 <Dir>/facts.db。目录不存在会被创建。
	Dir string
	// ShardDays 分片粒度（天）；<=0 表示按日分片。
	ShardDays int
	// BusyTimeout 写锁等待超时；<=0 用 5 秒。
	BusyTimeout time.Duration
}

// SQLiteStore SQLite 后端。
type SQLiteStore struct {
	// db 底层连接池。
	db *sql.DB
	// dir 存储目录。
	dir string
	// path 库文件路径。
	path string
	// shardDays 分片粒度（天）。
	shardDays int

	// mu 串行化报警流水的追加。
	mu sync.Mutex
	// alarms 坏分片报警流水（发生顺序）。
	alarms []CorruptionAlarm
	// corrupt 损坏分片与原因（报警用）。
	corrupt map[string]string
	// corruptOrder 损坏分片的出现顺序。
	corruptOrder []string
}

// 坏分片的哨兵错误 errShardCorrupt 与文件后端共用一个（见 file.go）：
// 它是「这一片不算数、其余照常」的内部信号，与对外的结构化错误码分开。
// Query 收到它时跳过这一片、计入报警，并继续扫其余分片，最后把
// STORE_SHARD_CORRUPT 一并带回去 —— 调用方必须把这一期当成「不完整」。

// 编译期断言：SQLite 后端必须满足 Store 接口。
var _ Store = (*SQLiteStore)(nil)

// OpenSQLite 打开（或新建）SQLite 后端。
func OpenSQLite(opts SQLiteOptions) (*SQLiteStore, error) {
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		return nil, storeError(errcode.CodeStoreUnavailable, storeStage, "",
			"存储目录未配置：先在配置里给出 store.path", nil)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, storeError(errcode.CodeStoreUnavailable, storeStage, "",
			fmt.Sprintf("建不了存储目录 %s: %v", dir, err), err)
	}
	shardDays := opts.ShardDays
	if shardDays < 1 {
		shardDays = 1
	}
	busy := opts.BusyTimeout
	if busy <= 0 {
		busy = 5 * time.Second
	}

	path := filepath.Join(dir, sqliteDBFileName)
	// 库路径转绝对路径再拼 DSN：相对路径拼出来的 file URI 会被驱动当成
	// 一个不带主机名的 URI，行为与预期不一致（实测报 out of memory）。
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, storeError(errcode.CodeStoreUnavailable, storeStage, "",
			fmt.Sprintf("算不出事实库的绝对路径 %s: %v", path, err), err)
	}
	// DSN 用 file URI 拼，路径里有空格或中文也不会被当成查询串。
	// busy_timeout 让并发写等锁而不是直接报「database is locked」；
	// _txlock=immediate 让写事务一开始就拿写锁，避免升级锁时死等。
	u := url.URL{Scheme: "file", Path: absPath}
	q := url.Values{}
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busy.Milliseconds()))
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_txlock", "immediate")
	dsn := u.String() + "?" + q.Encode()

	// 驱动没注册就明说 —— 内网装不上驱动时这台机器该用 file 后端，
	// 而不是对着一个「unknown driver」的报错发呆。
	if !driverRegistered("sqlite") {
		return nil, storeError(errcode.CodeStoreUnavailable, storeStage, "",
			"这个构建没有带 SQLite 驱动：构建时引入 internal/store/sqlitedriver，或把 store.backend 改成 file", nil)
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, storeError(errcode.CodeStoreUnavailable, storeStage, "",
			fmt.Sprintf("打开事实库 %s 失败: %v", path, err), err)
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, classify(storeStage, "打开事实库 "+absPath, err)
	}

	s := &SQLiteStore{
		db:        db,
		dir:       dir,
		path:      path,
		shardDays: shardDays,
		corrupt:   map[string]string{},
	}
	if err := s.initSchema(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// initSchema 建水位表。
//
// 事实表按需建：没有数据的那一天不必在库里占一张表。
func (s *SQLiteStore) initSchema() error {
	const ddl = `CREATE TABLE IF NOT EXISTS watermarks (
		source     TEXT PRIMARY KEY,
		kind       TEXT NOT NULL,
		path       TEXT NOT NULL DEFAULT '',
		line       INTEGER NOT NULL DEFAULT 0,
		cursor     TEXT NOT NULL DEFAULT '',
		horizon    INTEGER NOT NULL DEFAULT 0,
		updated_at INTEGER NOT NULL
	)`
	if _, err := s.db.Exec(ddl); err != nil {
		return classify(storeStage, "建水位表", err)
	}
	// 旧库升级：horizon 列是后加的，老库里没有 —— 补上。
	// 不补的话查询会报「no such column」，把旧库直接变成打不开的库。
	if err := s.ensureWatermarkColumns(); err != nil {
		return err
	}
	return nil
}

// ensureWatermarkColumns 补齐水位表缺列（老库升级用）。
func (s *SQLiteStore) ensureWatermarkColumns() error {
	rows, err := s.db.Query(`PRAGMA table_info(watermarks)`)
	if err != nil {
		return classify(storeStage, "看水位表结构", err)
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var (
			cid        int
			name, typ  string
			notNull    int
			defaultVal any
			primaryKey int
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultVal, &primaryKey); err != nil {
			return classify(storeStage, "看水位表结构", err)
		}
		cols[name] = true
	}
	if err := rows.Err(); err != nil {
		return classify(storeStage, "看水位表结构", err)
	}
	if !cols["horizon"] {
		if _, err := s.db.Exec(`ALTER TABLE watermarks ADD COLUMN horizon INTEGER NOT NULL DEFAULT 0`); err != nil {
			return classify(storeStage, "给水位表补 horizon 列", err)
		}
	}
	return nil
}

// Path 库文件路径。
func (s *SQLiteStore) Path() string { return s.path }

// Close 关闭后端。
func (s *SQLiteStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Put 写入一批事实行。整批要么全落要么全不落。
func (s *SQLiteStore) Put(ctx context.Context, rows []Fact) (WriteStats, error) {
	stats := WriteStats{}
	if len(rows) == 0 {
		return stats, nil
	}

	// 校验在事务之外：字段不合法时一条都不写，也不占写锁。
	for i, r := range rows {
		if err := ValidateFact(r); err != nil {
			return stats, storeError(errcode.CodeStoreBatchRejected, storeStage, r.EntityKey,
				fmt.Sprintf("第 %d 条事实行不合法（%v），本批 %d 行一条都没落库", i+1, err, len(rows)), err)
		}
	}

	// 按分片归组，同一事实行只写一次。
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

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WriteStats{}, classify(storeStage, "开写事务", err)
	}
	// 回滚要在提交失败时也走一遍：半批数据比没有数据更糟。
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	for _, name := range names {
		if err := s.ensureShard(ctx, tx, name); err != nil {
			// 事务未提交，本批一条都没落库：统计不能报「已写 N 行」。
			return WriteStats{}, err
		}
		for _, r := range byShard[name] {
			n, err := s.insertFact(ctx, tx, name, r)
			if err != nil {
				return WriteStats{}, err
			}
			if n == 0 {
				stats.Duplicate++
				continue
			}
			stats.Written++
		}
	}

	if err := tx.Commit(); err != nil {
		return WriteStats{}, classify(storeStage, "提交事务", err)
	}
	committed = true
	stats.Shards = len(names)
	return stats, nil
}

// PutOne 写入单条事实行。
func (s *SQLiteStore) PutOne(ctx context.Context, row Fact) (WriteStats, error) {
	return s.Put(ctx, []Fact{row})
}

// insertFact 往分片表写一行。冲突（同一事实已在库里）时写 0 行。
func (s *SQLiteStore) insertFact(ctx context.Context, tx *sql.Tx, shard string, f Fact) (int, error) {
	dims := ""
	if len(f.Dims) > 0 {
		b, err := json.Marshal(f.Dims)
		if err != nil {
			return 0, storeError(errcode.CodeStoreBatchRejected, storeStage, f.EntityKey,
				fmt.Sprintf("设备维度序列化失败: %v", err), err)
		}
		dims = string(b)
	}
	const q = `INSERT INTO %s
		(entity_key, metric, ts, value, source, row_source, row_line, row_raw, dims, fact_key)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(fact_key) DO NOTHING`
	res, err := tx.ExecContext(ctx, fmt.Sprintf(q, shard),
		f.EntityKey, f.Metric, f.TS.UTC().UnixMilli(), f.Value, f.Source,
		f.RowRef.Source, f.RowRef.Line, f.RowRef.RawLine, dims, FactKey(f))
	if err != nil {
		return 0, classify(storeStage, "写事实行 "+shard, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, classify(storeStage, "写事实行 "+shard, err)
	}
	return int(n), nil
}

// ensureShard 保证分片表存在且结构正确。
//
// 表不存在就建；表存在但缺列就是坏分片 —— 报 STORE_SHARD_CORRUPT，
// 不往里面写（写进去的值会串列，比报错难查得多）。
func (s *SQLiteStore) ensureShard(ctx context.Context, tx *sql.Tx, name string) error {
	cols, err := tableColumns(ctx, tx, name)
	if err != nil {
		return err
	}
	if len(cols) == 0 {
		ddl := fmt.Sprintf(`CREATE TABLE %s (
			entity_key TEXT NOT NULL,
			metric     TEXT NOT NULL,
			ts         INTEGER NOT NULL,
			value      REAL NOT NULL,
			source     TEXT NOT NULL,
			row_source TEXT NOT NULL,
			row_line   INTEGER NOT NULL,
			row_raw    TEXT NOT NULL,
			dims       TEXT NOT NULL DEFAULT '',
			fact_key   TEXT NOT NULL,
			PRIMARY KEY (fact_key)
		)`, name)
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return classify(storeStage, "建分片 "+name, err)
		}
		idx := fmt.Sprintf("CREATE INDEX IF NOT EXISTS idx_%s_entity_ts ON %s(entity_key, ts)", name, name)
		if _, err := tx.ExecContext(ctx, idx); err != nil {
			return classify(storeStage, "建分片索引 "+name, err)
		}
		return nil
	}
	if missing := missingColumns(cols); len(missing) > 0 {
		reason := fmt.Sprintf("分片 %s 结构不对，缺列 %s；这个分片要重建", name, strings.Join(missing, ", "))
		s.markCorrupt(name, reason)
		return storeError(errcode.CodeStoreShardCorrupt, storeStage, "", reason, nil)
	}
	return nil
}

// markCorrupt 记一个损坏分片与一条报警。
//
// 同一分片只记第一次 —— 同一个坏分片被读到十次也只算一次问题，
// 否则报警计数会被重复查询刷上去，看不出到底坏了几片。
func (s *SQLiteStore) markCorrupt(name, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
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
func (s *SQLiteStore) CorruptionAlarms() []CorruptionAlarm {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]CorruptionAlarm(nil), s.alarms...)
}

// CorruptShards 列出读不出来（已跳过并计数）的分片与原因。
//
// 与文件后端同一口径：坏分片里的数据不算数，其余分片照常可读，但这一期
// 不完整 —— 调用方要据此把结论标成「数据不全」，不能默默少算几台设备。
func (s *SQLiteStore) CorruptShards(ctx context.Context) ([]Shard, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Shard
	for _, name := range s.corruptOrder {
		if _, ok := s.corrupt[name]; !ok {
			continue
		}
		start, ok := ParseShardName(name)
		if !ok {
			continue
		}
		out = append(out, Shard{
			Name:  name,
			Start: start,
			End:   ShardEnd(start, s.shardDays),
			Rows:  -1,
		})
	}
	return out, nil
}

// dbTableColumns 读一个表的列名（不在事务里读，供查询路径用）。
//
// 表不存在返回空切片 —— 空表示「这张表还没有」，不是错。
func (s *SQLiteStore) dbTableColumns(ctx context.Context, name string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, name)
	if err != nil {
		return nil, classify(storeStage, "读分片结构 "+name, err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, classify(storeStage, "读分片结构 "+name, err)
		}
		cols = append(cols, c)
	}
	if err := rows.Err(); err != nil {
		return nil, classify(storeStage, "读分片结构 "+name, err)
	}
	return cols, nil
}

// tableColumns 读一个表的列名。表不存在返回空切片。
func tableColumns(ctx context.Context, tx *sql.Tx, name string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, name)
	if err != nil {
		return nil, classify(storeStage, "读分片结构 "+name, err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, classify(storeStage, "读分片结构 "+name, err)
		}
		cols = append(cols, c)
	}
	if err := rows.Err(); err != nil {
		return nil, classify(storeStage, "读分片结构 "+name, err)
	}
	return cols, nil
}

// missingColumns 分片表缺了哪些必需的列。
func missingColumns(cols []string) []string {
	have := map[string]bool{}
	for _, c := range cols {
		have[c] = true
	}
	var missing []string
	for _, want := range shardColumns {
		if !have[want] {
			missing = append(missing, want)
		}
	}
	return missing
}

// Query 按设备与时间窗取事实行。
//
// 某个分片结构坏了时：跳过该分片、计入报警，其余分片的结果照常返回，
// 同时把错误带回去 —— 坏分片里的数据不算数，调用方必须把这一期当成
// 「不完整」，不能据此出闲置结论。（与文件后端同一口径。）
func (s *SQLiteStore) Query(ctx context.Context, q Query) ([]Fact, error) {
	shards, err := s.Shards(ctx)
	if err != nil {
		return nil, err
	}
	from, to := q.From, q.To
	var (
		out     []Fact
		corrupt []string
	)
	for _, sh := range shards {
		// 分片与窗口有交集才查：不在窗口里的分片一条都不该读。
		if !from.IsZero() && sh.End.Before(from) {
			continue
		}
		if !to.IsZero() && sh.Start.After(to) {
			continue
		}
		rows, err := s.queryShard(ctx, sh.Name, q)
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
		return out, storeError(errcode.CodeStoreShardCorrupt, storeStage, "",
			fmt.Sprintf("分片 %s 读不出来，已跳过并计数；其余分片的结果照常返回", strings.Join(corrupt, ", ")), nil)
	}
	return out, nil
}

// queryShard 查一个分片。
//
// 分片表结构不对（缺列）时报坏分片：不是整批失败，而是这一片不算数。
// 缺列的分片查出来也是错的值 —— 宁可少这一片，也不能把错值当成事实。
func (s *SQLiteStore) queryShard(ctx context.Context, shard string, q Query) ([]Fact, error) {
	cols, err := s.dbTableColumns(ctx, shard)
	if err != nil {
		return nil, err
	}
	if len(cols) > 0 {
		if missing := missingColumns(cols); len(missing) > 0 {
			reason := fmt.Sprintf("分片 %s 结构不对，缺列 %s；这个分片要重建", shard, strings.Join(missing, ", "))
			s.markCorrupt(shard, reason)
			return nil, errShardCorrupt
		}
	}
	var (
		conds []string
		args  []any
	)
	if !q.From.IsZero() {
		conds = append(conds, "ts >= ?")
		args = append(args, q.From.UTC().UnixMilli())
	}
	if !q.To.IsZero() {
		conds = append(conds, "ts <= ?")
		args = append(args, q.To.UTC().UnixMilli())
	}
	if q.EntityKey != "" {
		conds = append(conds, "entity_key = ?")
		args = append(args, q.EntityKey)
	}
	if q.Metric != "" {
		conds = append(conds, "metric = ?")
		args = append(args, q.Metric)
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	stmt := fmt.Sprintf(`SELECT entity_key, metric, ts, value, source,
		row_source, row_line, row_raw, dims FROM %s%s ORDER BY ts`, shard, where)
	rows, err := s.db.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, classify(storeStage, "查分片 "+shard, err)
	}
	defer rows.Close()
	var out []Fact
	for rows.Next() {
		f, err := scanFact(rows)
		if err != nil {
			return nil, classify(storeStage, "查分片 "+shard, err)
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, classify(storeStage, "查分片 "+shard, err)
	}
	return out, nil
}

// scanFact 从一行结果里读出一条事实行。
func scanFact(rows *sql.Rows) (Fact, error) {
	var (
		f       Fact
		tsMilli int64
		dims    string
	)
	if err := rows.Scan(&f.EntityKey, &f.Metric, &tsMilli, &f.Value, &f.Source,
		&f.RowRef.Source, &f.RowRef.Line, &f.RowRef.RawLine, &dims); err != nil {
		return f, err
	}
	f.TS = time.UnixMilli(tsMilli).UTC()
	if dims != "" {
		var m map[string]string
		if err := json.Unmarshal([]byte(dims), &m); err == nil {
			f.Dims = m
		}
	}
	return f, nil
}

// LatestUsage 取某台设备最近一条事实。
//
// 分片从新到旧扫：命中就停 —— 「最近一次使用」看的是最新那个分片。
func (s *SQLiteStore) LatestUsage(ctx context.Context, entityKey string) (Fact, bool, error) {
	if strings.TrimSpace(entityKey) == "" {
		return Fact{}, false, storeError(errcode.CodeStoreQueryFailed, storeStage, "",
			"查最近一次使用必须给实体键", nil)
	}
	shards, err := s.Shards(ctx)
	if err != nil {
		return Fact{}, false, err
	}
	for i := len(shards) - 1; i >= 0; i-- {
		sh := shards[i]
		rows, err := s.db.QueryContext(ctx, fmt.Sprintf(
			`SELECT entity_key, metric, ts, value, source, row_source, row_line, row_raw, dims
			 FROM %s WHERE entity_key = ? ORDER BY ts DESC LIMIT 1`, sh.Name), entityKey)
		if err != nil {
			return Fact{}, false, classify(storeStage, "查最近一次使用 "+sh.Name, err)
		}
		if !rows.Next() {
			rows.Close()
			continue
		}
		f, err := scanFact(rows)
		rows.Close()
		if err != nil {
			return Fact{}, false, classify(storeStage, "查最近一次使用 "+sh.Name, err)
		}
		return f, true, nil
	}
	return Fact{}, false, nil
}

// Shards 列出已有的日分片（按起点升序）。
func (s *SQLiteStore) Shards(ctx context.Context) ([]Shard, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name LIKE ? ORDER BY name`, shardPrefix+"%")
	if err != nil {
		return nil, classify(storeStage, "列分片", err)
	}
	defer rows.Close()
	var out []Shard
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, classify(storeStage, "列分片", err)
		}
		start, ok := ParseShardName(name)
		if !ok {
			continue
		}
		sh := Shard{Name: name, Start: start, End: ShardEnd(start, s.shardDays)}
		var n int
		if err := s.db.QueryRowContext(ctx, fmt.Sprintf("SELECT count(*) FROM %s", name)).Scan(&n); err != nil {
			return nil, classify(storeStage, "数分片行数 "+name, err)
		}
		sh.Rows = n
		out = append(out, sh)
	}
	if err := rows.Err(); err != nil {
		return nil, classify(storeStage, "列分片", err)
	}
	return out, nil
}

// Watermarks 读回各来源已消费到的位置（按来源排序）。
func (s *SQLiteStore) Watermarks(ctx context.Context) ([]Watermark, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT source, kind, path, line, cursor, horizon, updated_at FROM watermarks ORDER BY source`)
	if err != nil {
		return nil, classify(storeStage, "读水位", err)
	}
	defer rows.Close()
	var out []Watermark
	for rows.Next() {
		var (
			w     Watermark
			kind  string
			path  string
			line  int
			cur   string
			horiz int64
			updAt int64
		)
		if err := rows.Scan(&w.Source, &kind, &path, &line, &cur, &horiz, &updAt); err != nil {
			return nil, classify(storeStage, "读水位", err)
		}
		w.Kind = kind
		w.Path = path
		w.Line = line
		w.Cursor = cur
		if horiz != 0 {
			w.Horizon = time.UnixMilli(horiz).UTC()
		}
		w.At = time.UnixMilli(updAt).UTC()
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, classify(storeStage, "读水位", err)
	}
	return out, nil
}

// SaveWatermark 记录某来源已消费到的位置（同一来源覆盖写）。
func (s *SQLiteStore) SaveWatermark(ctx context.Context, w Watermark) error {
	if err := ValidateWatermark(w); err != nil {
		return storeError(errcode.CodeStoreWatermarkInvalid, storeStage, w.Source,
			fmt.Sprintf("水位不合法: %v", err), err)
	}
	at := w.At
	if at.IsZero() {
		at = time.Now().UTC()
	}
	horizon := int64(0)
	if !w.Horizon.IsZero() {
		horizon = w.Horizon.UTC().UnixMilli()
	}
	const q = `INSERT INTO watermarks (source, kind, path, line, cursor, horizon, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(source) DO UPDATE SET
			kind = excluded.kind, path = excluded.path, line = excluded.line,
			cursor = excluded.cursor, horizon = excluded.horizon, updated_at = excluded.updated_at`
	if _, err := s.db.ExecContext(ctx, q, w.Source, w.Kind, w.Path, w.Line, w.Cursor, horizon, at.UTC().UnixMilli()); err != nil {
		return classify(storeStage, "写水位 "+w.Source, err)
	}
	return nil
}

// DropShards 删除起点早于 before 的日分片。
//
// 返回被删掉的分片（连同行数）—— 清理是有动作的事，要能报出来。
func (s *SQLiteStore) DropShards(ctx context.Context, before time.Time) ([]Shard, error) {
	shards, err := s.Shards(ctx)
	if err != nil {
		return nil, err
	}
	var dropped []Shard
	for _, sh := range shards {
		if !sh.Start.Before(before) {
			continue
		}
		if _, err := s.db.ExecContext(ctx, fmt.Sprintf("DROP TABLE IF EXISTS %s", sh.Name)); err != nil {
			return dropped, classify(storeStage, "删分片 "+sh.Name, err)
		}
		dropped = append(dropped, sh)
	}
	return dropped, nil
}

// driverRegistered 驱动有没有注册进 database/sql。
func driverRegistered(name string) bool {
	for _, d := range sql.Drivers() {
		if d == name {
			return true
		}
	}
	return false
}

// classify 把底层库的报错归类成统一错误码。
//
// 分三类：写不进去（磁盘满、只读、库被锁）、库本身坏了（读不出来）、
// 其它 SQL 错误。分开的意义是排查时该找谁 —— 磁盘找运维，坏库找信息科。
func classify(stage, what string, err error) error {
	if err == nil {
		return nil
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "disk is full"), strings.Contains(msg, "disk full"),
		strings.Contains(msg, "readonly"), strings.Contains(msg, "read-only"),
		strings.Contains(msg, "unable to open database"):
		e := storeError(errcode.CodeStoreWriteFailed, stage, "",
			fmt.Sprintf("%s 失败: %v", what, err), err)
		if strings.Contains(msg, "readonly") || strings.Contains(msg, "read-only") {
			e.Retryable = false
		}
		return e
	case strings.Contains(msg, "locked"), strings.Contains(msg, "busy"):
		e := storeError(errcode.CodeStoreWriteFailed, stage, "",
			fmt.Sprintf("%s 失败（库被锁，退避后可重试）: %v", what, err), err)
		e.Retryable = true
		return e
	case strings.Contains(msg, "malformed"), strings.Contains(msg, "not a database"),
		strings.Contains(msg, "corrupt"), strings.Contains(msg, "database disk image"):
		return storeError(errcode.CodeStoreUnavailable, stage, "",
			fmt.Sprintf("%s 失败（库文件损坏）: %v", what, err), err)
	}
	return storeError(errcode.CodeStoreQueryFailed, stage, "",
		fmt.Sprintf("%s 失败: %v", what, err), err)
}
