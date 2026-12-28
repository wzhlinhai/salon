package cards

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/audit"
	"github.com/wzhlinhai/salon/backend/internal/customers"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/performance"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/salepayments"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

// Register 声明卡类型、开卡、充值和卡流水操作。
func Register(r *ops.Registry) {
	ops.Register(r, ops.Operation[ListCardPointsInput, PointsLedgerList]{Name: "list_card_points", Summary: "查看积分流水", Kind: ops.Read, Permission: perm.CustomerView, AI: ops.AIDirect, Deferred: true, Handle: listCardPoints})
	registerRefunds(r)
	registerUpgrades(r)
	registerTransfers(r)
	ops.Register(r, ops.Operation[ListCardCountsInput, CardCountList]{Name: "list_card_counts", Summary: "查看次数流水", Kind: ops.Read, Permission: perm.CustomerView, AI: ops.AIDirect, Deferred: true, Handle: listCardCounts})
	ops.Register(r, ops.Operation[AdjustCardInput, Card]{Name: "adjust_card", Summary: "更正卡并追加调整单", Kind: ops.Write, Permission: perm.CardAdjust, AI: ops.AIDraft, HighRisk: true, Preview: previewAdjustCard, Compaction: ops.CompactionMeta{Entity: "card", MutatesAmount: []string{"card_id", "id"}}, Handle: adjustCard})
	ops.Register(r, ops.Operation[ListCardAdjustmentsInput, CardAdjustmentList]{Name: "list_card_adjustments", Summary: "查看卡调整单", Kind: ops.Read, Permission: perm.CustomerView, AI: ops.AIDirect, Deferred: true, Handle: listCardAdjustments})
	ops.Register(r, ops.Operation[ListCardTypesInput, CardTypeList]{Name: "list_card_types", Summary: "列出本店卡类型", Kind: ops.Read, Permission: ops.LoggedIn, AI: ops.AIDirect, Handle: listCardTypes})
	ops.Register(r, ops.Operation[CreateCardTypeInput, CardType]{Name: "create_card_type", Summary: "新建卡类型", Kind: ops.Write, Permission: perm.SettingsManage, AI: ops.AIDraft, RiskTier: ops.TierStandard, Handle: createCardType})
	ops.Register(r, ops.Operation[UpdateCardTypeInput, CardType]{Name: "update_card_type", Summary: "编辑或停用卡类型", Kind: ops.Write, Permission: perm.SettingsManage, AI: ops.AIDraft, RiskTier: ops.TierStandard, Handle: updateCardType})
	ops.Register(r, ops.Operation[OpenCardInput, Card]{Name: "open_card", Summary: "为顾客开卡并记录首次充值", Kind: ops.Write, Permission: perm.CardSell, AI: ops.AIDraft, HighRisk: true, Preview: previewOpenCard, Compaction: ops.CompactionMeta{Entity: "card"}, Handle: openCard})
	ops.Register(r, ops.Operation[RechargeInput, RechargeResult]{Name: "recharge_card", Summary: "充值并追加卡流水", Kind: ops.Write, Permission: perm.CardSell, AI: ops.AIDraft, HighRisk: true, Preview: previewRechargeCard, Compaction: ops.CompactionMeta{Entity: "card", MutatesAmount: []string{"card_id", "id"}}, Handle: rechargeCard})
	ops.Register(r, ops.Operation[ListCustomerCardsInput, CardList]{Name: "list_customer_cards", Summary: "查看顾客在发行门店的卡", Kind: ops.Read, Permission: perm.CustomerView, AI: ops.AIDirect, Handle: listCustomerCards})
	ops.Register(r, ops.Operation[ListCardLedgerInput, CardLedgerList]{Name: "list_card_ledger", Summary: "查看卡流水和业绩归属人", Kind: ops.Read, Permission: perm.CustomerView, AI: ops.AIDirect, Deferred: true, Handle: listCardLedger})
}
func listCardTypes(ctx context.Context, env ops.Env, _ *ListCardTypesInput) (*CardTypeList, error) {
	rows, err := env.Q.ListCardTypes(ctx, env.Caller.StoreID)
	if err != nil {
		return nil, err
	}
	out := &CardTypeList{Items: []CardType{}}
	for _, r := range rows {
		out.Items = append(out.Items, typeView(r))
	}
	if err := typeItems(ctx, env, out.Items); err != nil {
		return nil, err
	}
	return out, nil
}

