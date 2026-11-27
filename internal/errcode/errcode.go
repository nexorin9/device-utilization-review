// Package errcode 是接入层与写回层共用的统一错误码表。
//
// 为什么要一张表：三条入站形态（厂商文件投递 / 设备采集接口 / HIS 聚合取数）
// 与两个出站客户端（ITSM 工单 / 资产台账）会在同一轮采集里同时出错。如果每条
// 接缝自己造一套词，信息科排查时得先分清「这一期本来就没数据」与「取数过程
// 本身失败」这两件完全不同的事，光看日志就得猜。本表把三件事钉死：
//
//	码（Code）——同一个词在哪儿出现都是同一件事；
//	阶段（Stage）——出错的接缝名，配合设备键能直接定位到哪台设备、哪条流水；
//	可重试标记（Retryable）——退避后重投有没有意义。
//
// 三条纪律：
//  1. 同一个码只能有一处定义；新增码先进这张表，再在实现里引用。
//  2. 不可重试的码不得配退避重投 —— 凭据缺失、字段改名这类问题重投一百次
//     也是同样结果，只会拖慢采集。
//  3. 任何一条事实行都不许因为取数失败而消失：队列满返回「可重试」错误，
//     由调用方退避后重投（语义对齐源产品接入主路径里队列满返回
//     ErrQueueFullHTTPRetry 的处理方式）。
package errcode

import (
	"errors"
	"fmt"
	"net/http"
)

// Code 结构化错误码。
type Code string

// String 返回错误码文本。
func (c Code) String() string { return string(c) }

