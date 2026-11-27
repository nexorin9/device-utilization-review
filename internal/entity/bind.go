package entity

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"device-utilization-review/internal/ingest"
)

// BindStatus 绑定结果状态。
type BindStatus string

const (
	// BindResolved 绑定到唯一一台台账设备。
	BindResolved BindStatus = "resolved"
	// BindAmbiguous 命中多条候选，人工裁决前不并入任何设备。
	BindAmbiguous BindStatus = "ambiguous"
	// BindUnbound 命中 0 条，该行数据不并入任何设备（拒收并计数）。
	BindUnbound BindStatus = "unbound"
	// BindInvalid 命中了设备，但该设备已注销 —— 映射失效，不并入任何设备。
	//
	// 与拒收分开记：拒收是「没找到对应机器」，无效是「找到了，但那台机器
	// 已经报废 / 注销」，两者的处置不一样（一个要补映射，一个要停用采集）。
	BindInvalid BindStatus = "invalid"
)

// 绑定来源，写进审计链字段 entity_binding_source。
//
// 审计链里要能分别回答三件事：编号本来就对得上（asset_no_exact）、
// 靠别名或院内编码对上的（device_alias）、靠人维护的显式映射表对上的
// （explicit_mapping）、还是人工在待绑定区点确认的（manual_confirm）。
const (
	SourceAssetNoExact    = "asset_no_exact"   // 厂商编号与台账 asset_no 完全一致
	SourceDeviceAlias     = "device_alias"     // 规则匹配命中台账登记的厂商别名 / 院内编码
	SourceExplicitMapping = "explicit_mapping" // 命中信息科维护的显式映射表
	SourceManual          = "manual_confirm"   // 人工在待绑定区 / 歧义队列确认
)

// 候选的命中路径。歧义队列里要让人看懂「这台为什么在候选里」。
const (
	MatchAssetNo       = "asset_no"         // 编号与台账 asset_no 完全一致
	MatchExplicit      = "explicit_mapping" // 命中信息科维护的显式映射表
	MatchAlias         = "device_alias"     // 命中台账登记的厂商别名
	MatchManual        = "manual"           // 人工裁决 / 人工确认
	MatchSecondaryDims = "secondary_dims"   // 二级归并键的维度候选
)

// Candidate 一个绑定候选及其理由。
//
// 理由不是装饰：界面上要让人看懂「这台为什么像、差在哪」，审计链里也要
// 记下当时为什么把这台放进候选。
type Candidate struct {
	// Asset 候选台账设备。
	Asset Asset
	// Reason 人话理由：这台为什么进候选。
	Reason string
	// MatchedBy 命中路径（asset_no / explicit_mapping / device_alias / manual / secondary_dims）。
	MatchedBy string
}

// Binding 一条厂商设备编号的绑定结果。
type Binding struct {
	VendorCode string
	AssetNo    string
	Status     BindStatus
	Source     string
	// Candidates 候选台账设备，连同候选理由。歧义时全部候选都留着。
	Candidates []Candidate
	// BoundAt 绑定时点。自动绑定是本轮评估时点，人工绑定是确认时点。
	BoundAt time.Time
	// Reason 无效绑定 / 拒收的原因，一句话说明为什么没绑上。
	Reason string
}

// ManualBinding 一条人工确认记录。
type ManualBinding struct {
	VendorCode string
	AssetNo    string
	By         string // 确认人
	At         time.Time
}

// BinderOptions 绑定器的可调参数。
type BinderOptions struct {
	// Mapping 显式映射表（可为 nil）。
	Mapping *Mapping
	// Catalog 厂商设备名录（可为 nil；没有名录时待绑定区给不出候选）。
	Catalog *Catalog
	// Now 取「当前时间」，用于绑定时点；测试可注入固定时间。
	Now func() time.Time
	// CandidateLimit 待绑定区候选设备数上限（<=0 用默认值）。
	CandidateLimit int
	// MaxPendingRowRefs 每条待绑定条目最多保留的原始行引用数（<=0 用默认值）。
	MaxPendingRowRefs int
	// Secondary 二级归并键的参数（证据门槛、候选上限、UDI 分段长度）。
	Secondary SecondaryOptions
	// Adjudications 历史裁决记录（重启后仍然生效的人工决定）。
	Adjudications []Adjudication
}

// 默认值：候选给 5 台就够人挑了；行引用留 20 条，够点回原始流水。
const (
	defaultCandidateLimit = 5
	defaultMaxPendingRefs = 20
)

