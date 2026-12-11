package catalog

import (
	"context"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/alias"
	"github.com/wzhlinhai/salon/backend/internal/audit"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

// SetItemAliasesInput 把项目的别名整组换成 Aliases。
type SetItemAliasesInput struct {
	Aliases []string  `json:"aliases" maxItems:"10" doc:"项目的全部别名；和正式名称一样的不存，空数组表示清空"`
	ID      uuid.UUID `json:"id"`
}

// AddItemAliasInput 给项目追加一个别名。
type AddItemAliasInput struct {
	Alias string    `json:"alias" minLength:"2" maxLength:"20" doc:"员工说的叫法"`
	ID    uuid.UUID `json:"id"`
}

func registerAliases(r *ops.Registry) {
	ops.Register(r, ops.Operation[SetItemAliasesInput, Item]{
		Name: "set_item_aliases", Summary: "设置项目的别名（整组替换），别名按门店在项目里唯一", Kind: ops.Write,
		Permission: perm.SettingsManage, AI: ops.AINone,
		Handle: func(ctx context.Context, env ops.Env, in *SetItemAliasesInput) (*Item, error) {
			return changeAliases(ctx, env, "set_item_aliases", in.ID, func(e alias.Entity) ([]string, []string, error) {
				return alias.Replace(ctx, env, e, in.Aliases)
			})
		},
	})
	ops.Register(r, ops.Operation[AddItemAliasInput, Item]{
		Name: "add_item_alias", Kind: ops.Write,
		Summary: "把员工说的叫法记为项目的别名，之后按这个叫法能找到该项目；" +
			"员工原话里的叫法和最终选中的项目名称不同、且草稿已确认时，可以起草记为别名",
		Permission: perm.SettingsManage, AI: ops.AIDraft,
		Handle: func(ctx context.Context, env ops.Env, in *AddItemAliasInput) (*Item, error) {
			return changeAliases(ctx, env, "add_item_alias", in.ID, func(e alias.Entity) ([]string, []string, error) {
				return alias.Add(ctx, env, e, in.Alias)
			})
		},
	})
}

// changeAliases 锁住项目、改别名并记录改前改后。
func changeAliases(ctx context.Context, env ops.Env, action string, id uuid.UUID, edit func(alias.Entity) ([]string, []string, error)) (*Item, error) {
	row, err := env.Q.LockItem(ctx, dbgen.LockItemParams{StoreID: env.Caller.StoreID, ID: id})
	if err != nil {
		return nil, rowError(err)
	}
	before, err := view(ctx, env, row)
	if err != nil {
		return nil, err
	}
	if _, _, err := edit(alias.Entity{Kind: alias.KindItem, ID: id, Name: row.Name}); err != nil {
		return nil, err
	}
	after, err := view(ctx, env, row)
	if err != nil {
		return nil, err
	}
	if err := audit.Record(ctx, env, action, audit.ItemTarget(id), before, after); err != nil {
		return nil, err
	}
	return after, nil
}
