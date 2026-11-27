package audit

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"device-utilization-review/internal/errcode"
)

// stage 审计链在错误码里的阶段名。
const stage = "audit_chain"

// HeadSuffix 头指针文件后缀。
//
// 头指针是链外的一份锚点：它记着链尾的序号与哈希。链被截短时，
// 链尾的序号就比头指针小 —— 一对就知道中间少了几条。
const HeadSuffix = ".head.json"

// Head 链尾锚点（落在链外的那个文件里）。
type Head struct {
	// Seq 链尾序号。
	Seq int `json:"seq"`
	// Hash 链尾哈希。
	Hash string `json:"hash"`
	// At 链尾条目的事件时点。
	At time.Time `json:"at"`
	// Path 链文件路径（便于人对着文件看）。
	Path string `json:"path"`
}

// Issue 校验发现的一处问题。
type Issue struct {
	// Kind 问题类型（seq_gap / hash_mismatch / truncated / head_missing …）。
	Kind string `json:"kind"`
	// Seq 出问题的条目序号（0 表示整链级别的问题）。
	Seq int `json:"seq"`
	// Detail 人话说明：哪儿不对、意味着什么。
	Detail string `json:"detail"`
}

// VerifyResult 校验结果。
type VerifyResult struct {
	// OK 链是否完好（没有任何问题）。
	OK bool `json:"ok"`
	// Entries 链上条目数。
	Entries int `json:"entries"`
	// HeadPath 头指针路径。
	HeadPath string `json:"head_path"`
	// HeadSeq 头指针记的链尾序号（没有头指针时为 0）。
	HeadSeq int `json:"head_seq"`
	// HeadHash 头指针记的链尾哈希。
	HeadHash string `json:"head_hash"`
	// Issues 发现的问题（空 = 完好）。
	Issues []Issue `json:"issues"`
}

// Chain 追加式审计链。
//
// 落盘成一个 JSONL 文件，一行一条，只追加不重写；链外另有一个头指针文件。
type Chain struct {
	mu       sync.Mutex
	path     string
	headPath string
	entries  []*Entry
	last     string
	now      func() time.Time
}

// NewChain 建一条审计链。
//
// path 为空表示只在内存里跑（测试与一次性体检用）；给了路径就落盘，
// 进程重启后旧条目仍在。
func NewChain(path string) *Chain {
	return &Chain{
		path:     path,
		headPath: path + HeadSuffix,
		now:      func() time.Time { return time.Now().UTC() },
	}
}

// Path 返回链文件路径（空 = 只在内存里）。
func (c *Chain) Path() string { return c.path }

// HeadPath 返回头指针路径。
func (c *Chain) HeadPath() string { return c.headPath }

// SetClock 注入固定时钟（测试用）。
func (c *Chain) SetClock(fn func() time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if fn != nil {
		c.now = fn
	}
}

// Append 追加一条留痕，返回落盘后的条目（含算好的哈希）。
//
// 追加失败（写不进去、目录建不出来）时**不**把条目留在内存里 ——
// 留痕写不下的变更等于没留痕，那比不记还糟：后面的人以为有记录。
//
// 同一件事（同一事件 + 同一设备 + 同一规则 + 同一窗口）重复追加时，
// 返回既有条目、链不动 —— 反复跑 report 不该把链堆成一片。
func (c *Chain) Append(e Entry) (Entry, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if strings.TrimSpace(e.Event) == "" {
		return Entry{}, errcode.New(errcode.CodeAuditEntryInvalid, stage, e.DeviceCode,
			"审计条目缺事件名")
	}
	if strings.TrimSpace(e.DeviceCode) == "" && strings.TrimSpace(e.AssetNo) == "" {
		return Entry{}, errcode.New(errcode.CodeAuditEntryInvalid, stage, "",
			"审计条目缺设备标识：厂商编号与资产编号至少要给一个")
	}
	if e.At.IsZero() {
		e.At = c.now().UTC()
	}
	e.At = e.At.UTC()

	// 去重：同一件事只留一条。
	e.DedupKey = DedupKeyOf(e.Event, e.DeviceCode, e.AssetNo, e.RuleID, e.WindowStart, e.WindowEnd)
	if existing, ok := c.findByDedup(e.DedupKey); ok {
		return existing, nil
	}

	e.Seq = len(c.entries) + 1
	e.PrevHash = c.last
	e.Hash = e.computeHash()

	if c.path != "" {
		if err := c.appendToDisk(e); err != nil {
			return Entry{}, err
		}
		if err := c.writeHead(e); err != nil {
			// 链上已经有这条，头指针没跟上 —— 这条留痕本身在链里，
			// 但「链尾到哪儿了」的锚点缺了一格。下次校验会报出来。
			return Entry{}, err
		}
	}
	c.entries = append(c.entries, &e)
	c.last = e.Hash
	return e, nil
}

