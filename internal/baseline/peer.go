package baseline

// 同类设备同期基线（peer_window）。
//
// 为什么要有这一条：自身同期基线有个盲区 —— 一台设备如果**一直**很闲，
// 它自己的同期基线同样很低，「比掉三成」这件事永远不成立，这台闲置设备
// 就永远出不了清单。同一台 X 线机里两台天天在用、一台半年没开机，只有把
// 它放到同型号同科室的设备池里横向看才看得出来。
//
// 三条纪律：
//
//  1. **参照系必须是同类设备**：同型号 + 同科室。不跨型号比 —— CT 的台次
//     和 DR 的台次不是一个量级，混在一起比出来的是数字，不是结论。
//  2. **池子里的设备要干净**：正在调拨、返修停机、季节性停用、刚装上还没
//     观察够的设备，它们用得少是**应该的**。把它们算进池子会把基线拉低，
//     把同侪里真在用的设备也拖成「闲置」。
//  3. **池子不够就说不够**：参照设备台数不足时不出基线，报「设备池不足」
//     并把这台设备标成数据不全 —— 拿一台设备的量当全组的参照系，是把
//     个案当结论。
//
// **参照窗口取哪一段**：参照设备与被参照设备取**同一段近期窗口**（横向对比）。
// 不取各设备自己上一段同期窗口 —— 那会把「全院这段时间都在停采」当成
// 「这一台掉得厉害」，把整池设备一起冤枉。同一段窗口里横向比，比的才是
// 这台设备与同侪的差距。
//
// **一条口径只写一处**：分组键怎么归一、池子怎么筛、基线怎么算，都在
// 本文件里；调用方（基线模块自己、规则求值器）只负责把「哪些设备算同类」
// 这件事的原料交进来，不许另写一套统计。

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/ingest"
)

// AlgorithmPeerWindow 同类设备同期基线算法名。
//
// 与 internal/rules/ruleset 的基线算法登记表同名 —— 规则 YAML 里写的就是
// 这个名字，两处必须对得上。
const AlgorithmPeerWindow = "peer_window"

// 同类设备同期基线的缺省参数。
const (
	// DefaultPeerMinPool 最少参照设备台数（不含本机）。
	//
	// 为什么缺省是 1 而不是更多：一条参照设备就已经是「同侪参照」了，再少
	// 才真的算不出来（池里一台都没有）。门槛调高是设备科的口径决定 ——
	// 「参照只有一台机器凭什么说另一台闲置」这种质疑，靠 `--peer-min-pool`
	// 调高 + 依据里写明参照台数来回答，不靠产品替科室定死。
	DefaultPeerMinPool = 1

	// DefaultPeerTrimQuantile 池内离群截尾分位数。
	//
	// 池里混进一台高频设备（某台机器被当成公共机大家轮流用），不截尾的话
	// 它的量会把整池的参照值抬上去，真正该看的差距被抹平。
	DefaultPeerTrimQuantile = 0.9

	// DefaultPeerMinValidDays 参照设备的最少有效采样日。
	//
	// 一天都没有采样的设备不是「用得少」，是「没数据」—— 拿它当参照会把
	// 基线拉到 0，等于凭空判所有设备闲置。
	DefaultPeerMinValidDays = 1

	// DefaultPeerMinPoolForTrim 参照设备少于这么多台就不做离群截尾。
	//
	// 参照值取的是**中位数**，本身已经抗单台高频设备；截尾是把池子的上尾
	// 压住，让参照明细与清单不因一台公共机变成「全科室都很忙」。样本太少
	// 时分位数会落在两个观测值之间，截尾反而把正常值改坏 —— 宁可不做。
	DefaultPeerMinPoolForTrim = 5
)

