// Package filedrop 是厂商文件投递形态的接入 adapter：
// 扫描投递目录下的厂商流水 CSV 与设备名录 xlsx，归一为统一 RawRow，
// 再经公共采集管线转成事实行并批量推入。
package filedrop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"device-utilization-review/internal/errcode"
	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/normalize"
)

const (
	// RosterFileName 厂商设备名录文件名。名录是台账侧数据，字段形态与流水不同，
	// 单独读、单独计数，不混进流水的事实行。
	RosterFileName = "roster.xlsx"
	// UsageFilePrefix 厂商流水投递文件的命名前缀。
	UsageFilePrefix = "vendor_usage"
	// DoneSuffix 落盘完成标记的后缀：厂商写完文件后落一个 <文件名>.done。
	DoneSuffix = ".done"
)

// Options 目录投递接入的可调参数。
type Options struct {
	CSV ingest.CSVOptions
	// BatchSize 批量推入的行数；<=0 表示整批一次推入。
	BatchSize int
	// StableAfter 文件 mtime 静默多久后视为已完整落盘。<=0 时只认 .done 标记。
	StableAfter time.Duration
	// RequireDone 只认 .done 标记，不看 mtime。
	RequireDone bool
	// Now 取「当前时间」，用于判定文件是否静默；测试可注入固定时间。
	Now func() time.Time
}

// DefaultOptions 返回默认参数。
func DefaultOptions() Options {
	return Options{
		CSV:         ingest.DefaultCSVOptions(),
		BatchSize:   500,
		StableAfter: 5 * time.Minute,
	}
}

func (o Options) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// Stats 目录投递这一路的接入统计。
type Stats struct {
	Files            int      // 读到的流水文件数
	Rows             int      // 归一后的数据行数
	DirtyRows        int      // 脏行：结构坏掉或关键取值坏掉，已跳过并计数
	MissingDevice    int      // 缺设备编号
	MissingTime      int      // 缺时间
	BadTime          int      // 时间无法解析
	MissingQuantity  int      // 缺数量
	BadQuantity      int      // 数量不是数字
	ExtraFieldRows   int      // 字段数多于表头
	PreambleRows     int      // 表头之前的说明行
	HeaderRows       int      // 表头行数（含重复表头）
	RepeatHeaders    int      // 重复表头
	GB18030Lines     int      // 触发 GB18030 回退解码的行数
	UndecodableRows  int      // 两种编码都解不出来的行
	OversizedRows    int      // 超过单行上限的行（已截断并打标）
	UnmappedItemCode int      // 指标码未登记（不进规则算子，单独计数）
	EmptyValues      int      // 已知列取值为空的次数（与脏行分别计数）
	PendingFiles     int      // 尚未落盘完成、被跳过的文件数
	RosterFiles      int      // 读到的名录文件数
	RosterRows       int      // 名录行数
	Batches          int      // 推入批次数
	MissingColumns   []string // 表头里缺列的归一列名（取值恒为空）
	// EncodingUnsupported 编码无法识别、整份文件读不出来的文件数。
	//
	// 这类文件不是「脏行」：一行都解不出来说明厂商换了一种我们不认的编码，
	// 整份文件作废并单独计数（错误码 ENCODING_UNSUPPORTED），不能当成
	// 「这段时间这台设备没用过」。
	EncodingUnsupported int
}

// FileError 单个文件的接入错误。
//
// 单个文件坏掉不该让同批其他文件一起失败 —— 但也不能悄悄跳过：它进
// Result.Errors，采集统计里另有计数，界面上单列一行「这个文件没读进来」。
type FileError struct {
	// Path 文件名。
	Path string
	// Code 错误码。
	Code errcode.Code
	// Message 一句可读的说明。
	Message string
	// Err 原始错误（可为 nil）。
	Err error
}

// Error 渲染成「错误码 [文件] 说明」。
func (e *FileError) Error() string {
	return e.Code.String() + " [" + e.Path + "] " + e.Message
}

// Unwrap 保留原始错误。
func (e *FileError) Unwrap() error { return e.Err }

