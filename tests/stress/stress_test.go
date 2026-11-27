package stress

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
)

// TestGeneratorDeterministic 同种子两次生成逐字节一致 —— 压力集要能复现，
// 否则规模问题没法复现、没法交材料。
func TestGeneratorDeterministic(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	optsA := DefaultOptions()
	optsA.OutDir = dirA
	optsB := optsA
	optsB.OutDir = dirB

	manA, err := Generate(optsA)
	if err != nil {
		t.Fatalf("第一次生成失败：%v", err)
	}
	manB, err := Generate(optsB)
	if err != nil {
		t.Fatalf("第二次生成失败：%v", err)
	}
	if manA.Rows != manB.Rows {
		t.Fatalf("两次生成行数不一致：%d vs %d", manA.Rows, manB.Rows)
	}
	for _, rel := range []string{
		filepath.Join("usage-inbox", optsA.DateTag, "vendor_a.csv"),
		filepath.Join("usage-inbox", optsA.DateTag, "vendor_b.csv"),
		filepath.Join("usage-inbox", optsA.DateTag, "vendor_c.csv"),
		"asset_ledger.csv",
	} {
		a := readFile(t, filepath.Join(dirA, rel))
		b := readFile(t, filepath.Join(dirB, rel))
		if !bytes.Equal(a, b) {
			t.Errorf("%s 两次生成不一致", rel)
		}
	}
}

// TestScaleAndDirtyRows 规模与脏行条数符合约定。
func TestScaleAndDirtyRows(t *testing.T) {
	dir := t.TempDir()
	opts := DefaultOptions()
	opts.OutDir = dir
	man, err := Generate(opts)
	if err != nil {
		t.Fatalf("生成失败：%v", err)
	}
	if man.Devices != 200 || man.Days != 90 {
		t.Errorf("规模应为 200 台设备 × 90 天，实际 %d × %d", man.Devices, man.Days)
	}
	if man.DirtyRows != 30 {
		t.Errorf("脏行应为 30 条，实际 %d", man.DirtyRows)
	}
	// 稀疏与季节性形态会跳天，总行数落在合理区间即可（不要求逐天都有流水）。
	if man.Rows < 8000 || man.Rows > 60000 {
		t.Errorf("总行数 %d 不在预期区间（8000~60000）", man.Rows)
	}

	// 三家厂商的字段名变体必须真的不同。
	headers := map[string]string{}
	for _, v := range vendors {
		headers[v.Name] = strings.Join(v.Columns, ",")
	}
	if headers["vendor_a"] == headers["vendor_b"] || headers["vendor_a"] == headers["vendor_c"] {
		t.Errorf("三家厂商的表头没有真正区分：%v", headers)
	}

	// vendor_b 是 GB18030 落盘：按 GB18030 解回来应得到原文。
	path := filepath.Join(dir, "usage-inbox", opts.DateTag, "vendor_b.csv")
	raw := readFile(t, path)
	dec, _, err := transform.Bytes(simplifiedchinese.GB18030.NewDecoder(), raw)
	if err != nil {
		t.Fatalf("GB18030 解码失败：%v", err)
	}
	if !bytes.Contains(dec, []byte("device_no,ts,code,qty")) {
		t.Errorf("GB18030 解码后表头不对：%q", firstLine(string(dec)))
	}
	if n := bytes.Count(dec, []byte("\n")); n < 100 {
		t.Errorf("GB18030 文件行数异常：%d", n)
	}
}

// TestStressSetCarriesNoLabels 压力集**不得带标签**：它只是数据。
func TestStressSetCarriesNoLabels(t *testing.T) {
	dir := t.TempDir()
	opts := DefaultOptions()
	opts.OutDir = dir
	if _, err := Generate(opts); err != nil {
		t.Fatalf("生成失败：%v", err)
	}
	raw := readFile(t, filepath.Join(dir, "manifest.json"))
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("manifest 不是合法 JSON：%v", err)
	}
	for _, banned := range []string{"expected_verdict", "expected_basis", "verdict", "label", "gold"} {
		if _, ok := m[banned]; ok {
			t.Errorf("manifest 里出现了标签类字段 %q —— 压力集只造数据，不造结论", banned)
		}
	}
	if !strings.Contains(m["note"].(string), "不参与通过判定") {
		t.Errorf("manifest 的 note 须写明「不参与通过判定」，实际 %q", m["note"])
	}
}

// TestGeneratorDoesNotReadGold 压力集生成器不得读金标准 ——
// 否则压力集就变成金标准的派生物，准确率又变成自证循环。
func TestGeneratorDoesNotReadGold(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("读目录失败：%v", err)
	}
	for _, e := range entries {
		// 跳过本文件自身：禁用词表就写在检查器里。
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		src := string(readFile(t, e.Name()))
		for _, banned := range []string{"tests/gold", "expected_verdict", "expected_basis", "cases.jsonl"} {
			if strings.Contains(src, banned) {
				t.Errorf("%s 里出现了 %q：压力集生成器不得引用金标准", e.Name(), banned)
			}
		}
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读 %s 失败：%v", path, err)
	}
	return b
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