// 同类设备同期基线的机器可读原因码。
const (
	// ReasonPeerDeviceNotInLedger 台账里查无此机：归不进同类设备池。
	ReasonPeerDeviceNotInLedger = "peer_device_not_in_ledger"
	// ReasonPeerDeviceNotPoolable 台账里型号或科室为空：归不进同类设备池。
	ReasonPeerDeviceNotPoolable = "peer_device_not_poolable"
	// ReasonPeerPoolEmpty 同类设备池里没有可作参照的设备。
	ReasonPeerPoolEmpty = "peer_pool_empty"
	// ReasonPeerPoolInsufficient 参照设备台数不足下限。
	ReasonPeerPoolInsufficient = "peer_pool_insufficient"
	// ReasonPeerNoSamples 池内参照设备全都没有有效采样。
	ReasonPeerNoSamples = "peer_no_samples"
)

// CohortKey 同类设备池的分组键：同型号 + 同科室。
type CohortKey struct {
	// Model 归一后的型号。
	Model string
	// DeptCode 归一后的科室编码。
	DeptCode string
}

// String 打印分组键（人话）。
func (k CohortKey) String() string {
	return fmt.Sprintf("型号 %s @ 科室 %s", k.Model, k.DeptCode)
}

// CohortSource 同类设备池的分组来源。
//
// 谁提供分组键由调用方定 —— 基线模块从资产台账取（权威源），规则求值器
// 从已装载的设备维度取。但**统计口径只有一处**：池子怎么筛、基线怎么算，
// 都在本包里，调用方不许另写一套。
type CohortSource interface {
	// CohortOf 取某台设备的分组键；取不到时返回 false。
	CohortOf(assetNo string) (CohortKey, bool)
	// CohortMembers 取分组键下的全部成员（权威实体键，升序）。
	CohortMembers(key CohortKey) []string
	// CohortExcluded 取分组键下被排除、不计入参照的设备台数。
	CohortExcluded(key CohortKey) int
}

// LedgerCohorts 按资产台账构建的设备池索引。
//
// 台账是型号与科室的**权威来源** —— 厂商流水里的字段是厂商自己写的，
// 同一个型号三种写法、一台机器两个科室编码，都以台账为准。
type LedgerCohorts struct {
	// keys 权威实体键 → 分组键。
	keys map[string]CohortKey
	// members 分组键 → 全部成员（升序，含被排除的）。
	members map[CohortKey][]string
	// excluded 被排除的设备（键 → true）。
	excluded map[string]bool
	// excludedByKey 分组键 → 其中被排除的台数。
	excludedByKey map[CohortKey]int
	// unpoolable 型号或科室为空、归不进任何设备池的设备。
	unpoolable map[string]bool
}

// NewLedgerCohorts 按台账构建设备池索引。
//
// excluded 是 R6 排除态（调拨在途 / 返修停机 / 季节性停用 / 观察期未满）
// 与已注销设备的集合：这些设备**不计入参照**。
//
// 型号或科室为空的设备不进任何池子 —— 把「型号未知」的一堆设备凑成一个
// 池子，拿它们的互相比较当参照，比出来的不是同类设备，是噪声。
func NewLedgerCohorts(l *entity.Ledger, excluded map[string]bool) *LedgerCohorts {
	c := &LedgerCohorts{
		keys:          map[string]CohortKey{},
		members:       map[CohortKey][]string{},
		excluded:      map[string]bool{},
		excludedByKey: map[CohortKey]int{},
		unpoolable:    map[string]bool{},
	}
	for k, v := range excluded {
		if v {
			c.excluded[k] = true
		}
	}
	if l == nil {
		return c
	}
	for _, a := range l.Assets() {
		key := NewCohortKey(a.Model, a.DeptCode)
		if key.Model == "" || key.DeptCode == "" {
			c.unpoolable[a.AssetNo] = true
			continue
		}
		c.keys[a.AssetNo] = key
		c.members[key] = append(c.members[key], a.AssetNo)
		if c.excluded[a.AssetNo] {
			c.excludedByKey[key]++
		}
	}
	for k := range c.members {
		sort.Strings(c.members[k])
	}
	return c
}

