// Package histest 提供只读 SQL 视图取法用的本地协议替身。
//
// 它属于**测试数据层**：注册一个 database/sql 驱动，用 DSN 前缀描述场景，
// 返回写死的脱敏样例行或指定的数据库错误。产品代码走的是完全真实的
// database/sql 路径（sql.Open → Ping → 只读事务 → Query），
// 替身只是把「连不上」「视图被改名」「账号没权限」这些现场情形
// 变成可复现的测试输入 —— 替身不是最终对接方式。
//
// 用法：把 SQLOptions.Driver 设为 DriverName、DSN 设为某个场景名，
// 例如 histest.ScenarioViewMissing。
package histest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// DriverName 替身注册的驱动名。
//
// 与生产驱动（默认 oracle）分开 —— 替身永远顶不掉生产路径。
const DriverName = "dur-his-view-test"

// 场景名（写进 DSN）。
const (
	// ScenarioOK 正常返回样例行。
	ScenarioOK = "ok"
	// ScenarioViewMissing 视图不存在或已被改名（ORA-00942）。
	ScenarioViewMissing = "view-missing"
	// ScenarioNoPrivilege 只读账号没有权限（ORA-01031）。
	ScenarioNoPrivilege = "no-privilege"
	// ScenarioDialTimeout 建连超时。
	ScenarioDialTimeout = "dial-timeout"
	// ScenarioUnreachable 连不上（连接被拒）。
	ScenarioUnreachable = "unreachable"
	// ScenarioNullCount 计数列为 NULL。
	ScenarioNullCount = "null-count"
	// ScenarioBadColumns 结果集列名与映射对不上（视图列被改名）。
	ScenarioBadColumns = "bad-columns"
	// ScenarioStringTime 时间列以字符串返回（而非 time.Time）。
	ScenarioStringTime = "string-time"
)

// Row 替身返回的一行。
type Row struct {
	// DeviceCode 设备编号。
	DeviceCode string
	// CheckTime 统计时间。
	CheckTime time.Time
	// ItemCode 检查项目码。
	ItemCode string
	// Quantity 检查台次；nil 表示计数为 NULL。
	Quantity *float64
	// DeptCode 科室。
	DeptCode string
}

// Rows 替身返回的样例行（脱敏，与 tests/samples 厂商流水同口径）。
var Rows = []Row{
	{DeviceCode: "VN-8821", CheckTime: time.Date(2025, 5, 2, 9, 30, 0, 0, time.UTC), ItemCode: "IMG-DR", Quantity: f64(6), DeptCode: "1001"},
	{DeviceCode: "VN-8821", CheckTime: time.Date(2025, 5, 3, 8, 0, 0, 0, time.UTC), ItemCode: "IMG-DR", Quantity: f64(6), DeptCode: "1001"},
}

// NullCountRows 含一行计数为 NULL 的样例。
var NullCountRows = []Row{
	{DeviceCode: "VN-8821", CheckTime: time.Date(2025, 5, 2, 9, 30, 0, 0, time.UTC), ItemCode: "IMG-DR", Quantity: f64(6), DeptCode: "1001"},
	{DeviceCode: "VN-8821", CheckTime: time.Date(2025, 5, 3, 8, 0, 0, 0, time.UTC), ItemCode: "IMG-DR", Quantity: nil, DeptCode: "1001"},
}

func f64(v float64) *float64 { return &v }

// 记录最近一次执行的查询与参数，供断言「参数是绑定的、不是拼进 SQL 的」。
var (
	mu        sync.Mutex
	lastQuery string
	lastArgs  []driver.NamedValue
	readOnly  bool
)

// LastQuery 返回最近一次执行的 SQL 文本。
func LastQuery() string {
	mu.Lock()
	defer mu.Unlock()
	return lastQuery
}

// LastArgs 返回最近一次执行的绑定参数（按位置展开）。
func LastArgs() []any {
	mu.Lock()
	defer mu.Unlock()
	out := make([]any, 0, len(lastArgs))
	for _, a := range lastArgs {
		out = append(out, a.Value)
	}
	return out
}

// LastReadOnly 返回最近一次事务是否声明为只读。
func LastReadOnly() bool {
	mu.Lock()
	defer mu.Unlock()
	return readOnly
}

// Reset 清掉记录。
func Reset() {
	mu.Lock()
	defer mu.Unlock()
	lastQuery = ""
	lastArgs = nil
	readOnly = false
}

