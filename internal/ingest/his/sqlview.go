package his

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/ingest/httpclient"
)

// sqlReader 只读 SQL 视图取法。
//
// 三条纪律：
//
//  1. 只发 SELECT。视图名与列名先过标识符白名单，设备编号与时间窗一律
//     走绑定参数 —— 配置里一个逗号不能把 SQL 拼成别的东西。
//  2. 账号只读。连接后开只读事务（TxOptions.ReadOnly），全程不写。
//  3. 结构变了要报错。视图被改名（ORA-00942）、列被改名（ORA-00904 或
//     返回列名对不上）、账号没权限（ORA-01031）都要给可区分的错误码，
//     不能变成「一台检查都没有」。
type sqlReader struct {
	opts   SQLOptions
	cols   ColumnMap
	stats  rowStats
	sleep  func(time.Duration)
	dbOpen func(driver, dsn string) (*sql.DB, error)
}

// newSQLReader 建只读视图取数器。
func newSQLReader(opts SQLOptions) *sqlReader {
	if opts.Driver == "" {
		opts.Driver = DefaultSQLDriver
	}
	if opts.View == "" {
		opts.View = DefaultView
	}
	if opts.TokenEnv == "" {
		opts.TokenEnv = DefaultTokenEnv
	}
	if opts.Timeout <= 0 {
		opts.Timeout = httpclient.DefaultTimeout
	}
	return &sqlReader{
		opts:   opts,
		cols:   opts.Columns.withDefaults(),
		sleep:  time.Sleep,
		dbOpen: sql.Open,
	}
}

// viewName 返回视图名（进错误信息）。
func (r *sqlReader) viewName() string { return r.opts.View }

