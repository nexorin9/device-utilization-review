package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"device-utilization-review/internal/audit"
	"device-utilization-review/internal/dispatch"
	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/verdict"
)

// defaultAuditChainPath 审计链默认路径。
//
// 与派单台账、冲突队列放在一起（data/ 下按用途分目录）：这三样是
// 「写回腿」的一套东西 —— 派过没有、卡在哪、留了什么痕。
const defaultAuditChainPath = "data/audit/chain.jsonl"

// runAudit 查审计链：校验完整性 / 回放一台设备的轨迹 / 按条件列条目。
//
// 这条命令回答设备科最会问的三句：
//
//	「这台设备这一期到底怎么回事？」   → --device 回放轨迹
//	「去年这个月判闲置的都派单了吗？」 → --rule + --from/--to 查条目
//	「审计链有没有被人动过？」         → --verify 校验完整性
//
// 链是只增不改的：任何一条结论都能顺着链序号回指到「哪份文件、哪条规则、
// 哪几行原始数据、谁确认的、工单号多少、中途撤没撤」。
func runAudit(args []string) error {
	fs := flag.NewFlagSet("audit", flag.ContinueOnError)
	chainPath := fs.String("chain", defaultAuditChainPath, "审计链路径（JSONL，一行一条）")
	verify := fs.Bool("verify", false, "校验链完整性（截断 / 跳号 / 被改过）")
	device := fs.String("device", "", "回放这台设备的完整轨迹（厂商编号或资产编号）")
	rule := fs.String("rule", "", "只看这条规则 id 的留痕")
	event := fs.String("event", "", "只看这一类事件（verdict_hit / confirmed / dispatched / reverted …）")
	from := fs.String("from", "", "起始时点（RFC3339 或 YYYY-MM-DD，含）")
	to := fs.String("to", "", "截止时点（RFC3339 或 YYYY-MM-DD，含）")
	limit := fs.Int("limit", 0, "最多返回多少条（0 = 不限）")
	asJSON := fs.Bool("json", false, "输出机器可读 JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}

	chain := audit.NewChain(*chainPath)
	if err := chain.Load(); err != nil {
		return err
	}

	// 校验：链有问题时**不静默接受** —— 报给人看，退出码非零。
	if *verify {
		res := chain.Verify()
		if *asJSON {
			return printJSON(res)
		}
		printVerify(res)
		if !res.OK {
			return errors.New("审计链校验没通过：链上有问题，逐条列在上面")
		}
		return nil
	}

	// 回放：按设备把整条轨迹拉出来。
	if strings.TrimSpace(*device) != "" {
		traj := chain.Replay(strings.TrimSpace(*device))
		if *asJSON {
			return printJSON(traj)
		}
		printTrajectory(traj)
		return nil
	}

	// 列条目：至少要给一个条件，不然链一大就刷屏。
	if strings.TrimSpace(*rule) == "" && strings.TrimSpace(*event) == "" &&
		strings.TrimSpace(*from) == "" && strings.TrimSpace(*to) == "" {
		return errors.New("要给 --device 回放轨迹、--rule / --event / --from / --to 查条目，或给 --verify 校验链")
	}
	filter := audit.Filter{
		RuleID: strings.TrimSpace(*rule),
		Event:  strings.TrimSpace(*event),
		Limit:  *limit,
	}
	var err error
	if filter.From, err = parseAuditTime(*from); err != nil {
		return err
	}
	if filter.To, err = parseAuditTime(*to); err != nil {
		return err
	}
	entries := chain.Query(filter)
	if *asJSON {
		return printJSON(entries)
	}
	printEntries(chain, entries)
	return nil
}

// parseAuditTime 解析时点（RFC3339 或 YYYY-MM-DD）。
func parseAuditTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("时点 %q 看不懂：要 RFC3339（如 2026-01-15T00:00:00Z）或 YYYY-MM-DD", s)
}

