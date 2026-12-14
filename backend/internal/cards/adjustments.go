package cards

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/customers"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

type countChange struct {
	itemID                           uuid.UUID
	paid, gift, paidDelta, giftDelta int32
}

// adjustPlan 是调整单算出的目标：各项是否有改动，以及改后的余额、有效期、卡类型和次数。
type adjustPlan struct {
	principal, bonus                             money.Amount
	expires                                      pgtype.Date
	typeID                                       uuid.UUID
	typeBefore, typeAfter                        *uuid.UUID
	changes                                      []countChange
	balanceChanged, expiryChanged, pointsChanged bool
}

// planAdjust 检查调整单并算出改后的值，不写任何数据。lock 为真时对新卡类型加共享锁（正式调整）；
// 为假时只读（草稿预览），规则和计算完全相同。
func planAdjust(ctx context.Context, env ops.Env, in *AdjustCardInput, card dbgen.Card, before *Card, lock bool) (*adjustPlan, error) {
	plan := &adjustPlan{pointsChanged: in.Points != nil && *in.Points != before.Points}
	if in.Points != nil && (*in.Points < 0 || *in.Points > 99999999) {
		// rule-untested: AdjustCardInput.Points 的 schema minimum=0、maximum=99999999 在调用前拒绝越界积分
		return nil, ops.Rule("积分须为 0 到 99999999")
	}
	plan.principal, plan.bonus = before.Principal, before.Bonus
	if in.Principal != nil {
		plan.principal = *in.Principal
	}
	if in.Bonus != nil {
		plan.bonus = *in.Bonus
	}
	if err := checkCountBalance(before.Kind, plan.principal, plan.bonus); err != nil {
		return nil, err
	}
	plan.balanceChanged = plan.principal.Cmp(before.Principal) != 0 || plan.bonus.Cmp(before.Bonus) != 0
	plan.expires = card.ExpiresOn
	if in.Expiry != nil {
		plan.expires = pgtype.Date{}
		if in.Expiry.ExpiresOn != nil {
			date, err := time.Parse(time.DateOnly, *in.Expiry.ExpiresOn)
			if err != nil {
				return nil, ops.Rule("有效期日期无效")
			}
			// 调整单用于更正历史，有效期可以早于当前营业日。
			plan.expires = pgtype.Date{Time: date, Valid: true}
		}
	}
	plan.expiryChanged = plan.expires.Valid != card.ExpiresOn.Valid || (plan.expires.Valid && !plan.expires.Time.Equal(card.ExpiresOn.Time))
	plan.typeID = card.CardTypeID
	if in.CardTypeID != nil && *in.CardTypeID != card.CardTypeID {
		// 固定锁序：卡 → 新卡类型；开卡只锁类型，类型编辑也只锁类型。
		var ct dbgen.CardType
		var err error
		if lock {
			ct, err = env.Q.ShareCardType(ctx, dbgen.ShareCardTypeParams{StoreID: env.Caller.StoreID, ID: *in.CardTypeID})
		} else {
			ct, err = env.Q.GetCardType(ctx, dbgen.GetCardTypeParams{StoreID: env.Caller.StoreID, ID: *in.CardTypeID})
		}
		if err != nil {
			return nil, rowError(err)
		}
		old, err := env.Q.GetCardType(ctx, dbgen.GetCardTypeParams{StoreID: env.Caller.StoreID, ID: card.CardTypeID})
		if err != nil {
			return nil, err
		}
		if old.Kind != ct.Kind {
			return nil, ops.Rule("卡类型必须同类")
		}
		if !ct.Active {
			return nil, ops.Rule("卡类型已停用")
		}
		plan.typeID = ct.ID
		plan.typeBefore, plan.typeAfter = &card.CardTypeID, &plan.typeID
	}
	seen := map[uuid.UUID]bool{}
	for _, target := range in.Counts {
		if seen[target.ItemID] || target.Paid < 0 || target.Gift < 0 {
			return nil, ops.Rule("次数目标不能重复或为负")
		}
		seen[target.ItemID] = true
		found := false
		for _, item := range before.Items {
			if item.ItemID == target.ItemID {
				found = true
				if target.Paid != item.PaidRemaining || target.Gift != item.GiftRemaining {
					plan.changes = append(plan.changes, countChange{itemID: target.ItemID, paid: item.PaidRemaining, gift: item.GiftRemaining, paidDelta: target.Paid - item.PaidRemaining, giftDelta: target.Gift - item.GiftRemaining})
				}
			}
		}
		if !found {
			return nil, ops.Rule("项目不在卡上")
		}
	}
	if !plan.balanceChanged && !plan.expiryChanged && plan.typeAfter == nil && len(plan.changes) == 0 && !plan.pointsChanged {
		return nil, ops.Rule("调整单没有任何改动")
	}
	return plan, nil
}

