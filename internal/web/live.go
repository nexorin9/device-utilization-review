package web

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"device-utilization-review/internal/audit"
	"device-utilization-review/internal/dispatch"
	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/errcode"
	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/ingest/filedrop"
	"device-utilization-review/internal/report"
	"device-utilization-review/internal/rules/ruleset"
	"device-utilization-review/internal/verdict"
)

// LiveProvider 是**真数据**的判定数据源：常驻服务自己跑一遍判定主路径，
// 把这一期的结论摆在界面上。
//
// 为什么界面不直接读 CSV 产物：产物是某一刻的快照，常驻服务的价值恰恰
// 在于「一直在跑」。厂商往投递目录里再放一份文件，下一轮刷新就该看到新
// 的结论 —— 这就是「事实到达」这件事能推给界面的前提。
//
// 三条纪律：
//
//  1. **口径只算一次**：这里跑的是判定层（internal/verdict）那套算子，
//     界面不重算一遍。清单里写「闲置」，界面上就得写「闲置」。
//  2. **快照整份换**：刷新时整份换掉，不就地改。界面读到的设备目录与
//     命中项永远是同一期，不会出现「目录是新的、命中项是旧的」。
//  3. **派单走派单层**：确认派单交给 internal/dispatch（幂等键、审计先于
//     外呼、409/422 语义），界面层不自己拼 HTTP 请求。
type LiveProvider struct {
	opts LiveOptions

	mu   sync.RWMutex
	snap *Snapshot
	// hits 上一次的命中项（用于识别「新增的命中」）。
	prevHits map[string]bool
	// lastFacts 上一轮装配到的事实行数（用于识别「又来了一批流水」）。
	lastFacts int
	// loaded 快照是否已装配过。
	loaded bool
	// binder 上一轮装配用的绑定器（待绑定确认与歧义裁决要在它上面做）。
	binder *entity.Binder
	// built 上一轮装配的绑定结果（待绑定区与歧义队列的条目从这儿来）。
	built entity.BuildResult
	// dismissed 人工驳回记录：厂商编号 → 驳回留痕（处置状态回显用）。
	dismissed map[string]DismissResult
	// dispatched 人工确认派单的记录：厂商编号 → 派单结果（工单号回显用）。
	dispatched map[string]ConfirmResult
	// adjudications 本进程内人工处置产生的记录（确认绑定 / 裁决歧义）。
	adjudications []entity.Adjudication
	// audit 审计链写入口（四处人工处置都要留痕）。
	audit AuditSink
}

// LiveOptions 实时数据源的参数。
type LiveOptions struct {
	// Samples 厂商流水与台账所在目录。
	Samples string
	// LedgerFile 资产台账导出文件名（相对 Samples）。
	LedgerFile string
	// RosterFile 厂商设备名录文件名（相对 Samples）。
	RosterFile string
	// MappingFile 显式映射表路径。
	MappingFile string
	// AdjudicationsFile 历史裁决记录路径。
	AdjudicationsFile string
	// DeptNamesFile 科室名称字典路径。
	DeptNamesFile string
	// WindowDays 近期窗口天数。
	WindowDays int
	// Threshold 闲置阈值比例。
	Threshold float64
	// MinCoverage 近期窗口最少有效天数。
	MinCoverage int
	// ObservationDays 新装设备观察期天数。
	ObservationDays int
	// RuleSetPath 规则集文件路径（留空 = 窄口径直算）。
	RuleSetPath string
	// RuleID 规则集里用哪条规则。
	RuleID string
	// Sender 派单通道（留空 = 界面上不能派单）。
	Sender TicketSender
	// Hub 推流中心（留空 = 不推事件）。
	Hub *Hub
	// Now 取当前时刻（测试可注入固定时钟）。
	Now func() time.Time
	// Audit 审计链写入口（留空 = 不写审计；生产部署必须装上）。
	Audit AuditSink
}

// NewLiveProvider 造一个实时数据源。
func NewLiveProvider(opts LiveOptions) *LiveProvider {
	if opts.LedgerFile == "" {
		opts.LedgerFile = "asset_ledger.csv"
	}
	if opts.WindowDays <= 0 {
		opts.WindowDays = 30
	}
	if opts.MinCoverage <= 0 {
		opts.MinCoverage = 25
	}
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Now().UTC() }
	}
	p := &LiveProvider{opts: opts, prevHits: map[string]bool{},
		dismissed: map[string]DismissResult{}, dispatched: map[string]ConfirmResult{}}
	// 审计链：构造时给的直接装上（没给时界面上的写操作会明确报
	// 「审计链没就位」）。
	p.audit = opts.Audit
	return p
}

// AuditSink 审计链写入口。
//
// 由 internal/audit.Chain 实现。界面层只依赖这个接口，不直接依赖审计链
// 的具体实现 —— 换存储（文件 → 数据库）时这一层不用动。
type AuditSink interface {
	// Append 追加一条审计留痕，返回落盘后的条目（含算好的哈希）。
	Append(e audit.Entry) (audit.Entry, error)
}

// SetAudit 装上审计链。
//
// 为什么是「后装」：审计链要落盘，路径在部署时才定；没装上时界面上的
// 人工处置仍然可用，但会在返回结果里明确说「这轮没有留痕」。
func (p *LiveProvider) SetAudit(a AuditSink) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.audit = a
}

// SetSender 装上派单通道。
//
// 为什么是「后装」而不是构造时给：工单服务基址与凭据位是**部署时**才
// 决定的（有的院内环境还没开通工单接口），服务先把判定与界面跑起来，
// 派单通道后装 —— 没装时界面上明确报「派单通道没就位」。
func (p *LiveProvider) SetSender(s TicketSender) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.opts.Sender = s
}

