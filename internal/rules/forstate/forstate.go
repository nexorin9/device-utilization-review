// Package forstate 是规则命中的「持续时长」状态机。
//
// 为什么要有这一层：设备科问的不是「今天这台设备用没用」，而是
// 「这台设备**连续多少天**基本没动」。一次评估为真只说明此刻成立；
// 要出「闲置」结论，还得这条命中连续满足设备科书面选定的那段时间。
// 这一层管的就是这个「连续」，也是「这台机器已经闲置三周」这句话
// 唯一说得清的地方 —— 没有它，每天的结论都是孤立的。
//
// **语义逐条对齐源产品的主路径**（源产品 `app/vmalert/rule/alerting.go`
// 的 `exec` 一段；本项目的对照表见 docs/architecture.md §12.2）：
//
//	状态三态      pending（命中但持续时长未满）/ firing（已满）/ inactive（已复位）
//	for 计法      按**真实经过时间**计，不是按评估轮数（源 alerting.go:596
//	              `ts.Sub(a.ActiveAt) >= ar.For`）
//	for=0         命中即成立，同一轮里直接进 firing（源 alerting.go:596–604）
//	命中即清保留期  告警本轮命中时保留期计时归零（源 alerting.go:539
//	              `a.KeepFiringSince = time.Time{}`）
//	缺席的 pending 直接移除（源 alerting.go:564–571 `PENDING => DELETED`）——
//	              持续时长清零，下次命中从零重新数
//	缺席的 firing  保留期内保持 firing；超期转 inactive 并记 resolved 时点
//	              （源 alerting.go:575–592）
//	未登记保留期    缺席的 firing 立即转 inactive（源 alerting.go:583 的比较
//	              在 KeepFiringFor=0 时同样成立）
//	inactive 复活   inactive 再次命中转回 pending 并重置计数起点
//	              （源 alerting.go:528–535 `INACTIVE => PENDING`）
//
// 三条纪律：
//
//  1. **状态是持久化的**。进程重启后从库里恢复 ActiveAt，不是从头数天数 ——
//     「这台机器闲置了三周」不会因为服务重启一次就变成「刚开始观察」。
//  2. **非法迁移被拒**。状态机有一张允许迁移表，表外的迁移直接报错并落
//     INVALID_STATE_TRANSITION，状态原样不动，不静默改状态。
//  3. **回拨不产生第二次 firing**。评估时点往回走时整轮被拒（EVAL_TIME_BACKWARDS），
//     持续时长计数不倒退，也不产生第二条 firing 记录。
//
// 另有三条边界纪律（落在 boundary.go，用例见 boundary_test.go）：
//
//  4. **断档不白送结论**。两轮之间隔过采样周期（那段时间没采到数）时，保留期
//     起点锚到最近一次实际命中的时点 —— 采集中断多久，结论都不多活一天。
//  5. **依据要带盲区**。每条依据都写明走的哪条间隔策略、这轮隔了多久、有没有
//     断档；有断档就写出来，不让评审把有盲区的 7 天当成铁板一块。
//  6. **回拨闸门按规则隔离**。不同口径的规则各自有自己的评估时点，后跑的那条
//     规则不会因为时点早一点被整轮误拒。
package forstate

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"device-utilization-review/internal/errcode"
)

// StageName 状态机这一层的阶段名（错误信息里用来定位是哪一层出的问题）。
const StageName = "forstate"

// State 状态机的状态。
type State int

const (
	// StateNone 尚未建立。只在迁移记录里出现，不是告警的取值。
	StateNone State = iota - 1
	// StatePending 已命中但持续时长未满，还在观察期。
	StatePending
	// StateFiring 持续时长已满，结论成立。
	StateFiring
	// StateInactive 已复位：结论已撤销，等下次命中重新观察。
	StateInactive
)

// String 返回状态名（英文小写，与迁移记录里的写法一致）。
func (s State) String() string {
	switch s {
	case StatePending:
		return "pending"
	case StateFiring:
		return "firing"
	case StateInactive:
		return "inactive"
	default:
		return "none"
	}
}

// Action 一次状态迁移的动作。
type Action string