const (
	// CodeConfigMissingCredential 凭据环境变量未设置或为空。
	// 不可重试：补上凭据才能继续，重投没有意义。
	CodeConfigMissingCredential Code = "CONFIG_MISSING_CREDENTIAL"

	// CodeAuthFailed 凭据无效或无权限（上游 401 / 403）。
	// 不可重试：令牌错了或没授权，重投只会继续被拒。
	CodeAuthFailed Code = "AUTH_FAILED"

	// CodeEndpointNotFound 端点不存在或被改名（上游 404）。
	// 不可重试：路径错了，要人去改配置。
	CodeEndpointNotFound Code = "ENDPOINT_NOT_FOUND"

	// CodeUpstreamTimeout 上游超时。可重试：退避后多半能赶上。
	CodeUpstreamTimeout Code = "UPSTREAM_TIMEOUT"

	// CodeUpstream5xx 上游服务端错误。可重试。
	CodeUpstream5xx Code = "UPSTREAM_5XX"

	// CodeQueueFull 写入队列已满。可重试：退避后重投。
	// 这是「绝不静默丢事实行」的兜底 —— 队列满时宁可报错，也不把数据扔了。
	CodeQueueFull Code = "QUEUE_FULL"

	// CodePayloadInvalid 响应不是合法 JSON，或关键字段缺失 / 改名。
	// 不可重试：上游改了字段，重投回来的还是改过的字段。
	CodePayloadInvalid Code = "PAYLOAD_INVALID"

	// CodeEncodingUnsupported 文件编码无法识别（UTF-8 与 GB18030 均解不出）。
	// 不可重试：要厂商重新导出。
	CodeEncodingUnsupported Code = "ENCODING_UNSUPPORTED"

	// CodePartialSuccess 一批事实行里部分成功、部分失败。
	// 失败部分单独计数并可重放；已成功的部分照常入库。
	CodePartialSuccess Code = "PARTIAL_SUCCESS"

	// —— 以下是实现过程中补齐的码，同样登记在本表里，避免散落在各包里 ——

	// CodeUpstream4xx 上游其他 4xx。429 限流时可重试，其余不可重试。
	CodeUpstream4xx Code = "UPSTREAM_4XX"

	// CodeUpstreamUnavailable 连不上上游（连接拒绝 / DNS 解析失败）。可重试。
	CodeUpstreamUnavailable Code = "UPSTREAM_UNAVAILABLE"

	// CodeBodyTooLarge 响应体超过上限。不可重试：要调小分页或换取法。
	CodeBodyTooLarge Code = "UPSTREAM_BODY_TOO_LARGE"

	// CodePaginationLoop 分页游标重复出现，判定为死循环并中止。不可重试。
	CodePaginationLoop Code = "UPSTREAM_PAGINATION_LOOP"

	// CodeConfigFileNotFound 配置文件不存在或读不出来。不可重试。
	CodeConfigFileNotFound Code = "CONFIG_FILE_NOT_FOUND"

	// CodeConfigInvalidYAML 配置文件不是合法 YAML。不可重试。
	CodeConfigInvalidYAML Code = "CONFIG_INVALID_YAML"

	// CodeConfigUnknownField 配置里有本程序不认识的字段。不可重试。
	CodeConfigUnknownField Code = "CONFIG_UNKNOWN_FIELD"

	// CodeConfigMissingField 必填配置项缺失。不可重试。
	CodeConfigMissingField Code = "CONFIG_MISSING_FIELD"

	// CodeConfigInvalidValue 配置项取值非法。不可重试。
	CodeConfigInvalidValue Code = "CONFIG_INVALID_VALUE"

	// CodeConfigPathNotFound 配置里声明的路径在磁盘上不存在。不可重试。
	CodeConfigPathNotFound Code = "CONFIG_PATH_NOT_FOUND"

	// —— 以下是事实存储层（internal/store）的码 ——

	// CodeStoreUnavailable 存储后端打不开：目录不存在、无写权限、
	// 库文件损坏到读不出来。不可重试：要先修目录与权限。
	CodeStoreUnavailable Code = "STORE_UNAVAILABLE"

	// CodeStoreWriteFailed 写入失败：磁盘写不进去、空间不足、库被锁。
	// 默认可重试（退避后多半能赶上）；「库被设为只读」这类由实例覆盖为不可重试。
	CodeStoreWriteFailed Code = "STORE_WRITE_FAILED"

	// CodeStoreShardCorrupt 某个日分片结构不对（缺列 / 不是事实表）。
	// 不可重试：这个分片要重建，不能靠重投糊过去。
	CodeStoreShardCorrupt Code = "STORE_SHARD_CORRUPT"

	// CodeStoreBatchRejected 一批事实行被整批拒绝：字段不合法，
	// 或事务中途失败已回滚。一条都没落库 —— 库里的数据始终是整批的。
	CodeStoreBatchRejected Code = "STORE_BATCH_REJECTED"

	// CodeStoreWatermarkInvalid 水位记录不合法：来源为空、文件型没给
	// 路径、游标型没给游标。不可重试。
	CodeStoreWatermarkInvalid Code = "STORE_WATERMARK_INVALID"

	// CodeStoreQueryFailed 查询失败：SQL 报错或某个分片读不出来。
	// 可重试：重投一次常常就好了。
	CodeStoreQueryFailed Code = "STORE_QUERY_FAILED"

	// —— 以下是规则引擎（internal/rules）的码 ——

	// CodeRuleLexError 规则表达式词法错误：字符串没闭合、数字后面粘了
	// 不认识的时间单位等。不可重试：规则得改好了才能继续求值，重投同样的
	// 规则还是同样的错。
	CodeRuleLexError Code = "RULE_LEX_ERROR"

	// CodeRuleSyntaxError 规则表达式语法错误：括号没闭合、比较算子连用、
	// 类型对不上（序列相乘、常量比常量）等。带行号列号。
	// 不可重试：同词法错误 —— 规则得改好了才能继续求值。
	CodeRuleSyntaxError Code = "RULE_SYNTAX_ERROR"

	// —— 以下是规则集加载层（internal/rules/ruleset）的码 ——
	//
	// 规则集 YAML 是设备科自己维护的配置，错误必须**字段级**可定位：
	// 「哪个文件的哪个字段错成什么样」比「规则加载失败」有用得多。所以
	// 缺字段、类型错、未知字段、阈值越界、基线算法未登记各给一个码，
	// 排查时不用去猜是 YAML 写坏了还是口径写错了。

	// CodeRuleSetFileNotFound 规则集文件不存在或读不出来。不可重试。
	CodeRuleSetFileNotFound Code = "RULE_SET_FILE_NOT_FOUND"

	// CodeRuleSetInvalidYAML 规则集文件不是合法 YAML。不可重试。
	CodeRuleSetInvalidYAML Code = "RULE_SET_INVALID_YAML"

	// CodeRuleSetFieldMissing 规则集里缺必填字段。不可重试。
	CodeRuleSetFieldMissing Code = "RULE_SET_FIELD_MISSING"

	// CodeRuleSetFieldTypeInvalid 规则集字段类型不对（该写数字的写了文本、
	// 该写列表的写了文本）。不可重试。
	CodeRuleSetFieldTypeInvalid Code = "RULE_SET_FIELD_TYPE_INVALID"

	// CodeRuleSetFieldUnknown 规则集里有本程序不认识的字段（多半是拼错了）。
	// 不可重试：字段名不对就是不对，重投没意义。
	CodeRuleSetFieldUnknown Code = "RULE_SET_FIELD_UNKNOWN"

	// CodeRuleSetThresholdOutOfRange 闲置阈值不在合法区间（须 0 < 阈值 ≤ 1）。
	// 不可重试。
	CodeRuleSetThresholdOutOfRange Code = "RULE_SET_THRESHOLD_OUT_OF_RANGE"

	// CodeRuleSetBaselineUnknown 基线算法名未登记。不可重试：口径没选定就
	// 不许跑闲置规则，硬跑等于拿一个没审过的阈值出结论。
	CodeRuleSetBaselineUnknown Code = "RULE_SET_BASELINE_UNKNOWN"

	// CodeRuleSetExclusionUnknown 排除态未登记（不在调拨在途 / 返修停机 /
	// 季节性停用 / 观察期未满四类里）。不可重试。
	CodeRuleSetExclusionUnknown Code = "RULE_SET_EXCLUSION_UNKNOWN"

	// CodeRuleSetForInvalid 持续时长 for 写坏了（不是合法时长，或超出上限）。
	// 不可重试。
	CodeRuleSetForInvalid Code = "RULE_SET_FOR_INVALID"

	// CodeRuleSetIDInvalid 规则 id 或规则集 id 不合法（空、含非法字符、
	// 超长）。不可重试。
	CodeRuleSetIDInvalid Code = "RULE_SET_ID_INVALID"

	// CodeRuleSetIDDuplicate 规则 id 或规则集 id 重复。不可重试：重复的 id
	// 会让审计链分不清是哪条规则出的结论。
	CodeRuleSetIDDuplicate Code = "RULE_SET_ID_DUPLICATE"

	// CodeRuleSetVersionInvalid 规则集版本号不合法。不可重试：版本号是
	// 历史结论回放的锚点，不能是空串。
	CodeRuleSetVersionInvalid Code = "RULE_SET_VERSION_INVALID"

	// CodeRuleSetEffectiveAtInvalid 规则集生效时间不合法（不是 RFC3339）。
	// 不可重试。
	CodeRuleSetEffectiveAtInvalid Code = "RULE_SET_EFFECTIVE_AT_INVALID"

	// CodeRuleSetIDMismatch 规则集 id 与文件名对不上。不可重试：规则集以
	// 文件为单位热更新，文件名与 id 不一致会让界面与回放对不上号。
	CodeRuleSetIDMismatch Code = "RULE_SET_ID_MISMATCH"

	// CodeRuleSetTestFailed 离线规则用例集没全绿，新规则集被拒绝热加载。
	// 不可重试：重投同一份规则集还是同样的用例失败，要人去改口径或改用例。
	// 拒绝时**旧版本继续在跑** —— 这条码出现就意味着在跑的口径没被动过。
	CodeRuleSetTestFailed Code = "RULE_SET_TEST_FAILED"

	// CodeRuleSetVersionUnknown 要回看 / 要回放的规则集版本不存在。
	// 不可重试：版本号写错了或那份版本还没归档。
	CodeRuleSetVersionUnknown Code = "RULE_SET_VERSION_UNKNOWN"

	// CodeRuleSetVersionDuplicate 同一个规则集 id 下版本号重复。
	// 不可重试：版本号是回放锚点，重复就没有锚点可言。
	CodeRuleSetVersionDuplicate Code = "RULE_SET_VERSION_DUPLICATE"

	// CodeRuleSetBaselineConflict 一个规则集里出现了两种不同的基线算法。
	// 不可重试：一个规则集只能有一种口径 —— 两种口径混在一份清单里，
	// 「跟谁比」都没说清，设备科无从复核。
	CodeRuleSetBaselineConflict Code = "RULE_SET_BASELINE_CONFLICT"

	// CodeRuleSetBaselineVersionInvalid 规则集没引用基线口径版本，或引用的
	// 版本号不合法。不可重试：口径要落到具体版本上，没有版本就是没选定。
	CodeRuleSetBaselineVersionInvalid Code = "RULE_SET_BASELINE_VERSION_INVALID"

	// CodeRuleSetBaselineVersionUnknown 规则集引用的基线口径版本没登记过。
	// 不可重试：版本没登记 = 没人书面选定过这一版口径。
	CodeRuleSetBaselineVersionUnknown Code = "RULE_SET_BASELINE_VERSION_UNKNOWN"

	// CodeRuleSetCompletenessVersionStale 完备度口径改了却没换规则集版本号。
	// 不可重试：口径变了就得换版本号，否则历史结论说不清是哪一版口径算的。
	CodeRuleSetCompletenessVersionStale Code = "RULE_SET_COMPLETENESS_VERSION_STALE"

	// CodeRuleSetCompletenessPolicyConflict 完备度口径改完之后，离线规则用例
	// 集里原以为「判数据不全」的用例结论翻了（如脏行上限一放宽，某台设备
	// 从数据不全变成闲置嫌疑）。不可重试：口径与用例对不上，得先让人看清
	// 哪几条翻了，再决定是改口径还是改用例 —— 不能自己放行。
	CodeRuleSetCompletenessPolicyConflict Code = "RULE_SET_COMPLETENESS_POLICY_CONFLICT"

	// CodeBaselineNotSelected 基线口径没选定。不可重试：闲置规则不启用 ——
	// 口径不替科室选，没选定就没有「跟谁比」这个参照系。
	CodeBaselineNotSelected Code = "BASELINE_NOT_SELECTED"

	// —— 以下是 `for` 持续时长状态机（internal/rules/forstate）的码 ——

	// CodeInvalidStateTransition 非法状态迁移（如 inactive 直跳 firing）。
	// 不可重试：迁移表外的迁移说明调用方写错了，重投还是错。
	CodeInvalidStateTransition Code = "INVALID_STATE_TRANSITION"

	// CodeEvalTimeBackwards 评估时点比上一轮还早。不可重试：时点回拨会让
	// 持续时长计数倒退，这一轮整轮不执行。
	CodeEvalTimeBackwards Code = "EVAL_TIME_BACKWARDS"

	// CodeRuleEvalTimeInvalid 评估时点非法（零值）。不可重试。
	CodeRuleEvalTimeInvalid Code = "RULE_EVAL_TIME_INVALID"

	// CodeRuleForParamsUnknown 规则没有登记持续时长参数（for / keep_firing_for）。
	// 不可重试：口径没登记就不许评估，硬跑等于拿一个没审过的时长出结论。
	CodeRuleForParamsUnknown Code = "RULE_FOR_PARAMS_UNKNOWN"

	// CodeRuleEvalDuplicateTarget 同一轮评估里同一台设备出现了两次。
	// 不可重试：一次评估对一台设备只能有一条结论。
	CodeRuleEvalDuplicateTarget Code = "RULE_EVAL_DUPLICATE_TARGET"

	// CodeRuleStateAlertNotFound 要迁移的告警不存在。不可重试。
	CodeRuleStateAlertNotFound Code = "RULE_STATE_ALERT_NOT_FOUND"

	// CodeRuleStateStoreWriteFailed 告警状态落盘失败。默认可重试（退避后多半
	// 能赶上）：但重投前要先确认这一轮的状态有没有推进。
	CodeRuleStateStoreWriteFailed Code = "RULE_STATE_STORE_WRITE_FAILED"

	// CodeRuleStateStoreCorrupt 告警状态文件读不出来。不可重试：文件坏了要
	// 人来修，不能靠重投糊过去。
	CodeRuleStateStoreCorrupt Code = "RULE_STATE_STORE_CORRUPT"

	// —— 以下是出站写回层（internal/dispatch）的码 ——

	// CodeIdempotencyKeyConflict 同一个幂等键上出现了内容不同的派单请求
	// （口径版本、窗口、阈值、证据行变了）。不可重试：重投还是同一把钥匙
	// 开两把锁 —— 要人裁决到底是哪一版内容算数。
	CodeIdempotencyKeyConflict Code = "IDEMPOTENCY_KEY_CONFLICT"

	// CodeIdempotencyKeyInvalid 算幂等键的输入缺字段（设备编号 / 规则 id /
	// 窗口起止）。不可重试：缺字段算出来的键是另一件事的键，宁可报错。
	CodeIdempotencyKeyInvalid Code = "IDEMPOTENCY_KEY_INVALID"

	// CodeDispatchNotConfirmed 派单请求没有人工确认人。不可重试：**人工确认
	// 是唯一入口** —— 没确认就不许产生工单，重投也一样没确认。
	CodeDispatchNotConfirmed Code = "DISPATCH_NOT_CONFIRMED"

	// CodeDispatchLogWriteFailed 派单台账（dispatch_log）写不下去：磁盘写不进、
	// 空间不足、目录没权限。默认可重试：退避后多半能赶上。
	CodeDispatchLogWriteFailed Code = "DISPATCH_LOG_WRITE_FAILED"

	// CodeDispatchLogCorrupt 派单台账文件读不出来（格式不对 / 损坏）。
	// 不可重试：文件坏了要人来修，不能靠重投糊过去 —— 里面存着「哪些单已经
	// 派出去了」，读不出来就可能重复派单。
	CodeDispatchLogCorrupt Code = "DISPATCH_LOG_CORRUPT"

	// CodeTicketRequestInvalid 工单请求体缺必填字段（设备编号 / 资产编号 /
	// 规则 id / 证据行 / 建议动作 / 发起人 / 规则集版本）。不可重试：字段
	// 齐了才能派，重投还是缺同一批字段。
	CodeTicketRequestInvalid Code = "TICKET_REQUEST_INVALID"

	// CodeTicketRejected 上游拒绝这张工单（HTTP 422：字段校验不过或业务
	// 规则不接受）。不可重试：重投还是被拒 —— 进冲突队列人工裁决。
	CodeTicketRejected Code = "TICKET_REJECTED"

	// CodeTicketReceiptMissing 工单回执里没有工单号。默认可重试：重投带
	// 同一把幂等键，上游不会因此多派一张单；重投仍拿不到号才算真出事。
	CodeTicketReceiptMissing Code = "TICKET_RECEIPT_MISSING"

	// CodeAssetRequestInvalid 台账回写请求体缺必填字段（资产编号 / 建议状态 /
	// 变更原因 / 证据行 / 规则集版本 / 状态来源），或撤回时缺原因。不可重试：
	// 字段齐了才能写，重投还是缺同一批字段。
	CodeAssetRequestInvalid Code = "ASSET_REQUEST_INVALID"

	// CodeAssetWriteConflict 台账被他人改动（HTTP 409）：本地期望状态与远端
	// 当前状态对不上。不可重试：重投还是撞上同一份别人的改动 —— 进冲突队列
	// 人工裁决，界面上把两个状态并列显示。
	CodeAssetWriteConflict Code = "ASSET_WRITE_CONFLICT"

	// CodeAssetRejected 上游拒绝这次台账回写（HTTP 422：状态取值不在台账
	// 五态内、或缺必填字段）。不可重试：重投还是被拒。
	CodeAssetRejected Code = "ASSET_REJECTED"

	// CodeAssetReceiptMissing 台账回写回执里没有远端状态。默认可重试：重投
	// 带同一把幂等键，上游不会因此写两次；重投仍取不回状态才算真出事。
	CodeAssetReceiptMissing Code = "ASSET_RECEIPT_MISSING"

	// CodeDispatchQueueFull 待写回队列已满（写回请求排队等重投时）。可重试：
	// 退避后重投，写回请求不丢 —— 与接入侧的 QUEUE_FULL 同一套语义
	// （源产品接入主路径队列满时返回可重试错误而不是丢数据）。
	CodeDispatchQueueFull Code = "DISPATCH_QUEUE_FULL"

	// CodeDispatchRetryExhausted 重投次数已用完仍失败。不可重试：再投还是
	// 同样的结果 —— 要人看（上游是不是长时间不可用、凭据是不是过期了）。
	CodeDispatchRetryExhausted Code = "DISPATCH_RETRY_EXHAUSTED"

	// —— 以下是审计链（internal/audit）的码 ——

	// CodeAuditEntryInvalid 审计条目本身不合法：缺事件名、缺设备标识。
	// 不可重试：条目写错了，重投还是错的。
	CodeAuditEntryInvalid Code = "AUDIT_ENTRY_INVALID"

	// CodeAuditWriteFailed 审计链写不下去：磁盘写不进、目录建不出来、
	// 头指针替换不上去。默认可重试：退避后多半能赶上。
	//
	// 这个码出现在写回腿上意味着**没有派单** —— 审计写不下去就不许
	// 外呼，宁可不派也不能派出一张没有留痕的单。
	CodeAuditWriteFailed Code = "AUDIT_WRITE_FAILED"

	// CodeAuditChainBroken 审计链读不出来（行不是合法 JSON / 哈希接不上）。
	// 不可重试：链坏了要人来看 —— 里面存着「这条结论怎么来的」。
	CodeAuditChainBroken Code = "AUDIT_CHAIN_BROKEN"

	// CodeAuditChainTruncated 审计链被截短（链尾序号比链外锚点小）。
	// 不可重试：少掉的那几条找不回来了，要人判断影响面。
	CodeAuditChainTruncated Code = "AUDIT_CHAIN_TRUNCATED"

	// CodeAuditChainSeqGap 审计链序号跳号。不可重试：中间有条目被删了或
	// 被换过，要人来看是哪一条。
	CodeAuditChainSeqGap Code = "AUDIT_CHAIN_SEQ_GAP"

	// —— 以下是实时界面层（internal/web）的码 ——

	// CodeInvalidParameter 请求参数非法（页码、页大小、排序列、必填字段
	// 缺项）。不可重试：参数错了就改参数，重投同一个错参数还是错。
	CodeInvalidParameter Code = "INVALID_PARAMETER"

	// CodeNotFound 指定的设备、命中项或证据不存在。不可重试：查的东西
	// 没有，重查一次还是没有。
	CodeNotFound Code = "NOT_FOUND"

	// CodeUnauthorized 请求没带鉴权头，或带的头不对。不可重试：令牌错了
	// 或没带，重投还是被拒。
	CodeUnauthorized Code = "UNAUTHORIZED"

	// CodeMethodNotAllowed 请求方法不对（该端点只收 GET 或只收 POST）。
	// 不可重试。
	CodeMethodNotAllowed Code = "METHOD_NOT_ALLOWED"

	// CodeSSEConnectionLimit 推流连接数超过上限。默认可重试：等别人断开
	// 就能连上 —— 这不是数据丢了，是这一会儿看不了实时流。
	CodeSSEConnectionLimit Code = "SSE_CONNECTION_LIMIT"

	// CodeProviderUnavailable 数据源这一会儿给不出数据（装配失败、判定
	// 跑不起来、事实库读不出来）。默认可重试：过一会儿再刷新。
	CodeProviderUnavailable Code = "PROVIDER_UNAVAILABLE"

	// CodeDispatchNotAvailable 派单通道没就位（工单服务基址没配、凭据位
	// 没设、派单器没装上）。不可重试：要先把这几样配好，界面上点了也
	// 发不出去 —— 宁可明说发不出去，也不假装派成功了。
	CodeDispatchNotAvailable Code = "DISPATCH_NOT_AVAILABLE"
)

