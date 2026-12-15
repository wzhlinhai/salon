package orders

import (
	"context"
	"strconv"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/catalog"
	"github.com/wzhlinhai/salon/backend/internal/closingguard"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/payments"
	"github.com/wzhlinhai/salon/backend/internal/paymethod"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// previewOrderChange 是 change 的只读版：读单、检查状态、封账和改单范围，但不加锁。
func previewOrderChange(ctx context.Context, env ops.Env, id uuid.UUID, requiredStatus string) (dbgen.Order, error) {
	row, err := env.Q.GetOrder(ctx, dbgen.GetOrderParams{StoreID: env.Caller.StoreID, ID: id})
	if err != nil {
		return row, ops.RowError(err)
	}
	if err := checkOrderState(row, requiredStatus); err != nil {
		return row, err
	}
	if err := closingguard.Check(ctx, env.Q, env.Caller.StoreID, row.BusinessDate.Time); err != nil {
		return row, err
	}
	return row, checkEdit(ctx, env, row, env.Now)
}

// previewOrderItem 在 previewOrderChange 之后读项目行，拒绝已去掉的行。
func previewOrderItem(ctx context.Context, env ops.Env, orderID, itemID uuid.UUID, requiredStatus string) (dbgen.Order, dbgen.OrderItem, error) {
	row, err := previewOrderChange(ctx, env, orderID, requiredStatus)
	if err != nil {
		return row, dbgen.OrderItem{}, err
	}
	item, err := env.Q.GetOrderItem(ctx, dbgen.GetOrderItemParams{StoreID: env.Caller.StoreID, OrderID: row.ID, ID: itemID})
	if err != nil {
		return row, item, ops.RowError(err)
	}
	if item.RemovedAt.Valid {
		return row, item, ops.Rule("项目已去掉")
	}
	return row, item, nil
}

// receivableOf 是单上没去掉的项目行标价合计，price 非空时用它替换 replaced 这一行的价格，skip 非空时不计这一行。
func receivableOf(items []OrderItem, skip *uuid.UUID, replaced *uuid.UUID, price money.Amount) money.Total {
	var total money.Total
	for _, item := range items {
		if item.RemovedAt != nil || skip != nil && item.ID == *skip {
			continue
		}
		if replaced != nil && item.ID == *replaced {
			total = total.AddProduct(price, 1)
			continue
		}
		total = total.AddProduct(item.Price, 1)
	}
	return total
}

func itemOf(order *Order, id uuid.UUID) OrderItem {
	for _, item := range order.Items {
		if item.ID == id {
			return item
		}
	}
	return OrderItem{}
}

func staffNames(ctx context.Context, env ops.Env, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	rows, err := env.Q.StaffLevels(ctx, dbgen.StaffLevelsParams{StoreID: env.Caller.StoreID, Ids: ids})
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]string{}
	for _, row := range rows {
		out[row.ID] = row.Name
	}
	return out, nil
}

func staffLabel(names map[uuid.UUID]string, id *uuid.UUID) string {
	if id == nil {
		return "空"
	}
	if name, ok := names[*id]; ok && name != "" {
		return name
	}
	return "员工"
}

func previewRemoveOrderItem(ctx context.Context, env ops.Env, in *RemoveOrderItemInput) (any, error) {
	row, item, err := previewOrderItem(ctx, env, in.OrderID, in.OrderItemID, "open")
	if err != nil {
		return nil, err
	}
	current, err := view(ctx, env, row)
	if err != nil {
		return nil, err
	}
	who, err := PreviewCustomer(ctx, env, &row.CustomerID)
	if err != nil {
		return nil, err
	}
	line := itemOf(current, item.ID)
	before := receivableOf(current.Items, nil, nil, money.Amount{})
	after := receivableOf(current.Items, &item.ID, nil, money.Amount{})
	return ops.NewPreview(
		"从"+who+"的挂单去掉项目「"+line.ItemName+"」"+ops.Yuan(line.Price.Format()),
		ops.Row("项目", line.ItemName+" "+ops.Yuan(line.Price.Format())+" → 去掉"),
		ops.Row("应收", ops.Move(ops.Yuan(before.Format()), ops.Yuan(after.Format()))),
	), nil
}