// CohortOf 取某台设备的分组键。
func (c *LedgerCohorts) CohortOf(assetNo string) (CohortKey, bool) {
	if c == nil {
		return CohortKey{}, false
	}
	if c.unpoolable[assetNo] {
		return CohortKey{}, false
	}
	key, ok := c.keys[assetNo]
	return key, ok
}

// CohortMembers 取分组键下的全部成员（升序）。
func (c *LedgerCohorts) CohortMembers(key CohortKey) []string {
	if c == nil {
		return nil
	}
	out := make([]string, len(c.members[key]))
	copy(out, c.members[key])
	return out
}

// CohortExcluded 取分组键下被排除的台数。
func (c *LedgerCohorts) CohortExcluded(key CohortKey) int {
	if c == nil {
		return 0
	}
	return c.excludedByKey[key]
}

// Unpoolable 取归不进任何设备池的设备（型号或科室为空）。
func (c *LedgerCohorts) Unpoolable() []string {
	out := make([]string, 0, len(c.unpoolable))
	for k := range c.unpoolable {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// NewCohortKey 按台账取值归一分组键。
//
// 归一口径：去首尾空格 → 全角转半角 → 合并连续空格 → 转大写。台账里
// 「DR-500」与「dr-500」、「1001」与「１００１」指的是同一台机器的不同写法，
// 不归一就会把同侪拆成两个池。
func NewCohortKey(model, dept string) CohortKey {
	return CohortKey{Model: normalizeCohortValue(model), DeptCode: normalizeCohortValue(dept)}
}

// normalizeCohortValue 归一分组键的取值。
func normalizeCohortValue(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '　': // 表意空格 → 普通空格
			b.WriteRune(' ')
		case r >= '！' && r <= '～': // 全角 ASCII 段 → 半角
			b.WriteRune(r - 0xFEE0)
		default:
			b.WriteRune(r)
		}
	}
	return strings.ToUpper(strings.Join(strings.Fields(b.String()), " "))
}

// PeerOptions 同类设备同期基线的计算参数。
type PeerOptions struct {
	// Options 窗口、分母、阈值等共用参数（与自身同期基线同一套口径）。
	Options
	// Cohort 分组来源（谁算同类由它说了算）。
	Cohort CohortSource
	// MinPoolSize 最少参照设备台数（不含本机）；不足判设备池不足。
	MinPoolSize int
	// PeerWindowDays 参照设备的取数窗口天数；0 = 与近期窗口同长。
	//
	// 为什么留这个口子：参照值取多长一段由设备科定。取与近期窗口同长就是
	// **同期横向对比**（这一段大家各用多少）；取更长一段（如 90 天）等于拿
	// 同侪的长期水平作参照 —— 平滑掉了同侪自己的短期波动，但那台「一直很
	// 闲」的机器仍然比得出来。规则表达式 `baseline_peer(usage_count[90d])`
	// 里的 90 就是这个参数。
	PeerWindowDays int
	// TrimQuantile 池内离群截尾分位数；0 = 不截尾。
	TrimQuantile float64
	// MinPoolForTrim 参照设备少到多少台就不做截尾；0 = 用缺省值。
	//
	// 为什么要有这道门槛：分位数在样本少的时候没有意义。两台设备的 0.9
	// 分位数落在两台**之间**，截尾等于把正常的那台改成两台的平均 —— 池子
	// 越参照越乱。台数够多时分位数才落在某个真实观测值附近，截尾才是
	// 「把极端值压到池子的上尾」。
	MinPoolForTrim int
	// PeerMinValidDays 参照设备的最少有效采样日；不足则该设备不进参照集。
	PeerMinValidDays int
}

// DefaultPeerOptions 返回同类设备同期基线的默认参数。
func DefaultPeerOptions() PeerOptions {
	return PeerOptions{
		Options:          DefaultOptions(),
		MinPoolSize:      DefaultPeerMinPool,
		TrimQuantile:     DefaultPeerTrimQuantile,
		MinPoolForTrim:   DefaultPeerMinPoolForTrim,
		PeerMinValidDays: DefaultPeerMinValidDays,
	}
}

