package his

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/ingest/httpclient"
)

// httpReader HTTP 聚合计数取法。
//
// 端点：GET {his_base_url}/api/v1/exams?device=&from=&to=
// 凭据：Authorization: Bearer $HIS_TOKEN（真值只从环境变量读）
// 响应：{"items":[{"device_code":"VN-8821","check_time":"2025-05-02T00:00:00Z",
//
//	"item_code":"IMG-DR","quantity":6,"dept_code":"1001"}],
//	"next_cursor":""}
//
// 这一路是只读视图取法的等价路径：视图被改名、账号没权限、连不上时
// 走这里，保证「取数形态」不因为部署形态变化而缺一块。
type httpReader struct {
	client *httpclient.Client
	opts   HTTPOptions
	stats  rowStats
}

// newHTTPReader 建 HTTP 聚合计数取数器。
func newHTTPReader(opts HTTPOptions) *httpReader {
	if opts.TokenEnv == "" {
		opts.TokenEnv = DefaultTokenEnv
	}
	return &httpReader{
		opts: opts,
		client: httpclient.New(httpclient.Options{
			BaseURL:        opts.BaseURL,
			TokenProvider:  opts.TokenProvider,
			TokenEnv:       opts.TokenEnv,
			Timeout:        opts.Timeout,
			ConnectTimeout: opts.ConnectTimeout,
			MaxRetries:     opts.MaxRetries,
			MaxBodyBytes:   opts.MaxBodyBytes,
			PageSize:       opts.PageSize,
		}),
	}
}

// Fetch 按时间窗取 HIS 检查台次的原始行。
func (r *httpReader) Fetch(ctx context.Context, w ingest.Window) ([]ingest.RawRow, error) {
	pager := httpclient.NewPager(0, HTTPStage)
	cursor := ""
	var exams []examRow
	for {
		q := url.Values{}
		if !w.From.IsZero() {
			q.Set("from", w.From.UTC().Format("2006-01-02T15:04:05Z07:00"))
		}
		if !w.To.IsZero() {
			q.Set("to", w.To.UTC().Format("2006-01-02T15:04:05Z07:00"))
		}
		if devices := cleanCodes(r.opts.Devices); len(devices) > 0 {
			q.Set("device", strings.Join(devices, ","))
		}
		if pageSize := r.client.Options().PageSize; pageSize > 0 {
			q.Set("limit", strconv.Itoa(pageSize))
		}
		if cursor != "" {
			q.Set("cursor", cursor)
		}

		var resp examsResponse
		if err := r.client.GetJSON(ctx, ExamsPathFormat, q, HTTPStage, "", &resp); err != nil {
			return nil, err
		}
		r.stats.Pages = pager.Pages()
		if !resp.hasContainer {
			// 上游把 items 改了名 —— 必须报错。
			// 静默当成「这段时间一台检查都没有」会直接产出错误的闲置结论。
			return nil, &httpclient.Error{
				Code:      httpclient.CodePayloadInvalid,
				Stage:     HTTPStage,
				Retryable: false,
				Message:   "响应缺少 items 字段（上游可能改了字段名）",
			}
		}
		for i, item := range resp.Items {
			exam, err := item.toExam(i + 1)
			if err != nil {
				return nil, err
			}
			exams = append(exams, exam)
		}
		if resp.NextCursor == "" {
			break
		}
		next, err := pager.Next(resp.NextCursor)
		if err != nil {
			return nil, err
		}
		cursor = next
	}
	out, st := rawRows(exams, w)
	r.stats = st
	r.stats.Pages = pager.Pages()
	return out, nil
}

// examsResponse 聚合计数响应。
type examsResponse struct {
	Items      []examItem `json:"items"`
	NextCursor string     `json:"next_cursor"`

	// hasContainer 响应里到底有没有 items 这个容器键。
	//
	// 「有 items 且为空」= 这段时间真没有检查台次；
	// 「没有 items」= 上游改了字段名。这两件事必须分开。
	hasContainer bool
}