// Binder 依据资产台账做实体键绑定。
type Binder struct {
	ledger    *Ledger
	mapping   *Mapping
	catalog   *Catalog
	manual    map[string]ManualBinding
	now       func() time.Time
	limit     int
	maxRefs   int
	secondary SecondaryOptions
	// queue 本轮评估的歧义队列（每轮 BuildFacts 重建）。
	queue *AmbiguityQueue
	// rejects 本轮评估的拒收计数。
	rejects *RejectCounter
	// adjudications 全部裁决记录（审计链，跨轮累积）。
	adjudications []Adjudication
}

// NewBinder 基于台账建立绑定器。
func NewBinder(l *Ledger) *Binder { return NewBinderWith(l, BinderOptions{}) }

// NewBinderWith 带显式映射表与厂商名录建立绑定器。
func NewBinderWith(l *Ledger, opts BinderOptions) *Binder {
	limit := opts.CandidateLimit
	if limit <= 0 {
		limit = defaultCandidateLimit
	}
	maxRefs := opts.MaxPendingRowRefs
	if maxRefs <= 0 {
		maxRefs = defaultMaxPendingRefs
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	b := &Binder{
		ledger:    l,
		mapping:   opts.Mapping,
		catalog:   opts.Catalog,
		manual:    map[string]ManualBinding{},
		now:       now,
		limit:     limit,
		maxRefs:   maxRefs,
		secondary: opts.Secondary,
		queue:     NewAmbiguityQueue(maxRefs),
		rejects:   NewRejectCounter(),
	}
	// 历史裁决：人工拍过板的事实在重启后仍然生效 —— 否则每次重启都要
	// 把同样的歧义再裁决一遍，裁决记录也就失去意义了。
	for _, adj := range opts.Adjudications {
		if strings.TrimSpace(adj.VendorCode) == "" || strings.TrimSpace(adj.AssetNo) == "" {
			continue
		}
		b.adjudications = append(b.adjudications, adj)
		b.manual[adj.VendorCode] = ManualBinding{
			VendorCode: adj.VendorCode, AssetNo: adj.AssetNo, By: adj.By, At: adj.At,
		}
	}
	return b
}

// Bind 对一个厂商侧设备编号做一级绑定。
//
// 四条路，按确定性从高到低：
// ① 人工确认过 —— 人已经拍过板，直接用；
// ② 与台账 asset_no 完全一致；
// ③ 命中显式映射表（信息科维护的对照表）；
// ④ 规则匹配台账登记的厂商别名 / 院内编码（归一化后比对）。
//
// 四条都不中 → 拒收并进待绑定区；命中多条 → 歧义队列；唯一命中但那台设备
// 已注销 → 无效绑定。
func (b *Binder) Bind(vendorCode string) Binding {
	code := strings.TrimSpace(vendorCode)
	if code == "" {
		return Binding{VendorCode: code, Status: BindUnbound, Reason: "厂商侧没有设备编号"}
	}

	// ① 人工确认优先：人已经拍过板的，不再被规则改回去。
	if m, ok := b.manual[code]; ok {
		if asset, ok := b.ledger.Asset(m.AssetNo); ok {
			return Binding{
				VendorCode: code, AssetNo: asset.AssetNo, Status: BindResolved,
				Source: SourceManual, BoundAt: m.At,
				Candidates: []Candidate{{
					Asset:     asset,
					MatchedBy: MatchManual,
					Reason:    "人工确认（" + m.By + "）",
				}},
				Reason: "人工确认（" + m.By + "）",
			}
		}
	}

	// ② 台账 asset_no 完全一致。
	if asset, ok := b.ledger.Asset(code); ok {
		return b.resolvedOrInvalid(code, asset, SourceAssetNoExact, []Candidate{{
			Asset:     asset,
			MatchedBy: MatchAssetNo,
			Reason:    "厂商编号与台账资产编号完全一致",
		}})
	}

	// ③ 显式映射表。
	if entry, ok := b.mapping.Lookup(code); ok {
		asset, ok := b.ledger.Asset(entry.AssetNo)
		if !ok {
			return Binding{
				VendorCode: code, Status: BindUnbound,
				Reason: "显式映射表指向的资产编号 " + entry.AssetNo + " 不在台账中",
			}
		}
		return b.resolvedOrInvalid(code, asset, SourceExplicitMapping, []Candidate{{
			Asset:     asset,
			MatchedBy: MatchExplicit,
			Reason:    "命中信息科维护的显式映射表",
		}})
	}

	// ④ 规则匹配：台账登记的厂商别名 / 院内编码。
	candidates := b.aliasCandidates(code)
	switch len(candidates) {
	case 0:
		return Binding{
			VendorCode: code, Status: BindUnbound,
			Reason: "台账别名与显式映射表里都没有这个厂商编号",
		}
	case 1:
		return b.resolvedOrInvalid(code, candidates[0].Asset, SourceDeviceAlias, candidates)
	default:
		return Binding{
			VendorCode: code, Status: BindAmbiguous, Candidates: candidates,
			Reason: "同一个厂商编号命中 " + itoa(len(candidates)) + " 台台账设备，必须人工裁决，绝不就近合并",
		}
	}
}

// aliasCandidates 按台账别名索引给候选，每个候选带上命中的别名与理由。
func (b *Binder) aliasCandidates(code string) []Candidate {
	hits := b.ledger.byAliasNorm[normalizeCode(code)]
	out := make([]Candidate, 0, len(hits))
	for _, h := range hits {
		out = append(out, Candidate{
			Asset:     h.Asset,
			MatchedBy: MatchAlias,
			Reason:    "台账别名「" + h.Alias + "」命中（编号归一后与厂商编号一致）",
		})
	}
	return out
}

// resolvedOrInvalid 唯一命中时的收口：目标设备已注销则判无效绑定。
//
// 命中多台时不在这儿剔除已注销的候选 —— 「一个编号对应两台机器，其中一台
// 已报废」本身就是歧义的重要信号，剔除掉等于替人做了决定。
func (b *Binder) resolvedOrInvalid(code string, asset Asset, source string, candidates []Candidate) Binding {
	if b.retired(asset) {
		return Binding{
			VendorCode: code, AssetNo: asset.AssetNo, Status: BindInvalid, Source: source,
			Reason: "命中的设备已注销（台账状态 " + asset.Status + "），映射失效",
		}
	}
	return Binding{
		VendorCode: code, AssetNo: asset.AssetNo, Status: BindResolved, Source: source,
		BoundAt: b.nowFn(), Candidates: candidates,
	}
}

// retired 判断台账里的设备是否已注销。
//
// 只认明确注销的：报废 / 注销 / 退网。返修、调拨是「暂时不用」，不是注销 ——
// 它们在 R6 排除态里处理（规则层），不在实体键这一层拦。
//
// 口径与绑定率分母共用 retiredAsset —— 一处判断，两处引用；「什么算已注销」
// 的取值表在 internal/entity/status.go，与 R6 排除态同源。
func (b *Binder) retired(a Asset) bool {
	return retiredAsset(a)
}

func (b *Binder) nowFn() time.Time {
	if b.now == nil {
		return time.Now()
	}
	return b.now()
}

// ConfirmBinding 人工确认绑定：把厂商侧设备编号绑到指定台账设备。
//
// 这是待绑定区的「一键确认」入口，也是歧义裁决的落点（裁决人 + 裁决时点
// 随绑定记录一起进审计链）。人工确认过的编号优先级最高，之后不再被规则
// 改回去。
func (b *Binder) ConfirmBinding(vendorCode, assetNo, by string) (Binding, error) {
	code := strings.TrimSpace(vendorCode)
	if code == "" {
		return Binding{}, errors.New("厂商侧设备编号不能为空")
	}
	no := strings.TrimSpace(assetNo)
	asset, ok := b.ledger.Asset(no)
	if !ok {
		return Binding{}, fmt.Errorf("台账里没有资产编号 %s", no)
	}
	if b.retired(asset) {
		return Binding{}, fmt.Errorf("资产 %s 已注销（台账状态 %s），不能作为绑定目标", asset.AssetNo, asset.Status)
	}
	at := b.nowFn()
	b.manual[code] = ManualBinding{VendorCode: code, AssetNo: asset.AssetNo, By: by, At: at}
	return Binding{
		VendorCode: code, AssetNo: asset.AssetNo, Status: BindResolved, Source: SourceManual,
		BoundAt: at, Candidates: []Candidate{{
			Asset:     asset,
			MatchedBy: MatchManual,
			Reason:    "人工确认（" + by + "）",
		}},
		Reason: "人工确认（" + by + "）",
	}, nil
}

// ManualConfirmations 返回已有人工确认的绑定记录（审计链用）。
func (b *Binder) ManualConfirmations() []ManualBinding {
	out := make([]ManualBinding, 0, len(b.manual))
	for _, m := range b.manual {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].VendorCode < out[j].VendorCode })
	return out
}

