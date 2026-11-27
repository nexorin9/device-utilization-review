package goldmatch

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// overrideFile 口径覆盖文件（YAML）。
//
// 格式：
//
//	defaults:
//	  threshold: 0.35
//	cases:
//	  G017:
//	    for_days: 3
//
// 与规则集 YAML 同一套写法，设备科改口径时不用学第二种语法。
type overrideFile struct {
	Defaults yamlOverride            `yaml:"defaults"`
	Cases    map[string]yamlOverride `yaml:"cases"`
}

// yamlOverride YAML 侧的覆盖字段。
//
// 指针 + omitempty：零值与「不覆盖」分得开 —— 阈值 0 与「不改阈值」
// 不是一回事。
type yamlOverride struct {
	Threshold           *float64 `yaml:"threshold,omitempty"`
	ForDays             *int     `yaml:"for_days,omitempty"`
	BaselineAlgorithm   *string  `yaml:"baseline_algorithm,omitempty"`
	MinCoverageDays     *int     `yaml:"min_coverage_days,omitempty"`
	DirtyRatioThreshold *float64 `yaml:"dirty_ratio_threshold,omitempty"`
	ObservationDays     *int     `yaml:"observation_days,omitempty"`
	WindowDays          *int     `yaml:"window_days,omitempty"`
}

// LoadOverride 读口径覆盖文件。
//
// 覆盖文件里出现金标准里没有的用例编号时直接报错 —— 那多半是写错了
// 编号，静默忽略会让人以为「覆盖生效了但没效果」。
func LoadOverride(path string) (Override, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Override{}, fmt.Errorf("读口径覆盖文件 %s 失败: %w", path, err)
	}
	var f overrideFile
	if err := yaml.Unmarshal(data, &f); err != nil {
		return Override{}, fmt.Errorf("口径覆盖文件 %s 不是合法 YAML: %w", path, err)
	}
	ov := Override{
		Defaults: RuleOverride{
			Threshold:         f.Defaults.Threshold,
			ForDays:           f.Defaults.ForDays,
			BaselineAlgorithm: f.Defaults.BaselineAlgorithm,
			MinCoverageDays:   f.Defaults.MinCoverageDays,
			DirtyRatioThresh:  f.Defaults.DirtyRatioThreshold,
			ObservationDays:   f.Defaults.ObservationDays,
			WindowDays:        f.Defaults.WindowDays,
		},
		Cases: map[string]RuleOverride{},
		Path:  path,
	}
	for id, c := range f.Cases {
		ov.Cases[id] = RuleOverride{
			Threshold:         c.Threshold,
			ForDays:           c.ForDays,
			BaselineAlgorithm: c.BaselineAlgorithm,
			MinCoverageDays:   c.MinCoverageDays,
			DirtyRatioThresh:  c.DirtyRatioThreshold,
			ObservationDays:   c.ObservationDays,
			WindowDays:        c.WindowDays,
		}
	}
	return ov, nil
}

// CheckCaseIDs 核对覆盖文件里点名的用例是否都存在于金标准里。
func (o Override) CheckCaseIDs(cases []Case) error {
	known := map[string]bool{}
	for _, c := range cases {
		known[c.CaseID] = true
	}
	for id := range o.Cases {
		if !known[id] {
			return fmt.Errorf("口径覆盖文件 %s 点名的用例 %s 不在金标准里（写错编号了？）", o.Path, id)
		}
	}
	return nil
}
