package config

import (
	"errors"
	"testing"
	"time"
)

// TestDispatchSectionLoads 退避重投与待写回队列参数能从配置文件读进来。
//
// 这一节是「上游抖了怎么办」的设备科口径：重投几次、间隔怎么长、抖动
// 种子是多少、请求落到哪个队列里 —— 都要能从配置上拍，而不是写死在代码里。
func TestDispatchSectionLoads(t *testing.T) {
	yaml := validYAML + `
dispatch:
  retry_attempts: 5
  retry_base_delay: "100ms"
  retry_max_delay: "3s"
  retry_seed: 777
  retry_jitter_ratio: 0.25
  pending_queue_path: "data/pending-demo.json"
  pending_queue_capacity: 42
`
	path := writeTemp(t, "config.yaml", yaml)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("合法配置不应报错: %v", err)
	}
	if cfg.Dispatch.RetryAttempts != 5 {
		t.Errorf("重投次数 = %d，期望 5", cfg.Dispatch.RetryAttempts)
	}
	if cfg.Dispatch.RetryBaseDelay != Duration(100*time.Millisecond) {
		t.Errorf("退避基数 = %s，期望 100ms", cfg.Dispatch.RetryBaseDelay)
	}
	if cfg.Dispatch.RetryMaxDelay != Duration(3*time.Second) {
		t.Errorf("退避上限 = %s，期望 3s", cfg.Dispatch.RetryMaxDelay)
	}
	if cfg.Dispatch.RetrySeed != 777 {
		t.Errorf("抖动种子 = %d，期望 777", cfg.Dispatch.RetrySeed)
	}
	if cfg.Dispatch.RetryJitterRatio != 0.25 {
		t.Errorf("抖动比例 = %v，期望 0.25", cfg.Dispatch.RetryJitterRatio)
	}
	if cfg.Dispatch.PendingQueuePath != "data/pending-demo.json" {
		t.Errorf("待写回队列路径 = %q", cfg.Dispatch.PendingQueuePath)
	}
	if cfg.Dispatch.PendingQueueCapacity != 42 {
		t.Errorf("待写回队列容量 = %d，期望 42", cfg.Dispatch.PendingQueueCapacity)
	}
}

// TestDispatchEnvOverrides 退避参数可由环境变量覆盖。
//
// 同名机器用同一份配置文件即可 —— 换机器时只改环境变量，不改文件。
func TestDispatchEnvOverrides(t *testing.T) {
	cfg := Default()
	env := map[string]string{
		"DUR_DISPATCH_RETRY_ATTEMPTS":         "7",
		"DUR_DISPATCH_RETRY_BASE_DELAY":       "50ms",
		"DUR_DISPATCH_RETRY_MAX_DELAY":        "5s",
		"DUR_DISPATCH_RETRY_SEED":             "20261126",
		"DUR_DISPATCH_RETRY_JITTER_RATIO":     "0.1",
		"DUR_DISPATCH_PENDING_QUEUE_PATH":     "data/pending-env.json",
		"DUR_DISPATCH_PENDING_QUEUE_CAPACITY": "128",
	}
	if err := cfg.ApplyEnvOverrides(lookupMap(env)); err != nil {
		t.Fatalf("环境变量覆盖不应报错: %v", err)
	}
	if cfg.Dispatch.RetryAttempts != 7 {
		t.Errorf("重投次数 = %d，期望 7", cfg.Dispatch.RetryAttempts)
	}
	if cfg.Dispatch.RetryBaseDelay != Duration(50*time.Millisecond) {
		t.Errorf("退避基数 = %s，期望 50ms", cfg.Dispatch.RetryBaseDelay)
	}
	if cfg.Dispatch.RetryMaxDelay != Duration(5*time.Second) {
		t.Errorf("退避上限 = %s，期望 5s", cfg.Dispatch.RetryMaxDelay)
	}
	if cfg.Dispatch.RetrySeed != 20261126 {
		t.Errorf("抖动种子 = %d，期望 20261126", cfg.Dispatch.RetrySeed)
	}
	if cfg.Dispatch.RetryJitterRatio != 0.1 {
		t.Errorf("抖动比例 = %v，期望 0.1", cfg.Dispatch.RetryJitterRatio)
	}
	if cfg.Dispatch.PendingQueuePath != "data/pending-env.json" {
		t.Errorf("待写回队列路径 = %q", cfg.Dispatch.PendingQueuePath)
	}
	if cfg.Dispatch.PendingQueueCapacity != 128 {
		t.Errorf("待写回队列容量 = %d，期望 128", cfg.Dispatch.PendingQueueCapacity)
	}
}