// Adjudicate 人工裁决歧义：选定一台设备后，该厂商编号的歧义行并入它。
//
// 这是歧义队列的裁决入口，返回三样东西：
//
//	裁决记录（裁决人 + 裁决时间 + 证据行）—— 进审计链；
//	本次真正并入的事实行 —— 交给调用方并入主路径；
//	错误 —— 裁决到已注销设备、台账里没有这台设备、或重复裁决到别的设备。
//
// 幂等：同一条歧义行被重复裁决只生效一次。第二次调用返回既有裁决记录，
// 事实行为空（不重复并入）；裁决到别的设备报 ErrAdjudicationConflict ——
// 改判要走显式的改判流程，不靠重复点击。
//
// 裁决之后，这个编号在后续评估里按人工确认绑定处理（绑定来源
// manual_confirm），因此重新计算的判定结果里这批流水已经在设备名下了 ——
// 裁决后的结论可回溯到裁决记录。
func (b *Binder) Adjudicate(vendorCode, assetNo, by, note string) (Adjudication, []ingest.FactRow, error) {
	code := strings.TrimSpace(vendorCode)
	no := strings.TrimSpace(assetNo)
	if code == "" {
		return Adjudication{}, nil, errors.New("厂商侧设备编号不能为空")
	}
	if strings.TrimSpace(by) == "" {
		return Adjudication{}, nil, errors.New("裁决人不能为空：裁决必须能追到人")
	}
	// 已有裁决：同设备幂等返回，异设备报冲突。
	if adj, ok := b.adjudicationOf(code); ok {
		if adj.AssetNo != no {
			return adj, nil, fmt.Errorf("%w：%s 已裁决到 %s", ErrAdjudicationConflict, code, adj.AssetNo)
		}
		applied := adj
		applied.AlreadyApplied = true
		return applied, nil, nil
	}
	asset, ok := b.ledger.Asset(no)
	if !ok {
		return Adjudication{}, nil, fmt.Errorf("台账里没有资产编号 %s", no)
	}
	if b.retired(asset) {
		return Adjudication{}, nil, fmt.Errorf("资产 %s 已注销（台账状态 %s），不能作为裁决目标",
			asset.AssetNo, asset.Status)
	}
	adj, facts, err := b.queue.Adjudicate(code, no, by, note, b.nowFn())
	if err != nil {
		return Adjudication{}, nil, err
	}
	adj.AssetName = asset.Name
	b.queue.setAdjudication(adj)
	// 人工裁决等同人工确认绑定：之后这批流水直接并入该设备。
	b.manual[code] = ManualBinding{VendorCode: code, AssetNo: no, By: by, At: adj.At}
	b.adjudications = append(b.adjudications, adj)
	return adj, facts, nil
}