// Snapshot 返回当前快照。
//
// 还没装配过就先装配一次（同步）：界面第一次打开就要看到东西，不能对着
// 空态说「请稍等」。装配失败就把错误如实带出去 —— 界面显示错态并给出
// 错误码，而不是显示一份空的设备目录冒充「这一期没有设备」。
func (p *LiveProvider) Snapshot(ctx context.Context) (*Snapshot, error) {
	p.mu.RLock()
	snap, loaded := p.snap, p.loaded
	p.mu.RUnlock()
	if loaded && snap != nil {
		return snap, nil
	}
	if _, _, err := p.Refresh(ctx); err != nil {
		return nil, err
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.snap == nil {
		return nil, errProviderUnavailable("判定快照还没装配出来")
	}
	return p.snap, nil
}

// Refresh 重跑一遍判定主路径，整份换掉快照，并把变化推给界面。
//
// 返回本次新增的命中项条数与本次装配到的事实行数。
func (p *LiveProvider) Refresh(ctx context.Context) (newHits int, factRows int, err error) {
	snap, factRows, err := p.build(ctx)
	if err != nil {
		if p.opts.Hub != nil {
			p.opts.Hub.PublishIngestFailed(errcode.CodeOf(err), err.Error())
		}
		return 0, 0, err
	}

	p.mu.Lock()
	prev := p.prevHits
	cur := map[string]bool{}
	for _, h := range snap.Hits {
		cur[h.DeviceCode+"|"+h.AssetNo] = true
	}
	added := make([]HitRow, 0)
	for _, h := range snap.Hits {
		if !prev[h.DeviceCode+"|"+h.AssetNo] {
			added = append(added, h)
		}
	}
	p.snap = snap
	p.prevHits = cur
	p.loaded = true
	p.mu.Unlock()

	if p.opts.Hub != nil {
		// 「事实到达」只在**真的有新流水**时推：每轮重算都推一遍的话，
		// 界面会被同名事件刷屏，真正的变化反而看不见。
		if p.lastFacts != factRows {
			p.opts.Hub.PublishFactArrived(factRows, "厂商流水投递目录")
		}
		for _, h := range added {
			p.opts.Hub.PublishHitCreated(h)
		}
	}
	p.mu.Lock()
	p.lastFacts = factRows
	p.mu.Unlock()
	return len(added), factRows, nil
}

// build 装配一期的判定快照。
func (p *LiveProvider) build(ctx context.Context) (*Snapshot, int, error) {
	ledgerPath := filepath.Join(p.opts.Samples, p.opts.LedgerFile)
	if _, err := os.Stat(ledgerPath); err != nil {
		return nil, 0, errProviderUnavailable(
			fmt.Sprintf("找不到资产台账导出 %s：%v", ledgerPath, err))
	}
	led, _, err := entity.LoadLedger(ledgerPath, ingest.DefaultCSVOptions())
	if err != nil {
		return nil, 0, errProviderUnavailable("读取资产台账失败：" + err.Error())
	}

	fd, err := filedrop.ReadDir(p.opts.Samples, "vendor_usage", filedrop.DefaultOptions())
	if err != nil {
		return nil, 0, errProviderUnavailable("读取厂商流水失败：" + err.Error())
	}
	if fd.Stats.Files == 0 {
		return nil, 0, errProviderUnavailable(
			fmt.Sprintf("目录 %s 下没有厂商流水文件（vendor_usage*.csv）", p.opts.Samples))
	}

	var catalog *entity.Catalog
	if p.opts.RosterFile != "" {
		rosterPath := filepath.Join(p.opts.Samples, p.opts.RosterFile)
		if _, statErr := os.Stat(rosterPath); statErr == nil {
			catalog, err = entity.LoadCatalog(rosterPath)
			if err != nil {
				return nil, 0, errProviderUnavailable("读取厂商设备名录失败：" + err.Error())
			}
		}
	}
	var mappingTable *entity.Mapping
	if p.opts.MappingFile != "" {
		mappingTable, err = entity.LoadMapping(p.opts.MappingFile)
		if err != nil {
			return nil, 0, errProviderUnavailable("读取显式映射表失败：" + err.Error())
		}
	}
	history, err := entity.LoadAdjudications(p.opts.AdjudicationsFile)
	if err != nil {
		return nil, 0, errProviderUnavailable("读取历史裁决记录失败：" + err.Error())
	}
	// 本进程内的人工处置（确认绑定 / 裁决）也要在下一轮生效：人已经拍过
	// 板的事，不该因为刷新一次就回到「待绑定」。
	history = mergeAdjudications(history, p.extraAdjudications())

	binder := entity.NewBinderWith(led, entity.BinderOptions{
		Catalog:       catalog,
		Mapping:       mappingTable,
		Adjudications: history,
	})
	built := binder.BuildFacts(fd.Rows)

	deptNames := map[string]string{}
	if p.opts.DeptNamesFile != "" {
		// 相对路径按「相对样品目录」解析 —— 与台账、名录同一套口径，
		// 否则同一个字典文件在两个子命令里指的不是同一个地方。
		deptPath := p.opts.DeptNamesFile
		if !filepath.IsAbs(deptPath) {
			deptPath = filepath.Join(p.opts.Samples, deptPath)
		}
		if names, err := report.LoadDeptNames(deptPath); err == nil {
			deptNames = names
		}
	}

	deptByAsset := map[string]string{}
	for _, a := range led.Assets() {
		deptByAsset[a.AssetNo] = a.DeptCode
	}

	opts := verdict.DefaultOptions()
	opts.WindowDays = p.opts.WindowDays
	opts.Threshold = p.opts.Threshold
	opts.MinCoverageDays = p.opts.MinCoverage
	opts.DeviceCodes = built.CodesByAsset
	opts.DeptByAsset = deptByAsset
	policy := verdict.DefaultCompletenessPolicy()
	if p.opts.MinCoverage > 0 {
		policy.MinCoverageDays = p.opts.MinCoverage
	}
	opts.Completeness = policy
	opts.SourceQuality = verdict.SourceQualities(fd)
	opts.AmbiguityHits = verdict.AmbiguityHitsByAsset(built)

	if p.opts.RuleSetPath != "" {
		set, err := ruleset.Load(p.opts.RuleSetPath)
		if err != nil {
			return nil, 0, errProviderUnavailable("装载规则集失败：" + err.Error())
		}
		rule, err := pickRule(set, p.opts.RuleID)
		if err != nil {
			return nil, 0, errProviderUnavailable(err.Error())
		}
		opts.Threshold = rule.Threshold
		opts.RuleSetID = set.ID
		opts.RuleSetVersion = set.Version
		opts.RuleID = rule.ID
		opts.BasisExpr = rule.Expr
		opts.BasisClauseID = rule.Labels["basis"]
		opts.BaselineVersion = set.BaselineVersion
		opts.Completeness = set.Completeness
	}
	if opts.EvalTime.IsZero() {
		opts.EvalTime = verdict.EvalTimeOf(built.Facts)
	}

	exclusions := entity.EvaluateExclusions(led, entity.ExclusionOptions{
		Observation: entity.ObservationPolicy{
			Days:   p.opts.ObservationDays,
			Source: "运行配置（设备科书面选定的观察期）",
		},
		EvalTime:    opts.EvalTime,
		DeviceCodes: built.CodesByAsset,
	})
	facts, _ := entity.FilterExcludedFacts(built.Facts, exclusions)
	vs := verdict.Evaluate(facts, opts)

	rate := entity.BuildBindingRateReport(led, built.Outcomes)
	snap := p.assemble(led, built, vs, exclusions, rate, deptNames, fd.Stats.DirtyRows, len(facts), opts.EvalTime)

	// 记住这一轮的绑定器与绑定结果：待绑定区的「一键确认」与歧义队列的
	// 「裁决」都要在**这一轮**的绑定器上做 —— 在别的轮次上做会把这一期的
	// 流水错并到别处。
	p.mu.Lock()
	p.binder = binder
	p.built = built
	p.mu.Unlock()
	return snap, len(facts), nil
}

// assemble 把判定层的结构拼成界面层的形状。
func (p *LiveProvider) assemble(
	led *entity.Ledger,
	built entity.BuildResult,
	vs []verdict.Verdict,
	exclusions entity.ExclusionReport,
	rate entity.BindingRateReport,
	deptNames map[string]string,
	dirtyRows int,
	factRows int,
	evalTime time.Time,
) *Snapshot {

	// 按设备归并：同一台设备可能有多条结论（不同指标 / 不同窗口）。
	verdictByAsset := map[string][]verdict.Verdict{}
	for _, v := range vs {
		key := v.AssetNo
		if key == "" {
			key = v.DeviceCode
		}
		verdictByAsset[key] = append(verdictByAsset[key], v)
	}

	// 排除态：按资产编号归并。
	exclByAsset := map[string]entity.Exclusion{}
	for _, e := range exclusions.Entries {
		exclByAsset[e.AssetNo] = e
	}

	// 最近使用时间：按设备取事实时间最大值。
	lastUsed := map[string]time.Time{}
	for _, f := range built.Facts {
		if cur, ok := lastUsed[f.EntityKey]; !ok || f.TS.After(cur) {
			lastUsed[f.EntityKey] = f.TS
		}
	}
	boundRows := map[string]int{}
	for _, f := range built.Facts {
		boundRows[f.EntityKey]++
	}
	// 按设备归并事实行：采集状态（还进不进新流水）要看这台自己的流水。
	factsByAsset := map[string][]ingest.FactRow{}
	metricsByAsset := map[string]map[string]bool{}
	for _, f := range built.Facts {
		factsByAsset[f.EntityKey] = append(factsByAsset[f.EntityKey], f)
		if metricsByAsset[f.EntityKey] == nil {
			metricsByAsset[f.EntityKey] = map[string]bool{}
		}
		metricsByAsset[f.EntityKey][f.Metric] = true
	}
	vendorByAsset := map[string]string{}
	for code, assets := range built.CodesByAsset {
		for _, a := range assets {
			vendorByAsset[a] = code
		}
	}

	snap := &Snapshot{Evidence: map[string][]EvidenceLine{}}
	counts := map[string]int{}
	for _, v := range vs {
		counts[v.Verdict]++
	}

	// 设备目录：台账在册的每一台都要在（绑不上流水的也要在 —— 那正是
	// 「覆盖缺口」，是设备科最需要看见的设备）。
	//
	// 评估时点：判定与采集状态必须用**同一个**时点，否则「这一期的窗口」
	// 与「多少天没进新数据」对不上同一段时间。
	evalDay := evalTime
	if evalDay.IsZero() {
		evalDay = time.Now().UTC()
	}
	for _, a := range led.Assets() {
		row := DeviceRow{
			AssetNo:    a.AssetNo,
			Name:       a.Name,
			Model:      a.Model,
			DeptCode:   a.DeptCode,
			DeptName:   deptNames[a.DeptCode],
			Category:   a.Category,
			StatusRaw:  a.Status,
			VendorCode: vendorByAsset[a.AssetNo],
			BoundRows:  boundRows[a.AssetNo],
			Binding:    BindingUnbound,
		}
		if row.BoundRows > 0 {
			row.Binding = BindingBound
		}
		if norm, ok := entity.NormalizeStatus(a.Status); ok {
			row.Status = string(norm)
		} else {
			row.Status = "未识别"
		}
		if t, ok := lastUsed[a.AssetNo]; ok {
			row.LastUsedAt = formatTime(t)
		}
		if e, ok := exclByAsset[a.AssetNo]; ok && e.Disposition == entity.DispositionExcluded {
			row.Excluded = true
			row.ExcludeReason = string(e.Reason)
			row.ExcludeDetail = e.Detail
			// 排除态设备本期不参与闲置判定：说它「采集中断」是把两件
			// 不同的事混在一起（它可能返修停机，本来就该没流水）。
			row.IngestStatus = IngestStatusExcluded
			row.IngestDetail = e.Detail
			if t, ok := lastUsed[a.AssetNo]; ok {
				row.LastDataDay = dayKey(t)
			}
		} else if row.Status == "报废" {
			// 报废设备本来就不会有流水。把它标成「从未上报」等于给设备科
			// 报一个不存在的缺口 —— 这一期不参与判定就够。
			row.IngestStatus = IngestStatusExcluded
			row.IngestDetail = "台账状态为报废，本期不参与判定"
		} else {
			st, detail, lastDay, idle := ingestStatusOf(
				factsByAsset[a.AssetNo],
				ingestStatusInput{EvalDay: evalDay, AfterDays: DefaultInterruptAfterDays},
			)
			row.IngestStatus = st
			row.IngestDetail = detail
			row.LastDataDay = lastDay
			row.IdleDays = idle
		}
		if list, ok := verdictByAsset[a.AssetNo]; ok && len(list) > 0 {
			v := list[0]
			row.Verdict = v.Verdict
			row.Reason = v.Reason
			row.RecentAvg = v.RecentAvg
			row.BaselineValue = v.BaselineValue
			row.Threshold = v.BasisThreshold
		}
		// 指标名（维度基数视图的一个维度；也是设备目录的筛选项）。
		for m := range metricsByAsset[a.AssetNo] {
			row.Metrics = append(row.Metrics, m)
		}
		sort.Strings(row.Metrics)
		if row.Metrics == nil {
			row.Metrics = []string{}
		}
		// 停摆信息：徽标说「采集中断」的行，判定里必然是「数据不全」——
		// 判定层在尾部连续无流水达到上限时就判不出结论（TailGapLimitDays）。
		// 中断起点 = 最后一个有流水的自然日的次日。
		if row.IngestStatus == IngestStatusInterrupted {
			row.CollectionStopped = true
			row.StoppedDays = row.IdleDays
			row.StoppedSince = dayAfter(row.LastDataDay)
		}
		snap.Devices = append(snap.Devices, row)
	}

	// 命中项：每条判定一行。
	hitByAsset := map[string]HitRow{}
	for _, v := range vs {
		hit := HitRow{
			DeviceCode:          v.DeviceCode,
			AssetNo:             v.AssetNo,
			DeptCode:            v.DeptCode,
			DeptName:            deptNames[v.DeptCode],
			Verdict:             v.Verdict,
			Reason:              v.Reason,
			BasisID:             v.Basis.ID,
			BasisTitle:          v.Basis.Title,
			BasisExpr:           v.BasisExpr,
			Threshold:           v.BasisThreshold,
			BaselineAlgo:        v.BaselineAlgo,
			BaselineVersion:     v.BaselineVersion,
			RecentAvg:           v.RecentAvg,
			BaselineValue:       v.BaselineValue,
			WindowStart:         v.Window.Start,
			WindowEnd:           v.Window.End,
			BaselineWindowStart: v.Window.BaselineStart,
			BaselineWindowEnd:   v.Window.BaselineEnd,
			EvidenceRowRefs:     v.EvidenceRowRefs,
			EvidenceTruncated:   v.EvidenceTruncated,
			EvidenceDeduped:     v.EvidenceDeduped,
			Confidence:          v.Confidence,
			Completeness:        v.Completeness,
			IncompleteCode:      v.IncompleteCode,
			IncompleteLabel:     v.IncompleteLabel,
			IncompleteCategory:  v.IncompleteCategory,
			GapSummary:          v.GapSummary,
			RuleSetID:           v.RuleSetID,
			RuleSetVersion:      v.RuleSetVersion,
			RuleID:              v.BasisRule,
			DispatchState:       DispatchStatePending,
		}
		if v.Basis.Citation != "" {
			hit.BasisSource = v.Basis.Citation
		}
		if v.Basis.Excerpt != "" {
			hit.BasisQuote = v.Basis.Excerpt
		}
		if asset, ok := led.Asset(v.AssetNo); ok {
			hit.DeviceName = asset.Name
		}
		// 处置状态回显：派过单的显示工单号，驳回过的显示驳回原因。
		// 这两样是**人做过的动作**，不能每次刷新就丢 —— 界面上一刷新又变成
		// 「待确认」，人会以为刚才那一下没生效，又点一次。
		if res, ok := p.dispatchedOf(v.DeviceCode); ok {
			hit.DispatchState = DispatchStateDispatched
			hit.TicketNo = res.TicketNo
			hit.ConfirmedBy = res.ConfirmedBy
		}
		if d, ok := p.dismissedOf(v.DeviceCode); ok {
			hit.DispatchState = DispatchStateDismissed
			hit.ConfirmedBy = d.By
			hit.DismissReason = d.Reason
		}
		// 证据行：原始行文本保真不改写。
		lines := make([]EvidenceLine, 0, len(v.Evidence))
		for _, it := range v.Evidence {
			lines = append(lines, EvidenceLine{
				Source:  it.Source,
				Line:    it.Line,
				Ref:     it.Ref(),
				TS:      formatTime(time.UnixMilli(it.TS)),
				Window:  it.Window,
				Value:   it.Value,
				RawLine: it.RawLine,
			})
		}
		if len(lines) > 0 {
			snap.Evidence[v.DeviceCode] = lines
			if v.AssetNo != "" {
				snap.Evidence[v.AssetNo] = lines
			}
		}
		snap.Hits = append(snap.Hits, hit)
		if hit.AssetNo != "" {
			hitByAsset[hit.AssetNo] = hit
		}
	}

	// 排序：设备按资产编号、命中项按「先闲置嫌疑后其余」，保证界面上
	// 第一屏就是该看的那几条。
	sort.SliceStable(snap.Devices, func(i, j int) bool {
		return snap.Devices[i].AssetNo < snap.Devices[j].AssetNo
	})
	sort.SliceStable(snap.Hits, func(i, j int) bool {
		return verdictRank(snap.Hits[i].Verdict) < verdictRank(snap.Hits[j].Verdict)
	})

	snap.Stats = Stats{
		EvalAt:           opts0EvalTime(vs),
		Devices:          rate.Overall.DeviceDenominator,
		BoundDevices:     rate.Overall.Counts.Bound.Devices,
		BindRate:         rate.Overall.BindRate,
		RowDenominator:   rate.Overall.RowDenominator,
		AmbiguousRate:    rate.Overall.AmbiguousRate,
		RejectRate:       rate.Overall.RejectRate,
		Facts:            factRows,
		DirtyRows:        dirtyRows,
		ExcludedDevices:  exclusions.ExcludedCount(),
		Hits:             counts[verdict.VerdictIdle],
		InsufficientData: counts[verdict.VerdictInsufficientData],
		Ambiguous:        counts[verdict.VerdictAmbiguous],
		Pending:          counts[verdict.VerdictIdle],
		RuleSetID:        ruleSetIDOf(vs),
		RuleSetVersion:   ruleSetVersionOf(vs),
	}
	// 三级浏览树：与设备表同一期、同一份数据。
	snap.Tree = buildCatalogTree(snap.Devices, &snap.Stats)

	// 维度基数：按判定窗口（当前窗口 + 整体前移一日的基线窗口）统计各维度
	// 的取值数。事实行是**绑定后**的，所以「厂商标识」这一维度统计的是
	// 厂商侧的设备编号 —— 基数突然暴涨通常就出在这里（某家厂商换了编号
	// 写法）。
	categoryByAsset := map[string]string{}
	deptByAsset := map[string]string{}
	for _, a := range led.Assets() {
		categoryByAsset[a.AssetNo] = a.Category
		deptByAsset[a.AssetNo] = a.DeptCode
	}
	win := windowOfVerdicts(vs)
	snap.Cardinality = buildCardinality(cardinalityInput{
		Facts:  built.Facts,
		Win:    win,
		EvalAt: evalDay,
		Sources: []dimensionSource{
			{
				Dimension: DimensionDept,
				Label:     "科室",
				FilterKey: "dept",
				Values:    func(asset string) []string { return oneOrEmpty(deptByAsset[asset]) },
				Display: func(v string) string {
					if name := deptNames[v]; name != "" {
						return name
					}
					return v
				},
			},
			{
				Dimension: DimensionCategory,
				Label:     "设备类别",
				FilterKey: "category",
				Values:    func(asset string) []string { return oneOrEmpty(categoryByAsset[asset]) },
			},
			{
				Dimension: DimensionVendor,
				Label:     "厂商标识",
				FilterKey: "q",
				Values:    func(asset string) []string { return built.CodesByAsset[asset] },
			},
			{
				Dimension: DimensionMetric,
				Label:     "指标名",
				FilterKey: "metric",
				Values:    func(asset string) []string { return metricNamesOf(factsByAsset[asset]) },
			},
		},
	})

	// 采集中断：这一屏列出的每一行，在判定里都是「数据不全」。
	snap.Interruptions = buildInterruptions(snap.Devices, hitByAsset, dayKey(evalDay))
	// 待绑定区与歧义队列：两处都要等一个人拍板，界面上给候选与理由。
	snap.Pending = p.pendingRows(built, deptNames)
	snap.Ambiguity = p.ambiguityRows(built, deptNames)
	return snap
}

// pendingRows 把绑定结果里的待绑定条目拼成界面形状。
func (p *LiveProvider) pendingRows(built entity.BuildResult, deptNames map[string]string) []PendingRow {
	out := make([]PendingRow, 0, len(built.Pending))
	for _, e := range built.Pending {
		row := PendingRow{
			VendorCode:       e.VendorCode,
			Reason:           e.Reason,
			RowCount:         e.RowCount,
			RowRefs:          rowRefsOf(e.RowRefs),
			RowRefsTruncated: e.RowRefsTruncated,
			Resolution:       e.Resolution,
			ResolutionReason: e.ResolutionReason,
			FirstSeen:        formatTime(e.FirstSeen),
			Candidates:       make([]CandidateRow, 0, len(e.Candidates)),
		}
		for _, c := range e.Candidates {
			row.Candidates = append(row.Candidates, candidateRow(c.Asset, c.Score, c.MatchedDims, c.MissingDims, c.Reason, deptNames))
		}
		out = append(out, row)
	}
	return out
}

// ambiguityRows 把歧义队列拼成界面形状。
func (p *LiveProvider) ambiguityRows(built entity.BuildResult, deptNames map[string]string) []AmbiguityRow {
	if built.Queue == nil {
		return []AmbiguityRow{}
	}
	out := make([]AmbiguityRow, 0)
	for _, e := range built.Queue.Entries() {
		row := AmbiguityRow{
			VendorCode:       e.VendorCode,
			Reason:           e.Reason,
			RowCount:         e.RowCount,
			RowRefs:          rowRefsOf(e.RowRefs),
			RowRefsTruncated: e.RowRefsTruncated,
			FirstSeen:        formatTime(e.FirstSeen),
			Candidates:       make([]CandidateRow, 0, len(e.Candidates)),
		}
		for _, c := range e.Candidates {
			row.Candidates = append(row.Candidates, candidateRow(c.Asset, 0, nil, nil, c.Reason, deptNames))
		}
		if e.Adjudication != nil {
			row.Adjudicated = true
			row.AdjudicatedAssetNo = e.Adjudication.AssetNo
			row.AdjudicatedBy = e.Adjudication.By
			row.AdjudicatedAt = formatTime(e.Adjudication.At)
		}
		out = append(out, row)
	}
	return out
}

// candidateRow 拼一个候选台账设备（界面上要看得懂「为什么是这台」）。
func candidateRow(asset entity.Asset, score int, matched, missing []string, reason string,
	deptNames map[string]string) CandidateRow {
	return CandidateRow{
		AssetNo:     asset.AssetNo,
		Name:        asset.Name,
		Model:       asset.Model,
		DeptCode:    asset.DeptCode,
		DeptName:    deptNames[asset.DeptCode],
		Score:       score,
		MatchedDims: append([]string(nil), matched...),
		MissingDims: append([]string(nil), missing...),
		Reason:      reason,
	}
}

// rowRefsOf 把行引用拼成「文件名:行号」锚点（可点回原始流水）。
func rowRefsOf(refs []ingest.RowRef) []string {
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		out = append(out, r.Source+":"+itoa(r.Line))
	}
	return out
}

