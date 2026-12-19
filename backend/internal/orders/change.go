package orders

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/audit"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/postingguard"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// change 按 UUID 锁住全部单并检查状态，再按操作声明的权限限制检查窗口和范围。
// edit 收到的顺序与 ids 相同；修改后的行状态也在此切片更新，返回全部单的改后视图。
func change(ctx context.Context, env ops.Env, action, requiredStatus string, ids []uuid.UUID, edit func([]dbgen.Order) error, now time.Time) ([]Order, error) {
	return changeWithDay(ctx, env, action, requiredStatus, ids, edit, now, nil)
}

// changeWithDay 与 change 相同，但 guardDay 非空时用它返回的营业日做封账检查，而不是每张单自己的营业日。
func changeWithDay(ctx context.Context, env ops.Env, action, requiredStatus string, ids []uuid.UUID, edit func([]dbgen.Order) error, now time.Time, guardDay func(context.Context, ops.Env, []dbgen.Order) (time.Time, error)) ([]Order, error) {
	ordered := slices.Clone(ids)
	slices.SortFunc(ordered, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	locked := make(map[uuid.UUID]dbgen.Order, len(ids))
	for _, id := range ordered {
		row, err := env.Q.LockOrder(ctx, dbgen.LockOrderParams{StoreID: env.Caller.StoreID, ID: id})
		if err != nil {
			return nil, ops.RowError(err)
		}
		if err := checkOrderState(row, requiredStatus); err != nil {
			return nil, err
		}
		locked[id] = row
	}
	rows := make([]dbgen.Order, len(ids))
	for i, id := range ids {
		rows[i] = locked[id]
	}
	before, err := views(ctx, env, rows)
	if err != nil {
		return nil, err
	}
	var guardDate time.Time
	if guardDay != nil {
		day, err := guardDay(ctx, env, rows)
		if err != nil {
			return nil, err
		}
		guardDate = day
	}
	// 写操作与 actionsFor 共用同一判定表（orderActionAllow）：按动作查权限/窗口/本人范围/封账/锁月/售后，锁单后复查。
	// 各 handler 的业务参数校验（如撤单原因、售后状态在锁内重读）仍在下面执行。
	today, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, now)
	if err != nil {
		return nil, err
	}
	for i := range ids {
		ruleAction, mapped := orderActionForWrite(action)
		if !mapped {
			// 不在单据动作表里的内部写（合并、团购券关联/取消关联）：沿用原封账规则，不看页面按钮。
			if guardDay == nil {
				if err := checkOrderChange(ctx, env, rows[i], now); err != nil {
					return nil, err
				}
			}
			continue
		}
		facts := actionFacts{}
		switch ruleAction {
		case ActionVoid:
			refunded, err := env.Q.HasApprovedRefundAftersale(ctx, dbgen.HasApprovedRefundAftersaleParams{StoreID: env.Caller.StoreID, OrderID: rows[i].ID})
			if err != nil {
				return nil, err
			}
			facts.ApprovedRefund = refunded
		case ActionChangeStaff:
			blocked, err := env.Q.HasBlockingAftersale(ctx, dbgen.HasBlockingAftersaleParams{StoreID: env.Caller.StoreID, OrderID: rows[i].ID})
			if err != nil {
				return nil, err
			}
			facts.BlockingAftersale = blocked
		}
		gateToday := today
		if guardDay != nil && !guardDate.IsZero() {
			gateToday = guardDate
		}
		if err := orderActionAllow(ctx, env.Q, env.Caller, &before[i], string(ruleAction), rows[i].BusinessDate.Time, gateToday, facts, true); err != nil {
			return nil, err
		}
	}
	if err := edit(rows); err != nil {
		return nil, err
	}
	after, err := views(ctx, env, rows)
	if err != nil {
		return nil, err
	}
	for i, row := range rows {
		if err := audit.Record(ctx, env, action, audit.OrderTarget(row.ID, row.CustomerID), before[i], after[i]); err != nil {
			return nil, err
		}
	}
	return after, nil
}

