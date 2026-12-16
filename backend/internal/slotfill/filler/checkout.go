package filler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/cards"
	"github.com/wzhlinhai/salon/backend/internal/catalog"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/orders"
	"github.com/wzhlinhai/salon/backend/internal/paymethod"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/slotfill"
)

type checkoutFill struct {
	outcome
	slots slotfill.CheckoutSlots

	customer *dbgen.Customer
	orderRow *dbgen.Order
}

func cloneFillPayments(in []slotfill.FillPayment) []slotfill.FillPayment {
	if len(in) == 0 {
		return nil
	}
	out := make([]slotfill.FillPayment, len(in))
	for i, p := range in {
		out[i] = slotfill.FillPayment{
			Method:      p.Method,
			Amount:      clonePtr(p.Amount),
			Card:        clonePtr(p.Card),
			RedPacket:   clonePtr(p.RedPacket),
			CountItem:   clonePtr(p.CountItem),
			ExternalRef: clonePtr(p.ExternalRef),
		}
	}
	return out
}

func cloneCheckoutSlots(in slotfill.CheckoutSlots) slotfill.CheckoutSlots {
	out := in
	out.OrderID = clonePtr(in.OrderID)
	out.Customer = clonePtr(in.Customer)
	out.Payments = cloneFillPayments(in.Payments)
	return out
}

// fillCheckout 解析挂单结账槽位：定位顾客的挂单（多张挂单时出点选卡片）、解析卡/扣次/红包/挂账/组合支付，
// 调 preview_checkout 精确试算实收与团购抵扣后起草 checkout_orders。
func fillCheckout(ctx context.Context, env ops.Env, registry *ops.Registry, in slotfill.CheckoutSlots, state *fillRun[slotfill.CheckoutSlots]) (*FillResult, error) {
	f := &checkoutFill{slots: cloneCheckoutSlots(in)}
	state.final = &f.slots
	orderRow, customer, err := resolveOpenOrder(ctx, env, &f.outcome, &f.slots.OrderID, f.slots.Customer)
	if err != nil {
		return nil, err
	}
	f.orderRow, f.customer = orderRow, customer
	if len(f.slots.Payments) == 0 {
		f.miss("payments", "怎么结账（现金、微信、支付宝、银联、扣卡还是挂账）？")
	}
	if out, err := f.unresolved(slotfill.OpFillCheckout, f.slots); out != nil || err != nil {
		return out, err
	}
	orderView, err := orders.GetOrder(ctx, env, &orders.GetOrderInput{ID: f.orderRow.ID})
	if err != nil {
		return nil, err
	}
	day, err := orderBusinessDay(ctx, env, f.orderRow.Backfill, f.orderRow.BusinessDate.Time)
	if err != nil {
		return nil, err
	}
	rules, err := settings.LoadSnapshot(ctx, env.Q, env.Caller.StoreID, f.orderRow.SettingsSnapshotID)
	if err != nil {
		return nil, err
	}
	resolved, err := resolvePaymentRefs(ctx, env, &f.outcome, f.orderRow.CustomerID, orderView, day, rules, f.slots.Payments, paymentPaths{})
	if err != nil {
		return nil, err
	}
	if out, err := f.unresolved(slotfill.OpFillCheckout, f.slots); out != nil || err != nil {
		return out, err
	}
	previewIn := orders.PreviewCheckoutInput{OrderID: f.orderRow.ID, CardID: resolved.pricingCardID, AutoCard: resolved.autoCard}
	previewRaw, err := json.Marshal(previewIn)
	if err != nil {
		return nil, err
	}
	previewOutRaw, err := registry.CallReadTool(ctx, env.Caller, "preview_checkout", previewRaw)
	if err != nil {
		return nil, err
	}
	var preview orders.PreviewCheckout
	if err := json.Unmarshal(previewOutRaw, &preview); err != nil {
		return nil, err
	}
	builtPayments, err := buildCheckoutPayments(preview.Order, resolved)
	if err != nil {
		return nil, err
	}
	checkoutIn := orders.CheckoutOrdersInput{
		Orders: []orders.CheckoutOrderInput{{OrderID: f.orderRow.ID, Payments: builtPayments}},
	}
	return finishDraft(ctx, env, registry, "checkout_orders", checkoutIn, f.slots.Utterance, f.slots.Summary, checkoutSummary(f.customer, preview.Net, builtPayments))
}

