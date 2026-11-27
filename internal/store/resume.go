package store

// 水位续跑：进程重启后按各来源的水位接着消费，不重复处理已消费区间。
//
// 为什么要有这一层：常驻服务不是跑一次就退的脚本 —— 收数据、评估、写回
// 都在一个进程里，进程随时可能重启（发版、机器重启、内存回收）。重启
// 之后如果从头再消费一遍，同一批流水会被处理两次：判定结论可能被
// 重复写回，派单可能被重复触发。
//
// 两道防线，缺一不可：
//
//	水位 —— 已消费到的位置（文件型记行号、游标型记游标）。这是「不重复
//	        处理」的主防线：续跑时直接跳过已消费的那一段。
//	幂等 —— 事实行的幂等键（实体键 + 指标 + 事实时间 + 来源）。这是兜底：
//	        文件长了、行号对不上、换了个来源名导致水位没命中时，同一条
//	        流水重投一次也不会变成两倍数据。
//
// 只靠水位不够（水位可能记错或没记），只靠幂等也不够（重复处理照样
// 消耗 CPU，重投十万行就是白扫一遍）。两道都要。

import (
	"context"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"device-utilization-review/internal/ingest"
)

// ResumePoint 一个来源的续跑位置。
type ResumePoint struct {
	// Source 来源标识（厂商文件名或接口名）。
	Source string
	// Kind 类型：file 或 cursor。
	Kind string
	// Path 文件路径（Kind=file 时有值）。
	Path string
	// Line 已消费到的行号（Kind=file 时有值）。下一轮从这行之后接着读。
	Line int
	// Cursor 接口游标（Kind=cursor 时有值）。
	Cursor string
	// Horizon 已消费覆盖到的事实时点（零值表示未知）。
	Horizon time.Time
	// At 记录时点。
	At time.Time
}

// ResumePoints 读回各来源的续跑位置（按来源排序）。
func ResumePoints(ctx context.Context, st Store) ([]ResumePoint, error) {
	wms, err := st.Watermarks(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ResumePoint, 0, len(wms))
	for _, w := range wms {
		out = append(out, ResumePoint{
			Source:  w.Source,
			Kind:    w.Kind,
			Path:    w.Path,
			Line:    w.Line,
			Cursor:  w.Cursor,
			Horizon: w.Horizon,
			At:      w.At,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Source < out[j].Source })
	return out, nil
}

// SkipLineFor 某个文件已消费到第几行；没记过就是 0（一行都不跳）。
//
// 匹配用文件名：水位记的是投递目录里的文件名，而流水行的来源字段也是
// 文件名（跨目录重跑时绝对路径会变，文件名不会）。
func SkipLineFor(points []ResumePoint, path string) int {
	name := filepath.Base(path)
	for _, p := range points {
		if p.Kind != WatermarkKindFile {
			continue
		}
		if p.Path == path || filepath.Base(p.Path) == name || p.Source == name {
			if p.Line > 0 {
				return p.Line
			}
		}
	}
	return 0
}

// ResumeHorizon 安全水位线：各来源消费时点里最落后的那个。
//
// 返回 ok=false 表示没有任何来源记过覆盖时点 —— 这时候没有「走过」可言，
// 清理与续跑都得按最保守的方式处理。
func ResumeHorizon(points []ResumePoint) (time.Time, bool) {
	var (
		horizon time.Time
		found   bool
	)
	for _, p := range points {
		h := p.Horizon
		if h.IsZero() {
			h = p.At
		}
		if h.IsZero() {
			continue
		}
		if !found || h.Before(horizon) {
			horizon = h
			found = true
		}
	}
	return horizon, found
}

// FilterResumedRows 丢掉已消费的行：行号不超过该文件水位的行不再处理。
//
// 返回留下的行与被跳过的行数。跳过的行不报错 —— 它们本来就消费过了。
//
// 匹配不上来源的行一律留下：宁可多处理一次（幂等去重兜底），也不能
// 因为认不出来源就把新数据丢了。
func FilterResumedRows(points []ResumePoint, rows []ingest.RawRow) (kept []ingest.RawRow, skipped int) {
	kept = make([]ingest.RawRow, 0, len(rows))
	for _, r := range rows {
		limit := SkipLineFor(points, r.Source)
		if limit > 0 && r.Line > 0 && r.Line <= limit {
			skipped++
			continue
		}
		kept = append(kept, r)
	}
	return kept, skipped
}

// SkipMap 按来源名汇总「已消费到第几行」，供接入层批量跳过。
//
// 一行一个文件时是同样内容的另一种形状：接入层拿到的就是一张
// 「文件名 → 行号」的表，不用自己再查一遍水位。
func SkipMap(points []ResumePoint) map[string]int {
	out := map[string]int{}
	for _, p := range points {
		if p.Kind != WatermarkKindFile || p.Line <= 0 {
			continue
		}
		key := p.Source
		if key == "" {
			key = filepath.Base(p.Path)
		}
		if key == "" {
			continue
		}
		if cur, ok := out[key]; !ok || p.Line > cur {
			out[key] = p.Line
		}
	}
	return out
}

// AdvanceHorizon 算出该来源新的覆盖时点：只前进，不后退。
//
// 一轮里某个文件没有新行（全部已消费、跳过），覆盖时点不能被清零 ——
// 否则清理会以为这个来源没跟上，把还能删的分片全卡住。
func AdvanceHorizon(old, candidate time.Time) time.Time {
	if candidate.IsZero() {
		return old
	}
	if old.IsZero() || candidate.After(old) {
		return candidate
	}
	return old
}

// NormalizeSourceKey 归一来源名（去空白、统一小写路径分隔符）。
func NormalizeSourceKey(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// NextWatermark 算某个来源消费完之后的新水位。
//
// 行号只前进不后退：这一轮消费到的行必须不少于上一轮，否则续跑会退回去
// 重读一遍。覆盖时点同样只前进 —— 一轮里某个文件没有新行（全被跳过），
// 覆盖时点不能被清零，否则清理会以为这个来源没跟上，把还能删的分片全卡住。
//
// consumedLine <= 0 表示这一轮这个来源一行都没消费（文件是空的，或整份
// 都被水位跳过了）：行号沿用旧值，覆盖时点也沿用旧值。
func NextWatermark(points []ResumePoint, source, path string, consumedLine int, horizon time.Time, at time.Time) Watermark {
	w := Watermark{
		Source:  source,
		Kind:    WatermarkKindFile,
		Path:    path,
		Line:    consumedLine,
		Horizon: horizon,
		At:      at,
	}
	for _, p := range points {
		if p.Source != source {
			continue
		}
		if p.Line > w.Line {
			w.Line = p.Line
		}
		if p.Path != "" {
			w.Path = p.Path
		}
		w.Horizon = AdvanceHorizon(p.Horizon, horizon)
		if w.At.IsZero() {
			w.At = p.At
		}
		break
	}
	if w.Horizon.IsZero() {
		w.Horizon = horizon
	}
	return w
}

// ResumeSummary 一次续跑的结果摘要。
type ResumeSummary struct {
	// Sources 有续跑记录的来源数。
	Sources int `json:"sources"`
	// SkippedRows 因水位跳过的行数（已消费过，不再处理）。
	SkippedRows int `json:"skipped_rows"`
	// KeptRows 本轮仍要处理的行数。
	KeptRows int `json:"kept_rows"`
}

// SummarizeResume 汇总续跑结果。
func SummarizeResume(points []ResumePoint, kept, skipped int) ResumeSummary {
	return ResumeSummary{Sources: len(points), SkippedRows: skipped, KeptRows: kept}
}