// findByDedup 按去重键找既有条目（调用方持锁）。
func (c *Chain) findByDedup(key string) (Entry, bool) {
	for _, e := range c.entries {
		if e.DedupKey == key {
			return *e, true
		}
	}
	return Entry{}, false
}

// appendToDisk 把一条留痕写进链文件（调用方持锁）。
func (c *Chain) appendToDisk(e Entry) error {
	if err := ensureDir(c.path); err != nil {
		return err
	}
	data, err := json.Marshal(e)
	if err != nil {
		return errcode.New(errcode.CodeAuditWriteFailed, stage, e.DeviceCode,
			"审计留痕序列化失败: "+err.Error())
	}
	f, err := os.OpenFile(c.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return errcode.New(errcode.CodeAuditWriteFailed, stage, e.DeviceCode,
			fmt.Sprintf("审计链文件 %s 写不进去: %v", c.path, err))
	}
	defer f.Close()
	if _, err := f.Write(append(data, '\n')); err != nil {
		return errcode.New(errcode.CodeAuditWriteFailed, stage, e.DeviceCode,
			fmt.Sprintf("审计链文件 %s 写不进去: %v", c.path, err))
	}
	return nil
}

// writeHead 更新链外锚点（原子替换，调用方持锁）。
//
// 写法是「先写临时文件再改名」：改名在同一个文件系统里是原子的，
// 不会出现「头指针写了一半」这种更难查的状态。
func (c *Chain) writeHead(e Entry) error {
	if err := ensureDir(c.headPath); err != nil {
		return err
	}
	head := Head{Seq: e.Seq, Hash: e.Hash, At: e.At, Path: c.path}
	data, err := json.Marshal(head)
	if err != nil {
		return errcode.New(errcode.CodeAuditWriteFailed, stage, e.DeviceCode,
			"头指针序列化失败: "+err.Error())
	}
	tmp := c.headPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return errcode.New(errcode.CodeAuditWriteFailed, stage, e.DeviceCode,
			fmt.Sprintf("头指针 %s 写不进去: %v", c.headPath, err))
	}
	if err := os.Rename(tmp, c.headPath); err != nil {
		_ = os.Remove(tmp)
		return errcode.New(errcode.CodeAuditWriteFailed, stage, e.DeviceCode,
			fmt.Sprintf("头指针 %s 替换不上去: %v", c.headPath, err))
	}
	return nil
}

// ensureDir 建目录（调用方持锁）。
func ensureDir(path string) error {
	dir := filepath.Dir(path)
	if dir == "" || dir == "." {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return errcode.New(errcode.CodeAuditWriteFailed, stage, "",
			fmt.Sprintf("审计链目录 %s 建不出来: %v", dir, err))
	}
	return nil
}

// Entries 返回全部留痕（副本，按链上顺序）。
func (c *Chain) Entries() []Entry {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Entry, 0, len(c.entries))
	for _, e := range c.entries {
		out = append(out, *e)
	}
	return out
}

// Len 返回链上条目数。
func (c *Chain) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// Load 读回审计链（进程重启后旧留痕仍在）。
//
// 文件不存在不算错误：还没留过痕的链就是空的。文件里有坏行时**不静默跳过**
// —— 跳过等于把被改过的那条藏起来，直接报错让人来看。
func (c *Chain) Load() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.path == "" {
		return nil
	}
	f, err := os.Open(c.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return errcode.New(errcode.CodeAuditWriteFailed, stage, "",
			fmt.Sprintf("审计链文件 %s 读不出来: %v", c.path, err))
	}
	defer f.Close()

	var loaded []*Entry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	line := 0
	for sc.Scan() {
		line++
		text := strings.TrimSpace(sc.Text())
		if text == "" {
			continue
		}
		var e Entry
		if err := json.Unmarshal([]byte(text), &e); err != nil {
			return errcode.New(errcode.CodeAuditChainBroken, stage, "",
				fmt.Sprintf("审计链文件 %s 第 %d 行不是合法 JSON（链被截断或被改过）：%v",
					c.path, line, err))
		}
		cp := e
		loaded = append(loaded, &cp)
	}
	if err := sc.Err(); err != nil {
		return errcode.New(errcode.CodeAuditWriteFailed, stage, "",
			fmt.Sprintf("审计链文件 %s 读不出来: %v", c.path, err))
	}

	c.entries = loaded
	c.last = ""
	if len(loaded) > 0 {
		c.last = loaded[len(loaded)-1].Hash
	}
	return nil
}