// PeerDevice 池内一台参照设备的统计。
type PeerDevice struct {
	// AssetNo 权威实体键。
	AssetNo string
	// DailyAvg 该设备在参照窗口内的日均（截尾后参与统计的值）。
	DailyAvg float64
	// RawDailyAvg 截尾前的原始日均。
	RawDailyAvg float64
	// ValidDays 参照窗口内有采样的天数。
	ValidDays int
	// NaturalDays 参照窗口的自然天数。
	NaturalDays int
	// MissingDays 参照窗口内没有采样的天数。
	MissingDays int
	// Trimmed 该设备的值是否被离群截尾改过。
	Trimmed bool
	// TrimmedTo 截尾后的取值（未截尾时为 0）。
	TrimmedTo float64
}

// PeerResult 一台设备的同类设备同期基线结果。
//
// 结论与依据都在这里：池里几台、参照几台、中位数多少、谁被截了尾、
// 哪几台因为 R6 排除没进池 —— 设备科问「这个 11 怎么来的」，
// 答案就在这些字段里。
type PeerResult struct {
	// AssetNo 权威实体键。
	AssetNo string
	// DeviceCode 厂商侧设备编号（回显用）。
	DeviceCode string
	// Algorithm 算法名。
	Algorithm string
	// Metric 指标名。
	Metric string
	// Source 来源标识（空 = 不限）。
	Source string
	// Denominator 日均分母口径。
	Denominator Denominator
	// Threshold 阈值比例。
	Threshold float64
	// EvalTime 评估时点。
	EvalTime time.Time

	// Cohort 本机所属的同类设备池分组键。
	Cohort CohortKey
	// CohortSize 同型号同科室的设备共几台（含被排除的）。
	CohortSize int
	// ExcludedCount 其中被 R6 排除 / 已注销、没进参照集的台数。
	ExcludedCount int
	// PeerCount 可作参照的设备台数（不含本机）。
	PeerCount int
	// DroppedCount 因采样不足没进参照集的台数。
	DroppedCount int
	// Peers 参照设备明细（按日均升序）。
	Peers []PeerDevice

	// TrimQuantile 离群截尾分位数（0 = 未截尾）。
	TrimQuantile float64
	// TrimmedCount 被截尾的设备台数。
	TrimmedCount int
	// TrimSkipped 没有做截尾的原因（空 = 已按分位数截尾）。
	TrimSkipped string
	// PeerWindow 参照设备取数窗口（与 Recent 可以不是同一段）。
	PeerWindow Window

	// BaselineDailyAvg 池内中位数（截尾后的基线日均）。
	BaselineDailyAvg float64
	// ThresholdLine 阈值线 = 基线日均 × 阈值。
	ThresholdLine float64
	// Recent 本机近期窗口统计（与参照同一段窗口）。
	Recent WindowStats
	// RecentAvg 本机近期日均。
	RecentAvg float64

	// Usable 基线能不能用；false 时不得据此出闲置结论。
	Usable bool
	// Reason 不可用或降级的原因（进依据）。
	Reason string
	// ReasonCode 不可用原因的机器可读标识。
	ReasonCode string
	// DataIncomplete 该设备这一期数据不全（池不足、池空、参照没采样）。
	DataIncomplete bool
}

// peerCalc 一次计算的可复用上下文。
type peerCalc struct {
	opts    PeerOptions
	grouped map[string][]ingest.FactRow
	all     []ingest.FactRow
}

// ComputePeer 算一台设备的同类设备同期基线。
//
// facts 是**全部设备**的事实行 —— 参照值来自同池的其他设备，只有本机的事
// 实行算不出同侪参照。
func ComputePeer(facts []ingest.FactRow, target string, opts PeerOptions) PeerResult {
	c := newPeerCalc(facts, opts)
	return c.compute(target)
}

