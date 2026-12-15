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
	alias.RegisterOps(r, alias.OpsConfig[SetItemAliasesInput, AddItemAliasInput, Item]{
		Kind: alias.KindItem, SetName: "set_item_aliases", AddName: "add_item_alias",
		Permission: perm.SettingsManage,
		SetArgs:    func(in *SetItemAliasesInput) (uuid.UUID, []string) { return in.ID, in.Aliases },
		AddArgs:    func(in *AddItemAliasInput) (uuid.UUID, string) { return in.ID, in.Alias },
		Change:     changeAliases,
	})
}

// changeAliases 锁住项目、改别名并记录改前改后。
func changeAliases(ctx context.Context, env ops.Env, action string, id uuid.UUID, edit func(alias.Entity) error) (*Item, error) {
	row, err := env.Q.LockItem(ctx, dbgen.LockItemParams{StoreID: env.Caller.StoreID, ID: id})
	if err != nil {
		return nil, rowError(err)
	}
	before, err := view(ctx, env, row)
	if err != nil {
		return nil, err
	}
	if err := edit(alias.Entity{Kind: alias.KindItem, ID: id, Name: row.Name}); err != nil {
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
