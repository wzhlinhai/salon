package orders

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/wzhlinhai/salon/backend/internal/cards"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func registerPreview(r *ops.Registry) {
	ops.Register(r, ops.Operation[PreviewCheckoutInput, PreviewCheckout]{Name: "preview_checkout", Summary: "按计价卡试算一张挂单的价格、持卡折扣和实收", Kind: ops.Read, Permission: perm.PaymentCollect, AI: ops.AIDirect, Handle: previewCheckout})
}

func previewCheckout(ctx context.Context, env ops.Env, in *PreviewCheckoutInput) (*PreviewCheckout, error) {
	if in.AutoCard && in.CardID != nil {
		return nil, ops.Rule("指定了卡就不用按规则选卡")
	}
	row, err := env.Q.GetOrder(ctx, dbgen.GetOrderParams{StoreID: env.Caller.StoreID, ID: in.OrderID})
	if err != nil {
		return nil, ops.RowError(err)
	}
	if row.Status == "voided" {
		return nil, ops.Rule("单已撤")
	}
	if row.Status == "paid" {
		return nil, ops.Rule("单已结账")
	}
	if row.Status == "merged" {
		return nil, ops.Rule("单已合并，请在合并后的单上操作")
	}
	order, err := view(ctx, env, row)
	if err != nil {
		return nil, err
	}
	rules, err := settings.LoadSnapshot(ctx, env.Q, env.Caller.StoreID, row.SettingsSnapshotID)
	if err != nil {
		return nil, err
	}
	if in.AutoCard && rules.CardSelection() == "manual" {
		return nil, ops.Rule("门店是手动选卡，请指定卡")
	}
	day, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return nil, err
	}
	// 补录单按纸单的营业日试算卡有效期、会员价和次卡可用性，与结账一致。
	if row.Backfill {
		day = row.BusinessDate.Time
	}
	candidates := []uuid.UUID{}
	used := map[uuid.UUID]*cards.PaymentCard{}
	if in.AutoCard {
		candidates, err = cards.SelectionCandidates(ctx, env, row.CustomerID, nil)
		if err != nil {
			return nil, err
		}
		used, err = cards.PaymentCards(ctx, env, nil, day, candidates...)
		if err != nil {
			return nil, err
		}
	}
	typeIDs := []uuid.UUID{}
	if in.CardID != nil {
		used, err = cards.PaymentCards(ctx, env, []uuid.UUID{*in.CardID}, day)
		if err != nil {
			return nil, err
		}
		typeIDs = append(typeIDs, used[*in.CardID].CardTypeID())
	}
	snapshots := make(map[uuid.UUID]cards.CardSnapshot, len(used))
	for id, card := range used {
		snapshots[id] = card.Snapshot()
	}
	candidates = usableCandidates(candidates, snapshots, row.CustomerID, day)
	for _, id := range candidates {
		typeIDs = append(typeIDs, used[id].CardTypeID())
	}
	types, lines, members, err := pricingData(ctx, env, []Order{*order}, typeIDs, false)
	if err != nil {
		return nil, err
	}
	state := checkoutState{cards: snapshots, discounts: map[uuid.UUID]*money.Percent{}, lines: lines, members: members, day: day}
	for id, cardType := range types {
		state.discounts[id] = cardType.DiscountPercent
	}
	out, pricingCardID, err := quoteOrder(state, checkoutOrder{order: *order, rules: checkoutRules{rules.CardSelection(), rules.MemberPriceRule(), rules.OthersCardPayment()}, candidates: candidates}, in.CardID, in.AutoCard)
	if err != nil {
		return nil, err
	}
	redemptions, err := env.Q.ListOrderRedemptions(ctx, dbgen.ListOrderRedemptionsParams{StoreID: env.Caller.StoreID, OrderIds: []uuid.UUID{row.ID}})
	if err != nil {
		return nil, err
	}
	groupbuyLines := make([]checkoutGroupbuy, 0, len(redemptions))
	for _, redemption := range redemptions {
		if redemption.PurchasePrice == nil || redemption.StorePrice == nil {
			continue
		}
		groupbuyLines = append(groupbuyLines, checkoutGroupbuy{RedemptionID: redemption.ID, DealName: redemption.DealName, Platform: redemption.Platform, PurchasePrice: *redemption.PurchasePrice, StorePrice: *redemption.StorePrice})
	}
	var net money.Amount
	if err := net.Scan(out.Net.Format()); err != nil {
		return nil, err
	}
	paid, _ := groupbuyPayments(groupbuyLines, net)
	out.Payments = make([]OrderPayment, 0, len(paid))
	groupbuyTotal := money.Total{}
	for _, payment := range paid {
		out.Payments = append(out.Payments, OrderPayment{Method: payment.Method, Amount: payment.Amount, CouponRedemptionID: payment.CouponRedemptionID})
		groupbuyTotal = groupbuyTotal.AddProduct(payment.Amount, 1)
	}
	// 计价卡原因：#709 让前端只显示后端结论。显式选了卡是 explicit；auto_card 命中规则是 auto（没有可用卡时后端 quoteOrder 已拒）。
	reason := "none"
	if in.CardID != nil {
		reason = "explicit"
	} else if in.AutoCard && pricingCardID != nil {
		reason = "auto"
	}
	// 每个未去掉项目行可用的次卡（剩余付费+赠送次数 > 0、卡未过期且为次卡/套餐）。与结账一致按订单营业日、本店顾客；
	// 没有 customer.view 不列顾客的卡。行为只读：RemainingCounts / ListCustomerCards。
	countOptions, err := previewCountOptions(ctx, env, row, out, day)
	if err != nil {
		return nil, err
	}
	// 待收：实收减团购抵扣，再减本次打算用次卡抵扣的金额（不小于 0）。金额只按后端算出的该行该卡可用抵扣（countOptions），
	// 不接受前端金额；同一（行,卡）重复只算一次，已不可用的不作抵扣（frontend 据新 count_options 去掉该行）。不改任何数据。
	expectedCash := previewExpectedCash(net, groupbuyTotal, in.CountPayments, countOptions)
	return &PreviewCheckout{Order: out, PricingCardID: pricingCardID, PricingCardReason: reason, ExpectedCash: expectedCash, CountOptions: countOptions}, nil
}