// resolveOpenOrder 按 order_id 或 customer 找本店挂单；多张挂单时往 outcome 写入点选卡片。
func resolveOpenOrder(ctx context.Context, env ops.Env, o *outcome, orderID **uuid.UUID, customerRef *slotfill.FillRef) (*dbgen.Order, *dbgen.Customer, error) {
	if *orderID != nil {
		row, err := env.Q.GetOrder(ctx, dbgen.GetOrderParams{StoreID: env.Caller.StoreID, ID: **orderID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, &ops.ToolError{Messages: []string{"order_id 不是本店的挂单；不确定就不要填编号，填顾客叫法让后端查"}}
		}
		if err != nil {
			return nil, nil, err
		}
		if row.Status != "open" {
			return nil, nil, &ops.ToolError{Messages: []string{"这张单不是挂单状态，不能按挂单操作"}}
		}
		rows, err := env.Q.GetCustomers(ctx, dbgen.GetCustomersParams{StoreID: env.Caller.StoreID, Ids: []uuid.UUID{row.CustomerID}})
		if err != nil {
			return nil, nil, err
		}
		var cust *dbgen.Customer
		if visible := visibleCustomers(env.Caller, rows); len(visible) > 0 {
			cust = &visible[0]
		}
		return &row, cust, nil
	}
	var cust *dbgen.Customer
	if customerRef != nil {
		c, err := o.customerSlot(ctx, env, customerRef, "可以说手机号。")
		if err != nil || c == nil {
			return nil, nil, err
		}
		cust = c
	}
	openRows, err := env.Q.ListOpenOrders(ctx, env.Caller.StoreID)
	if err != nil {
		return nil, nil, err
	}
	var matched []dbgen.Order
	for _, row := range openRows {
		if cust != nil && row.CustomerID != cust.ID {
			continue
		}
		matched = append(matched, row)
	}
	switch len(matched) {
	case 0:
		if cust != nil {
			o.miss("order_id", customerDisplayName(cust)+"现在没有挂单。")
		} else {
			o.miss("order_id", "现在没有挂单，要结哪位顾客的单？")
		}
		return nil, cust, nil
	case 1:
		*orderID = idPtr(matched[0].ID)
		if cust == nil {
			rows, err := env.Q.GetCustomers(ctx, dbgen.GetCustomersParams{StoreID: env.Caller.StoreID, Ids: []uuid.UUID{matched[0].CustomerID}})
			if err != nil {
				return nil, nil, err
			}
			if visible := visibleCustomers(env.Caller, rows); len(visible) > 0 {
				cust = &visible[0]
			}
		}
		return &matched[0], cust, nil
	default:
		if cust == nil {
			o.miss("customer", "现在有多张挂单，要操作哪位顾客的单？")
			return nil, nil, nil
		}
		cands, err := openOrderCandidates(ctx, env, matched)
		if err != nil {
			return nil, nil, err
		}
		o.addQuestionField("order_id", customerDisplayName(cust)+"的挂单", customerDisplayName(cust)+"有多张挂单，选哪一张？", cands)
		return nil, cust, nil
	}
}

func openOrderCandidates(ctx context.Context, env ops.Env, rows []dbgen.Order) ([]candidate, error) {
	ids := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	items, err := env.Q.ListOrderItems(ctx, dbgen.ListOrderItemsParams{StoreID: env.Caller.StoreID, OrderIds: ids})
	if err != nil {
		return nil, err
	}
	byOrder := map[uuid.UUID][]string{}
	for _, it := range items {
		if !it.RemovedAt.Valid {
			byOrder[it.OrderID] = append(byOrder[it.OrderID], it.ItemName)
		}
	}
	cands := make([]candidate, len(rows))
	for i, row := range rows {
		label := clock(row.OpenedAt.Time)
		if names := byOrder[row.ID]; len(names) > 0 {
			label += " " + strings.Join(names, "、")
		}
		cands[i] = candidate{id: row.ID, label: label}
	}
	return cands, nil
}

func orderBusinessDay(ctx context.Context, env ops.Env, backfill bool, stored time.Time) (time.Time, error) {
	if backfill {
		return stored, nil
	}
	return settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
}

type resolvedPayment struct {
	slot          slotfill.FillPayment
	cardID        *uuid.UUID
	redPacketID   *uuid.UUID
	redPacketFace money.Amount
	orderItemID   *uuid.UUID
	orderItemIdx  int
}

type resolvedPaymentSet struct {
	items         []resolvedPayment
	pricingCardID *uuid.UUID
	autoCard      bool
}

type paymentPaths struct {
	trial bool
	card  *slotfill.StoredFillCard
}

func (p paymentPaths) at(i int) string {
	if p.trial {
		return fmt.Sprintf("checkout.payments[%d]", i)
	}
	return fmt.Sprintf("payments[%d]", i)
}

// 试开单按输入顺序返回项目，和草稿的 $1.items.i.id 一致。临时行号只供本轮计价。
func (p paymentPaths) lineRef(line orders.OrderItem, i int) uuid.UUID {
	if !p.trial {
		return line.ID
	}
	return uuid.NewSHA1(line.ItemID, []byte(fmt.Sprintf("fill_order/items/%d", i)))
}

// resolvePaymentRefs 解析结账支付里的卡、扣次项目行和红包引用；有歧义时出点选卡片，缺项时记 missing。
func resolvePaymentRefs(
	ctx context.Context,
	env ops.Env,
	o *outcome,
	customerID uuid.UUID,
	order *orders.Order,
	day time.Time,
	rules settings.Rules,
	payments []slotfill.FillPayment,
	paths paymentPaths,
) (resolvedPaymentSet, error) {
	var set resolvedPaymentSet
	var customerCards []dbgen.ListCustomerCardsRow
	var cardsLoaded bool
	loadCards := func() ([]dbgen.ListCustomerCardsRow, error) {
		if !cardsLoaded {
			if customerID == uuid.Nil {
				cardsLoaded = true
				return nil, nil
			}
			rows, err := env.Q.ListCustomerCards(ctx, dbgen.ListCustomerCardsParams{StoreID: env.Caller.StoreID, CustomerID: customerID})
			if err != nil {
				return nil, err
			}
			customerCards = rows
			cardsLoaded = true
		}
		return customerCards, nil
	}

	var packets []dbgen.RedPacket
	var packetsLoaded bool
	loadPackets := func() ([]dbgen.RedPacket, error) {
		if !packetsLoaded {
			if customerID == uuid.Nil {
				packetsLoaded = true
				return nil, nil
			}
			rows, err := env.Q.ListCustomerRedPackets(ctx, dbgen.ListCustomerRedPacketsParams{StoreID: env.Caller.StoreID, CustomerID: customerID})
			if err != nil {
				return nil, err
			}
			packets = rows
			packetsLoaded = true
		}
		return packets, nil
	}

	for i := range payments {
		p := &payments[i]
		rp := resolvedPayment{slot: *p, orderItemIdx: -1}
		pPath := paths.at(i)
		switch p.Method {
		case "card":
			cardID, auto, err := resolveCheckoutCard(o, loadCards, p, pPath+".card", day, rules, false)
			if err != nil {
				return set, err
			}
			rp.cardID = cardID
			if cardID != nil && set.pricingCardID == nil {
				set.pricingCardID = cardID
			}
			if auto {
				set.autoCard = true
			}
		case "count":
			cardID, _, err := resolveCheckoutCard(o, loadCards, p, pPath+".card", day, rules, true)
			if err != nil {
				return set, err
			}
			rp.cardID = cardID
			if cardID != nil && order != nil {
				lineID, idx, err := resolveCountOrderLine(ctx, env, o, *cardID, order, p, pPath+".count_item", paths)
				if err != nil {
					return set, err
				}
				rp.orderItemID = lineID
				rp.orderItemIdx = idx
			}
		case "red_packet":
			rpID, face, err := resolveCheckoutRedPacket(o, loadPackets, p, pPath+".red_packet", day)
			if err != nil {
				return set, err
			}
			rp.redPacketID = rpID
			rp.redPacketFace = face
		}
		set.items = append(set.items, rp)
	}
	if set.pricingCardID != nil {
		set.autoCard = false
	}
	return set, nil
}

func cardActiveOn(c dbgen.Card, day time.Time) bool {
	if c.Status != "active" {
		return false
	}
	if c.ExpiresOn.Valid && c.ExpiresOn.Time.Before(day) {
		return false
	}
	return true
}

func resolveCheckoutCard(
	o *outcome,
	loadCards func() ([]dbgen.ListCustomerCardsRow, error),
	p *slotfill.FillPayment,
	path string,
	day time.Time,
	rules settings.Rules,
	forCount bool,
) (cardID *uuid.UUID, auto bool, err error) {
	if p.Card != nil && p.Card.ID != nil {
		return p.Card.ID, false, nil
	}
	all, err := loadCards()
	if err != nil {
		return nil, false, err
	}
	var usable []dbgen.ListCustomerCardsRow
	for _, row := range all {
		if !cardActiveOn(row.Card, day) {
			continue
		}
		if forCount {
			if row.Kind == cards.CountCard || row.Kind == cards.Package {
				usable = append(usable, row)
			}
		} else {
			if row.Kind == cards.StoredValue || row.Kind == cards.Package {
				usable = append(usable, row)
			}
		}
	}
	if !forCount && p.Card == nil && rules.CardSelection() != "manual" {
		return nil, true, nil
	}
	if p.Card != nil && strings.TrimSpace(p.Card.Text) != "" {
		term := strings.TrimSpace(p.Card.Text)
		if matched := matchByName(usable, term, func(row dbgen.ListCustomerCardsRow) string { return row.CardTypeName }); len(matched) > 0 {
			usable = matched
		} else {
			o.miss(path, "没找到可用的"+quote(term)+"卡，用哪张卡？")
			return nil, false, nil
		}
	}
	switch len(usable) {
	case 0:
		if forCount {
			o.miss(path, "顾客没有可用的次卡或套餐卡，换其他方式结账吗？")
		} else {
			o.miss(path, "顾客没有可用的储值卡，换其他方式结账吗？")
		}
		return nil, false, nil
	case 1:
		id := usable[0].Card.ID
		p.Card = &slotfill.FillRef{Text: usable[0].CardTypeName, ID: &id}
		return &id, false, nil
	default:
		cands := make([]candidate, len(usable))
		for i, row := range usable {
			cands[i] = cardBalanceCandidate(row)
		}
		o.addRefQuestion(&p.Card, "会员卡", path, "用哪一张卡结账？", cands)
		return nil, false, nil
	}
}

func resolveCountOrderLine(
	ctx context.Context,
	env ops.Env,
	o *outcome,
	cardID uuid.UUID,
	order *orders.Order,
	p *slotfill.FillPayment,
	path string, paths paymentPaths,
) (*uuid.UUID, int, error) {
	remRows, err := env.Q.RemainingCounts(ctx, []uuid.UUID{cardID})
	if err != nil {
		return nil, -1, err
	}
	hasCount := map[uuid.UUID]bool{}
	for _, r := range remRows {
		if r.PaidAfter+r.GiftAfter > 0 {
			hasCount[r.CardItem.ItemID] = true
		}
	}
	type lineCand struct {
		idx  int
		ref  uuid.UUID
		line orders.OrderItem
	}
	var eligible []lineCand
	for i, line := range order.Items {
		if line.RemovedAt != nil {
			continue
		}
		ref := paths.lineRef(line, i)
		if p.CountItem != nil && p.CountItem.ID != nil && (ref == *p.CountItem.ID || line.ItemID == *p.CountItem.ID) {
			return idPtr(line.ID), i, nil
		}
		if !hasCount[line.ItemID] {
			continue
		}
		eligible = append(eligible, lineCand{idx: i, ref: ref, line: line})
	}
	if p.CountItem != nil && p.CountItem.ID != nil {
		if !paths.trial || !paths.card.LegacyChoice(path) {
			return nil, -1, &ops.ToolError{Messages: []string{"count_item.id 不是这张单上有效的项目行"}}
		}
		// 旧卡可能保存了上次回滚的临时行号，按本次可扣次行重新消歧。
		p.CountItem = nil
	}
	if p.CountItem != nil && strings.TrimSpace(p.CountItem.Text) != "" {
		term := strings.TrimSpace(p.CountItem.Text)
		if matched := matchByName(eligible, term, func(lc lineCand) string { return lc.line.ItemName }); len(matched) > 0 {
			eligible = matched
		} else {
			o.miss(path, "单上没找到能用这张卡扣次的"+quote(term)+"项目。")
			return nil, -1, nil
		}
	}
	switch len(eligible) {
	case 0:
		o.miss(path, "这张卡上没有对应当前单据项目的剩余次数。")
		return nil, -1, nil
	case 1:
		lc := eligible[0]
		p.CountItem = &slotfill.FillRef{Text: lc.line.ItemName, ID: idPtr(lc.ref)}
		return idPtr(lc.line.ID), lc.idx, nil
	default:
		cands := make([]candidate, len(eligible))
		for i, lc := range eligible {
			hint := lc.line.Price.Format() + " 元"
			if paths.trial {
				hint = fmt.Sprintf("第 %d 行 · %s", lc.idx+1, hint)
			}
			cands[i] = candidate{id: lc.ref, label: lc.line.ItemName, hint: hint}
		}
		o.addRefQuestion(&p.CountItem, "扣次项目", path, "扣次抵哪一个项目？", cands)
		return nil, -1, nil
	}
}

func resolveCheckoutRedPacket(
	o *outcome,
	loadPackets func() ([]dbgen.RedPacket, error),
	p *slotfill.FillPayment,
	path string,
	day time.Time,
) (*uuid.UUID, money.Amount, error) {
	all, err := loadPackets()
	if err != nil {
		return nil, money.Amount{}, err
	}
	var usable []dbgen.RedPacket
	for _, rp := range all {
		if rp.RevokedAt.Valid || rp.OrderPaymentID != nil {
			continue
		}
		if rp.ExpiresOn.Valid && rp.ExpiresOn.Time.Before(day) {
			continue
		}
		if p.RedPacket != nil && p.RedPacket.ID != nil {
			if rp.ID == *p.RedPacket.ID {
				return &rp.ID, rp.FaceValue, nil
			}
			continue
		}
		usable = append(usable, rp)
	}
	if p.RedPacket != nil && p.RedPacket.ID != nil {
		return nil, money.Amount{}, &ops.ToolError{Messages: []string{"red_packet.id 不是这位顾客可用的红包"}}
	}
	switch len(usable) {
	case 0:
		o.miss(path, "顾客没有可用的红包。")
		return nil, money.Amount{}, nil
	case 1:
		id := usable[0].ID
		p.RedPacket = &slotfill.FillRef{Text: usable[0].FaceValue.Format() + "元红包", ID: &id}
		return &id, usable[0].FaceValue, nil
	default:
		cands := make([]candidate, len(usable))
		for i, rp := range usable {
			cands[i] = candidate{id: rp.ID, label: rp.FaceValue.Format() + " 元红包"}
		}
		o.addRefQuestion(&p.RedPacket, "红包", path, "用哪一个红包？", cands)
		return nil, money.Amount{}, nil
	}
}

// buildCheckoutPayments 按试算后的实收与团购抵扣精确补齐省略金额的支付项。
func buildCheckoutPayments(priced orders.Order, resolved resolvedPaymentSet) ([]orders.PaymentInput, error) {
	var net money.Amount
	if err := net.Scan(priced.Net); err != nil {
		return nil, err
	}
	remaining := net
	for _, gp := range priced.Payments {
		if gp.Method == "groupbuy" {
			remaining = subClampZero(remaining, gp.Amount)
		}
	}
	lineNet := map[uuid.UUID]money.Amount{}
	for _, line := range priced.Items {
		if line.RemovedAt != nil {
			continue
		}
		amt, _ := line.Price.Apply(money.Amount{}.Sub(line.Discount))
		lineNet[line.ID] = amt
	}

	out := make([]orders.PaymentInput, len(resolved.items))
	autoIdx := -1
	for i, rp := range resolved.items {
		pi := orders.PaymentInput{
			Method:      rp.slot.Method,
			CardID:      rp.cardID,
			RedPacketID: rp.redPacketID,
			OrderItemID: rp.orderItemID,
			ExternalRef: rp.slot.ExternalRef,
		}
		switch {
		case rp.slot.Amount != nil:
			pi.Amount = *rp.slot.Amount
			next, err := remaining.Apply(money.Amount{}.Sub(pi.Amount))
			if err != nil {
				return nil, ops.Rule("支付金额超过了实收")
			}
			remaining = next
		case rp.slot.Method == "count" && rp.orderItemID != nil:
			pi.Amount = lineNet[*rp.orderItemID]
			remaining = subClampZero(remaining, pi.Amount)
		case rp.slot.Method == "red_packet":
			amt := rp.redPacketFace
			if amt.Cmp(remaining) > 0 {
				amt = remaining
			}
			pi.Amount = amt
			remaining = subClampZero(remaining, pi.Amount)
		default:
			if autoIdx >= 0 {
				return nil, &ops.ToolError{Messages: []string{"组合支付最多只能有一笔省略金额，其余笔请写明金额"}}
			}
			autoIdx = i
		}
		out[i] = pi
	}
	if autoIdx >= 0 {
		if remaining.Cmp(money.Amount{}) == 0 {
			if len(out) == 1 {
				return []orders.PaymentInput{}, nil
			}
			return nil, ops.Rule("其余支付或团购抵扣已覆盖实收，不需要再补这笔支付")
		}
		out[autoIdx].Amount = remaining
	}
	return out, nil
}

// priceTrialOrder 在 fill_order{checkout} 的回滚试跑事务里，按计价卡和门店快照规则计算挂单的精确折后实收，
// 口径与 orders/preview.go 和 orders/checkout_plan.go 保持一致；最终仍由 drafts.Compose 的真实 checkout_orders 试跑校验到分。
func priceTrialOrder(ctx context.Context, env ops.Env, opened orders.Order, day time.Time, rules settings.Rules, explicitCard *uuid.UUID, autoCard bool) (orders.Order, error) {
	if explicitCard == nil && !autoCard {
		return opened, nil
	}
	var usableIDs []uuid.UUID
	var snapshots map[uuid.UUID]cards.CardSnapshot
	if explicitCard != nil {
		used, err := cards.PaymentCards(ctx, env, []uuid.UUID{*explicitCard}, day)
		if err != nil {
			return orders.Order{}, err
		}
		snapshots = map[uuid.UUID]cards.CardSnapshot{*explicitCard: used[*explicitCard].Snapshot()}
		usableIDs = []uuid.UUID{*explicitCard}
	} else {
		cands, err := cards.SelectionCandidates(ctx, env, opened.CustomerID, nil)
		if err != nil {
			return orders.Order{}, err
		}
		if len(cands) == 0 {
			return orders.Order{}, ops.Rule("这位顾客没有能用的卡")
		}
		used, err := cards.PaymentCards(ctx, env, nil, day, cands...)
		if err != nil {
			return orders.Order{}, err
		}
		snapshots = make(map[uuid.UUID]cards.CardSnapshot, len(used))
		for _, id := range cands {
			snap := used[id].Snapshot()
			if snap.CheckSelection(opened.CustomerID, day) == nil {
				snapshots[id] = snap
				usableIDs = append(usableIDs, id)
			}
		}
		if len(usableIDs) == 0 {
			return orders.Order{}, ops.Rule("这位顾客没有能用的卡")
		}
	}
	typeIDs := make([]uuid.UUID, 0, len(usableIDs))
	for _, id := range usableIDs {
		typeIDs = append(typeIDs, snapshots[id].CardTypeID)
	}
	typeRows, err := env.Q.GetCardTypes(ctx, dbgen.GetCardTypesParams{StoreID: env.Caller.StoreID, Ids: typeIDs})
	if err != nil {
		return orders.Order{}, err
	}
	discounts := map[uuid.UUID]*money.Percent{}
	for _, ct := range typeRows {
		discounts[ct.ID] = ct.DiscountPercent
	}
	itemIDs := make([]uuid.UUID, 0, len(opened.Items))
	for _, line := range opened.Items {
		if line.RemovedAt == nil {
			itemIDs = append(itemIDs, line.ItemID)
		}
	}
	itemRows, err := env.Q.GetItems(ctx, dbgen.GetItemsParams{StoreID: env.Caller.StoreID, Ids: itemIDs})
	if err != nil {
		return orders.Order{}, err
	}
	discountable := map[uuid.UUID]bool{}
	for _, it := range itemRows {
		discountable[it.ID] = it.Discountable
	}
	memberRows, err := env.Q.ListItemMemberPrices(ctx, dbgen.ListItemMemberPricesParams{StoreID: env.Caller.StoreID, ItemIds: itemIDs})
	if err != nil {
		return orders.Order{}, err
	}
	membersByType := map[uuid.UUID]map[uuid.UUID]money.Amount{}
	for _, m := range memberRows {
		if membersByType[m.CardTypeID] == nil {
			membersByType[m.CardTypeID] = map[uuid.UUID]money.Amount{}
		}
		membersByType[m.CardTypeID][m.ItemID] = m.Price
	}
	memberRule := rules.MemberPriceRule()
	priceWith := func(cardTypeID uuid.UUID) (orders.Order, money.Total) {
		cloned := opened
		cloned.Items = slices.Clone(opened.Items)
		percent := discounts[cardTypeID]
		members := membersByType[cardTypeID]
		receivable, discount, net := money.Total{}, money.Total{}, money.Total{}
		for i := range cloned.Items {
			line := &cloned.Items[i]
			if line.RemovedAt != nil {
				continue
			}
			line.Discount = money.Amount{}
			if line.PriceSource != "manual" {
				var mp *money.Amount
				if p, ok := members[line.ItemID]; ok {
					mp = &p
				}
				if catalog.UseMemberPrice(discountable[line.ItemID], mp, line.Price, memberRule) {
					line.Price = *mp
					line.PriceSource = "member"
					line.CardTypeID = &cardTypeID
					line.LevelID = nil
				} else if discountable[line.ItemID] && percent != nil {
					line.Discount = line.Price.Discount(*percent)
				}
			}
			receivable = receivable.AddProduct(line.Price, 1)
			discount = discount.AddProduct(line.Discount, 1)
			amt, _ := line.Price.Apply(money.Amount{}.Sub(line.Discount))
			net = net.AddProduct(amt, 1)
		}
		cloned.Receivable, cloned.Discount, cloned.Net = receivable.Format(), discount.Format(), net.Format()
		return cloned, net
	}
	chosenID := usableIDs[0]
	if explicitCard == nil && len(usableIDs) > 1 {
		nets := map[uuid.UUID]money.Total{}
		if rules.CardSelection() == "by_discount" {
			for _, id := range usableIDs {
				_, n := priceWith(snapshots[id].CardTypeID)
				nets[id] = n
			}
		}
		slices.SortFunc(usableIDs, func(a, b uuid.UUID) int {
			var n int
			if rules.CardSelection() == "by_discount" {
				n = nets[a].CmpTotal(nets[b])
			} else {
				n = snapshots[a].Balance.CmpTotal(snapshots[b].Balance)
			}
			if n != 0 {
				return n
			}
			return snapshots[a].CompareSelectionTie(snapshots[b])
		})
		chosenID = usableIDs[0]
	}
	priced, _ := priceWith(snapshots[chosenID].CardTypeID)
	return priced, nil
}

func customerDisplayName(c *dbgen.Customer) string {
	if c != nil && c.Name != nil && *c.Name != "" {
		return *c.Name
	}
	return "顾客"
}

func checkoutSummary(customer *dbgen.Customer, net string, ps []orders.PaymentInput) string {
	methods := make([]string, 0, len(ps))
	for _, p := range ps {
		methods = append(methods, paymethod.Label(p.Method))
	}
	way := strings.Join(methods, "+")
	if way == "" {
		way = "团购抵扣"
	}
	return fmt.Sprintf("结账：%s，实收 %s 元（%s）", customerDisplayName(customer), net, way)
}

func bindPayments(t *slotfill.Targets, paths paymentPaths, list []slotfill.FillPayment) {
	for i, p := range list {
		path := paths.at(i)
		t.Ref(path+".card", "", p.Card)
		t.Ref(path+".count_item", "", p.CountItem)
		t.Ref(path+".red_packet", "", p.RedPacket)
	}
}

func bindCheckout(s *slotfill.CheckoutSlots, t *slotfill.Targets) {
	t.ID("order_id", "order_id", &s.OrderID)
	t.Ref("customer", "customer_id", s.Customer)
	bindPayments(t, paymentPaths{}, s.Payments)
}
