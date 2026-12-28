package redpackets

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/wzhlinhai/salon/backend/internal/audit"
	"github.com/wzhlinhai/salon/backend/internal/customers"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/performance"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/postingguard"
	"github.com/wzhlinhai/salon/backend/internal/salepayments"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

// Register 声明红包发放、撤回及列表操作。
func Register(r *ops.Registry) {
	ops.Register(r, ops.Operation[IssueRedPacketInput, RedPacket]{Name: "issue_red_packet", Summary: "卖或送红包给顾客", Kind: ops.Write, Permission: perm.CardSell, AI: ops.AIDraft, HighRisk: true, Preview: previewIssueRedPacket, Compaction: ops.CompactionMeta{Entity: "red_packet"}, Handle: issueRedPacket})
	ops.Register(r, ops.Operation[RevokeRedPacketInput, RedPacket]{Name: "revoke_red_packet", Summary: "撤回未用的红包", Kind: ops.Write, Permission: perm.CardAdjust, AI: ops.AIDraft, HighRisk: true, Preview: previewRevokeRedPacket, Compaction: ops.CompactionMeta{Entity: "red_packet", Invalidates: []string{"red_packet_id", "id"}}, Handle: revokeRedPacket})
	ops.Register(r, ops.Operation[ListCustomerRedPacketsInput, RedPacketList]{Name: "list_customer_red_packets", Summary: "查看顾客红包", Kind: ops.Read, Permission: perm.CustomerView, AI: ops.AIDirect, Handle: listCustomerRedPackets})
}

// checkIssue 做发放前所有只看参数和营业日的校验，返回营业日和到期日；执行和预览共用。
func checkIssue(ctx context.Context, env ops.Env, in *IssueRedPacketInput) (day, expires time.Time, err error) {
	now := env.Now
	if in.FaceValue.Cmp(money.Amount{}) <= 0 {
		return day, expires, ops.Rule("面额须大于零")
	}
	var expected money.Total
	switch in.Kind {
	case "sold":
		if in.Price == nil || in.Price.Cmp(money.Amount{}) <= 0 {
			return day, expires, ops.Rule("卖红包须填写大于零的售价")
		}
		expected = (money.Total{}).AddProduct(*in.Price, 1)
	case "gift":
		if in.Price != nil || len(in.SalesStaffIDs) > 0 {
			return day, expires, ops.Rule("送红包不能填写售价或业绩归属人")
		}
	default:
		// rule-untested: IssueRedPacketInput.Kind 的 schema enum 在调用前拒绝 sold、gift 以外的值
		return day, expires, ops.Rule("红包种类无效")
	}
	if err := salepayments.Validate(in.Payments, expected); err != nil {
		return day, expires, err
	}
	day, err = settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, now)
	if err != nil {
		return day, expires, err
	}
	expires, err = time.Parse(time.DateOnly, in.ExpiresOn)
	if err != nil {
		// rule-untested: IssueRedPacketInput.ExpiresOn 的 schema format=date 在调用前用 time.DateOnly 校验
		return day, expires, ops.Rule("有效期无效")
	}
	if expires.Format(time.DateOnly) < day.Format(time.DateOnly) {
		return day, expires, ops.Rule("有效期不能早于今天")
	}
	return day, expires, nil
}

func issueRedPacket(ctx context.Context, env ops.Env, in *IssueRedPacketInput) (*RedPacket, error) {
	day, expires, err := checkIssue(ctx, env, in)
	if err != nil {
		return nil, err
	}
	// 营业日取自 env.Now；等待顾客/员工行锁前先拿共享封账和锁月护栏，等待后再写时不会落进已封账或已锁月的日子。
	// 卖红包有收款和业绩入账，查锁月；送红包不写工资口径，只查封账（见 postingguard kinds 表）。
	kind := postingguard.RedPacketGift
	if in.Kind == "sold" {
		kind = postingguard.RedPacketSold
	}
	if err := postingguard.Guard(ctx, env.Q, env.Caller.StoreID, day, kind); err != nil {
		return nil, err
	}
	// 发放先共享锁顾客再共享锁员工；不在持有红包锁后回锁顾客。
	if _, err := customers.LockReference(ctx, env, in.CustomerID); err != nil {
		return nil, ops.RowError(err)
	}
	if in.Kind == "sold" {
		if err := staff.LockSalesStaff(ctx, env, in.SalesStaffIDs); err != nil {
			return nil, err
		}
	}
	row, err := env.Q.CreateRedPacket(ctx, dbgen.CreateRedPacketParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, CustomerID: in.CustomerID, Kind: in.Kind, FaceValue: in.FaceValue, Price: in.Price, ExpiresOn: pgtype.Date{Time: expires, Valid: true}, BusinessDate: pgtype.Date{Time: day, Valid: true}, IssuedBy: env.Caller.StaffID})
	if err != nil {
		return nil, err
	}
	for _, id := range in.SalesStaffIDs {
		if err := env.Q.AddRedPacketSales(ctx, dbgen.AddRedPacketSalesParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, RedPacketID: row.ID, StaffID: id}); err != nil {
			return nil, err
		}
	}
	if row.Kind == "sold" {
		if err := performance.RecordSale(ctx, env, performance.Sale{Method: "red_packet_sold", Value: (money.Total{}).AddProduct(*row.Price, 1), StaffIDs: in.SalesStaffIDs, BusinessDate: row.BusinessDate.Time, RedPacketID: &row.ID, Purchase: "repeat"}); err != nil {
			return nil, err
		}
	}
	if err := salepayments.WriteRedPacket(ctx, env, row, in.Payments); err != nil {
		return nil, err
	}
	out, err := view(ctx, env, row, day)
	if err != nil {
		return nil, err
	}
	if err := audit.Record(ctx, env, "issue_red_packet", audit.RedPacketTarget(row.ID, row.CustomerID), nil, out); err != nil {
		return nil, err
	}
	return out, nil
}

