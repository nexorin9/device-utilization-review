// Package web 的采集中断视图：**该动没动**的设备与中断时段。
//
// 这一屏回答的是设备科最需要的一句提醒：「这台设备的数据流停了，从哪天
// 停的、停了多久」。它的价值在于把两件事分开：
//
//	「这台设备没人用」 → 闲置嫌疑（派单给临床科室问要不要调拨）
//	「这台设备的数据没上来」 → 数据不全（找厂商补采集，不派单）
//
// 混成一句「数据不全」，科室不知道该找谁；混成一句「闲置」，就会把一台
// 好好的机器送去调拨 —— 那是这套系统最不能犯的错。
//
// 因此这一屏列出的每一行，在判定里都必然是「数据不全」：
//
//  1. 判定层（internal/verdict）在尾部连续无流水达到上限时判 insufficient_data
//     （TailGapLimitDays，见 internal/verdict/completeness.go）；
//  2. 界面上「采集中断」徽标用的是同一个上限（同一个常量）；
//  3. 这一屏的行就是按「徽标 = 采集中断」筛出来的 —— 所以
//     「界面上说中断的，判定里一定是数据不全」是**构造出来的**，不是约定。
//
// 与维度基数那一屏的分工：一个看标签空间有没有突然膨胀，一个看采集流
// 有没有停。两屏都只报事实，不下结论。
package web

import (
	"fmt"
	"sort"
)

// InterruptionReport 采集中断报告。
type InterruptionReport struct {
	// EvalAt 评估时点。
	EvalAt string `json:"eval_at"`
	// Items 中断的设备（按已持续天数降序）。
	Items []InterruptionRow `json:"items"`
	// Total 中断设备台数。
	Total int `json:"total"`
	// SilentDevices 从未上报的台数（报过但一条都没绑上的设备）。
	//
	// 单列出来而不是塞进表里：它们没有「中断起点」可写（从来没报过），
	// 混进表里那一列就得写「—」。设备科要找它们，用设备目录的
	// 「从未上报」筛选。
	SilentDevices int `json:"silent_devices"`
	// VerdictName 这批设备在判定里的结论名（固定为「数据不全」）。
	VerdictName string `json:"verdict_name"`
	// Consistent 这一屏每一行在判定里都是数据不全（自检位）。
	Consistent bool `json:"consistent"`
}

// InterruptionRow 一台中断设备。
type InterruptionRow struct {
	// AssetNo 权威实体键。
	AssetNo string `json:"asset_no"`
	// Name 设备名称。
	Name string `json:"name"`
	// Model 型号。
	Model string `json:"model"`
	// DeptCode 科室编码。
	DeptCode string `json:"dept_code"`
	// DeptName 科室名称。
	DeptName string `json:"dept_name"`
	// Category 设备类别。
	Category string `json:"category"`
	// Status 规范化的台账状态。
	Status string `json:"status"`
	// Verdict 这一期的结论（恒为 insufficient_data）。
	Verdict string `json:"verdict"`
	// Reason 结论说明（为什么判不了）。
	Reason string `json:"reason"`
	// LastDataDay 最后一条流水的日期（YYYY-MM-DD）。
	LastDataDay string `json:"last_data_day"`
	// GapStart 中断起点（最后一个有流水的自然日的次日）。
	GapStart string `json:"gap_start"`
	// GapEnd 中断终点（评估时点当天）。
	GapEnd string `json:"gap_end"`
	// GapDays 已持续天数。
	GapDays int `json:"gap_days"`
	// BoundRows 这一期绑上这台设备的事实行数。
	BoundRows int `json:"bound_rows"`
	// EvidenceRowRefs 证据行引用（点得回原始流水行）。
	EvidenceRowRefs []string `json:"evidence_row_refs"`
}

// buildInterruptions 装配采集中断这一屏。
//
// devices 是设备目录（同一期、同一份数据），verdictByAsset 是这一期的判定
// 结论（按资产编号索引）。两处都取自同一份快照，所以这一屏与设备目录、
// 命中项永远是同一期。
func buildInterruptions(devices []DeviceRow, verdictByAsset map[string]HitRow, evalDay string) InterruptionReport {
	rep := InterruptionReport{
		EvalAt:      evalDay,
		VerdictName: "数据不全",
		Consistent:  true,
	}
	for _, d := range devices {
		switch d.IngestStatus {
		case IngestStatusInterrupted:
			// 中断的：这一行必须在判定里是数据不全。
		case IngestStatusSilent:
			rep.SilentDevices++
			continue
		default:
			continue
		}
		hit := verdictByAsset[d.AssetNo]
		if hit.Verdict != "insufficient_data" {
			// 自检位：徽标说中断、判定却不是数据不全 —— 这时不能装作没看见。
			// 行照样列出来（不藏数据），但 Consistent 置 false，界面提示
			// 「这一屏与判定不一致」。
			rep.Consistent = false
		}
		row := InterruptionRow{
			AssetNo:         d.AssetNo,
			Name:            d.Name,
			Model:           d.Model,
			DeptCode:        d.DeptCode,
			DeptName:        d.DeptName,
			Category:        d.Category,
			Status:          d.Status,
			Verdict:         hit.Verdict,
			Reason:          hit.Reason,
			LastDataDay:     d.LastDataDay,
			GapStart:        d.StoppedSince,
			GapEnd:          evalDay,
			GapDays:         d.StoppedDays,
			BoundRows:       d.BoundRows,
			EvidenceRowRefs: hit.EvidenceRowRefs,
		}
		if row.Verdict == "" {
			row.Verdict = "insufficient_data"
		}
		if row.Reason == "" {
			row.Reason = d.IngestDetail
		}
		rep.Items = append(rep.Items, row)
	}
	sort.SliceStable(rep.Items, func(i, j int) bool {
		if rep.Items[i].GapDays != rep.Items[j].GapDays {
			return rep.Items[i].GapDays > rep.Items[j].GapDays
		}
		return rep.Items[i].AssetNo < rep.Items[j].AssetNo
	})
	rep.Total = len(rep.Items)
	return rep
}

// interruptionSummary 渲染一行摘要（界面顶部那句话）。
func interruptionSummary(rep InterruptionReport) string {
	if rep.Total == 0 {
		if rep.SilentDevices > 0 {
			return fmt.Sprintf("这一期没有「报过但停了」的设备；另有 %d 台在册设备从未上报（在设备目录里按「从未上报」筛）",
				rep.SilentDevices)
		}
		return "这一期没有采集中断的设备：所有在册设备的采集都在正常上报"
	}
	return fmt.Sprintf("这一期 %d 台在册设备的数据流停了（判定为数据不全，不出闲置结论）", rep.Total)
}
