package orders

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/payments"
	"github.com/wzhlinhai/salon/backend/internal/performance"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/postingguard"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func registerVoid(r *ops.Registry) {
	registerVoidWindow(r)
	ops.Register(r, ops.Operation[VoidOrderInput, Order]{Name: "void_order", Summary: "撤已结账的单并退回卡余额、次数和红包", Kind: ops.Write, Permission: perm.OrderVoid, AI: ops.AIDraft, HighRisk: true, Preview: previewVoidOrder, Compaction: ops.CompactionMeta{Entity: "order", Invalidates: []string{"order_id", "id"}}, Handle: voidOrder})
}

func voidOrder(ctx context.Context, env ops.Env, in *VoidOrderInput) (*Order, error) {
	now := env.Now
	reason, err := checkVoidRequest(ctx, env, in.Reason)
	if err != nil {
		return nil, err
	}

	after, err := change(ctx, env, "void_order", "paid", []uuid.UUID{in.OrderID}, func(rows []dbgen.Order) error {
		row := &rows[0]
		day, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, now)
		if err != nil {
			return err
		}
		if err := checkNoRefundAftersale(ctx, env, row.ID); err != nil {
			return err
		}
		// 拿单行锁前请求可能还在上月，写冲回前按锁后重读的营业日保护已锁的工资月（撤单不查封账，只查锁月）。
		if err := postingguard.Guard(ctx, env.Q, env.Caller.StoreID, day, postingguard.VoidOrder); err != nil {
			return err
		}
		reversal, err := env.Q.CreateOrderVoid(ctx, dbgen.CreateOrderVoidParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, OrderID: row.ID, Reason: reason, BusinessDate: pgtype.Date{Time: day, Valid: true}, VoidedBy: env.Caller.StaffID})
		if err != nil {
			return err
		}
		if err := payments.Reverse(ctx, env, row.ID, reversal.ID, day); err != nil {
			return err
		}
		if err := performance.ReverseOrder(ctx, env, row.ID, reversal.ID, day); err != nil {
			return err
		}
		if err := env.Q.UpdateOrderStatus(ctx, dbgen.UpdateOrderStatusParams{StoreID: env.Caller.StoreID, ID: row.ID, Status: "voided"}); err != nil {
			return err
		}
		row.Status = "voided"
		return nil
	}, now)
	if err != nil {
		return nil, err
	}
	return &after[0], nil
}

// checkVoidRequest 检查撤单原因和撤单授权窗口，执行和预览共用；返回去掉首尾空白的原因。
func checkVoidRequest(ctx context.Context, env ops.Env, rawReason string) (string, error) {
	reason := strings.TrimSpace(rawReason)
	if reason == "" || len([]rune(reason)) > 200 {
		return "", ops.Rule("请填写不超过200字的撤单原因")
	}
	minutes, err := voidWindowMinutes(ctx, env, env.Now)
	if err != nil {
		return "", err
	}
	if minutes > 0 {
		allowed, err := env.Q.HasVoidWindow(ctx, dbgen.HasVoidWindowParams{StoreID: env.Caller.StoreID, StaffID: env.Caller.StaffID, Now: pgtype.Timestamptz{Time: env.Now, Valid: true}})
		if err != nil {
			return "", err
		}
		if !allowed {
			return "", ops.Rule("请先输入登录密码开启撤单授权窗口")
		}
	}
	return reason, nil
}

func checkNoRefundAftersale(ctx context.Context, env ops.Env, orderID uuid.UUID) error {
	refunded, err := env.Q.HasApprovedRefundAftersale(ctx, dbgen.HasApprovedRefundAftersaleParams{StoreID: env.Caller.StoreID, OrderID: orderID})
	if err != nil {
		return err
	}
	if refunded {
		return ops.Rule("有已生效的退款售后单，不能撤单")
	}
	return nil
}
