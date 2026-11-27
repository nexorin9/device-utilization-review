package filedrop

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/ingest/xlsxfixture"
	"golang.org/x/text/encoding/simplifiedchinese"
)

const sampleDir = "../../../tests/samples"

// TestReadSamples 读真实形态样例：脏行跳过计数、编码回退、多表头都要看得见。
func TestReadSamples(t *testing.T) {
	res, err := ReadDir(sampleDir, "vendor_usage", DefaultOptions())
	if err != nil {
		t.Fatalf("读取样例失败: %v", err)
	}
	if res.Stats.Files != 1 {
		t.Fatalf("文件数 = %d, 期望 1", res.Stats.Files)
	}
	if res.Stats.Rows < 400 {
		t.Fatalf("读到的数据行 = %d, 期望 ≥400", res.Stats.Rows)
	}
	// 样例里故意放了 5 条脏行：空数量、时间非法、数量非数字、设备号为空、字段数多于表头
	if res.Stats.DirtyRows != 5 {
		t.Errorf("脏行 = %d, 期望 5", res.Stats.DirtyRows)
	}
	if res.Stats.MissingQuantity != 1 {
		t.Errorf("空数量脏行 = %d, 期望 1", res.Stats.MissingQuantity)
	}
	if res.Stats.BadTime != 1 {
		t.Errorf("时间非法脏行 = %d, 期望 1", res.Stats.BadTime)
	}
	if res.Stats.BadQuantity != 1 {
		t.Errorf("数量非数字脏行 = %d, 期望 1", res.Stats.BadQuantity)
	}
	if res.Stats.MissingDevice != 1 {
		t.Errorf("设备号为空脏行 = %d, 期望 1", res.Stats.MissingDevice)
	}
	if res.Stats.ExtraFieldRows != 1 {
		t.Errorf("字段数多于表头 = %d, 期望 1", res.Stats.ExtraFieldRows)
	}
	// 表头前两行是厂商说明行；文件中间还有一行拼接产生的重复表头
	if res.Stats.PreambleRows != 2 {
		t.Errorf("说明行 = %d, 期望 2", res.Stats.PreambleRows)
	}
	if res.Stats.RepeatHeaders != 1 {
		t.Errorf("重复表头 = %d, 期望 1", res.Stats.RepeatHeaders)
	}
	// 生僻字设备名的 60 行是 GB18030 编码，必须走回退解码
	if res.Stats.GB18030Lines != 60 {
		t.Errorf("GB18030 回退行 = %d, 期望 60", res.Stats.GB18030Lines)
	}
	if res.Stats.UnmappedItemCode != 0 {
		t.Errorf("指标码未登记 = %d, 期望 0", res.Stats.UnmappedItemCode)
	}
}

// TestGB18030Decoded 生僻字设备名必须解码成正确的中文，不能是乱码。
func TestGB18030Decoded(t *testing.T) {
	res, err := ReadDir(sampleDir, "vendor_usage", DefaultOptions())
	if err != nil {
		t.Fatalf("读取样例失败: %v", err)
	}
	found := 0
	for _, row := range res.Rows {
		name := row.Fields[ingest.ColDeviceName]
		if name == "钬激光碎石机" {
			found++
		}
		if strings.Contains(name, "�") {
			t.Fatalf("第 %d 行设备名含替换字符: %q", row.Line, name)
		}
	}
	if found == 0 {
		t.Fatal("没有读到 GB18030 解码后的中文设备名 钬激光碎石机")
	}
}

