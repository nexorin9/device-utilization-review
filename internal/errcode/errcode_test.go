package errcode

import (
	"errors"
	"testing"
)

// 统一错误码表必须覆盖的九个码 —— 接入层、写回层与配置层共用这一张表。
// 少一个码，接缝之间的排查词就不统一。
var required = []struct {
	code      Code
	scope     string
	retryable bool
}{
	{CodeConfigMissingCredential, ScopeConfig, false},
	{CodeAuthFailed, ScopeIngest, false},
	{CodeEndpointNotFound, ScopeIngest, false},
	{CodeUpstreamTimeout, ScopeIngest, true},
	{CodeUpstream5xx, ScopeIngest, true},
	{CodeQueueFull, ScopeIngest, true},
	{CodePayloadInvalid, ScopeIngest, false},
	{CodeEncodingUnsupported, ScopeIngest, false},
	{CodePartialSuccess, ScopeIngest, true},
}

// TestRequiredCodesRegistered 九个必备码都在表里，且阶段域与可重试标记符合预期。
func TestRequiredCodesRegistered(t *testing.T) {
	for _, r := range required {
		spec, ok := Lookup(r.code)
		if !ok {
			t.Errorf("错误码 %s 没登记在统一表里", r.code)
			continue
		}
		if spec.Scope != r.scope {
			t.Errorf("错误码 %s 的阶段域 = %q, 期望 %q", r.code, spec.Scope, r.scope)
		}
		if spec.Retryable != r.retryable {
			t.Errorf("错误码 %s 的可重试标记 = %v, 期望 %v", r.code, spec.Retryable, r.retryable)
		}
		if spec.Meaning == "" {
			t.Errorf("错误码 %s 没有说明", r.code)
		}
	}
}

// TestEveryRegisteredCodeHasMeaningAndScope 表里每一条都有阶段域与说明。
func TestEveryRegisteredCodeHasMeaningAndScope(t *testing.T) {
	seen := map[Code]bool{}
	for _, s := range All() {
		if s.Code == "" {
			t.Error("表里有空码")
		}
		if seen[s.Code] {
			t.Errorf("错误码 %s 重复登记", s.Code)
		}
		seen[s.Code] = true
		switch s.Scope {
		case ScopeConfig, ScopeIngest, ScopeDispatch, ScopeStore, ScopeRules, ScopeAudit, ScopeWeb:
		default:
			t.Errorf("错误码 %s 的阶段域 %q 不在登记的域里", s.Code, s.Scope)
		}
		if s.Meaning == "" {
			t.Errorf("错误码 %s 没有说明", s.Code)
		}
	}
}

// TestUnknownCodeNotRetryable 没进表的码一律不可重试：重投没意义。
func TestUnknownCodeNotRetryable(t *testing.T) {
	if Retryable(Code("SOMETHING_NEW")) {
		t.Error("未登记的码不应被判为可重试")
	}
	if Meaning(Code("SOMETHING_NEW")) != "" {
		t.Error("未登记的码不应有说明")
	}
}

// TestClassifyStatus HTTP 状态码归类：401 不可重试、5xx 与超时可重试。
func TestClassifyStatus(t *testing.T) {
	cases := []struct {
		status    int
		wantCode  Code
		retryable bool
	}{
		{200, "", false},
		{204, "", false},
		{401, CodeAuthFailed, false},
		{403, CodeAuthFailed, false},
		{404, CodeEndpointNotFound, false},
		{408, CodeUpstreamTimeout, true},
		{504, CodeUpstreamTimeout, true},
		{429, CodeUpstream4xx, true},
		{400, CodeUpstream4xx, false},
		{422, CodeUpstream4xx, false},
		{500, CodeUpstream5xx, true},
		{503, CodeUpstream5xx, true},
	}
	for _, c := range cases {
		code, retryable := ClassifyStatus(c.status)
		if code != c.wantCode {
			t.Errorf("HTTP %d 归类为 %q, 期望 %q", c.status, code, c.wantCode)
		}
		if retryable != c.retryable {
			t.Errorf("HTTP %d 的可重试标记 = %v, 期望 %v", c.status, retryable, c.retryable)
		}
	}
}

// TestErrorCarriesStageAndDeviceKey 结构化错误带上阶段与设备键。
func TestErrorCarriesStageAndDeviceKey(t *testing.T) {
	err := New(CodeAuthFailed, "device_gateway", "VN-8821", "上游拒绝凭据（HTTP 401）")
	msg := err.Error()
	for _, want := range []string{"AUTH_FAILED", "device_gateway", "VN-8821"} {
		if !contains(msg, want) {
			t.Errorf("错误信息 %q 里缺少 %q", msg, want)
		}
	}
	if CodeOf(err) != "AUTH_FAILED" {
		t.Errorf("CodeOf = %q, 期望 AUTH_FAILED", CodeOf(err))
	}
	if RetryableOf(err) {
		t.Error("AUTH_FAILED 不应判为可重试")
	}
	if !Is(err, CodeAuthFailed) {
		t.Error("Is 应认得 AUTH_FAILED")
	}
}

// TestErrorUnwrapPreservesCause 原始错误仍能被 errors.Is 找到。
func TestErrorUnwrapPreservesCause(t *testing.T) {
	cause := errors.New("底层原因")
	err := &Error{Code: CodeUpstream5xx, Stage: "s", Message: "m", Err: cause, Retryable: true}
	if !errors.Is(err, cause) {
		t.Error("errors.Is 应能穿透到原始错误")
	}
	if !RetryableOf(err) {
		t.Error("UPSTREAM_5XX 应判为可重试")
	}
}

// contains 是 strings.Contains 的本地替身（避免为一个断言引入 import）。
func contains(s, sub string) bool {
	if len(sub) == 0 {
		return true
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