// UnmarshalJSON 解析响应体：兼容「对象包 items」与「裸数组」两种形态。
func (r *examsResponse) UnmarshalJSON(b []byte) error {
	trimmed := strings.TrimSpace(string(b))
	if strings.HasPrefix(trimmed, "[") {
		var items []examItem
		if err := json.Unmarshal(b, &items); err != nil {
			return err
		}
		r.Items = items
		r.hasContainer = true
		return nil
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(b, &probe); err != nil {
		return err
	}
	_, hasContainer := probe["items"]
	type alias examsResponse
	var a alias
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	*r = examsResponse(a)
	r.hasContainer = hasContainer
	return nil
}

// examItem 一条检查台次记录。
type examItem struct {
	DeviceCode string          `json:"device_code"`
	CheckTime  string          `json:"check_time"`
	ItemCode   string          `json:"item_code"`
	Quantity   json.RawMessage `json:"quantity"`
	ExamCount  json.RawMessage `json:"exam_count"`
	DeptCode   string          `json:"dept_code"`

	// quantityPresent 响应里有没有 quantity 这个键。
	quantityPresent bool
	// examCountPresent 响应里有没有 exam_count 这个键。
	examCountPresent bool
}

// UnmarshalJSON 记录计数字段的实际形态：缺键、null、数值，三者要分得开。
//
// quantity 与 exam_count 是同一件事的两种叫法（各院 HIS 侧接口不统一），
// 两个键同时出现时**必须取值一致** —— 不一致说明上游自己算出了两个数，
// 这时候挑一个就是猜，宁可报错让人去问 HIS 厂商。
func (i *examItem) UnmarshalJSON(b []byte) error {
	type alias examItem
	var a alias
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	*i = examItem(a)
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(b, &probe); err != nil {
		return err
	}
	_, i.quantityPresent = probe["quantity"]
	_, i.examCountPresent = probe["exam_count"]
	return nil
}

// countValue 解析一个计数字段。
//
// 返回值：数值、是否为 null、错误。缺键由调用方按 present 判断。
func countValue(raw json.RawMessage, present bool, seq int, field string) (float64, bool, error) {
	if !present {
		return 0, false, nil
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return 0, true, nil
	}
	var v float64
	if err := json.Unmarshal(raw, &v); err == nil {
		return v, false, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return 0, false, &httpclient.Error{
			Code:      httpclient.CodePayloadInvalid,
			Stage:     HTTPStage,
			Retryable: false,
			Message:   fmt.Sprintf("响应第 %d 条的 %s 不是数字: %s", seq, field, trimmed),
			Err:       err,
		}
	}
	parsed, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0, false, &httpclient.Error{
			Code:      httpclient.CodePayloadInvalid,
			Stage:     HTTPStage,
			Retryable: false,
			Message:   fmt.Sprintf("响应第 %d 条的 %s 不是数字: %q", seq, field, s),
			Err:       err,
		}
	}
	return parsed, false, nil
}

// toExam 把一条响应记录转成中间结构。
func (i examItem) toExam(seq int) (examRow, error) {
	if !i.quantityPresent && !i.examCountPresent {
		return examRow{}, &httpclient.Error{
			Code:      httpclient.CodePayloadInvalid,
			Stage:     HTTPStage,
			Retryable: false,
			Message:   fmt.Sprintf("响应第 %d 条缺检查台次计数字段（quantity / exam_count）", seq),
		}
	}
	if strings.TrimSpace(i.DeviceCode) == "" {
		return examRow{}, &httpclient.Error{
			Code:      httpclient.CodePayloadInvalid,
			Stage:     HTTPStage,
			Retryable: false,
			Message:   fmt.Sprintf("响应第 %d 条缺 device_code 字段", seq),
		}
	}
	if strings.TrimSpace(i.ItemCode) == "" {
		return examRow{}, &httpclient.Error{
			Code:      httpclient.CodePayloadInvalid,
			Stage:     HTTPStage,
			Retryable: false,
			Message:   fmt.Sprintf("响应第 %d 条缺 item_code 字段", seq),
		}
	}
	// 两个键都在 → 取值必须一致，不一致就是上游自己算出了两个数，不猜。
	qv, qNull, err := countValue(i.Quantity, i.quantityPresent, seq, "quantity")
	if err != nil {
		return examRow{}, err
	}
	ev, eNull, err := countValue(i.ExamCount, i.examCountPresent, seq, "exam_count")
	if err != nil {
		return examRow{}, err
	}
	nullCount := false
	value := 0.0
	switch {
	case i.quantityPresent && i.examCountPresent:
		if qNull != eNull || (!qNull && qv != ev) {
			return examRow{}, &httpclient.Error{
				Code:      httpclient.CodePayloadInvalid,
				Stage:     HTTPStage,
				Retryable: false,
				Message: fmt.Sprintf("响应第 %d 条同时给了 quantity 与 exam_count 且取值不一致（%v / %v），不猜取哪一个",
					seq, qv, ev),
			}
		}
		value, nullCount = qv, qNull
	case i.quantityPresent:
		value, nullCount = qv, qNull
	default:
		value, nullCount = ev, eNull
	}
	quantity := ""
	if !nullCount {
		quantity = formatQuantity(value)
	}
	return examRow{
		DeviceCode:   strings.TrimSpace(i.DeviceCode),
		CheckTime:    strings.TrimSpace(i.CheckTime),
		ItemCode:     strings.TrimSpace(i.ItemCode),
		Quantity:     quantity,
		NullQuantity: nullCount,
		DeptCode:     strings.TrimSpace(i.DeptCode),
	}, nil
}
