package staff

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/wzhlinhai/salon/backend/internal/alias"
	"github.com/wzhlinhai/salon/backend/internal/auth"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

type StaffList struct {
	Staff []Staff `json:"staff"`
}

type ListStaffInput struct{}

// FindStaffInput 列出员工选项；填了 Query 时只留姓名或别名包含它的员工。
type FindStaffInput struct {
	Query string `json:"query,omitempty" maxLength:"40" doc:"按姓名或别名查找（不分大小写，包含即命中）；不填列出全部"`
}

type CreateStaffInput struct {
	Name         string      `json:"name" minLength:"1" maxLength:"50" doc:"姓名"`
	Number       string      `json:"number" minLength:"1" maxLength:"20" doc:"员工编号，本店内唯一"`
	LevelID      *uuid.UUID  `json:"level_id,omitempty" doc:"级别，见 list_levels"`
	PositionID   *uuid.UUID  `json:"position_id,omitempty" doc:"岗位，见 list_positions"`
	RoleIDs      []uuid.UUID `json:"role_ids" doc:"角色，见 list_roles"`
	SelfBookable *bool       `json:"self_bookable,omitempty" doc:"顾客能否在小程序自助预约，不填为不能"`
	Aliases      *[]string   `json:"aliases,omitempty" maxItems:"10" doc:"员工的全部别名；新建时不填为无，修改时不填为不改，空数组表示清空；和正式姓名一样的不存"`
}

type UpdateStaffInput struct {
	StaffID      uuid.UUID  `json:"staff_id"`
	Name         string     `json:"name" minLength:"1" maxLength:"50" doc:"姓名"`
	Number       string     `json:"number" minLength:"1" maxLength:"20" doc:"员工编号，本店内唯一"`
	LevelID      *uuid.UUID `json:"level_id,omitempty" doc:"级别，不填为不设"`
	PositionID   *uuid.UUID `json:"position_id,omitempty" doc:"岗位，不填为不设"`
	SelfBookable *bool      `json:"self_bookable,omitempty" doc:"顾客能否在小程序自助预约，不填为不变"`
	Aliases      *[]string  `json:"aliases,omitempty" maxItems:"10" doc:"员工的全部别名；新建时不填为无，修改时不填为不改，空数组表示清空；和正式姓名一样的不存"`
}

type SetStaffLoginInput struct {
	StaffID      uuid.UUID `json:"staff_id"`
	LoginAccount string    `json:"login_account" minLength:"3" maxLength:"50" pattern:"^[A-Za-z0-9_.@-]+$" doc:"登录账号，全系统唯一"`
	Password     string    `json:"password" minLength:"8" maxLength:"128" doc:"新密码"`
}

type StaffIDInput struct {
	StaffID uuid.UUID `json:"staff_id"`
}

type SetStaffRolesInput struct {
	StaffID uuid.UUID   `json:"staff_id"`
	RoleIDs []uuid.UUID `json:"role_ids" doc:"员工的全部角色；权限取各角色的并集"`
}

// StaffOption 是供选择负责人的员工名称及在职状态。
type StaffOption struct {
	ID     uuid.UUID `json:"id"`
	Name   string    `json:"name"`
	Active bool      `json:"active"`
}

// StaffOptionList 是本店员工的选择列表，在职员工在前。
type StaffOptionList struct {
	Staff []StaffOption `json:"staff"`
}