// ComputePeerAll 对事实行里出现过的每台设备分别算同类设备同期基线。
//
// 结果按资产编号升序，同一份输入两次算出来的顺序与数值都一样。
func ComputePeerAll(facts []ingest.FactRow, opts PeerOptions) []PeerResult {
	c := newPeerCalc(facts, opts)
	keys := make([]string, 0, len(c.grouped))
	for k := range c.grouped {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]PeerResult, 0, len(keys))
	for _, k := range keys {
		out = append(out, c.compute(k))
	}
	return out
}

// newPeerCalc 归一参数并把事实行按设备分组。
func newPeerCalc(facts []ingest.FactRow, opts PeerOptions) *peerCalc {
	opts.Options = normalizeOptions(opts.Options)
	if opts.MinPoolSize <= 0 {
		opts.MinPoolSize = DefaultPeerMinPool
	}
	if opts.TrimQuantile < 0 {
		opts.TrimQuantile = 0
	}
	if opts.MinPoolForTrim <= 0 {
		opts.MinPoolForTrim = DefaultPeerMinPoolForTrim
	}
	if opts.PeerMinValidDays <= 0 {
		opts.PeerMinValidDays = DefaultPeerMinValidDays
	}
	grouped := map[string][]ingest.FactRow{}
	for _, f := range facts {
		if opts.Metric != "" && f.Metric != opts.Metric {
			continue
		}
		if opts.Source != "" && f.Source != opts.Source {
			continue
		}
		grouped[f.EntityKey] = append(grouped[f.EntityKey], f)
	}
	// 每组先排序：浮点加法不满足结合律，先加哪一条会改变末位。排序固定了，
	// 两次计算逐位一致。
	for k := range grouped {
		grouped[k] = sortFacts(grouped[k])
	}
	return &peerCalc{opts: opts, grouped: grouped, all: facts}
}

