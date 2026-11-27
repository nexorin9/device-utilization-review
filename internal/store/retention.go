package store

// 保留期清理：过期分片什么时候能删、能删到哪、删的时候挡不挡得住写入。
//
// 三个约束，一个都不能松：
//
//  1. 过期不等于可删。分片过了保留期只是「可以考虑了」，还得确认水位
//     已经走过这一片 —— 还有来源没消费到这一天的数据，删了就再也补不回来。
//  2. 清理不能堵住写入。常驻服务正在收数据的时候做清理，不能让采集
//     停下来等磁盘。删文件放到写锁外面，写同一片的请求等一小会儿，
//     写别片的请求完全不受影响。
//  3. 保底片数。基线要算上一期的用量，全清了就没得算了。至少留几片。
//
// 「水位走过」的判据：每个来源的水位记着「我消费到的事实时点」，取各来源
// 里最落后的那个作为安全水位线。只有整片都落在安全水位线之前的分片才可
// 以删 —— 宁可多留，不可删错。

import (
	"context"
	"fmt"
	"sort"
	"time"
)

// 保留原因码：分片为什么没被删。
const (
	// RetentionReasonWithinWindow 还在保留期内。
	RetentionReasonWithinWindow = "within_retention_window"
	// RetentionReasonWatermark 水位还没走过这一片。
	RetentionReasonWatermark = "watermark_not_passed"
	// RetentionReasonMinKeep 保底片数：再删就没有可比的基线了。
	RetentionReasonMinKeep = "min_keep_floor"
	// RetentionReasonNoWatermark 还没记过水位：不知道有没有来源没跟上。
	RetentionReasonNoWatermark = "no_watermark_recorded"
)

// RetentionPolicy 保留期策略。
type RetentionPolicy struct {
	// Days 保留天数；<=0 表示不按时间卡（只按水位卡）。
	Days int
	// MinKeep 至少保留几个最新分片；<=0 用 2（留两片才有环比）。
	MinKeep int
	// ShardDays 分片粒度（天）。用于判断「整片是否落在水位线之前」。
	ShardDays int
	// Now 取当前时间；nil 用 time.Now().UTC()。
	Now func() time.Time
}

func (p RetentionPolicy) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now().UTC()
}

func (p RetentionPolicy) minKeep() int {
	if p.MinKeep > 0 {
		return p.MinKeep
	}
	return 2
}

func (p RetentionPolicy) shardDays() int {
	if p.ShardDays > 0 {
		return p.ShardDays
	}
	return 1
}

// KeptShard 一个被保留下来的分片与原因。
type KeptShard struct {
	// Shard 分片本身。
	Shard Shard
	// Reason 保留原因码。
	Reason string
	// Detail 一句人话（哪个来源落后、差多少天）。
	Detail string
}

// RetentionPlan 一次清理的计划（只算不删）。
type RetentionPlan struct {
	// Cutoff 分界点：起点早于它的分片可以删（传给 DropShards 的 before）。
	Cutoff time.Time
	// Eligible 计划删掉的分片。
	Eligible []Shard
	// Kept 保留下来的分片与原因。
	Kept []KeptShard
	// SafeHorizon 安全水位线（各来源消费时点里最落后的那个）。
	SafeHorizon time.Time
	// HasWatermark 有没有记过水位。
	HasWatermark bool
	// Sources 参与判定的来源清单。
	Sources []string
	// BlockedBy 最落后的来源（挡住清理的那个）。
	BlockedBy string
	// BlockedLag 这个来源落后多少天。
	BlockedLag time.Duration
}

// EligibleCount 计划删掉的分片数。
func (p RetentionPlan) EligibleCount() int { return len(p.Eligible) }

// Decision 一片分片的清理决定。
type Decision struct {
	// Shard 分片本身。
	Shard Shard
	// Delete 是不是要删。
	Delete bool
	// Reason 原因码（留片时说明为什么留）。
	Reason string
	// Detail 一句人话。
	Detail string
}

