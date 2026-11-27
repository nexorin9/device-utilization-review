package entity

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// 绑定率快照的持久化。
//
// 快照按日落一份 JSON：设备科要看「上周这套口径的绑定率是多少、补完映射
// 之后这周有没有上来」，没有历史快照就只能靠人记。文件是 JSON，信息科能
// 自己看一眼；写入用「临时文件 + 改名」，中途断电不会留下半截文件。

// bindingRateSnapshotFileVersion 快照文件格式版本。
const bindingRateSnapshotFileVersion = 1

// BindingRateSnapshot 绑定率日快照。
type BindingRateSnapshot struct {
	// Date 快照日期（YYYY-MM-DD）。
	Date string `json:"date"`
	// At 快照生成时点。
	At time.Time `json:"at"`
	// Rate 总体口径。
	Rate BindingRate `json:"rate"`
	// BySource 按来源拆分。
	BySource []SourceBindingRate `json:"by_source"`
	// ByDeviceKey 按台账资产编号拆分。
	ByDeviceKey []DeviceBindingCount `json:"by_device_key"`
	// LedgerDevices 台账在册设备总数。
	LedgerDevices int `json:"ledger_devices"`
	// RetiredDevices 其中已注销的台数。
	RetiredDevices int `json:"retired_devices"`
}

// BindingRateDelta 两个快照的对比（to 减 from）。
//
// 差值给的是百分点，不是相对百分比 —— 「绑定成功率从 80% 到 85%」说的是
// 5 个百分点，不是涨了 6.25%。
type BindingRateDelta struct {
	// From 基准日期。
	From string `json:"from"`
	// To 对比日期。
	To string `json:"to"`
	// BindRateDelta 绑定成功率变化（百分点）。
	BindRateDelta float64 `json:"bind_rate_delta"`
	// AmbiguousRateDelta 歧义率变化（百分点）。
	AmbiguousRateDelta float64 `json:"ambiguous_rate_delta"`
	// RejectRateDelta 拒收率变化（百分点）。
	RejectRateDelta float64 `json:"reject_rate_delta"`
	// PendingRateDelta 待绑定率变化（百分点）。
	PendingRateDelta float64 `json:"pending_rate_delta"`
	// BoundDevicesDelta 已绑定设备数变化（台）。
	BoundDevicesDelta int `json:"bound_devices_delta"`
	// RejectedCodesDelta 拒收编号数变化（个）。
	RejectedCodesDelta int `json:"rejected_codes_delta"`
	// AmbiguousCodesDelta 歧义编号数变化（个）。
	AmbiguousCodesDelta int `json:"ambiguous_codes_delta"`
}

// bindingRateSnapshotFile 快照文件。
type bindingRateSnapshotFile struct {
	Version  int                 `json:"version"`
	Snapshot BindingRateSnapshot `json:"snapshot"`
}

// SnapshotStore 绑定率快照存储：按日一份 JSON。
type SnapshotStore struct {
	// Dir 快照目录。
	Dir string
}

// NewSnapshotStore 建一个快照存储。
func NewSnapshotStore(dir string) *SnapshotStore { return &SnapshotStore{Dir: dir} }

// Path 某个日期的快照文件路径。
func (s *SnapshotStore) Path(date string) string {
	return filepath.Join(s.Dir, "binding-rate-"+date+".json")
}

// Save 落一份日快照。
//
// 同日覆盖：一天就一份，重跑以最后一次为准 —— 快照是「当天这套口径的覆盖
// 情况」，不是流水账。
func (s *SnapshotStore) Save(snap BindingRateSnapshot) error {
	if s == nil || strings.TrimSpace(s.Dir) == "" {
		return errors.New("快照目录未配置")
	}
	if strings.TrimSpace(snap.Date) == "" {
		return errors.New("快照日期不能为空")
	}
	if _, err := time.Parse("2006-01-02", snap.Date); err != nil {
		return fmt.Errorf("快照日期 %q 不是 YYYY-MM-DD: %w", snap.Date, err)
	}
	if snap.BySource == nil {
		snap.BySource = []SourceBindingRate{}
	}
	if snap.ByDeviceKey == nil {
		snap.ByDeviceKey = []DeviceBindingCount{}
	}
	f := bindingRateSnapshotFile{Version: bindingRateSnapshotFileVersion, Snapshot: snap}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化绑定率快照: %w", err)
	}
	data = append(data, '\n')

	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return fmt.Errorf("创建快照目录 %s: %w", s.Dir, err)
	}
	path := s.Path(snap.Date)
	// 临时文件 + 改名：中途断电不会留下半截文件。
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("写绑定率快照 %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("落盘绑定率快照 %s: %w", path, err)
	}
	return nil
}