// adjudicationOf 取某个厂商编号的裁决记录。
func (b *Binder) adjudicationOf(code string) (Adjudication, bool) {
	for _, adj := range b.adjudications {
		if adj.VendorCode == code {
			return adj, true
		}
	}
	return Adjudication{}, false
}

// Adjudications 返回全部裁决记录（审计链用，按裁决时间排序）。
func (b *Binder) Adjudications() []Adjudication {
	out := append([]Adjudication(nil), b.adjudications...)
	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.Before(out[j].At)
		}
		return out[i].VendorCode < out[j].VendorCode
	})
	return out
}

// AmbiguityQueue 返回本轮评估的歧义队列。
func (b *Binder) AmbiguityQueue() *AmbiguityQueue { return b.queue }

// RejectCounter 返回本轮评估的拒收计数。
func (b *Binder) RejectCounter() *RejectCounter { return b.rejects }

// BindStats 绑定过程的计数口径。
type BindStats struct {
	Bound         int // 成功绑定的行数
	Unbound       int // 拒收行数（命中 0 条）
	Ambiguous     int // 歧义行数（命中 ≥2 条，待人工裁决）
	Invalid       int // 无效绑定行数（命中的设备已注销）
	UnmappedItem  int // 指标码未登记、未进规则算子的行数
	BoundDevices  int // 绑定成功的设备台数
	PendingRows   int // 待绑定区里的行数（拒收行的一部分）
	PendingCodes  int // 待绑定区里的厂商编号数
	RejectedCodes []string
}

// AmbiguousRow 一条待人工裁决的歧义行。
type AmbiguousRow struct {
	Row     ingest.RawRow
	Binding Binding
}

// InvalidRow 一条无效绑定行：命中的设备已注销。
type InvalidRow struct {
	Row     ingest.RawRow
	Binding Binding
}

