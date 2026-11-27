package verdict

import (
	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/ingest/filedrop"
)

// 接入统计与歧义队列 → 判定入参的翻译层。
//
// 为什么放在判定包而不是接入包：这两件事产出的都是**判定入参**
// （SourceQuality / AmbiguityHit），而且它们决定判定结果 —— 坏行占比按
// 什么口径算、歧义摊到谁名下，直接影响一台设备这一期判「闲置」还是判
// 「数据不全」。
//
// 所以它们只有一处实现：命令行出清单与常驻服务出界面用的是同一个函数。
// 两边各写一份，早晚漂 —— 清单里写「数据不全」、界面上写「闲置」，设备科
// 拿哪份为准都得吵一架。

// SourceQualities 把接入统计翻译成各来源的数据质量。
//
// 坏行占比按**来源**（厂商投递的每一份文件）统计，不按设备分摊：脏行
// 常常连设备编号都认不出（时间坏掉、数量不是数字），按设备分摊是假精确。
// 设备科问「这台机器为什么判数据不全」，答案要能落到「哪个厂商的这份
// 文件坏了」这一级。
func SourceQualities(fd *filedrop.Result) []SourceQuality {
	if fd == nil {
		return nil
	}
	out := make([]SourceQuality, 0, len(fd.PerFile))
	for _, f := range fd.PerFile {
		if f.Rows == 0 && f.Dirty == 0 {
			continue
		}
		out = append(out, SourceQuality{
			Source:          f.Path,
			TotalRows:       f.Rows + f.Dirty,
			DirtyRows:       f.Dirty,
			UndecodableRows: f.Undecodable,
		})
	}
	return out
}

// AmbiguityHitsByAsset 把歧义队列摊到候选设备上。
//
// 返回：台账资产编号 → 挂在它身上的未裁决歧义。已裁决的条目不算 ——
// 那批行已经并入设备名下，走正常判定。
func AmbiguityHitsByAsset(built entity.BuildResult) map[string][]AmbiguityHit {
	if built.Queue == nil {
		return nil
	}
	out := map[string][]AmbiguityHit{}
	for _, e := range built.Queue.Entries() {
		if e.Adjudication != nil {
			continue
		}
		cands := make([]string, 0, len(e.Candidates))
		for _, c := range e.Candidates {
			cands = append(cands, c.Asset.AssetNo)
		}
		if len(cands) == 0 {
			continue
		}
		hit := AmbiguityHit{VendorCode: e.VendorCode, Candidates: cands}
		for _, a := range cands {
			out[a] = append(out[a], hit)
		}
	}
	return out
}