// 阶段域：这个码属于哪一层排查。
const (
	// ScopeConfig 配置层。
	ScopeConfig = "config"
	// ScopeIngest 入站接入层。
	ScopeIngest = "ingest"
	// ScopeDispatch 出站写回层。
	ScopeDispatch = "dispatch"
	// ScopeStore 事实存储层。
	//
	// 存储层单独一个域：库里写不进去与上游取不到数是两件事，混在一起
	// 排查时得先分清「这期没数据」与「数据没存下来」—— 前者要补采集，
	// 后者要修磁盘或权限。
	ScopeStore = "store"
	// ScopeRules 规则引擎层。
	//
	// 规则写错与取数失败是两件事：取数失败重投就行，规则写错重投一万次
	// 还是同样的错，得人去改 YAML。
	ScopeRules = "rules"
	// ScopeAudit 审计链层。
	//
	// 审计层单独一个域：链写不下去与上游派不出去是两件事。前者是本地
	// 磁盘的事，后者是 ITSM 的事 —— 混在一起会让人怀疑错方向。
	ScopeAudit = "audit"
	// ScopeWeb 实时界面层。
	//
	// 界面层单独一个域：页码写错与上游派不出去是两件事。前者自己改参数
	// 就行，后者要信息科去查 ITSM —— 混在一起会让人盯着界面找原因。
	ScopeWeb = "web"
)