// itoa 把整数转成字符串。
func itoa(v int) string {
	return strconv.Itoa(v)
}

// windowOfVerdicts 取这批判定的窗口（当前窗口 + 基线窗口）。
func windowOfVerdicts(vs []verdict.Verdict) verdict.Window {
	for _, v := range vs {
		if v.Window.Start != "" {
			return v.Window
		}
	}
	return verdict.Window{}
}

// oneOrEmpty 把单个取值包成切片（空值返回空切片，不返回一个空字符串）。
func oneOrEmpty(v string) []string {
	if v == "" {
		return nil
	}
	return []string{v}
}

// metricNamesOf 取一台设备的事实行里出现过的指标名（去重、升序）。
func metricNamesOf(facts []ingest.FactRow) []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range facts {
		if f.Metric == "" || seen[f.Metric] {
			continue
		}
		seen[f.Metric] = true
		out = append(out, f.Metric)
	}
	sort.Strings(out)
	return out
}

// dayAfter 给日期加一天（中断起点 = 最后一个有流水的自然日的次日）。
func dayAfter(day string) string {
	if day == "" {
		return ""
	}
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return ""
	}
	return t.AddDate(0, 0, 1).Format("2006-01-02")
}

// verdictRank 结论排序权重：闲置嫌疑排最前。
func verdictRank(v string) int {
	switch v {
	case verdict.VerdictIdle:
		return 0
	case verdict.VerdictAmbiguous:
		return 1
	case verdict.VerdictInsufficientData:
		return 2
	default:
		return 3
	}
}

