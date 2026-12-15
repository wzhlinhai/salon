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
	alias.RegisterOps(r, alias.OpsConfig[SetStaffAliasesInput, AddStaffAliasInput, Staff]{
		Kind: alias.KindStaff, SetName: "set_staff_aliases", AddName: "add_staff_alias",
		Permission: perm.StaffManage,
		SetArgs:    func(in *SetStaffAliasesInput) (uuid.UUID, []string) { return in.ID, in.Aliases },
		AddArgs:    func(in *AddStaffAliasInput) (uuid.UUID, string) { return in.ID, in.Alias },
		Change: func(ctx context.Context, env ops.Env, action string, id uuid.UUID, edit func(alias.Entity) error) (*Staff, error) {
			// 走员工的统一修改流程（锁老板角色、锁员工行、检查可管理、记录日志），只改别名。
			return change(ctx, env, action, id, plainColumns, func(current dbgen.Staff) error {
				return edit(alias.Entity{Kind: alias.KindStaff, ID: id, Name: current.Name})
			})
		},
	})
}