// TestDispatchEnvOverrideInvalidValue 退避参数取非法值 → 结构化错误码。
func TestDispatchEnvOverrideInvalidValue(t *testing.T) {
	cases := []map[string]string{
		{"DUR_DISPATCH_RETRY_ATTEMPTS": "abc"},
		{"DUR_DISPATCH_RETRY_BASE_DELAY": "十秒"},
		{"DUR_DISPATCH_RETRY_SEED": "not-a-number"},
		{"DUR_DISPATCH_RETRY_JITTER_RATIO": "半"},
		{"DUR_DISPATCH_PENDING_QUEUE_CAPACITY": "很多"},
	}
	for _, env := range cases {
		cfg := Default()
		err := cfg.ApplyEnvOverrides(lookupMap(env))
		if err == nil {
			t.Fatalf("%v 应报错", env)
		}
		var ce *Error
		if !errors.As(err, &ce) || ce.Code != CodeInvalidValue {
			t.Fatalf("%v 的错误码不对: 期望 %s，实际 %v", env, CodeInvalidValue, err)
		}
	}
}

// TestDispatchValueRanges 退避参数取值越界 → 结构化错误码。
//
// 越界的三种情形都挡住：次数为 0（等于不重投，配置里写错与不写一样）、
// 上限小于基数（退避序列不单调）、抖动比例越界（比例越界就没有意义）。
func TestDispatchValueRanges(t *testing.T) {
	base := complete()

	cases := []struct {
		name  string
		mut   func(*Config)
		field string
	}{
		{"重投次数为 0", func(c *Config) { c.Dispatch.RetryAttempts = 0 }, "dispatch.retry_attempts"},
		{"退避基数为 0", func(c *Config) { c.Dispatch.RetryBaseDelay = 0 }, "dispatch.retry_base_delay"},
		{"上限小于基数", func(c *Config) {
			c.Dispatch.RetryBaseDelay = Duration(2 * time.Second)
			c.Dispatch.RetryMaxDelay = Duration(time.Second)
		}, "dispatch.retry_max_delay"},
		{"抖动比例大于 1", func(c *Config) { c.Dispatch.RetryJitterRatio = 1.5 }, "dispatch.retry_jitter_ratio"},
		{"抖动比例小于 0", func(c *Config) { c.Dispatch.RetryJitterRatio = -0.1 }, "dispatch.retry_jitter_ratio"},
		{"队列容量为 0", func(c *Config) { c.Dispatch.PendingQueueCapacity = 0 }, "dispatch.pending_queue_capacity"},
	}
	for _, c := range cases {
		cfg := base
		c.mut(&cfg)
		err := cfg.Validate()
		if err == nil {
			t.Errorf("%s 应报错", c.name)
			continue
		}
		var ce *Error
		if !errors.As(err, &ce) {
			t.Errorf("%s 的错误类型不对: %v", c.name, err)
			continue
		}
		if ce.Code != CodeInvalidValue {
			t.Errorf("%s 的错误码 = %s，期望 %s", c.name, ce.Code, CodeInvalidValue)
		}
		if ce.Field != c.field {
			t.Errorf("%s 的字段名 = %q，期望 %q", c.name, ce.Field, c.field)
		}
	}
}
