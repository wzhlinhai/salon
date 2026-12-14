package cards

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/customers"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/paymethod"
	"github.com/wzhlinhai/salon/backend/internal/salepayments"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

// peekCard 是 change 的只读版：读卡和改前视图，检查查看范围和卡已退，不加锁。
func peekCard(ctx context.Context, env ops.Env, id uuid.UUID) (dbgen.Card, *Card, error) {
	row, err := env.Q.GetCard(ctx, dbgen.GetCardParams{StoreID: env.Caller.StoreID, ID: id})
	if err != nil {
		return row, nil, rowError(err)
	}
	if err := customers.CheckViewable(ctx, env, row.CustomerID); err != nil {
		return row, nil, err
	}
	if row.Status == "refunded" {
		return row, nil, ops.Rule("卡已退")
	}
	before, err := cardView(ctx, env, id)
	return row, before, err
}

func yuan(a money.Amount) string { return ops.Yuan(a.Format()) }

func moveYuan(before, after money.Amount) string { return ops.Move(yuan(before), yuan(after)) }

func addAmounts(a, b money.Amount) (money.Amount, error) { return a.Add(b) }

func cardName(c *Card) string { return "「" + c.CardTypeName + "」" + kindName(c.Kind) }

func kindName(kind string) string {
	switch kind {
	case CountCard:
		return "次卡"
	case Package:
		return "套餐"
	default:
		return "储值卡"
	}
}

func holderName(ctx context.Context, env ops.Env, id uuid.UUID) (string, error) {
	name, err := customers.PreviewName(ctx, env, id)
	if err != nil {
		return "", err
	}
	return "顾客 " + name, nil
}

func dateText(d *string) string {
	if d == nil {
		return "长期有效"
	}
	return *d
}

func previewAdjustCard(ctx context.Context, env ops.Env, in *AdjustCardInput) (any, error) {
	reason, err := checkAdjustReason(in.Reason)
	if err != nil {
		return nil, err
	}
	card, before, err := peekCard(ctx, env, in.CardID)
	if err != nil {
		return nil, err
	}
	plan, err := planAdjust(ctx, env, in, card, before, false)
	if err != nil {
		return nil, err
	}
	who, err := holderName(ctx, env, card.CustomerID)
	if err != nil {
		return nil, err
	}
	rows := []ops.PreviewRow{}
	if plan.balanceChanged {
		rows = append(rows, ops.Row("本金", moveYuan(before.Principal, plan.principal)), ops.Row("赠送金", moveYuan(before.Bonus, plan.bonus)))
	}
	if plan.pointsChanged {
		rows = append(rows, ops.Row("积分", itoa(int(before.Points))+" → "+itoa(int(*in.Points))))
	}
	if plan.expiryChanged {
		after := (*string)(nil)
		if plan.expires.Valid {
			after = new(plan.expires.Time.Format(time.DateOnly))
		}
		rows = append(rows, ops.Row("有效期", dateText(before.ExpiresOn)+" → "+dateText(after)))
	}
	if plan.typeAfter != nil {
		target, err := env.Q.GetCardType(ctx, dbgen.GetCardTypeParams{StoreID: env.Caller.StoreID, ID: plan.typeID})
		if err != nil {
			return nil, rowError(err)
		}
		rows = append(rows, ops.Row("卡类型", before.CardTypeName+" → "+target.Name))
	}
	names := map[uuid.UUID]string{}
	for _, item := range before.Items {
		names[item.ItemID] = item.ItemName
	}
	for _, c := range plan.changes {
		rows = append(rows, ops.Row(names[c.itemID]+" 剩余次数", "购买 "+itoa(int(c.paid))+" → "+itoa(int(c.paid+c.paidDelta))+"，赠送 "+itoa(int(c.gift))+" → "+itoa(int(c.gift+c.giftDelta))))
	}
	rows = append(rows, ops.Row("原因", reason))
	title := "更正" + who + "的" + cardName(before)
	if plan.balanceChanged {
		title += "：本金 " + moveYuan(before.Principal, plan.principal) + "，赠送金 " + moveYuan(before.Bonus, plan.bonus)
	}
	return ops.NewPreview(title, rows...), nil
}

