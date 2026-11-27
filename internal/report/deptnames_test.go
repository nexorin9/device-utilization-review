package report

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// TestLoadDeptNamesUTF8 科室映射：UTF-8（带 BOM）+ 表头行要能读。
func TestLoadDeptNamesUTF8(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dept_names.csv")
	content := "\ufeffdept_code,dept_name\n1001,放射科\n1002,超声科\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("写科室映射失败: %v", err)
	}
	names, err := LoadDeptNames(path)
	if err != nil {
		t.Fatalf("读科室映射失败: %v", err)
	}
	if names["1001"] != "放射科" {
		t.Fatalf("1001 的科室名不对：%q", names["1001"])
	}
	if names["1002"] != "超声科" {
		t.Fatalf("1002 的科室名不对：%q", names["1002"])
	}
	if len(names) != 2 {
		t.Fatalf("表头行不该被当成数据：%v", names)
	}
}

// TestLoadDeptNamesGB18030 科室映射：GB18030 编码（Excel 另存的中文 CSV 常见）要能读。
func TestLoadDeptNamesGB18030(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dept_names.csv")
	encoded, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("dept_code,dept_name\n1001,放射科\n"))
	if err != nil {
		t.Fatalf("编码失败: %v", err)
	}
	if err := os.WriteFile(path, encoded, 0o644); err != nil {
		t.Fatalf("写科室映射失败: %v", err)
	}
	names, err := LoadDeptNames(path)
	if err != nil {
		t.Fatalf("读 GB18030 科室映射失败: %v", err)
	}
	if names["1001"] != "放射科" {
		t.Fatalf("GB18030 解码出来的科室名不对：%q", names["1001"])
	}
}

// TestLoadDeptNamesMissingFile 文件不存在要报错（不是静默返回空表）。
func TestLoadDeptNamesMissingFile(t *testing.T) {
	if _, err := LoadDeptNames(filepath.Join(t.TempDir(), "nope.csv")); err == nil {
		t.Fatal("科室映射文件不存在却没报错")
	}
}