const (
	// ActionCreated 新建告警，进入 pending。
	ActionCreated Action = "created"
	// ActionHeld 持续时长未满，保持 pending（这是一次观察，不是状态变化）。
	ActionHeld Action = "held"
	// ActionActivated 持续时长已满，pending → firing。
	ActionActivated Action = "activated"
	// ActionKeepFiring 保留期内未再命中，结论保持成立。
	ActionKeepFiring Action = "keep_firing"
	// ActionResolved 保留期已过，firing → inactive。
	ActionResolved Action = "resolved"
	// ActionReactivated 已复位的告警再次命中，inactive → pending。
	ActionReactivated Action = "reactivated"
	// ActionDropped 本轮未命中，pending 告警被移除（持续时长清零）。
	ActionDropped Action = "dropped"
	// ActionMoved 人工显式迁移。
	ActionMoved Action = "moved"
)

// Params 一条规则的持续时长参数。
type Params struct {
	// RuleID 规则 id。
	RuleID string
	// For 持续时长：命中须连续满足这么久才进 firing。0 表示命中即成立。
	For time.Duration
	// KeepFiringFor 保留期：firing 之后不再命中，结论保留这么久再复位。
	// 0 表示不保留 —— 本轮不命中即复位。
	KeepFiringFor time.Duration
}

// Alert 一台设备 × 一条规则的告警状态。
//
// **身份是「设备 × 规则」**，窗口是状态上记录的「这一期算的是哪一段」，
// 随评估滚动更新。窗口不参与身份，是因为 `for` 计的是**连续天数** ——
// 每天评估用的近期窗口都在往前滚，若把窗口算进身份，计数每天清零一次，
// 「连续 7 天低于阈值」就永远攒不满。
type Alert struct {
	// EntityKey 设备实体键（台账 asset_no）。
	EntityKey string `json:"entity_key"`
	// RuleID 规则 id。
	RuleID string `json:"rule_id"`
	// WindowStart 本轮评估窗口起（UTC）。
	WindowStart time.Time `json:"window_start"`
	// WindowEnd 本轮评估窗口止（UTC）。
	WindowEnd time.Time `json:"window_end"`
	// State 当前状态。
	State State `json:"state"`
	// ActiveAt 持续时长的计数起点：pending 从这一刻起算。
	ActiveAt time.Time `json:"active_at"`
	// FiredAt 进入 firing 的时点。
	FiredAt time.Time `json:"fired_at,omitempty"`
	// ResolvedAt 转 inactive 的时点。
	ResolvedAt time.Time `json:"resolved_at,omitempty"`
	// KeepFiringSince 保留期计时起点；本轮命中即归零。
	KeepFiringSince time.Time `json:"keep_firing_since,omitempty"`
	// LastEvalTime 最近一次评估到这条告警的时点。
	LastEvalTime time.Time `json:"last_eval_time"`
	// LastHitTime 最近一次命中的时点。
	LastHitTime time.Time `json:"last_hit_time,omitempty"`
	// Value 本轮命中的取值（无取值时 HasValue 为 false）。
	Value float64 `json:"value,omitempty"`
	// HasValue 本轮是否有取值。
	HasValue bool `json:"has_value"`
	// PendingRounds 连续命中的评估轮数（pending 期间累加）。
	PendingRounds int `json:"pending_rounds"`
	// LastGap 上一轮评估到这一轮的真实间隔（0 表示首轮，没有上一轮）。
	LastGap time.Duration `json:"last_gap"`
	// LastGapExceeded 上一轮间隔是否超过采样周期（MaxGap）——
	// 超了说明那段时间没采到数，「连续多少天」这句话里有盲区。
	LastGapExceeded bool `json:"last_gap_exceeded"`
}

// Key 告警的身份键：规则 × 设备。
func Key(ruleID, entityKey string) string {
	return ruleID + "|" + entityKey
}

// Key 返回这条告警的身份键。
func (a Alert) Key() string { return Key(a.RuleID, a.EntityKey) }

