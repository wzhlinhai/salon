package filler

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/groupbuy"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/orders"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/slotfill"
)

type groupbuyFill struct {
	outcome
	slots slotfill.GroupbuyOrderSlots

	redemption *dbgen.CouponRedemption
	deal       *dbgen.ListGroupbuyDealsRow
	customer   *dbgen.Customer
	staffIDs   []uuid.UUID
	staffNames []string
	extraIDs   []uuid.UUID
	extraNames []string
	extraStaff [][]uuid.UUID
}

func cloneGroupbuySlots(in slotfill.GroupbuyOrderSlots) slotfill.GroupbuyOrderSlots {
	out := in
	out.Redemption = clonePtr(in.Redemption)
	out.Deal = clonePtr(in.Deal)
	out.Customer = clonePtr(in.Customer)
	out.Staff = slices.Clone(in.Staff)
	out.ExtraItems = cloneFillItems(in.ExtraItems)
	return out
}

// fillGroupbuyOrder 解析团购开单槽位：在 1 次调用里自动匹配当天已核销未关联的团购券、对应平台的团购商品、顾客和员工，
// 有多张券或多个商品时出点选卡片，全部确定后起草 open_groupbuy_order。
func fillGroupbuyOrder(ctx context.Context, env ops.Env, registry *ops.Registry, in slotfill.GroupbuyOrderSlots, state *fillRun[slotfill.GroupbuyOrderSlots]) (*FillResult, error) {
	f := &groupbuyFill{slots: cloneGroupbuySlots(in)}
	state.final = &f.slots
	onCard := state.card != nil
	if err := f.resolveRedemption(ctx, env); err != nil {
		return nil, err
	}
	// 平台由券决定。先点券，避免在同一张卡片上给出不能组合的跨平台商品。
	if f.redemption == nil && f.slots.Platform == "" && len(f.fields) > 0 {
		if deal := f.slots.Deal; deal != nil && deal.ID != nil {
			if err := f.resolveDeal(ctx, env, nil); err != nil {
				return nil, err
			}
		}
		return f.unresolved(slotfill.OpFillGroupbuyOrder, f.slots)
	}
	if err := f.resolveDeal(ctx, env, state.card); err != nil {
		return nil, err
	}
	if f.slots.Customer != nil {
		cust, err := f.customerSlot(ctx, env, f.slots.Customer, "可以说手机号。")
		if err != nil {
			return nil, err
		}
		f.customer = cust
	}
	f.resolveGender(&f.slots.Gender, f.customer, f.slots.Customer, nil, onCard)
	positions, err := f.resolveItemsAndStaff(ctx, env)
	if err != nil {
		return nil, err
	}
	if out, err := f.unresolved(slotfill.OpFillGroupbuyOrder, f.slots); out != nil || err != nil {
		return out, err
	}
	dealStaff, err := assignItemStaff(f.deal.ItemName, positions[f.deal.ItemID], f.slots.Staff, f.staffIDs)
	if err != nil {
		return nil, err
	}
	items := []orders.OrderItemInput{{ItemID: f.deal.ItemID, Staff: dealStaff}}
	for i, extra := range f.slots.ExtraItems {
		es, err := assignItemStaff(f.extraNames[i], positions[f.extraIDs[i]], extra.Staff, f.extraStaff[i])
		if err != nil {
			return nil, err
		}
		items = append(items, orders.OrderItemInput{ItemID: f.extraIDs[i], Staff: es})
	}
	params := groupbuy.OpenGroupbuyOrderInput{
		RedemptionID: f.redemption.ID,
		DealID:       f.deal.ID,
		Gender:       f.slots.Gender,
		Designated:   resolveDesignated(items, f.slots.Designated),
		Items:        items,
	}
	if f.customer != nil {
		params.CustomerID = idPtr(f.customer.ID)
	}
	who := "散客"
	if f.customer != nil {
		who = customerDisplayName(f.customer)
	}
	defaultSummary := fmt.Sprintf("团购开单：%s，%s（%s）", who, f.deal.Name, f.deal.ItemName)
	return finishDraft(ctx, env, registry, "open_groupbuy_order", params, f.slots.Utterance, f.slots.Summary, defaultSummary)
}