func adjustCard(ctx context.Context, env ops.Env, in *AdjustCardInput) (*Card, error) {
	reason, err := checkAdjustReason(in.Reason)
	if err != nil {
		return nil, err
	}
	in.Reason = reason
	return changeOne(ctx, env, "adjust_card", in.CardID, func(c cardChange, day time.Time) error {
		card, before := c.row, c.before
		plan, err := planAdjust(ctx, env, in, card, before, true)
		if err != nil {
			return err
		}
		var ledgerID *uuid.UUID
		if plan.balanceChanged {
			row, err := writeBalance(ctx, env, card.ID, "adjust", before.Principal, before.Bonus, plan.principal.Sub(before.Principal), plan.bonus.Sub(before.Bonus), day, nil, nil, nil)
			if err != nil {
				return err
			}
			ledgerID = &row.ID
		}
		if plan.expiryChanged || plan.typeAfter != nil {
			if err := env.Q.UpdateAdjustedCard(ctx, dbgen.UpdateAdjustedCardParams{ID: card.ID, ExpiresOn: plan.expires, CardTypeID: plan.typeID}); err != nil {
				return err
			}
		}
		var expiresBefore, expiresAfter pgtype.Date
		if plan.expiryChanged {
			expiresBefore, expiresAfter = card.ExpiresOn, plan.expires
		}
		adjustment, err := env.Q.AddCardAdjustment(ctx, dbgen.AddCardAdjustmentParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, CardID: card.ID, Reason: in.Reason, ExpiresBefore: expiresBefore, ExpiresAfter: expiresAfter, ExpiryChanged: plan.expiryChanged, CardTypeBefore: plan.typeBefore, CardTypeAfter: plan.typeAfter, LedgerID: ledgerID, CountsChanged: len(plan.changes) > 0, PointsChanged: plan.pointsChanged, BusinessDate: pgtype.Date{Time: day, Valid: true}, ActorID: env.Caller.StaffID})
		if err != nil {
			return err
		}
		if plan.pointsChanged {
			if err := adjustPoints(ctx, env, card.ID, adjustment.ID, before.Points, *in.Points, day); err != nil {
				return err
			}
		}
		for _, change := range plan.changes {
			if _, err := writeCount(ctx, env, card.ID, change.itemID, "adjust", change.paid, change.gift, change.paidDelta, change.giftDelta, day, &adjustment.ID, nil, nil, nil); err != nil {
				return err
			}
		}
		return nil
	}, env.Now)
}

// checkAdjustReason 是调整原因的规则，执行和预览共用。
func checkAdjustReason(reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) < 1 || utf8.RuneCountInString(reason) > 200 {
		return "", ops.Rule("原因须为一到二百字")
	}
	return reason, nil
}

func listCardAdjustments(ctx context.Context, env ops.Env, in *ListCardAdjustmentsInput) (*CardAdjustmentList, error) {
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
	rows, err := env.Q.ListCardAdjustments(ctx, dbgen.ListCardAdjustmentsParams{CardID: card.ID, BeforeID: in.BeforeID, RowLimit: limit})
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.CardAdjustment.ID
	}
	counts, err := env.Q.AdjustmentCounts(ctx, ids)
	if err != nil {
		return nil, err
	}
	byID := map[uuid.UUID][]CardCountEntry{}
	for _, r := range counts {
		l := r.CardCountLedger
		byID[*l.AdjustmentID] = append(byID[*l.AdjustmentID], countEntry(l, r.ItemName, "", ""))
	}
	out := &CardAdjustmentList{Entries: []CardAdjustment{}}
	for _, r := range rows {
		a := r.CardAdjustment
		item := CardAdjustment{ID: a.ID, Reason: a.Reason, BusinessDate: a.BusinessDate.Time.Format(time.DateOnly), At: a.At.Time, Actor: CardLedgerActor{ID: a.ActorID, Name: r.ActorName}}
		item.Counts = byID[a.ID]
		if item.Counts == nil {
			item.Counts = []CardCountEntry{}
		}
		for i := range item.Counts {
			item.Counts[i].Reason = a.Reason
			item.Counts[i].Actor = item.Actor
		}
		if a.ExpiryChanged {
			item.ExpiryBefore = &CardExpiry{ExpiresOn: dateView(a.ExpiresBefore)}
			item.ExpiryAfter = &CardExpiry{ExpiresOn: dateView(a.ExpiresAfter)}
		}
		if a.CardTypeBefore != nil {
			item.CardTypeBefore = &CardAdjustmentType{ID: *a.CardTypeBefore, Name: *r.TypeBeforeName}
			item.CardTypeAfter = &CardAdjustmentType{ID: *a.CardTypeAfter, Name: *r.TypeAfterName}
		}
		if a.LedgerID != nil {
			item.Balance = &CardAdjustmentBalance{PrincipalBefore: r.PrincipalBefore, PrincipalDelta: r.PrincipalDelta, PrincipalAfter: r.PrincipalAfter, BonusBefore: r.BonusBefore, BonusDelta: r.BonusDelta, BonusAfter: r.BonusAfter}
		}
		out.Entries = append(out.Entries, item)
	}
	return out, nil
}