// Decisions 把计划摊平成「每一片：删还是留、为什么」。
//
// 命令行与界面都要这张表：清理是有动作的事，事后能查「哪几片删了、
// 哪几片没删、为什么没删」比「清理跑过了」有用。
func (p RetentionPlan) Decisions() []Decision {
	out := make([]Decision, 0, len(p.Eligible)+len(p.Kept))
	for _, sh := range p.Eligible {
		out = append(out, Decision{
			Shard:  sh,
			Delete: true,
			Reason: "expired",
			Detail: fmt.Sprintf("已过保留期且水位走过这一片（起点 %s）", sh.Start.Format("2006-01-02")),
		})
	}
	for _, k := range p.Kept {
		out = append(out, Decision{Shard: k.Shard, Reason: k.Reason, Detail: k.Detail})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Shard.Start.Before(out[j].Shard.Start) })
	return out
}

// PlanRetention 算一次清理计划（只算不删）。
//
// 判据（依次）：
//
//  1. 没有记过任何水位 → 一片都不删。来源还没消费过，说不准它是不是
//     还欠着某一天的数据，删了补不回来。
//  2. 过了保留期（Days > 0 时）。
//  3. 整片落在安全水位线之前。
//  4. 保底片数：最新的 MinKeep 片一律留。
func PlanRetention(ctx context.Context, st Store, policy RetentionPolicy) (RetentionPlan, error) {
	plan := RetentionPlan{}
	shards, err := st.Shards(ctx)
	if err != nil {
		return plan, err
	}
	sort.Slice(shards, func(i, j int) bool { return shards[i].Start.Before(shards[j].Start) })

	wms, err := st.Watermarks(ctx)
	if err != nil {
		return plan, err
	}
	for _, w := range wms {
		plan.Sources = append(plan.Sources, w.Source)
	}
	sort.Strings(plan.Sources)

	// 安全水位线：各来源消费时点里最落后的那个。
	// 没有水位（HasWatermark=false）时线是零值 → 一片都不删。
	for _, w := range wms {
		h := w.Horizon
		if h.IsZero() {
			// 没记覆盖时点的来源按记录时点算 —— 保守起见，宁可晚删。
			h = w.At
		}
		if h.IsZero() {
			continue
		}
		if !plan.HasWatermark {
			plan.HasWatermark = true
			plan.SafeHorizon = h
			plan.BlockedBy = w.Source
			continue
		}
		if h.Before(plan.SafeHorizon) {
			plan.SafeHorizon = h
			plan.BlockedBy = w.Source
		}
	}

	now := policy.now()
	expiry := time.Time{}
	if policy.Days > 0 {
		expiry = now.AddDate(0, 0, -policy.Days)
	}

	// 水位分界点：整片都落在安全水位线之前才算走过。
	// 减掉一个分片粒度，是因为 DropShards 删的是「起点早于 before」的片，
	// 而水位线指的是片尾。
	watermarkCutoff := time.Time{}
	if plan.HasWatermark {
		watermarkCutoff = plan.SafeHorizon.AddDate(0, 0, -policy.shardDays())
	}

	// 过期分界点：保留期与水位两个条件取较早者。
	//
	// 没记过水位时一律不删 —— 来源还没消费过，说不准它是不是还欠着某
	// 一天的数据，删了就再也补不回来。
	expiryCutoff := time.Time{}
	if plan.HasWatermark {
		expiryCutoff = watermarkCutoff
		if !expiry.IsZero() && expiry.Before(expiryCutoff) {
			expiryCutoff = expiry
		}
	}

	// 保底片数：最新的 MinKeep 片一律留着，删分界点相应抬高。
	//
	// 分界点取「保留下来的那几片里最老的一片」的起点：起点早于它的片才
	// 能删。这样保底永远是「至少留 MinKeep 片」，片数刚好等于 MinKeep
	// 时一片都不删。
	floorCutoff := time.Time{}
	if n := len(shards); n > 0 && policy.minKeep() > 0 {
		keepFrom := n - policy.minKeep()
		if keepFrom < 0 {
			keepFrom = 0
		}
		floorCutoff = shards[keepFrom].Start
	}

	// 保底只能把分界点抬高（删得更少），不能凭空造出分界点 ——
	// 没记水位时一片都不删，这条比保底重要。
	cutoff := expiryCutoff
	if !cutoff.IsZero() && !floorCutoff.IsZero() && cutoff.After(floorCutoff) {
		cutoff = floorCutoff
	}
	plan.Cutoff = cutoff

	for _, sh := range shards {
		if !cutoff.IsZero() && sh.Start.Before(cutoff) {
			plan.Eligible = append(plan.Eligible, sh)
			continue
		}
		plan.Kept = append(plan.Kept, keepReason(sh, plan, expiry, cutoff, floorCutoff, policy))
	}
	if plan.HasWatermark && !expiry.IsZero() {
		plan.BlockedLag = expiry.Sub(plan.SafeHorizon)
	}
	return plan, nil
}