func (f *groupbuyFill) resolveRedemption(ctx context.Context, env ops.Env) error {
	if ref := f.slots.Redemption; ref != nil && ref.ID != nil {
		row, err := env.Q.GetRedemptionByID(ctx, dbgen.GetRedemptionByIDParams{StoreID: env.Caller.StoreID, ID: *ref.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return &ops.ToolError{Messages: []string{"redemption.id 不是本店的核销记录；不确定就不要填编号"}}
		}
		if err != nil {
			return err
		}
		if row.Status != "redeemed" || row.OrderID != nil {
			return &ops.ToolError{Messages: []string{"这张团购券不是已核销且未关联状态，不能开单"}}
		}
		f.redemption = &row
		return nil
	}
	today, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return err
	}
	rows, err := env.Q.ListRedemptions(ctx, dbgen.ListRedemptionsParams{
		StoreID:  env.Caller.StoreID,
		FromTime: pgtype.Timestamptz{Time: env.Now.Add(-36 * time.Hour), Valid: true},
		ToTime:   pgtype.Timestamptz{Time: env.Now.Add(2 * time.Hour), Valid: true},
	})
	if err != nil {
		return err
	}
	var candidates []dbgen.CouponRedemption
	for _, r := range rows {
		if r.Status != "redeemed" || r.OrderID != nil {
			continue
		}
		if f.slots.Platform != "" && r.Platform != f.slots.Platform {
			continue
		}
		ts := r.CreatedAt.Time
		if r.RedeemedAt.Valid {
			ts = r.RedeemedAt.Time
		}
		day, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, ts)
		if err != nil {
			return err
		}
		if !day.Equal(today) {
			continue
		}
		if ref := f.slots.Redemption; ref != nil && strings.TrimSpace(ref.Text) != "" {
			term := strings.TrimSpace(ref.Text)
			if !strings.Contains(strings.ToLower(r.CouponCode), strings.ToLower(term)) {
				continue
			}
		}
		candidates = append(candidates, r)
	}
	switch len(candidates) {
	case 0:
		f.miss("redemption", "今天没有已核销且未关联单据的团购券，请先由有权限的同事核销。")
	case 1:
		r := candidates[0]
		f.redemption = &r
		f.slots.Redemption = &slotfill.FillRef{Text: platformLabel(r.Platform) + "券", ID: idPtr(r.ID)}
	default:
		cands := make([]candidate, len(candidates))
		for i, r := range candidates {
			ts := r.CreatedAt.Time
			if r.RedeemedAt.Valid {
				ts = r.RedeemedAt.Time
			}
			cands[i] = candidate{id: r.ID, label: platformLabel(r.Platform) + " " + clock(ts), hint: r.CouponCode}
		}
		f.addRefQuestion(&f.slots.Redemption, "团购券", "redemption", "今天有多张未关联的团购券，用哪一张开单？", cands)
	}
	return nil
}

