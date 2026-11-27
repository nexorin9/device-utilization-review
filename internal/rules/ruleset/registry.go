package ruleset

import (
	"device-utilization-review/internal/entity"
)

// BaselineAlgorithm 一条登记在册的基线算法。
//
// 为什么要有登记表：基线算法是**设备科的口径**，不是程序员的实现细节。
// 「跟同期比掉了多少」这句话有三种取法（自身同期 / 同类设备同期 /
// 滚动中位数），选哪一种直接决定结论口径。口径必须显式写在规则 YAML 里、
// 由设备科书面选定，产品不替科室选 —— 名字没登记就等于没选。
//
// 名字沿用运行配置里的写法（config.example.yaml 的
// evaluation.baseline_algorithm），两处必须能对上：配置里写
// `self_prev_window`，规则 YAML 里也写 `self_prev_window`。
type BaselineAlgorithm struct {
	// Name 机器名（写进规则 YAML 的那一个）。
	Name string
	// DisplayName 中文显示名（界面与清单里给人看）。
	DisplayName string
	// Func 对应的 DeviceQL 基线函数名：表达式里写的是它。
	Func string
	// Description 一句话说明这条基线怎么算。
	Description string
}

// baselineAlgorithms 登记在册的基线算法。
//
// 顺序即展示顺序：自身同期排第一 —— 它是最容易向设备科解释清楚的一种
// （跟这台机器自己上一段同期比），口径争议时先选它。
var baselineAlgorithms = []BaselineAlgorithm{
	{
		Name:        "self_prev_window",
		DisplayName: "自身同期",
		Func:        "baseline_self",
		Description: "与本台设备上一段等长同期窗口比（例：近 30 天 vs 上一个 30 天）",
	},
	{
		Name:        "peer_window",
		DisplayName: "同类设备同期",
		Func:        "baseline_peer",
		Description: "与同型号同科室的设备池同期比（池内他机的量只作参照，不并入本台使用量）",
	},
	{
		Name:        "rolling_median",
		DisplayName: "滚动中位数",
		Func:        "baseline_median",
		Description: "与本台设备历史滚动窗口的中位数比（抗单次异常尖峰）",
	},
}

// BaselineAlgorithms 返回登记在册的基线算法（副本，顺序固定）。
func BaselineAlgorithms() []BaselineAlgorithm {
	out := make([]BaselineAlgorithm, len(baselineAlgorithms))
	copy(out, baselineAlgorithms)
	return out
}

// LookupBaseline 查一个基线算法；未登记时返回 false。
func LookupBaseline(name string) (BaselineAlgorithm, bool) {
	for _, a := range baselineAlgorithms {
		if a.Name == name {
			return a, true
		}
	}
	return BaselineAlgorithm{}, false
}

// BaselineNames 返回登记在册的基线算法名（副本），用于错误提示。
func BaselineNames() []string {
	out := make([]string, 0, len(baselineAlgorithms))
	for _, a := range baselineAlgorithms {
		out = append(out, a.Name)
	}
	return out
}

// 排除态词表直接取实体层的四类原因，**不在规则层另抄一份**。
//
// 理由很实在：实体层（internal/entity）负责判「这台设备这一期该不该进算子」，
// 规则层负责判「命中了算不算闲置」。两边说的是同一件事的两面 —— 规则 YAML
// 里写 `exclusions: ["返修停机"]`，实体层就得能用同一个词把这台设备滤掉。
// 两处各抄一份，抄错一处就是「规则说要排除、实体层没排除」，
// 结论照样出，而排除清单上什么都看不到 —— 这类 bug 极难查。
var exclusionReasons = []entity.ExclusionReason{
	entity.ReasonTransferInTransit, // 调拨在途
	entity.ReasonRepairing,         // 返修停机
	entity.ReasonSeasonal,          // 季节性停用
	entity.ReasonObservationPeriod, // 观察期未满
}

// ExclusionReasons 返回登记在册的排除态（副本，顺序固定）。
func ExclusionReasons() []string {
	out := make([]string, 0, len(exclusionReasons))
	for _, r := range exclusionReasons {
		out = append(out, string(r))
	}
	return out
}

// isRegisteredExclusion 判断排除态是否登记在册。
func isRegisteredExclusion(name string) bool {
	for _, r := range exclusionReasons {
		if string(r) == name {
			return true
		}
	}
	return false
}