// PendingEntry 待绑定区的一条待确认条目（按厂商侧设备编号聚合）。
//
// 同一个厂商编号可能带进来几百行流水 —— 待绑定区按编号聚合成一条，
// 底下挂着这批流水的原始行引用，界面上一次确认就能把这批流水全接上。
type PendingEntry struct {
	VendorCode string
	// Dims 名录里登记的设备属性（没有名录时为空）。
	Dims VendorDims
	// Candidates 候选台账设备，按匹配度排序（分高在前）。
	Candidates []PendingCandidate
	// RowRefs 原始行引用（证据锚点，可点回原始流水）。
	RowRefs []ingest.RowRef
	// RowCount 这批流水的总行数（可能大于 len(RowRefs)）。
	RowCount int
	// RowRefsTruncated 行引用是否被截断（超出上限时为 true）。
	RowRefsTruncated bool
	// Reason 为什么进待绑定区。
	Reason string
	// FirstSeen 首次见到这个编号的时点。
	FirstSeen time.Time
	// Resolution 二级归并的结论形态（unique_triple / ambiguous_triple /
	// candidates_only / insufficient_evidence）。
	Resolution string
	// ResolutionReason 一句话说明这个结论怎么来的。
	ResolutionReason string
	// TripleHits 三元组全中的台账设备（资产编号）；命中多台时必须人工裁决。
	TripleHits []string
	// ExcludedCandidates 因 UDI 与台账不符被排除的候选及原因（不静默丢）。
	ExcludedCandidates []SecondaryExclusion
}

// BindingRecord 一条事实行的绑定来源记录。
//
// 审计链字段 entity_binding_source 与绑定时点从这里取 —— 每条事实行都能
// 回答「这条流水是怎么绑到这台设备上的」。
type BindingRecord struct {
	VendorCode string
	AssetNo    string
	Source     string
	BoundAt    time.Time
	RowRef     ingest.RowRef
}

// BuildResult 绑定与事实行构建的产出。
type BuildResult struct {
	Facts     []ingest.FactRow
	Stats     BindStats
	Ambiguous []AmbiguousRow
	Invalid   []InvalidRow
	// Pending 待绑定区条目（按厂商编号聚合，候选按匹配度排序）。
	Pending []PendingEntry
	// Bindings 每条已绑定事实行的绑定来源与时点。
	Bindings []BindingRecord
	// CodesByAsset 台账设备 → 命中它的厂商侧设备编号（判定结果回显用）。
	CodesByAsset map[string][]string
	// Queue 本轮歧义队列（按厂商编号聚合，带全部候选与候选理由）。
	Queue *AmbiguityQueue
	// Rejects 本轮拒收计数（按来源与设备键分组，可按时间窗聚合）。
	Rejects *RejectCounter
	// Outcomes 每行流水的绑定结局（成功 / 歧义 / 拒收 / 无效），带事实时间。
	//
	// 绑定率从这里算：它要按事实时间做窗口聚合，也要按来源与设备键拆分，
	// 所以每行都得记住自己落在哪一类、来自哪个来源、什么时候发生。
	// 解析不出来的脏行不在其中 —— 它们没进绑定环节。
	Outcomes []RowOutcome
}

