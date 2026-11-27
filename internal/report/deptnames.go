package report

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// LoadDeptNames 读科室代码 → 科室名称映射文件（CSV：dept_code,dept_name）。
//
// 为什么需要这张表：资产台账里只有科室**代码**（1001、1002）。月度清单是
// 给评审会上念的，「科室」列写着「1001」没人认得，写着「放射科」才行。
// 这张表由院内维护，缺了不影响判定 —— 科室列留空，只给代码。
//
// 编码：优先 UTF-8（带不带 BOM 都认），不是合法 UTF-8 时回退 GB18030 ——
// 科室名称表常是 Excel 另存的中文 CSV，多半是 GB18030。
func LoadDeptNames(path string) (map[string]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读科室映射 %s: %w", path, err)
	}
	text, ok := decodeText(raw)
	if !ok {
		return nil, fmt.Errorf("科室映射 %s 的编码认不出（既不是 UTF-8 也不是 GB18030）", path)
	}
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord = -1
	records, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("科室映射 %s 不是合法 CSV: %w", path, err)
	}
	out := map[string]string{}
	for i, rec := range records {
		if len(rec) < 2 {
			continue
		}
		code := strings.TrimSpace(rec[0])
		name := strings.TrimSpace(rec[1])
		if code == "" || name == "" {
			continue
		}
		if i == 0 && looksLikeHeader(code) {
			continue
		}
		out[code] = name
	}
	return out, nil
}

// looksLikeHeader 判断首行是不是表头。
func looksLikeHeader(first string) bool {
	f := strings.ToLower(strings.TrimSpace(first))
	return f == "dept_code" || f == "deptcode" || f == "科室代码" || f == "科室编码" || f == "代码"
}

// decodeText 解码文件内容：UTF-8 优先（去 BOM），不是合法 UTF-8 时回退 GB18030。
func decodeText(raw []byte) (string, bool) {
	raw = bytes.TrimPrefix(raw, []byte("\xEF\xBB\xBF"))
	if utf8.Valid(raw) {
		return string(raw), true
	}
	decoded, err := simplifiedchinese.GB18030.NewDecoder().Bytes(raw)
	if err != nil {
		return "", false
	}
	return string(decoded), true
}