func (f *groupbuyFill) resolveDeal(ctx context.Context, env ops.Env, card *slotfill.StoredFillCard) error {
	rows, err := env.Q.ListGroupbuyDeals(ctx, env.Caller.StoreID)
	if err != nil {
		return err
	}
	platform := f.slots.Platform
	if f.redemption != nil {
		platform = f.redemption.Platform
	}
	var active []dbgen.ListGroupbuyDealsRow
	for _, d := range rows {
		if !d.Active {
			continue
		}
		if platform != "" && d.Platform != platform {
			continue
		}
		active = append(active, d)
	}
	if ref := f.slots.Deal; ref != nil && ref.ID != nil {
		for i := range active {
			if active[i].ID == *ref.ID {
				f.deal = &active[i]
				return nil
			}
		}
		// 旧卡同时列过不同平台的券和商品，保留券，只重新匹配商品。
		if !card.LegacyChoice("deal") || f.redemption == nil || !slices.ContainsFunc(rows, func(d dbgen.ListGroupbuyDealsRow) bool { return d.ID == *ref.ID && d.Platform != platform }) {
			return &ops.ToolError{Messages: []string{"deal.id 不是本店启用的团购商品；不确定就不要填编号"}}
		}
		f.slots.Deal = nil
	}
	matched := active
	if ref := f.slots.Deal; ref != nil && strings.TrimSpace(ref.Text) != "" {
		term := strings.TrimSpace(ref.Text)
		var exact, contains []dbgen.ListGroupbuyDealsRow
		for _, d := range active {
			switch {
			case strings.EqualFold(d.Name, term) || strings.EqualFold(d.ItemName, term):
				exact = append(exact, d)
			case strings.Contains(strings.ToLower(d.Name), strings.ToLower(term)) ||
				strings.Contains(strings.ToLower(term), strings.ToLower(d.Name)) ||
				strings.Contains(strings.ToLower(d.ItemName), strings.ToLower(term)):
				contains = append(contains, d)
			}
		}
		if len(exact) > 0 {
			matched = exact
		} else if len(contains) > 0 {
			matched = contains
		} else {
			f.miss("deal", "没找到匹配的团购商品"+quote(term)+"，是哪个团购商品？")
			return nil
		}
	}
	switch len(matched) {
	case 0:
		f.miss("deal", "店里还没有启用的对应平台团购商品。")
	case 1:
		d := matched[0]
		f.deal = &d
		f.slots.Deal = &slotfill.FillRef{Text: d.Name, ID: idPtr(d.ID)}
	default:
		cands := make([]candidate, len(matched))
		for i, d := range matched {
			cands[i] = candidate{id: d.ID, label: d.Name, hint: d.ItemName + " · " + d.PurchasePrice.Format() + " 元"}
		}
		f.addRefQuestion(&f.slots.Deal, "团购商品", "deal", "对应哪一个团购商品？", cands)
	}
	return nil
}

func (f *groupbuyFill) resolveItemsAndStaff(ctx context.Context, env ops.Env) (map[uuid.UUID][]dbgen.ListSlotItemPositionsRow, error) {
	var itemIDs []uuid.UUID
	if f.deal != nil {
		itemIDs = append(itemIDs, f.deal.ItemID)
	}
	f.extraIDs = make([]uuid.UUID, len(f.slots.ExtraItems))
	f.extraNames = make([]string, len(f.slots.ExtraItems))
	f.extraStaff = make([][]uuid.UUID, len(f.slots.ExtraItems))
	for i := range f.slots.ExtraItems {
		got, err := f.itemSlot(ctx, env, &f.slots.ExtraItems[i].Item, extraItemPath(i))
		if err != nil {
			return nil, err
		}
		if got != nil {
			f.extraIDs[i], f.extraNames[i] = got.id, got.label
			itemIDs = append(itemIDs, got.id)
		}
	}
	posMap, err := loadItemPositions(ctx, env, itemIDs)
	if err != nil {
		return nil, err
	}
	if f.deal != nil && len(f.slots.Staff) == 0 && len(posMap[f.deal.ItemID]) > 0 {
		f.miss("staff", quote(f.deal.ItemName)+"谁做？")
	}
	f.staffIDs, f.staffNames, err = f.resolveStaffSlots(ctx, env, f.slots.Staff, staffWhoPath)
	if err != nil {
		return nil, err
	}
	for i := range f.slots.ExtraItems {
		f.extraStaff[i], _, err = f.resolveStaffSlots(ctx, env, f.slots.ExtraItems[i].Staff, func(j int) string { return extraStaffPath(i, j) })
		if err != nil {
			return nil, err
		}
	}
	return posMap, nil
}

func platformLabel(p string) string {
	switch p {
	case "meituan":
		return "美团"
	case "douyin":
		return "抖音"
	default:
		return p
	}
}

func extraItemPath(i int) string     { return fmt.Sprintf("extra_items[%d].item", i) }
func extraStaffPath(i, j int) string { return fmt.Sprintf("extra_items[%d].staff[%d].who", i, j) }

func bindGroupbuyOrder(s *slotfill.GroupbuyOrderSlots, t *slotfill.Targets) {
	t.Ref("customer", "customer_id", s.Customer)
	t.Ref("redemption", "redemption_id", s.Redemption)
	t.Ref("deal", "deal_id", s.Deal)
	t.Gender(&s.Gender, false)
	bindStaff(t, staffWhoPath, s.Staff)
	bindItems(t, s.ExtraItems, extraItemPath, extraStaffPath)
}
