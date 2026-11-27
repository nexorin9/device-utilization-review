package entity

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// 裁决记录的持久化。
//
// 人工裁决是院内事实：设备科今天核对过「VN-9100 就是 ZC-2021-0188」，
// 明天重启服务后这条决定仍然生效 —— 否则每次重启都要把同样的歧义再裁决
// 一遍，裁决记录也就失去意义了。
//
// 文件是 JSON：信息科要能自己看一眼、人工改一行，不用学一套数据库。
// 写入用「临时文件 + 改名」，中途断电不会留下半截文件。

// adjudicationFileVersion 裁决文件格式版本。
const adjudicationFileVersion = 1

// adjudicationJSON 裁决记录的文件形态。
type adjudicationJSON struct {
	VendorCode string    `json:"vendor_code"`
	AssetNo    string    `json:"asset_no"`
	AssetName  string    `json:"asset_name,omitempty"`
	By         string    `json:"by"`
	At         time.Time `json:"at"`
	Note       string    `json:"note,omitempty"`
	MergedRows int       `json:"merged_rows"`
}

// adjudicationFile 裁决文件。
type adjudicationFile struct {
	Version       int                `json:"version"`
	Adjudications []adjudicationJSON `json:"adjudications"`
}

// LoadAdjudications 读裁决文件。
//
// 文件不存在不算错误 —— 返回空列表即可（第一次用还没裁决过）。
func LoadAdjudications(path string) ([]Adjudication, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("读取裁决文件 %s: %w", path, err)
	}
	var f adjudicationFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("解析裁决文件 %s: %w", path, err)
	}
	out := make([]Adjudication, 0, len(f.Adjudications))
	for _, j := range f.Adjudications {
		if j.VendorCode == "" || j.AssetNo == "" {
			continue
		}
		out = append(out, Adjudication{
			VendorCode: j.VendorCode,
			AssetNo:    j.AssetNo,
			AssetName:  j.AssetName,
			By:         j.By,
			At:         j.At,
			Note:       j.Note,
			MergedRows: j.MergedRows,
		})
	}
	return out, nil
}

// SaveAdjudications 写裁决文件。
//
// 按厂商编号排序后写，保证同一份裁决集合两次写出的文件逐字节一致。
func SaveAdjudications(path string, ads []Adjudication) error {
	if path == "" {
		return nil
	}
	sorted := append([]Adjudication(nil), ads...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].VendorCode < sorted[j].VendorCode })

	f := adjudicationFile{Version: adjudicationFileVersion}
	for _, a := range sorted {
		if a.VendorCode == "" || a.AssetNo == "" {
			continue
		}
		f.Adjudications = append(f.Adjudications, adjudicationJSON{
			VendorCode: a.VendorCode,
			AssetNo:    a.AssetNo,
			AssetName:  a.AssetName,
			By:         a.By,
			At:         a.At,
			Note:       a.Note,
			MergedRows: a.MergedRows,
		})
	}
	if f.Adjudications == nil {
		f.Adjudications = []adjudicationJSON{}
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化裁决记录: %w", err)
	}
	data = append(data, '\n')

	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("创建裁决文件目录 %s: %w", dir, err)
		}
	}
	// 临时文件 + 改名：中途断电不会留下半截文件。
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("写裁决文件 %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("落盘裁决文件 %s: %w", path, err)
	}
	return nil
}
