package orders

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/audit"
	"github.com/wzhlinhai/salon/backend/internal/booking"
	"github.com/wzhlinhai/salon/backend/internal/catalog"
	"github.com/wzhlinhai/salon/backend/internal/customers"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/performance"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/postingguard"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

// Register 声明开单、项目行修改和挂单读操作。
func Register(r *ops.Registry) {
	registerEdits(r)
	registerMerge(r)
	registerCheckout(r)
	registerPreview(r)
	registerVoid(r)
	registerReceipt(r)
	registerFindOrders(r)
	ops.Register(r, ops.Operation[OpenOrderInput, Order]{Name: "open_order", Summary: "开单并保存规则快照", Kind: ops.Write, Permission: perm.OrderCreate, AI: ops.AIDraft, HighRisk: true, Preview: previewOpenOrder, Compaction: ops.CompactionMeta{Entity: "order"}, Handle: openOrder})
	ops.Register(r, ops.Operation[OpenAppointmentOrderInput, Order]{Name: "open_appointment_order", Summary: "预约到店开单：开单并完成、关联同顾客的预约，一起成功或一起失败", Kind: ops.Write, Permission: perm.BookingManage, AlsoRequires: []ops.Permission{perm.OrderCreate}, AI: ops.AINone, Compaction: ops.CompactionMeta{Entity: "order"}, Handle: openAppointmentOrder})
	ops.Register(r, ops.Operation[AddOrderItemInput, Order]{Name: "add_order_item", Summary: "向单添加项目行", Kind: ops.Write, Permission: perm.OrderCreate, AI: ops.AIDraft, HighRisk: true, Preview: previewAddOrderItem, Compaction: ops.CompactionMeta{Entity: "order", MutatesAmount: []string{"order_id"}}, Handle: addOrderItem})
	ops.Register(r, ops.Operation[ListOpenOrdersInput, OrderList]{Name: "list_open_orders", Summary: "列出本店挂单", Kind: ops.Read, Permission: perm.OrderCreate, AI: ops.AIDirect, Handle: listOpenOrders})
	ops.Register(r, ops.Operation[ListOrdersInput, OrderPage]{Name: "list_orders", Summary: "按营业日列出本店已结和已撤的单", Kind: ops.Read, Permission: perm.OrderCreate, AI: ops.AIDirect, Handle: listOrders})
	ops.Register(r, ops.Operation[GetOrderInput, Order]{Name: "get_order", Summary: "查看本店单据", Kind: ops.Read, Permission: perm.OrderCreate, AI: ops.AIDirect, Compaction: ops.CompactionMeta{Entity: "order"}, Handle: getOrderForViewer})
}

// OpenOrder 在调用者事务中按 open_order 的规则开单，供团购核销后开单复用。
func OpenOrder(ctx context.Context, env ops.Env, in *OpenOrderInput) (*Order, error) {
	return openOrder(ctx, env, in)
}

// GetOrder 在调用者事务中读取一张本店单据，供团购开单返回关联后的完整视图。
func GetOrder(ctx context.Context, env ops.Env, in *GetOrderInput) (*Order, error) {
	return getOrder(ctx, env, in)
}