// compute 算一台设备的同类设备同期基线。
func (c *peerCalc) compute(target string) PeerResult {
	opts := c.opts
	res := PeerResult{
		Algorithm:    AlgorithmPeerWindow,
		AssetNo:      target,
		Metric:       opts.Metric,
		Source:       opts.Source,
		Denominator:  opts.Denominator,
		Threshold:    opts.Threshold,
		TrimQuantile: opts.TrimQuantile,
	}

	// 评估时点：没给就取全库最近一条事实的时间。
	evalTime := opts.EvalTime
	if evalTime.IsZero() {
		evalTime = latestTS(c.all)
	}
	res.EvalTime = evalTime

	// 本机归不进任何设备池：台账里查无此机，或型号 / 科室为空。
	key, ok := c.cohortOf(target)
	if !ok {
		res.ReasonCode = ReasonPeerDeviceNotPoolable
		res.DataIncomplete = true
		res.Reason = "同类设备池无法归集：台账里查无此机，或型号 / 科室为空，无法归入同型号同科室的设备池"
		return res
	}
	res.Cohort = key

	// 参照窗口 = 本机的近期窗口：参照与被参照取同一段，横向比。
	recent := RecentWindow(evalTime, opts.WindowDays)
	res.Recent = summarize(recent, c.grouped[target], opts.Options)
	res.RecentAvg = res.Recent.DailyAverage(opts.Denominator)

	// 参照设备的取数窗口：缺省与近期窗口同长；设备科可以另指定一段
	// （如 90 天），拿同侪的长期水平作参照。
	peerWindow := recent
	if opts.PeerWindowDays > 0 && opts.PeerWindowDays != opts.WindowDays {
		peerWindow = RecentWindow(evalTime, opts.PeerWindowDays)
	}
	res.PeerWindow = peerWindow

	members := c.cohortMembers(key)
	res.CohortSize = len(members)
	res.ExcludedCount = c.cohortExcluded(key)

	// 参照设备：同池、去排除、去本机。
	peers := make([]string, 0, len(members))
	for _, m := range members {
		if m == target {
			continue
		}
		if c.cohortExcludedMember(m) {
			continue
		}
		peers = append(peers, m)
	}
	if len(peers) == 0 {
		res.ReasonCode = ReasonPeerPoolEmpty
		res.DataIncomplete = true
		res.Reason = fmt.Sprintf("同类设备池为空：%s 下没有可作参照的设备（本机与 R6 排除的设备都不计入参照）", key)
		return res
	}

	// 池内统计：各参照设备在同一段窗口里的日均。
	type peerVal struct {
		asset string
		avg   float64
		stats WindowStats
	}
	vals := make([]peerVal, 0, len(peers))
	for _, p := range peers {
		st := summarize(peerWindow, c.grouped[p], opts.Options)
		if st.ValidDays < opts.PeerMinValidDays {
			res.DroppedCount++
			continue
		}
		if opts.MinSampleDays > 0 && st.ValidDays < opts.MinSampleDays {
			res.DroppedCount++
			continue
		}
		if opts.MaxGapDays > 0 && st.MaxGapDays > opts.MaxGapDays {
			res.DroppedCount++
			continue
		}
		vals = append(vals, peerVal{asset: p, avg: st.DailyAverage(opts.Denominator), stats: st})
	}
	if len(vals) == 0 {
		res.ReasonCode = ReasonPeerNoSamples
		res.DataIncomplete = true
		res.Reason = fmt.Sprintf("同类设备池内的 %d 台参照设备在窗口 %s 内都没有有效采样，算不出参照值", len(peers), peerWindow)
		return res
	}
	res.PeerCount = len(vals)

	if len(vals) < opts.MinPoolSize {
		res.ReasonCode = ReasonPeerPoolInsufficient
		res.DataIncomplete = true
		res.Reason = fmt.Sprintf("设备池不足：%s 下可作参照的设备只有 %d 台，少于下限 %d 台", key, len(vals), opts.MinPoolSize)
		return res
	}

	// 离群截尾：池里混进一台高频设备时，不让它把参照值抬上去。
	//
	// 参照值取的是中位数，本身已经抗单台高频设备；截尾是把池子的上尾压住，
	// 让参照明细与清单不因一台公共机变成「全科室都很忙」。参照设备台数
	// 少于门槛时不做 —— 那时分位数落在两个观测值之间，截尾会把正常值改坏。
	sort.Slice(vals, func(i, j int) bool {
		if vals[i].avg != vals[j].avg {
			return vals[i].avg < vals[j].avg
		}
		return vals[i].asset < vals[j].asset
	})
	avgs := make([]float64, len(vals))
	for i, v := range vals {
		avgs[i] = v.avg
	}
	cap := 0.0
	switch {
	case opts.TrimQuantile <= 0 || opts.TrimQuantile >= 1:
		res.TrimSkipped = "未启用离群截尾"
	case len(vals) < opts.MinPoolForTrim:
		res.TrimSkipped = fmt.Sprintf("参照设备 %d 台少于截尾下限 %d 台，未做离群截尾", len(vals), opts.MinPoolForTrim)
	default:
		cap = quantile(avgs, opts.TrimQuantile)
	}
	used := make([]float64, len(vals))
	for i, v := range vals {
		pd := PeerDevice{
			AssetNo:     v.asset,
			DailyAvg:    v.avg,
			RawDailyAvg: v.avg,
			ValidDays:   v.stats.ValidDays,
			NaturalDays: v.stats.NaturalDays,
			MissingDays: v.stats.MissingDays,
		}
		if cap > 0 && v.avg > cap {
			pd.Trimmed = true
			pd.TrimmedTo = cap
			pd.DailyAvg = cap
			res.TrimmedCount++
		}
		used[i] = pd.DailyAvg
		res.Peers = append(res.Peers, pd)
	}

	res.BaselineDailyAvg = median(used)
	res.ThresholdLine = res.BaselineDailyAvg * opts.Threshold
	res.Usable = true
	res.Reason = res.basis()
	return res
}