func record(query string, args []driver.NamedValue) {
	mu.Lock()
	defer mu.Unlock()
	lastQuery = query
	lastArgs = append([]driver.NamedValue(nil), args...)
}

func init() {
	sql.Register(DriverName, &stubDriver{})
}

// stubDriver 替身驱动。
type stubDriver struct{}

func (d *stubDriver) Open(name string) (driver.Conn, error) {
	return &stubConn{scenario: name}, nil
}

// stubConn 替身连接。
type stubConn struct {
	scenario string
}

func (c *stubConn) Prepare(query string) (driver.Stmt, error) {
	return &stubStmt{scenario: c.scenario}, nil
}

func (c *stubConn) Close() error { return nil }

func (c *stubConn) Begin() (driver.Tx, error) { return stubTx{}, nil }

// BeginTx 支持只读事务：账号只读是本项目的硬要求，
// 替身要能把「只读声明」如实记下来供断言。
func (c *stubConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	mu.Lock()
	readOnly = opts.ReadOnly
	mu.Unlock()
	return stubTx{}, nil
}

// Ping 模拟建连阶段：连不上与超时在这一层发生。
func (c *stubConn) Ping(ctx context.Context) error {
	switch c.scenario {
	case ScenarioDialTimeout:
		return errors.New("dial tcp 10.0.0.1:1521: i/o timeout")
	case ScenarioUnreachable:
		return errors.New("dial tcp 10.0.0.1:1521: connect: connection refused")
	}
	return nil
}

// QueryContext 模拟查询阶段：视图缺失与权限不足在这一层发生。
func (c *stubConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	record(query, args)
	switch c.scenario {
	case ScenarioViewMissing:
		return nil, errors.New("ORA-00942: table or view does not exist")
	case ScenarioNoPrivilege:
		return nil, errors.New("ORA-01031: insufficient privileges")
	}
	return newStubRows(c.scenario), nil
}

// stubStmt 走 Prepare 的路径（database/sql 在不支持 Queryer 时会用到）。
type stubStmt struct {
	scenario string
}

func (s *stubStmt) Close() error { return nil }

func (s *stubStmt) NumInput() int { return -1 }

func (s *stubStmt) Exec(args []driver.Value) (driver.Result, error) {
	return nil, errors.New("只读视图不接受写入")
}

func (s *stubStmt) Query(args []driver.Value) (driver.Rows, error) {
	named := make([]driver.NamedValue, 0, len(args))
	for i, a := range args {
		named = append(named, driver.NamedValue{Ordinal: i + 1, Value: a})
	}
	record("", named)
	return newStubRows(s.scenario), nil
}

// stubTx 只读事务占位。
type stubTx struct{}

func (stubTx) Commit() error   { return nil }
func (stubTx) Rollback() error { return nil }

// stubRows 替身结果集。
type stubRows struct {
	scenario string
	rows     []Row
	pos      int
	closed   bool
}

func newStubRows(scenario string) *stubRows {
	rows := Rows
	if scenario == ScenarioNullCount {
		rows = NullCountRows
	}
	return &stubRows{scenario: scenario, rows: rows}
}

func (r *stubRows) Columns() []string {
	if r.scenario == ScenarioBadColumns {
		// 视图列被改名：返回一组与映射对不上的列名。
		return []string{"device_code", "stat_time", "item_code", "count"}
	}
	return []string{"device_code", "check_time", "item_code", "quantity", "dept_code"}
}

func (r *stubRows) Close() error {
	r.closed = true
	return nil
}

func (r *stubRows) Next(dest []driver.Value) error {
	if r.pos >= len(r.rows) {
		return io.EOF
	}
	row := r.rows[r.pos]
	r.pos++
	ts := any(row.CheckTime)
	if r.scenario == ScenarioStringTime {
		ts = row.CheckTime.UTC().Format("2006-01-02T15:04:05Z")
	}
	var qty any
	if row.Quantity != nil {
		qty = *row.Quantity
	}
	dest[0] = row.DeviceCode
	dest[1] = ts
	dest[2] = row.ItemCode
	dest[3] = qty
	dest[4] = row.DeptCode
	return nil
}

// Describe 渲染替身场景说明，供测试失败信息用。
func Describe(scenario string) string {
	return fmt.Sprintf("histest 场景 %q", scenario)
}