func checkOrderState(row dbgen.Order, requiredStatus string) error {
	if row.Status == "merged" {
		return ops.Rule("单已合并，请在合并后的单上操作")
	}
	if row.Status == "voided" {
		return ops.Rule("单已撤")
	}
	if row.Status == "paid" && requiredStatus != "paid" {
		return ops.Rule("单已结账")
	}
	if row.Status != requiredStatus {
		if requiredStatus == "paid" {
			return ops.Rule("只能撤已结账的单")
		}
		// rule-untested: orders.status CHECK 仅有 open、paid、merged、voided；requiredStatus 仅为 open 或 paid，其他状态已在上方拒绝
		return ops.Rule("单当前状态不允许操作")
	}
	return nil
}

func checkOrderChange(ctx context.Context, env ops.Env, order dbgen.Order, now time.Time) error {
	if err := postingguard.Guard(ctx, env.Q, env.Caller.StoreID, order.BusinessDate.Time, postingguard.OrderEdit); err != nil {
		return err
	}
	return checkEdit(ctx, env, order, now)
}

func checkEdit(ctx context.Context, env ops.Env, order dbgen.Order, now time.Time) error {
	if env.Grant.WindowDays == nil {
		return checkEditScope(ctx, env, order)
	}
	today, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, now)
	if err != nil {
		return err
	}
	return checkEditAt(ctx, env, order, today)
}

// checkEditAt 用调用方已算出的营业日检查改单时间窗口和本人范围。
func checkEditAt(ctx context.Context, env ops.Env, order dbgen.Order, today time.Time) error {
	if env.Grant.WindowDays != nil && order.BusinessDate.Time.Before(today.AddDate(0, 0, -*env.Grant.WindowDays)) {
		return ops.ErrForbidden
	}
	return checkEditScope(ctx, env, order)
}

func checkEditScope(ctx context.Context, env ops.Env, order dbgen.Order) error {
	if env.Grant.Scope == ops.ScopeSelf {
		involved, err := env.Q.OrderInvolvesStaff(ctx, dbgen.OrderInvolvesStaffParams{StoreID: env.Caller.StoreID, ID: order.ID, StaffID: env.Caller.StaffID})
		if err != nil {
			return err
		}
		if !involved {
			return ops.ErrForbidden
		}
	}
	return nil
}

func changeOne(ctx context.Context, env ops.Env, action string, id uuid.UUID, edit func(*dbgen.Order) error) (*Order, error) {
	after, err := change(ctx, env, action, "open", []uuid.UUID{id}, func(rows []dbgen.Order) error { return edit(&rows[0]) }, env.Now)
	if err != nil {
		return nil, err
	}
	return &after[0], nil
}

// ChangeOpenOrder 在单锁和调用者的开单权限限制下修改一张挂单，供团购关联与取消关联复用。
func ChangeOpenOrder(ctx context.Context, env ops.Env, action string, id uuid.UUID, edit func(*dbgen.Order) error) (*Order, error) {
	return changeOne(ctx, env, action, id, edit)
}

// changeItem 在单锁和权限检查之后读取项目行，拒绝修改已去掉的行。
func changeItem(ctx context.Context, env ops.Env, action string, orderID, itemID uuid.UUID, edit func(dbgen.Order, dbgen.OrderItem) error) (*Order, error) {
	return changeOne(ctx, env, action, orderID, func(row *dbgen.Order) error {
		item, err := env.Q.GetOrderItem(ctx, dbgen.GetOrderItemParams{StoreID: env.Caller.StoreID, OrderID: row.ID, ID: itemID})
		if err != nil {
			return ops.RowError(err)
		}
		if item.RemovedAt.Valid {
			return ops.Rule("项目已去掉")
		}
		return edit(*row, item)
	})
}

// changeRemovedItem 在单锁和权限检查之后读取一条已去掉的项目行，供撤销去掉复用。
func changeRemovedItem(ctx context.Context, env ops.Env, action string, orderID, itemID uuid.UUID, edit func(dbgen.Order, dbgen.OrderItem) error) (*Order, error) {
	return changeOne(ctx, env, action, orderID, func(row *dbgen.Order) error {
		item, err := env.Q.GetOrderItem(ctx, dbgen.GetOrderItemParams{StoreID: env.Caller.StoreID, OrderID: row.ID, ID: itemID})
		if err != nil {
			return ops.RowError(err)
		}
		if !item.RemovedAt.Valid {
			return ops.Rule("项目还在单上")
		}
		return edit(*row, item)
	})
}
