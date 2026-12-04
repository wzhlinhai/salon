package staff

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// ErrNotAssignable 表示员工不存在、不在本店或已离职，不能用于新的指派。
var ErrNotAssignable = errors.New("员工必须是本店在职员工")

// LockReferences 用一条语句按 UUID 顺序共享锁住本店员工；允许离职员工用于交接来源等历史引用。
func LockReferences(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, ids ...uuid.UUID) (map[uuid.UUID]dbgen.Staff, error) {
	ordered := slices.Clone(ids)
	slices.SortFunc(ordered, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	ordered = slices.Compact(ordered)
	rows, err := q.ShareStaffMany(ctx, ordered)
	if err != nil {
		return nil, err
	}
	if len(rows) != len(ordered) {
		return nil, ops.ErrNotFound
	}
	out := make(map[uuid.UUID]dbgen.Staff, len(rows))
	for _, row := range rows {
		if row.StoreID != storeID {
			return nil, ops.ErrNotFound
		}
		out[row.ID] = row
	}
	return out, nil
}

// LockAssignable 按固定顺序共享锁住员工，并确认他们均为本店在职员工。
func LockAssignable(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, ids ...uuid.UUID) error {
	rows, err := LockReferences(ctx, q, storeID, ids...)
	if errors.Is(err, ops.ErrNotFound) {
		return ErrNotAssignable
	}
	if err != nil {
		return err
	}
	for _, row := range rows {
		if !row.Active {
			return ErrNotAssignable
		}
	}
	return nil
}

// CheckAssignable 与 LockAssignable 判断一致（员工必须存在、属本店且在职），但不加锁，供只读预览使用。
func CheckAssignable(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, ids ...uuid.UUID) error {
	ordered := slices.Clone(ids)
	slices.SortFunc(ordered, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	ordered = slices.Compact(ordered)
	if len(ordered) == 0 {
		return nil
	}
	rows, err := q.StaffLevels(ctx, dbgen.StaffLevelsParams{StoreID: storeID, Ids: ordered})
	if err != nil {
		return err
	}
	if len(rows) != len(ordered) {
		return ErrNotAssignable
	}
	return nil
}

// checkSalesStaffIDs 是业绩归属人名单本身的规则：一到十名、不重复。
func checkSalesStaffIDs(ids []uuid.UUID) error {
	if len(ids) < 1 || len(ids) > 10 {
		return ops.Rule("请选择一到十名不同的业绩归属人")
	}
	seen := map[uuid.UUID]bool{}
	for _, id := range ids {
		if seen[id] {
			return ops.Rule("请选择一到十名不同的业绩归属人")
		}
		seen[id] = true
	}
	return nil
}

// LockSalesStaff 校验一到十名不同的本店在职业绩归属人，并按 UUID 共享锁住员工。
func LockSalesStaff(ctx context.Context, env ops.Env, ids []uuid.UUID) error {
	if err := checkSalesStaffIDs(ids); err != nil {
		return err
	}
	if err := LockAssignable(ctx, env.Q, env.Caller.StoreID, ids...); err != nil {
		if errors.Is(err, ErrNotAssignable) {
			return ops.Rule("业绩归属人必须是本店在职员工")
		}
		return err
	}
	return nil
}

// PeekSalesStaff 与 LockSalesStaff 用同一套规则，但不加锁，供只读预览使用；返回按传入顺序的员工姓名。
func PeekSalesStaff(ctx context.Context, env ops.Env, ids []uuid.UUID) ([]string, error) {
	if err := checkSalesStaffIDs(ids); err != nil {
		return nil, err
	}
	rows, err := env.Q.StaffLevels(ctx, dbgen.StaffLevelsParams{StoreID: env.Caller.StoreID, Ids: ids})
	if err != nil {
		return nil, err
	}
	names := map[uuid.UUID]string{}
	for _, row := range rows {
		names[row.ID] = row.Name
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		name, ok := names[id]
		if !ok {
			return nil, ops.Rule("业绩归属人必须是本店在职员工")
		}
		out[i] = name
	}
	return out, nil
}