func view(r dbgen.Card, name string, principal, bonus money.Amount) Card {
	return Card{Status: r.Status, ID: r.ID, CustomerID: r.CustomerID, CardTypeID: r.CardTypeID, CardTypeName: name, OpenedAt: r.OpenedAt.Time, ExpiresOn: dateView(r.ExpiresOn), Principal: principal, Bonus: bonus}
}
func cardView(ctx context.Context, env ops.Env, id uuid.UUID) (*Card, error) {
	rows, err := env.Q.CardViews(ctx, dbgen.CardViewsParams{StoreID: env.Caller.StoreID, Ids: []uuid.UUID{id}})
	if err != nil {
		return nil, rowError(err)
	}
	if len(rows) == 0 {
		return nil, ops.ErrNotFound
	}
	r := rows[0]
	out := view(r.Card, r.CardTypeName, r.PrincipalAfter, r.BonusAfter)
	out.Kind = r.Kind
	views := []Card{out}
	if err := fillCounts(ctx, env, views); err != nil {
		return nil, err
	}
	return &views[0], nil
}
func openCard(ctx context.Context, env ops.Env, in *OpenCardInput) (*Card, error) {
	now := env.Now
	day, err := cardPostingDay(ctx, env, now)
	if err != nil {
		return nil, err
	}
	if err := staff.LockSalesStaff(ctx, env, in.SalesStaffIDs); err != nil {
		return nil, err
	}
	_, err = customers.LockCardOpening(ctx, env, in.CustomerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.Rule("没有本店顾客")
	}
	if err != nil {
		return nil, err
	}
	ct, err := env.Q.ShareCardType(ctx, dbgen.ShareCardTypeParams{StoreID: env.Caller.StoreID, ID: in.CardTypeID})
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
	expires := ct.ValidityDate
	if ct.ValidityKind == "days_after_open" {
		expires = pgtype.Date{Time: day.AddDate(0, 0, int(*ct.ValidityDays)), Valid: true}
	}
	card, err := env.Q.CreateCard(ctx, dbgen.CreateCardParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, CustomerID: in.CustomerID, CardTypeID: in.CardTypeID, OpenedAt: pgtype.Timestamptz{Time: now, Valid: true}, ExpiresOn: expires, CreatedBy: env.Caller.StaffID})
	if err != nil {
		return nil, err
	}
	if ct.Kind != StoredValue {
		if err := openCounts(ctx, env, card.ID, ct.ID, day); err != nil {
			return nil, err
		}
	}
	// 次卡也写零余额开卡流水，保证每张卡都有余额行并兼容现有视图。
	if _, err := appendLedger(ctx, env, card.ID, "open", money.Amount{}, money.Amount{}, in.TopUpInput, day); err != nil {
		return nil, err
	}
	out, err := cardView(ctx, env, card.ID)
	if err != nil {
		return nil, err
	}
	if err := audit.Record(ctx, env, "open_card", audit.CardTarget(card.ID, card.CustomerID), nil, out); err != nil {
		return nil, err
	}
	return out, nil
}

// checkOpening 是开卡对卡类型的规则，执行和草稿预览共用。
func checkOpening(ct dbgen.CardType, in *OpenCardInput) error {
	if !ct.Active {
		return ops.Rule("卡类型已停用")
	}
	return checkCountBalance(ct.Kind, in.Principal, in.Bonus)
}