func previewRepriceOrderItem(ctx context.Context, env ops.Env, in *RepriceOrderItemInput) (any, error) {
	row, item, err := previewOrderItem(ctx, env, in.OrderID, in.OrderItemID, "open")
	if err != nil {
		return nil, err
	}
	reason, err := checkRepriceReason(in.Reason)
	if err != nil {
		return nil, err
	}
	current, err := view(ctx, env, row)
	if err != nil {
		return nil, err
	}
	who, err := PreviewCustomer(ctx, env, &row.CustomerID)
	if err != nil {
		return nil, err
	}
	line := itemOf(current, item.ID)
	before := receivableOf(current.Items, nil, nil, money.Amount{})
	after := receivableOf(current.Items, nil, &item.ID, in.Price)
	return ops.NewPreview(
		"给"+who+"的项目「"+line.ItemName+"」改价 "+ops.Move(ops.Yuan(line.Price.Format()), ops.Yuan(in.Price.Format())),
		ops.Row("项目价格", ops.Move(ops.Yuan(line.Price.Format()), ops.Yuan(in.Price.Format()))),
		ops.Row("应收", ops.Move(ops.Yuan(before.Format()), ops.Yuan(after.Format()))),
		ops.Row("原因", reason),
	), nil
}

func previewSetOrderItemStaff(ctx context.Context, env ops.Env, in *SetOrderItemStaffInput) (any, error) {
	row, item, err := previewOrderItem(ctx, env, in.OrderID, in.OrderItemID, "open")
	if err != nil {
		return nil, err
	}
	staffing, err := loadLineStaffing(ctx, env, row, item)
	if err != nil {
		return nil, err
	}
	assigned, price, err := catalog.PreviewLine(ctx, env, item.ItemID, staffing.slots, lineStaff(in.Staff), &catalog.PreviousLinePrice{Source: item.PriceSource, Staff: staffing.previous}, staffing.rules)
	if err != nil {
		return nil, err
	}
	current, err := view(ctx, env, row)
	if err != nil {
		return nil, err
	}
	who, err := PreviewCustomer(ctx, env, &row.CustomerID)
	if err != nil {
		return nil, err
	}
	line := itemOf(current, item.ID)
	rows, err := staffMoveRows(ctx, env, staffing, assigned)
	if err != nil {
		return nil, err
	}
	newPrice := line.Price
	if price != nil {
		newPrice = price.Price
	}
	before := receivableOf(current.Items, nil, nil, money.Amount{})
	after := receivableOf(current.Items, nil, &item.ID, newPrice)
	rows = append(rows,
		ops.Row("项目价格", ops.Move(ops.Yuan(line.Price.Format()), ops.Yuan(newPrice.Format()))),
		ops.Row("应收", ops.Move(ops.Yuan(before.Format()), ops.Yuan(after.Format()))),
	)
	return ops.NewPreview("给"+who+"的项目「"+line.ItemName+"」更换做的人", rows...), nil
}

// staffMoveRows 逐个岗位写「岗位：原员工 → 新员工」，只列有变化的岗位。
func staffMoveRows(ctx context.Context, env ops.Env, staffing *lineStaffing, assigned map[int16]*uuid.UUID) ([]ops.PreviewRow, error) {
	ids := []uuid.UUID{}
	for _, p := range staffing.positions {
		if p.StaffID != nil {
			ids = append(ids, *p.StaffID)
		}
		if id := assigned[p.Slot]; id != nil {
			ids = append(ids, *id)
		}
	}
	names, err := staffNames(ctx, env, ids)
	if err != nil {
		return nil, err
	}
	rows := []ops.PreviewRow{}
	for _, p := range staffing.positions {
		if sameStaff(p.StaffID, assigned[p.Slot]) {
			continue
		}
		rows = append(rows, ops.Row("岗位 "+itoa(int(p.Slot)), ops.Move(staffLabel(names, p.StaffID), staffLabel(names, assigned[p.Slot]))))
	}
	return rows, nil
}