// checkRevokeReason 校验并整理撤回原因。
func checkRevokeReason(raw string) (string, error) {
	reason := strings.TrimSpace(raw)
	if reason == "" || len([]rune(reason)) > 200 {
		return "", ops.Rule("请填写不超过200字的撤回原因")
	}
	return reason, nil
}

// checkRevocable 检查红包能不能撤回；执行和预览共用。
func checkRevocable(ctx context.Context, env ops.Env, row dbgen.RedPacket) error {
	if err := customers.CheckViewable(ctx, env, row.CustomerID); err != nil {
		return err
	}
	if row.OrderPaymentID != nil {
		return ops.Rule("红包已用，不能撤回")
	}
	if row.RevokedAt.Valid {
		return ops.Rule("红包已撤回")
	}
	return nil
}

func revokeRedPacket(ctx context.Context, env ops.Env, in *RevokeRedPacketInput) (*RedPacket, error) {
	reason, err := checkRevokeReason(in.Reason)
	if err != nil {
		return nil, err
	}
	row, err := env.Q.LockRedPacket(ctx, dbgen.LockRedPacketParams{StoreID: env.Caller.StoreID, ID: in.RedPacketID})
	if err != nil {
		return nil, ops.RowError(err)
	}
	if err := checkRevocable(ctx, env, row); err != nil {
		return nil, err
	}
	day, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return nil, err
	}
	before, err := view(ctx, env, row, day)
	if err != nil {
		return nil, err
	}
	row, err = env.Q.UpdateRedPacket(ctx, dbgen.UpdateRedPacketParams{ID: row.ID, RevokedBy: &env.Caller.StaffID, RevokeReason: &reason})
	if err != nil {
		return nil, err
	}
	out, err := view(ctx, env, row, day)
	if err != nil {
		return nil, err
	}
	if err := audit.Record(ctx, env, "revoke_red_packet", audit.RedPacketTarget(row.ID, row.CustomerID), before, out); err != nil {
		return nil, err
	}
	return out, nil
}

func listCustomerRedPackets(ctx context.Context, env ops.Env, in *ListCustomerRedPacketsInput) (*RedPacketList, error) {
	if err := customers.CheckViewable(ctx, env, in.CustomerID); err != nil {
		return nil, err
	}
	day, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return nil, err
	}
	rows, err := env.Q.ListCustomerRedPackets(ctx, dbgen.ListCustomerRedPacketsParams{StoreID: env.Caller.StoreID, CustomerID: in.CustomerID})
	if err != nil {
		return nil, err
	}
	items, err := views(ctx, env, rows, day)
	if err != nil {
		return nil, err
	}
	return &RedPacketList{Items: items}, nil
}

func view(ctx context.Context, env ops.Env, row dbgen.RedPacket, day time.Time) (*RedPacket, error) {
	items, err := views(ctx, env, []dbgen.RedPacket{row}, day)
	if err != nil {
		return nil, err
	}
	return &items[0], nil
}

