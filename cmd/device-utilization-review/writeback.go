package main

// writeback 子命令：人工确认之后把「建议状态」写回资产台账，并管住
// 写回状态机。
//
// 为什么要有这条命令：工单派出去只解决了一半 —— 临床科室知道这台设备
// 疑似闲置了，但**台账上的状态还没改**。台账不改，下次盘点还是「在用」，
// 闲置设备继续躺在账上。要把状态改掉，改的动作必须满足三件事：
//
//  1. **有人确认过**：没确认人就不许写台账。
//  2. **写的是建议不是结论**：台账上标 product_suggestion，设备科
//     拍板后才算推进 —— 本产品只建议，不替设备科推进台账五态。
//  3. **能退回来**：结论被推翻时把工单关掉、台账状态回退到回写前的值，
//     并记下原因。没原因的撤回等于把一条结论悄悄抹掉。
//
// 命令示例：
//
//	# 人工确认一条命中（hit_pending → confirmed）
//	go run ./cmd/device-utilization-review writeback confirm \
//	  --device VN-8821 --asset ZC-2021-0188 --rule R5-idle \
//	  --rule-set-version 2026-01-15 --window-start 2026-05-01 --window-end 2026-05-30 \
//	  --confirmed-by "设备科 李工" --status 闲置 --evidence vendor_usage.csv:41
//
//	# 把建议状态写回台账（confirmed → dispatched）
//	go run ./cmd/device-utilization-review writeback apply \
//	  --device VN-8821 --asset ZC-2021-0188 --rule R5-idle \
//	  --rule-set-version 2026-01-15 --window-start 2026-05-01 --window-end 2026-05-30 \
//	  --ticket-no ITSM-000001 --status 闲置 --evidence vendor_usage.csv:41
//
//	# 结论被推翻，撤回（dispatched → reverted）：关工单 + 台账状态回退
//	go run ./cmd/device-utilization-review writeback revert \
//	  --device VN-8821 --asset ZC-2021-0188 --rule R5-idle \
//	  --rule-set-version 2026-01-15 --window-start 2026-05-01 --window-end 2026-05-30 \
//	  --reason "经核实设备在正常使用" --by "设备科 李工"
//
//	# 查这台设备这一期的写回台账
//	go run ./cmd/device-utilization-review writeback status \
//	  --device VN-8821 --rule R5-idle --window-start 2026-05-01 --window-end 2026-05-30

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"device-utilization-review/internal/audit"
	"device-utilization-review/internal/config"
	"device-utilization-review/internal/dispatch"
)

// defaultWriteLogPath 写回台账默认路径。
const defaultWriteLogPath = "data/dispatch/write-log.json"

