package orders

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/cards"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/payments"
	"github.com/wzhlinhai/salon/backend/internal/performance"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/postingguard"
	"github.com/wzhlinhai/salon/backend/internal/rotation"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func registerCheckout(r *ops.Registry) {
	ops.Register(r, ops.Operation[CheckoutOrdersInput, OrderList]{Name: "checkout_orders", Summary: "一张或几张挂单一起结账并登记支付", Kind: ops.Write, Permission: perm.PaymentCollect, AI: ops.AIDraft, HighRisk: true, Preview: previewCheckoutOrders, Compaction: ops.CompactionMeta{Entity: "order", MutatesAmount: []string{"order_id", "order_ids"}}, Handle: checkoutOrders})
}

// checkoutRequest 检查结账请求本身（不重复的单、各单支付字段），返回单 ID 和用到的红包 ID。
func checkoutRequest(in *CheckoutOrdersInput) (ids, packetIDs []uuid.UUID, err error) {
	ids = make([]uuid.UUID, len(in.Orders))
	seen := map[uuid.UUID]bool{}
	for i, order := range in.Orders {
		if seen[order.OrderID] {
			return nil, nil, ops.Rule("同一张单不能重复结账")
		}
		seen[order.OrderID] = true
		ids[i] = order.OrderID
	}
	inputs := make([][]payments.Input, len(in.Orders))
	for i, order := range in.Orders {
		inputs[i] = paymentInputs(order.Payments)
		for _, payment := range order.Payments {
			if payment.RedPacketID != nil {
				packetIDs = append(packetIDs, *payment.RedPacketID)
			}
		}
	}
	if err := payments.Validate(inputs); err != nil {
		return nil, nil, err
	}
	return ids, packetIDs, nil
}

// checkoutPrepared 是结账在写入之前算出的全部结果：营业日、各单规则、锁定（或只读）的卡和红包、各单的结账计划。
type checkoutPrepared struct {
	day    time.Time
	rules  []settings.Rules
	orders []Order
	pay    *payments.Checkout
	plans  []checkoutPlan
}

