package staff

import (
	"context"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

func roleNames(names map[uuid.UUID]*roleInfo, ids []uuid.UUID) string {
	if len(ids) == 0 {
		return "无角色"
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = names[id].row.Name
	}
	return strings.Join(out, "、")
}

// previewSetStaffRoles 复用 change 的范围检查、planRoles 的授权检查和老板底线（只读不锁），列出员工角色的前后。
func previewSetStaffRoles(ctx context.Context, env ops.Env, in *SetStaffRolesInput) (any, error) {
	st, err := getStaffRow(ctx, env, in.StaffID)
	if err != nil {
		return nil, err
	}
	if err := ensureCanManage(ctx, env, in.StaffID); err != nil {
		return nil, err
	}
	plan, err := planRoles(ctx, env, in.StaffID, in.RoleIDs)
	if err != nil {
		return nil, err
	}
	all, err := loadRoles(ctx, env, nil)
	if err != nil {
		return nil, err
	}
	owners, err := env.Q.CountActiveOwners(ctx, env.Caller.StoreID)
	if err != nil {
		return nil, err
	}
	before := make([]uuid.UUID, len(plan.current))
	for i, r := range plan.current {
		before[i] = r.ID
		if st.Active && r.IsOwner {
			owners--
		}
	}
	if st.Active && slices.ContainsFunc(plan.ids, func(id uuid.UUID) bool { return all[id] != nil && all[id].row.IsOwner }) {
		owners++
	}
	if err := ownersRemain(owners); err != nil {
		return nil, err
	}
	return ops.NewPreview("修改 "+st.Name+" 的角色",
		ops.Row("员工", st.Name),
		ops.Row("角色", ops.Move(roleNames(all, before), roleNames(all, plan.ids)))), nil
}