// Spec 一个错误码的登记信息。
type Spec struct {
	// Code 错误码。
	Code Code
	// Scope 阶段域：config / ingest / dispatch。
	Scope string
	// Retryable 默认是否值得重投。
	//
	// 实例上的 Retryable 为准（个别码按状态码细分，如 429 限流可重试、
	// 其他 4xx 不可重试）；表里记的是该码的默认取向。
	Retryable bool
	// Meaning 一句话说明：这个词在院内排查时到底指什么。
	Meaning string
}

// registry 错误码登记表。顺序即文档里的展示顺序。
var registry = []Spec{
	{
		Code:      CodeConfigMissingCredential,
		Scope:     ScopeConfig,
		Retryable: false,
		Meaning:   "凭据环境变量未设置或为空；补上凭据才能继续，重投无意义",
	},
	{
		Code:      CodeAuthFailed,
		Scope:     ScopeIngest,
		Retryable: false,
		Meaning:   "上游拒绝凭据（401 / 403）；令牌无效或未授权，重投仍会被拒",
	},
	{
		Code:      CodeEndpointNotFound,
		Scope:     ScopeIngest,
		Retryable: false,
		Meaning:   "端点不存在或被改名（404）；要人去改配置里的地址",
	},
	{
		Code:      CodeUpstreamTimeout,
		Scope:     ScopeIngest,
		Retryable: true,
		Meaning:   "上游超时；退避后重投多半能赶上",
	},
	{
		Code:      CodeUpstream5xx,
		Scope:     ScopeIngest,
		Retryable: true,
		Meaning:   "上游服务端错误（5xx）；退避后重投",
	},
	{
		Code:      CodeQueueFull,
		Scope:     ScopeIngest,
		Retryable: true,
		Meaning:   "写入队列已满；退避后重投，事实行不许丢",
	},
	{
		Code:      CodePayloadInvalid,
		Scope:     ScopeIngest,
		Retryable: false,
		Meaning:   "响应不是合法 JSON 或关键字段缺失 / 改名；静默当成空数据会把设备误判成闲置",
	},
	{
		Code:      CodeEncodingUnsupported,
		Scope:     ScopeIngest,
		Retryable: false,
		Meaning:   "文件编码无法识别（UTF-8 与 GB18030 均解不出）；要厂商重新导出",
	},
	{
		Code:      CodePartialSuccess,
		Scope:     ScopeIngest,
		Retryable: true,
		Meaning:   "一批里部分成功部分失败；成功的照常入库，失败的单独计数并可重放",
	},
	{
		Code:      CodeUpstream4xx,
		Scope:     ScopeIngest,
		Retryable: false,
		Meaning:   "上游其他 4xx；429 限流可重试，其余不可重试",
	},
	{
		Code:      CodeUpstreamUnavailable,
		Scope:     ScopeIngest,
		Retryable: true,
		Meaning:   "连不上上游（连接拒绝 / DNS 失败）；退避后重投",
	},
	{
		Code:      CodeBodyTooLarge,
		Scope:     ScopeIngest,
		Retryable: false,
		Meaning:   "响应体超过上限；要调小分页或换一种取法",
	},
	{
		Code:      CodePaginationLoop,
		Scope:     ScopeIngest,
		Retryable: false,
		Meaning:   "分页游标重复出现，判定死循环并中止；静默截断会少数据",
	},
	{
		Code:      CodeConfigFileNotFound,
		Scope:     ScopeConfig,
		Retryable: false,
		Meaning:   "配置文件不存在或读不出来",
	},
	{
		Code:      CodeConfigInvalidYAML,
		Scope:     ScopeConfig,
		Retryable: false,
		Meaning:   "配置文件不是合法 YAML",
	},
	{
		Code:      CodeConfigUnknownField,
		Scope:     ScopeConfig,
		Retryable: false,
		Meaning:   "配置里有本程序不认识的字段（多半是拼错了）",
	},
	{
		Code:      CodeConfigMissingField,
		Scope:     ScopeConfig,
		Retryable: false,
		Meaning:   "必填配置项缺失",
	},
	{
		Code:      CodeConfigInvalidValue,
		Scope:     ScopeConfig,
		Retryable: false,
		Meaning:   "配置项取值非法（类型不对或超出区间）",
	},
	{
		Code:      CodeConfigPathNotFound,
		Scope:     ScopeConfig,
		Retryable: false,
		Meaning:   "配置里声明的路径在磁盘上不存在",
	},
	{
		Code:      CodeStoreUnavailable,
		Scope:     ScopeStore,
		Retryable: false,
		Meaning:   "存储后端打不开（目录不存在、无写权限、库文件损坏到读不出来）",
	},
	{
		Code:      CodeStoreWriteFailed,
		Scope:     ScopeStore,
		Retryable: true,
		Meaning:   "写入失败（磁盘写不进去、空间不足、库被锁）；退避后重投",
	},
	{
		Code:      CodeStoreShardCorrupt,
		Scope:     ScopeStore,
		Retryable: false,
		Meaning:   "某个日分片结构不对（缺列 / 不是事实表）；这个分片要重建",
	},
	{
		Code:      CodeStoreBatchRejected,
		Scope:     ScopeStore,
		Retryable: false,
		Meaning:   "一批事实行被整批拒绝，事务已回滚，库里一条都没多",
	},
	{
		Code:      CodeStoreWatermarkInvalid,
		Scope:     ScopeStore,
		Retryable: false,
		Meaning:   "水位记录不合法（来源为空、文件型缺路径、游标型缺游标）",
	},
	{
		Code:      CodeStoreQueryFailed,
		Scope:     ScopeStore,
		Retryable: true,
		Meaning:   "查询失败（SQL 报错或某个分片读不出来）；重投一次常常就好了",
	},
	{
		Code:      CodeRuleLexError,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "规则表达式词法错误（字符串没闭合、时间单位不登记等）；带行号列号，规则要改好了才能继续",
	},
	{
		Code:      CodeRuleSyntaxError,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "规则表达式语法错误（括号没闭合、比较算子连用、类型对不上等）；带行号列号，规则要改好了才能继续",
	},
	{
		Code:      CodeRuleSetFileNotFound,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "规则集文件不存在或读不出来；规则目录配错了或文件没部署上去",
	},
	{
		Code:      CodeRuleSetInvalidYAML,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "规则集文件不是合法 YAML；多半是缩进或引号写错了",
	},
	{
		Code:      CodeRuleSetFieldMissing,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "规则集缺必填字段；规则是配置不是程序，缺项必须显式补齐而不是走默认值",
	},
	{
		Code:      CodeRuleSetFieldTypeInvalid,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "规则集字段类型不对（该写数字的写了文本、该写列表的写了文本）；规则要改好了才能继续",
	},
	{
		Code:      CodeRuleSetFieldUnknown,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "规则集里有本程序不认识的字段（多半是拼错了）；拼错的字段等于没写",
	},
	{
		Code:      CodeRuleSetThresholdOutOfRange,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "闲置阈值不在合法区间（须 0 < 阈值 ≤ 1）；阈值是设备科书面选定的口径，不能随手改",
	},
	{
		Code:      CodeRuleSetBaselineUnknown,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "基线算法名未登记；口径没显式选定就不许跑闲置规则",
	},
	{
		Code:      CodeRuleSetExclusionUnknown,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "排除态未登记（不在调拨在途 / 返修停机 / 季节性停用 / 观察期未满四类里）",
	},
	{
		Code:      CodeRuleSetForInvalid,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "持续时长 for 写坏了（不是合法时长，或超出上限）",
	},
	{
		Code:      CodeRuleSetIDInvalid,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "规则 id 或规则集 id 不合法（空、含非法字符、超长）",
	},
	{
		Code:      CodeRuleSetIDDuplicate,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "规则 id 或规则集 id 重复；重复的 id 会让审计链分不清是哪条规则出的结论",
	},
	{
		Code:      CodeRuleSetVersionInvalid,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "规则集版本号不合法；版本号是历史结论回放的锚点，不能是空串",
	},
	{
		Code:      CodeRuleSetEffectiveAtInvalid,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "规则集生效时间不合法（须 RFC3339）；生效时间是「这一期按哪版口径算」的锚点",
	},
	{
		Code:      CodeRuleSetIDMismatch,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "规则集 id 与文件名对不上；规则集以文件为单位热更新，对不上号会回放错版本",
	},
	{
		Code:      CodeRuleSetTestFailed,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "离线规则用例集没全绿，新规则集被拒绝热加载；在跑的旧版本保持不动",
	},
	{
		Code:      CodeRuleSetVersionUnknown,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "要回看 / 要回放的规则集版本不存在或还没归档",
	},
	{
		Code:      CodeRuleSetVersionDuplicate,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "同一个规则集 id 下版本号重复；版本号是回放锚点，重复就没有锚点",
	},
	{
		Code:      CodeInvalidStateTransition,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "非法状态迁移（如 inactive 直跳 firing）；迁移表外的迁移说明调用方写错了，状态原样不动。规则持续时长状态机与写回状态机共用这一个码",
	},
	{
		Code:      CodeEvalTimeBackwards,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "评估时点比上一轮还早；时点回拨会让持续时长计数倒退，这一轮整轮不执行",
	},
	{
		Code:      CodeRuleEvalTimeInvalid,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "评估时点非法（零值）；评估必须给出一个真实时点",
	},
	{
		Code:      CodeRuleForParamsUnknown,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "规则没有登记持续时长参数（for / keep_firing_for）；口径没登记就不许评估",
	},
	{
		Code:      CodeRuleEvalDuplicateTarget,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "同一轮评估里同一台设备出现了两次；一次评估对一台设备只能有一条结论",
	},
	{
		Code:      CodeRuleStateAlertNotFound,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "要迁移的告警不存在；没有这条告警就没有状态可迁",
	},
	{
		Code:      CodeRuleStateStoreWriteFailed,
		Scope:     ScopeRules,
		Retryable: true,
		Meaning:   "告警状态落盘失败；退避后重投，但要先确认这一轮的状态推进到哪了",
	},
	{
		Code:      CodeRuleStateStoreCorrupt,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "告警状态文件读不出来；文件坏了要人来修，不能靠重投糊过去",
	},
	{
		Code:      CodeRuleSetBaselineConflict,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "一个规则集里出现了两种基线算法；一份清单只能有一种口径，拆成两个规则集再跑",
	},
	{
		Code:      CodeRuleSetBaselineVersionInvalid,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "规则集没引用基线口径版本或版本号不合法；口径要落到具体版本上",
	},
	{
		Code:      CodeRuleSetBaselineVersionUnknown,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "规则集引用的基线口径版本没登记过；没人书面选定过这一版口径",
	},
	{
		Code:      CodeRuleSetCompletenessVersionStale,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "完备度口径改了却没换规则集版本号；换了口径就要换版本号，历史结论才说得清",
	},
	{
		Code:      CodeRuleSetCompletenessPolicyConflict,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "完备度口径改动后离线用例结论翻转；须先看清哪几条翻了，再决定改口径还是改用例",
	},
	{
		Code:      CodeBaselineNotSelected,
		Scope:     ScopeRules,
		Retryable: false,
		Meaning:   "基线口径未选定；闲置规则不启用，须设备科书面选定后写入规则 YAML 或配置文件",
	},
	{
		Code:      CodeIdempotencyKeyConflict,
		Scope:     ScopeDispatch,
		Retryable: false,
		Meaning:   "同一幂等键上出现内容不同的派单请求（口径版本 / 窗口 / 阈值 / 证据行变了）；进冲突队列人工裁决",
	},
	{
		Code:      CodeIdempotencyKeyInvalid,
		Scope:     ScopeDispatch,
		Retryable: false,
		Meaning:   "算幂等键的输入缺字段（设备编号 / 规则 id / 窗口起止）；缺字段算出来的键是另一件事的键",
	},
	{
		Code:      CodeDispatchNotConfirmed,
		Scope:     ScopeDispatch,
		Retryable: false,
		Meaning:   "派单请求没有人工确认人；人工确认是唯一入口，没确认就不许产生工单",
	},
	{
		Code:      CodeDispatchLogWriteFailed,
		Scope:     ScopeDispatch,
		Retryable: true,
		Meaning:   "派单台账写不下去（磁盘 / 空间 / 权限）；退避后重投",
	},
	{
		Code:      CodeDispatchLogCorrupt,
		Scope:     ScopeDispatch,
		Retryable: false,
		Meaning:   "派单台账文件读不出来；里面存着「哪些单已经派出去了」，读不出来就可能重复派单",
	},
	{
		Code:      CodeTicketRequestInvalid,
		Scope:     ScopeDispatch,
		Retryable: false,
		Meaning:   "工单请求体缺必填字段；补齐字段才能派，重投还是缺同一批字段",
	},
	{
		Code:      CodeTicketRejected,
		Scope:     ScopeDispatch,
		Retryable: false,
		Meaning:   "上游拒绝这张工单（字段校验不过或业务规则不接受）；进冲突队列人工裁决",
	},
	{
		Code:      CodeTicketReceiptMissing,
		Scope:     ScopeDispatch,
		Retryable: true,
		Meaning:   "工单回执里没有工单号；带同一把幂等键重投不会多派一张单",
	},
	{
		Code:      CodeAssetRequestInvalid,
		Scope:     ScopeDispatch,
		Retryable: false,
		Meaning:   "台账回写请求体缺必填字段（或撤回缺原因）；补齐字段才能写，重投还是缺同一批字段",
	},
	{
		Code:      CodeAssetWriteConflict,
		Scope:     ScopeDispatch,
		Retryable: false,
		Meaning:   "台账被他人改动（HTTP 409）：本地期望状态与远端当前状态对不上；进冲突队列人工裁决",
	},
	{
		Code:      CodeAssetRejected,
		Scope:     ScopeDispatch,
		Retryable: false,
		Meaning:   "上游拒绝这次台账回写（HTTP 422）；重投还是被拒",
	},
	{
		Code:      CodeAssetReceiptMissing,
		Scope:     ScopeDispatch,
		Retryable: true,
		Meaning:   "台账回写回执里没有远端状态；带同一把幂等键重投不会写两次",
	},
	{
		Code:      CodeDispatchQueueFull,
		Scope:     ScopeDispatch,
		Retryable: true,
		Meaning:   "待写回队列已满；退避后重投，写回请求不丢（与接入侧 QUEUE_FULL 同一套语义）",
	},
	{
		Code:      CodeDispatchRetryExhausted,
		Scope:     ScopeDispatch,
		Retryable: false,
		Meaning:   "重投次数已用完仍失败；再投还是同样结果，要人看（上游长时间不可用 / 凭据过期）",
	},
	{
		Code:      CodeAuditEntryInvalid,
		Scope:     ScopeAudit,
		Retryable: false,
		Meaning:   "审计条目不合法（缺事件名 / 缺设备标识）；条目写错了，重投还是错",
	},
	{
		Code:      CodeAuditWriteFailed,
		Scope:     ScopeAudit,
		Retryable: true,
		Meaning:   "审计链写不进去（磁盘 / 目录 / 头指针）；审计没落盘就不派单 —— 不派比没留痕强",
	},
	{
		Code:      CodeAuditChainBroken,
		Scope:     ScopeAudit,
		Retryable: false,
		Meaning:   "审计链读不出来或哈希接不上；链坏了要人来看，里面存着「结论怎么来的」",
	},
	{
		Code:      CodeAuditChainTruncated,
		Scope:     ScopeAudit,
		Retryable: false,
		Meaning:   "审计链被截短（链尾序号比链外锚点小）；少掉的条目找不回来，要人判断影响面",
	},
	{
		Code:      CodeAuditChainSeqGap,
		Scope:     ScopeAudit,
		Retryable: false,
		Meaning:   "审计链序号跳号；中间有条目被删了或被换过，要人来看是哪一条",
	},
	{
		Code:      CodeInvalidParameter,
		Scope:     ScopeWeb,
		Retryable: false,
		Meaning:   "请求参数非法（页码 / 页大小 / 排序列 / 必填字段缺项）；改参数再来",
	},
	{
		Code:      CodeNotFound,
		Scope:     ScopeWeb,
		Retryable: false,
		Meaning:   "指定的设备 / 命中项 / 证据不存在；查的东西没有",
	},
	{
		Code:      CodeUnauthorized,
		Scope:     ScopeWeb,
		Retryable: false,
		Meaning:   "请求没带鉴权头或头不对；令牌错了或没带",
	},
	{
		Code:      CodeMethodNotAllowed,
		Scope:     ScopeWeb,
		Retryable: false,
		Meaning:   "请求方法不对；该端点只收 GET 或只收 POST",
	},
	{
		Code:      CodeSSEConnectionLimit,
		Scope:     ScopeWeb,
		Retryable: true,
		Meaning:   "推流连接数超过上限；等有人断开就能连上",
	},
	{
		Code:      CodeProviderUnavailable,
		Scope:     ScopeWeb,
		Retryable: true,
		Meaning:   "数据源这一会儿给不出数据（装配失败 / 判定跑不起来）；过一会儿再刷新",
	},
	{
		Code:      CodeDispatchNotAvailable,
		Scope:     ScopeWeb,
		Retryable: false,
		Meaning:   "派单通道没就位（工单服务基址没配 / 凭据位没设）；要先配好，界面上点了也发不出去",
	},
}

