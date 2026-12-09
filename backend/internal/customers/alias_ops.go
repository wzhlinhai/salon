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
	ops.Register(r, ops.Operation[SetCustomerAliasesInput, Customer]{
		Name: "set_customer_aliases", Summary: "设置顾客的别名（整组替换），别名按门店在顾客里唯一", Kind: ops.Write,
		Permission: perm.CustomerEdit, AlsoRequires: []ops.Permission{perm.CustomerView}, AI: ops.AINone,
		Handle: func(ctx context.Context, env ops.Env, in *SetCustomerAliasesInput) (*Customer, error) {
			return changeOne(ctx, env, "set_customer_aliases", in.ID, func(row *dbgen.Customer) error {
				_, _, err := alias.Replace(ctx, env, customerEntity(row), in.Aliases)
				return err
			})
		},
	})
	ops.Register(r, ops.Operation[AddCustomerAliasInput, Customer]{
		Name: "add_customer_alias", Kind: ops.Write,
		Summary: "把员工说的叫法记为某位顾客的别名，之后按这个叫法能找到这位顾客；" +
			"员工原话里的叫法和最终选中的顾客姓名不同、且草稿已确认时，可以起草记为别名",
		Permission: perm.CustomerEdit, AlsoRequires: []ops.Permission{perm.CustomerView}, AI: ops.AIDraft,
		Handle: func(ctx context.Context, env ops.Env, in *AddCustomerAliasInput) (*Customer, error) {
			return changeOne(ctx, env, "add_customer_alias", in.ID, func(row *dbgen.Customer) error {
				_, _, err := alias.Add(ctx, env, customerEntity(row), in.Alias)
				return err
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
