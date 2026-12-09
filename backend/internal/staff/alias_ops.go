package staff

import (
	"context"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/alias"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

// SetStaffAliasesInput 把员工的别名整组换成 Aliases。
type SetStaffAliasesInput struct {
	Aliases []string  `json:"aliases" maxItems:"10" doc:"员工的全部别名；和正式姓名一样的不存，空数组表示清空"`
	ID      uuid.UUID `json:"id"`
}

// AddStaffAliasInput 给员工追加一个别名。
type AddStaffAliasInput struct {
	Alias string    `json:"alias" minLength:"2" maxLength:"20" doc:"员工说的叫法"`
	ID    uuid.UUID `json:"id"`
}

func registerAliases(r *ops.Registry) {
	ops.Register(r, ops.Operation[SetStaffAliasesInput, Staff]{
		Name: "set_staff_aliases", Summary: "设置员工的别名（整组替换），别名按门店在员工里唯一", Kind: ops.Write,
		Permission: perm.StaffManage, AI: ops.AINone,
		Handle: func(ctx context.Context, env ops.Env, in *SetStaffAliasesInput) (*Staff, error) {
			return changeAliases(ctx, env, "set_staff_aliases", in.ID, func(e alias.Entity) error {
				_, _, err := alias.Replace(ctx, env, e, in.Aliases)
				return err
			})
		},
	})
	ops.Register(r, ops.Operation[AddStaffAliasInput, Staff]{
		Name: "add_staff_alias", Kind: ops.Write,
		Summary: "把员工说的叫法记为某位员工的别名，之后按这个叫法能找到这位员工；" +
			"员工原话里的叫法和最终选中的员工姓名不同、且草稿已确认时，可以起草记为别名",
		Permission: perm.StaffManage, AI: ops.AIDraft,
		Handle: func(ctx context.Context, env ops.Env, in *AddStaffAliasInput) (*Staff, error) {
			return changeAliases(ctx, env, "add_staff_alias", in.ID, func(e alias.Entity) error {
				_, _, err := alias.Add(ctx, env, e, in.Alias)
				return err
			})
		},
	})
}

// changeAliases 走员工的统一修改流程（锁老板角色、锁员工行、检查可管理、记录日志），只改别名。
func changeAliases(ctx context.Context, env ops.Env, action string, id uuid.UUID, edit func(alias.Entity) error) (*Staff, error) {
	return change(ctx, env, action, id, plainColumns, func(current dbgen.Staff) error {
		return edit(alias.Entity{Kind: alias.KindStaff, ID: id, Name: current.Name})
	})
}