// Transition 一次状态迁移记录。
//
// 这条记录是审计链里 `state_transition` 字段的来源：任一结论都要能回答
// 「它是怎么从观察期变成结论的、中间断了多久」。
type Transition struct {
	// RuleID 规则 id。
	RuleID string `json:"rule_id"`
	// EntityKey 设备实体键。
	EntityKey string `json:"entity_key"`
	// WindowStart 本轮评估窗口起。
	WindowStart time.Time `json:"window_start"`
	// WindowEnd 本轮评估窗口止。
	WindowEnd time.Time `json:"window_end"`
	// From 迁移前状态。
	From State `json:"from"`
	// To 迁移后状态（dropped 时为 StateNone）。
	To State `json:"to"`
	// Action 动作。
	Action Action `json:"action"`
	// At 发生时点。
	At time.Time `json:"at"`
	// Detail 一句人话依据：为什么这么判。
	Detail string `json:"detail"`
}

// String 渲染成「设备 pending→firing（activated）」。
func (t Transition) String() string {
	return fmt.Sprintf("%s %s→%s（%s）", t.EntityKey, t.From, t.To, t.Action)
}

// Target 一台设备这一期的命中情况。
type Target struct {
	// EntityKey 设备实体键。
	EntityKey string
	// WindowStart 本轮评估窗口起。
	WindowStart time.Time
	// WindowEnd 本轮评估窗口止。
	WindowEnd time.Time
	// Value 命中的取值（可无）。
	Value float64
	// HasValue 是否有取值。
	HasValue bool
}

// Round 一轮评估：某条规则在某个时点上，对一批设备的求值结果。
type Round struct {
	// RuleID 规则 id。
	RuleID string
	// EvalTime 评估时点。
	EvalTime time.Time
	// Targets 本轮命中的设备（未命中的设备不必列出：状态机会按「缺席」处理）。
	Targets []Target
}

// GapPolicy 两次评估间隔过大时的处理策略。
type GapPolicy string

const (
	// GapPolicyContinuous 连续计：间隔多久都按真实经过时间计，
	// 与源产品一致（源产品按 `ts.Sub(a.ActiveAt)` 计，不看轮数）。
	GapPolicyContinuous GapPolicy = "continuous"
	// GapPolicyRecount 重新计数：间隔超过 MaxGap 就把计数起点重置到本轮，
	// 相当于重新开始累计持续时长。用于「采集断档就别算连续」的口径。
	GapPolicyRecount GapPolicy = "recount"
)

// Options 状态机的构造参数。
type Options struct {
	// Params 各条规则的持续时长参数。
	Params []Params
	// Store 状态持久化；为空则状态只在内存里（进程退出即丢）。
	Store Store
	// GapPolicy 间隔策略；默认连续计。
	GapPolicy GapPolicy
	// MaxGap 间隔上限（仅 GapPolicyRecount 用得上）。
	MaxGap time.Duration
}

// allowedTransitions 允许的状态迁移表。
//
// 表外的迁移一律拒绝并落 INVALID_STATE_TRANSITION：状态机不是随便什么
// 都能改的地方，「inactive 直跳 firing」这种跳变会让「连续多少天」这句话
// 失去意义。
var allowedTransitions = map[State][]State{
	StateNone:     {StatePending},
	StatePending:  {StatePending, StateFiring, StateInactive},
	StateFiring:   {StateFiring, StateInactive},
	StateInactive: {StateInactive, StatePending},
}

// canTransit 判断一次迁移是否在允许表里。
func canTransit(from, to State) bool {
	for _, s := range allowedTransitions[from] {
		if s == to {
			return true
		}
	}
	return false
}

// allowedNames 列出某个状态允许迁到哪些状态（给错误提示用）。
func allowedNames(from State) []string {
	out := make([]string, 0, len(allowedTransitions[from]))
	for _, s := range allowedTransitions[from] {
		out = append(out, s.String())
	}
	if len(out) == 0 {
		return []string{"（无）"}
	}
	return out
}

