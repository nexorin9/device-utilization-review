// 判定主路径的装配：厂商流水 → 事实行 → 实体绑定 → 规则评估 → 判定。
//
// 为什么把这段抽出来：report（判定明细）与 monthly（月度清单）**要的是同一
// 批判定**。两份代码各算一遍，口径迟早会漂 —— 清单上写「闲置」而判定明细
// 里写「使用强度正常」，评审会上没人说得清哪份算数。
//
// 所以：判定只算一次，导出只做排版。

package main

import (
	"errors"
	"fmt"
	"strings"

	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/ingest/filedrop"
	"device-utilization-review/internal/rules/ruleset"
	"device-utilization-review/internal/verdict"
)

// evaluationInput 判定输入的参数集合。
type evaluationInput struct {
	// Samples 样例 / 投递目录。
	Samples string
	// Ledger 资产台账导出文件名（相对 Samples）。
	Ledger string
	// Roster 厂商设备名录文件名（相对 Samples）。
	Roster string
	// Mapping 显式映射表路径。
	Mapping string
	// Adjudications 历史裁决记录文件路径。
	Adjudications string
	// Adjudicate 本次裁决（厂商编号=资产编号，可逗号分隔多个）。
	Adjudicate string
	// AdjudicatedBy 裁决人。
	AdjudicatedBy string
	// AdjudicationNote 裁决理由。
	AdjudicationNote string
	// WindowDays 近期窗口天数（基线窗口等长）。
	WindowDays int
	// Threshold 闲置阈值比例。
	Threshold float64
	// MinCoverage 近期窗口最少有效天数。
	MinCoverage int
	// At 评估时点（留空取数据最大时间）。
	At string
	// ObservationDays 新装设备观察期天数（0 = 不启用过滤）。
	ObservationDays int
	// RuleSetPath 规则集文件路径（留空 = 窄口径直算）。
	RuleSetPath string
	// RuleID 规则集里用哪条规则。
	RuleID string
	// IncludeAmbiguous 是否把待裁决的歧义设备也列进判定清单。
	IncludeAmbiguous bool
}

// evaluationResult 判定结果与它的输入装配。
type evaluationResult struct {
	// Verdicts 判定清单。
	Verdicts []verdict.Verdict
	// Ledger 资产台账（权威实体源）。
	Ledger *entity.Ledger
	// LedgerStats 台账读取统计。
	LedgerStats ingest.CSVStats
	// FileDrop 厂商流水投递目录的读取结果。
	FileDrop *filedrop.Result
	// Catalog 厂商设备名录（可为 nil）。
	Catalog *entity.Catalog
	// Mapping 显式映射表（可为 nil）。
	Mapping *entity.Mapping
	// RosterPath 名录文件路径。
	RosterPath string
	// Built 本轮绑定结果。
	Built entity.BuildResult
	// Exclusions R6 排除态清单。
	Exclusions entity.ExclusionReport
	// DroppedFacts 因排除态被滤掉的事实行数。
	DroppedFacts int
	// BindingRate 绑定率体检结果。
	BindingRate entity.BindingRateReport
	// Facts 本次判定**实际用到**的事实行（已按 R6 排除态过滤）。
	//
	// 证据附页摊开的原始流水行必须来自这一批 —— 给了别的集合，附页里的
	// 行就跟清单里的结论对不上，那比没有附页更坏。
	Facts []ingest.FactRow
}