// FileResult 单个文件的读取结果。
type FileResult struct {
	Path  string
	Rows  int
	Dirty int
	// Undecodable 两种编码都解不出来的行数（脏行的子集）。
	//
	// 单列出来是因为它比普通脏行更致命：这些行不是「字段坏了」，是
	// **整行没读进来** —— 完备度判定要把「编码异常」单列一个原因
	// （设备科主管在金标准用例 G074 上裁定的口径）。
	Undecodable int
	Encoding    string // utf-8 / utf-8+gb18030 / xlsx
	Date        string // 所在日期目录（投递目录布局）
}

// Result 目录投递接入的产出。
type Result struct {
	Rows       []ingest.RawRow // 流水原始行
	RosterRows []ingest.RawRow // 名录原始行
	Stats      Stats
	PerFile    []FileResult
	// Errors 单个文件读不出来的原因（编码不支持等）。同批其他文件不受影响。
	Errors []FileError
}

// InboxFile 投递目录里一个待读文件。
type InboxFile struct {
	Path   string // 完整路径
	Name   string // 文件名
	Date   string // 所在日期目录
	Roster bool   // 是否为设备名录
}

// DiscoverInbox 扫描投递目录：<root>/<日期>/ 下的 *.csv 与 roster.xlsx。
//
// 只处理已完整落盘的文件 —— 判定口径是「同名 .done 标记存在」或
// 「mtime 静默超过 StableAfter」。厂商正写一半的文件会被跳过并计入待处理数，
// 避免读到半截内容当成事实行。
//
// 返回顺序按「日期目录名 → 文件名」排定，保证可复现。
func DiscoverInbox(root string, opts Options) ([]InboxFile, int, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, 0, err
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	sort.Strings(dirs)

	var files []InboxFile
	pending := 0
	now := opts.now()
	for _, date := range dirs {
		dir := filepath.Join(root, date)
		items, err := os.ReadDir(dir)
		if err != nil {
			return nil, 0, err
		}
		names := make([]string, 0, len(items))
		for _, it := range items {
			if it.IsDir() {
				continue
			}
			names = append(names, it.Name())
		}
		sort.Strings(names)
		for _, name := range names {
			lower := strings.ToLower(name)
			isRoster := lower == RosterFileName
			if !isRoster && !strings.HasSuffix(lower, ".csv") {
				continue
			}
			path := filepath.Join(dir, name)
			ready, err := landed(path, opts, now)
			if err != nil {
				return nil, 0, err
			}
			if !ready {
				pending++
				continue
			}
			files = append(files, InboxFile{Path: path, Name: name, Date: date, Roster: isRoster})
		}
	}
	return files, pending, nil
}