// keepReason 判一片为什么留着。
//
// 原因按「谁最拦着它」排：没水位 > 还在保留期内 > 水位没走过 > 保底片数。
//
// 前两条是硬约束（不看它们就可能删错），后一条只是兜底 —— 保底片数是
// 为了留出可比的上期数据，不是因为这一片还有用。排在后面，被更硬的
// 原因盖住时不会丢信息。
func keepReason(sh Shard, plan RetentionPlan, expiry, cutoff, floorCutoff time.Time, policy RetentionPolicy) KeptShard {
	kept := KeptShard{Shard: sh}
	if !plan.HasWatermark {
		kept.Reason = RetentionReasonNoWatermark
		kept.Detail = "还没记过水位，说不准有没有来源没消费到这一段；先留着"
		return kept
	}
	if !expiry.IsZero() && !sh.Start.Before(expiry) {
		kept.Reason = RetentionReasonWithinWindow
		kept.Detail = fmt.Sprintf("还在 %d 天保留期内", policy.Days)
		return kept
	}
	watermarkCutoff := time.Time{}
	if !plan.SafeHorizon.IsZero() {
		watermarkCutoff = plan.SafeHorizon.AddDate(0, 0, -policy.shardDays())
	}
	if !watermarkCutoff.IsZero() && !sh.Start.Before(watermarkCutoff) {
		kept.Reason = RetentionReasonWatermark
		kept.Detail = fmt.Sprintf("水位还没走过这一片（最落后的来源 %s 停在 %s）",
			plan.BlockedBy, plan.SafeHorizon.Format("2006-01-02"))
		return kept
	}
	if !floorCutoff.IsZero() && !sh.Start.Before(floorCutoff) {
		kept.Reason = RetentionReasonMinKeep
		kept.Detail = fmt.Sprintf("保底留 %d 片最新的：基线要跟上一期比，全清了就没得比", policy.minKeep())
		return kept
	}
	kept.Reason = RetentionReasonWatermark
	kept.Detail = fmt.Sprintf("水位还没走过这一片（最落后的来源 %s 停在 %s）",
		plan.BlockedBy, plan.SafeHorizon.Format("2006-01-02"))
	return kept
}

// ApplyRetention 按计划清理：真的把过期分片删掉。
//
// 返回计划与被删掉的分片。被删掉哪些要报出来 —— 清理是有动作的事，
// 事后能查「哪几片没了」比「清理跑过了」有用。
func ApplyRetention(ctx context.Context, st Store, policy RetentionPolicy) (RetentionPlan, []Shard, error) {
	plan, err := PlanRetention(ctx, st, policy)
	if err != nil {
		return plan, nil, err
	}
	if plan.Cutoff.IsZero() {
		return plan, nil, nil
	}
	dropped, err := st.DropShards(ctx, plan.Cutoff)
	if err != nil {
		return plan, dropped, err
	}
	return plan, dropped, nil
}
