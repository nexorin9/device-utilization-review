// Package assetapi 是资产台账接口形态的接入 adapter —— 本项目的权威实体源。
//
// 端点：GET {asset_base_url}/api/v1/assets?dept=&category=
// 凭据：Authorization: Bearer $ASSET_TOKEN（真值只从环境变量读）
// 响应：{"items":[{"asset_no":"ZC-2023-0417","name":"数字化X线摄影机","model":"DR-500",
//
//	"reg_cert_no":"国械注准20232060123","udi_di":"(69)10814000001234",
//	"dept_code":"1001","status":"在用","purchase_date":"2023-03-15",
//	"install_date":"2023-04-01","device_alias":"VN-8821;MD-0031"}],
//	"next_cursor":""}
//
// 台账行不是使用流水，所以它不进事实管线 —— 它进的是实体键绑定：
// asset_no 是本项目的权威实体键，别名列给出厂商侧编号（与设备采集那一路对齐）。
package assetapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"device-utilization-review/internal/ingest"
	"device-utilization-review/internal/ingest/httpclient"
)

const (
	// SourceName 来源标识，写进台账来源与审计链。
	SourceName = "asset_ledger"
	// Stage 阶段名，进错误信息。
	Stage = "asset_ledger"
	// AssetsPath 台账列表端点。
	AssetsPath = "/api/v1/assets"
)

// Options 资产台账形态的可调参数。
type Options struct {
	// BaseURL 资产台账接口基址。
	BaseURL string
	// TokenProvider 凭据读取器（按环境变量键名取真值）。
	TokenProvider httpclient.TokenProvider
	// TokenEnv 凭据环境变量键名。
	TokenEnv string
	// Dept 只取某科室（为空表示不限）。
	Dept string
	// Category 只取某类别（为空表示不限）。
	Category string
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
	// Sleep 退避等待（测试可注入空实现）。
	Sleep func(time.Duration)
	// HTTPClient 自定义 HTTP 客户端。
	HTTPClient *http.Client
}

// Stats 这一路的接入统计。
type Stats struct {
	// Pages 翻过的页数。
	Pages int
	// Items 上游返回的台账条数。
	Items int
	// Rows 产出的原始行数。
	Rows int
	// MissingAssetNo 缺 asset_no 的条数（已计数，不进台账）。
	MissingAssetNo int
	// MissingRaw 缺 asset_no 的条目原始 JSON —— 便于回查是哪一条坏掉了。
	MissingRaw []string
}

// Source 资产台账取数源。
//
// 它不是 ingest.FactSource：台账行不是使用事实，混进事实管线会被当成
// 「缺指标码」的脏行，统计口径会失真。
type Source struct {
	opts   Options
	client *httpclient.Client
	stats  Stats
}

// NewSource 建资产台账取数源。
func NewSource(opts Options) *Source {
	if opts.TokenEnv == "" {
		opts.TokenEnv = "ASSET_TOKEN"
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
	}
}

// Name 来源标识。
func (s *Source) Name() string { return SourceName }

// Stats 返回这一路的接入统计。
func (s *Source) Stats() Stats { return s.stats }

