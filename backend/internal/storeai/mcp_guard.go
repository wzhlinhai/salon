package storeai

import (
	"context"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// mcpArgsCheck 返回外部工具调用发出前的参数检查（防护 3，限制往外送的数据）：参数里的任何字符串含手机号或本店任一顾客的姓名（至少 2 个字）就拒绝。
// 姓名在本店顾客里一条 SQL 查子串，走租户事务；命中的原因不说是哪一位。
func mcpArgsCheck(tx func(ctx context.Context, fn func(q *dbgen.Queries) error) error, storeID uuid.UUID) func(ctx context.Context, texts []string) error {
	return func(ctx context.Context, texts []string) error {
		for _, text := range texts {
			if containsMobilePhone(uuidText.ReplaceAllString(text, "")) {
				return ops.Rule("外部工具的参数里不能有手机号")
			}
		}
		found := false
		if err := tx(ctx, func(q *dbgen.Queries) (err error) {
			found, err = q.AnyCustomerNameInTexts(ctx, dbgen.AnyCustomerNameInTextsParams{StoreID: storeID, Texts: texts})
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