// prepareCheckout 做结账里写入之前的全部检查和计算。lock 为真时加行锁（正式结账）；
// 为假时只读，规则和计算完全相同（草稿预览在只读事务里运行）。
func prepareCheckout(ctx context.Context, env ops.Env, in *CheckoutOrdersInput, rows []dbgen.Order, ids, packetIDs []uuid.UUID, lock bool) (*checkoutPrepared, error) {
	orders, err := views(ctx, env, rows)
	if err != nil {
		return nil, err
	}
	today, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return nil, err
	}
	day := today
	backfill := false
	for i, row := range rows {
		orderDay := today
		if row.Backfill {
			orderDay = row.BusinessDate.Time
			backfill = true
		}
		if i == 0 {
			day = orderDay
		} else if !orderDay.Equal(day) {
			return nil, ops.Rule("一次结账只能是同一个营业日")
		}
	}
	// 正常结账只查锁月（不查封账：未结挂单可进新月结账），补录单按纸单营业日查完整锁月（开店月下限+未锁定）。
	// lock=false 只在只读预览里出现，闸门不加咨询锁（见 postingguard.Check）。
	kind := postingguard.CheckoutCurrent
	if backfill {
		kind = postingguard.CheckoutBackfill
	}
	if lock {
		if err := postingguard.Guard(ctx, env.Q, env.Caller.StoreID, day, kind); err != nil {
			return nil, err
		}
	} else if err := postingguard.Check(ctx, env.Q, env.Caller.StoreID, day, kind); err != nil {
		return nil, err
	}
	for i, row := range rows {
		for _, payment := range in.Orders[i].Payments {
			if payment.Method != "debt" {
				continue
			}
			// 结账先锁单，合并先锁顾客再改挂单；这里锁顾客会倒置锁序。
			// 补手机号只会让顾客变为已识别，无锁读取不会放过未识别挂账。
			customer, err := env.Q.GetCustomer(ctx, row.CustomerID)
			if err != nil {
				return nil, err
			}
			if customer.Phone == nil {
				return nil, ops.Rule("未识别顾客不能挂账，请先补手机号")
			}
		}
	}
	rules := make([]settings.Rules, len(rows))
	cardIDs := []uuid.UUID{}
	candidates := make([][]uuid.UUID, len(rows))
	candidateIDs := []uuid.UUID{}
	for i, row := range rows {
		rules[i], err = settings.LoadSnapshot(ctx, env.Q, env.Caller.StoreID, row.SettingsSnapshotID)
		if err != nil {
			return nil, err
		}
		explicit := []uuid.UUID{}
		unspecified := false
		for _, payment := range in.Orders[i].Payments {
			if payment.CardID != nil {
				explicit = append(explicit, *payment.CardID)
			}
			if payment.Method == "card" && payment.CardID == nil {
				unspecified = true
			}
		}
		cardIDs = append(cardIDs, explicit...)
		if unspecified {
			if rules[i].CardSelection() == "manual" {
				return nil, ops.Rule("卡余额支付要选卡")
			}
			candidates[i], err = cards.SelectionCandidates(ctx, env, row.CustomerID, explicit)
			if err != nil {
				return nil, err
			}
			candidateIDs = append(candidateIDs, candidates[i]...)
		}
	}
	var pay *payments.Checkout
	if lock {
		pay, err = payments.Lock(ctx, env, cardIDs, candidateIDs, packetIDs, day)
	} else {
		pay, err = payments.Peek(ctx, env, cardIDs, candidateIDs, packetIDs, day)
	}
	if err != nil {
		return nil, err
	}
	groupbuy, err := checkoutGroupbuys(ctx, env, ids, lock)
	if err != nil {
		return nil, err
	}
	snapshots := pay.Snapshots()
	inputs := make([]checkoutOrder, len(orders))
	for i, order := range orders {
		inputs[i] = checkoutOrder{order: order, rules: checkoutRules{rules[i].CardSelection(), rules[i].MemberPriceRule(), rules[i].OthersCardPayment()}, candidates: candidates[i], groupbuy: groupbuy[order.ID], payments: in.Orders[i].Payments}
	}
	if err := checkExplicitCards(snapshots, inputs); err != nil {
		return nil, err
	}
	// 保留原加载范围：首笔显式卡余额支付的类型，以及首次过滤通过的候选类型。
	pricingTypes := make([]*uuid.UUID, len(rows))
	typeIDs := []uuid.UUID{}
	for i, row := range rows {
		candidates[i] = usableCandidates(candidates[i], snapshots, row.CustomerID, day)
		for _, id := range candidates[i] {
			typeIDs = append(typeIDs, snapshots[id].CardTypeID)
		}
		for _, payment := range in.Orders[i].Payments {
			if payment.CardID == nil {
				continue
			}
			card := snapshots[*payment.CardID]
			if payment.Method == "card" && pricingTypes[i] == nil {
				pricingTypes[i] = new(card.CardTypeID)
				typeIDs = append(typeIDs, *pricingTypes[i])
			}
		}
	}
	pricingOrders := []Order{}
	for i, order := range orders {
		if pricingTypes[i] != nil || len(candidates[i]) > 0 {
			pricingOrders = append(pricingOrders, order)
		}
	}
	var types map[uuid.UUID]dbgen.CardType
	var lines map[uuid.UUID]linePricing
	var members map[uuid.UUID]map[uuid.UUID]money.Amount
	if len(pricingOrders) > 0 {
		types, lines, members, err = pricingData(ctx, env, pricingOrders, typeIDs, lock)
		if err != nil {
			return nil, err
		}
	}
	state := checkoutState{cards: snapshots, discounts: map[uuid.UUID]*money.Percent{}, lines: lines, members: members, day: day}
	for id, cardType := range types {
		state.discounts[id] = cardType.DiscountPercent
	}
	plans, err := planCheckout(state, inputs)
	if err != nil {
		return nil, err
	}
	return &checkoutPrepared{day: day, rules: rules, orders: orders, pay: pay, plans: plans}, nil
}