// Machine 持续时长状态机。
//
// 一台 Machine 可以管多条规则；每条规则各有一份 for / keep_firing_for 参数。
type Machine struct {
	mu sync.RWMutex
	// params 各条规则的持续时长参数。
	params map[string]Params
	// alerts 告警状态，键是「规则|设备」。
	alerts map[string]*Alert
	// store 状态持久化（可为空）。
	store Store
	// gapPolicy 间隔策略。
	gapPolicy GapPolicy
	// maxGap 间隔上限。
	maxGap time.Duration
	// ruleLastEval 各条规则最近一次评估到的时点（**按规则隔离**）。
	//
	// 为什么按规则隔离而不是整机一个：同一台机器上同时跑着好几条规则
	// （自身同期、同类同期），它们的评估时点本来就不同 —— 规则 A 刚在
	// 10:00 跑完，规则 B 在 09:30 跑是正常的（口径不同、取数时间不同）。
	// 整机共用一个时点会把规则 B 的正常评估误判成「时点回拨」拒掉。
	ruleLastEval map[string]time.Time
}

// New 创建状态机。
//
// 给了 Store 就会立刻把已存的状态读回来 —— 「进程重启后能恢复」是这一层
// 的存在理由之一，不是可选项。
func New(opts Options) (*Machine, error) {
	m := &Machine{
		params:       map[string]Params{},
		alerts:       map[string]*Alert{},
		store:        opts.Store,
		gapPolicy:    opts.GapPolicy,
		maxGap:       opts.MaxGap,
		ruleLastEval: map[string]time.Time{},
	}
	if m.gapPolicy == "" {
		m.gapPolicy = GapPolicyContinuous
	}
	for _, p := range opts.Params {
		if err := m.SetParams(p); err != nil {
			return nil, err
		}
	}
	if opts.Store != nil {
		alerts, err := opts.Store.Load()
		if err != nil {
			return nil, err
		}
		for i := range alerts {
			a := alerts[i]
			if a.EntityKey == "" || a.RuleID == "" {
				return nil, m.errorf(errcode.CodeRuleStateStoreCorrupt, a.EntityKey,
					"状态库里有一条记录缺设备键或规则 id；状态文件坏了要人来修")
			}
			m.alerts[Key(a.RuleID, a.EntityKey)] = &a
			if a.LastEvalTime.After(m.ruleLastEval[a.RuleID]) {
				m.ruleLastEval[a.RuleID] = a.LastEvalTime
			}
		}
	}
	return m, nil
}

// SetParams 登记一条规则的持续时长参数。
func (m *Machine) SetParams(p Params) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.setParamsLocked(p)
}

// setParamsLocked 登记参数（调用方已持锁）。
func (m *Machine) setParamsLocked(p Params) error {
	if strings.TrimSpace(p.RuleID) == "" {
		return m.errorf(errcode.CodeRuleForParamsUnknown, "", "规则 id 不能为空")
	}
	if p.For < 0 {
		return m.errorf(errcode.CodeRuleForParamsUnknown, p.RuleID,
			"持续时长 for 不能为负（收到 %s）", p.For)
	}
	if p.KeepFiringFor < 0 {
		return m.errorf(errcode.CodeRuleForParamsUnknown, p.RuleID,
			"保留期 keep_firing_for 不能为负（收到 %s）", p.KeepFiringFor)
	}
	m.params[p.RuleID] = p
	return nil
}

// Params 取一条规则的持续时长参数。
func (m *Machine) Params(ruleID string) (Params, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.params[ruleID]
	return p, ok
}