func openOrder(ctx context.Context, env ops.Env, in *OpenOrderInput) (*Order, error) {
	now := env.Now
	backfill := in.PaperDate != nil
	var customerID uuid.UUID
	if in.CustomerID != nil {
		row, err := customers.LockReference(ctx, env, *in.CustomerID)
		if err != nil {
			return nil, ops.RowError(err)
		}
		customerID = row.ID
	}
	// 营业日、规则快照和封账检查都在拿到顾客锁之后重新读取：等待顾客锁期间可能已经跨日并封账。
	var snapshot settings.Snapshot
	var err error
	if backfill {
		snapshot, err = paperSnapshot(ctx, env, *in.PaperDate)
	} else {
		snapshot, err = settings.TakeSnapshot(ctx, env.Q, env.Caller.TenantID, env.Caller.StoreID, now)
		if err == nil {
			err = postingguard.Guard(ctx, env.Q, env.Caller.StoreID, snapshot.BusinessDate, postingguard.OpenOrderCurrent)
		}
	}
	if err != nil {
		return nil, err
	}
	if in.CustomerID == nil {
		id, err := customers.CreateUnidentified(ctx, env, in.Gender)
		if err != nil {
			return nil, err
		}
		customerID = id
	}
	row, err := env.Q.CreateOrder(ctx, dbgen.CreateOrderParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, CustomerID: customerID, Gender: in.Gender, Designated: in.Designated, SettingsSnapshotID: snapshot.ID, BusinessDate: pgtype.Date{Time: snapshot.BusinessDate, Valid: true}, OpenedBy: env.Caller.StaffID, Backfill: backfill, OpenedAt: pgtype.Timestamptz{Time: env.Now, Valid: true}})
	if err != nil {
		return nil, err
	}
	for i, item := range in.Items {
		// 同一次操作的 Now 相同；每个项目多 1 微秒，保证按 added_at 排序仍是加入顺序。
		if err := addItem(ctx, env, row.ID, item, snapshot.Rules, env.Now.Add(time.Duration(i)*time.Microsecond)); err != nil {
			return nil, err
		}
	}
	out, err := view(ctx, env, row)
	if err != nil {
		return nil, err
	}
	if err := audit.Record(ctx, env, "open_order", audit.OrderTarget(row.ID, customerID), nil, out); err != nil {
		return nil, err
	}
	if err := emitBookingClashes(ctx, env, out); err != nil {
		return nil, err
	}
	return out, nil
}

// paperSnapshot 校验补录日期，并取下纸单营业日生效的规则快照。
func paperSnapshot(ctx context.Context, env ops.Env, paperDate string) (settings.Snapshot, error) {
	day, err := backfillDay(ctx, env, paperDate)
	if err != nil {
		return settings.Snapshot{}, err
	}
	return settings.TakeSnapshotForDay(ctx, env.Q, env.Caller.TenantID, env.Caller.StoreID, day)
}

// backfillDay 校验纸单日期并返回营业日，供补录开单和只读预览共用。
func backfillDay(ctx context.Context, env ops.Env, paperDate string) (time.Time, error) {
	day, err := time.Parse(settings.DateLayout, paperDate)
	if err != nil {
		// rule-untested: OpenOrderInput.PaperDate 的 schema format=date 在调用前校验
		return time.Time{}, ops.Rule("补录日期的格式是 YYYY-MM-DD")
	}
	today, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return time.Time{}, err
	}
	if day.After(today) {
		return time.Time{}, ops.Rule("补录日期不能晚于今天")
	}
	todayRules, err := settings.Effective(ctx, env.Q, env.Caller.StoreID, today)
	if err != nil {
		return time.Time{}, err
	}
	days := int(today.Sub(day).Hours() / 24)
	if days > todayRules.BackfillMaxDays() {
		return time.Time{}, ops.Rule("只能补录最近 " + strconv.Itoa(todayRules.BackfillMaxDays()) + " 个营业日的单")
	}
	if err := postingguard.Guard(ctx, env.Q, env.Caller.StoreID, day, postingguard.OpenOrderBackfill); err != nil {
		return time.Time{}, err
	}
	return day, nil
}

func addOrderItem(ctx context.Context, env ops.Env, in *AddOrderItemInput) (*Order, error) {
	out, err := changeOne(ctx, env, "add_order_item", in.OrderID, func(row *dbgen.Order) error {
		rules, err := settings.LoadSnapshot(ctx, env.Q, env.Caller.StoreID, row.SettingsSnapshotID)
		if err != nil {
			return err
		}
		return addItem(ctx, env, row.ID, in.Item, rules, env.Now)
	})
	if err != nil {
		return nil, err
	}
	if err := emitBookingClashes(ctx, env, out); err != nil {
		return nil, err
	}
	return out, nil
}