// checkoutGroupbuys 读各单关联的团购券；lock 为真时同时锁住这些行。
func checkoutGroupbuys(ctx context.Context, env ops.Env, ids []uuid.UUID, lock bool) (map[uuid.UUID][]checkoutGroupbuy, error) {
	type redemption struct {
		ID                        uuid.UUID
		OrderID                   *uuid.UUID
		DealName, Platform        string
		PurchasePrice, StorePrice *money.Amount
	}
	var all []redemption
	if lock {
		rows, err := env.Q.LockOrderRedemptions(ctx, dbgen.LockOrderRedemptionsParams{StoreID: env.Caller.StoreID, OrderIds: ids})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			all = append(all, redemption{r.ID, r.OrderID, r.DealName, r.Platform, r.PurchasePrice, r.StorePrice})
		}
	} else {
		rows, err := env.Q.ListOrderRedemptions(ctx, dbgen.ListOrderRedemptionsParams{StoreID: env.Caller.StoreID, OrderIds: ids})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			all = append(all, redemption{r.ID, r.OrderID, r.DealName, r.Platform, r.PurchasePrice, r.StorePrice})
		}
	}
	out := map[uuid.UUID][]checkoutGroupbuy{}
	for _, row := range all {
		if row.OrderID == nil || row.PurchasePrice == nil || row.StorePrice == nil {
			continue
		}
		out[*row.OrderID] = append(out[*row.OrderID], checkoutGroupbuy{RedemptionID: row.ID, DealName: row.DealName, Platform: row.Platform, PurchasePrice: *row.PurchasePrice, StorePrice: *row.StorePrice})
	}
	return out, nil
}

func checkoutOrders(ctx context.Context, env ops.Env, in *CheckoutOrdersInput) (*OrderList, error) {
	ids, packetIDs, err := checkoutRequest(in)
	if err != nil {
		return nil, err
	}
	after, err := change(ctx, env, "checkout_orders", "open", ids, func(rows []dbgen.Order) error {
		prepared, err := prepareCheckout(ctx, env, in, rows, ids, packetIDs, true)
		if err != nil {
			return err
		}
		checkout, err := env.Q.CreateCheckout(ctx, dbgen.CreateCheckoutParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, BusinessDate: pgtype.Date{Time: prepared.day, Valid: true}, CheckedOutBy: env.Caller.StaffID, At: pgtype.Timestamptz{Time: env.Now, Valid: true}})
		if err != nil {
			return err
		}
		for i, plan := range prepared.plans {
			for _, line := range plan.changedLines {
				if err := env.Q.UpdateOrderItemPricing(ctx, dbgen.UpdateOrderItemPricingParams{ID: line.ID, Price: line.Price, PriceSource: line.PriceSource, LevelID: line.LevelID, CardTypeID: line.CardTypeID, Discount: line.Discount}); err != nil {
					return err
				}
			}
			items := make(map[uuid.UUID]uuid.UUID, len(plan.order.Items))
			for _, line := range plan.order.Items {
				items[line.ID] = line.ItemID
			}
			if err := prepared.pay.Record(ctx, checkout.ID, rows[i], items, prepared.rules[i], paymentInputs(plan.payments)); err != nil {
				return err
			}
			member, err := cards.HasValidCard(ctx, env.Q, env.Caller.StoreID, rows[i].CustomerID, prepared.day)
			if err != nil {
				return err
			}
			if err := performance.RecordCheckout(ctx, env, performance.CheckoutInput{Member: member, CheckoutID: checkout.ID, BusinessDate: prepared.day, OrderID: rows[i].ID, SettingsSnapshotID: rows[i].SettingsSnapshotID, Rules: prepared.rules[i], Lines: performanceLines(plan.order), Designated: rows[i].Designated, Gender: rows[i].Gender}); err != nil {
				return err
			}

			if err := env.Q.UpdateOrderStatus(ctx, dbgen.UpdateOrderStatusParams{StoreID: env.Caller.StoreID, ID: rows[i].ID, Status: "paid", CheckoutID: &checkout.ID}); err != nil {
				return err
			}
			// 补录单不推进今天的轮牌：它不是今天实际发生的服务。
			if !rows[i].Backfill {
				if err := rotation.AdvanceAfterCheckout(ctx, env, rows[i].ID); err != nil {
					return err
				}
			}
			rows[i].Status = "paid"
			rows[i].CheckoutID = &checkout.ID
			if err := resolveOrderSubject(ctx, env, rows[i].ID); err != nil {
				return err
			}
		}
		return prepared.pay.Finish(ctx)
	}, env.Now)
	if err != nil {
		return nil, err
	}
	return &OrderList{Items: after}, nil
}

func paymentInputs(in []PaymentInput) []payments.Input {
	out := make([]payments.Input, len(in))
	for i, p := range in {
		out[i] = payments.Input(p)
	}
	return out
}