// evaluate 跑一遍判定主路径，返回判定与装配结果。
//
// 顺序是有讲究的：
//
//  1. 先装配绑定输入（台账 / 流水 / 名录 / 映射表 / 历史裁决）。
//  2. 再处理本次裁决 —— 裁决后这批流水才真正并入设备名下，判定要重算。
//  3. 再定口径（规则集 / 阈值 / 完备度 / 排除态），口径定了才谈得上判定。
//  4. 最后求值。R6 排除态在求值**之前**过滤：被排除的设备这一期压根不进
//     闲置判定，不是「判完了再说它不该判」。
func evaluate(in evaluationInput) (*evaluationResult, error) {
	// 台账 + 厂商流水 + 名录 + 映射表 + 历史裁决：report 与 bindrate 共用
	// 同一套装配 —— 两边的口径不能漂移。
	ctx, err := loadBindingContext(in.Samples, in.Ledger, in.Roster, in.Mapping, in.Adjudications)
	if err != nil {
		return nil, err
	}
	led := ctx.Ledger
	ledgerStats := ctx.LedgerStats
	fd := ctx.FileDrop
	catalog := ctx.Catalog
	mappingTable := ctx.Mapping
	rosterPath := ctx.RosterPath
	binder := ctx.Binder
	built := ctx.Built
	if ctx.History > 0 {
		fmt.Printf("历史裁决: %d 条（来自 %s）\n", ctx.History, in.Adjudications)
	}

	// 本次裁决：必须先有歧义队列才知道哪些行待裁决。裁决后重新算一遍判定 ——
	// 这批流水这时才真正并入设备名下，结论也随之更新。
	if strings.TrimSpace(in.Adjudicate) != "" {
		if strings.TrimSpace(in.AdjudicatedBy) == "" {
			return nil, errors.New("用了 --adjudicate 就必须给 --adjudicated-by：裁决必须能追到人")
		}
		specs, err := parseAdjudicateSpecs(in.Adjudicate)
		if err != nil {
			return nil, err
		}
		for _, spec := range specs {
			adj, merged, err := binder.Adjudicate(spec.code, spec.assetNo, in.AdjudicatedBy, in.AdjudicationNote)
			if err != nil {
				return nil, err
			}
			refs := make([]string, 0, len(adj.RowRefs))
			for _, r := range adj.RowRefs {
				refs = append(refs, r.String())
			}
			if adj.AlreadyApplied {
				fmt.Printf("裁决: %s → %s（%s）此前已裁决，本次未重复并入\n",
					adj.VendorCode, adj.AssetNo, adj.By)
				continue
			}
			fmt.Printf("裁决: %s → %s（%s），并入 %d 行；证据行 %s\n",
				adj.VendorCode, adj.AssetNo, adj.By, adj.MergedRows, strings.Join(refs, " "))
			if len(merged) > 0 {
				fmt.Printf("  裁决后这批流水并入设备 %s，重新计算判定\n", adj.AssetNo)
			}
		}
		// 重新算：这批行现在按人工确认绑定处理。
		built = binder.BuildFacts(fd.Rows)
		if in.Adjudications != "" {
			if err := entity.SaveAdjudications(in.Adjudications, binder.Adjudications()); err != nil {
				return nil, err
			}
			fmt.Printf("裁决记录已写入 %s\n", in.Adjudications)
		}
	}

	deptByAsset := map[string]string{}
	for _, a := range led.Assets() {
		deptByAsset[a.AssetNo] = a.DeptCode
	}

	opts := verdict.DefaultOptions()
	opts.WindowDays = in.WindowDays
	opts.Threshold = in.Threshold
	opts.MinCoverageDays = in.MinCoverage
	opts.DeviceCodes = built.CodesByAsset
	opts.DeptByAsset = deptByAsset

	// 完备度口径（R7）：默认口径 + 命令行的最低覆盖天数。
	// 给了规则集就以规则集为准 —— 规则集是设备科书面选定并署名的口径。
	policy := verdict.DefaultCompletenessPolicy()
	if in.MinCoverage > 0 {
		policy.MinCoverageDays = in.MinCoverage
	}
	opts.Completeness = policy

	// 来源质量：坏行占比按来源（厂商投递的每一份文件）统计。
	//
	// 不按设备分摊 —— 脏行常常连设备编号都认不出（时间坏掉、数量不是
	// 数字），按设备分摊是假精确。设备科问「这台机器为什么判数据不全」，
	// 答案要能落到「哪个厂商的这份文件坏了」这一级。
	opts.SourceQuality = sourceQualities(fd)

	// 未裁决的歧义：候选设备这一期「说不准」——
	//
	// 那批流水在裁决前不并入任何设备，但它可能就是候选设备自己的。判它
	// 「闲置」有可能把一台还在用的设备报成闲置（错判代价远大于漏判），
	// 所以候选设备这一期判数据不全，等人裁决。
	opts.AmbiguityHits = ambiguityHitsByAsset(built)

	// 规则集绑定：给了 --rule-set，判定就记着「是哪一版口径算出来的」。
	//
	// 窄口径直算只支持自身同期基线，所以只认这一种基线的规则；认不出就
	// 明说，不悄悄按错的基线算 —— 结论要回放，口径含糊了就没法回放。
	if strings.TrimSpace(in.RuleSetPath) != "" {
		set, err := ruleset.Load(in.RuleSetPath)
		if err != nil {
			return nil, fmt.Errorf("装载规则集 %s 失败: %w", in.RuleSetPath, err)
		}
		rule, err := pickNarrowRule(set, in.RuleID)
		if err != nil {
			return nil, err
		}
		opts.Threshold = rule.Threshold
		opts.RuleSetID = set.ID
		opts.RuleSetVersion = set.Version
		opts.RuleID = rule.ID
		// 判定要能回答「凭什么这么说」：表达式原文、依据条款、基线口径版本
		// 三样都跟着判定一起走，评审材料上不用再翻规则 YAML。
		opts.BasisExpr = rule.Expr
		opts.BasisClauseID = rule.Labels["basis"]
		opts.BaselineVersion = set.BaselineVersion
		// 完备度口径跟着规则集走：规则集里写了什么就算什么。
		// 没写就用默认口径（internal/verdict 的默认版本）。
		opts.Completeness = set.Completeness
		fmt.Printf("口径: 规则集 %s ｜ 版本 %s ｜ 规则 %s ｜ 阈值 %.4g ｜ 基线 %s（口径版本 %s）\n",
			set.ID, set.Version, rule.ID, rule.Threshold, rule.Baseline, set.BaselineVersion)
	}
	fmt.Printf("完备度口径: %s\n", opts.Completeness.Describe())
	if in.At != "" {
		t, err := parseEvalTime(in.At)
		if err != nil {
			return nil, err
		}
		opts.EvalTime = t
	}
	if opts.EvalTime.IsZero() {
		opts.EvalTime = verdict.EvalTimeOf(built.Facts)
	}

	// R6 排除态：调拨在途 / 返修停机 / 季节性停用 / 新装未满观察期的设备，
	// 这一期不进闲置判定。评估时点与判定用同一个 —— 两边时点不一致时，
	// 「观察期未满」与「近期窗口」会对不上同一段数据。
	exclusions := entity.EvaluateExclusions(led, entity.ExclusionOptions{
		Observation: entity.ObservationPolicy{
			Days:   in.ObservationDays,
			Source: "命令行参数 --observation-days（规则集落地后由规则 YAML 的 observation_days 给出）",
		},
		EvalTime:    opts.EvalTime,
		DeviceCodes: built.CodesByAsset,
	})
	facts, dropped := entity.FilterExcludedFacts(built.Facts, exclusions)

	vs := verdict.Evaluate(facts, opts)

	// 待裁决的歧义设备：加 --include-ambiguous 才列进同一张清单，结论是
	// ambiguous —— 既不是闲置也不是没闲置，是「还判不了」。默认不列：
	// 判定清单默认只放已经绑定到台账的设备，歧义归歧义区。
	if in.IncludeAmbiguous && built.Queue != nil {
		for _, e := range built.Queue.Entries() {
			if e.Adjudication != nil {
				continue // 已裁决：这批行已并入设备名下，走正常判定
			}
			cands := make([]string, 0, len(e.Candidates))
			for _, c := range e.Candidates {
				cands = append(cands, c.Asset.AssetNo)
			}
			vs = append(vs, verdict.AmbiguousVerdict(e.VendorCode, cands, e.RowRefs, opts))
		}
	}

	// 绑定率：这套判定口径覆盖了多少设备。判定清单干净不等于覆盖面广 ——
	// 绑定成功率低意味着闲置结论只覆盖了全院设备的一小部分。
	rate := entity.BuildBindingRateReport(led, built.Outcomes)

	return &evaluationResult{
		Verdicts:     vs,
		Ledger:       led,
		LedgerStats:  ledgerStats,
		FileDrop:     fd,
		Catalog:      catalog,
		Mapping:      mappingTable,
		RosterPath:   rosterPath,
		Built:        built,
		Exclusions:   exclusions,
		DroppedFacts: dropped,
		BindingRate:  rate,
		Facts:        facts,
	}, nil
}