// checkCountBalance 次卡只存次数。开卡、调整和退卡都校验，历史异常余额须先核对更正。
func checkCountBalance(kind string, principal, bonus money.Amount) error {
	if kind == CountCard && (principal.Cmp(money.Amount{}) != 0 || bonus.Cmp(money.Amount{}) != 0) {
		return ops.Rule("次卡本金和赠送金必须为零")
	}
	return nil
}

// checkRecharge 是充值对卡种类和金额的规则，执行和草稿预览共用。
func checkRecharge(kind string, in *RechargeInput) error {
	if kind == CountCard {
		return ops.Rule("次卡不能充值")
	}
	if in.Principal.Cmp(money.Amount{}) == 0 && in.Bonus.Cmp(money.Amount{}) == 0 {
		return ops.Rule("充值本金与赠送金合计必须大于零")
	}
	return nil
}

func rechargeCard(ctx context.Context, env ops.Env, in *RechargeInput) (*RechargeResult, error) {
	if err := salepayments.Validate(in.Payments, (money.Total{}).AddProduct(in.Principal, 1)); err != nil {
		return nil, err
	}
	if err := staff.LockSalesStaff(ctx, env, in.SalesStaffIDs); err != nil {
		return nil, err
	}
	var upgraded *CardUpgradeType
	out, err := changeOne(ctx, env, "recharge_card", in.CardID, func(c cardChange, day time.Time) error {
		if err := checkRecharge(c.before.Kind, in); err != nil {
			return err
		}
		ledger, err := appendLedger(ctx, env, c.row.ID, "recharge", c.before.Principal, c.before.Bonus, in.TopUpInput, day)
		if err != nil {
			return err
		}
		upgraded, err = autoUpgradeCard(ctx, env, c.row, in.Principal, ledger.ID, day)
		return err
	}, env.Now)
	if err != nil {
		return nil, err
	}
	return &RechargeResult{Card: *out, UpgradedTo: upgraded}, nil
}
func openingSaleTotal(ctx context.Context, env ops.Env, cardTypeID uuid.UUID, principal money.Amount) (money.Total, error) {
	total := (money.Total{}).AddProduct(principal, 1)
	rows, err := env.Q.ListCardTypeItems(ctx, []uuid.UUID{cardTypeID})
	if err != nil {
		return money.Total{}, err
	}
	for _, row := range rows {
		total = total.AddProduct(row.CardTypeItem.UnitPrice, int64(row.CardTypeItem.PaidCount))
	}
	return total, nil
}

func appendLedger(ctx context.Context, env ops.Env, id uuid.UUID, kind string, principal, bonus money.Amount, in TopUpInput, day time.Time) (dbgen.CardLedger, error) {
	row, err := writeBalance(ctx, env, id, kind, principal, bonus, in.Principal.Sub(money.Amount{}), in.Bonus.Sub(money.Amount{}), day, nil, nil, nil)
	if err != nil {
		return dbgen.CardLedger{}, err
	}
	for _, staff := range in.SalesStaffIDs {
		if err := env.Q.AddCardLedgerSales(ctx, dbgen.AddCardLedgerSalesParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, LedgerID: row.ID, StaffID: staff}); err != nil {
			return dbgen.CardLedger{}, err
		}
	}
	if err := earnPoints(ctx, env, row, in.Principal); err != nil {
		return dbgen.CardLedger{}, err
	}
	if err := salepayments.WriteCard(ctx, env, row, in.Payments); err != nil {
		return dbgen.CardLedger{}, err
	}
	value, purchase := (money.Total{}).AddProduct(in.Principal, 1), "repeat"
	if kind == "open" {
		source, err := env.Q.CardOpeningSale(ctx, id)
		if err != nil {
			return dbgen.CardLedger{}, err
		}
		var counts money.Total
		if err := counts.Scan(source.CountsValue); err != nil {
			return dbgen.CardLedger{}, err
		}
		value = value.AddTotal(counts)
		if !source.HasEarlier {
			purchase = "first"
		}
	}
	if err := performance.RecordSale(ctx, env, performance.Sale{Method: "card_" + kind, Value: value, StaffIDs: in.SalesStaffIDs, BusinessDate: row.BusinessDate.Time, CardLedgerID: &row.ID, Purchase: purchase}); err != nil {
		return dbgen.CardLedger{}, err
	}
	return row, nil
}
func listCustomerCards(ctx context.Context, env ops.Env, in *ListCustomerCardsInput) (*CardList, error) {
	if err := customers.CheckViewable(ctx, env, in.CustomerID); err != nil {
		return nil, err
	}
	return ListForCustomer(ctx, env, in.CustomerID)
}