func registerStaff(r *ops.Registry) {
	ops.Register(r, ops.Operation[FindStaffInput, StaffOptionList]{
		Name: "list_staff_options", Summary: "列出本店员工名称和在职状态，用于选择负责人；可按姓名或别名查找", Kind: ops.Read,
		Permission: ops.LoggedIn, AI: ops.AIDirect,
		Handle: func(ctx context.Context, env ops.Env, in *FindStaffInput) (*StaffOptionList, error) {
			rows, err := env.Q.ListStaff(ctx, env.Caller.StoreID)
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(in.Query) != "" {
				hits, err := alias.Resolve(ctx, env.Q, env.Caller.StoreID, alias.KindStaff, in.Query)
				if err != nil {
					return nil, err
				}
				hit := make(map[uuid.UUID]bool, len(hits))
				for _, m := range hits {
					hit[m.ID] = true
				}
				rows = slices.DeleteFunc(rows, func(r dbgen.Staff) bool { return !hit[r.ID] })
			}
			out := &StaffOptionList{Staff: make([]StaffOption, 0, len(rows))}
			for _, row := range rows {
				out.Staff = append(out.Staff, StaffOption{ID: row.ID, Name: row.Name, Active: row.Active})
			}
			return out, nil
		},
	})
	ops.Register(r, ops.Operation[ListStaffInput, StaffList]{
		Name: "list_staff", Summary: "列出本店员工，包括已停用的", Kind: ops.Read,
		Permission: perm.StaffManage, AI: ops.AIDirect, Deferred: true,
		Handle: func(ctx context.Context, env ops.Env, _ *ListStaffInput) (*StaffList, error) {
			rows, err := env.Q.ListStaff(ctx, env.Caller.StoreID)
			if err != nil {
				return nil, err
			}
			list, err := views(ctx, env, rows)
			return &StaffList{Staff: list}, err
		},
	})
	ops.Register(r, ops.Operation[CreateStaffInput, Staff]{
		Name: "create_staff", Summary: "新建员工档案", Kind: ops.Write,
		Permission: perm.StaffManage, AI: ops.AIDraft, RiskTier: ops.TierStandard,
		Handle: func(ctx context.Context, env ops.Env, in *CreateStaffInput) (*Staff, error) {
			if err := lockOwners(ctx, env); err != nil {
				return nil, err
			}
			if err := checkLevelPosition(ctx, env, in.LevelID, in.PositionID, nil); err != nil {
				return nil, err
			}
			st, err := env.Q.CreateStaff(ctx, dbgen.CreateStaffParams{
				TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID,
				Name: in.Name, Number: in.Number, LevelID: in.LevelID, PositionID: in.PositionID,
			})
			if err != nil {
				return nil, uniqueViolation(err)
			}
			if in.SelfBookable != nil && *in.SelfBookable {
				if _, err := env.Q.UpdateStaffProfile(ctx, dbgen.UpdateStaffProfileParams{
					ID: st.ID, Name: in.Name, Number: in.Number, LevelID: in.LevelID, PositionID: in.PositionID, SelfBookable: true,
				}); err != nil {
					return nil, uniqueViolation(err)
				}
			}
			if err := setRoles(ctx, env, st.ID, in.RoleIDs); err != nil {
				return nil, err
			}
			if in.Aliases != nil {
				if _, _, err := alias.Replace(ctx, env, alias.Entity{Kind: alias.KindStaff, ID: st.ID, Name: st.Name}, *in.Aliases); err != nil {
					return nil, err
				}
			}
			return created(ctx, env, "create_staff", st.ID)
		},
	})
	ops.Register(r, ops.Operation[UpdateStaffInput, Staff]{
		Name: "update_staff", Summary: "修改员工的姓名、编号、级别、岗位、小程序预约", Kind: ops.Write,
		Permission: perm.StaffManage, AI: ops.AIDraft, RiskTier: ops.TierStandard,
		Handle: func(ctx context.Context, env ops.Env, in *UpdateStaffInput) (*Staff, error) {
			return change(ctx, env, "update_staff", in.StaffID, uniqueColumns, func(current dbgen.Staff) error {
				if err := checkLevelPosition(ctx, env, in.LevelID, in.PositionID, &current); err != nil {
					return err
				}
				selfBookable := current.SelfBookable
				if in.SelfBookable != nil {
					selfBookable = *in.SelfBookable
				}
				if _, err := env.Q.UpdateStaffProfile(ctx, dbgen.UpdateStaffProfileParams{
					ID: in.StaffID, Name: in.Name, Number: in.Number, LevelID: in.LevelID, PositionID: in.PositionID, SelfBookable: selfBookable,
				}); err != nil {
					return uniqueViolation(err)
				}
				if in.Aliases != nil {
					if _, _, err := alias.Replace(ctx, env, alias.Entity{Kind: alias.KindStaff, ID: in.StaffID, Name: in.Name}, *in.Aliases); err != nil {
						return err
					}
				}
				return nil
			})
		},
	})
	ops.Register(r, ops.Operation[SetStaffLoginInput, Staff]{
		Name: "set_staff_login", Summary: "设置员工的登录账号和密码", Kind: ops.Write,
		Permission: perm.StaffManage, AI: ops.AINone,
		Handle: func(ctx context.Context, env ops.Env, in *SetStaffLoginInput) (*Staff, error) {
			return change(ctx, env, "set_staff_login", in.StaffID, uniqueColumns, func(_ dbgen.Staff) error {
				hash, err := auth.HashPassword(in.Password)
				if err != nil {
					return err
				}
				_, err = env.Q.SetStaffLogin(ctx, dbgen.SetStaffLoginParams{
					ID: in.StaffID, LoginAccount: &in.LoginAccount, PasswordHash: &hash,
				})
				return uniqueViolation(err)
			})
		},
	})
	ops.Register(r, ops.Operation[StaffIDInput, Staff]{
		Name: "deactivate_staff", Summary: "员工离职：停用，不删除；停用后不能登录，历史单据仍显示姓名", Kind: ops.Write,
		Permission: perm.StaffManage, AI: ops.AIDraft, RiskTier: ops.TierStandard,
		Handle: func(ctx context.Context, env ops.Env, in *StaffIDInput) (*Staff, error) {
			// 钩子先于 change 执行：它要先锁轮牌队列，再由 change 锁员工行，与 set_queue_members 的加锁顺序一致。
			if h := deactivateHook.Load(); h != nil {
				if err := (*h)(ctx, env, in.StaffID); err != nil {
					return nil, err
				}
			}
			return change(ctx, env, "deactivate_staff", in.StaffID, plainColumns, func(_ dbgen.Staff) error {
				n, err := env.Q.SetStaffActive(ctx, dbgen.SetStaffActiveParams{ID: in.StaffID, Active: false})
				if err != nil {
					return err
				}
				if n == 0 {
					return ops.Rule("员工已经是停用状态")
				}
				return nil
			})
		},
	})
	ops.Register(r, ops.Operation[StaffIDInput, Staff]{
		Name: "reactivate_staff", Summary: "恢复已停用的员工", Kind: ops.Write,
		Permission: perm.StaffManage, AI: ops.AIDraft, RiskTier: ops.TierStandard,
		Handle: func(ctx context.Context, env ops.Env, in *StaffIDInput) (*Staff, error) {
			return change(ctx, env, "reactivate_staff", in.StaffID, plainColumns, func(_ dbgen.Staff) error {
				n, err := env.Q.SetStaffActive(ctx, dbgen.SetStaffActiveParams{ID: in.StaffID, Active: true})
				if err != nil {
					return err
				}
				if n == 0 {
					return ops.Rule("员工已经在职")
				}
				return nil
			})
		},
	})
	ops.Register(r, ops.Operation[SetStaffRolesInput, Staff]{
		Name: "set_staff_roles", Summary: "设置员工的角色", Kind: ops.Write,
		Permission: perm.StaffManage, AI: ops.AIDraft, HighRisk: true, Preview: previewSetStaffRoles,
		Handle: func(ctx context.Context, env ops.Env, in *SetStaffRolesInput) (*Staff, error) {
			return change(ctx, env, "set_staff_roles", in.StaffID, plainColumns, func(_ dbgen.Staff) error {
				return setRoles(ctx, env, in.StaffID, in.RoleIDs)
			})
		},
	})
}

