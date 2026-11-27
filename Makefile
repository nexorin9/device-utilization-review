BINARY := device-utilization-review
PKG    := ./cmd/device-utilization-review
SAMPLES ?= tests/samples
OUT    ?= reports/verdicts.csv
ADDR   ?= 127.0.0.1:8420
CONFIG ?= config/config.yaml
# 三基线横向对比默认跑同类设备池样例：只有那里才有第二种参照系（同型号同科室
# 的他机），三种基线才拉得开。主样例每个型号只有一台机器，同类设备列全是
# 「数据不全」—— 那份对照表用 make baseline-compare-main 看。
COMPARE_SAMPLES ?= tests/samples/peers
COMPARE_OUT     ?= reports/baseline-compare.csv
DISPATCH_LOG    ?= data/dispatch/dispatch-log.json
CONFLICTS       ?= data/dispatch/conflicts.json
STUB_ADDR       ?= 127.0.0.1:9101
ASSET_STUB_ADDR ?= 127.0.0.1:9102
WRITE_LOG       ?= data/dispatch/write-log.json
# 月度清单导出目录（与 config 的 report.out_dir 同一处）
OUT_DIR        ?= reports
# 月度清单额外参数（期次、科室映射等）
MONTHLY_ARGS   ?=

.PHONY: build test gold goldcheck stress report monthly appendix run bindrate facts serve config rules gate rules-history rulecheck doctor clean baseline-compare baseline-compare-main dispatch-log dispatch-ticket itsm-stub benchmark benchmark-data

build: ## 编译单个可执行文件（常驻服务与判定 CLI 同体）
	go build -o bin/$(BINARY) $(PKG)

test: ## 跑全部单测
	go test ./...

gold: ## 只跑金标准夹具自检（用例集规模 / 配额 / 标注算术复算 / 规则用例集结构）
	go test ./tests/gold/ -v

goldcheck: ## 金标准对拍：80 条人工标注逐条跑判定，产出混淆矩阵与 precision / recall / 拒判率
	go run $(PKG) goldmatch --cases tests/gold/cases.jsonl \
		--out reports/gold-matrix.json --md reports/gold-matrix.md \
		--mistakes reports/gold-mistakes.jsonl

stress: ## 生成压力集（200 台设备 × 90 天 × 3 家厂商字段名变体 + 30 条脏行）；不参与通过判定
	go run ./tests/stress/cmd/gen -out tests/stress/data

report: ## 端到端竖切：厂商流水 → 事实行 → 实体绑定 → 窄口径判定 → 带证据产物
	go run $(PKG) report --samples $(SAMPLES) --out $(OUT)

monthly: ## 导出月度《设备使用情况与闲置设备清单》（与 report 同一批判定；文件按期次命名）
	go run $(PKG) monthly --samples $(SAMPLES) --out-dir $(OUT_DIR) $(MONTHLY_ARGS)

appendix: ## 导出清单的证据附页（每条命中一段原始流水行；xlsx 多表）
	go run $(PKG) appendix --samples $(SAMPLES) --out-dir $(OUT_DIR) $(MONTHLY_ARGS)

run: report ## report 的别名

bindrate: ## 绑定率体检表：覆盖了几台设备、哪家厂商编号最乱、哪些设备一条流水都没进来
	go run $(PKG) bindrate --samples $(SAMPLES)

baseline-compare: ## 三基线横向对比表：同一份样例跑三种参照系，统计结论相反的设备数
	go run $(PKG) baseline-compare --samples $(COMPARE_SAMPLES) --out $(COMPARE_OUT)

baseline-compare-main: ## 同一张对比表跑主样例（一个型号一台机器：同类设备列全为「数据不全」）
	go run $(PKG) baseline-compare --samples $(SAMPLES) --out reports/baseline-compare-main-samples.csv

facts: ## 把厂商投递的流水落进事实库（按日分片），记水位，可按设备回查
	go run $(PKG) facts --samples $(SAMPLES) --store data/facts

serve: ## 起常驻服务：浏览器打开 http://127.0.0.1:8420/ 即见主屏
	go run $(PKG) serve --addr $(ADDR)

config: ## 校验配置文件（YAML 合法性 / 必填项 / 取值区间 / 目录存在性 / 凭据位）
	go run $(PKG) check-config --config $(CONFIG)

rules: ## 加载并校验声明式规则集（六类字段逐项校验；只加载不求值）
	go run $(PKG) check-rules --rules config/rules

gate: ## 热更新闸门干跑：在离线规则用例集上跑一遍候选口径（不换口径、不落档案）
	go run $(PKG) reload-rules --rules config/rules/idle-utilization.yaml --cases tests/gold/rules --by "$(GATE_BY)" --dry-run

rules-history: ## 回看归档过的规则集版本与变更留痕
	go run $(PKG) rules-history --versions data/rule-versions

rulecheck: ## 离线规则单测：逐条 pass / fail，有没过退出码非 0（改口径先跑它）
	go run $(PKG) rulecheck --rules config/rules/idle-utilization.yaml --files tests/gold/rules

doctor: ## 运行环境体检：配置、目录、凭据位、存储可写性、规则集可加载性（缺什么写什么）
	go run $(PKG) doctor --config $(CONFIG)

dispatch-log: ## 派单台账体检：派过哪些单、还有哪些键冲突待裁决
	go run $(PKG) dispatch-log --log $(DISPATCH_LOG) --all --conflicts $(CONFLICTS)

dispatch-ticket: ## 人工确认后的派单入口（令牌只从 ITSM_TOKEN 环境变量读）
	go run $(PKG) dispatch-ticket --log $(DISPATCH_LOG) --conflicts $(CONFLICTS) $(TICKET_ARGS)

itsm-stub: ## 起 ITSM 协议替身（只用于验证，不是最终对接方式）
	go run ./tests/itsmstub --addr $(STUB_ADDR)

asset-stub: ## 起资产台账协议替身（只用于验证，不是最终对接方式）
	go run ./tests/assetstub --addr $(ASSET_STUB_ADDR) --seed "ZC-2021-0188:在用"

writeback-status: ## 写回台账体检：走到哪一步、台账状态是谁改的、还有哪些冲突待裁决
	go run $(PKG) writeback status --log $(WRITE_LOG) --all --conflicts $(CONFLICTS)

benchmark-data: ## 生成判定对照基准集（确定性合成集：65 台设备 × 90 天 + 脏行；不参与通过判定）
	go run $(PKG) benchmark-gen --out tests/benchmark/data

benchmark: benchmark-data ## 人工拼表 vs 本产品对照：耗时、识别差异、误报漏报清单（落 reports/benchmark.md）
	go run $(PKG) benchmark --samples tests/benchmark/data --out-dir $(OUT_DIR)

clean: ## 清理构建产物与运行期输出（保留 reports/gold-matrix.* 三份判定质量证据）
	rm -rf bin data
	find $(OUT_DIR) -type f ! -name 'gold-matrix.json' ! -name 'gold-matrix.md' ! -name 'gold-mistakes.jsonl' -delete 2>/dev/null || true
