package orders

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/closingguard"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// attachOrderActions 为单据读取结果附上调用者级动作结论。批量查询都已按订单 ID 取数，
// 所以列表的查询数不随行数增长；日志和写操作的快照仍是不带 Actions 的 Order。
func attachOrderActions(ctx context.Context, env ops.Env, out []Order) error {
	if len(out) == 0 {
		return nil
	}
	today, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return err
	}
	sealed, err := closingguard.SealedThrough(ctx, env.Q, env.Caller.StoreID)
	if err != nil {
		return err
	}
	ids := make([]uuid.UUID, len(out))
	for i := range out {
		ids[i] = out[i].ID
	}
	blocking := map[uuid.UUID]bool{}
	rows, err := env.Q.OrdersWithBlockingAftersale(ctx, dbgen.OrdersWithBlockingAftersaleParams{StoreID: env.Caller.StoreID, OrderIds: ids})
	if err != nil {
		return err
	}
	for _, id := range rows {
		blocking[id] = true
	}
	refunded := map[uuid.UUID]bool{}
	rows, err = env.Q.OrdersWithApprovedRefundAftersale(ctx, dbgen.OrdersWithApprovedRefundAftersaleParams{StoreID: env.Caller.StoreID, OrderIds: ids})
	if err != nil {
		return err
	}
	for _, id := range rows {
		refunded[id] = true
	}
	for i := range out {
		actions := actionsFor(&out[i], env.Caller, today, sealed, blocking[out[i].ID], refunded[out[i].ID])
		out[i].Actions = &actions
	}
	return nil
}

// actionsFor 与写操作共用权限、窗口、本人范围、封账和售后规则，给前端一份可执行结论。
func actionsFor(o *Order, caller ops.Caller, today time.Time, sealed *time.Time, blockingAftersale, approvedRefund bool) OrderActions {
	var out OrderActions
	todayText := today.Format(settings.DateLayout)
	sealedText := ""
	if sealed != nil {
		sealedText = sealed.Format(settings.DateLayout)
	}
	allowed := func(permission ops.Permission, closingDate string) bool {
		grant, ok := caller.Permissions[permission]
		if !ok {
			return false
		}
		if grant.WindowDays != nil {
			cutoff := today.AddDate(0, 0, -*grant.WindowDays).Format(settings.DateLayout)
			if o.BusinessDate < cutoff {
				return false
			}
		}
		if grant.Scope == ops.ScopeSelf && !orderInvolvesStaff(o, caller.StaffID) {
			return false
		}
		return sealedText == "" || closingDate > sealedText
	}
	switch o.Status {
	case "open":
		out.AddItem = allowed(perm.OrderCreate, o.BusinessDate)
		out.Edit = allowed(perm.OrderEdit, o.BusinessDate)
		out.Reprice = allowed(perm.OrderReprice, o.BusinessDate)
	case "paid":
		// 已结单改人的冲回与改记落在今天，所以封账检查看今天，不是原单日。
		out.ChangeStaff = allowed(perm.OrderEdit, todayText) && !blockingAftersale
		out.Void = allowed(perm.OrderVoid, o.BusinessDate) && !approvedRefund
	}
	return out
}

// orderInvolvesStaff 与写操作的 OrderInvolvesStaff 查询同义：开单人或在任一项目岗位（含已去掉行）出现的人。
func orderInvolvesStaff(o *Order, staffID uuid.UUID) bool {
	if o.OpenedBy == staffID {
		return true
	}
	for _, item := range o.Items {
		for _, p := range item.Positions {
			if p.StaffID != nil && *p.StaffID == staffID {
				return true
			}
		}
	}
	return false
}