// cohortOf 取设备的分组键。
func (c *peerCalc) cohortOf(assetNo string) (CohortKey, bool) {
	if c.opts.Cohort == nil {
		return CohortKey{}, false
	}
	return c.opts.Cohort.CohortOf(assetNo)
}

// cohortMembers 取分组下的全部成员。
func (c *peerCalc) cohortMembers(key CohortKey) []string {
	if c.opts.Cohort == nil {
		return nil
	}
	return c.opts.Cohort.CohortMembers(key)
}

// cohortExcluded 取分组下被排除的台数。
func (c *peerCalc) cohortExcluded(key CohortKey) int {
	if c.opts.Cohort == nil {
		return 0
	}
	return c.opts.Cohort.CohortExcluded(key)
}

// cohortExcludedMember 判断某台设备是否被排除、不计入参照。
//
// 台账来源的设备池：排除集合由构造时给定。求值器来源的设备池没有单独的
// 排除集合（排除态在进入求值前就过滤掉了），一律按未排除处理。
func (c *peerCalc) cohortExcludedMember(assetNo string) bool {
	lc, ok := c.opts.Cohort.(*LedgerCohorts)
	if !ok || lc == nil {
		return false
	}
	return lc.excluded[assetNo]
}

// basis 拼一句依据：参照池是谁、几台、中位数多少、谁被截了尾。
func (r PeerResult) basis() string {
	var b strings.Builder
	b.WriteString("同类设备同期基线 ")
	fmt.Fprintf(&b, "%.4g", r.BaselineDailyAvg)
	b.WriteString("（")
	b.WriteString(r.Cohort.String())
	fmt.Fprintf(&b, "，同池 %d 台", r.CohortSize)
	fmt.Fprintf(&b, "，参照 %d 台", r.PeerCount)
	if r.ExcludedCount > 0 {
		fmt.Fprintf(&b, "，R6 排除 %d 台未进池", r.ExcludedCount)
	}
	if r.DroppedCount > 0 {
		fmt.Fprintf(&b, "，采样不足 %d 台未进池", r.DroppedCount)
	}
	if r.TrimmedCount > 0 {
		fmt.Fprintf(&b, "，按 %.2g 分位数截尾 %d 台", r.TrimQuantile, r.TrimmedCount)
	}
	if r.TrimSkipped != "" {
		b.WriteString("，")
		b.WriteString(r.TrimSkipped)
	}
	b.WriteString("，本机窗口 ")
	b.WriteString(r.Recent.Window.String())
	b.WriteString("，参照窗口 ")
	b.WriteString(r.PeerWindow.String())
	if r.PeerWindow == r.Recent.Window {
		b.WriteString("（与本机取同一段，横向对比）")
	}
	b.WriteString("）")
	return b.String()
}

// Basis 返回这条基线的依据句（可直接写进证据链）。
func (r PeerResult) Basis() string {
	if !r.Usable {
		return "基线不可用：" + r.Reason
	}
	return r.basis()
}

// median 取中位数（偶数个取中间两个的平均）。
//
// 中位数而不是平均值：一台高频设备能把平均值抬上去，中位数抬不动 ——
// 参照系被一台机器拖着走，结论就跟着漂。
func median(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	n := len(sorted)
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}

// quantile 取分位数（线性插值）。
//
// q 取 (0,1)：0.9 表示「百分之九十分位」。sorted 必须已升序。
func quantile(sorted []float64, q float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 {
		return sorted[0]
	}
	if q <= 0 {
		return sorted[0]
	}
	if q >= 1 {
		return sorted[n-1]
	}
	pos := q * float64(n-1)
	lo := int(pos)
	hi := lo + 1
	if hi >= n {
		return sorted[n-1]
	}
	frac := pos - float64(lo)
	return sorted[lo] + frac*(sorted[hi]-sorted[lo])
}