// ReadHead 读头指针（文件不存在时返回 nil, nil）。
func (c *Chain) ReadHead() (*Head, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.readHeadLocked()
}

// readHeadLocked 读头指针（调用方持锁）。
func (c *Chain) readHeadLocked() (*Head, error) {
	if c.headPath == "" {
		return nil, nil
	}
	data, err := os.ReadFile(c.headPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, errcode.New(errcode.CodeAuditWriteFailed, stage, "",
			fmt.Sprintf("头指针 %s 读不出来: %v", c.headPath, err))
	}
	var h Head
	if err := json.Unmarshal(data, &h); err != nil {
		return nil, errcode.New(errcode.CodeAuditChainBroken, stage, "",
			fmt.Sprintf("头指针 %s 不是合法 JSON: %v", c.headPath, err))
	}
	return &h, nil
}

// Verify 校验整条链。
//
// 四件事一起查：
//
//  1. 序号连续（跳号 → seq_gap）
//  2. 哈希自洽（被改过 → hash_mismatch）
//  3. 上一条哈希接得上（中间被换过 → prev_hash_mismatch）
//  4. 链外头指针与链尾对得上（链被截短 → truncated；头指针没跟上 → head_behind）
//
// 查出来的问题**不静默接受**：全部进 Issues，由调用方报给人看。
func (c *Chain) Verify() VerifyResult {
	c.mu.Lock()
	defer c.mu.Unlock()

	res := VerifyResult{Entries: len(c.entries), HeadPath: c.headPath, Issues: []Issue{}}

	prev := ""
	for i, e := range c.entries {
		if e.Seq != i+1 {
			res.Issues = append(res.Issues, Issue{
				Kind:   "seq_gap",
				Seq:    e.Seq,
				Detail: fmt.Sprintf("第 %d 位的条目序号是 %d，链内序号必须连续 —— 中间有条目被删了或被换过", i+1, e.Seq),
			})
		}
		if e.PrevHash != prev {
			res.Issues = append(res.Issues, Issue{
				Kind:   "prev_hash_mismatch",
				Seq:    e.Seq,
				Detail: fmt.Sprintf("第 %d 条接不上上一条：期望前一条哈希 %s，实际写着 %s", e.Seq, prev, e.PrevHash),
			})
		}
		if want := e.computeHash(); want != e.Hash {
			res.Issues = append(res.Issues, Issue{
				Kind:   "hash_mismatch",
				Seq:    e.Seq,
				Detail: fmt.Sprintf("第 %d 条的哈希对不上：重算是 %s，文件里写着 %s —— 这一条被改过", e.Seq, want, e.Hash),
			})
		}
		prev = e.Hash
	}

	head, err := c.readHeadLocked()
	switch {
	case err != nil:
		res.Issues = append(res.Issues, Issue{
			Kind:   "head_unreadable",
			Detail: "头指针读不出来: " + err.Error(),
		})
	case head == nil:
		if len(c.entries) > 0 {
			res.Issues = append(res.Issues, Issue{
				Kind:   "head_missing",
				Detail: "链上有条目但头指针不在了 —— 没有链外的锚点就证明不了链没被截短",
			})
		}
	default:
		res.HeadSeq = head.Seq
		res.HeadHash = head.Hash
		switch {
		case head.Seq > len(c.entries):
			res.Issues = append(res.Issues, Issue{
				Kind: "truncated",
				Seq:  head.Seq,
				Detail: fmt.Sprintf("头指针记着链尾是第 %d 条，链上只剩 %d 条 —— 中间被截掉了 %d 条",
					head.Seq, len(c.entries), head.Seq-len(c.entries)),
			})
		case head.Seq < len(c.entries):
			res.Issues = append(res.Issues, Issue{
				Kind:   "head_behind",
				Seq:    head.Seq,
				Detail: fmt.Sprintf("链上有 %d 条，头指针只记到第 %d 条 —— 追加时头指针没写成功", len(c.entries), head.Seq),
			})
		case head.Hash != prev:
			res.Issues = append(res.Issues, Issue{
				Kind:   "head_hash_mismatch",
				Seq:    head.Seq,
				Detail: fmt.Sprintf("头指针记的链尾哈希 %s 与链上第 %d 条的哈希 %s 对不上", head.Hash, head.Seq, prev),
			})
		}
	}

	res.OK = len(res.Issues) == 0
	return res
}

// Summary 一行摘要（命令行输出用）。
func (e Entry) Summary() string { return e.summary() }
