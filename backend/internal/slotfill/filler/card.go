package filler

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/cards"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/salepayments"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/slotfill"
)

type cardFill struct {
	outcome
	slots slotfill.CardSlots

	customer     *dbgen.Customer
	cardType     *dbgen.CardType
	customerCard *dbgen.ListCustomerCardsRow
	salesIDs     []uuid.UUID
	salesNames   []string
}

func cloneCardSlots(in slotfill.CardSlots) slotfill.CardSlots {
	out := in
	if in.Customer != nil {
		c := *in.Customer
		out.Customer = &c
	}
	if in.CardType != nil {
		ct := *in.CardType
		out.CardType = &ct
	}
	if in.Card != nil {
		c := *in.Card
		out.Card = &c
	}
	if in.Principal != nil {
		p := *in.Principal
		out.Principal = &p
	}
	if in.Bonus != nil {
		b := *in.Bonus
		out.Bonus = &b
	}
	if len(in.SalesStaff) > 0 {
		out.SalesStaff = append([]slotfill.FillRef(nil), in.SalesStaff...)
	}
	if len(in.Payments) > 0 {
		out.Payments = make([]slotfill.FillSalePayment, len(in.Payments))
		for i, p := range in.Payments {
			out.Payments[i] = p
			if p.Amount != nil {
				a := *p.Amount
				out.Payments[i].Amount = &a
			}
		}
	}
	if in.Points != nil {
		pt := *in.Points
		out.Points = &pt
	}
	if in.ExpiresOn != nil {
		ex := *in.ExpiresOn
		out.ExpiresOn = &ex
	}
	return out
}

func (f *cardFill) card() slotfill.FillCard {
	slots := f.slots
	return slotfill.FillCard{Op: slotfill.OpFillCard, Card: &slots}
}

// fillCardSlots 解析开卡、充值、调卡槽位：先按目标操作核对调用者权限，再解析顾客、卡类型/顾客有效卡、业绩员工，
// 自动构造合计等于应收的 payments 后起草 open_card、recharge_card 或 adjust_card。
func fillCardSlots(ctx context.Context, env ops.Env, registry *ops.Registry, in slotfill.CardSlots) (*FillResult, error) {
	var targetOp string
	switch in.Action {
	case "open":
		targetOp = "open_card"
	case "recharge":
		targetOp = "recharge_card"
	case "adjust":
		targetOp = "adjust_card"
	default:
		return nil, &ops.ToolError{Messages: []string{"action 只能是 open、recharge 或 adjust"}}
	}
	if err := registry.Authorize(env.Caller, targetOp); err != nil {
		return nil, err
	}
	f := &cardFill{slots: cloneCardSlots(in)}
	if f.slots.Customer == nil {
		f.miss("customer", "给哪位顾客办理？")
	} else {
		cust, err := f.customerSlot(ctx, env, f.slots.Customer, "可以说手机号。")
		if err != nil {
			return nil, err
		}
		f.customer = cust
	}
	switch f.slots.Action {
	case "open":
		return f.openCard(ctx, env, registry)
	case "recharge":
		return f.rechargeCard(ctx, env, registry)
	default:
		return f.adjustCard(ctx, env, registry)
	}
}

func (f *cardFill) openCard(ctx context.Context, env ops.Env, registry *ops.Registry) (*FillResult, error) {
	if err := f.resolveCardType(ctx, env, true); err != nil {
		return nil, err
	}
	if err := f.resolveSalesStaff(ctx, env); err != nil {
		return nil, err
	}
	principal := money.Amount{}
	if f.slots.Principal != nil {
		principal = *f.slots.Principal
	} else if f.cardType != nil && f.cardType.Kind != cards.CountCard {
		f.miss("principal", "开卡充多少本金？")
	}
	var expected money.Total
	expected = expected.AddProduct(principal, 1)
	if f.cardType != nil {
		typeItems, err := env.Q.ListCardTypeItems(ctx, []uuid.UUID{f.cardType.ID})
		if err != nil {
			return nil, err
		}
		for _, ti := range typeItems {
			expected = expected.AddProduct(ti.CardTypeItem.UnitPrice, int64(ti.CardTypeItem.PaidCount))
		}
	}
	if expected.CmpTotal(money.Total{}) > 0 && len(f.slots.Payments) == 0 {
		f.miss("payments", "怎么收款（现金、微信、支付宝还是银联）？")
	}
	if out := f.unresolved(f.card()); out != nil {
		return out, nil
	}
	payments, err := buildSalePayments(f.slots.Payments, expected)
	if err != nil {
		return nil, err
	}
	bonus := money.Amount{}
	if f.slots.Bonus != nil {
		bonus = *f.slots.Bonus
	}
	params := cards.OpenCardInput{
		CustomerID: f.customer.ID,
		CardTypeID: f.cardType.ID,
		TopUpInput: cards.TopUpInput{
			Principal:     principal,
			Bonus:         bonus,
			SalesStaffIDs: f.salesIDs,
			Payments:      payments,
		},
	}
	summary := fmt.Sprintf("开卡：%s，%s，本金 %s 元", customerDisplayName(f.customer), f.cardType.Name, principal.Format())
	return f.draftCard(ctx, env, registry, "open_card", params, summary)
}