func addItem(ctx context.Context, env ops.Env, orderID uuid.UUID, in OrderItemInput, rules settings.Rules, addedAt time.Time) error {
	item, err := catalog.LockReference(ctx, env.Q, env.Caller.StoreID, in.ItemID)
	if err != nil {
		return ops.RowError(err)
	}
	positions, err := env.Q.ListItemPositions(ctx, dbgen.ListItemPositionsParams{StoreID: env.Caller.StoreID, ItemIds: []uuid.UUID{item.ID}})
	if err != nil {
		return err
	}
	slots := map[int16]bool{}
	for _, p := range positions {
		slots[p.Slot] = true
	}
	assigned, price, err := catalog.QuoteLine(ctx, env, item.ID, slots, lineStaff(in.Staff), nil, rules)
	if err != nil {
		return err
	}
	categoryRatio := int16(100)
	if item.CategoryID != nil {
		category, err := env.Q.ShareItemCategory(ctx, dbgen.ShareItemCategoryParams{StoreID: env.Caller.StoreID, ID: *item.CategoryID})
		if err != nil {
			return ops.RowError(err)
		}
		categoryRatio = category.PerformanceRatio
	}
	row, err := env.Q.CreateOrderItem(ctx, dbgen.CreateOrderItemParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, OrderID: orderID, ItemID: item.ID, ItemName: item.Name, ItemKind: item.Kind, Price: price.Price, PriceSource: price.Source, LevelID: price.LevelID, AddedBy: env.Caller.StaffID, LaborFeeAmount: item.LaborFeeAmount, LaborFeePercent: item.LaborFeePercent, CategoryID: item.CategoryID, CategoryRatio: categoryRatio, AddedAt: pgtype.Timestamptz{Time: addedAt, Valid: true}})
	if err != nil {
		return err
	}
	for _, p := range positions {
		if err := env.Q.AddOrderItemPosition(ctx, dbgen.AddOrderItemPositionParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, OrderItemID: row.ID, Slot: p.Slot, PositionID: p.PositionID, Required: p.Required, StaffID: assigned[p.Slot], SharePercent: p.SharePercent}); err != nil {
			return err
		}
	}
	return nil
}

func getOrder(ctx context.Context, env ops.Env, in *GetOrderInput) (*Order, error) {
	row, err := env.Q.GetOrder(ctx, dbgen.GetOrderParams{StoreID: env.Caller.StoreID, ID: in.ID})
	if err != nil {
		return nil, ops.RowError(err)
	}
	return view(ctx, env, row)
}

func listOpenOrders(ctx context.Context, env ops.Env, in *ListOpenOrdersInput) (*OrderList, error) {
	rows, err := env.Q.ListOpenOrders(ctx, env.Caller.StoreID)
	if err != nil {
		return nil, err
	}
	out, err := views(ctx, env, rows)
	if err != nil {
		return nil, err
	}
	if in.IncludeActions {
		if err := attachOrderActions(ctx, env, out); err != nil {
			return nil, err
		}
	}
	return &OrderList{Items: out}, nil
}