// printVerify 打印校验结果。
func printVerify(res audit.VerifyResult) {
	fmt.Printf("审计链条目数: %d\n", res.Entries)
	fmt.Printf("链外锚点: %s\n", res.HeadPath)
	if res.HeadSeq > 0 {
		fmt.Printf("锚点记的链尾: 第 %d 条（哈希 %s）\n", res.HeadSeq, shortHash(res.HeadHash))
	}
	if res.OK {
		fmt.Println("校验结果: 完好（序号连续、哈希自洽、锚点对得上）")
		return
	}
	fmt.Printf("校验结果: 发现 %d 处问题\n", len(res.Issues))
	for _, is := range res.Issues {
		fmt.Printf("  - [%s] 第 %d 条: %s\n", is.Kind, is.Seq, is.Detail)
	}
}

// printTrajectory 打印一台设备的轨迹。
func printTrajectory(traj audit.Trajectory) {
	if len(traj.Steps) == 0 {
		fmt.Printf("审计链里没有这台设备（%s）的留痕\n", traj.DeviceKey)
		return
	}
	fmt.Printf("设备 %s 的判定与派单轨迹（共 %d 步）\n", traj.DeviceKey, len(traj.Steps))
	if traj.RuleID != "" {
		fmt.Printf("规则 %s", traj.RuleID)
		if traj.RuleSetVersion != "" {
			fmt.Printf("｜规则集版本 %s", traj.RuleSetVersion)
		}
		fmt.Println()
	}
	for _, s := range traj.Steps {
		fmt.Printf("  #%d %s %s", s.Seq, s.At.Format("2006-01-02 15:04"), s.Event)
		if s.StateTransition != "" {
			fmt.Printf("（%s）", s.StateTransition)
		}
		if s.ConfirmedBy != "" {
			fmt.Printf("｜确认人 %s", s.ConfirmedBy)
		}
		if s.TicketNo != "" {
			fmt.Printf("｜工单号 %s", s.TicketNo)
		}
		if len(s.EvidenceRefs) > 0 {
			fmt.Printf("｜证据行 %d 条", len(s.EvidenceRefs))
		}
		if s.Note != "" {
			fmt.Printf("｜%s", s.Note)
		}
		fmt.Println()
	}
	if traj.FinalState != "" {
		fmt.Printf("最终状态: %s\n", traj.FinalState)
	}
	if len(traj.EvidenceRefs) > 0 {
		fmt.Printf("证据行: %s\n", strings.Join(traj.EvidenceRefs, ", "))
	}
}

// printEntries 打印查到的条目。
func printEntries(chain *audit.Chain, entries []audit.Entry) {
	fmt.Printf("查到 %d 条留痕\n", len(entries))
	for _, e := range entries {
		key := e.AssetNo
		if key == "" {
			key = e.DeviceCode
		}
		fmt.Printf("  #%d %s %-18s %-14s", e.Seq, e.At.Format("2006-01-02 15:04"), e.Event, key)
		if e.RuleID != "" {
			fmt.Printf(" 规则 %s", e.RuleID)
		}
		if e.ConfirmedBy != "" {
			fmt.Printf(" 确认人 %s", e.ConfirmedBy)
		}
		if e.TicketNo != "" {
			fmt.Printf(" 工单 %s", e.TicketNo)
		}
		if len(e.FactRowRefs) > 0 {
			fmt.Printf(" 证据行 %d 条", len(e.FactRowRefs))
		}
		fmt.Println()
	}
	counts := chain.CountByEvent()
	fmt.Println("事件分布:")
	for _, ev := range []string{
		audit.EventVerdictHit, audit.EventVerdictCleared, audit.EventConfirmed,
		audit.EventDispatched, audit.EventDispatchFailed, audit.EventLedgerWritten,
		audit.EventReverted,
	} {
		if n, ok := counts[ev]; ok {
			fmt.Printf("  %-18s %d 条\n", ev, n)
		}
	}
}

// printJSON 输出机器可读 JSON。
func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// shortHash 短哈希（命令行显示用）。
func shortHash(h string) string {
	if len(h) <= 12 {
		return h
	}
	return h[:12]
}