// landed 判断文件是否已完整落盘。
func landed(path string, opts Options, now time.Time) (bool, error) {
	if _, err := os.Stat(path + DoneSuffix); err == nil {
		return true, nil
	} else if !os.IsNotExist(err) {
		return false, err
	}
	if opts.RequireDone {
		return false, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	return now.Sub(info.ModTime()) >= opts.StableAfter, nil
}

// ReadInbox 读投递目录（<root>/<日期>/ 布局），产出流水行与名录行。
func ReadInbox(root string, opts Options) (*Result, error) {
	files, pending, err := DiscoverInbox(root, opts)
	if err != nil {
		return nil, err
	}
	res := &Result{}
	res.Stats.PendingFiles = pending
	for _, f := range files {
		if f.Roster {
			rows, file, err := readRosterFile(f, opts, &res.Stats)
			if err != nil {
				return nil, err
			}
			res.Stats.RosterFiles++
			res.Stats.RosterRows += len(rows)
			res.RosterRows = append(res.RosterRows, rows...)
			res.PerFile = append(res.PerFile, file)
			continue
		}
		rows, file, err := readUsageFile(f, opts, &res.Stats)
		if err != nil {
			var fe *FileError
			if errors.As(err, &fe) {
				// 单个文件读不出来不影响同批其他文件，但必须留下痕迹。
				res.Errors = append(res.Errors, *fe)
				res.PerFile = append(res.PerFile, file)
				continue
			}
			return nil, err
		}
		res.Stats.Files++
		res.Stats.Rows += len(rows)
		res.PerFile = append(res.PerFile, file)
		res.Rows = append(res.Rows, rows...)
	}
	return res, nil
}

// ReadDir 读取目录下匹配前缀的厂商流水文件，产出统一 RawRow。
//
// 处理口径：编码自动探测（UTF-8 优先，非法字节序列回退 GB18030）、
// 缺列补空、多表头跳过、脏行跳过并单独计数。脏行不中断整批。
//
// 这个入口面向「明确指定的一个目录」（样例目录、一次性导入），
// 不做投递目录的日期分层与落盘完成判定 —— 常驻服务走 Source.Fetch。
func ReadDir(dir, prefix string, opts Options) (*Result, error) {
	files, err := ingest.DiscoverFiles(dir, prefix)
	if err != nil {
		return nil, err
	}
	res := &Result{}
	for _, path := range files {
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if info.Size() == 0 {
			// 厂商写一半落盘的文件本轮按零字节跳过，避免读到半截内容。
			continue
		}
		rows, file, err := readUsageFile(InboxFile{Path: path, Name: filepath.Base(path)}, opts, &res.Stats)
		if err != nil {
			var fe *FileError
			if errors.As(err, &fe) {
				// 单个文件读不出来不影响同批其他文件，但必须留下痕迹。
				res.Errors = append(res.Errors, *fe)
				res.PerFile = append(res.PerFile, file)
				continue
			}
			return nil, err
		}
		res.Stats.Files++
		res.Stats.Rows += len(rows)
		res.PerFile = append(res.PerFile, file)
		res.Rows = append(res.Rows, rows...)
	}
	return res, nil
}

// readUsageFile 读一个厂商流水文件。统计并进 stats。
//
// 整份文件一行都解不出来时（UTF-8 与 GB18030 都不认），报 ENCODING_UNSUPPORTED
// 并把这份文件作废 —— 不能当成「这段时间没有流水」，那会让一批设备凭空
// 变成闲置。
func readUsageFile(f InboxFile, opts Options, stats *Stats) ([]ingest.RawRow, FileResult, error) {
	doc, err := ingest.ReadCSV(f.Path, opts.CSV)
	if err != nil {
		return nil, FileResult{}, err
	}
	file := FileResult{Path: f.Name, Date: f.Date, Encoding: "utf-8"}
	if doc.Stats.GB18030Lines > 0 {
		file.Encoding = "utf-8+gb18030"
	}
	file.Undecodable = doc.Stats.UndecodableRows
	if doc.Stats.UndecodableRows > 0 && doc.Stats.RowsRead == 0 {
		stats.EncodingUnsupported++
		file.Encoding = "unknown"
		return nil, file, &FileError{
			Path:    f.Name,
			Code:    errcode.CodeEncodingUnsupported,
			Message: fmt.Sprintf("整份文件 %d 行按 UTF-8 与 GB18030 均解不出来，编码无法识别；这份文件未进任何判定", doc.Stats.UndecodableRows),
		}
	}
	rows := rowsFromUsageDoc(doc, &file, stats)
	return rows, file, nil
}

// readRosterFile 读一个厂商设备名录文件。统计并进 stats。
//
// 名录是台账侧数据：字段是设备属性而不是使用流水，不套用流水的必填校验，
// 但仍按同一套表头识别与缺列补空口径归一。
func readRosterFile(f InboxFile, opts Options, stats *Stats) ([]ingest.RawRow, FileResult, error) {
	doc, err := ingest.ReadXLSX(f.Path)
	if err != nil {
		return nil, FileResult{}, err
	}
	file := FileResult{Path: f.Name, Date: f.Date, Encoding: "xlsx"}
	rows := rowsFromDoc(doc, &file, stats)
	return rows, file, nil
}

// rowsFromDoc 把一个文档转成原始行，并把文档统计并进接入统计。
//
// 脏行在这里统一计数：文档层已把结构坏掉的行标成 dirty 并单独计数，
// 这里不再重复累加，避免同一个脏行被数两次。
func rowsFromDoc(doc *ingest.CSVDocument, file *FileResult, stats *Stats) []ingest.RawRow {
	stats.PreambleRows += doc.Stats.PreambleRows
	stats.HeaderRows += doc.Stats.HeaderRows
	stats.RepeatHeaders += doc.Stats.RepeatHeaderRows
	stats.ExtraFieldRows += doc.Stats.ExtraFieldRows
	stats.GB18030Lines += doc.Stats.GB18030Lines
	stats.UndecodableRows += doc.Stats.UndecodableRows
	stats.OversizedRows += doc.Stats.OversizedRows
	stats.EmptyValues += doc.Stats.MissingValues
	stats.MissingColumns = append(stats.MissingColumns, doc.Stats.MissingColumns...)

	var rows []ingest.RawRow
	for _, rec := range doc.Records {
		if rec.Dirty {
			stats.DirtyRows++
			file.Dirty++
			continue
		}
		rows = append(rows, ingest.RawRow{
			Source:  file.Path,
			Line:    rec.Line,
			Fields:  rec.Fields,
			RawLine: rec.RawLine,
		})
	}
	file.Rows = len(rows)
	return rows
}

// rowsFromUsageDoc 在通用归一之上再套一层流水必填校验：
// 缺设备编号 / 缺时间 / 时间非法 / 缺数量 / 数量非数字都算脏行并单独计数。
func rowsFromUsageDoc(doc *ingest.CSVDocument, file *FileResult, stats *Stats) []ingest.RawRow {
	rows := rowsFromDoc(doc, file, stats)
	kept := rows[:0]
	for _, row := range rows {
		reason, kind := validate(row.Fields)
		if reason != "" {
			stats.DirtyRows++
			file.Dirty++
			switch kind {
			case "missing_device":
				stats.MissingDevice++
			case "missing_time":
				stats.MissingTime++
			case "bad_time":
				stats.BadTime++
			case "missing_quantity":
				stats.MissingQuantity++
			case "bad_quantity":
				stats.BadQuantity++
			}
			continue
		}
		if _, ok := normalize.MetricName(row.Fields[ingest.ColItemCode]); !ok {
			stats.UnmappedItemCode++
		}
		kept = append(kept, row)
	}
	file.Rows = len(kept)
	return kept
}

// validate 校验一行流水能否成为事实行；返回空串表示通过。
func validate(fields map[string]string) (reason, kind string) {
	if strings.TrimSpace(fields[ingest.ColAssetNo]) == "" {
		return "缺少设备编号", "missing_device"
	}
	ts := strings.TrimSpace(fields[ingest.ColCheckTime])
	if ts == "" {
		return "缺少检查时间", "missing_time"
	}
	if _, err := normalize.ParseTimestamp(ts); err != nil {
		return "检查时间无法解析: " + err.Error(), "bad_time"
	}
	qty := strings.TrimSpace(fields[ingest.ColQuantity])
	if qty == "" {
		return "缺少数量", "missing_quantity"
	}
	if _, err := normalize.ParseQuantity(qty); err != nil {
		return "数量不是数字: " + err.Error(), "bad_quantity"
	}
	return "", ""
}

// Source 目录投递形态的取数源，实现 ingest.FactSource。
//
// 常驻服务走这条路：按投递目录的日期分层取数，取到的原始行走公共采集管线，
// 逐行构造事实行后批量推入存储。
type Source struct {
	root string
	opts Options
}

// NewSource 建立投递目录取数源。
func NewSource(root string, opts Options) *Source {
	return &Source{root: root, opts: opts}
}

// Name 来源标识，写进事实行与审计链。
func (s *Source) Name() string { return "filedrop" }

// Fetch 按时间窗取厂商流水原始行。
func (s *Source) Fetch(ctx context.Context, w ingest.Window) ([]ingest.RawRow, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	res, err := ReadInbox(s.root, s.opts)
	if err != nil {
		return nil, err
	}
	if !w.Empty() {
		kept := res.Rows[:0]
		for _, row := range res.Rows {
			ts, err := normalize.ParseTimestamp(row.Fields[ingest.ColCheckTime])
			if err != nil {
				// 时间本身就坏的行不进任何窗口，交由构造阶段计脏行。
				continue
			}
			if w.Contains(ts) {
				kept = append(kept, row)
			}
		}
		res.Rows = kept
	}
	return res.Rows, nil
}

// Collect 走完整主路径：取数 → 逐行构造事实行 → 批量推入 sink。
//
// 它直接复用 ingest.Collect，三条入站形态共用同一条主线。
func (s *Source) Collect(ctx context.Context, sink ingest.FactSink, w ingest.Window) (*ingest.Collection, error) {
	return ingest.Collect(ctx, s, sink, w, ingest.CollectOptions{BatchSize: s.opts.BatchSize})
}

// Roster 取厂商设备名录原始行（台账侧数据，供实体键绑定阶段使用）。
func (s *Source) Roster(ctx context.Context) ([]ingest.RawRow, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	res, err := ReadInbox(s.root, s.opts)
	if err != nil {
		return nil, err
	}
	return res.RosterRows, nil
}
