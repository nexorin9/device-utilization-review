// Package devicegw 是设备采集接口形态的接入 adapter。
//
// 端点：GET {device_gateway_base_url}/api/v1/devices/{device_code}/usage?from=&to=&step=
// 凭据：Authorization: Bearer $DEVICE_GATEWAY_TOKEN（真值只从环境变量读）
// 响应：{"device_code":"VN-8821","dept_code":"1001",
//
//	"points":[{"metric_name":"usage_count","value":6,"ts":"2025-05-02T09:30:00Z","dept_code":"1001"}],
//	"next_cursor":""}
//
// 归一出统一 RawRow，列名沿用 internal/ingest 的归一列名表 —— 于是这一路
// 与厂商文件投递那一路走的是同一条构造事实行的主线，产出的 FactRow 逐字段可比。
//
// 语义说明（与源产品接入主路径的对应关系）：源产品在一个进程里按路径前缀
// 一次挂全部摄入协议，请求进来后逐条构造样本再批量推入。这里改写为医院侧
// 的「一条 HTTP 取数形态」：逐台设备取、逐点构造原始行、再交公共管线批量推入。
package devicegw

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/ingest/httpclient"
	"device-utilization-review/internal/normalize"
)

const (
	// SourceName 来源标识，写进事实行与审计链。
	SourceName = "device_gateway"
	// Stage 阶段名，进错误信息。
	Stage = "device_gateway"
	// UsagePathFormat 单台设备使用量的端点模板。
	UsagePathFormat = "/api/v1/devices/%s/usage"
	// DefaultStep 默认采样步长。
	DefaultStep = "1d"
)

// Options 设备采集形态的可调参数。
type Options struct {
	// BaseURL 设备采集接口基址。
	BaseURL string
	// TokenProvider 凭据读取器（按环境变量键名取真值）。
	TokenProvider httpclient.TokenProvider
	// TokenEnv 凭据环境变量键名。
	TokenEnv string
	// Timeout 单次请求整体超时。
	Timeout time.Duration
	// ConnectTimeout 连接超时。
	ConnectTimeout time.Duration
	// MaxRetries 可重试错误的最大重投次数。
	MaxRetries int
	// MaxBodyBytes 响应体上限。
	MaxBodyBytes int64
	// PageSize 单页条数上限（作为 limit 查询参数发给上游）。
	PageSize int
	// MaxPages 最多翻多少页；<=0 不限。
	MaxPages int
	// Step 采样步长，默认 1d。
	Step string
	// Sleep 退避等待（测试可注入空实现）。
	Sleep func(time.Duration)
	// HTTPClient 自定义 HTTP 客户端。
	HTTPClient *http.Client
}

// Stats 这一路的接入统计。
type Stats struct {
	// Devices 请求过的设备台数。
	Devices int
	// Pages 翻过的页数。
	Pages int
	// Points 上游返回的采样点总数。
	Points int
	// Rows 产出的原始行数。
	Rows int
	// OutOfWindow 落在请求窗口之外、被本地过滤掉的采样点数。
	OutOfWindow int
}

// Source 设备采集接口取数源，实现 ingest.FactSource。
type Source struct {
	opts   Options
	client *httpclient.Client
	codes  []string
	stats  Stats
}

// NewSource 建设备采集取数源。deviceCodes 是要拉取的设备编号快照
// （厂商侧编号，由资产台账的别名列给出）。
func NewSource(opts Options, deviceCodes []string) *Source {
	if opts.TokenEnv == "" {
		opts.TokenEnv = "DEVICE_GATEWAY_TOKEN"
	}
	if opts.Step == "" {
		opts.Step = DefaultStep
	}
	codes := make([]string, 0, len(deviceCodes))
	for _, c := range deviceCodes {
		c = strings.TrimSpace(c)
		if c != "" {
			codes = append(codes, c)
		}
	}
	return &Source{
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
			Sleep:          opts.Sleep,
			HTTPClient:     opts.HTTPClient,
		}),
		codes: codes,
	}
}

// Name 来源标识，写进事实行与审计链。
func (s *Source) Name() string { return SourceName }

// DeviceCodes 返回本次要拉的设备编号快照。
func (s *Source) DeviceCodes() []string {
	out := make([]string, len(s.codes))
	copy(out, s.codes)
	return out
}

// Stats 返回这一路的接入统计。
func (s *Source) Stats() Stats { return s.stats }