// rolePlan 是把员工角色设为一组角色要做的增减。
type rolePlan struct {
	ids     []uuid.UUID
	current []dbgen.Role
	added   []uuid.UUID
	removed []uuid.UUID
}

// planRoles 算出把员工的角色设为 ids 要增减哪些角色，并检查增加或去掉的每个角色都是调用者能授予的；不写库。
func planRoles(ctx context.Context, env ops.Env, staffID uuid.UUID, ids []uuid.UUID) (*rolePlan, error) {
	ids = dedupe(ids)
	current, err := env.Q.ListStaffRoles(ctx, staffID)
	if err != nil {
		return nil, err
	}
	plan := &rolePlan{ids: ids, current: current}
	for _, id := range ids {
		if !slices.ContainsFunc(current, func(r dbgen.Role) bool { return r.ID == id }) {
			plan.added = append(plan.added, id)
		}
	}
	for _, r := range current {
		if !slices.Contains(ids, r.ID) {
			plan.removed = append(plan.removed, r.ID)
		}
	}
	changed := append(slices.Clone(plan.added), plan.removed...)
	if len(changed) == 0 {
		return plan, nil
	}
	infos, err := loadRoles(ctx, env, changed)
	if err != nil {
		return nil, err
	}
	for _, info := range infos {
		if !canGrant(env.Caller, info.row.IsOwner, info.grants) {
			return nil, ops.ErrForbidden
		}
	}
	return plan, nil
}