// previewExpectedCash 算待收金额（分）：net（实收）− 团购抵扣 − 本次提交的次卡抵扣（金额取后端 countOptions 对该行该卡的金额，
// 同一对只算一次），小于 0 取 0。待收不是收入、可能大于单笔上限，由分转 Amount。
func previewExpectedCash(net money.Amount, groupbuy money.Total, countPayments []PreviewCountPayment, options []PreviewCountOption) money.Amount {
	type pair struct{ line, card uuid.UUID }
	amounts := map[pair]money.Amount{}
	for _, o := range options {
		amounts[pair{o.OrderItemID, o.CardID}] = o.Amount
	}
	remaining := net.Fen() - groupbuy.Fen()
	seen := map[pair]bool{}
	for _, cp := range countPayments {
		key := pair{cp.OrderItemID, cp.CardID}
		if seen[key] {
			continue
		}
		seen[key] = true
		remaining -= amounts[key].Fen()
	}
	if remaining <= 0 {
		return money.Amount{}
	}
	return money.FromFenUnchecked(remaining)
}

// previewCountOptions 是试算的次卡可用清单（#709）：对每个未去掉的项目行列出顾客当前有效、未过期、该项目剩余次数 > 0 的次卡，
// 附带当前计价下的抵扣金额（该行 price - discount，不小于 0）。可用性判断只调 cards.CountUsable。
func previewCountOptions(ctx context.Context, env ops.Env, row dbgen.Order, out Order, day time.Time) ([]PreviewCountOption, error) {
	options := []PreviewCountOption{}
	if !env.Caller.Has(perm.CustomerView) {
		return options, nil
	}
	cardsRows, err := env.Q.ListCustomerCards(ctx, dbgen.ListCustomerCardsParams{StoreID: env.Caller.StoreID, CustomerID: row.CustomerID})
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(cardsRows))
	for _, c := range cardsRows {
		if c.Card.Status == "active" && (c.Kind == cards.CountCard || c.Kind == cards.Package) {
			ids = append(ids, c.Card.ID)
		}
	}
	if len(ids) == 0 {
		return options, nil
	}
	countRows, err := env.Q.RemainingCounts(ctx, ids)
	if err != nil {
		return nil, err
	}
	byCard := map[uuid.UUID][]dbgen.RemainingCountsRow{}
	for _, cr := range countRows {
		byCard[cr.CardItem.CardID] = append(byCard[cr.CardItem.CardID], cr)
	}
	for _, line := range out.Items {
		if line.RemovedAt != nil {
			continue
		}
		amount := previewLineAmount(line.Price, line.Discount)
		for _, c := range cardsRows {
			if c.Card.Status != "active" || (c.Kind != cards.CountCard && c.Kind != cards.Package) {
				continue
			}
			for _, cr := range byCard[c.Card.ID] {
				if cr.CardItem.ItemID != line.ItemID {
					continue
				}
				if !cards.CountUsable(c.Kind, c.Card.ExpiresOn, day, c.Card.Status, cr.PaidAfter, cr.GiftAfter) {
					continue
				}
				options = append(options, PreviewCountOption{
					OrderItemID: line.ID, CardID: c.Card.ID, CardTypeID: c.Card.CardTypeID, CardTypeName: c.CardTypeName,
					PaidRemaining: cr.PaidAfter, GiftRemaining: cr.GiftAfter, Remaining: cr.PaidAfter + cr.GiftAfter, Amount: amount,
				})
			}
		}
	}
	return options, nil
}

// previewLineAmount 返回一行折后抵扣金额：price - discount，小于 0 取 0。
// line.Discount 是 Amount（非负优惠额），用分相减避免货币类型上限。
func previewLineAmount(price, discount money.Amount) money.Amount {
	left := price.Fen() - discount.Fen()
	if left <= 0 {
		return money.Amount{}
	}
	return money.FromFenUnchecked(left)
}
