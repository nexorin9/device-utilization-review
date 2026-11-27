package main

import "testing"

// TestParseAdjudicateSpecs 裁决参数解析：多个用逗号分隔，写法不对要报错。
//
// 参数解析错了要当场报出来 —— 写错成「VN-9100 ZC-2021-0188」（漏了等号）
// 若被默默忽略，设备科会以为裁决已经生效。
func TestParseAdjudicateSpecs(t *testing.T) {
	specs, err := parseAdjudicateSpecs("VN-9100=ZC-2021-0188, VN-7777=ZC-2022-0308")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(specs) != 2 {
		t.Fatalf("解析出 %d 条, 期望 2", len(specs))
	}
	if specs[0].code != "VN-9100" || specs[0].assetNo != "ZC-2021-0188" {
		t.Errorf("第 1 条 = %+v", specs[0])
	}
	if specs[1].code != "VN-7777" || specs[1].assetNo != "ZC-2022-0308" {
		t.Errorf("第 2 条 = %+v", specs[1])
	}
}

// TestParseAdjudicateSpecsRejectsBadInput 写法不对时报错，不静默忽略。
func TestParseAdjudicateSpecsRejectsBadInput(t *testing.T) {
	for _, bad := range []string{
		"VN-9100 ZC-2021-0188", // 漏了等号
		"VN-9100=",             // 缺资产编号
		"=ZC-2021-0188",        // 缺厂商编号
	} {
		if _, err := parseAdjudicateSpecs(bad); err == nil {
			t.Errorf("写法 %q 应报错", bad)
		}
	}
	// 空输入没有可执行的裁决。
	if _, err := parseAdjudicateSpecs("  ,  "); err == nil {
		t.Error("空输入应报错")
	}
}