// Apply 跑一轮评估，返回本轮的状态迁移记录。
//
// 三段顺序与源产品一致：
//
//	一、本轮命中的告警先更新（新建 / 复活 / 刷值 / 清保留期计时）
//	二、本轮未命中的告警按缺席处理（pending 移除 / firing 保留或复位）
//	三、pending 且持续时长已满的转 firing
//
// 返回错误时状态原样不动（所有校验都在动手之前做完）。
//
// 落盘失败是一个**特例**：内存状态已经推进，但库里还是旧的。此时返回
// (迁移记录, 错误)，调用方应把这一轮当失败处理并停止往下走 —— 否则
// 进程重启后持续时长会从头数。
func (m *Machine) Apply(r Round) ([]Transition, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if r.EvalTime.IsZero() {
		return nil, m.errorf(errcode.CodeRuleEvalTimeInvalid, "", "评估时点不能为空")
	}
	// 时点回拨的闸门：按**规则**比，不是按整机比。
	//
	// 同一台机器上同时跑着好几条规则（自身同期、同类同期），它们的评估
	// 时点本来就可能不同 —— 口径不同、取数时间不同。整机共用一个时点会把
	// 后跑的那条规则误判成「时点回拨」拒掉：那是误杀，不是保护。
	//
	// 为什么不再加一道按设备的闸门：每条告警自己的 LastEvalTime 永远
	// ≤ 该规则上一轮的时点（告警只在被评估到的那一轮里更新时间），
	// 按设备比永远不会比按规则比更严 —— 加了就是一段永远不触发的死代码。
	if last, ok := m.ruleLastEval[r.RuleID]; ok && r.EvalTime.Before(last) {
		return nil, m.errorf(errcode.CodeEvalTimeBackwards, "",
			"评估时点 %s 比规则 %s 上一轮 %s 还早；时点回拨会让持续时长计数倒退，这一轮整轮不执行",
			formatTime(r.EvalTime), r.RuleID, formatTime(last))
	}
	params, ok := m.params[r.RuleID]
	if !ok {
		return nil, m.errorf(errcode.CodeRuleForParamsUnknown, r.RuleID,
			"规则 %q 没有登记持续时长参数（for / keep_firing_for）；口径没登记就不许评估", r.RuleID)
	}
	seen := map[string]bool{}
	for _, t := range r.Targets {
		if strings.TrimSpace(t.EntityKey) == "" {
			return nil, m.errorf(errcode.CodeRuleEvalTimeInvalid, "",
				"本轮有一个目标缺设备实体键；没有实体键就没法记状态")
		}
		k := Key(r.RuleID, t.EntityKey)
		if seen[k] {
			return nil, m.errorf(errcode.CodeRuleEvalDuplicateTarget, t.EntityKey,
				"同一轮里设备 %s 出现了两次；一次评估对一台设备只能有一条结论", t.EntityKey)
		}
		seen[k] = true
	}

	transitions := make([]Transition, 0, len(r.Targets))
	present := make(map[string]bool, len(r.Targets))
	prevEvals := make(map[string]time.Time, len(r.Targets))

	// —— 一、本轮命中的告警 ——
	for _, t := range r.Targets {
		k := Key(r.RuleID, t.EntityKey)
		present[k] = true
		a, exists := m.alerts[k]
		if !exists {
			a = &Alert{
				EntityKey:     t.EntityKey,
				RuleID:        r.RuleID,
				State:         StatePending,
				ActiveAt:      r.EvalTime,
				LastEvalTime:  r.EvalTime,
				LastHitTime:   r.EvalTime,
				Value:         t.Value,
				HasValue:      t.HasValue,
				PendingRounds: 1,
			}
			m.alerts[k] = a
			transitions = append(transitions, Transition{
				RuleID:      r.RuleID,
				EntityKey:   t.EntityKey,
				WindowStart: t.WindowStart,
				WindowEnd:   t.WindowEnd,
				From:        StateNone,
				To:          StatePending,
				Action:      ActionCreated,
				At:          r.EvalTime,
				Detail:      fmt.Sprintf("开始观察：命中但持续时长 %s 未满", humanDuration(params.For)),
			})
		} else {
			prevEvals[k] = a.LastEvalTime
			// 这一轮隔了多久、有没有断档，记在状态上：界面与审计链都要能
			// 看见「这台设备的数据断了几天」。
			if gap, exceeded := m.gapExceeded(a.LastEvalTime, r.EvalTime); gap > 0 {
				a.LastGap = gap
				a.LastGapExceeded = exceeded
			}
			switch a.State {
			case StateInactive:
				// 已复位的告警再次命中 → 回到 pending 并重置计数起点
				// （源 alerting.go:528–535 INACTIVE => PENDING）。
				a.State = StatePending
				a.ActiveAt = r.EvalTime
				a.PendingRounds = 1
				a.KeepFiringSince = time.Time{}
				// 上一条结论已经撤销，fired_at 不能再挂着 —— 挂着的话
				// 界面会把「上次成立的时间」当成「这次成立的时间」，
				// 审计链上也会出现一条没发生过的结论时点。
				// resolved_at 留着：它是「上一条结论什么时候被撤销的」，
				// 那是这段空窗的历史，值得留。
				a.FiredAt = time.Time{}
				detail := "再次命中，从本轮起重新累计持续时长"
				if !a.ResolvedAt.IsZero() {
					detail += "（上一条结论已于 " + formatTime(a.ResolvedAt) + " 撤销）"
				}
				transitions = append(transitions, Transition{
					RuleID:      r.RuleID,
					EntityKey:   t.EntityKey,
					WindowStart: t.WindowStart,
					WindowEnd:   t.WindowEnd,
					From:        StateInactive,
					To:          StatePending,
					Action:      ActionReactivated,
					At:          r.EvalTime,
					Detail:      detail,
				})
			case StatePending:
				// 同一时点重复评估不是新一轮观察，不重复计数。
				if a.LastEvalTime.IsZero() || r.EvalTime.After(a.LastEvalTime) {
					a.PendingRounds++
				}
			}
			a.LastEvalTime = r.EvalTime
			a.LastHitTime = r.EvalTime
			a.Value = t.Value
			a.HasValue = t.HasValue
			// 命中即清保留期计时（源 alerting.go:539）。
			a.KeepFiringSince = time.Time{}
		}
		a.WindowStart = t.WindowStart
		a.WindowEnd = t.WindowEnd
	}

	// —— 二、本轮未命中的告警 ——
	keys := make([]string, 0, len(m.alerts))
	for k := range m.alerts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if present[k] {
			continue
		}
		a := m.alerts[k]
		switch a.State {
		case StatePending:
			// 未命中的 pending 直接移除（源 alerting.go:564–571
			// PENDING => DELETED）：持续时长清零，下次命中从零重新数。
			delete(m.alerts, k)
			transitions = append(transitions, Transition{
				RuleID:      r.RuleID,
				EntityKey:   a.EntityKey,
				WindowStart: a.WindowStart,
				WindowEnd:   a.WindowEnd,
				From:        StatePending,
				To:          StateNone,
				Action:      ActionDropped,
				At:          r.EvalTime,
				Detail:      "本轮未命中，持续时长清零；下次命中从零重新数",
			})
		case StateFiring:
			if params.KeepFiringFor > 0 {
				anchorNote := ""
				if a.KeepFiringSince.IsZero() {
					// 保留期从「第一次没命中」起算（源 alerting.go:576–579）。
					//
					// **断档锚定**：若上一轮与本轮之间隔了超过一个采样周期
					// （那段时间没采到数），「第一次没命中」其实是在断档之后
					// 才被发现的 —— 设备可能早就停用了。此时若照样从本轮
					// 起算，结论就白拿了一整段保留期：采集断得越久，结论
					// 活得越久。起点改锚到**最近一次实际命中的时点**，断档
					// 多久都不给结论白送时间（错判代价远大于漏判）。
					start := r.EvalTime
					gap, exceeded := m.gapExceeded(a.LastEvalTime, r.EvalTime)
					if exceeded && !a.LastHitTime.IsZero() && a.LastHitTime.Before(start) {
						start = a.LastHitTime
						anchorNote = fmt.Sprintf("；上一轮与本轮间隔 %s 超过采样周期 %s（采集断档），保留期起点锚到最近一次实际命中的时点 %s",
							humanDuration(gap), humanDuration(m.maxGap), formatTime(a.LastHitTime))
					}
					a.KeepFiringSince = start
				}
				if r.EvalTime.Sub(a.KeepFiringSince) >= params.KeepFiringFor {
					a.State = StateInactive
					a.ResolvedAt = r.EvalTime
					transitions = append(transitions, Transition{
						RuleID:      r.RuleID,
						EntityKey:   a.EntityKey,
						WindowStart: a.WindowStart,
						WindowEnd:   a.WindowEnd,
						From:        StateFiring,
						To:          StateInactive,
						Action:      ActionResolved,
						At:          r.EvalTime,
						Detail:      fmt.Sprintf("保留期 %s 已过，结论复位%s", humanDuration(params.KeepFiringFor), anchorNote),
					})
				} else {
					transitions = append(transitions, Transition{
						RuleID:      r.RuleID,
						EntityKey:   a.EntityKey,
						WindowStart: a.WindowStart,
						WindowEnd:   a.WindowEnd,
						From:        StateFiring,
						To:          StateFiring,
						Action:      ActionKeepFiring,
						At:          r.EvalTime,
						Detail: fmt.Sprintf("保留期内结论仍然成立（还剩 %s）%s",
							humanDuration(params.KeepFiringFor-r.EvalTime.Sub(a.KeepFiringSince)), anchorNote),
					})
				}
			} else {
				// 未登记保留期：缺席的 firing 立即复位
				// （源 alerting.go:583 在 KeepFiringFor=0 时同样成立）。
				a.State = StateInactive
				a.ResolvedAt = r.EvalTime
				transitions = append(transitions, Transition{
					RuleID:      r.RuleID,
					EntityKey:   a.EntityKey,
					WindowStart: a.WindowStart,
					WindowEnd:   a.WindowEnd,
					From:        StateFiring,
					To:          StateInactive,
					Action:      ActionResolved,
					At:          r.EvalTime,
					Detail:      "本轮未命中且未登记保留期，结论立即复位",
				})
			}
		case StateInactive:
			// 保持 inactive：等下次命中重新观察。
		}
	}

	// —— 三、pending 且持续时长已满的转 firing ——
	for _, k := range keys {
		if !present[k] {
			continue
		}
		a := m.alerts[k]
		if a.State != StatePending {
			continue
		}
		prev := prevEvals[k]
		// 依据里必须写清：走的哪条间隔策略、这一轮隔了多久、有没有断档。
		// 「连续 7 天」这句话要成立，评审的人得能看见这 7 天里有没有盲区。
		gapNote, gapExceeded := m.gapNoteLocked(prev, r.EvalTime)
		if m.gapPolicy == GapPolicyRecount && gapExceeded {
			// 重新计数策略：间隔过大就把计数起点重置到本轮，重新累计。
			a.ActiveAt = r.EvalTime
			a.PendingRounds = 1
		}
		elapsed := r.EvalTime.Sub(a.ActiveAt)
		if elapsed >= params.For {
			a.State = StateFiring
			a.FiredAt = r.EvalTime
			transitions = append(transitions, Transition{
				RuleID:      r.RuleID,
				EntityKey:   a.EntityKey,
				WindowStart: a.WindowStart,
				WindowEnd:   a.WindowEnd,
				From:        StatePending,
				To:          StateFiring,
				Action:      ActionActivated,
				At:          r.EvalTime,
				Detail: fmt.Sprintf("连续命中 %s，满足持续时长 %s%s",
					humanDuration(elapsed), humanDuration(params.For), gapNote),
			})
			continue
		}
		// 同一时点重复评估不是一次新的观察，不重复记「未满」。
		if !prev.IsZero() && !r.EvalTime.After(prev) {
			continue
		}
		transitions = append(transitions, Transition{
			RuleID:      r.RuleID,
			EntityKey:   a.EntityKey,
			WindowStart: a.WindowStart,
			WindowEnd:   a.WindowEnd,
			From:        StatePending,
			To:          StatePending,
			Action:      ActionHeld,
			At:          r.EvalTime,
			Detail: fmt.Sprintf("已连续命中 %s，距持续时长 %s 还差 %s%s",
				humanDuration(elapsed), humanDuration(params.For),
				humanDuration(params.For-elapsed), gapNote),
		})
	}

	m.ruleLastEval[r.RuleID] = r.EvalTime
	if m.store != nil {
		if err := m.store.Save(m.snapshotLocked()); err != nil {
			return transitions, err
		}
	}
	return transitions, nil
}