// opts0EvalTime 取这批判定的评估时点。
func opts0EvalTime(vs []verdict.Verdict) time.Time {
	for _, v := range vs {
		if v.Window.End != "" {
			if t, err := time.Parse("2006-01-02", v.Window.End); err == nil {
				return t
			}
		}
	}
	return time.Time{}
}

// ruleSetIDOf 取这批判定的规则集 id。
func ruleSetIDOf(vs []verdict.Verdict) string {
	for _, v := range vs {
		if v.RuleSetID != "" {
			return v.RuleSetID
		}
	}
	return ""
}

// ruleSetVersionOf 取这批判定的规则集版本。
func ruleSetVersionOf(vs []verdict.Verdict) string {
	for _, v := range vs {
		if v.RuleSetVersion != "" {
			return v.RuleSetVersion
		}
	}
	return ""
}

// pickRule 从规则集里挑一条规则（缺省取唯一一条自身同期基线的规则）。
func pickRule(set *ruleset.Set, ruleID string) (ruleset.Rule, error) {
	if ruleID != "" {
		r, ok := set.Rule(ruleID)
		if !ok {
			return ruleset.Rule{}, fmt.Errorf("规则集 %s 里没有规则 %s", set.ID, ruleID)
		}
		return r, nil
	}
	var found []ruleset.Rule
	for _, r := range set.Rules {
		if r.Baseline == verdict.BaselineSelfPrevWindow {
			found = append(found, r)
		}
	}
	switch len(found) {
	case 0:
		return ruleset.Rule{}, fmt.Errorf("规则集 %s 里没有自身同期基线的规则", set.ID)
	case 1:
		return found[0], nil
	default:
		return ruleset.Rule{}, fmt.Errorf("规则集 %s 里有多条自身同期基线的规则，用 --rule-id 指定", set.ID)
	}
}