func previewSetPaidItemStaff(ctx context.Context, env ops.Env, in *SetPaidItemStaffInput) (any, error) {
	row, err := env.Q.GetOrder(ctx, dbgen.GetOrderParams{StoreID: env.Caller.StoreID, ID: in.OrderID})
	if err != nil {
		return nil, ops.RowError(err)
	}
	if err := checkOrderState(row, "paid"); err != nil {
		return nil, err
	}
	today, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return nil, err
	}
	if err := closingguard.Check(ctx, env.Q, env.Caller.StoreID, today); err != nil {
		return nil, err
	}
	if err := checkEditAt(ctx, env, row, today); err != nil {
		return nil, err
	}
	blocked, err := env.Q.HasBlockingAftersale(ctx, dbgen.HasBlockingAftersaleParams{StoreID: env.Caller.StoreID, OrderID: row.ID})
	if err != nil {
		return nil, err
	}
	if blocked {
		return nil, ops.Rule("这张单有售后单，不能再改做的人")
	}
	item, err := env.Q.GetOrderItem(ctx, dbgen.GetOrderItemParams{StoreID: env.Caller.StoreID, OrderID: row.ID, ID: in.OrderItemID})
	if err != nil {
		return nil, ops.RowError(err)
	}
	if item.RemovedAt.Valid {
		return nil, ops.Rule("项目已去掉")
	}
	staffing, err := loadLineStaffing(ctx, env, row, item)
	if err != nil {
		return nil, err
	}
	assigned, _, err := catalog.PreviewLine(ctx, env, item.ItemID, staffing.slots, lineStaff(in.Staff), &catalog.PreviousLinePrice{Source: "manual", Staff: staffing.previous}, staffing.rules)
	if err != nil {
		return nil, err
	}
	changed := false
	for _, p := range staffing.positions {
		if p.Required && assigned[p.Slot] == nil {
			return nil, ops.Rule("必填岗位还没填人")
		}
		if !sameStaff(p.StaffID, assigned[p.Slot]) {
			changed = true
		}
	}
	if !changed {
		return nil, ops.Rule("做的人没有变化")
	}
	current, err := view(ctx, env, row)
	if err != nil {
		return nil, err
	}
	who, err := PreviewCustomer(ctx, env, &row.CustomerID)
	if err != nil {
		return nil, err
	}
	line := itemOf(current, item.ID)
	rows, err := staffMoveRows(ctx, env, staffing, assigned)
	if err != nil {
		return nil, err
	}
	rows = append(rows,
		ops.Row("项目实收", ops.Yuan(line.Price.Format())+"（不变）"),
		ops.Row("业绩和提成", "按新员工重新记账：旧员工记负数冲回，新员工记正数"),
	)
	return ops.NewPreview("给"+who+"已结账的项目「"+line.ItemName+"」更换做的人，业绩和提成改记给新员工", rows...), nil
}

func previewVoidOrder(ctx context.Context, env ops.Env, in *VoidOrderInput) (any, error) {
	reason, err := checkVoidRequest(ctx, env, in.Reason)
	if err != nil {
		return nil, err
	}
	row, err := previewOrderChange(ctx, env, in.OrderID, "paid")
	if err != nil {
		return nil, err
	}
	if err := checkNoRefundAftersale(ctx, env, row.ID); err != nil {
		return nil, err
	}
	current, err := view(ctx, env, row)
	if err != nil {
		return nil, err
	}
	who, err := PreviewCustomer(ctx, env, &row.CustomerID)
	if err != nil {
		return nil, err
	}
	rows := []ops.PreviewRow{ops.Row("单状态", "已结账 → 已撤"), ops.Row("实收", ops.Move(ops.Yuan(current.Net), "¥0.00"))}
	for _, p := range current.Payments {
		rows = append(rows, ops.Row("退回 "+paymethod.Label(p.Method), reversalText(p)))
	}
	rows = append(rows, ops.Row("业绩和提成", "整单冲回"), ops.Row("原因", reason))
	return ops.NewPreview("撤销"+who+"已结账的单，实收 "+ops.Yuan(current.Net)+" 全部退回", rows...), nil
}

