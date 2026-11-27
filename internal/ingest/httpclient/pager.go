package httpclient

import "fmt"

// Pager 游标分页的状态机：守住「拉完为止」与「不静默截断」两件事。
//
// 上游翻页有两种常见毛病：游标原地打转（死循环）与翻到某一页悄悄断掉
// （静默截断）。前者会把服务卡死，后者会让设备科以为「全院设备都取完了」，
// 而实际只取了一半 —— 后者更危险，因为它给出的是一个看起来正常的结论。
//
// 所以：游标重复出现 → 判定为死循环并中止（CodePaginationLoop）；
// 页数超过上限 → 同样中止并说明上限，不假装拉完了。
type Pager struct {
	seen     map[string]bool
	pages    int
	maxPages int
	stage    string
}

// NewPager 建分页状态机。maxPages <= 0 表示不限页数。
func NewPager(maxPages int, stage string) *Pager {
	return &Pager{seen: map[string]bool{}, maxPages: maxPages, stage: stage}
}

// Next 登记一个游标并返回它，供下一次请求使用。
//
// 返回错误表示翻页中止：游标重复出现（死循环）或页数超限。
func (p *Pager) Next(cursor string) (string, error) {
	if cursor == "" {
		return "", nil
	}
	if p.seen[cursor] {
		return "", &Error{
			Code:      CodePaginationLoop,
			Stage:     p.stage,
			Retryable: false,
			Message:   fmt.Sprintf("分页游标重复出现，判定为死循环并中止: %s", cursor),
		}
	}
	p.seen[cursor] = true
	p.pages++
	if p.maxPages > 0 && p.pages > p.maxPages {
		return "", &Error{
			Code:      CodePaginationLoop,
			Stage:     p.stage,
			Retryable: false,
			Message:   fmt.Sprintf("分页页数超过上限 %d，判定为翻页异常并中止（不静默截断）", p.maxPages),
		}
	}
	return cursor, nil
}

// Pages 返回已翻过的页数。
func (p *Pager) Pages() int { return p.pages }