// Fetch 取台账原始行。
//
// 台账行没有时间戳，窗口参数对它不适用 —— 取全量，由上层按需筛选。
func (s *Source) Fetch(ctx context.Context, _ ingest.Window) ([]ingest.RawRow, error) {
	pager := httpclient.NewPager(s.opts.MaxPages, Stage)
	cursor := ""
	var out []ingest.RawRow
	seq := 0
	for {
		q := url.Values{}
		if s.opts.Dept != "" {
			q.Set("dept", s.opts.Dept)
		}
		if s.opts.Category != "" {
			q.Set("category", s.opts.Category)
		}
		if s.client.Options().PageSize > 0 {
			q.Set("limit", strconv.Itoa(s.client.Options().PageSize))
		}
		if cursor != "" {
			q.Set("cursor", cursor)
		}

		var resp assetsResponse
		if err := s.client.GetJSON(ctx, AssetsPath, q, Stage, "", &resp); err != nil {
			return nil, err
		}
		s.stats.Pages++
		if !resp.hasContainer {
			// 上游把 items 改了名 —— 这里必须报错。
			// 若静默当成「台账是空的」，全院设备会一起变成未绑定，
			// 闲置结论的覆盖面悄悄塌了，而且没人知道发生过。
			return nil, &httpclient.Error{
				Code:      httpclient.CodePayloadInvalid,
				Stage:     Stage,
				Retryable: false,
				Message:   "响应缺少 items 字段（上游可能改了字段名）",
			}
		}

		rows, err := s.rowsFromItems(resp.Items, &seq)
		if err != nil {
			return nil, err
		}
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
	s.stats.Items = len(out) + s.stats.MissingAssetNo
	s.stats.Rows = len(out)
	return out, nil
}

// rowsFromItems 把台账条目转成归一原始行。
//
// asset_no 是权威实体键，缺了就没法绑定 —— 单独计数，不静默塞进台账。
func (s *Source) rowsFromItems(items []assetItem, seq *int) ([]ingest.RawRow, error) {
	out := make([]ingest.RawRow, 0, len(items))
	for _, it := range items {
		assetNo := strings.TrimSpace(it.AssetNo)
		if assetNo == "" {
			// 缺权威实体键的行没法绑定，单独计数丢弃 —— 不静默塞进台账。
			s.stats.MissingAssetNo++
			s.stats.MissingRaw = append(s.stats.MissingRaw, it.raw)
			continue
		}
		*seq++
		out = append(out, ingest.RawRow{
			Source:  SourceName,
			Line:    *seq,
			RawLine: it.raw,
			Fields: map[string]string{
				ingest.ColAssetNo:      assetNo,
				ingest.ColName:         strings.TrimSpace(it.Name),
				ingest.ColModel:        strings.TrimSpace(it.Model),
				ingest.ColRegCertNo:    strings.TrimSpace(it.RegCertNo),
				ingest.ColUDIDI:        strings.TrimSpace(it.UDIDI),
				ingest.ColDeptCode:     strings.TrimSpace(it.DeptCode),
				ingest.ColStatus:       strings.TrimSpace(it.Status),
				ingest.ColPurchaseDate: strings.TrimSpace(it.PurchaseDate),
				ingest.ColInstallDate:  strings.TrimSpace(it.InstallDate),
				ingest.ColDeviceAlias:  strings.TrimSpace(it.DeviceAlias),
			},
		})
	}
	return out, nil
}

// assetsResponse 台账列表响应。
type assetsResponse struct {
	Items      []assetItem `json:"items"`
	NextCursor string      `json:"next_cursor"`

	// hasContainer 响应里到底有没有 items 这个容器键。
	//
	// 「有 items 且为空」= 筛选条件下确实没有设备；
	// 「没有 items」= 上游改了字段名。台账是权威实体源，
	// 这两件事混为一谈会让全院设备一起失去绑定。
	hasContainer bool
}

// assetItem 台账里的一条设备记录。
type assetItem struct {
	AssetNo      string `json:"asset_no"`
	Name         string `json:"name"`
	Model        string `json:"model"`
	RegCertNo    string `json:"reg_cert_no"`
	UDIDI        string `json:"udi_di"`
	DeptCode     string `json:"dept_code"`
	Status       string `json:"status"`
	PurchaseDate string `json:"purchase_date"`
	InstallDate  string `json:"install_date"`
	DeviceAlias  string `json:"device_alias"`
	raw          string
}

// UnmarshalJSON 解析一条台账记录，同时保留原始 JSON 文本作证据锚点。
func (a *assetItem) UnmarshalJSON(b []byte) error {
	type alias assetItem
	var v alias
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*a = assetItem(v)
	a.raw = string(b)
	return nil
}

// UnmarshalJSON 解析响应体：兼容「对象包 items」与「裸数组」两种形态。
//
// 对象形态下顺带记下容器键在不在 —— 上游把 items 挪到别的键下（字段改名）
// 时，这里只记事实、不报错，真正的判据交给调用方。
func (r *assetsResponse) UnmarshalJSON(b []byte) error {
	trimmed := strings.TrimSpace(string(b))
	if strings.HasPrefix(trimmed, "[") {
		var items []assetItem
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
	type alias assetsResponse
	var v alias
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*r = assetsResponse(v)
	r.hasContainer = hasContainer
	return nil
}