func listOrders(ctx context.Context, env ops.Env, in *ListOrdersInput) (*OrderPage, error) {
	day := in.BusinessDate
	if day == "" {
		businessDate, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
		if err != nil {
			return nil, err
		}
		day = businessDate.Format(settings.DateLayout)
	}
	date, err := time.Parse(settings.DateLayout, day)
	if err != nil {
		// rule-untested: business_date 的 schema format=date 在调用前校验
		return nil, ops.Rule("营业日的格式是 YYYY-MM-DD")
	}
	limit := in.Limit
	if limit == 0 {
		limit = 50
	}
	var status *string
	if in.Status != "" && in.Status != "all" {
		status = &in.Status
	}
	params := dbgen.CountOrdersByDateParams{StoreID: env.Caller.StoreID, BusinessDate: pgtype.Date{Time: date, Valid: true}, Status: status, CustomerID: in.CustomerID}
	total, err := env.Q.CountOrdersByDate(ctx, params)
	if err != nil {
		return nil, err
	}
	rows, err := env.Q.ListOrdersByDate(ctx, dbgen.ListOrdersByDateParams{StoreID: env.Caller.StoreID, BusinessDate: params.BusinessDate, Status: status, CustomerID: in.CustomerID, RowLimit: limit, RowOffset: in.Offset})
	if err != nil {
		return nil, err
	}
	items, err := views(ctx, env, rows)
	if err != nil {
		return nil, err
	}
	if in.IncludeActions {
		if err := attachOrderActions(ctx, env, items); err != nil {
			return nil, err
		}
	}
	return &OrderPage{Items: items, Total: total}, nil
}

// getOrderForViewer 是 get_order 操作：界面要动作时附带当前调用者的可执行结论。
func getOrderForViewer(ctx context.Context, env ops.Env, in *GetOrderInput) (*Order, error) {
	out, err := getOrder(ctx, env, in)
	if err != nil {
		return nil, err
	}
	if in.IncludeActions {
		items := []Order{*out}
		if err := attachOrderActions(ctx, env, items); err != nil {
			return nil, err
		}
		*out = items[0]
	}
	return out, nil
}

func view(ctx context.Context, env ops.Env, row dbgen.Order) (*Order, error) {
	out, err := views(ctx, env, []dbgen.Order{row})
	if err != nil {
		return nil, err
	}
	return &out[0], nil
}