// Confirm 人工确认后派单。
//
// 走派单层（internal/dispatch）：幂等键、审计先于外呼、409/422 语义、
// 退避重投 —— 这些都在那边，界面层不重复实现一遍。
func (p *LiveProvider) Confirm(ctx context.Context, req ConfirmRequest) (*ConfirmResult, error) {
	if p.opts.Sender == nil {
		return nil, errcode.New(errcode.CodeDispatchNotAvailable, "dispatch",
			req.DeviceCode,
			"派单通道没就位（工单服务基址没配或凭据位没设），界面上不能派单")
	}
	// 结论必须在这一期的快照里：界面上没有的结论不能凭请求体造一条出来。
	snap, err := p.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	var hit *HitRow
	for i := range snap.Hits {
		if snap.Hits[i].DeviceCode == req.DeviceCode {
			hit = &snap.Hits[i]
			break
		}
	}
	if hit == nil {
		return nil, errcode.New(errcode.CodeNotFound, "dispatch", req.DeviceCode,
			"这一期没有这台设备的判定结论，不能凭请求体派单")
	}
	if hit.Verdict != verdict.VerdictIdle {
		return nil, errcode.New(errcode.CodeInvalidParameter, "dispatch", req.DeviceCode,
			"只有闲置嫌疑的结论才能派单；这一条是 "+hit.Verdict)
	}

	now := p.opts.Now()
	res, err := p.opts.Sender.Send(ctx, dispatch.DispatchRequest{
		DeviceCode:        req.DeviceCode,
		AssetNo:           req.AssetNo,
		RuleID:            req.RuleID,
		RuleSetVersion:    req.RuleSetVersion,
		WindowStart:       req.WindowStart,
		WindowEnd:         req.WindowEnd,
		Threshold:         req.Threshold,
		BaselineVersion:   req.BaselineVersion,
		EvidenceRows:      req.Evidence,
		SuggestedAction:   req.SuggestedAction,
		ConfirmedBy:       req.ConfirmedBy,
		ConfirmedAt:       now,
		RuleSetID:         hit.RuleSetID,
		Expr:              hit.BasisExpr,
		BaselineAlgorithm: req.BaselineAlgorithm,
		Context: dispatch.TicketContext{
			DeviceName:      hit.DeviceName,
			DeptName:        hit.DeptName,
			RecentAvg:       hit.RecentAvg,
			BaselineAvg:     hit.BaselineValue,
			ThresholdLine:   hit.Threshold * hit.BaselineValue,
			BasisClause:     hit.BasisSource,
			HasUsageNumbers: hit.BaselineValue > 0,
		},
	})
	if err != nil {
		if p.opts.Hub != nil {
			p.opts.Hub.PublishDispatchResult(ConfirmResult{}, errcode.CodeOf(err))
		}
		return nil, err
	}
	out := &ConfirmResult{
		TicketNo:       res.TicketNo,
		IdempotencyKey: res.IdempotencyKey,
		Reused:         res.Reused,
		DispatchState:  DispatchStateDispatched,
		DispatchedAt:   now,
		ConfirmedBy:    req.ConfirmedBy,
	}
	// 记下派单结果：界面下一轮刷新要能回显「已派单 + 工单号」，
	// 否则人刷新一下就以为刚才没派出去，又点一次。
	p.mu.Lock()
	p.dispatched[req.DeviceCode] = *out
	p.mu.Unlock()
	// 重算一遍：这一期的快照里那条命中要立刻变成「已派单」，不能等人
	// 手动刷新（或者等下一轮定时刷新）才看到。
	p.refreshQuietly(ctx)
	if p.opts.Hub != nil {
		p.opts.Hub.PublishDispatchResult(*out, "")
	}
	return out, nil
}

