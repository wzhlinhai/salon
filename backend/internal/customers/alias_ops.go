package customers

import (
	"context"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/alias"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

// SetCustomerAliasesInput 把顾客的别名整组换成 Aliases。
type SetCustomerAliasesInput struct {
	Aliases []string  `json:"aliases" maxItems:"10" doc:"顾客的全部别名（如「张姐」）；和姓名一样的不存，空数组表示清空"`
	ID      uuid.UUID `json:"id"`
}

// AddCustomerAliasInput 给顾客追加一个别名。
type AddCustomerAliasInput struct {
	Alias string    `json:"alias" minLength:"2" maxLength:"20" doc:"员工说的叫法"`
	ID    uuid.UUID `json:"id"`
}

func registerAliases(r *ops.Registry) {
	alias.RegisterOps(r, alias.OpsConfig[SetCustomerAliasesInput, AddCustomerAliasInput, Customer]{
		Kind: alias.KindCustomer, SetName: "set_customer_aliases", AddName: "add_customer_alias",
		Permission: perm.CustomerEdit, AlsoRequires: []ops.Permission{perm.CustomerView},
		SetArgs: func(in *SetCustomerAliasesInput) (uuid.UUID, []string) { return in.ID, in.Aliases },
		AddArgs: func(in *AddCustomerAliasInput) (uuid.UUID, string) { return in.ID, in.Alias },
		Change: func(ctx context.Context, env ops.Env, action string, id uuid.UUID, edit func(alias.Entity) error) (*Customer, error) {
			return changeOne(ctx, env, action, id, func(row *dbgen.Customer) error {
				return edit(customerEntity(row))
			})
		},
	})
}

func customerEntity(row *dbgen.Customer) alias.Entity {
	e := alias.Entity{Kind: alias.KindCustomer, ID: row.ID}
	if row.Name != nil {
		e.Name = *row.Name
	}
	return e
}
