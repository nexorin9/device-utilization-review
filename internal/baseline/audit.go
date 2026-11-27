package baseline

// 基线口径变更审计链（追加式 + 哈希链）。
//
// 为什么这里要有一份审计链：基线口径是**设备科的口径**，口径一改，所有
// 「闲置」结论的解释都跟着改。三个月后有人问「上个月那台设备为什么判闲置」，
// 答案必须能查得到当时用的是哪种基线、哪一版、谁在什么时候定的。
//
// 这一层只记**口径变更**（选定 / 换算法 / 改参数）。判定结论本身的完整
// 审计链（每条命中的证据行、确认人、工单号）在 internal/rules 与写回层，
// 字段名与这里对齐（baseline_algorithm / confirmed_by / at），
// 后续合并成一条链时不用改名。
//
// 三条纪律：
//
//  1. **只增不改**：已落盘的条目不许改写。改口径就是追加一条新的。
//  2. **哈希链**：每条把上一条的哈希写进自己的哈希里，改一条历史记录，
//     后面所有条目的哈希都对不上 —— 篡改可被发现。
//  3. **可校验**：Verify() 能把整条链重算一遍，指出第一条对不上的条目。

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// AuditEvent 审计事件名。
const (
	// AuditEventBaselineSelection 基线口径选定（或改选）。
	AuditEventBaselineSelection = "baseline_selection"
)

// AuditEntry 审计链上的一条口径变更留痕。
//
// 字段名与判定审计链同名位对齐：baseline_algorithm 是口径、confirmed_by
// 是选定人、at 是时点 —— 两条链合并时按名字对，不用人工翻译。
type AuditEntry struct {
	// Seq 序号（从 1 起，链内连续）。
	Seq int `json:"seq"`
	// At 事件时点。
	At time.Time `json:"at"`
	// By 谁做的（设备科口径由人书面选定，署谁的名）。
	By string `json:"by"`
	// Event 事件名。
	Event string `json:"event"`
	// FromAlgorithm 变更前的基线算法（首次选定为空）。
	FromAlgorithm string `json:"from_algorithm,omitempty"`
	// ToAlgorithm 变更后的基线算法。
	ToAlgorithm string `json:"to_algorithm"`
	// FromVersion 变更前的口径版本（首次选定为空）。
	FromVersion string `json:"from_version,omitempty"`
	// ToVersion 变更后的口径版本。
	ToVersion string `json:"to_version"`
	// RuleSetVersion 引用这一版口径的规则集版本（可为空）。
	RuleSetVersion string `json:"rule_set_version,omitempty"`
	// Summary 一句话说明（人写的）。
	Summary string `json:"summary,omitempty"`
	// Fields 改了哪些参数。
	Fields []string `json:"fields,omitempty"`
	// PrevHash 上一条的哈希（链首为空）。
	PrevHash string `json:"prev_hash,omitempty"`
	// Hash 本条的哈希。
	Hash string `json:"hash"`
}

// canonical 渲染参与哈希计算的规范串。
//
// 字段顺序固定、分隔符固定 —— 哈希算的是**同一条记录的唯一写法**，
// 换台机器、换个 Go 版本都要算出同一个值，否则「校验通过」就成了空话。
func (e AuditEntry) canonical() string {
	fields := append([]string(nil), e.Fields...)
	return strings.Join([]string{
		fmt.Sprintf("%d", e.Seq),
		e.At.UTC().Format(time.RFC3339Nano),
		e.By,
		e.Event,
		e.FromAlgorithm,
		e.ToAlgorithm,
		e.FromVersion,
		e.ToVersion,
		e.RuleSetVersion,
		e.Summary,
		strings.Join(fields, ","),
		e.PrevHash,
	}, "|")
}

// computeHash 算本条的哈希。
func (e AuditEntry) computeHash() string {
	sum := sha256.Sum256([]byte(e.canonical()))
	return hex.EncodeToString(sum[:])
}

// AuditTrail 追加式审计链。
//
// 落盘成一个 JSONL 文件，一行一条，只追加不重写。
type AuditTrail struct {
	mu      sync.Mutex
	path    string
	entries []*AuditEntry
	last    string // 链尾哈希
}

// NewAuditTrail 建一条审计链。
//
// path 为空表示只在内存里跑（测试与一次性体检用）；给了路径就落盘，
// 进程重启后旧条目仍在。
func NewAuditTrail(path string) *AuditTrail {
	return &AuditTrail{path: path}
}