func views(ctx context.Context, env ops.Env, rows []dbgen.Order) ([]Order, error) {
	ids := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	items, err := env.Q.ListOrderItems(ctx, dbgen.ListOrderItemsParams{StoreID: env.Caller.StoreID, OrderIds: ids})
	if err != nil {
		return nil, err
	}
	payments, err := env.Q.ListOrderPayments(ctx, dbgen.ListOrderPaymentsParams{StoreID: env.Caller.StoreID, OrderIds: ids})
	if err != nil {
		return nil, err
	}
	voids, err := env.Q.ListOrderVoids(ctx, dbgen.ListOrderVoidsParams{StoreID: env.Caller.StoreID, OrderIds: ids})
	if err != nil {
		return nil, err
	}
	staffChanges, err := env.Q.ListOrderStaffChanges(ctx, dbgen.ListOrderStaffChangesParams{StoreID: env.Caller.StoreID, OrderIds: ids})
	if err != nil {
		return nil, err
	}
	redemptions, err := env.Q.ListOrderRedemptions(ctx, dbgen.ListOrderRedemptionsParams{StoreID: env.Caller.StoreID, OrderIds: ids})
	if err != nil {
		return nil, err
	}
	byVoid := map[uuid.UUID]*OrderVoid{}
	for _, v := range voids {
		byVoid[v.OrderID] = &OrderVoid{ID: v.ID, Reason: v.Reason, BusinessDate: v.BusinessDate.Time.Format(time.DateOnly), VoidedBy: v.VoidedBy, At: v.At.Time}
	}
	byStaffChangeOrder := map[uuid.UUID][]OrderStaffChange{}
	for _, c := range staffChanges {
		var before, after []OrderStaffChangeSlot
		if err := json.Unmarshal(c.BeforeStaff, &before); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(c.AfterStaff, &after); err != nil {
			return nil, err
		}
		byStaffChangeOrder[c.OrderID] = append(byStaffChangeOrder[c.OrderID], OrderStaffChange{ID: c.ID, At: c.CreatedAt.Time, By: c.ChangedBy, OrderItemID: c.OrderItemID, Before: before, After: after})
	}
	byPaymentOrder := map[uuid.UUID][]OrderPayment{}
	groupbuyAmount := map[uuid.UUID]money.Amount{}
	for _, p := range payments {
		payment := OrderPayment{RedPacketID: p.RedPacketID, DebtID: p.DebtID, CouponRedemptionID: p.CouponRedemptionID, ID: p.ID, Method: p.Method, Amount: p.Amount}
		if p.Method == "card" {
			payment.Card = &OrderPaymentCard{CardID: *p.CardID, Principal: *p.Principal, Bonus: *p.Bonus}
		}
		if p.Method == "count" {
			payment.Count = &OrderPaymentCount{CardID: *p.CardID, OrderItemID: *p.OrderItemID, ItemID: *p.CountItemID, Paid: p.Paid, Gift: p.Gift}
		}
		if p.CouponRedemptionID != nil {
			groupbuyAmount[*p.CouponRedemptionID] = p.Amount
		}
		byPaymentOrder[p.OrderID] = append(byPaymentOrder[p.OrderID], payment)
	}
	byOrderGroupbuy := map[uuid.UUID][]OrderGroupbuy{}
	for _, r := range redemptions {
		if r.DealID == nil || r.PurchasePrice == nil || r.StorePrice == nil {
			continue
		}
		byOrderGroupbuy[*r.OrderID] = append(byOrderGroupbuy[*r.OrderID], OrderGroupbuy{RedemptionID: r.ID, DealID: *r.DealID, DealName: r.DealName, Platform: r.Platform, PurchasePrice: *r.PurchasePrice, StorePrice: *r.StorePrice, Amount: groupbuyAmount[r.ID]})
	}
	itemIDs := make([]uuid.UUID, len(items))
	for i, row := range items {
		itemIDs[i] = row.ID
	}
	positions, err := env.Q.ListOrderItemPositions(ctx, dbgen.ListOrderItemPositionsParams{StoreID: env.Caller.StoreID, ItemIds: itemIDs})
	if err != nil {
		return nil, err
	}
	byItem := map[uuid.UUID][]dbgen.OrderItemPosition{}
	for _, p := range positions {
		byItem[p.OrderItemID] = append(byItem[p.OrderItemID], p)
	}
	byOrder := map[uuid.UUID][]OrderItem{}
	totals := map[uuid.UUID]money.Total{}
	discounts := map[uuid.UUID]money.Total{}
	nets := map[uuid.UUID]money.Total{}
	for _, i := range items {
		p := positionViews(byItem[i.ID])
		byOrder[i.OrderID] = append(byOrder[i.OrderID], OrderItem{ID: i.ID, ItemID: i.ItemID, ItemName: i.ItemName, ItemKind: i.ItemKind, LaborFeeAmount: i.LaborFeeAmount, LaborFeePercent: i.LaborFeePercent, Price: i.Price, PriceSource: i.PriceSource, CardTypeID: i.CardTypeID, Discount: i.Discount, LevelID: i.LevelID, AddedAt: i.AddedAt.Time, RemovedAt: removedTime(i.RemovedAt), RemovedBy: i.RemovedBy, RepriceReason: i.RepriceReason, CategoryRatio: i.CategoryRatio, Positions: p})
		if !i.RemovedAt.Valid {
			totals[i.OrderID] = totals[i.OrderID].AddProduct(i.Price, 1)
			discounts[i.OrderID] = discounts[i.OrderID].AddProduct(i.Discount, 1)
			net, err := i.Price.Apply(money.Amount{}.Sub(i.Discount))
			if err != nil {
				return nil, err
			}
			nets[i.OrderID] = nets[i.OrderID].AddProduct(net, 1)
		}
	}
	conflicts := map[uuid.UUID][]BookingConflict{}
	openIDs := map[uuid.UUID]bool{}
	for _, r := range rows {
		if r.Status == "open" {
			openIDs[r.ID] = true
		}
	}
	if len(openIDs) > 0 {
		occupancies, err := booking.WalkinOccupancies(ctx, env, nil)
		if err != nil {
			return nil, err
		}
		own := make([]booking.WalkinOccupancy, 0, len(occupancies))
		for _, occ := range occupancies {
			if openIDs[occ.OrderID] {
				own = append(own, occ)
			}
		}
		found, err := booking.WalkinConflicts(ctx, env, own)
		if err != nil {
			return nil, err
		}
		for _, c := range found {
			conflicts[c.OrderID] = append(conflicts[c.OrderID], BookingConflict{
				AppointmentID: c.AppointmentID, Kind: c.Kind, Staff: staff.Ref{ID: c.StaffID, Name: c.StaffName},
				StartsAt: c.StartsAt, EndsAt: c.EndsAt, CustomerID: c.CustomerID, OccupiedUntil: c.OccupiedUntil,
			})
		}
	}
	out := make([]Order, 0, len(rows))
	for _, r := range rows {
		items := byOrder[r.ID]
		if items == nil {
			items = []OrderItem{}
		}
		ps := byPaymentOrder[r.ID]
		if ps == nil {
			ps = []OrderPayment{}
		}
		gb := byOrderGroupbuy[r.ID]
		if gb == nil {
			gb = []OrderGroupbuy{}
		}
		bc := conflicts[r.ID]
		if bc == nil {
			bc = []BookingConflict{}
		}
		changes := byStaffChangeOrder[r.ID]
		if changes == nil {
			changes = []OrderStaffChange{}
		}
		out = append(out, Order{Void: byVoid[r.ID], CheckoutID: r.CheckoutID, Payments: ps, Groupbuy: gb, ID: r.ID, CustomerID: r.CustomerID, Gender: r.Gender, Designated: r.Designated, Status: r.Status, MergedInto: r.MergedInto, BusinessDate: r.BusinessDate.Time.Format(time.DateOnly), Backfill: r.Backfill, OpenedBy: r.OpenedBy, OpenedAt: r.OpenedAt.Time, Items: items, StaffChanges: changes, BookingConflicts: bc, Receivable: totals[r.ID], Discount: discounts[r.ID], Net: nets[r.ID]})
	}
	return out, nil
}