// Fetch 从只读视图取窗口内的检查台次。
func (r *sqlReader) Fetch(ctx context.Context, w ingest.Window) ([]ingest.RawRow, error) {
	// 凭据位检查先于连接：HIS 凭据没配就不该有连接动作 ——
	// 信息科排查时看到「一个连接都没有」比看到「连上了但没权限」好判断。
	if r.opts.TokenProvider == nil {
		return nil, &httpclient.Error{
			Code:      httpclient.CodeAuthFailed,
			Stage:     SQLStage,
			Retryable: false,
			Message:   "未配置凭据读取器，无法取环境变量 " + r.opts.TokenEnv,
		}
	}
	if _, err := r.opts.TokenProvider.Get(r.opts.TokenEnv); err != nil {
		// 凭据缺失：不发起连接。
		return nil, err
	}
	dsn, err := resolveDSN(r.opts.DSN, r.opts.TokenProvider)
	if err != nil {
		// 连接串占位取不到真值：不发起连接。
		return nil, err
	}
	if err := validateView(r.opts.View); err != nil {
		return nil, &httpclient.Error{
			Code:      httpclient.CodePayloadInvalid,
			Stage:     SQLStage,
			Retryable: false,
			Message:   err.Error(),
			Err:       err,
		}
	}
	for _, name := range []string{r.cols.DeviceCode, r.cols.CheckTime, r.cols.ItemCode, r.cols.Quantity} {
		if err := validateIdentifier(name); err != nil {
			return nil, &httpclient.Error{
				Code:      httpclient.CodePayloadInvalid,
				Stage:     SQLStage,
				Retryable: false,
				Message:   err.Error(),
				Err:       err,
			}
		}
	}
	if r.cols.DeptCode != "" {
		if err := validateIdentifier(r.cols.DeptCode); err != nil {
			return nil, &httpclient.Error{
				Code:      httpclient.CodePayloadInvalid,
				Stage:     SQLStage,
				Retryable: false,
				Message:   err.Error(),
				Err:       err,
			}
		}
	}

	var lastErr error
	for attempt := 0; attempt <= r.opts.MaxRetries; attempt++ {
		if attempt > 0 {
			r.sleep(httpclient.Backoff(attempt))
		}
		rows, err := r.fetchOnce(ctx, dsn, w)
		if err == nil {
			return rows, nil
		}
		lastErr = err
		if !httpclient.RetryableOf(err) {
			return nil, err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
	}
	return nil, lastErr
}

// fetchOnce 一次连接 + 一次查询。
func (r *sqlReader) fetchOnce(ctx context.Context, dsn string, w ingest.Window) ([]ingest.RawRow, error) {
	db, err := r.dbOpen(r.opts.Driver, dsn)
	if err != nil {
		return nil, classifySQLError(err, r.opts.View, "打开数据库连接失败")
	}
	defer db.Close()

	reqCtx, cancel := context.WithTimeout(ctx, r.opts.Timeout)
	defer cancel()

	// Ping：把「连不上」与「查不动」分开。连不上时信息科要查的是网络与
	// 监听，不是视图里的数据。
	if err := db.PingContext(reqCtx); err != nil {
		return nil, classifySQLError(err, r.opts.View, "连接只读视图失败")
	}

	// 只读事务：账号只读是硬要求，声明在事务上，不靠约定。
	tx, err := db.BeginTx(reqCtx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, classifySQLError(err, r.opts.View, "开启只读事务失败")
	}
	defer func() { _ = tx.Rollback() }()

	query, args := r.buildQuery(w)
	rows, err := tx.QueryContext(reqCtx, query, args...)
	if err != nil {
		return nil, classifySQLError(err, r.opts.View, "查询只读视图失败")
	}
	defer rows.Close()

	if err := r.checkColumns(rows); err != nil {
		return nil, err
	}

	exams := make([]examRow, 0, 64)
	seq := 0
	for rows.Next() {
		seq++
		var (
			deviceCode string
			checkTime  any
			itemCode   string
			quantity   sql.NullFloat64
			deptCode   sql.NullString
		)
		dest := []any{&deviceCode, &checkTime, &itemCode, &quantity}
		if r.cols.DeptCode != "" {
			dest = append(dest, &deptCode)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, &httpclient.Error{
				Code:      httpclient.CodePayloadInvalid,
				Stage:     SQLStage,
				Retryable: false,
				Message:   fmt.Sprintf("视图第 %d 行读取失败: %v", seq, err),
				Err:       err,
			}
		}
		if strings.TrimSpace(deviceCode) == "" {
			return nil, &httpclient.Error{
				Code:      httpclient.CodePayloadInvalid,
				Stage:     SQLStage,
				Retryable: false,
				Message:   fmt.Sprintf("视图第 %d 行缺设备编号列", seq),
			}
		}
		if strings.TrimSpace(itemCode) == "" {
			return nil, &httpclient.Error{
				Code:      httpclient.CodePayloadInvalid,
				Stage:     SQLStage,
				Retryable: false,
				Message:   fmt.Sprintf("视图第 %d 行缺检查项目列", seq),
			}
		}
		tsText, err := timeToText(checkTime)
		if err != nil {
			return nil, &httpclient.Error{
				Code:      httpclient.CodePayloadInvalid,
				Stage:     SQLStage,
				Retryable: false,
				Message:   fmt.Sprintf("视图第 %d 行的时间列无法解析: %v", seq, err),
				Err:       err,
			}
		}
		// 计数为 NULL 时取值留空 —— 空值会被公共管线按「数量非法」跳过并计数，
		// 绝不会变成 0。0 会被读成「这台设备当天一台检查都没做」。
		qty := ""
		if quantity.Valid {
			qty = formatQuantity(quantity.Float64)
		}
		exams = append(exams, examRow{
			DeviceCode:   strings.TrimSpace(deviceCode),
			CheckTime:    tsText,
			ItemCode:     strings.TrimSpace(itemCode),
			Quantity:     qty,
			NullQuantity: !quantity.Valid,
			DeptCode:     strings.TrimSpace(deptCode.String),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, classifySQLError(err, r.opts.View, "读取只读视图结果失败")
	}
	out, st := rawRows(exams, w)
	r.stats = st
	return out, nil
}

// buildQuery 拼查询语句与绑定参数。
//
// 视图名与列名走标识符白名单（前面已校验），时间窗与设备编号走绑定参数 ——
// 设备编号来自厂商流水，属于外部数据，绝不拼进 SQL 文本。
func (r *sqlReader) buildQuery(w ingest.Window) (string, []any) {
	cols := []string{r.cols.DeviceCode, r.cols.CheckTime, r.cols.ItemCode, r.cols.Quantity}
	if r.cols.DeptCode != "" {
		cols = append(cols, r.cols.DeptCode)
	}
	query := fmt.Sprintf("SELECT %s FROM %s", strings.Join(cols, ", "), r.opts.View)
	var args []any
	if !w.From.IsZero() || !w.To.IsZero() {
		query += " WHERE " + r.cols.CheckTime + " >= ? AND " + r.cols.CheckTime + " <= ?"
		from := w.From
		if from.IsZero() {
			from = time.Unix(0, 0).UTC()
		}
		to := w.To
		if to.IsZero() {
			to = time.Unix(1<<31-1, 0).UTC()
		}
		args = append(args, from, to)
	}
	if devices := cleanCodes(r.opts.Devices); len(devices) > 0 {
		if len(args) == 0 {
			query += " WHERE "
		} else {
			query += " AND "
		}
		if len(devices) == 1 {
			query += r.cols.DeviceCode + " = ?"
			args = append(args, devices[0])
		} else {
			query += r.cols.DeviceCode + " IN (" + strings.TrimSuffix(strings.Repeat("?, ", len(devices)), ", ") + ")"
			for _, d := range devices {
				args = append(args, d)
			}
		}
	}
	return query, args
}

// cleanCodes 清洗设备编号列表：去空、去重、保序。
func cleanCodes(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, c := range in {
		c = strings.TrimSpace(c)
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
	}
	return out
}

// checkColumns 核对结果集的列名。
//
// 视图列被改名时，驱动可能返回一组对不上的列名 —— 这时要报错，
// 不能把别的列当检查台次读进来。
func (r *sqlReader) checkColumns(rows *sql.Rows) error {
	cols, err := rows.Columns()
	if err != nil {
		return &httpclient.Error{
			Code:      httpclient.CodePayloadInvalid,
			Stage:     SQLStage,
			Retryable: false,
			Message:   "读取结果集列名失败: " + err.Error(),
			Err:       err,
		}
	}
	got := map[string]bool{}
	for _, c := range cols {
		got[strings.ToLower(strings.TrimSpace(c))] = true
	}
	need := []string{r.cols.DeviceCode, r.cols.CheckTime, r.cols.ItemCode, r.cols.Quantity}
	if r.cols.DeptCode != "" {
		need = append(need, r.cols.DeptCode)
	}
	for _, n := range need {
		if !got[strings.ToLower(n)] {
			return &httpclient.Error{
				Code:      httpclient.CodePayloadInvalid,
				Stage:     SQLStage,
				Retryable: false,
				Message: fmt.Sprintf("只读视图 %s 的结果集缺列 %q（视图列可能被改名：实际列为 %s）",
					r.opts.View, n, strings.Join(cols, ", ")),
			}
		}
	}
	return nil
}

// timeToText 把驱动返回的时间值统一成可解析文本。
//
// 驱动给什么类型都有可能：Oracle DATE 给 time.Time，字符列给字符串，
// 数值时间戳给整数 —— 归一到一种文本，下游才有统一口径。
func timeToText(v any) (string, error) {
	switch t := v.(type) {
	case nil:
		return "", fmt.Errorf("时间为空")
	case time.Time:
		return t.UTC().Format(time.RFC3339), nil
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return "", fmt.Errorf("时间为空")
		}
		return s, nil
	case []byte:
		s := strings.TrimSpace(string(t))
		if s == "" {
			return "", fmt.Errorf("时间为空")
		}
		return s, nil
	case int64:
		return time.Unix(t, 0).UTC().Format(time.RFC3339), nil
	case float64:
		return time.Unix(int64(t), 0).UTC().Format(time.RFC3339), nil
	default:
		return "", fmt.Errorf("无法识别的时间类型 %T", v)
	}
}

// classifySQLError 把数据库错误归类成结构化错误码。
//
// 归类口径按「信息科下一步该做什么」分：
//
//   - 视图不存在/被改名 → ENDPOINT_NOT_FOUND（不可重试）：去确认视图名；
//   - 账号无权限 → AUTH_FAILED（不可重试）：去要只读账号；
//   - 连接超时/连不上 → UPSTREAM_TIMEOUT / UPSTREAM_UNAVAILABLE（可重试）：查网络与监听；
//   - 列被改名等结构问题 → PAYLOAD_INVALID（不可重试）：改列名映射。
func classifySQLError(err error, view, where string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	upper := strings.ToUpper(msg)
	switch {
	case strings.Contains(upper, "ORA-00942"), strings.Contains(upper, "ORA-04043"):
		return &httpclient.Error{
			Code:      httpclient.CodeEndpointNotFound,
			Stage:     SQLStage,
			Retryable: false,
			Message:   fmt.Sprintf("%s：只读视图 %s 不存在或已被改名", where, view),
			Err:       err,
		}
	case strings.Contains(upper, "ORA-01031"), strings.Contains(upper, "INSUFFICIENT PRIVILEGE"),
		strings.Contains(upper, "ORA-00942 ORACLE"), strings.Contains(upper, "PERMISSION DENIED"):
		return &httpclient.Error{
			Code:      httpclient.CodeAuthFailed,
			Stage:     SQLStage,
			Retryable: false,
			Message:   fmt.Sprintf("%s：只读账号对视图 %s 没有权限", where, view),
			Err:       err,
		}
	case strings.Contains(upper, "ORA-00904"), strings.Contains(upper, "INVALID IDENTIFIER"),
		strings.Contains(upper, "ORA-00942: TABLE OR VIEW"):
		return &httpclient.Error{
			Code:      httpclient.CodePayloadInvalid,
			Stage:     SQLStage,
			Retryable: false,
			Message:   fmt.Sprintf("%s：视图 %s 的列名可能已变更，请核对列名映射", where, view),
			Err:       err,
		}
	case strings.Contains(upper, "TIMEOUT"), strings.Contains(upper, "I/O TIMEOUT"),
		strings.Contains(upper, "CONTEXT DEADLINE EXCEEDED"), errors.Is(err, context.DeadlineExceeded):
		return &httpclient.Error{
			Code:      httpclient.CodeUpstreamTimeout,
			Stage:     SQLStage,
			Retryable: true,
			Message:   fmt.Sprintf("%s：连接只读视图 %s 超时", where, view),
			Err:       err,
		}
	case strings.Contains(upper, "CONNECTION REFUSED"), strings.Contains(upper, "NO LISTENER"),
		strings.Contains(upper, "ORA-12541"), strings.Contains(upper, "ORA-12514"),
		strings.Contains(upper, "ORA-12154"), strings.Contains(upper, "DIAL TCP"),
		strings.Contains(upper, "NO SUCH HOST"), strings.Contains(upper, "UNKNOWN DRIVER"):
		return &httpclient.Error{
			Code:      httpclient.CodeUpstreamUnavailable,
			Stage:     SQLStage,
			Retryable: true,
			Message:   fmt.Sprintf("%s：连不上只读视图 %s（检查网络、监听与数据库驱动注册）", where, view),
			Err:       err,
		}
	default:
		return &httpclient.Error{
			Code:      httpclient.CodeUpstreamUnavailable,
			Stage:     SQLStage,
			Retryable: true,
			Message:   fmt.Sprintf("%s：查询只读视图 %s 失败: %v", where, view, err),
			Err:       err,
		}
	}
}