func previewRefundCard(ctx context.Context, env ops.Env, in *RefundCardInput) (any, error) {
	card, before, err := peekCard(ctx, env, in.CardID)
	if err != nil {
		return nil, err
	}
	day, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return nil, err
	}
	quote, err := refundQuote(ctx, env, before, day)
	if err != nil {
		return nil, err
	}
	if err := checkRefundAmount(quote, in); err != nil {
		return nil, err
	}
	who, err := holderName(ctx, env, card.CustomerID)
	if err != nil {
		return nil, err
	}
	rows := []ops.PreviewRow{
		ops.Row("本金", ops.Move(yuan(before.Principal), "¥0.00")),
		ops.Row("赠送金", ops.Move(yuan(before.Bonus), "¥0.00")),
	}
	for _, item := range quote.Items {
		rows = append(rows, ops.Row(item.Item.Name+" 剩余购买次数", itoa(int(item.PaidRemaining))+" → 0，折退 "+yuan(item.Amount)))
	}
	if quote.BonusDeducted.Cmp(money.Amount{}) > 0 {
		rows = append(rows, ops.Row("扣回已用赠送金", "-"+yuan(quote.BonusDeducted)))
	}
	if quote.FeePercent > 0 {
		rows = append(rows, ops.Row("手续费（"+itoa(quote.FeePercent)+"%）", "-"+yuan(quote.Fee)))
	}
	rows = append(rows, ops.Row("实退（"+paymethod.Label(in.Method)+"）", yuan(quote.Amount)), ops.Row("卡状态", "有效 → 已退"))
	return ops.NewPreview("给"+who+"的"+cardName(before)+"整卡退款 "+yuan(quote.Amount)+"（"+paymethod.Label(in.Method)+"）", rows...), nil
}

func previewTransferCardBalance(ctx context.Context, env ops.Env, in *TransferCardBalanceInput) (any, error) {
	reason, err := checkTransferRequest(in)
	if err != nil {
		return nil, err
	}
	fromRow, from, err := peekCard(ctx, env, in.FromCardID)
	if err != nil {
		return nil, err
	}
	toRow, to, err := peekCard(ctx, env, in.ToCardID)
	if err != nil {
		return nil, err
	}
	if err := checkTransferCards(from, to, in); err != nil {
		return nil, err
	}
	fromWho, err := holderName(ctx, env, fromRow.CustomerID)
	if err != nil {
		return nil, err
	}
	toWho, err := holderName(ctx, env, toRow.CustomerID)
	if err != nil {
		return nil, err
	}
	fromPrincipal, _ := from.Principal.Apply(money.Amount{}.Sub(in.Principal))
	fromBonus, _ := from.Bonus.Apply(money.Amount{}.Sub(in.Bonus))
	toPrincipal, err := addAmounts(to.Principal, in.Principal)
	if err != nil {
		return nil, ops.Rule("卡余额超过上限")
	}
	toBonus, err := addAmounts(to.Bonus, in.Bonus)
	if err != nil {
		return nil, ops.Rule("卡余额超过上限")
	}
	moved, err := addAmounts(in.Principal, in.Bonus)
	if err != nil {
		return nil, ops.Rule("卡余额超过上限")
	}
	return ops.NewPreview(
		"把"+fromWho+"的"+cardName(from)+"里 "+yuan(moved)+" 转给"+toWho+"的"+cardName(to),
		ops.Row("转出卡本金", moveYuan(from.Principal, fromPrincipal)),
		ops.Row("转出卡赠送金", moveYuan(from.Bonus, fromBonus)),
		ops.Row("转入卡本金", moveYuan(to.Principal, toPrincipal)),
		ops.Row("转入卡赠送金", moveYuan(to.Bonus, toBonus)),
		ops.Row("原因", reason),
	), nil
}

// salesRows 校验业绩归属人和收款，返回「业绩归属」「收款」两行。
func salesRows(ctx context.Context, env ops.Env, staffIDs []uuid.UUID, payments []salepayments.Payment) ([]ops.PreviewRow, error) {
	names, err := staff.PeekSalesStaff(ctx, env, staffIDs)
	if err != nil {
		return nil, err
	}
	rows := []ops.PreviewRow{ops.Row("业绩归属", joinText(names))}
	for _, p := range payments {
		rows = append(rows, ops.Row("收款 "+paymethod.Label(p.Method), yuan(p.Amount)))
	}
	return rows, nil
}

func joinText(items []string) string {
	out := ""
	for i, item := range items {
		if i > 0 {
			out += "、"
		}
		out += item
	}
	return out
}

func previewOpenCard(ctx context.Context, env ops.Env, in *OpenCardInput) (any, error) {
	if _, err := staff.PeekSalesStaff(ctx, env, in.SalesStaffIDs); err != nil {
		return nil, err
	}
	if err := customers.CheckViewable(ctx, env, in.CustomerID); err != nil {
		if errors.Is(err, ops.ErrNotFound) {
			return nil, ops.Rule("没有本店顾客")
		}
		return nil, err
	}
	ct, err := env.Q.GetCardType(ctx, dbgen.GetCardTypeParams{StoreID: env.Caller.StoreID, ID: in.CardTypeID})
	if err != nil {
		return nil, rowError(err)
	}
	if err := checkOpening(ct, in); err != nil {
		return nil, err
	}
	expected, err := openingSaleTotal(ctx, env, ct.ID, in.Principal)
	if err != nil {
		return nil, err
	}
	if err := salepayments.Validate(in.Payments, expected); err != nil {
		return nil, err
	}
	who, err := holderName(ctx, env, in.CustomerID)
	if err != nil {
		return nil, err
	}
	rows := []ops.PreviewRow{}
	if ct.Kind != CountCard {
		rows = append(rows, ops.Row("本金", moveYuan(money.Amount{}, in.Principal)), ops.Row("赠送金", moveYuan(money.Amount{}, in.Bonus)))
	}
	if ct.Kind != StoredValue {
		items, err := env.Q.ListCardTypeItems(ctx, []uuid.UUID{ct.ID})
		if err != nil {
			return nil, err
		}
		for _, row := range items {
			x := row.CardTypeItem
			rows = append(rows, ops.Row(row.ItemName, "0 → 购买 "+itoa(int(x.PaidCount))+" 次，赠送 "+itoa(int(x.GiftCount))+" 次"))
		}
	}
	rows = append(rows, ops.Row("应收", yuan(moneyOf(expected))))
	sales, err := salesRows(ctx, env, in.SalesStaffIDs, in.Payments)
	if err != nil {
		return nil, err
	}
	rows = append(rows, sales...)
	return ops.NewPreview("给"+who+"开「"+ct.Name+"」"+kindName(ct.Kind)+"，收款 "+ops.Yuan(expected.Format()), rows...), nil
}