// Move 显式迁移一条告警的状态。
//
// 这是给「人工复位」「改口径后重置」这类动作留的口子。迁移表外的迁移
// 一律拒绝并落 INVALID_STATE_TRANSITION，状态原样不动。
func (m *Machine) Move(ruleID, entityKey string, to State, at time.Time) (Transition, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	k := Key(ruleID, entityKey)
	a, ok := m.alerts[k]
	if !ok {
		return Transition{}, m.errorf(errcode.CodeRuleStateAlertNotFound, entityKey,
			"没有这条告警（规则 %s / 设备 %s），没有状态可迁", ruleID, entityKey)
	}
	from := a.State
	if !canTransit(from, to) {
		return Transition{}, m.errorf(errcode.CodeInvalidStateTransition, entityKey,
			"非法状态迁移：%s → %s 不在允许的迁移表里（%s 允许迁到：%s）",
			from, to, from, strings.Join(allowedNames(from), " / "))
	}
	switch {
	case to == StateFiring && from != StateFiring:
		a.FiredAt = at
	case to == StateInactive && from != StateInactive:
		a.ResolvedAt = at
	case to == StatePending && from == StateInactive:
		a.ActiveAt = at
		a.PendingRounds = 1
	}
	// 迁移的卫生：不再成立的时点要清掉。
	//
	// 迁到 pending = 结论重新开始观察，上一次的结论时点（fired_at）与
	// 保留期计时（keep_firing_since）都不再成立；迁到 inactive = 结论
	// 撤销，保留期计时同样作废。留着它们，界面会把「上一条结论的时间」
	// 挂到这一条上，审计链上也会多出一条没发生过的时点。
	switch to {
	case StatePending:
		a.FiredAt = time.Time{}
		a.KeepFiringSince = time.Time{}
	case StateInactive:
		a.KeepFiringSince = time.Time{}
	}
	a.State = to
	if m.store != nil {
		if err := m.store.Save(m.snapshotLocked()); err != nil {
			return Transition{}, err
		}
	}
	return Transition{
		RuleID:      ruleID,
		EntityKey:   entityKey,
		WindowStart: a.WindowStart,
		WindowEnd:   a.WindowEnd,
		From:        from,
		To:          to,
		Action:      ActionMoved,
		At:          at,
		Detail:      fmt.Sprintf("人工迁移 %s → %s", from, to),
	}, nil
}