// performanceLines 按有效项目行组装结账和改人重算共用的业绩输入。
func performanceLines(order Order) []performance.Line {
	out := []performance.Line{}
	for _, line := range order.Items {
		if line.RemovedAt != nil {
			continue
		}
		net, _ := line.Price.Apply(money.Amount{}.Sub(line.Discount))
		slots := make([]performance.Slot, 0, len(line.Positions))
		for _, p := range line.Positions {
			slots = append(slots, performance.Slot{Slot: p.Slot, PositionID: p.PositionID, StaffID: p.StaffID, SharePercent: p.SharePercent})
		}
		categoryRatio := line.CategoryRatio
		out = append(out, performance.Line{OrderItemID: line.ID, Net: net, Price: line.Price, LaborFeeAmount: line.LaborFeeAmount, LaborFeePercent: line.LaborFeePercent, CategoryRatio: &categoryRatio, Slots: slots})
	}
	return out
}

// positionViews 把数据库里的岗位行转换成单据视图里的岗位。
func positionViews(positions []dbgen.OrderItemPosition) []OrderItemPosition {
	out := make([]OrderItemPosition, len(positions))
	for i, p := range positions {
		out[i] = OrderItemPosition{Slot: p.Slot, PositionID: p.PositionID, Required: p.Required, StaffID: p.StaffID, SharePercent: p.SharePercent}
	}
	return out
}

func lineStaff(in []OrderItemStaffInput) []catalog.LineStaff {
	out := make([]catalog.LineStaff, len(in))
	for i, s := range in {
		out[i] = catalog.LineStaff{Slot: s.Slot, StaffID: s.StaffID}
	}
	return out
}

func removedTime(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	return &t.Time
}