func (f *cardFill) rechargeCard(ctx context.Context, env ops.Env, registry *ops.Registry) (*FillResult, error) {
	if err := f.resolveCustomerCard(ctx, env); err != nil {
		return nil, err
	}
	if err := f.resolveSalesStaff(ctx, env); err != nil {
		return nil, err
	}
	if f.slots.Principal == nil {
		f.miss("principal", "充值多少本金？")
	}
	if f.slots.Principal != nil && f.slots.Principal.Cmp(money.Amount{}) > 0 && len(f.slots.Payments) == 0 {
		f.miss("payments", "怎么收款（现金、微信、支付宝还是银联）？")
	}
	if out := f.unresolved(f.card()); out != nil {
		return out, nil
	}
	expected := money.Total{}.AddProduct(*f.slots.Principal, 1)
	payments, err := buildSalePayments(f.slots.Payments, expected)
	if err != nil {
		return nil, err
	}
	bonus := money.Amount{}
	if f.slots.Bonus != nil {
		bonus = *f.slots.Bonus
	}
	params := cards.RechargeInput{
		CardID: f.customerCard.Card.ID,
		TopUpInput: cards.TopUpInput{
			Principal:     *f.slots.Principal,
			Bonus:         bonus,
			SalesStaffIDs: f.salesIDs,
			Payments:      payments,
		},
	}
	summary := fmt.Sprintf("充值：%s，%s，本金 %s 元", customerDisplayName(f.customer), f.customerCard.CardTypeName, f.slots.Principal.Format())
	return f.draftCard(ctx, env, registry, "recharge_card", params, summary)
}

func (f *cardFill) adjustCard(ctx context.Context, env ops.Env, registry *ops.Registry) (*FillResult, error) {
	if err := f.resolveCustomerCard(ctx, env); err != nil {
		return nil, err
	}
	if f.slots.CardType != nil {
		if err := f.resolveCardType(ctx, env, false); err != nil {
			return nil, err
		}
	}
	reason := strings.TrimSpace(f.slots.Reason)
	if reason == "" {
		f.miss("reason", "调整卡的原因是什么？")
	}
	if out := f.unresolved(f.card()); out != nil {
		return out, nil
	}
	params := cards.AdjustCardInput{
		CardID:    f.customerCard.Card.ID,
		Principal: f.slots.Principal,
		Bonus:     f.slots.Bonus,
		Points:    f.slots.Points,
		Reason:    reason,
	}
	if f.slots.ExpiresOn != nil {
		params.Expiry = &cards.CardExpiry{ExpiresOn: f.slots.ExpiresOn}
	}
	if f.cardType != nil {
		params.CardTypeID = idPtr(f.cardType.ID)
	}
	summary := fmt.Sprintf("调卡：%s，%s（%s）", customerDisplayName(f.customer), f.customerCard.CardTypeName, reason)
	return f.draftCard(ctx, env, registry, "adjust_card", params, summary)
}

func (f *cardFill) resolveCardType(ctx context.Context, env ops.Env, required bool) error {
	types, err := env.Q.ListCardTypes(ctx, env.Caller.StoreID)
	if err != nil {
		return err
	}
	var active []dbgen.CardType
	byID := map[uuid.UUID]dbgen.CardType{}
	for _, ct := range types {
		if ct.Active {
			active = append(active, ct)
			byID[ct.ID] = ct
		}
	}
	ref := f.slots.CardType
	if ref == nil {
		if !required {
			return nil
		}
		if len(active) == 1 {
			ct := active[0]
			f.cardType = &ct
			f.slots.CardType = &slotfill.FillRef{Text: ct.Name, ID: idPtr(ct.ID)}
			return nil
		}
		f.miss("card_type", "开哪种卡？")
		return nil
	}
	if ref.ID != nil {
		ct, ok := byID[*ref.ID]
		if !ok {
			return &ops.ToolError{Messages: []string{"card_type.id 不是本店启用的卡类型；不确定就不要填编号，只填卡类型名称"}}
		}
		f.cardType = &ct
		return nil
	}
	term := strings.TrimSpace(ref.Text)
	var exact, contains []dbgen.CardType
	for _, ct := range active {
		switch {
		case strings.EqualFold(ct.Name, term):
			exact = append(exact, ct)
		case term != "" && (strings.Contains(strings.ToLower(ct.Name), strings.ToLower(term)) || strings.Contains(strings.ToLower(term), strings.ToLower(ct.Name))):
			contains = append(contains, ct)
		}
	}
	matched := exact
	if len(matched) == 0 {
		matched = contains
	}
	switch len(matched) {
	case 0:
		f.miss("card_type", "没找到启用的卡类型"+quote(term)+"，开哪种卡？")
	case 1:
		ct := matched[0]
		f.cardType = &ct
		ref.ID = idPtr(ct.ID)
	default:
		cands := make([]candidate, len(matched))
		for i, ct := range matched {
			cands[i] = candidate{id: ct.ID, label: ct.Name}
		}
		field := cardField("card_type", ref.Text, cands)
		field.Question = "选哪一种卡类型？"
		f.fields = append(f.fields, field)
	}
	return nil
}

