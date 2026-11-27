package main

import (
	"fmt"
	"os"
	"path/filepath"

	"device-utilization-review/internal/entity"
	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/ingest/filedrop"
)

// 绑定输入的装配。
//
// report 与 bindrate 两个子命令的输入完全一样：资产台账 + 厂商流水 +
// 厂商设备名录 + 显式映射表 + 历史裁决。放一处实现 —— 两边的口径不能漂移，
// 尤其「台账里有多少台在册设备」这种数，report 与 bindrate 差一个数就说明
// 有一处算错了。

// bindingContext 绑定输入的装配结果。
type bindingContext struct {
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
	// RosterPath 名录文件路径（用于回显；没找到时也在路径里）。
	RosterPath string
	// Binder 绑定器（裁决要调它）。
	Binder *entity.Binder
	// Built 本轮绑定结果。
	Built entity.BuildResult
	// History 读入的历史裁决条数。
	History int
}

// loadBindingContext 装载台账与厂商流水并做实体键绑定。
func loadBindingContext(samples, ledgerFile, rosterFile, mappingFile, adjudicationsFile string) (*bindingContext, error) {
	ledgerPath := filepath.Join(samples, ledgerFile)
	if _, err := os.Stat(ledgerPath); err != nil {
		return nil, fmt.Errorf("找不到资产台账导出 %s: %w", ledgerPath, err)
	}
	led, ledgerStats, err := entity.LoadLedger(ledgerPath, ingest.DefaultCSVOptions())
	if err != nil {
		return nil, fmt.Errorf("读取资产台账: %w", err)
	}

	fd, err := filedrop.ReadDir(samples, usageFilePrefix, filedrop.DefaultOptions())
	if err != nil {
		return nil, fmt.Errorf("读取厂商流水: %w", err)
	}
	if fd.Stats.Files == 0 {
		return nil, fmt.Errorf("目录 %s 下没有匹配 %s*.csv 的厂商流水文件", samples, usageFilePrefix)
	}

	// 厂商设备名录：待绑定区的候选属性从这儿来。名录不在就不给候选 ——
	// 但要打印一句，让设备科知道「这批待绑定为什么没有候选可点」。
	var catalog *entity.Catalog
	rosterPath := filepath.Join(samples, rosterFile)
	if rosterFile != "" {
		if _, statErr := os.Stat(rosterPath); statErr == nil {
			catalog, err = entity.LoadCatalog(rosterPath)
			if err != nil {
				return nil, fmt.Errorf("读取厂商设备名录: %w", err)
			}
		}
	}

	// 显式映射表：台账别名覆盖不到的编号走这张表。表里指向台账中不存在资产的
	// 条目当场报出来 —— 静默生效的过期映射比没有映射更危险。
	var mappingTable *entity.Mapping
	if mappingFile != "" {
		mappingTable, err = entity.LoadMapping(mappingFile)
		if err != nil {
			return nil, fmt.Errorf("读取显式映射表: %w", err)
		}
	}

	// 历史裁决：人工拍过板的事实在重启后仍然生效。
	history, err := entity.LoadAdjudications(adjudicationsFile)
	if err != nil {
		return nil, err
	}

	binder := entity.NewBinderWith(led, entity.BinderOptions{
		Catalog:       catalog,
		Mapping:       mappingTable,
		Adjudications: history,
	})
	built := binder.BuildFacts(fd.Rows)

	return &bindingContext{
		Ledger:      led,
		LedgerStats: ledgerStats,
		FileDrop:    fd,
		Catalog:     catalog,
		Mapping:     mappingTable,
		RosterPath:  rosterPath,
		Binder:      binder,
		Built:       built,
		History:     len(history),
	}, nil
}