// appendVerdictAudit 把这一期的判定写进审计链，返回新增条数。
//
// 写进去的是什么：每条判定一条留痕，含规则 id、表达式原文、阈值、基线口径
// 版本、证据行引用、绑定来源、判定窗口 —— 三个月后有人问「这台设备这一期
// 为什么判闲置」，链上这一条就是答案。
//
// 同一台设备、同一规则、同一窗口反复跑 report 不会重复写：去重键认得出
// 「这是同一件事」，链只留第一条。
func appendVerdictAudit(path string, vs []verdict.Verdict, bindSources map[string]string) (int, error) {
	chain := audit.NewChain(path)
	if err := chain.Load(); err != nil {
		return 0, err
	}
	written := 0
	for _, v := range vs {
		event := audit.EventVerdictCleared
		if v.Verdict == verdict.VerdictIdle {
			event = audit.EventVerdictHit
		}
		note := v.Reason
		if note == "" {
			note = v.IncompleteLabel
		}
		before := chain.Len()
		entry := audit.Entry{
			Event:               event,
			DeviceCode:          v.DeviceCode,
			AssetNo:             v.AssetNo,
			RuleSetID:           v.RuleSetID,
			RuleSetVersion:      v.RuleSetVersion,
			RuleID:              v.BasisRule,
			Expr:                v.BasisExpr,
			BaselineAlgorithm:   v.BaselineAlgo,
			BaselineVersion:     v.BaselineVersion,
			Threshold:           v.BasisThreshold,
			ThresholdLine:       v.BaselineValue * v.BasisThreshold,
			FactRowRefs:         append([]string(nil), v.EvidenceRowRefs...),
			EntityBindingSource: bindSources[v.AssetNo],
			WindowStart:         v.Window.Start,
			WindowEnd:           v.Window.End,
			Verdict:             v.Verdict,
			Note:                note,
		}
		if _, err := chain.Append(entry); err != nil {
			return written, err
		}
		if chain.Len() > before {
			written++
		}
	}
	return written, nil
}

// bindingSourceByAsset 汇总每台设备的绑定来源（资产编号 → 绑定来源）。
//
// 一台设备可能有多条流水、多种来源；这里取第一条已绑定记录 —— 审计要回答
// 「这台设备是怎么绑上的」，答到「一级显式映射 / 一级规则匹配 / 人工确认」
// 这一级就够了。
func bindingSourceByAsset(built entity.BuildResult) map[string]string {
	out := make(map[string]string, len(built.Bindings))
	for _, b := range built.Bindings {
		if b.AssetNo == "" || b.Source == "" {
			continue
		}
		if _, ok := out[b.AssetNo]; !ok {
			out[b.AssetNo] = b.Source
		}
	}
	return out
}

// auditChainLen 数链上有多少条（读不出来时返回 0）。
func auditChainLen(path string) int {
	chain := audit.NewChain(path)
	if err := chain.Load(); err != nil {
		return 0
	}
	return chain.Len()
}

// appendWritebackAudit 把一次写回动作记进审计链。
//
// path 为空时什么都不做（没接审计链的命令不报错）。
//
// 状态迁移串来自写回状态机：确认 / 回写 / 撤回 / 驳回各推进一个状态，
// 链上留着这些迁移，「这条结论后来怎么了」才答得出来。
func appendWritebackAudit(path string, rec dispatch.WriteRecord, event, transition, note string,
	at time.Time) error {

	if strings.TrimSpace(path) == "" {
		return nil
	}
	chain := audit.NewChain(path)
	if err := chain.Load(); err != nil {
		return err
	}
	_, err := chain.Append(audit.Entry{
		Event:           event,
		DeviceCode:      rec.DeviceCode,
		AssetNo:         rec.AssetNo,
		RuleID:          rec.RuleID,
		RuleSetVersion:  rec.RuleSetVersion,
		FactRowRefs:     append([]string(nil), rec.EvidenceRefs...),
		StateTransition: transition,
		ConfirmedBy:     rec.ConfirmedBy,
		ConfirmedAt:     rec.ConfirmedAt,
		DispatchedAt:    rec.DispatchedAt,
		TicketNo:        rec.TicketNo,
		IdempotencyKey:  rec.IdempotencyKey,
		WindowStart:     rec.WindowStart,
		WindowEnd:       rec.WindowEnd,
		Note:            note,
		At:              at,
	})
	return err
}
