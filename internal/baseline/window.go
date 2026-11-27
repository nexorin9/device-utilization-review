package baseline

import (
	"fmt"
	"time"

	"device-utilization-review/internal/ingest"
)

// DateLayout 日期格式（YYYY-MM-DD）。窗口与清单里统一用它。
const DateLayout = "2006-01-02"

// Window 一个时间窗：起点含、终点不含，按 UTC 自然日对齐。
//
// 为什么终点不含：自然日窗口 [6月1日, 7月1日) 正好 30 天，写成含端点就
// 变成 31 天 —— 窗口一长一短，日均的分母跟着变，基线就跟着飘。
type Window struct {
	// Start 起点（含，UTC 零点）。
	Start time.Time
	// End 终点（不含，UTC 零点）。
	End time.Time
}

// Days 窗口的自然天数。
func (w Window) Days() int {
	if !w.End.After(w.Start) {
		return 0
	}
	return int(w.End.Sub(w.Start) / (24 * time.Hour))
}

// Contains 判断某个时刻是否落在窗口内。
func (w Window) Contains(ts time.Time) bool {
	u := ts.UTC()
	return !u.Before(w.Start) && u.Before(w.End)
}

// String 窗口的可读写法：2025-06-01 ~ 2025-06-30。
func (w Window) String() string {
	if !w.End.After(w.Start) {
		return w.Start.Format(DateLayout) + "（空窗口）"
	}
	return w.Start.Format(DateLayout) + " ~ " + w.End.AddDate(0, 0, -1).Format(DateLayout)
}

