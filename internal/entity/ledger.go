// Package entity 负责权威实体键的绑定：厂商流水里的设备编号 → 资产台账 asset_no。
//
// 绑定失败不是异常而是业务状态：命中 0 条要拒收并计数，命中 ≥2 条进歧义队列，
// 人工确认前不并入任何设备 —— 就近合并会把两台设备的使用量混成一台。
package entity

import (
	"sort"
	"strings"

	"device-utilization-review/internal/ingest"
)

// Asset 资产台账里的一行（权威实体）。
type Asset struct {
	AssetNo      string
	Name         string
	Model        string
	RegCertNo    string
	UDIDI        string
	DeptCode     string
	Status       string
	PurchaseDate string
	InstallDate  string
	// Category 设备类别（影像 / 超声 / 检验 / 治疗 …）。
	//
	// 台账里没这一列时留空 —— 界面上归到「未分类」，不替它猜一个类别。
	Category string
	Aliases  []string // 台账登记的厂商侧设备编号（别名）
}

// AliasHit 一次别名命中：哪台设备、命中了哪个别名写法。
//
// 命中的别名原文要留着 —— 歧义队列里人要看到「这台是靠哪个别名进来的」，
// 只给一个设备编号等于让人盲选。
type AliasHit struct {
	// Asset 命中的台账设备。
	Asset Asset
	// Alias 命中的别名原文（台账里登记的写法）。
	Alias string
}

// Ledger 资产台账索引：asset_no 为权威实体键，别名做二级入口。
type Ledger struct {
	byAsset map[string]Asset
	byAlias map[string][]Asset
	// byAliasNorm 别名归一化后的索引：厂商把同一个编号写成「MD-0032」
	// 「MD 0032」「ＭＤ－００３２」时，也能落到同一台设备上。
	byAliasNorm map[string][]AliasHit
}

// LoadLedger 读取资产台账导出文件，建立 asset_no 与别名索引。
func LoadLedger(path string, opts ingest.CSVOptions) (*Ledger, ingest.CSVStats, error) {
	doc, err := ingest.ReadCSV(path, opts)
	if err != nil {
		return nil, ingest.CSVStats{}, err
	}
	rows := make([]ingest.RawRow, 0, len(doc.Records))
	for _, rec := range doc.Records {
		if rec.Dirty {
			continue
		}
		rows = append(rows, ingest.RawRow{
			Source:  path,
			Fields:  rec.Fields,
			RawLine: rec.RawLine,
		})
	}
	return LedgerFromRawRows(rows), doc.Stats, nil
}

// LedgerFromRawRows 用一批归一原始行建台账索引。
//
// 文件投递（厂商导出台账）与接口取数（资产台账接口）两条路都归一到同一套
// 归一列名，所以索引只有一份实现 —— 权威实体键不能有两套口径。
func LedgerFromRawRows(rows []ingest.RawRow) *Ledger {
	l := &Ledger{
		byAsset:     map[string]Asset{},
		byAlias:     map[string][]Asset{},
		byAliasNorm: map[string][]AliasHit{},
	}
	for _, row := range rows {
		a := Asset{
			AssetNo:      strings.TrimSpace(row.Fields[ingest.ColAssetNo]),
			Name:         row.Fields[ingest.ColName],
			Model:        row.Fields[ingest.ColModel],
			RegCertNo:    row.Fields[ingest.ColRegCertNo],
			UDIDI:        row.Fields[ingest.ColUDIDI],
			DeptCode:     row.Fields[ingest.ColDeptCode],
			Status:       row.Fields[ingest.ColStatus],
			PurchaseDate: row.Fields[ingest.ColPurchaseDate],
			InstallDate:  row.Fields[ingest.ColInstallDate],
			Category:     strings.TrimSpace(row.Fields[ingest.ColCategory]),
		}
		if a.AssetNo == "" {
			continue
		}
		a.Aliases = splitAliases(row.Fields[ingest.ColDeviceAlias])
		l.byAsset[a.AssetNo] = a
		for _, alias := range a.Aliases {
			l.byAlias[alias] = append(l.byAlias[alias], a)
			key := normalizeCode(alias)
			if key != "" {
				l.byAliasNorm[key] = append(l.byAliasNorm[key], AliasHit{Asset: a, Alias: alias})
			}
		}
	}
	for alias := range l.byAlias {
		list := l.byAlias[alias]
		sort.Slice(list, func(i, j int) bool { return list[i].AssetNo < list[j].AssetNo })
		l.byAlias[alias] = list
	}
	for alias := range l.byAliasNorm {
		list := dedupAliasHits(l.byAliasNorm[alias])
		sort.Slice(list, func(i, j int) bool { return list[i].Asset.AssetNo < list[j].Asset.AssetNo })
		l.byAliasNorm[alias] = list
	}
	return l
}

// dedupAliasHits 去掉同一台设备在别名桶里的重复出现。
//
// 一台设备登记了两个写法不同但归一后相同的别名（「MD-0032」与「MD 0032」）时，
// 归一化桶里它会出现两次 —— 那不是歧义，是同一台机器。留最先登记的那个
// 别名写法作为命中依据。
func dedupAliasHits(list []AliasHit) []AliasHit {
	seen := make(map[string]bool, len(list))
	out := make([]AliasHit, 0, len(list))
	for _, h := range list {
		if seen[h.Asset.AssetNo] {
			continue
		}
		seen[h.Asset.AssetNo] = true
		out = append(out, h)
	}
	return out
}

// Asset 按 asset_no 取台账记录。
func (l *Ledger) Asset(assetNo string) (Asset, bool) {
	a, ok := l.byAsset[assetNo]
	return a, ok
}

// Assets 返回台账全部资产（按 asset_no 排序）。
func (l *Ledger) Assets() []Asset {
	out := make([]Asset, 0, len(l.byAsset))
	for _, a := range l.byAsset {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AssetNo < out[j].AssetNo })
	return out
}

// splitAliases 台账别名列用分号或逗号分隔多个厂商侧编号。
func splitAliases(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == ';' || r == ',' || r == '|' })
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