// TestRowRefPointsBack 证据行引用必须能对回原始文件的行号。
func TestRowRefPointsBack(t *testing.T) {
	res, err := ReadDir(sampleDir, "vendor_usage", DefaultOptions())
	if err != nil {
		t.Fatalf("读取样例失败: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(sampleDir, "vendor_usage.csv"))
	if err != nil {
		t.Fatalf("读原始文件失败: %v", err)
	}
	physical := strings.Split(string(raw), "\n")
	for _, row := range res.Rows {
		if row.Line < 1 || row.Line > len(physical) {
			t.Fatalf("行号 %d 越界", row.Line)
		}
		text := physical[row.Line-1]
		if !strings.Contains(text, row.Fields[ingest.ColAssetNo]) {
			t.Fatalf("第 %d 行内容 %q 与设备编号 %q 不符", row.Line, text, row.Fields[ingest.ColAssetNo])
		}
	}
}

// TestZeroByteFileSkipped 厂商写一半落盘的文件本轮按零字节跳过。
func TestZeroByteFileSkipped(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "vendor_usage_empty.csv"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := ReadDir(dir, "vendor_usage", DefaultOptions())
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if res.Stats.Files != 0 || len(res.Rows) != 0 {
		t.Fatalf("零字节文件应被跳过，实际文件数 %d 行数 %d", res.Stats.Files, len(res.Rows))
	}
}

// TestMissingColumnFilled 缺列补空：表头里没有的列取空值而不是报错。
func TestMissingColumnFilled(t *testing.T) {
	dir := t.TempDir()
	content := "asset_no,check_time,quantity\nMD-0001,2025-06-01,4\n"
	if err := os.WriteFile(filepath.Join(dir, "vendor_usage_nocol.csv"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := ReadDir(dir, "vendor_usage", DefaultOptions())
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if len(res.Rows) != 1 {
		t.Fatalf("行数 = %d, 期望 1", len(res.Rows))
	}
	if got := res.Rows[0].Fields[ingest.ColItemCode]; got != "" {
		t.Errorf("缺列取值 = %q, 期望空串", got)
	}
	found := false
	for _, col := range res.Stats.MissingColumns {
		if col == ingest.ColItemCode {
			found = true
		}
	}
	if !found {
		t.Errorf("缺列应被记录，实际缺列 %v", res.Stats.MissingColumns)
	}
}

// --- 投递目录形态（<root>/<日期>/）与落盘完成判定 ---

// writeInboxFile 在投递目录的某个日期子目录里写一个文件。
func writeInboxFile(t *testing.T, root, date, name, content string) string {
	t.Helper()
	dir := filepath.Join(root, date)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建目录失败: %v", err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("写文件失败: %v", err)
	}
	return path
}

// TestInboxReadsDateDirs 投递目录按日期分层：两个日期目录下的流水都要读到，
// 且顺序按「日期 → 文件名」定死，保证可复现。
func TestInboxReadsDateDirs(t *testing.T) {
	root := t.TempDir()
	writeInboxFile(t, root, "2025-06-01", "vendor_usage_a.csv",
		"asset_no,check_time,item_code,quantity\nVN-1,2025-06-01,IMG-DR,3\n")
	writeInboxFile(t, root, "2025-06-02", "vendor_usage_b.csv",
		"asset_no,check_time,item_code,quantity\nVN-2,2025-06-02,IMG-DR,4\n")

	opts := DefaultOptions()
	opts.StableAfter = 0 // 刚写的文件视为已落盘
	res, err := ReadInbox(root, opts)
	if err != nil {
		t.Fatalf("读取投递目录失败: %v", err)
	}
	if res.Stats.Files != 2 {
		t.Fatalf("流水文件数 = %d, 期望 2", res.Stats.Files)
	}
	if res.Stats.Rows != 2 {
		t.Fatalf("流水行数 = %d, 期望 2", res.Stats.Rows)
	}
	if res.Rows[0].Fields[ingest.ColAssetNo] != "VN-1" || res.Rows[1].Fields[ingest.ColAssetNo] != "VN-2" {
		t.Errorf("读取顺序不对: %q / %q", res.Rows[0].Fields[ingest.ColAssetNo], res.Rows[1].Fields[ingest.ColAssetNo])
	}
	for _, f := range res.PerFile {
		if f.Date == "" {
			t.Errorf("文件 %s 没记日期目录", f.Path)
		}
	}
}

// TestInboxSkipsFileNotLanded 厂商正写一半的文件不能读：没有 .done 标记且
// mtime 还在动 → 跳过并计入待处理数。
func TestInboxSkipsFileNotLanded(t *testing.T) {
	root := t.TempDir()
	writeInboxFile(t, root, "2025-06-01", "vendor_usage_a.csv",
		"asset_no,check_time,item_code,quantity\nVN-1,2025-06-01,IMG-DR,3\n")

	opts := DefaultOptions()
	opts.StableAfter = time.Hour // 文件还没静默 → 视为没写完
	res, err := ReadInbox(root, opts)
	if err != nil {
		t.Fatalf("读取投递目录失败: %v", err)
	}
	if res.Stats.Files != 0 || len(res.Rows) != 0 {
		t.Fatalf("未落盘的文件应被跳过，实际文件数 %d 行数 %d", res.Stats.Files, len(res.Rows))
	}
	if res.Stats.PendingFiles != 1 {
		t.Errorf("待处理文件数 = %d, 期望 1", res.Stats.PendingFiles)
	}
}

// TestInboxAcceptsDoneMarker 有 .done 标记的文件一律当作已落盘，不管 mtime。
func TestInboxAcceptsDoneMarker(t *testing.T) {
	root := t.TempDir()
	path := writeInboxFile(t, root, "2025-06-01", "vendor_usage_a.csv",
		"asset_no,check_time,item_code,quantity\nVN-1,2025-06-01,IMG-DR,3\n")
	if err := os.WriteFile(path+".done", []byte("ok"), 0o644); err != nil {
		t.Fatalf("写 .done 标记失败: %v", err)
	}

	opts := DefaultOptions()
	opts.StableAfter = time.Hour
	res, err := ReadInbox(root, opts)
	if err != nil {
		t.Fatalf("读取投递目录失败: %v", err)
	}
	if res.Stats.Files != 1 || len(res.Rows) != 1 {
		t.Fatalf("有 .done 标记的文件应被读到，实际文件数 %d 行数 %d", res.Stats.Files, len(res.Rows))
	}
	if res.Stats.PendingFiles != 0 {
		t.Errorf("待处理文件数 = %d, 期望 0", res.Stats.PendingFiles)
	}
}

// TestInboxReadsRosterXLSX 名录 xlsx 要能读，且与流水分开计数。
func TestInboxReadsRosterXLSX(t *testing.T) {
	root := t.TempDir()
	writeInboxFile(t, root, "2025-06-01", "vendor_usage_a.csv",
		"asset_no,check_time,item_code,quantity\nVN-1,2025-06-01,IMG-DR,3\n")

	data, err := xlsxfixture.Build(xlsxfixture.Sheet{
		Name: "设备名录",
		Rows: [][]xlsxfixture.Cell{
			{xlsxfixture.TextCell("设备编码"), xlsxfixture.TextCell("设备名称"), xlsxfixture.TextCell("使用次数")},
			{xlsxfixture.SharedCell("VN-1"), xlsxfixture.TextCell("数字化X线摄影机"), xlsxfixture.NumberCell(12)},
		},
	})
	if err != nil {
		t.Fatalf("构造名录夹具失败: %v", err)
	}
	rosterPath := filepath.Join(root, "2025-06-01", RosterFileName)
	if err := os.WriteFile(rosterPath, data, 0o644); err != nil {
		t.Fatalf("写名录失败: %v", err)
	}

	opts := DefaultOptions()
	opts.StableAfter = 0
	res, err := ReadInbox(root, opts)
	if err != nil {
		t.Fatalf("读取投递目录失败: %v", err)
	}
	if res.Stats.RosterFiles != 1 {
		t.Fatalf("名录文件数 = %d, 期望 1", res.Stats.RosterFiles)
	}
	if res.Stats.RosterRows != 1 {
		t.Fatalf("名录行数 = %d, 期望 1", res.Stats.RosterRows)
	}
	if res.Stats.Rows != 1 {
		t.Errorf("流水行数 = %d, 期望 1（名录不应混进流水）", res.Stats.Rows)
	}
	if len(res.RosterRows) != 1 {
		t.Fatalf("名录原始行数 = %d, 期望 1", len(res.RosterRows))
	}
	if got := res.RosterRows[0].Fields[ingest.ColAssetNo]; got != "VN-1" {
		t.Errorf("名录设备编号 = %q", got)
	}
	if got := res.RosterRows[0].Fields[ingest.ColName]; got != "数字化X线摄影机" {
		t.Errorf("名录设备名称 = %q", got)
	}
}

// TestChineseAndSpaceFilename 文件名带中文与空格必须能读，证据锚点用原文件名。
func TestChineseAndSpaceFilename(t *testing.T) {
	root := t.TempDir()
	name := "厂商 流水 中文名.csv"
	writeInboxFile(t, root, "2025-06-01", name,
		"asset_no,check_time,item_code,quantity\nVN-中文,2025-06-01,IMG-DR,3\n")

	opts := DefaultOptions()
	opts.StableAfter = 0
	res, err := ReadInbox(root, opts)
	if err != nil {
		t.Fatalf("读取投递目录失败: %v", err)
	}
	if len(res.Rows) != 1 {
		t.Fatalf("流水行数 = %d, 期望 1", len(res.Rows))
	}
	if res.Rows[0].Source != name {
		t.Errorf("来源标识 = %q, 期望 %q", res.Rows[0].Source, name)
	}
	if res.Rows[0].Fields[ingest.ColAssetNo] != "VN-中文" {
		t.Errorf("设备编号 = %q", res.Rows[0].Fields[ingest.ColAssetNo])
	}
}

// TestEmptyValuesCountedSeparately 可选列取值为空要单独计数，且不算脏行。
func TestEmptyValuesCountedSeparately(t *testing.T) {
	root := t.TempDir()
	writeInboxFile(t, root, "2025-06-01", "vendor_usage_a.csv",
		"asset_no,check_time,item_code,quantity,device_name\nVN-1,2025-06-01,IMG-DR,3,\n")

	opts := DefaultOptions()
	opts.StableAfter = 0
	res, err := ReadInbox(root, opts)
	if err != nil {
		t.Fatalf("读取投递目录失败: %v", err)
	}
	if res.Stats.EmptyValues != 1 {
		t.Errorf("空值计数 = %d, 期望 1", res.Stats.EmptyValues)
	}
	if res.Stats.DirtyRows != 0 {
		t.Errorf("空值不该算脏行，脏行 = %d", res.Stats.DirtyRows)
	}
	if len(res.Rows) != 1 {
		t.Fatalf("流水行数 = %d, 期望 1", len(res.Rows))
	}
}

// TestOversizedRowTruncatedAndTagged 超长行要截断并打标，不静默丢、也不撑爆内存。
func TestOversizedRowTruncatedAndTagged(t *testing.T) {
	root := t.TempDir()
	long := ""
	for i := 0; i < 200; i++ {
		long += "X"
	}
	writeInboxFile(t, root, "2025-06-01", "vendor_usage_a.csv",
		"asset_no,check_time,item_code,quantity,device_name\nVN-1,2025-06-01,IMG-DR,3,"+long+"\n")

	opts := DefaultOptions()
	opts.StableAfter = 0
	opts.CSV.MaxLineBytes = 64 // 故意把行长上限压到很小
	res, err := ReadInbox(root, opts)
	if err != nil {
		t.Fatalf("读取投递目录失败: %v", err)
	}
	if res.Stats.OversizedRows != 1 {
		t.Errorf("超长行计数 = %d, 期望 1", res.Stats.OversizedRows)
	}
	if res.Stats.DirtyRows != 1 {
		t.Errorf("超长行应计脏行，脏行 = %d", res.Stats.DirtyRows)
	}
	if len(res.Rows) != 0 {
		t.Errorf("超长行不应进事实原始行，实际 %d 行", len(res.Rows))
	}
}

// TestSourceCollectBatchPush 走完整主路径：取数 → 逐行构造事实行 → 批量推入。
//
// 两层脏行口径不同，要分得清：
//   - 时间非法这类「结构坏掉」的行在文件投递层就被拦下（计进 DirtyRows），进不了管线；
//   - 指标码未登记这类「结构完好但口径不认识」的行能过投递层，在构造阶段被跳过并计数。
//
// 不管哪一层坏一行，都不废整批。
func TestSourceCollectBatchPush(t *testing.T) {
	root := t.TempDir()
	writeInboxFile(t, root, "2025-06-01", "vendor_usage_a.csv",
		"asset_no,check_time,item_code,quantity\n"+
			"VN-1,2025-06-01,IMG-DR,3\n"+
			"VN-2,2025-06-02,ZZ-UNKNOWN,3\n"+
			"VN-3,2025-06-02,IMG-DR,4\n")

	opts := DefaultOptions()
	opts.StableAfter = 0
	opts.BatchSize = 2
	src := NewSource(root, opts)
	sink := &ingest.MemorySink{}
	col, err := src.Collect(context.Background(), sink, ingest.Window{})
	if err != nil {
		t.Fatalf("采集失败: %v", err)
	}
	if col.Stats.Facts != 2 {
		t.Errorf("事实行 = %d, 期望 2", col.Stats.Facts)
	}
	if col.Stats.Skipped != 1 {
		t.Errorf("跳过行 = %d, 期望 1", col.Stats.Skipped)
	}
	if col.Stats.Unmapped != 1 {
		t.Errorf("指标码未登记 = %d, 期望 1", col.Stats.Unmapped)
	}
	if len(sink.Facts()) != 2 {
		t.Errorf("推入事实行 = %d, 期望 2", len(sink.Facts()))
	}
	if sink.Batches() < 1 {
		t.Errorf("推入批次数 = %d, 期望 ≥1", sink.Batches())
	}
}

// TestFileDropDirtyRowsNeverReachPipeline 文件投递层拦下的坏行进不了管线。
func TestFileDropDirtyRowsNeverReachPipeline(t *testing.T) {
	root := t.TempDir()
	writeInboxFile(t, root, "2025-06-01", "vendor_usage_a.csv",
		"asset_no,check_time,item_code,quantity\n"+
			"VN-1,2025-06-01,IMG-DR,3\n"+
			"VN-2,2025-13-45 99:00,IMG-DR,3\n")

	opts := DefaultOptions()
	opts.StableAfter = 0
	res, err := ReadInbox(root, opts)
	if err != nil {
		t.Fatalf("读取投递目录失败: %v", err)
	}
	if res.Stats.DirtyRows != 1 {
		t.Errorf("脏行 = %d, 期望 1", res.Stats.DirtyRows)
	}
	if res.Stats.BadTime != 1 {
		t.Errorf("时间非法 = %d, 期望 1", res.Stats.BadTime)
	}
	if len(res.Rows) != 1 {
		t.Errorf("原始行 = %d, 期望 1（坏行不进管线）", len(res.Rows))
	}
}

// TestSourceFetchWindowFilter 时间窗过滤：窗外的行不进结果。
func TestSourceFetchWindowFilter(t *testing.T) {
	root := t.TempDir()
	writeInboxFile(t, root, "2025-06-01", "vendor_usage_a.csv",
		"asset_no,check_time,item_code,quantity\n"+
			"VN-1,2025-06-01,IMG-DR,3\n"+
			"VN-2,2025-06-20,IMG-DR,4\n")

	opts := DefaultOptions()
	opts.StableAfter = 0
	src := NewSource(root, opts)
	rows, err := src.Fetch(context.Background(), ingest.Window{
		From: time.Date(2025, 6, 10, 0, 0, 0, 0, time.UTC),
		To:   time.Date(2025, 6, 30, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("取数失败: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("窗内行数 = %d, 期望 1", len(rows))
	}
	if rows[0].Fields[ingest.ColAssetNo] != "VN-2" {
		t.Errorf("窗内设备编号 = %q, 期望 VN-2", rows[0].Fields[ingest.ColAssetNo])
	}
}

// TestGB18030FileDecoded 非 UTF-8 文件要能自动回退解码，不能整片判为脏行。
func TestGB18030FileDecoded(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "2025-06-01")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建目录失败: %v", err)
	}
	// 用 GB18030 编码写入含生僻字的流水文件
	enc, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(
		"asset_no,check_time,item_code,quantity,device_name\n" +
			"VN-7001,2025-06-01,IMG-DR,3,钬激光碎石机\n" +
			"VN-7002,2025-06-02,IMG-DR,4,钬激光碎石机\n"))
	if err != nil {
		t.Fatalf("GB18030 编码失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vendor_usage_gb.csv"), enc, 0o644); err != nil {
		t.Fatalf("写文件失败: %v", err)
	}

	opts := DefaultOptions()
	opts.StableAfter = 0
	res, err := ReadInbox(root, opts)
	if err != nil {
		t.Fatalf("读取投递目录失败: %v", err)
	}
	if res.Stats.GB18030Lines != 2 {
		t.Errorf("GB18030 回退行 = %d, 期望 2", res.Stats.GB18030Lines)
	}
	if res.Stats.UndecodableRows != 0 {
		t.Errorf("解不出来的行 = %d, 期望 0", res.Stats.UndecodableRows)
	}
	if len(res.Rows) != 2 {
		t.Fatalf("读到的行 = %d, 期望 2", len(res.Rows))
	}
	if got := res.Rows[0].Fields[ingest.ColDeviceName]; got != "钬激光碎石机" {
		t.Errorf("设备名 = %q, 期望 钬激光碎石机", got)
	}
}