// ListForCustomer 读取一位顾客在本店发行门店的卡及剩余次数；调用方负责确认这位顾客就是本人。
func ListForCustomer(ctx context.Context, env ops.Env, customerID uuid.UUID) (*CardList, error) {
	rows, err := env.Q.ListCustomerCards(ctx, dbgen.ListCustomerCardsParams{StoreID: env.Caller.StoreID, CustomerID: customerID})
	if err != nil {
		return nil, err
	}
	out := &CardList{Items: []Card{}}
	for _, r := range rows {
		item := view(r.Card, r.CardTypeName, r.PrincipalAfter, r.BonusAfter)
		item.Kind = r.Kind
		out.Items = append(out.Items, item)
	}
	if err := fillCounts(ctx, env, out.Items); err != nil {
		return nil, err
	}
	return out, nil
}
func listCardLedger(ctx context.Context, env ops.Env, in *ListCardLedgerInput) (*CardLedgerList, error) {
	card, err := env.Q.GetCard(ctx, dbgen.GetCardParams{StoreID: env.Caller.StoreID, ID: in.CardID})
	if err != nil {
		return nil, rowError(err)
	}
	if err := customers.CheckViewable(ctx, env, card.CustomerID); err != nil {
		return nil, err
	}
	limit := in.Limit
	if limit == 0 {
		limit = 50
	}
	rows, err := env.Q.ListCardLedger(ctx, dbgen.ListCardLedgerParams{CardID: in.CardID, BeforeID: in.BeforeID, RowLimit: limit})
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.CardLedger.ID
	}
	sales, err := env.Q.ListCardLedgerSales(ctx, ids)
	if err != nil {
		return nil, err
	}
	byID := map[uuid.UUID][]SalesStaff{}
	for _, s := range sales {
		byID[s.LedgerID] = append(byID[s.LedgerID], SalesStaff{ID: s.ID, Name: s.Name})
	}
	out := &CardLedgerList{Entries: []CardLedgerEntry{}}
	for _, r := range rows {
		l := r.CardLedger
		staff := byID[l.ID]
		if staff == nil {
			staff = []SalesStaff{}
		}
		out.Entries = append(out.Entries, CardLedgerEntry{RefundID: l.RefundID, RefundMethod: r.RefundMethod, RefundAmount: r.RefundAmount, ReversesID: l.ReversesID, OrderVoidID: l.OrderVoidID, AftersaleID: l.AftersaleID, OrderID: r.OrderID, ID: l.ID, Kind: l.Kind, Reason: r.Reason, OtherCardID: optionalCardID(r.OtherCardID), PrincipalBefore: l.PrincipalBefore, PrincipalDelta: l.PrincipalDelta, PrincipalAfter: l.PrincipalAfter, BonusBefore: l.BonusBefore, BonusDelta: l.BonusDelta, BonusAfter: l.BonusAfter, BusinessDate: l.BusinessDate.Time.Format(time.DateOnly), At: l.At.Time, Actor: CardLedgerActor{ID: l.ActorID, Name: r.ActorName}, SalesStaff: staff})
	}
	return out, nil
}

func optionalCardID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}