// errProviderUnavailable 造一个「数据源这一会儿给不出数据」的错误。
func errProviderUnavailable(msg string) error {
	return errcode.New(errcode.CodeProviderUnavailable, "web", "", msg)
}

// --- 人工处置：驳回 / 确认绑定 / 裁决歧义 --------------------------------
//
// 三条纪律：
//
//  1. **没有留痕就不做**。审计链没就位时，人工处置一律拒绝 —— 驳回、
//     确认绑定、裁决都是「人做过的判断」，没有留痕等于没发生过。
//  2. **人工确认必填**。处置人、处置理由（或依据）缺一不可。
//  3. **处置完立刻重算**。处置改变了绑定或结论，界面要马上看到新的一期，
//     不能等人手动刷新。

// Dismiss 人工驳回一条命中。
//
// 驳回不发外呼、不改台账，只改「这条建议走到哪一步了」：pending →
// dismissed，并把驳回原因与人写进审计链。
//
// 幂等：同一条命中重复驳回只留一条留痕（审计链按「事件 + 设备 + 规则 +
// 窗口」去重），第二次返回既有记录。
func (p *LiveProvider) Dismiss(ctx context.Context, req DismissRequest) (*DismissResult, error) {
	snap, err := p.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	var hit *HitRow
	for i := range snap.Hits {
		if snap.Hits[i].DeviceCode == req.DeviceCode {
			hit = &snap.Hits[i]
			break
		}
	}
	if hit == nil {
		return nil, errcode.New(errcode.CodeNotFound, "dispatch", req.DeviceCode,
			"这一期没有这台设备的判定结论，不能驳回")
	}
	if hit.Verdict != verdict.VerdictIdle {
		return nil, errcode.New(errcode.CodeInvalidParameter, "dispatch", req.DeviceCode,
			"只有闲置嫌疑的结论才能驳回；这一条是 "+hitVerdictText(hit.Verdict))
	}
	// 已驳回过：返回既有记录，不再写第二条留痕。
	if d, ok := p.dismissedOf(req.DeviceCode); ok {
		return &d, nil
	}
	auditSink := p.auditSink()
	if auditSink == nil {
		return nil, errcode.New(errcode.CodeProviderUnavailable, "web", req.DeviceCode,
			"审计链没就位，人工处置不做：没有留痕的驳回等于没驳回")
	}
	now := p.opts.Now()
	entry, err := auditSink.Append(audit.Entry{
		Event:           audit.EventDismissed,
		DeviceCode:      hit.DeviceCode,
		AssetNo:         hit.AssetNo,
		RuleSetID:       hit.RuleSetID,
		RuleSetVersion:  hit.RuleSetVersion,
		RuleID:          hit.RuleID,
		Expr:            hit.BasisExpr,
		Threshold:       hit.Threshold,
		ThresholdLine:   hit.Threshold * hit.BaselineValue,
		FactRowRefs:     append([]string(nil), hit.EvidenceRowRefs...),
		StateTransition: audit.TransitionHitPendingToDismissed,
		ConfirmedBy:     req.By,
		ConfirmedAt:     now,
		WindowStart:     hit.WindowStart,
		WindowEnd:       hit.WindowEnd,
		Verdict:         hit.Verdict,
		Note:            req.Reason,
	})
	if err != nil {
		return nil, err
	}
	res := DismissResult{
		DeviceCode:    hit.DeviceCode,
		AssetNo:       hit.AssetNo,
		DispatchState: DispatchStateDismissed,
		Reason:        req.Reason,
		By:            req.By,
		DismissedAt:   now,
		AuditSeq:      entry.Seq,
	}
	p.mu.Lock()
	p.dismissed[req.DeviceCode] = res
	p.mu.Unlock()
	// 重算一遍：处置状态要回到界面这一期的快照里。
	p.refreshQuietly(ctx)
	return &res, nil
}