// All 返回错误码登记表（副本，顺序固定）。
func All() []Spec {
	out := make([]Spec, len(registry))
	copy(out, registry)
	return out
}

// Lookup 查一个错误码的登记信息。
func Lookup(code Code) (Spec, bool) {
	for _, s := range registry {
		if s.Code == code {
			return s, true
		}
	}
	return Spec{}, false
}

// Retryable 查一个错误码默认是否值得重投。
//
// 未登记的码一律按「不可重试」处理：没进这张表的码不该被自动重投。
func Retryable(code Code) bool {
	if s, ok := Lookup(code); ok {
		return s.Retryable
	}
	return false
}

// Meaning 查一个错误码的一句话说明；未登记时返回空串。
func Meaning(code Code) string {
	if s, ok := Lookup(code); ok {
		return s.Meaning
	}
	return ""
}

// ClassifyStatus 把 HTTP 状态码归类成统一错误码与可重试标记。
//
// 2xx 返回空码（不构造错误）。这条映射是入站两条 HTTP 形态与出站两个
// 客户端共用的 —— 出站若返回 401，同样是 AUTH_FAILED，不另造词。
func ClassifyStatus(status int) (Code, bool) {
	switch {
	case status >= 200 && status < 300:
		return "", false
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return CodeAuthFailed, false
	case status == http.StatusNotFound:
		return CodeEndpointNotFound, false
	case status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout:
		return CodeUpstreamTimeout, true
	case status == http.StatusTooManyRequests:
		// 限流：退避后重投。
		return CodeUpstream4xx, true
	case status >= 500:
		return CodeUpstream5xx, true
	default:
		return CodeUpstream4xx, false
	}
}