func views(ctx context.Context, env ops.Env, rows []dbgen.RedPacket, day time.Time) ([]RedPacket, error) {
	ids := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	sales, err := env.Q.ListRedPacketSales(ctx, dbgen.ListRedPacketSalesParams{StoreID: env.Caller.StoreID, RedPacketIds: ids})
	if err != nil {
		return nil, err
	}
	bySales := map[uuid.UUID][]RedPacketSalesStaff{}
	for _, s := range sales {
		bySales[s.RedPacketID] = append(bySales[s.RedPacketID], RedPacketSalesStaff{ID: s.ID, Name: s.Name})
	}
	payments, err := env.Q.ListRedPacketPayments(ctx, dbgen.ListRedPacketPaymentsParams{StoreID: env.Caller.StoreID, RedPacketIds: ids})
	if err != nil {
		return nil, err
	}
	byPayment := map[uuid.UUID]dbgen.ListRedPacketPaymentsRow{}
	for _, p := range payments {
		byPayment[p.RedPacketID] = p
	}
	items := make([]RedPacket, 0, len(rows))
	for _, row := range rows {
		staff := bySales[row.ID]
		if staff == nil {
			staff = []RedPacketSalesStaff{}
		}
		out := RedPacket{ID: row.ID, Kind: row.Kind, FaceValue: row.FaceValue, Price: row.Price, SalesStaff: staff, ExpiresOn: row.ExpiresOn.Time.Format(time.DateOnly), BusinessDate: row.BusinessDate.Time.Format(time.DateOnly), IssuedBy: row.IssuedBy, At: row.At.Time, Status: "available", RevokeReason: row.RevokeReason, RevokedBy: row.RevokedBy}
		if row.OrderPaymentID != nil {
			p := byPayment[row.ID]
			out.Status = "used"
			out.OrderID = &p.OrderID
			out.UsedAmount = &p.Amount
		} else if row.RevokedAt.Valid {
			out.Status = "revoked"
			out.RevokedAt = &row.RevokedAt.Time
		} else if row.ExpiresOn.Time.Format(time.DateOnly) < day.Format(time.DateOnly) {
			out.Status = "expired"
		}
		items = append(items, out)
	}
	return items, nil
}

// LockPayments 在调用者门店按 UUID 一起锁住本次结账的全部红包。
func LockPayments(ctx context.Context, env ops.Env, ids []uuid.UUID) (map[uuid.UUID]dbgen.RedPacket, error) {
	ordered := slices.Clone(ids)
	slices.SortFunc(ordered, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	out := map[uuid.UUID]dbgen.RedPacket{}
	for _, id := range slices.Compact(ordered) {
		row, err := env.Q.LockRedPacket(ctx, dbgen.LockRedPacketParams{StoreID: env.Caller.StoreID, ID: id})
		if err != nil {
			return nil, ops.RowError(err)
		}
		out[id] = row
	}
	return out, nil
}

// PeekPayments 与 LockPayments 读同样的红包，但不加锁，供只读事务里的草稿预览使用。
func PeekPayments(ctx context.Context, env ops.Env, ids []uuid.UUID) (map[uuid.UUID]dbgen.RedPacket, error) {
	out := map[uuid.UUID]dbgen.RedPacket{}
	ordered := slices.Clone(ids)
	slices.SortFunc(ordered, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	for _, id := range slices.Compact(ordered) {
		row, err := env.Q.GetRedPacket(ctx, dbgen.GetRedPacketParams{StoreID: env.Caller.StoreID, ID: id})
		if err != nil {
			return nil, ops.RowError(err)
		}
		out[id] = row
	}
	return out, nil
}

// CheckUsable 在持锁后检查红包归属、查看范围和营业日可用状态。
func CheckUsable(ctx context.Context, env ops.Env, row dbgen.RedPacket, customerID uuid.UUID, day time.Time) error {
	if err := customers.CheckViewable(ctx, env, row.CustomerID); err != nil {
		return err
	}
	if row.CustomerID != customerID {
		return ops.Rule("只能用这位顾客自己的红包")
	}
	if row.OrderPaymentID != nil {
		return ops.Rule("红包已用")
	}
	if row.RevokedAt.Valid {
		return ops.Rule("红包已撤回")
	}
	if row.ExpiresOn.Time.Format(time.DateOnly) < day.Format(time.DateOnly) {
		return ops.Rule("红包已过期")
	}
	return nil
}

// MarkUsed 在持锁事务中用掉红包、关联支付并记录改前改后日志。
func MarkUsed(ctx context.Context, env ops.Env, row dbgen.RedPacket, paymentID uuid.UUID, day time.Time) error {
	before, err := view(ctx, env, row, day)
	if err != nil {
		return err
	}
	if _, err := env.Q.UpdateRedPacket(ctx, dbgen.UpdateRedPacketParams{ID: row.ID, SetPayment: true, OrderPaymentID: &paymentID}); err != nil {
		return err
	}
	row.OrderPaymentID = &paymentID
	after, err := view(ctx, env, row, day)
	if err != nil {
		return err
	}
	return audit.Record(ctx, env, "checkout_orders", audit.RedPacketTarget(row.ID, row.CustomerID), before, after)
}

// Restore 在已持红包锁的事务中退回支付并记录改前改后日志。
func Restore(ctx context.Context, env ops.Env, row dbgen.RedPacket, day time.Time) error {
	before, err := view(ctx, env, row, day)
	if err != nil {
		return err
	}
	if _, err := env.Q.UpdateRedPacket(ctx, dbgen.UpdateRedPacketParams{ID: row.ID, SetPayment: true}); err != nil {
		return err
	}
	row.OrderPaymentID = nil
	after, err := view(ctx, env, row, day)
	if err != nil {
		return err
	}
	return audit.Record(ctx, env, "void_order", audit.RedPacketTarget(row.ID, row.CustomerID), before, after)
}