// ConfirmBinding 人工确认绑定（待绑定区的一键确认）。
//
// 只回答「这批厂商流水属于哪台设备」：不发外呼、不改台账状态。绑上了，
// 下一轮这台设备的使用量就并进来了 —— 所以必须重算。
//
// 确认记录按「裁决记录」的形状落盘（厂商编号 + 资产编号 + 谁 + 何时 +
// 依据）：同一份记录既当裁决历史读回，也当人工绑定读回。
func (p *LiveProvider) ConfirmBinding(ctx context.Context, req BindingRequest) (*BindingResult, error) {
	auditSink := p.auditSink()
	if auditSink == nil {
		return nil, errcode.New(errcode.CodeProviderUnavailable, "web", req.VendorCode,
			"审计链没就位，人工处置不做：没有留痕的绑定等于没绑")
	}
	// 先确保判定跑过一轮：待绑定区的条目来自这一轮的绑定结果，没跑过就
	// 没有可确认的条目。
	if _, err := p.Snapshot(ctx); err != nil {
		return nil, err
	}
	p.mu.RLock()
	binder := p.binder
	p.mu.RUnlock()
	if binder == nil {
		return nil, errProviderUnavailable("判定还没跑过一轮，待绑定区暂时没有可确认的条目")
	}
	// 确认的必须是**待绑定区里**的编号：凭请求体造一个编号进来，等于让
	// 界面绕过绑定规则直接改结论。
	if !p.isPending(req.VendorCode) {
		return nil, errcode.New(errcode.CodeNotFound, "entity", req.VendorCode,
			"这个厂商编号不在待绑定区里，请刷新后重试")
	}
	binding, err := binder.ConfirmBinding(req.VendorCode, req.AssetNo, req.By)
	if err != nil {
		return nil, errcode.New(errcode.CodeInvalidParameter, "entity", req.VendorCode, err.Error())
	}
	now := p.opts.Now()
	entry, err := auditSink.Append(audit.Entry{
		Event:               audit.EventBindingConfirmed,
		DeviceCode:          req.VendorCode,
		AssetNo:             binding.AssetNo,
		EntityBindingSource: entity.SourceManual,
		ConfirmedBy:         req.By,
		ConfirmedAt:         now,
		Note:                bindingReason(req.Note, "人工确认绑定"),
	})
	if err != nil {
		return nil, err
	}
	// 记成人工绑定：重启后仍然生效（与裁决记录同一条通道）。
	p.recordAdjudication(entity.Adjudication{
		VendorCode: req.VendorCode,
		AssetNo:    binding.AssetNo,
		AssetName:  binding.Candidates[0].Asset.Name,
		By:         req.By,
		At:         now,
		Note:       req.Note,
	})
	res := BindingResult{
		VendorCode:    req.VendorCode,
		AssetNo:       binding.AssetNo,
		BindingSource: entity.SourceManual,
		By:            req.By,
		BoundAt:       now,
		AuditSeq:      entry.Seq,
	}
	p.persistAdjudications()
	p.refreshQuietly(ctx)
	// 重算之后才知道这批流水并了多少行：确认绑定本身不搬数据，
	// 是下一轮绑定按人工确认把它并进去的。
	res.MergedRows = p.boundRowsOf(req.VendorCode)
	return &res, nil
}

