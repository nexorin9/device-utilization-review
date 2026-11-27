package verdict

import (
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// 依据条款登记表的测试。
//
// 这几条守的是「依据说得清」：每条判定挂的条款都要有出处（文件 + 文号 +
// 条款），抄的原文要能在官方文件里查到。没有官方出处的（经验推断 /
// 产品内约束）要老实标出来 —— 混进「官方语料」里就是在骗人。

// TestClauseRegistryIntegrity 登记表逐条自检：字段齐、来源分类合法、编号不重。
func TestClauseRegistryIntegrity(t *testing.T) {
	clauses := AllClauses()
	if len(clauses) < 7 {
		t.Fatalf("依据条款 %d 条, 期望覆盖 R1–R7 至少 7 条", len(clauses))
	}
	seen := map[string]bool{}
	for _, c := range clauses {
		if c.ID == "" {
			t.Error("条款号为空")
			continue
		}
		if seen[c.ID] {
			t.Errorf("条款号重复: %s", c.ID)
		}
		seen[c.ID] = true
		if c.Title == "" {
			t.Errorf("条款 %s 缺标题", c.ID)
		}
		if c.Citation == "" {
			t.Errorf("条款 %s 缺依据出处（文件 + 文号 + 条款）", c.ID)
		}
		if c.Operator == "" {
			t.Errorf("条款 %s 缺判定算子", c.ID)
		}
		switch c.Source {
		case SourceCorpus:
			if c.Excerpt == "" {
				t.Errorf("条款 %s 标为官方语料却没有原文摘录: 抄原文是为了让人能自己核", c.ID)
			}
		case SourceEmpirical, SourceInternal:
			if c.Excerpt != "" {
				t.Errorf("条款 %s 标为 %s, 不该有原文摘录: 没有官方出处就别抄原文", c.ID, c.Source)
			}
		default:
			t.Errorf("条款 %s 的来源分类 %q 不在册", c.ID, c.Source)
		}
	}
	for _, want := range []string{"R1", "R2", "R3", "R4", "R5", "R6", "R7"} {
		if !seen[want] {
			t.Errorf("依据条款表缺 %s", want)
		}
	}
}

// TestClauseSourceClassification 来源分类逐条对：哪几条有官方出处，哪几条是推断。
func TestClauseSourceClassification(t *testing.T) {
	expect := map[string]string{
		"R1": SourceCorpus,
		"R2": SourceCorpus,
		"R3": SourceCorpus,
		"R4": SourceCorpus,
		"R5": SourceEmpirical,
		"R6": SourceEmpirical,
		"R7": SourceInternal,
	}
	for id, want := range expect {
		c, ok := LookupClause(id)
		if !ok {
			t.Fatalf("查不到条款 %s", id)
		}
		if c.Source != want {
			t.Errorf("条款 %s 的来源 = %q, 期望 %q", id, c.Source, want)
		}
	}
}

// TestClauseLookupNormalizesRuleID 规则 id 前缀能对上条款号。
func TestClauseLookupNormalizesRuleID(t *testing.T) {
	c, ok := LookupClause("R5-idle")
	if !ok || c.ID != "R5" {
		t.Fatalf("LookupClause(\"R5-idle\") = %+v / %v, 期望 R5", c, ok)
	}
	if c2, ok := LookupClause("r3"); !ok || c2.ID != "R3" {
		t.Fatalf("条款号大小写不敏感: %+v / %v", c2, ok)
	}
	if _, ok := LookupClause("R99"); ok {
		t.Error("未登记的条款号 R99 不该查得到")
	}
	if _, ok := LookupClause(""); ok {
		t.Error("空条款号不该查得到")
	}
}

// TestClauseForRule 依据号优先，其次规则 id 前缀，都没有则标「未登记」。
func TestClauseForRule(t *testing.T) {
	// 规则集里 labels.basis 标了依据号 → 以它为准。
	c := ClauseForRule("R5-idle", "R6")
	if c.ID != "R6" {
		t.Errorf("依据号优先时条款 = %q, 期望 R6", c.ID)
	}
	// 没标依据号 → 按规则 id 前缀推断。
	c = ClauseForRule("R5-idle", "")
	if c.ID != "R5" {
		t.Errorf("按规则 id 前缀推断的条款 = %q, 期望 R5", c.ID)
	}
	// 两条路都认不出 → 挂一条「未登记」的条款, 让没依据这件事看得见。
	c = ClauseForRule("CUSTOM-RULE", "")
	if c.Source != SourceUnregistered {
		t.Errorf("认不出的规则来源 = %q, 期望 %q", c.Source, SourceUnregistered)
	}
	if c.Citation == "" {
		t.Error("未登记的条款也要写清「没登记」这件事")
	}
}

// TestClauseExcerptMatchesCorpus 抄的原文能在 domain/ 语料里查到。
//
// 抄错一个字, 复核的人按原文去查就对不上, 条款就废了。这条测试把
// 登记表里的摘录与官方文件原文逐字对一遍。
//
// domain/ 语料在仓库根（不在产品目录里）: 产品单独发布时找不到语料,
// 这条测试跳过 —— 它守的是开发期的抄录质量, 不是运行期依赖。
func TestClauseExcerptMatchesCorpus(t *testing.T) {
	root := findDomainRoot(t)
	if root == "" {
		t.Skip("找不到 domain/ 语料目录（产品单独发布时跳过）")
	}
	cases := []struct {
		clause string
		file   string
	}{
		{"R1", "rules/医保违规负面清单.md"},
		{"R2", "rules/医保违规负面清单.md"},
		{"R3", "corpus/records/core_systems_18_医疗质量安全核心制度要点18项全文.html"},
		{"R4", "corpus/regulation/hosp_fixed_mgmt_no2_医疗机构医疗保障定点管理暂行办法医保局2号令.html"},
	}
	for _, tc := range cases {
		c, ok := LookupClause(tc.clause)
		if !ok {
			t.Fatalf("查不到条款 %s", tc.clause)
		}
		data, err := os.ReadFile(filepath.Join(root, tc.file))
		if err != nil {
			t.Fatalf("读语料 %s 失败: %v", tc.file, err)
		}
		text := plainText(string(data))
		if !strings.Contains(text, c.Excerpt) {
			t.Errorf("条款 %s 的原文摘录在 %s 里查不到:\n摘录: %s", tc.clause, tc.file, c.Excerpt)
		}
	}
}

// TestClauseCitationMentionsDocument 依据出处点名了哪份文件与哪份文号。
func TestClauseCitationMentionsDocument(t *testing.T) {
	expect := map[string][]string{
		"R1": {"医保违规负面清单.md", "国务院令第735号"},
		"R2": {"医保违规负面清单.md", "国务院令第735号"},
		"R3": {"core_systems_18", "国卫医发〔2018〕8 号"},
		"R4": {"医保局2号令", "国家医疗保障局令第 2 号"},
	}
	for id, wants := range expect {
		c, ok := LookupClause(id)
		if !ok {
			t.Fatalf("查不到条款 %s", id)
		}
		for _, w := range wants {
			if !strings.Contains(c.Citation, w) {
				t.Errorf("条款 %s 的出处没点名 %q: %s", id, w, c.Citation)
			}
		}
	}
}

// findDomainRoot 找 domain/ 语料目录：产品目录的上两级（仓库根）。
func findDomainRoot(t *testing.T) string {
	t.Helper()
	for _, candidate := range []string{
		filepath.Join("..", "..", "domain"),
		filepath.Join("..", "..", "..", "domain"),
	} {
		if st, err := os.Stat(candidate); err == nil && st.IsDir() {
			return candidate
		}
	}
	return ""
}

var tagPattern = regexp.MustCompile(`<[^>]+>`)

// plainText 把 HTML / Markdown 摊成纯文本，便于逐字比对原文摘录。
func plainText(s string) string {
	s = tagPattern.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	return strings.ReplaceAll(s, " ", " ")
}
