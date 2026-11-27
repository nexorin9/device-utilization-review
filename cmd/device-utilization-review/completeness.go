package main

// 完备度判定（R7）在命令行这一侧的接线。
//
// 两件事：
//
//  1. **来源质量**：厂商投递的每一份文件各算一条 —— 读到多少行、多少行是
//     脏行、多少行两种编码都解不出来。坏行占比按来源统计，不按设备分摊：
//     脏行常常连设备编号都认不出，按设备分摊是假精确。
//  2. **未裁决的歧义**：候选设备这一期「说不准」。那批流水在裁决前不并入
//     任何设备，但它可能就是候选设备自己的 —— 判它闲置有可能把一台还在用
//     的设备报成闲置。错判的代价远大于漏判，所以候选设备这一期判数据
//     全，不出闲置结论。

import (
	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/ingest/filedrop"
	"device-utilization-review/internal/verdict"
)

// sourceQualities 把接入层的逐文件统计转成完备度判定要用的来源质量。
//
// 实现放在 internal/verdict（判定入参的翻译层），命令行与常驻服务共用
// 一处 —— 两边各写一份，早晚漂。
func sourceQualities(fd *filedrop.Result) []verdict.SourceQuality {
	return verdict.SourceQualities(fd)
}

// ambiguityHitsByAsset 把歧义队列摊到候选设备上。
//
// 返回：台账资产编号 → 挂在它身上的未裁决歧义。已裁决的条目不算 ——
// 那批行已经并入设备名下，走正常判定。
func ambiguityHitsByAsset(built entity.BuildResult) map[string][]verdict.AmbiguityHit {
	return verdict.AmbiguityHitsByAsset(built)
}
