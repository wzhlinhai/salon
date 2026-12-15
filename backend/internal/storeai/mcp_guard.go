package storeai

import (
	"context"
	"net/url"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"golang.org/x/text/unicode/norm"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// mcpArgsCheck 返回外部工具调用发出前的参数检查（防护 3，限制往外送的数据）：参数里的任何字符串含手机号或本店任一顾客的姓名（至少 2 个字）就拒绝。
// 模型可能用全角字、多空格、点或下划线分隔手机号/姓名，或把名字拆进多个参数值；检查前先规范化，并把多个值串起来再查。
// 姓名在本店顾客里一条 SQL 查子串，走租户事务；命中的原因不说是哪一位。
func mcpArgsCheck(tx func(ctx context.Context, fn func(q *dbgen.Queries) error) error, storeID uuid.UUID) func(ctx context.Context, texts []string) error {
	return func(ctx context.Context, texts []string) error {
		checked := make([]string, 0, len(texts)*4)
		seen := map[string]bool{}
		for _, text := range texts {
			for _, variant := range guardTextVariants(text) {
				if seen[variant] {
					continue
				}
				seen[variant] = true
				if containsMobilePhone(variant) {
					return ops.Rule("外部工具的参数里不能有手机号")
				}
				checked = append(checked, variant)
			}
		}
		found := false
		if err := tx(ctx, func(q *dbgen.Queries) (err error) {
			found, err = q.AnyCustomerNameInTexts(ctx, dbgen.AnyCustomerNameInTextsParams{StoreID: storeID, Texts: checked})
			return err
		}); err != nil {
			return err
		}
		if found {
			return ops.Rule("外部工具的参数里不能有顾客姓名")
		}
		return nil
	}
}

// guardTextVariants 生成同一段文字在检查时用的等价写法：原文、URL 解码后的文字、NFKC 折叠后的文字，以及只留字母和数字的折叠写法。
// 只留字母数字会去掉点、下划线、空格等分隔，挡住「王 小 姐」和「138 0000 0010」这类拆分写法。
func guardTextVariants(text string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(value string) {
		if value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	add(text)
	for _, raw := range []string{text} {
		for _, decode := range []func(string) (string, error){url.PathUnescape, url.QueryUnescape} {
			if decoded, err := decode(raw); err == nil && decoded != raw {
				add(decoded)
			}
		}
	}
	for _, value := range append([]string(nil), out...) {
		folded := norm.NFKC.String(value)
		add(folded)
		add(lettersAndDigits(folded))
	}
	return out
}

func lettersAndDigits(s string) string {
	var out strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			out.WriteRune(r)
		}
	}
	return out.String()
}