// DayOf 取某个时刻所在的 UTC 自然日零点。
//
// 跨零点按 UTC 切分：23:59:59 归当天，00:00:00 归次日。
// 不用本地时区 —— 同一份数据在两台机器上算出两个基线，比口径漂移还糟。
func DayOf(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

// RecentWindow 近期窗口：评估时点所在的自然日往前数 windowDays 天（含当天）。
func RecentWindow(evalTime time.Time, windowDays int) Window {
	if windowDays <= 0 {
		windowDays = 30
	}
	end := DayOf(evalTime).AddDate(0, 0, 1)
	start := end.AddDate(0, 0, -windowDays)
	return Window{Start: start, End: end}
}

// BaselineWindow 自身同期基线窗口。
//
// weekday 对齐（默认）：往前推 7×⌈N/7⌉ 天，窗口长度仍是 N 天。于是近期
// 窗口里的每一天，都能在基线窗口里找到**同一个星期几**的那一天 ——
// 工作日与周末的天然差异不会被算成「闲置」。
//
// adjacent 对齐：紧邻的上一段等长窗口，不做星期几对齐。留着跟窄口径直算
// 对照用。
func BaselineWindow(recent Window, windowDays int, align Alignment) Window {
	if windowDays <= 0 {
		windowDays = recent.Days()
	}
	if windowDays <= 0 {
		windowDays = 30
	}
	switch align {
	case AlignmentAdjacent:
		return Window{
			Start: recent.Start.AddDate(0, 0, -windowDays),
			End:   recent.Start,
		}
	default:
		shift := 7 * ((windowDays + 6) / 7)
		start := recent.Start.AddDate(0, 0, -shift)
		return Window{
			Start: start,
			End:   start.AddDate(0, 0, windowDays),
		}
	}
}

// WeekdayAligned 判断两个窗口是否星期几逐日对齐。
//
// 自检用：基线窗口与近期窗口必须逐日同星期几，否则「同期」两个字就是
// 空话（配置里对齐方式被改错时要能看出来）。
func WeekdayAligned(recent, baseline Window) bool {
	n := recent.Days()
	if n == 0 || baseline.Days() < n {
		return false
	}
	for i := 0; i < n; i++ {
		a := recent.Start.AddDate(0, 0, i).UTC().Weekday()
		b := baseline.Start.AddDate(0, 0, i).UTC().Weekday()
		if a != b {
			return false
		}
	}
	return true
}

// MinAlignedDays 星期几对齐的基线至少要覆盖的天数（一个完整星期）。
//
// 为什么是 7 天：不满一周的窗口里，每个星期几各出现不到一次 —— 拿
// 「3 个周一 + 4 个周二」跟「4 个周三 + 3 个周四」比，比的不是同期，
// 是运气。凑不满一个完整周期，宁可判基线不可用。
const MinAlignedDays = 7

// AlignStartToWeekday 把起点往后挪到第一个与 anchor 同一星期几的日子。
//
// 用在**窗口截断**上：设备是新装的，数据起点落在基线窗口中间，窗口只能
// 往后收 —— 但收的时候要**只砍整周**，把起点挪到与近期窗口同一星期几的
// 那一天。砍到一半的星期会把工作日与周末的比例搅乱，「同期」当场失效。
//
// 挪动幅度最多 6 天：同一个星期几总在 7 天之内出现。
func AlignStartToWeekday(start, anchor time.Time) time.Time {
	a := DayOf(anchor).UTC().Weekday()
	s := DayOf(start).UTC()
	for i := 0; i < 7; i++ {
		c := s.AddDate(0, 0, i)
		if c.Weekday() == a {
			return c
		}
	}
	return s
}

// AlignmentKept 判断基线窗口与近期窗口在重叠范围内是否逐日同星期几。
//
// 与 WeekdayAligned 的区别：后者要求两段窗口**等长**（拿窗口算法自检），
// 这一条只管**实际用到的那些天**对不对得上（截断后基线比近期短，仍然
// 要保住每一个配对日的星期几）。
func AlignmentKept(recent, baseline Window) bool {
	n := baseline.Days()
	if n == 0 {
		return false
	}
	for i := 0; i < n; i++ {
		a := recent.Start.AddDate(0, 0, i).UTC().Weekday()
		b := baseline.Start.AddDate(0, 0, i).UTC().Weekday()
		if a != b {
			return false
		}
	}
	return true
}

// DayStat 单日统计。
type DayStat struct {
	// Day 日期（YYYY-MM-DD）。
	Day string
	// Total 当日总量。
	Total float64
	// Samples 当日采样条数。
	Samples int
	// HasData 当日有没有采样。
	HasData bool
}

// WindowStats 一个窗口内的统计。
type WindowStats struct {
	// Window 窗口。
	Window Window
	// Total 窗口内总量。
	Total float64
	// ValidDays 有采样的天数。
	ValidDays int
	// NaturalDays 窗口自然天数。
	NaturalDays int
	// MissingDays 没有采样的天数。
	MissingDays int
	// MissingDayList 没有采样的日期（升序）。
	MissingDayList []string
	// MaxGapDays 最长连续缺口天数。
	MaxGapDays int
	// CoverageRatio 覆盖率 = 有效天数 / 自然天数。
	CoverageRatio float64
	// Daily 逐日统计（按日期升序，含没有采样的日子）。
	Daily []DayStat
}

// DailyAverage 按指定口径算日均。
//
// valid_days：分母是有采样的天数 —— 采集缺口不当成零使用。
// natural_days：分母是自然天数 —— 缺口按零使用计入。
func (s WindowStats) DailyAverage(mode Denominator) float64 {
	if s.Total == 0 {
		return 0
	}
	switch mode {
	case DenominatorNaturalDays:
		if s.NaturalDays <= 0 {
			return 0
		}
		return s.Total / float64(s.NaturalDays)
	default:
		if s.ValidDays <= 0 {
			return 0
		}
		return s.Total / float64(s.ValidDays)
	}
}

// summarize 统计窗口内的逐日用量、覆盖率与缺口。
//
// facts 必须已经排好序（Compute 里排过）：逐日累加的顺序固定，浮点结果
// 才逐位可复现。
func summarize(w Window, facts []ingest.FactRow, opts Options) WindowStats {
	st := WindowStats{Window: w, NaturalDays: w.Days()}
	if st.NaturalDays <= 0 {
		st.CoverageRatio = 0
		return st
	}

	totals := map[string]*DayStat{}
	order := make([]string, 0, st.NaturalDays)
	for i := 0; i < st.NaturalDays; i++ {
		day := w.Start.AddDate(0, 0, i).Format(DateLayout)
		order = append(order, day)
		totals[day] = &DayStat{Day: day}
	}

	for _, f := range facts {
		if !w.Contains(f.TS) {
			continue
		}
		day := DayOf(f.TS).Format(DateLayout)
		ds, ok := totals[day]
		if !ok {
			// 窗口外的日子（理论上不会有，兜底）。
			continue
		}
		ds.Total += f.Value
		ds.Samples++
		ds.HasData = true
	}

	st.Daily = make([]DayStat, 0, len(order))
	gap := 0
	for _, day := range order {
		ds := totals[day]
		st.Daily = append(st.Daily, *ds)
		st.Total += ds.Total
		if ds.HasData {
			st.ValidDays++
			if gap > st.MaxGapDays {
				st.MaxGapDays = gap
			}
			gap = 0
		} else {
			st.MissingDays++
			st.MissingDayList = append(st.MissingDayList, day)
			gap++
		}
	}
	if gap > st.MaxGapDays {
		st.MaxGapDays = gap
	}
	st.CoverageRatio = float64(st.ValidDays) / float64(st.NaturalDays)
	_ = opts
	return st
}

// DescribeWindow 把窗口统计写成人话（一行）。
func (s WindowStats) DescribeWindow() string {
	return fmt.Sprintf("%s（有效采样 %d/%d 天，缺 %d 天，最长连续缺口 %d 天）",
		s.Window.String(), s.ValidDays, s.NaturalDays, s.MissingDays, s.MaxGapDays)
}