func reversalText(p OrderPayment) string {
	switch {
	case p.Method == "count" && p.Count != nil:
		return itoa(int(p.Count.Paid)) + " 次（赠送 " + itoa(int(p.Count.Gift)) + " 次）退回次卡，抵 " + ops.Yuan(p.Amount.Format())
	case p.Method == "debt":
		return ops.Yuan(p.Amount.Format()) + "，欠款作废"
	case p.Method == "card" || p.Method == "red_packet" || p.Method == "groupbuy":
		return ops.Yuan(p.Amount.Format()) + "，退回原卡、红包或团购券"
	}
	return ops.Yuan(p.Amount.Format())
}

func itoa(n int) string { return strconv.Itoa(n) }

func previewCheckoutOrders(ctx context.Context, env ops.Env, in *CheckoutOrdersInput) (any, error) {
	ids, packetIDs, err := checkoutRequest(in)
	if err != nil {
		return nil, err
	}
	rows := make([]dbgen.Order, len(ids))
	for i, id := range ids {
		if rows[i], err = previewOrderChange(ctx, env, id, "open"); err != nil {
			return nil, err
		}
	}
	prepared, err := prepareCheckout(ctx, env, in, rows, ids, packetIDs, false)
	if err != nil {
		return nil, err
	}
	snapshots := prepared.pay.Snapshots()
	usedCounts := map[payments.CountKey][2]int32{}
	balance := map[uuid.UUID]money.Total{}
	cardOrder := []uuid.UUID{}
	out := []ops.PreviewRow{}
	var total money.Total
	names := []string{}
	for i, plan := range prepared.plans {
		items := make(map[uuid.UUID]uuid.UUID, len(plan.order.Items))
		for _, line := range plan.order.Items {
			items[line.ID] = line.ItemID
		}
		if err := prepared.pay.CheckPlanned(ctx, rows[i], items, prepared.rules[i], paymentInputs(plan.payments), usedCounts); err != nil {
			return nil, err
		}
		who, err := PreviewCustomer(ctx, env, &rows[i].CustomerID)
		if err != nil {
			return nil, err
		}
		names = append(names, who)
		prefix := ""
		if len(prepared.plans) > 1 {
			prefix = who + "：" // 多张单时每行带上顾客
		}
		var net money.Total
		if err := net.Scan(plan.order.Net); err != nil {
			return nil, err
		}
		total = total.AddTotal(net)
		out = append(out, ops.Row(prefix+"应收", ops.Yuan(plan.order.Receivable)))
		if plan.order.Discount != "0.00" {
			out = append(out, ops.Row(prefix+"持卡折扣", "-"+ops.Yuan(plan.order.Discount)))
		}
		out = append(out, ops.Row(prefix+"实收", ops.Yuan(plan.order.Net)))
		for _, p := range plan.payments {
			label := prefix + "支付 " + paymethod.Label(p.Method)
			switch p.Method {
			case "card":
				if _, seen := balance[*p.CardID]; !seen {
					balance[*p.CardID] = snapshots[*p.CardID].Balance
					cardOrder = append(cardOrder, *p.CardID)
				}
				out = append(out, ops.Row(label, ops.Yuan(p.Amount.Format())+"，扣卡余额"))
			case "count":
				out = append(out, ops.Row(label, "扣 1 次，抵 "+ops.Yuan(p.Amount.Format())))
			case "debt":
				out = append(out, ops.Row(label, ops.Yuan(p.Amount.Format())+"，记为欠款"))
			default:
				out = append(out, ops.Row(label, ops.Yuan(p.Amount.Format())))
			}
		}
		for _, p := range plan.payments {
			if p.Method == "card" {
				balance[*p.CardID] = balance[*p.CardID].Deduct(p.Amount)
			}
		}
	}
	for n, id := range cardOrder {
		label := "卡余额"
		if len(cardOrder) > 1 {
			label += " " + itoa(n+1)
		}
		out = append(out, ops.Row(label, ops.Move(ops.Yuan(snapshots[id].Balance.Format()), ops.Yuan(balance[id].Format()))))
	}
	title := "给" + names[0] + "的挂单结账，实收 " + ops.Yuan(total.Format())
	if len(names) > 1 {
		title = "把 " + itoa(len(names)) + " 张挂单一起结账，实收合计 " + ops.Yuan(total.Format())
	}
	return ops.NewPreview(title, out...), nil
}