func moneyOf(t money.Total) money.Amount {
	var a money.Amount
	if err := a.Scan(t.Format()); err != nil {
		return money.Amount{}
	}
	return a
}

func previewRechargeCard(ctx context.Context, env ops.Env, in *RechargeInput) (any, error) {
	if err := salepayments.Validate(in.Payments, (money.Total{}).AddProduct(in.Principal, 1)); err != nil {
		return nil, err
	}
	if _, err := staff.PeekSalesStaff(ctx, env, in.SalesStaffIDs); err != nil {
		return nil, err
	}
	card, before, err := peekCard(ctx, env, in.CardID)
	if err != nil {
		return nil, err
	}
	if err := checkRecharge(before.Kind, in); err != nil {
		return nil, err
	}
	who, err := holderName(ctx, env, card.CustomerID)
	if err != nil {
		return nil, err
	}
	principal, err := addAmounts(before.Principal, in.Principal)
	if err != nil {
		return nil, ops.Rule("卡余额超过上限")
	}
	bonus, err := addAmounts(before.Bonus, in.Bonus)
	if err != nil {
		return nil, ops.Rule("卡余额超过上限")
	}
	rows := []ops.PreviewRow{ops.Row("本金", moveYuan(before.Principal, principal)), ops.Row("赠送金", moveYuan(before.Bonus, bonus))}
	target, _, err := pickUpgrade(ctx, env, card, in.Principal, in.Principal, false)
	if err != nil {
		return nil, err
	}
	if target != nil {
		rows = append(rows, ops.Row("卡类型", before.CardTypeName+" → "+target.Name+"（达到自动升级条件）"))
	}
	sales, err := salesRows(ctx, env, in.SalesStaffIDs, in.Payments)
	if err != nil {
		return nil, err
	}
	rows = append(rows, sales...)
	return ops.NewPreview("给"+who+"的"+cardName(before)+"充值本金 "+yuan(in.Principal)+"，赠送 "+yuan(in.Bonus), rows...), nil
}

func previewUpgradeCard(ctx context.Context, env ops.Env, in *UpgradeCardInput) (any, error) {
	if err := salepayments.Validate(in.Payments, (money.Total{}).AddProduct(in.Principal, 1)); err != nil {
		return nil, err
	}
	rows := []ops.PreviewRow{}
	if in.Principal.Cmp(money.Amount{}) != 0 || in.Bonus.Cmp(money.Amount{}) != 0 || len(in.SalesStaffIDs) > 0 {
		sales, err := salesRows(ctx, env, in.SalesStaffIDs, in.Payments)
		if err != nil {
			return nil, err
		}
		rows = sales
	}
	card, before, err := peekCard(ctx, env, in.CardID)
	if err != nil {
		return nil, err
	}
	if before.Kind != StoredValue {
		return nil, ops.Rule("仅储值卡支持升级")
	}
	target, err := env.Q.GetCardType(ctx, dbgen.GetCardTypeParams{StoreID: env.Caller.StoreID, ID: in.ToTypeID})
	if err != nil {
		return nil, rowError(err)
	}
	if err := checkUpgradeTarget(target, card.CardTypeID); err != nil {
		return nil, err
	}
	who, err := holderName(ctx, env, card.CustomerID)
	if err != nil {
		return nil, err
	}
	principal, err := addAmounts(before.Principal, in.Principal)
	if err != nil {
		return nil, ops.Rule("卡余额超过上限")
	}
	bonus, err := addAmounts(before.Bonus, in.Bonus)
	if err != nil {
		return nil, ops.Rule("卡余额超过上限")
	}
	head := []ops.PreviewRow{
		ops.Row("卡类型", before.CardTypeName+" → "+target.Name),
		ops.Row("本金", moveYuan(before.Principal, principal)),
		ops.Row("赠送金", moveYuan(before.Bonus, bonus)),
	}
	return ops.NewPreview("给"+who+"的"+cardName(before)+"补差价 "+yuan(in.Principal)+" 升级为「"+target.Name+"」", append(head, rows...)...), nil
}

func itoa(n int) string { return strconv.Itoa(n) }