// Path 返回落盘路径（空 = 只在内存里）。
func (t *AuditTrail) Path() string { return t.path }

// Append 追加一条留痕，返回落盘后的条目（含算好的哈希）。
//
// 追加失败（写不进去、目录建不出来）时**不**把条目留在内存里 ——
// 留痕写不下的变更等于没留痕，那比不记还糟：后面的人以为有记录。
func (t *AuditTrail) Append(entry AuditEntry) (AuditEntry, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if entry.At.IsZero() {
		return AuditEntry{}, fmt.Errorf("审计留痕缺时间点")
	}
	if strings.TrimSpace(entry.By) == "" {
		return AuditEntry{}, fmt.Errorf("审计留痕缺选定人：口径由人书面选定，得署谁的名")
	}
	if strings.TrimSpace(entry.Event) == "" {
		return AuditEntry{}, fmt.Errorf("审计留痕缺事件名")
	}
	entry.At = entry.At.UTC()
	entry.Seq = len(t.entries) + 1
	entry.PrevHash = t.last
	entry.Hash = entry.computeHash()

	if t.path != "" {
		if err := t.appendToDisk(entry); err != nil {
			return AuditEntry{}, err
		}
	}
	t.entries = append(t.entries, &entry)
	t.last = entry.Hash
	return entry, nil
}

// appendToDisk 把一条留痕写进文件（调用方持锁）。
func (t *AuditTrail) appendToDisk(entry AuditEntry) error {
	if dir := filepath.Dir(t.path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("审计链目录 %s 建不出来: %w", dir, err)
		}
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("审计留痕序列化失败: %w", err)
	}
	f, err := os.OpenFile(t.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("审计链文件 %s 写不进去: %w", t.path, err)
	}
	defer f.Close()
	if _, err := f.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("审计链文件 %s 写不进去: %w", t.path, err)
	}
	return nil
}

// Entries 返回全部留痕（副本，按链上顺序）。
func (t *AuditTrail) Entries() []AuditEntry {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]AuditEntry, 0, len(t.entries))
	for _, e := range t.entries {
		out = append(out, *e)
	}
	return out
}

// Len 返回链上条目数。
func (t *AuditTrail) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.entries)
}

// Verify 校验整条链。
//
// 逐条重算哈希并与链上前一条的哈希比对：第一条对不上的就是被改过的地方。
// 返回的 error 里点名是第几条、期望什么哈希、实际是什么哈希。
func (t *AuditTrail) Verify() error {
	t.mu.Lock()
	defer t.mu.Unlock()

	prev := ""
	for i, e := range t.entries {
		if e.Seq != i+1 {
			return fmt.Errorf("审计链第 %d 条的序号 = %d，链内序号必须连续", i+1, e.Seq)
		}
		if e.PrevHash != prev {
			return fmt.Errorf("审计链第 %d 条（%s）接不上上一条：期望前一条哈希 %s，实际写着 %s",
				e.Seq, e.ToVersion, prev, e.PrevHash)
		}
		want := e.computeHash()
		if want != e.Hash {
			return fmt.Errorf("审计链第 %d 条（%s）的哈希对不上：重算是 %s，文件里写着 %s —— 这一条被改过",
				e.Seq, e.ToVersion, want, e.Hash)
		}
		prev = e.Hash
	}
	return nil
}

// Load 读回审计链（进程重启后旧留痕仍在）。
//
// 文件不存在不算错误：还没留过痕的链就是空的。文件里有坏行时**不静默跳过**
// —— 跳过等于把被改过的那条藏起来，直接报错让人来看。
func (t *AuditTrail) Load() error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.path == "" {
		return nil
	}
	f, err := os.Open(t.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("审计链文件 %s 读不出来: %w", t.path, err)
	}
	defer f.Close()

	var loaded []*AuditEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	line := 0
	for sc.Scan() {
		line++
		text := strings.TrimSpace(sc.Text())
		if text == "" {
			continue
		}
		var e AuditEntry
		if err := json.Unmarshal([]byte(text), &e); err != nil {
			return fmt.Errorf("审计链文件 %s 第 %d 行不是合法 JSON: %w", t.path, line, err)
		}
		cp := e
		loaded = append(loaded, &cp)
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("审计链文件 %s 读不出来: %w", t.path, err)
	}

	t.entries = loaded
	t.last = ""
	if len(loaded) > 0 {
		t.last = loaded[len(loaded)-1].Hash
	}
	return nil
}