// Error 带阶段与设备键的结构化错误。
//
// 「阶段」是接缝的名字（device_gateway / asset_ledger / ingest_queue …），
// 「设备键」是出问题的那台设备或那条台账记录 —— 排查时能直接定位到接缝。
type Error struct {
	// Code 错误码。
	Code Code
	// Stage 阶段：哪条接缝出的问题。
	Stage string
	// DeviceKey 设备键 / 台账记录键；为空表示与具体设备无关。
	DeviceKey string
	// Retryable 是否值得重投。
	Retryable bool
	// Message 一句可执行的说明。
	Message string
	// Fields 额外的结构化上下文（可为 nil）。
	//
	// 放「同一个错误码下这一次具体是哪台、哪个状态」这类信息 —— 比如台账
	// 409 冲突时，本地期望状态与远端当前状态各放一个键，冲突队列与界面
	// 直接取这两个键并排显示，不必再从 Message 里抠字符串。
	Fields map[string]string
	// Err 原始错误（可为 nil）。
	Err error
}

// Error 渲染成「错误码 [阶段/设备键] 说明」。
func (e *Error) Error() string {
	switch {
	case e.Stage != "" && e.DeviceKey != "":
		return fmt.Sprintf("%s [%s/%s] %s", e.Code, e.Stage, e.DeviceKey, e.Message)
	case e.Stage != "":
		return fmt.Sprintf("%s [%s] %s", e.Code, e.Stage, e.Message)
	case e.DeviceKey != "":
		return fmt.Sprintf("%s [%s] %s", e.Code, e.DeviceKey, e.Message)
	default:
		return fmt.Sprintf("%s %s", e.Code, e.Message)
	}
}

// Unwrap 保留原始错误，errors.Is / errors.As 仍能向下匹配。
func (e *Error) Unwrap() error { return e.Err }

// CodeOf 从任意错误里取错误码；不是结构化错误时返回空串。
func CodeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return string(e.Code)
	}
	return ""
}

// RetryableOf 判断一个错误是否值得重投。
func RetryableOf(err error) bool {
	var e *Error
	if errors.As(err, &e) {
		return e.Retryable
	}
	return false
}

// Is 判断错误是否为指定错误码。
func Is(err error, code Code) bool {
	return CodeOf(err) == string(code)
}

// New 造一个结构化错误。
func New(code Code, stage, deviceKey, message string) *Error {
	return &Error{
		Code:      code,
		Stage:     stage,
		DeviceKey: deviceKey,
		Retryable: Retryable(code),
		Message:   message,
	}
}
