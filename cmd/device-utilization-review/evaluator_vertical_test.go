package main

import (
	"fmt"
	"testing"

	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/rules/deviceql"
	"device-utilization-review/internal/verdict"
)

// 求值器与竖切直算的一致性回归。
//
// 竖切（任务 1）是最窄口径的手工直算：近期日均 < 自身同期基线 × 阈值。
// 声明式求值器接上之后，**同一批设备、同一批事实、同一结论** —— 这是引擎
// 能不能上线的第一道关：引擎算出来的结论跟人工直算对不上，前面九轮的
// 接入、绑定、存储全都不算数。
//
// 这条测试守的是「换实现不换口径」，不是「引擎能跑」。

// realSamplesDir 竖切产出的真实形态样例目录（相对本包）。
const realSamplesDir = "../../tests/samples"

// narrowRuleExpr 按判定参数拼出窄口径规则表达式。
//
// 参数来自判定参数本身（窗口天数、阈值），不是写死的常量 —— 口径一改，
// 表达式跟着改，两边永远对得上。
func narrowRuleExpr(windowDays int, threshold float64) string {
	return fmt.Sprintf("avg_over_time(usage_count[%dd]) < baseline_self(usage_count[%dd]) * %g",
		windowDays, windowDays, threshold)
}

// TestEvaluatorReproducesVerticalSliceVerdicts 求值器在窄口径规则上复现竖切结论。
func TestEvaluatorReproducesVerticalSliceVerdicts(t *testing.T) {
	ctx, err := loadBindingContext(realSamplesDir, ledgerFileName, rosterFileName, "", "")
	if err != nil {
		t.Fatalf("装载样例失败: %v", err)
	}

	deptByAsset := map[string]string{}
	for _, a := range ctx.Ledger.Assets() {
		deptByAsset[a.AssetNo] = a.DeptCode
	}

	// 判定参数与 runReport 同一套（竖切基线）。
	opts := verdict.DefaultOptions()
	opts.DeviceCodes = ctx.Built.CodesByAsset
	opts.DeptByAsset = deptByAsset
	opts.EvalTime = verdict.EvalTimeOf(ctx.Built.Facts)

	// R6 排除态：与 runReport 同一口径过滤，两边看同一批事实。
	exclusions := entity.EvaluateExclusions(ctx.Ledger, entity.ExclusionOptions{
		Observation: entity.ObservationPolicy{
			Days:   60,
			Source: "一致性回归：观察期 60 天（与 runReport 同口径）",
		},
		EvalTime:    opts.EvalTime,
		DeviceCodes: ctx.Built.CodesByAsset,
	})
	facts, dropped := entity.FilterExcludedFacts(ctx.Built.Facts, exclusions)
	if dropped == 0 {
		t.Log("本批样例没有设备被排除态滤掉（排除清单为空）")
	}

	narrow := verdict.Evaluate(facts, opts)
	if len(narrow) == 0 {
		t.Fatal("竖切直算没有产出任何判定，样例或参数有问题")
	}

	// 求值器：同一条窄口径规则，同一个评估时点，同一个覆盖门槛。
	ast, err := deviceql.Parse(narrowRuleExpr(opts.WindowDays, opts.Threshold))
	if err != nil {
		t.Fatalf("解析窄口径规则失败: %v", err)
	}
	evOpts := deviceql.DefaultEvalOptions()
	evOpts.EvalTime = opts.EvalTime
	evOpts.MinCoverageDays = opts.MinCoverageDays
	results, err := deviceql.New(evOpts).EvaluateBatch(ast, facts)
	if err != nil {
		t.Fatalf("求值失败: %v", err)
	}

	byDevice := map[string]deviceql.Result{}
	for _, r := range results {
		byDevice[r.EntityKey] = r
	}

	counts := map[string]int{}
	for _, v := range narrow {
		counts[v.Verdict]++
		res, ok := byDevice[v.AssetNo]
		if !ok {
			t.Errorf("设备 %s 在竖切里有判定（%s），求值器里没有结果", v.AssetNo, v.Verdict)
			continue
		}
		var want deviceql.Status
		switch v.Verdict {
		case verdict.VerdictIdle:
			want = deviceql.StatusHit
		case verdict.VerdictNotIdle:
			want = deviceql.StatusNoHit
		default:
			want = deviceql.StatusInsufficientData
		}
		if res.Status != want {
			t.Errorf("设备 %s：竖切结论 %s（近期日均 %v / 基线 %v / 阈值 %v），求值器结论 %s（%s）",
				v.AssetNo, v.Verdict, v.RecentAvg, v.BaselineValue, v.BasisThreshold, res.Status, res.Reason)
		}
	}

	// 求值器不能凭空多出设备，也不能把竖切没判的设备判成闲置。
	for _, r := range results {
		found := false
		for _, v := range narrow {
			if v.AssetNo == r.EntityKey {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("求值器多出一台设备 %s（结论 %s），竖切直算没有它", r.EntityKey, r.Status)
		}
	}

	t.Logf("一致性回归：%d 台设备，竖切与求值器结论逐条一致（闲置嫌疑 %d / 未闲置 %d / 数据不全 %d）",
		len(narrow), counts[verdict.VerdictIdle], counts[verdict.VerdictNotIdle], counts[verdict.VerdictInsufficientData])
}

// TestEvaluatorNoFalseIdleOnInsufficientData 数据不全的设备，求值器不得判成闲置。
//
// 这一条单独立出来：把「数据不全」错判成「闲置」，会直接产出一条错误的
// 设备工单派出去 —— 比漏判严重得多。
func TestEvaluatorNoFalseIdleOnInsufficientData(t *testing.T) {
	ctx, err := loadBindingContext(realSamplesDir, ledgerFileName, rosterFileName, "", "")
	if err != nil {
		t.Fatalf("装载样例失败: %v", err)
	}

	opts := verdict.DefaultOptions()
	opts.DeviceCodes = ctx.Built.CodesByAsset
	opts.EvalTime = verdict.EvalTimeOf(ctx.Built.Facts)
	exclusions := entity.EvaluateExclusions(ctx.Ledger, entity.ExclusionOptions{
		Observation: entity.ObservationPolicy{
			Days:   60,
			Source: "一致性回归：观察期 60 天（与 runReport 同口径）",
		},
		EvalTime:    opts.EvalTime,
		DeviceCodes: ctx.Built.CodesByAsset,
	})
	facts, _ := entity.FilterExcludedFacts(ctx.Built.Facts, exclusions)

	narrow := verdict.Evaluate(facts, opts)

	ast, err := deviceql.Parse(narrowRuleExpr(opts.WindowDays, opts.Threshold))
	if err != nil {
		t.Fatalf("解析窄口径规则失败: %v", err)
	}
	evOpts := deviceql.DefaultEvalOptions()
	evOpts.EvalTime = opts.EvalTime
	evOpts.MinCoverageDays = opts.MinCoverageDays
	results, err := deviceql.New(evOpts).EvaluateBatch(ast, facts)
	if err != nil {
		t.Fatalf("求值失败: %v", err)
	}

	insufficient := map[string]bool{}
	for _, v := range narrow {
		if v.Verdict == verdict.VerdictInsufficientData {
			insufficient[v.AssetNo] = true
		}
	}
	hit := 0
	for _, r := range results {
		if insufficient[r.EntityKey] && r.Status == deviceql.StatusHit {
			t.Errorf("设备 %s 竖切判「数据不全」，求值器却判成闲置嫌疑", r.EntityKey)
		}
		if r.Status == deviceql.StatusHit {
			hit++
		}
	}
	t.Logf("数据不全 %d 台，求值器命中 %d 台，命中设备均不在数据不全之列",
		len(insufficient), hit)
}