// setRoles 把员工的角色设为 ids。增加或去掉的每个角色都必须是调用者能授予的。
func setRoles(ctx context.Context, env ops.Env, staffID uuid.UUID, ids []uuid.UUID) error {
	plan, err := planRoles(ctx, env, staffID, ids)
	if err != nil {
		return err
	}
	added, removed := plan.added, plan.removed
	for _, id := range removed {
		if err := env.Q.DeleteStaffRoles(ctx, dbgen.DeleteStaffRolesParams{StaffID: staffID, RoleID: &id}); err != nil {
			return err
		}
	}
	for _, id := range added {
		if err := env.Q.AddStaffRole(ctx, dbgen.AddStaffRoleParams{
			TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, StaffID: staffID, RoleID: id,
		}); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23503" && pgErr.ConstraintName == "staff_roles_tenant_id_role_id_fkey" {
				return ops.ErrNotFound
			}
			return err
		}
	}
	return nil
}

func dedupe(ids []uuid.UUID) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// checkLevelPosition 检查级别和岗位属于本门店且处于启用状态。员工已有的级别或岗位即使已停用也可以保留。
func checkLevelPosition(ctx context.Context, env ops.Env, level, position *uuid.UUID, current *dbgen.Staff) error {
	keeps := func(id *uuid.UUID, cur func(dbgen.Staff) *uuid.UUID) bool {
		return current != nil && cur(*current) != nil && *cur(*current) == *id
	}
	if level != nil && !keeps(level, func(s dbgen.Staff) *uuid.UUID { return s.LevelID }) {
		row, err := env.Q.ShareLevel(ctx, dbgen.ShareLevelParams{ID: *level, StoreID: env.Caller.StoreID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !row.Active) {
			return ops.Rule("没有这个级别，或者它已停用")
		}
		if err != nil {
			return err
		}
	}
	if position != nil && !keeps(position, func(s dbgen.Staff) *uuid.UUID { return s.PositionID }) {
		row, err := env.Q.SharePosition(ctx, dbgen.SharePositionParams{ID: *position, StoreID: env.Caller.StoreID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !row.Active) {
			return ops.Rule("没有这个岗位，或者它已停用")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func view(ctx context.Context, env ops.Env, id uuid.UUID) (*Staff, error) {
	st, err := getStaffRow(ctx, env, id)
	if err != nil {
		return nil, err
	}
	list, err := views(ctx, env, []dbgen.Staff{st})
	if err != nil {
		return nil, err
	}
	return &list[0], nil
}

// views 把员工记录转成返回值，带上级别、岗位、角色的名称。
func views(ctx context.Context, env ops.Env, rows []dbgen.Staff) ([]Staff, error) {
	store := env.Caller.StoreID
	levels, err := env.Q.ListLevels(ctx, store)
	if err != nil {
		return nil, err
	}
	positions, err := env.Q.ListPositions(ctx, store)
	if err != nil {
		return nil, err
	}
	roles, err := env.Q.ListRoles(ctx, store)
	if err != nil {
		return nil, err
	}
	links, err := env.Q.ListAllStaffRoles(ctx, store)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(rows))
	for i, st := range rows {
		ids[i] = st.ID
	}
	aliases, err := alias.Load(ctx, env.Q, store, alias.KindStaff, ids)
	if err != nil {
		return nil, err
	}
	names := map[uuid.UUID]string{}
	for _, l := range levels {
		names[l.ID] = l.Name
	}
	for _, p := range positions {
		names[p.ID] = p.Name
	}
	ref := func(id *uuid.UUID) *Ref {
		if id == nil {
			return nil
		}
		return &Ref{ID: *id, Name: names[*id]}
	}
	out := make([]Staff, len(rows))
	for i, st := range rows {
		s := Staff{
			ID: st.ID, Name: st.Name, Number: st.Number,
			Level: ref(st.LevelID), Position: ref(st.PositionID),
			LoginAccount: st.LoginAccount, Active: st.Active, SelfBookable: st.SelfBookable, Roles: []Ref{}, Aliases: alias.Of(aliases, st.ID),
		}
		if st.DeactivatedAt.Valid {
			s.DeactivatedAt = &st.DeactivatedAt.Time
		}
		for _, r := range roles {
			if slices.ContainsFunc(links, func(l dbgen.ListAllStaffRolesRow) bool {
				return l.StaffID == st.ID && l.RoleID == r.ID
			}) {
				s.Roles = append(s.Roles, Ref{ID: r.ID, Name: r.Name})
			}
		}
		out[i] = s
	}
	return out, nil
}
