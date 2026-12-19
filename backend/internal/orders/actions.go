package orders

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/postingguard"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// OrderAction 是一张单上的一个修改动作；OrderActions 的五个布尔字段各自对应一个。
type OrderAction string

const (
	ActionAddItem     OrderAction = "add_item"
	ActionEdit        OrderAction = "edit"
	ActionReprice     OrderAction = "reprice"
	ActionChangeStaff OrderAction = "change_staff"
	ActionVoid        OrderAction = "void"
)

// actionRule 描述一个单据修改动作放行要看什么：权限、营业日窗口与本人范围、封账/锁月、售后状态、单据状态。
// 权限和 Grant.WindowDays/Scope 由通用调用者校验（CanOrder 同一份）；这里声明写操作与 actionsFor 共用的规则。
type actionRule struct {
	permission ops.Permission
	// todayGate 为真时封账/锁月看「今天」（已结账单改人冲回记在当前营业日）；否则看单据自己的营业日。
	todayGate bool
	// status 是动作要求的单据状态（open / paid）；其它状态按钮一律 false。
	status string
	// blocks 是该动作被什么售后状态挡住。
	blockingAftersale  bool // pending/approved 任一售后挡住
	approvedRefundOnly bool // 只有已批退款售后挡住
}

// actionRules 是每个单据修改动作的唯一规则表（#723）。写操作和单据读取的 OrderActions 都调 orderActionAllow，不再各写一份。
var actionRules = map[OrderAction]actionRule{
	ActionAddItem:     {permission: perm.OrderCreate, status: "open"},
	ActionEdit:        {permission: perm.OrderEdit, status: "open"},
	ActionReprice:     {permission: perm.OrderReprice, status: "open"},
	ActionChangeStaff: {permission: perm.OrderEdit, status: "paid", todayGate: true, blockingAftersale: true},
	ActionVoid:        {permission: perm.OrderVoid, status: "paid", approvedRefundOnly: true},
}

// actionFacts 是一次判定要用的已查好的事实（列表批量查一次后传给每张单，不在循环里查库）。
//   - BlockingAftersale / ApprovedRefund：售后批量查询结果；
//   - SealedThrough：一次读到的门店封账日（按单营业日判断只查封账的闸门，用 postingguard.CheckClosing）；
//   - TodayGateErr：按今天查一次的 postingguard.Check(PaidStaffEdit)（改人动作：今天的封账+锁月）。
type actionFacts struct {
	BlockingAftersale bool
	ApprovedRefund    bool
	SealedThrough     *time.Time
	TodayGateErr      error
}

// orderActionAllow 是「这个调用者现在能不能对这张单做这个动作」的唯一判定：权限、营业日窗口、本人范围、
// 封账/锁月（postingguard 预览模式，不加锁）、售后状态和单据状态都按 actionRules。写操作和 actionsFor 都调它。
// 写操作另有业务参数校验（如撤单原因、改人值没变）与行锁后的复查；这里的判断用于一致的放行/拒绝（封账/锁月分别返回原错误文字）。
func orderActionAllow(ctx context.Context, q *dbgen.Queries, caller ops.Caller, o *Order, status string, businessDate time.Time, today time.Time, facts actionFacts, lock bool) error {
	rule, ok := actionRules[OrderAction(status)]
	if !ok {
		return ops.ErrForbidden
	}
	if o == nil || o.Status != rule.status {
		return ops.ErrForbidden
	}
	grant, has := caller.Permissions[rule.permission]
	if !has {
		return ops.ErrForbidden
	}
	// lock=true（写操作）在事务里用 postingguard.Guard 按闸门表取锁复查；lock=false（读取/预览）用 postingguard
	// 的预览规则：改人用按今天预查一次的 facts.TodayGateErr（Check PaidStaffEdit），其余动作按单营业日用一次读到的封账日
	// 与 CheckClosing 纯函数判定。二者都不在逐单循环里查库，规则/错误文字仍只在 postingguard 一处。
	var gateErr error
	if lock {
		gateDay := businessDate
		kind := postingguard.OrderEdit
		if rule.todayGate {
			gateDay = today
			kind = postingguard.PaidStaffEdit
		}
		gateErr = postingguard.Guard(ctx, q, caller.StoreID, gateDay, kind)
	} else if rule.todayGate {
		gateErr = facts.TodayGateErr
	} else {
		gateErr = postingguard.CheckClosing(facts.SealedThrough, businessDate)
	}
	if gateErr != nil {
		return gateErr
	}
	// 时间窗口：权限的 WindowDays 相对今天（与旧 actionsFor/写操作一致）；本人范围：开单人或任一岗位（含已去掉行）有本人。
	if grant.WindowDays != nil && businessDate.Before(today.AddDate(0, 0, -*grant.WindowDays)) {
		return ops.ErrForbidden
	}
	if grant.Scope == ops.ScopeSelf && !orderInvolvesStaff(o, caller.StaffID) {
		return ops.ErrForbidden
	}
	if rule.blockingAftersale && facts.BlockingAftersale {
		return ops.Rule("这张单有售后单，不能再改做的人")
	}
	if rule.approvedRefundOnly && facts.ApprovedRefund {
		return ops.Rule("有已生效的退款售后单，不能撤单")
	}
	return nil
}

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
	// 一次批量读取：封账日只读一次；改人的「今天」闸门（封账+锁月）只 Check 一次。逐单判定只用这些已查好的事实，
	// 不同营业日/行数不再增加查询（#723 决定 3）。
	sealed, err := postingguard.SealedThrough(ctx, env.Q, env.Caller.StoreID)
	if err != nil {
		return err
	}
	todayGateErr := postingguard.Check(ctx, env.Q, env.Caller.StoreID, today, postingguard.PaidStaffEdit)
	for i := range out {
		o := &out[i]
		day, err := time.Parse(settings.DateLayout, o.BusinessDate)
		if err != nil {
			return err
		}
		// 单据自己的营业日重新以门店时区解析（BusinessDate 是日期字符串）。
		day = day.In(settings.Location)
		facts := actionFacts{BlockingAftersale: blocking[o.ID], ApprovedRefund: refunded[o.ID], SealedThrough: sealed, TodayGateErr: todayGateErr}
		allowed := func(action OrderAction) bool {
			return orderActionAllow(ctx, env.Q, env.Caller, o, string(action), day, today, facts, false) == nil
		}
		out[i].Actions = &OrderActions{
			AddItem:     allowed(ActionAddItem),
			Edit:        allowed(ActionEdit),
			Reprice:     allowed(ActionReprice),
			ChangeStaff: allowed(ActionChangeStaff),
			Void:        allowed(ActionVoid),
		}
	}
	return nil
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

// orderActionForWrite 把单据写操作名映射到单据动作表的动作；合并与团购券关联不是页面上的单据修改按钮，不映射（沿用原规则）。
func orderActionForWrite(op string) (OrderAction, bool) {
	switch op {
	case "add_order_item":
		return ActionAddItem, true
	case "remove_order_item", "restore_order_item", "set_order_item_staff":
		return ActionEdit, true
	case "reprice_order_item":
		return ActionReprice, true
	case "set_paid_item_staff", "set_paid_items_staff":
		return ActionChangeStaff, true
	case "void_order":
		return ActionVoid, true
	default:
		return "", false
	}
}