// Load 读某个日期的快照。
func (s *SnapshotStore) Load(date string) (BindingRateSnapshot, error) {
	if s == nil || strings.TrimSpace(s.Dir) == "" {
		return BindingRateSnapshot{}, errors.New("快照目录未配置")
	}
	data, err := os.ReadFile(s.Path(date))
	if err != nil {
		if os.IsNotExist(err) {
			return BindingRateSnapshot{}, fmt.Errorf("没有 %s 的绑定率快照（%s）", date, s.Path(date))
		}
		return BindingRateSnapshot{}, fmt.Errorf("读取绑定率快照 %s: %w", s.Path(date), err)
	}
	var f bindingRateSnapshotFile
	if err := json.Unmarshal(data, &f); err != nil {
		return BindingRateSnapshot{}, fmt.Errorf("解析绑定率快照 %s: %w", s.Path(date), err)
	}
	if f.Version != bindingRateSnapshotFileVersion {
		return BindingRateSnapshot{}, fmt.Errorf("绑定率快照 %s 版本 %d 不支持（当前支持 %d）",
			s.Path(date), f.Version, bindingRateSnapshotFileVersion)
	}
	return f.Snapshot, nil
}

// List 列出全部快照日期（升序）。
//
// 目录不存在不算错误 —— 还没落过快照时返回空列表即可。
func (s *SnapshotStore) List() ([]string, error) {
	if s == nil || strings.TrimSpace(s.Dir) == "" {
		return nil, errors.New("快照目录未配置")
	}
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("读取快照目录 %s: %w", s.Dir, err)
	}
	var dates []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "binding-rate-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		dates = append(dates, strings.TrimSuffix(strings.TrimPrefix(name, "binding-rate-"), ".json"))
	}
	sort.Strings(dates)
	return dates, nil
}

// Compare 两个日期的快照对比（to 减 from）。
func (s *SnapshotStore) Compare(from, to string) (BindingRateDelta, error) {
	fromSnap, err := s.Load(from)
	if err != nil {
		return BindingRateDelta{}, err
	}
	toSnap, err := s.Load(to)
	if err != nil {
		return BindingRateDelta{}, err
	}
	return BindingRateDelta{
		From:                from,
		To:                  to,
		BindRateDelta:       toSnap.Rate.BindRate - fromSnap.Rate.BindRate,
		AmbiguousRateDelta:  toSnap.Rate.AmbiguousRate - fromSnap.Rate.AmbiguousRate,
		RejectRateDelta:     toSnap.Rate.RejectRate - fromSnap.Rate.RejectRate,
		PendingRateDelta:    toSnap.Rate.PendingRate - fromSnap.Rate.PendingRate,
		BoundDevicesDelta:   toSnap.Rate.Counts.Bound.Devices - fromSnap.Rate.Counts.Bound.Devices,
		RejectedCodesDelta:  toSnap.Rate.Counts.Rejected.Codes - fromSnap.Rate.Counts.Rejected.Codes,
		AmbiguousCodesDelta: toSnap.Rate.Counts.Ambiguous.Codes - fromSnap.Rate.Counts.Ambiguous.Codes,
	}, nil
}

// SnapshotOf 从绑定率报告取一份日快照。
func SnapshotOf(rep BindingRateReport, date string, at time.Time) BindingRateSnapshot {
	return BindingRateSnapshot{
		Date:           date,
		At:             at,
		Rate:           rep.Overall,
		BySource:       rep.BySource,
		ByDeviceKey:    rep.ByDeviceKey,
		LedgerDevices:  rep.LedgerDevices,
		RetiredDevices: rep.RetiredDevices,
	}
}