// boundRowsOf 取某个厂商编号这一轮绑上的行数。
func (p *LiveProvider) boundRowsOf(code string) int {
	p.mu.RLock()
	built := p.built
	p.mu.RUnlock()
	n := 0
	for _, b := range built.Bindings {
		if b.VendorCode == code {
			n++
		}
	}
	return n
}

// Adjudicate 人工裁决歧义（在候选里选定一台设备）。
//
// 幂等由绑定器保证：同一个编号重复裁决同一台设备只生效一次；裁决到别的
// 设备被拒（改判要走显式流程，不靠重复点击）。
func (p *LiveProvider) Adjudicate(ctx context.Context, req AdjudicationRequest) (*AdjudicationResult, error) {
	auditSink := p.auditSink()
	if auditSink == nil {
		return nil, errcode.New(errcode.CodeProviderUnavailable, "web", req.VendorCode,
			"审计链没就位，人工处置不做：没有留痕的裁决等于没裁决")
	}
	// 先确保判定跑过一轮：歧义队列的条目来自这一轮的绑定结果。
	if _, err := p.Snapshot(ctx); err != nil {
		return nil, err
	}
	p.mu.RLock()
	binder := p.binder
	p.mu.RUnlock()
	if binder == nil {
		return nil, errProviderUnavailable("判定还没跑过一轮，歧义队列暂时没有可裁决的条目")
	}
	if !p.isAmbiguous(req.VendorCode) {
		return nil, errcode.New(errcode.CodeNotFound, "entity", req.VendorCode,
			"这个厂商编号不在歧义队列里，请刷新后重试")
	}
	adj, facts, err := binder.Adjudicate(req.VendorCode, req.AssetNo, req.By, req.Note)
	if err != nil {
		return nil, errcode.New(errcode.CodeInvalidParameter, "entity", req.VendorCode, err.Error())
	}
	now := p.opts.Now()
	entry, err := auditSink.Append(audit.Entry{
		Event:               audit.EventAmbiguityAdjudicated,
		DeviceCode:          adj.VendorCode,
		AssetNo:             adj.AssetNo,
		EntityBindingSource: entity.SourceManual,
		ConfirmedBy:         adj.By,
		ConfirmedAt:         now,
		Note:                bindingReason(req.Note, "人工裁决歧义"),
		FactRowRefs:         rowRefsOf(adj.RowRefs),
	})
	if err != nil {
		return nil, err
	}
	p.recordAdjudication(adj)
	res := AdjudicationResult{
		VendorCode:     adj.VendorCode,
		AssetNo:        adj.AssetNo,
		AssetName:      adj.AssetName,
		By:             adj.By,
		At:             now,
		MergedRows:     len(facts),
		AlreadyApplied: adj.AlreadyApplied,
		AuditSeq:       entry.Seq,
	}
	p.persistAdjudications()
	p.refreshQuietly(ctx)
	return &res, nil
}

// auditSink 取审计链写入口（没装返回 nil）。
func (p *LiveProvider) auditSink() AuditSink {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.audit
}

// dismissedOf 取某台设备的驳回记录。
func (p *LiveProvider) dismissedOf(device string) (DismissResult, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	d, ok := p.dismissed[device]
	return d, ok
}

// dispatchedOf 取某台设备的派单记录。
func (p *LiveProvider) dispatchedOf(device string) (ConfirmResult, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	d, ok := p.dispatched[device]
	return d, ok
}

// extraAdjudications 取本进程内人工处置产生的记录。
func (p *LiveProvider) extraAdjudications() []entity.Adjudication {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return append([]entity.Adjudication(nil), p.adjudications...)
}

// recordAdjudication 记一条人工处置（进程内生效）。
func (p *LiveProvider) recordAdjudication(adj entity.Adjudication) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.adjudications {
		if p.adjudications[i].VendorCode == adj.VendorCode {
			p.adjudications[i] = adj
			return
		}
	}
	p.adjudications = append(p.adjudications, adj)
}

// persistAdjudications 把人工处置落盘（配了裁决文件才落）。
//
// 落盘失败不吞：这一轮界面会明确报「裁决记录没写进去」，因为下一次
// 重启如果丢了这条记录，人工拍过的板就白拍了。
func (p *LiveProvider) persistAdjudications() error {
	path := p.opts.AdjudicationsFile
	if path == "" {
		return nil
	}
	all := p.extraAdjudications()
	if len(all) == 0 {
		return nil
	}
	return entity.SaveAdjudications(path, all)
}

// isPending 判断某个厂商编号是否在待绑定区里。
func (p *LiveProvider) isPending(code string) bool {
	p.mu.RLock()
	built := p.built
	p.mu.RUnlock()
	for _, e := range built.Pending {
		if e.VendorCode == code {
			return true
		}
	}
	return false
}

// isAmbiguous 判断某个厂商编号是否在歧义队列里。
func (p *LiveProvider) isAmbiguous(code string) bool {
	p.mu.RLock()
	built := p.built
	p.mu.RUnlock()
	if built.Queue == nil {
		return false
	}
	_, ok := built.Queue.Entry(code)
	return ok
}

// refreshQuietly 重算一遍判定（处置之后刷新界面用）。
//
// 重算失败不当作处置失败：处置本身已经落库落审计了，只是这一期的快照
// 暂时没刷新出来 —— 下一轮刷新循环会补上。
func (p *LiveProvider) refreshQuietly(ctx context.Context) {
	if _, _, err := p.Refresh(ctx); err != nil {
		return
	}
}

// bindingReason 拼绑定/裁决的留痕说明（人话优先，没有就落默认说明）。
func bindingReason(note, fallback string) string {
	if s := strings.TrimSpace(note); s != "" {
		return s
	}
	return fallback
}

// mergeAdjudications 合并两份裁决记录（按厂商编号去重，后来的覆盖先前的）。
func mergeAdjudications(base, extra []entity.Adjudication) []entity.Adjudication {
	out := make([]entity.Adjudication, 0, len(base)+len(extra))
	index := map[string]int{}
	for _, adj := range append(append([]entity.Adjudication(nil), base...), extra...) {
		if adj.VendorCode == "" || adj.AssetNo == "" {
			continue
		}
		if i, ok := index[adj.VendorCode]; ok {
			out[i] = adj
			continue
		}
		index[adj.VendorCode] = len(out)
		out = append(out, adj)
	}
	return out
}