// Alert 取一条告警状态的副本；没有则返回 false。
func (m *Machine) Alert(ruleID, entityKey string) (Alert, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	a, ok := m.alerts[Key(ruleID, entityKey)]
	if !ok {
		return Alert{}, false
	}
	return *a, true
}

// Alerts 返回全部告警状态的副本（按身份键排序）。
func (m *Machine) Alerts() []Alert {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.snapshotLocked()
}

// snapshotLocked 拍一份状态快照（调用方已持锁）。
func (m *Machine) snapshotLocked() []Alert {
	out := make([]Alert, 0, len(m.alerts))
	for _, a := range m.alerts {
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key() < out[j].Key() })
	return out
}

// FiringCount 返回处于 firing 态的告警数（不变量自检用）。
func (m *Machine) FiringCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	n := 0
	for _, a := range m.alerts {
		if a.State == StateFiring {
			n++
		}
	}
	return n
}

// errorf 造一条带错误码的状态机错误。
func (m *Machine) errorf(code errcode.Code, deviceKey, format string, args ...any) error {
	return errcode.New(code, StageName, deviceKey, fmt.Sprintf(format, args...))
}

// errorfWithCause 造一条带原始错误的状态机错误。
//
// 统一错误码表的 Error 结构体带 Err 字段（保原始错误），但构造器只收四个
// 参数 —— 这一层需要保留底层原因时用它。
func errorfWithCause(code errcode.Code, deviceKey, message string, cause error) error {
	e := errcode.New(code, StageName, deviceKey, message)
	e.Err = cause
	return e
}

// humanDuration 把时长说成人话（给依据文案用）。
func humanDuration(d time.Duration) string {
	if d <= 0 {
		return "0"
	}
	switch {
	case d%(24*time.Hour) == 0:
		return fmt.Sprintf("%d 天", int(d/(24*time.Hour)))
	case d%time.Hour == 0:
		return fmt.Sprintf("%d 小时", int(d/time.Hour))
	case d%time.Minute == 0:
		return fmt.Sprintf("%d 分钟", int(d/time.Minute))
	default:
		return d.String()
	}
}

// formatTime 格式化时点（给错误文案用）。
func formatTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05Z")
}