// runWriteback 写回台账与写回状态机。
func runWriteback(args []string) error {
	if len(args) == 0 {
		return errors.New("writeback 要给动作：confirm / apply / revert / dismiss / status")
	}
	action := args[0]
	rest := args[1:]

	fs := flag.NewFlagSet("writeback "+action, flag.ContinueOnError)
	configPath := fs.String("config", "", "配置文件路径（缺省 config/config.yaml，不存在则用内置默认值）")
	logPath := fs.String("log", defaultWriteLogPath, "写回台账路径（JSON）")
	conflictsPath := fs.String("conflicts", defaultConflictQueuePath, "冲突队列路径（JSON）")
	device := fs.String("device", "", "厂商侧设备编号（必填）")
	asset := fs.String("asset", "", "权威实体键：台账资产编号（必填）")
	rule := fs.String("rule", "", "命中的规则 id（必填）")
	ruleSetVersion := fs.String("rule-set-version", "", "产出该判定的规则集版本（必填）")
	windowStart := fs.String("window-start", "", "近期窗口起（YYYY-MM-DD，必填）")
	windowEnd := fs.String("window-end", "", "近期窗口止（YYYY-MM-DD，必填）")
	status := fs.String("status", "",
		"目标状态（在用 / 闲置 / 调拨 / 返修 / 报废）：apply 时是建议写进台账的状态，revert 时是要退回的状态")
	statusReason := fs.String("status-reason", "", "状态变更原因（留空按默认口径生成）")
	statusSource := fs.String("status-source", dispatch.StatusSourceProductSuggestion,
		"状态来源：product_suggestion（产品建议，默认）| ledger_admin（设备科手工改）")
	evidence := fs.String("evidence", "", "证据行引用，逗号分隔（如 vendor_usage.csv:41,vendor_usage.csv:42）")
	ticketNo := fs.String("ticket-no", "", "关联的 ITSM 工单号（apply 时给，revert 时从台账里取）")
	confirmedBy := fs.String("confirmed-by", "", "人工确认人（confirm 必填）")
	by := fs.String("by", "", "操作人（revert / dismiss 必填）")
	reason := fs.String("reason", "", "原因（revert / dismiss 必填）")
	all := fs.Bool("all", false, "列出全部写回记录")
	auditChain := fs.String("audit-chain", "",
		"审计链路径（给了就把这次写回动作记进审计链：确认 / 回写 / 撤回 / 驳回各留一条）")
	dryRun := fs.Bool("dry-run", false, "只打印将要发出的台账回写请求体，不发外呼")
	if err := fs.Parse(rest); err != nil {
		return err
	}

	ctx := context.Background()
	log := dispatch.NewFileWriteLogStore(*logPath)

	switch action {
	case "status":
		return runWritebackStatus(ctx, log, *conflictsPath, *device, *rule, *windowStart, *windowEnd, *all)
	case "confirm", "apply", "revert", "dismiss":
	default:
		return fmt.Errorf("writeback 动作不认识：%s（可选：confirm / apply / revert / dismiss / status）", action)
	}

	// 必填项：缺一项就报清楚缺哪个，不发半次请求。
	missing := make([]string, 0, 8)
	for _, c := range []struct {
		val  string
		name string
	}{
		{*device, "--device"},
		{*asset, "--asset"},
		{*rule, "--rule"},
		{*ruleSetVersion, "--rule-set-version"},
		{*windowStart, "--window-start"},
		{*windowEnd, "--window-end"},
	} {
		if strings.TrimSpace(c.val) == "" {
			missing = append(missing, c.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("writeback %s 缺必填参数：%s", action, strings.Join(missing, "、"))
	}

	rows := splitEvidence(*evidence)
	base := dispatch.WriteRequest{
		DeviceCode:     strings.TrimSpace(*device),
		AssetNo:        strings.TrimSpace(*asset),
		RuleID:         strings.TrimSpace(*rule),
		RuleSetVersion: strings.TrimSpace(*ruleSetVersion),
		WindowStart:    strings.TrimSpace(*windowStart),
		WindowEnd:      strings.TrimSpace(*windowEnd),
		EvidenceRefs:   rows,
	}

	// 干跑：把将要发出去的请求体原样打出来，不发外呼。
	if *dryRun {
		return runWritebackDryRun(action, base, *status, *statusReason, *statusSource, rows)
	}

	cfg, err := loadRuntimeConfig(*configPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(cfg.Ingest.AssetBaseURL) == "" {
		return errors.New("台账接口地址没配（ingest.asset_base_url）：没有地址就写不回台账")
	}
	store := cfg.CredentialStore(lookupEnv)
	assetClient := dispatch.NewAssetClient(dispatch.AssetOptions{
		BaseURL:        cfg.Ingest.AssetBaseURL,
		TokenProvider:  store,
		TokenEnv:       cfg.Credentials.AssetTokenEnv,
		Timeout:        time.Duration(cfg.Ingest.RequestTimeout),
		ConnectTimeout: 3 * time.Second,
		MaxRetries:     cfg.Ingest.MaxRetries,
	})

	// 工单关闭客户端只有撤回路径用得上；没配工单地址就不造它。
	var closer dispatch.TicketCloser
	if strings.TrimSpace(cfg.Ingest.ITSMBaseURL) != "" {
		itsm := dispatch.NewITSMClient(dispatch.ITSMOptions{
			BaseURL:        cfg.Ingest.ITSMBaseURL,
			TokenProvider:  store,
			TokenEnv:       cfg.Credentials.ITSMTokenEnv,
			Timeout:        time.Duration(cfg.Ingest.RequestTimeout),
			ConnectTimeout: 3 * time.Second,
			MaxRetries:     cfg.Ingest.MaxRetries,
		})
		closer = itsm
	}

	conflicts := dispatch.NewConflictQueue(*conflictsPath)
	w := dispatch.NewWriteBacker(log, assetClient, closer, conflicts)

	switch action {
	case "confirm":
		// 先登记命中（hit_pending）再确认（confirmed）：确认动作本身要把
		// 「这条判定存在」这件事落进写回台账，否则后面的 apply / revert
		// 找不到对应的记录。
		if _, err := w.Register(ctx, dispatch.ConfirmRequest{
			WriteRequest:    base,
			SuggestedStatus: strings.TrimSpace(*status),
		}); err != nil {
			return err
		}
		res, err := w.Confirm(ctx, dispatch.ConfirmRequest{
			WriteRequest:    base,
			ConfirmedBy:     strings.TrimSpace(*confirmedBy),
			SuggestedStatus: strings.TrimSpace(*status),
		})
		if err != nil {
			return err
		}
		fmt.Printf("已人工确认: %s\n", res.Record.Summary())
		fmt.Printf("确认人: %s\n", res.Record.ConfirmedBy)
		fmt.Printf("写回台账: %s\n", log.Path())
		if err := appendWritebackAudit(*auditChain, res.Record, audit.EventConfirmed,
			audit.TransitionHitPendingToConfirmed, "人工确认这条闲置嫌疑", time.Now().UTC()); err != nil {
			return err
		}
		return nil

	case "apply":
		res, err := w.Apply(ctx, dispatch.ApplyRequest{
			WriteRequest: base,
			TicketNo:     strings.TrimSpace(*ticketNo),
			Status:       strings.TrimSpace(*status),
			StatusReason: strings.TrimSpace(*statusReason),
			StatusSource: strings.TrimSpace(*statusSource),
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "回写台账失败: %v\n", err)
			fmt.Fprintf(os.Stderr, "写回台账: %s（失败原因已落盘）\n", log.Path())
			if dispatch.IsAssetConflict(err) {
				fmt.Fprintf(os.Stderr, "台账已被他人改动，已挂进冲突队列待裁决: %s\n", conflicts.Path())
			}
			return err
		}
		if res.Reused {
			fmt.Println("复用既有回写（未再发外呼）")
		}
		printWriteRecord(res.Record)
		fmt.Printf("写回台账: %s\n", log.Path())
		if err := appendWritebackAudit(*auditChain, res.Record, audit.EventLedgerWritten,
			"confirmed→dispatched", "台账状态回写完成（建议 "+res.Record.AppliedStatus+"）", time.Now().UTC()); err != nil {
			return err
		}
		return nil

	case "revert":
		res, err := w.Revert(ctx, dispatch.RevertRequest{
			WriteRequest: base,
			Reason:       strings.TrimSpace(*reason),
			By:           strings.TrimSpace(*by),
			StatusSource: strings.TrimSpace(*statusSource),
			// --status 在撤回时是「要退回的状态」：写回时台账读接口不可用、
			// 原状态没记下来时，靠它明确指定退回到哪儿。
			Status: strings.TrimSpace(*status),
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "撤回失败: %v\n", err)
			return err
		}
		if res.Reused {
			fmt.Println("这条已经撤回过了（未再发外呼）")
		}
		printWriteRecord(res.Record)
		fmt.Printf("写回台账: %s\n", log.Path())
		if err := appendWritebackAudit(*auditChain, res.Record, audit.EventReverted,
			audit.TransitionDispatchedToReverted, "撤回这条结论: "+res.Record.RevertReason, time.Now().UTC()); err != nil {
			return err
		}
		return nil

	case "dismiss":
		res, err := w.Dismiss(ctx, dispatch.DismissRequest{
			WriteRequest: base,
			Reason:       strings.TrimSpace(*reason),
			By:           strings.TrimSpace(*by),
		})
		if err != nil {
			return err
		}
		fmt.Printf("已驳回: %s\n", res.Record.Summary())
		fmt.Printf("驳回原因: %s\n", res.Record.DismissReason)
		fmt.Printf("写回台账: %s\n", log.Path())
		if err := appendWritebackAudit(*auditChain, res.Record, audit.EventDismissed,
			audit.TransitionHitPendingToDismissed, "驳回这条闲置嫌疑: "+res.Record.DismissReason, time.Now().UTC()); err != nil {
			return err
		}
		return nil
	}
	return nil
}

// runWritebackDryRun 干跑：打印将要发出去的台账回写请求体。
func runWritebackDryRun(action string, base dispatch.WriteRequest, status, reason, source string,
	rows []string) error {

	fmt.Printf("动作: %s\n", action)
	fmt.Printf("设备: %s（资产 %s）｜规则 %s｜规则集 %s｜窗口 %s~%s\n",
		base.DeviceCode, base.AssetNo, base.RuleID, base.RuleSetVersion, base.WindowStart, base.WindowEnd)
	fmt.Printf("目标状态: %s（来源 %s）\n", orDash(status), source)
	if strings.TrimSpace(reason) != "" {
		fmt.Printf("状态变更原因: %s\n", reason)
	}
	fmt.Println("--- 证据行 ---")
	for _, r := range rows {
		fmt.Println("  " + r)
	}
	fmt.Println("--- 台账回写请求体（干跑，未发出）---")
	fmt.Printf("PATCH /api/v1/assets/%s\n", base.AssetNo)
	fmt.Printf("  status          = %s\n", orDash(status))
	fmt.Printf("  status_source   = %s\n", source)
	fmt.Printf("  status_reason   = %s\n", orDash(reason))
	fmt.Printf("  rule_set_version= %s\n", base.RuleSetVersion)
	fmt.Printf("  evidence_refs   = %v\n", rows)
	return nil
}

// runWritebackStatus 查写回台账与冲突队列。
func runWritebackStatus(ctx context.Context, log *dispatch.FileWriteLogStore, conflictsPath,
	device, rule, windowStart, windowEnd string, all bool) error {

	if strings.TrimSpace(conflictsPath) != "" {
		if err := printConflicts(ctx, conflictsPath); err != nil {
			return err
		}
		if !all && strings.TrimSpace(device) == "" {
			return nil
		}
	}
	switch {
	case all:
		recs, err := log.List(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("写回台账: %s\n", log.Path())
		if len(recs) == 0 {
			fmt.Println("（还没有回写过台账）")
			return nil
		}
		fmt.Printf("%-16s %-14s %-13s %-10s %-18s %s\n", "设备", "规则", "状态", "台账状态", "来源", "窗口")
		for _, r := range recs {
			fmt.Printf("%-16s %-14s %-13s %-10s %-18s %s~%s\n",
				r.DeviceCode, r.RuleID, r.State, orDash(r.RemoteStatus),
				orDash(r.StatusSource), r.WindowStart, r.WindowEnd)
		}
		return nil
	case strings.TrimSpace(device) != "":
		key, err := dispatch.IdempotencyKey(dispatch.KeyInput{
			DeviceCode:  device,
			RuleID:      rule,
			WindowStart: windowStart,
			WindowEnd:   windowEnd,
		})
		if err != nil {
			return err
		}
		rec, found, err := log.Lookup(ctx, key)
		if err != nil {
			return err
		}
		fmt.Printf("写回台账: %s\n", log.Path())
		fmt.Printf("幂等键: %s\n", key)
		if !found {
			fmt.Println("查无记录: 这台设备在这个窗口上还没有回写过台账")
			return nil
		}
		printWriteRecord(rec)
		return nil
	default:
		return errors.New("要给 --device（连同 --rule / --window-start / --window-end）按幂等键查，或给 --all 列全部记录")
	}
}

// printWriteRecord 打印一条写回记录。
func printWriteRecord(r dispatch.WriteRecord) {
	fmt.Printf("状态: %s\n", writeStateText(r.State))
	fmt.Printf("设备: %s（资产 %s）\n", r.DeviceCode, orDash(r.AssetNo))
	fmt.Printf("规则: %s（规则集 %s）\n", r.RuleID, orDash(r.RuleSetVersion))
	fmt.Printf("窗口: %s ~ %s\n", r.WindowStart, r.WindowEnd)
	fmt.Printf("台账状态: %s（来源 %s）\n", orDash(r.RemoteStatus), orDash(r.StatusSource))
	if r.PreviousStatus != "" {
		fmt.Printf("回写前的原状态: %s\n", r.PreviousStatus)
	}
	if r.TicketNo != "" {
		fmt.Printf("工单号: %s\n", r.TicketNo)
	}
	if r.ConfirmedBy != "" {
		fmt.Printf("确认人: %s（%s）\n", r.ConfirmedBy, formatDispatchTime(r.ConfirmedAt))
	}
	if r.RevertReason != "" {
		fmt.Printf("撤回原因: %s（%s）\n", r.RevertReason, formatDispatchTime(r.RevertedAt))
	}
	if r.DismissReason != "" {
		fmt.Printf("驳回原因: %s（%s）\n", r.DismissReason, formatDispatchTime(r.DismissedAt))
	}
	if r.LastError != "" {
		fmt.Printf("最近失败: %s\n", r.LastError)
	}
	if len(r.Transitions) > 0 {
		fmt.Println("--- 状态迁移留痕 ---")
		for i, tr := range r.Transitions {
			fmt.Printf("  %d. %s → %s｜%s｜%s\n", i+1, orDash(tr.From), tr.To,
				formatDispatchTime(tr.At), orDash(tr.By))
			if tr.Reason != "" {
				fmt.Printf("     原因: %s\n", tr.Reason)
			}
			if tr.StatusBefore != "" || tr.StatusAfter != "" {
				fmt.Printf("     台账状态: %s → %s\n", orDash(tr.StatusBefore), orDash(tr.StatusAfter))
			}
		}
	}
}

// writeStateText 写回状态的中文说法。
func writeStateText(state string) string {
	switch state {
	case dispatch.WriteStateHitPending:
		return "已命中，待人工确认"
	case dispatch.WriteStateConfirmed:
		return "已人工确认（还没写台账）"
	case dispatch.WriteStateDispatched:
		return "已派出（工单已发，台账建议状态已写）"
	case dispatch.WriteStateReverted:
		return "已撤回（工单已关，台账状态已回退）"
	case dispatch.WriteStateDismissed:
		return "已驳回（旁路，没派单也没写台账）"
	case "":
		return "（未登记）"
	default:
		return state
	}
}

// 编译期断言：配置层的凭据读取器满足写回层的凭据读取接口。
var _ dispatch.TokenProvider = (*config.CredentialStore)(nil)
