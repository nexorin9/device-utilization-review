package ingest

import (
	"os"
	"path/filepath"
	"testing"

	"device-utilization-review/internal/ingest/xlsxfixture"
)

// writeFixture 把夹具写到临时目录并返回路径。
func writeFixture(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("写夹具失败: %v", err)
	}
	return path
}

// TestReadXLSXSharedAndInlineCells 共享字符串、内联字符串与数值三种单元格都要读对。
func TestReadXLSXSharedAndInlineCells(t *testing.T) {
	data, err := xlsxfixture.Build(xlsxfixture.Sheet{
		Name: "设备名录",
		Rows: [][]xlsxfixture.Cell{
			{xlsxfixture.TextCell("设备编号"), xlsxfixture.TextCell("设备名称"), xlsxfixture.TextCell("使用次数")},
			{xlsxfixture.SharedCell("VN-8821"), xlsxfixture.TextCell("数字化X线摄影机"), xlsxfixture.NumberCell(12)},
			{xlsxfixture.TextCell("VN-9001"), xlsxfixture.SharedCell("全自动生化分析仪"), xlsxfixture.NumberCell(7)},
		},
	})
	if err != nil {
		t.Fatalf("构造夹具失败: %v", err)
	}
	doc, err := ReadXLSX(writeFixture(t, "roster.xlsx", data))
	if err != nil {
		t.Fatalf("读取 xlsx 失败: %v", err)
	}
	if doc.Stats.RowsRead != 2 {
		t.Fatalf("数据行 = %d, 期望 2", doc.Stats.RowsRead)
	}
	if doc.Stats.HeaderRows != 1 {
		t.Errorf("表头行 = %d, 期望 1", doc.Stats.HeaderRows)
	}
	first := doc.Records[0]
	if first.Fields[ColAssetNo] != "VN-8821" {
		t.Errorf("设备编号 = %q", first.Fields[ColAssetNo])
	}
	if first.Fields[ColName] != "数字化X线摄影机" {
		t.Errorf("设备名称 = %q", first.Fields[ColName])
	}
	if first.Fields[ColQuantity] != "12" {
		t.Errorf("使用次数 = %q, 期望 12", first.Fields[ColQuantity])
	}
	second := doc.Records[1]
	if second.Fields[ColName] != "全自动生化分析仪" {
		t.Errorf("共享字符串设备名称 = %q", second.Fields[ColName])
	}
}

// TestReadXLSXHeaderAliasAndMissingColumns 中文表头要映射到归一列名；缺的列取值补空。
func TestReadXLSXHeaderAliasAndMissingColumns(t *testing.T) {
	data, err := xlsxfixture.Build(xlsxfixture.Sheet{
		Rows: [][]xlsxfixture.Cell{
			{xlsxfixture.TextCell("设备编码"), xlsxfixture.TextCell("设备名称"), xlsxfixture.TextCell("科室编码")},
			{xlsxfixture.TextCell("VN-8821"), xlsxfixture.TextCell("数字化X线摄影机"), xlsxfixture.TextCell("1001")},
		},
	})
	if err != nil {
		t.Fatalf("构造夹具失败: %v", err)
	}
	doc, err := ReadXLSX(writeFixture(t, "roster.xlsx", data))
	if err != nil {
		t.Fatalf("读取 xlsx 失败: %v", err)
	}
	if len(doc.Records) != 1 {
		t.Fatalf("记录数 = %d, 期望 1", len(doc.Records))
	}
	rec := doc.Records[0]
	if rec.Fields[ColAssetNo] != "VN-8821" {
		t.Errorf("设备编号 = %q", rec.Fields[ColAssetNo])
	}
	if rec.Fields[ColDeptCode] != "1001" {
		t.Errorf("科室编码 = %q", rec.Fields[ColDeptCode])
	}
	if rec.Fields[ColQuantity] != "" {
		t.Errorf("缺列取值应为空，实际 %q", rec.Fields[ColQuantity])
	}
	missing := false
	for _, col := range doc.Stats.MissingColumns {
		if col == ColQuantity {
			missing = true
		}
	}
	if !missing {
		t.Errorf("缺列应被记录，实际 %v", doc.Stats.MissingColumns)
	}
}

// TestReadXLSXNotAZipFile 失败路径：不是 zip 的文件要报错而不是返回空文档。
func TestReadXLSXNotAZipFile(t *testing.T) {
	path := writeFixture(t, "roster.xlsx", []byte("这不是 xlsx，只是纯文本"))
	if _, err := ReadXLSX(path); err == nil {
		t.Fatal("非 xlsx 文件应当报错")
	}
}

// TestReadXLSXEmptyWorkbook 失败路径：工作簿里没有工作表要报错。
func TestReadXLSXEmptyWorkbook(t *testing.T) {
	path := writeFixture(t, "empty.xlsx", []byte("PK\x03\x04"))
	if _, err := ReadXLSX(path); err == nil {
		t.Fatal("空工作簿应当报错")
	}
}