// BuildFacts 把归一后的原始行绑定到台账实体并转成统一事实行。
//
// 命中 0 条的行不并入任何设备（拒收计数），但**不丢弃**：它进待绑定区，
// 带着原始行引用与候选，等人在界面上确认。绑定失败不是异常，是要人处理的
// 业务状态。
//
// 命中 ≥2 条的行进歧义队列，人工确认前同样不并入 —— 不做就近合并。
func (b *Binder) BuildFacts(rows []ingest.RawRow) BuildResult {
	// 每轮评估重建队列与拒收计数：它们是「这一轮」的快照，不是跨轮累积。
	// 跨轮累积的是裁决记录与人工绑定 —— 那些是院内事实，重启后仍然生效。
	b.queue = NewAmbiguityQueue(b.maxRefs)
	b.rejects = NewRejectCounter()

	res := BuildResult{
		CodesByAsset: map[string][]string{},
		Queue:        b.queue,
		Rejects:      b.rejects,
	}
	boundDevices := map[string]bool{}
	rejected := map[string]bool{}
	pendingByCode := map[string]*PendingEntry{}
	var pendingOrder []string

	for _, row := range rows {
		// 行的解析口径与接入层共用同一份实现（ingest.ParseFactRow），
		// 三条入站形态与这里不会各写一套。
		fact, skip := ingest.ParseFactRow(row)
		if skip != nil {
			if skip.Kind == ingest.SkipUnmappedMetric {
				res.Stats.UnmappedItem++
			}
			continue
		}
		code := fact.EntityKey
		binding := b.Bind(code)
		switch binding.Status {
		case BindAmbiguous:
			res.Stats.Ambiguous++
			res.Ambiguous = append(res.Ambiguous, AmbiguousRow{Row: row, Binding: binding})
			res.Outcomes = append(res.Outcomes, RowOutcome{
				Class: ClassAmbiguous, Source: row.Source, VendorCode: code,
				TS: fact.TS, RowRef: fact.RowRef,
			})
			// 歧义队列：全部候选连同候选理由都留着，人来挑。
			b.queue.Add(code, row, binding.Candidates, binding.Reason, b.nowFn())
			continue
		case BindInvalid:
			res.Stats.Invalid++
			res.Invalid = append(res.Invalid, InvalidRow{Row: row, Binding: binding})
			res.Outcomes = append(res.Outcomes, RowOutcome{
				Class: ClassInvalid, Source: row.Source, VendorCode: code,
				AssetNo: binding.AssetNo, BindSource: binding.Source,
				TS: fact.TS, RowRef: fact.RowRef,
			})
			continue
		case BindUnbound:
			res.Stats.Unbound++
			rejected[code] = true
			res.Outcomes = append(res.Outcomes, RowOutcome{
				Class: ClassRejected, Source: row.Source, VendorCode: code,
				TS: fact.TS, RowRef: fact.RowRef,
			})
			// 拒收计数：按（来源, 厂商编号）分组，时间戳取流水事实时间 ——
			// 厂商补传旧数据时，时间窗要落在流水发生的那一段。
			b.rejects.Add(row.Source, code, fact.TS, binding.Reason)
			b.addPending(pendingByCode, &pendingOrder, row, code, binding)
			continue
		}
		res.Stats.Bound++
		res.Outcomes = append(res.Outcomes, RowOutcome{
			Class: ClassBound, Source: row.Source, VendorCode: code,
			AssetNo: binding.AssetNo, BindSource: binding.Source,
			TS: fact.TS, RowRef: fact.RowRef,
		})
		boundDevices[binding.AssetNo] = true
		res.CodesByAsset[binding.AssetNo] = append(res.CodesByAsset[binding.AssetNo], code)
		res.Bindings = append(res.Bindings, BindingRecord{
			VendorCode: code, AssetNo: binding.AssetNo, Source: binding.Source,
			BoundAt: binding.BoundAt, RowRef: fact.RowRef,
		})
		fact.EntityKey = binding.AssetNo
		res.Facts = append(res.Facts, fact)
	}

	for _, code := range pendingOrder {
		entry := pendingByCode[code]
		cands, sec := matchCandidates(entry.Dims, b.ledger.Assets(), b.limit, b.secondary)
		entry.Candidates = cands
		entry.Resolution = sec.Resolution
		entry.ResolutionReason = sec.Reason
		entry.TripleHits = assetNoSlice(sec.TripleHits)
		entry.ExcludedCandidates = sec.Excluded
		res.Pending = append(res.Pending, *entry)
		res.Stats.PendingCodes++
		res.Stats.PendingRows += entry.RowCount
	}
	res.Stats.BoundDevices = len(boundDevices)
	for code := range rejected {
		res.Stats.RejectedCodes = append(res.Stats.RejectedCodes, code)
	}
	return res
}

// addPending 把一行收进待绑定区（按厂商编号聚合）。
func (b *Binder) addPending(byCode map[string]*PendingEntry, order *[]string,
	row ingest.RawRow, code string, binding Binding) {

	entry, ok := byCode[code]
	if !ok {
		dims := VendorDims{}
		if dev, ok := b.catalog.Lookup(code); ok {
			dims = dev.Dims
		}
		entry = &PendingEntry{
			VendorCode: code,
			Dims:       dims,
			Reason:     binding.Reason,
			FirstSeen:  b.nowFn(),
		}
		byCode[code] = entry
		*order = append(*order, code)
	}
	entry.RowCount++
	if len(entry.RowRefs) < b.maxRefs {
		entry.RowRefs = append(entry.RowRefs,
			ingest.RowRef{Source: row.Source, Line: row.Line, RawLine: row.RawLine})
	} else {
		entry.RowRefsTruncated = true
	}
}