// matchCardKindTerm 把常见卡种泛称映射到 cards.Kind；非泛称返回空串。
func matchCardKindTerm(term string) string {
	switch {
	case strings.Contains(term, "储值"):
		return cards.StoredValue
	case strings.Contains(term, "次卡"):
		return cards.CountCard
	case strings.Contains(term, "套餐"):
		return cards.Package
	default:
		return ""
	}
}

// filterCustomerCards 按编号、卡类型名称（精确/包含）或卡种泛称（储值卡/次卡/套餐卡）在候选卡里收窄。
func filterCustomerCards(candidates []dbgen.ListCustomerCardsRow, ref *slotfill.FillRef) []dbgen.ListCustomerCardsRow {
	if ref == nil {
		return candidates
	}
	if ref.ID != nil {
		var byCardID, byTypeID []dbgen.ListCustomerCardsRow
		for _, row := range candidates {
			if row.Card.ID == *ref.ID {
				byCardID = append(byCardID, row)
			} else if row.Card.CardTypeID == *ref.ID {
				byTypeID = append(byTypeID, row)
			}
		}
		if len(byCardID) > 0 {
			return byCardID
		}
		return byTypeID
	}
	term := strings.TrimSpace(ref.Text)
	if term == "" {
		return candidates
	}
	var exact, contains []dbgen.ListCustomerCardsRow
	for _, row := range candidates {
		switch {
		case strings.EqualFold(row.CardTypeName, term):
			exact = append(exact, row)
		case strings.Contains(strings.ToLower(row.CardTypeName), strings.ToLower(term)) || strings.Contains(strings.ToLower(term), strings.ToLower(row.CardTypeName)):
			contains = append(contains, row)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	if len(contains) > 0 {
		return contains
	}
	if kind := matchCardKindTerm(term); kind != "" {
		var byKind []dbgen.ListCustomerCardsRow
		for _, row := range candidates {
			if row.Kind == kind {
				byKind = append(byKind, row)
			}
		}
		return byKind
	}
	return nil
}

func (f *cardFill) resolveCustomerCard(ctx context.Context, env ops.Env) error {
	if f.customer == nil {
		return nil
	}
	rows, err := env.Q.ListCustomerCards(ctx, dbgen.ListCustomerCardsParams{StoreID: env.Caller.StoreID, CustomerID: f.customer.ID})
	if err != nil {
		return err
	}
	day, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return err
	}
	var allActive, nonExpired []dbgen.ListCustomerCardsRow
	for _, row := range rows {
		if row.Card.Status != "active" {
			continue
		}
		allActive = append(allActive, row)
		if cardActiveOn(row.Card, day) {
			nonExpired = append(nonExpired, row)
		}
	}
	if ref := f.slots.Card; ref != nil && ref.ID != nil {
		for i := range allActive {
			if allActive[i].Card.ID == *ref.ID {
				f.customerCard = &allActive[i]
				return nil
			}
		}
		return &ops.ToolError{Messages: []string{"card.id 不是这位顾客的有效卡；不确定就不要填编号"}}
	}
	eligible := nonExpired
	if f.slots.Action == "adjust" && len(eligible) == 0 {
		eligible = allActive
	}
	if f.slots.Action == "recharge" {
		var rechargeable []dbgen.ListCustomerCardsRow
		for _, row := range eligible {
			if row.Kind != cards.CountCard {
				rechargeable = append(rechargeable, row)
			}
		}
		eligible = rechargeable
	}
	matched := eligible
	var filterRef *slotfill.FillRef
	switch {
	case f.slots.Card != nil && strings.TrimSpace(f.slots.Card.Text) != "":
		filterRef = f.slots.Card
	case f.slots.Action == "recharge" && f.slots.CardType != nil && (f.slots.CardType.ID != nil || strings.TrimSpace(f.slots.CardType.Text) != ""):
		filterRef = f.slots.CardType
		f.slots.CardType = nil
	case f.slots.Action == "adjust" && f.slots.Card == nil && f.slots.CardType != nil && (f.slots.Principal != nil || f.slots.Bonus != nil || f.slots.Points != nil || f.slots.ExpiresOn != nil):
		// 调卡时带了余额/积分/有效期修改且省略了 card，若 card_type 匹配顾客名下已有卡，视作指代要调的那张卡而不是改卡类型。
		if byType := filterCustomerCards(eligible, f.slots.CardType); len(byType) > 0 {
			matched = byType
			f.slots.Card = f.slots.CardType
			f.slots.CardType = nil
		}
	}
	if filterRef != nil {
		byRef := filterCustomerCards(eligible, filterRef)
		if len(byRef) == 0 {
			label := strings.TrimSpace(filterRef.Text)
			if label == "" {
				label = "指定类型"
			}
			f.miss("card", customerDisplayName(f.customer)+"没有匹配"+quote(label)+"的有效卡。")
			return nil
		}
		matched = byRef
	}
	switch len(matched) {
	case 0:
		if f.slots.Action == "recharge" && len(nonExpired) > 0 {
			f.miss("card", customerDisplayName(f.customer)+"名下没有可充值的有效卡（次卡不能充值）。")
		} else {
			f.miss("card", customerDisplayName(f.customer)+"名下没有有效卡。")
		}
	case 1:
		row := matched[0]
		f.customerCard = &row
		f.slots.Card = &slotfill.FillRef{Text: row.CardTypeName, ID: idPtr(row.Card.ID)}
	default:
		cands := make([]candidate, len(matched))
		for i, row := range matched {
			bal := money.Total{}.AddProduct(row.PrincipalAfter, 1).AddProduct(row.BonusAfter, 1)
			cands[i] = candidate{id: row.Card.ID, label: row.CardTypeName, hint: "余额 " + bal.Format() + " 元"}
		}
		if f.slots.Card == nil {
			text := "会员卡"
			if filterRef != nil && strings.TrimSpace(filterRef.Text) != "" {
				text = strings.TrimSpace(filterRef.Text)
			}
			f.slots.Card = &slotfill.FillRef{Text: text}
		}
		field := cardField("card", f.slots.Card.Text, cands)
		field.Question = customerDisplayName(f.customer) + "有多张卡，操作哪一张？"
		f.fields = append(f.fields, field)
	}
	return nil
}

func (f *cardFill) resolveSalesStaff(ctx context.Context, env ops.Env) error {
	if len(f.slots.SalesStaff) == 0 {
		f.miss("sales_staff", "业绩归属哪位员工？")
		return nil
	}
	seen := map[uuid.UUID]bool{}
	for i := range f.slots.SalesStaff {
		got, err := f.staffSlot(ctx, env, &f.slots.SalesStaff[i], fmt.Sprintf("sales_staff[%d]", i))
		if err != nil {
			return err
		}
		if got != nil && !seen[got.id] {
			seen[got.id] = true
			f.salesIDs = append(f.salesIDs, got.id)
			f.salesNames = append(f.salesNames, got.label)
		}
	}
	return nil
}

func buildSalePayments(in []slotfill.FillSalePayment, expected money.Total) ([]salepayments.Payment, error) {
	if expected.CmpTotal(money.Total{}) == 0 {
		return []salepayments.Payment{}, nil
	}
	out := make([]salepayments.Payment, len(in))
	var explicit money.Total
	autoIdx := -1
	for i, p := range in {
		out[i].Method = p.Method
		if p.Amount != nil {
			out[i].Amount = *p.Amount
			explicit = explicit.AddProduct(*p.Amount, 1)
		} else {
			if autoIdx >= 0 {
				return nil, &ops.ToolError{Messages: []string{"组合收款最多只能有一笔省略金额，其余笔请写明金额"}}
			}
			autoIdx = i
		}
	}
	if autoIdx >= 0 {
		if expected.CmpTotal(explicit) < 0 {
			return nil, ops.Rule("收款合计超过了应收金额")
		}
		diff := expected
		for _, p := range in {
			if p.Amount != nil {
				diff = diff.Deduct(*p.Amount)
			}
		}
		var rem money.Amount
		if err := rem.Scan(diff.Format()); err != nil {
			return nil, err
		}
		out[autoIdx].Amount = rem
	}
	return out, nil
}

func (f *cardFill) draftCard(ctx context.Context, env ops.Env, registry *ops.Registry, operation string, params any, summary string) (*FillResult, error) {
	if f.slots.Summary != "" {
		summary = f.slots.Summary
	}
	if utf8.RuneCountInString(summary) > 200 {
		summary = string([]rune(summary)[:199]) + "…"
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	d, err := drafts.Create(ctx, registry, env, operation, raw, f.slots.Utterance, summary)
	if err != nil {
		return nil, err
	}
	return &FillResult{Status: StatusDrafted, Draft: d}, nil
}