// Fetch 按时间窗取所有设备的原始行。
//
// 单台设备取失败不算整批失败：错误带阶段与设备键返回，由调用方决定是重投
// 还是跳过 —— 但绝不把一台设备的失败写成「这台设备这段时间没用过」。
func (s *Source) Fetch(ctx context.Context, w ingest.Window) ([]ingest.RawRow, error) {
	var out []ingest.RawRow
	for _, code := range s.codes {
		rows, err := s.FetchDevice(ctx, code, w)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	return out, nil
}

// FetchDevice 取单台设备在窗口内的使用量原始行。
func (s *Source) FetchDevice(ctx context.Context, deviceCode string, w ingest.Window) ([]ingest.RawRow, error) {
	code := strings.TrimSpace(deviceCode)
	if code == "" {
		return nil, &httpclient.Error{
			Code:      httpclient.CodePayloadInvalid,
			Stage:     Stage,
			Retryable: false,
			Message:   "设备编号为空，不发起请求",
		}
	}
	s.stats.Devices++

	pager := httpclient.NewPager(s.opts.MaxPages, Stage)
	cursor := ""
	var out []ingest.RawRow
	seq := 0
	deviceOutOfWindow := 0
	for {
		q := url.Values{}
		if !w.From.IsZero() {
			q.Set("from", w.From.UTC().Format(time.RFC3339))
		}
		if !w.To.IsZero() {
			q.Set("to", w.To.UTC().Format(time.RFC3339))
		}
		q.Set("step", s.opts.Step)
		if s.client.Options().PageSize > 0 {
			q.Set("limit", strconv.Itoa(s.client.Options().PageSize))
		}
		if cursor != "" {
			q.Set("cursor", cursor)
		}

		var resp usageResponse
		path := fmt.Sprintf(UsagePathFormat, url.PathEscape(code))
		if err := s.client.GetJSON(ctx, path, q, Stage, code, &resp); err != nil {
			return nil, err
		}
		s.stats.Pages++
		if !resp.hasContainer {
			// 上游把 points 改了名 —— 这里必须报错。
			// 若静默当成「这台设备这段时间没用过」，它会被判成闲置，
			// 而真相是数据根本没进来。
			return nil, &httpclient.Error{
				Code:      httpclient.CodePayloadInvalid,
				Stage:     Stage,
				DeviceKey: code,
				Retryable: false,
				Message:   "响应缺少 points 字段（上游可能改了字段名）",
			}
		}

		rows, outOfWindow, err := s.rowsFromPoints(code, resp.Points, w, &seq)
		if err != nil {
			return nil, err
		}
		s.stats.OutOfWindow += outOfWindow
		deviceOutOfWindow += outOfWindow
		out = append(out, rows...)

		if resp.NextCursor == "" {
			break
		}
		next, err := pager.Next(resp.NextCursor)
		if err != nil {
			return nil, err
		}
		cursor = next
	}
	// 统计按「这一路」累计：一次取多台设备时，每台各自的行数与采样点
	// 要累加，不能互相覆盖 —— 否则多台设备取完，统计只剩最后一台。
	s.stats.Rows += len(out)
	s.stats.Points += len(out) + deviceOutOfWindow
	return out, nil
}

// rowsFromPoints 把采样点转成归一原始行。
//
// 关键字段缺失或改名一律 PAYLOAD_INVALID —— 不能让「上游把字段改了」
// 变成一整批字段全空但看起来成功的事实行。
func (s *Source) rowsFromPoints(code string, points []usagePoint, w ingest.Window, seq *int) ([]ingest.RawRow, int, error) {
	out := make([]ingest.RawRow, 0, len(points))
	outOfWindow := 0
	for i, p := range points {
		metric := strings.TrimSpace(p.MetricName)
		if metric == "" {
			return nil, 0, &httpclient.Error{
				Code:      httpclient.CodePayloadInvalid,
				Stage:     Stage,
				DeviceKey: code,
				Retryable: false,
				Message:   fmt.Sprintf("第 %d 个采样点缺 metric_name 字段", i+1),
			}
		}
		if p.Value == nil {
			return nil, 0, &httpclient.Error{
				Code:      httpclient.CodePayloadInvalid,
				Stage:     Stage,
				DeviceKey: code,
				Retryable: false,
				Message:   fmt.Sprintf("第 %d 个采样点缺 value 字段", i+1),
			}
		}
		tsText, err := timestampText(p.TS)
		if err != nil {
			return nil, 0, &httpclient.Error{
				Code:      httpclient.CodePayloadInvalid,
				Stage:     Stage,
				DeviceKey: code,
				Retryable: false,
				Message:   fmt.Sprintf("第 %d 个采样点的 ts 字段无法解析: %v", i+1, err),
				Err:       err,
			}
		}
		ts, err := normalize.ParseTimestamp(tsText)
		if err != nil {
			return nil, 0, &httpclient.Error{
				Code:      httpclient.CodePayloadInvalid,
				Stage:     Stage,
				DeviceKey: code,
				Retryable: false,
				Message:   fmt.Sprintf("第 %d 个采样点的时间 %q 无法解析", i+1, tsText),
				Err:       err,
			}
		}
		if !w.Contains(ts) {
			outOfWindow++
			continue
		}
		*seq++
		out = append(out, ingest.RawRow{
			Source:  SourceName + "/" + code,
			Line:    *seq,
			RawLine: p.raw,
			Fields: map[string]string{
				ingest.ColAssetNo:   code,
				ingest.ColCheckTime: tsText,
				ingest.ColItemCode:  metric,
				ingest.ColQuantity:  formatFloat(*p.Value),
				ingest.ColDeptCode:  strings.TrimSpace(p.DeptCode),
			},
		})
	}
	return out, outOfWindow, nil
}

// Collect 走完整主路径：取数 → 逐行构造事实行 → 批量推入 sink。
func (s *Source) Collect(ctx context.Context, sink ingest.FactSink, w ingest.Window) (*ingest.Collection, error) {
	return ingest.Collect(ctx, s, sink, w, ingest.CollectOptions{BatchSize: 500})
}

// usageResponse 设备使用量响应。
type usageResponse struct {
	DeviceCode string       `json:"device_code"`
	DeptCode   string       `json:"dept_code"`
	Points     []usagePoint `json:"points"`
	NextCursor string       `json:"next_cursor"`

	// hasContainer 响应里到底有没有 points 这个容器键。
	//
	// 「有 points 且为空」= 这台设备这段时间真没用量；
	// 「没有 points」= 上游改了字段名。这两件事必须分开，
	// 否则一次改名就会让一批设备被误判成闲置。
	hasContainer bool
}

// usagePoint 一个采样点。
//
// Value 用指针：0 是合法值，缺字段才是错 —— 用值类型分不出来。
type usagePoint struct {
	MetricName string          `json:"metric_name"`
	Value      *float64        `json:"value"`
	TS         json.RawMessage `json:"ts"`
	DeptCode   string          `json:"dept_code"`
	raw        string
}

// UnmarshalJSON 解析一个采样点，同时保留原始 JSON 文本作证据锚点。
func (p *usagePoint) UnmarshalJSON(b []byte) error {
	type alias usagePoint
	var a alias
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	*p = usagePoint(a)
	p.raw = string(b)
	return nil
}

// UnmarshalJSON 解析响应体：兼容「对象包 points」与「裸数组」两种形态。
//
// 对象形态下顺带记下容器键在不在 —— 上游把 points 挪到别的键下（字段改名）
// 时，这里只记事实、不报错，真正的判据交给调用方：取不到点与取到点但字段
// 不对，是两回事。
func (r *usageResponse) UnmarshalJSON(b []byte) error {
	trimmed := strings.TrimSpace(string(b))
	if strings.HasPrefix(trimmed, "[") {
		var points []usagePoint
		if err := json.Unmarshal(b, &points); err != nil {
			return err
		}
		r.Points = points
		r.hasContainer = true
		return nil
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(b, &probe); err != nil {
		return err
	}
	_, hasContainer := probe["points"]
	type alias usageResponse
	var a alias
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	*r = usageResponse(a)
	r.hasContainer = hasContainer
	return nil
}

// timestampText 把 ts 字段（字符串或 Unix 数字）统一成可解析的文本。
func timestampText(raw json.RawMessage) (string, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return "", fmt.Errorf("ts 字段为空")
	}
	if s[0] == '"' {
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			return "", err
		}
		if strings.TrimSpace(v) == "" {
			return "", fmt.Errorf("ts 字段为空串")
		}
		return strings.TrimSpace(v), nil
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err != nil {
		return "", err
	}
	return n.String(), nil
}

// formatFloat 把量值格式化成可回读的十进制文本。
func formatFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}
