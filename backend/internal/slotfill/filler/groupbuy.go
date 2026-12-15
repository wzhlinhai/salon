package filler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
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
	if in.Redemption != nil {
		r := *in.Redemption
		out.Redemption = &r
	}
	if in.Deal != nil {
		d := *in.Deal
		out.Deal = &d
	}
	if in.Customer != nil {
		c := *in.Customer
		out.Customer = &c
	}
	if len(in.Staff) > 0 {
		out.Staff = append([]slotfill.FillStaff(nil), in.Staff...)
	}
	if len(in.ExtraItems) > 0 {
		out.ExtraItems = make([]slotfill.FillItem, len(in.ExtraItems))
		for i, it := range in.ExtraItems {
			out.ExtraItems[i] = slotfill.FillItem{Item: it.Item, Staff: append([]slotfill.FillStaff(nil), it.Staff...)}
		}
	}
	return out
}

func (f *groupbuyFill) card() slotfill.FillCard {
	slots := f.slots
	return slotfill.FillCard{Op: slotfill.OpFillGroupbuyOrder, Groupbuy: &slots}
}

// fillGroupbuyOrder 解析团购开单槽位：在 1 次调用里自动匹配当天已核销未关联的团购券、对应平台的团购商品、顾客和员工，
// 有多张券或多个商品时出点选卡片，全部确定后起草 open_groupbuy_order。
func fillGroupbuyOrder(ctx context.Context, env ops.Env, registry *ops.Registry, in slotfill.GroupbuyOrderSlots, onCard bool) (*FillResult, error) {
	f := &groupbuyFill{slots: cloneGroupbuySlots(in)}
	if err := f.resolveRedemption(ctx, env); err != nil {
		return nil, err
	}
	if err := f.resolveDeal(ctx, env); err != nil {
		return nil, err
	}
	if f.slots.Customer != nil {
		cust, err := f.customerSlot(ctx, env, f.slots.Customer, "可以说手机号。")
		if err != nil {
			return nil, err
		}
		f.customer = cust
	}
	f.resolveGender(onCard)
	positions, err := f.resolveItemsAndStaff(ctx, env)
	if err != nil {
		return nil, err
	}
	if out := f.unresolved(f.card()); out != nil {
		return out, nil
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
	designated := false
	for _, it := range items {
		if len(it.Staff) > 0 {
			designated = true
		}
	}
	if f.slots.Designated != nil {
		designated = *f.slots.Designated
	}
	params := groupbuy.OpenGroupbuyOrderInput{
		RedemptionID: f.redemption.ID,
		DealID:       f.deal.ID,
		Gender:       f.slots.Gender,
		Designated:   designated,
		Items:        items,
	}
	if f.customer != nil {
		params.CustomerID = idPtr(f.customer.ID)
	}
	summary := f.slots.Summary
	if summary == "" {
		who := "散客"
		if f.customer != nil {
			who = customerDisplayName(f.customer)
		}
		summary = fmt.Sprintf("团购开单：%s，%s（%s）", who, f.deal.Name, f.deal.ItemName)
	}
	if utf8.RuneCountInString(summary) > 200 {
		summary = string([]rune(summary)[:199]) + "…"
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	d, err := drafts.Create(ctx, registry, env, "open_groupbuy_order", raw, f.slots.Utterance, summary)
	if err != nil {
		return nil, err
	}
	return &FillResult{Status: StatusDrafted, Draft: d}, nil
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
		if f.slots.Redemption == nil {
			f.slots.Redemption = &slotfill.FillRef{Text: "团购券"}
		}
		field := cardField("redemption", f.slots.Redemption.Text, cands)
		field.Question = "今天有多张未关联的团购券，用哪一张开单？"
		f.fields = append(f.fields, field)
	}
	return nil
}

func (f *groupbuyFill) resolveDeal(ctx context.Context, env ops.Env) error {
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
		return &ops.ToolError{Messages: []string{"deal.id 不是本店启用的团购商品；不确定就不要填编号"}}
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
		if f.slots.Deal == nil {
			f.slots.Deal = &slotfill.FillRef{Text: "团购商品"}
		}
		field := cardField("deal", f.slots.Deal.Text, cands)
		field.Question = "对应哪一个团购商品？"
		f.fields = append(f.fields, field)
	}
	return nil
}

func (f *groupbuyFill) resolveGender(onCard bool) {
	if f.slots.Gender == "" && f.customer != nil && f.customer.Gender != nil {
		f.slots.Gender = *f.customer.Gender
	}
	if f.slots.Gender != "" || (f.slots.Customer != nil && f.customer == nil) {
		return
	}
	if f.customer != nil {
		if f.customer.Name != nil {
			f.slots.Gender = inferGenderFromName(*f.customer.Name)
		}
		if f.slots.Gender == "" && f.slots.Customer != nil {
			f.slots.Gender = inferGenderFromName(f.slots.Customer.Text)
		}
	}
	if f.slots.Gender != "" {
		return
	}
	if onCard {
		f.fields = append(f.fields, slotfill.FillField{Path: "gender", Text: "男客还是女客", Candidates: []slotfill.FillCandidate{{ID: "female", Label: "女客"}, {ID: "male", Label: "男客"}}})
		return
	}
	f.miss("gender", "是男客还是女客？")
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
		got, err := f.itemSlot(ctx, env, &f.slots.ExtraItems[i].Item, fmt.Sprintf("extra_items[%d].item", i))
		if err != nil {
			return nil, err
		}
		if got != nil {
			f.extraIDs[i], f.extraNames[i] = got.id, got.label
			itemIDs = append(itemIDs, got.id)
		}
	}
	posMap := map[uuid.UUID][]dbgen.ListSlotItemPositionsRow{}
	if len(itemIDs) > 0 {
		rows, err := env.Q.ListSlotItemPositions(ctx, dbgen.ListSlotItemPositionsParams{StoreID: env.Caller.StoreID, ItemIds: itemIDs})
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			posMap[row.ItemID] = append(posMap[row.ItemID], row)
		}
	}
	f.staffIDs = make([]uuid.UUID, len(f.slots.Staff))
	f.staffNames = make([]string, len(f.slots.Staff))
	if f.deal != nil && len(f.slots.Staff) == 0 && len(posMap[f.deal.ItemID]) > 0 {
		f.miss("staff", quote(f.deal.ItemName)+"谁做？")
	}
	for j := range f.slots.Staff {
		got, err := f.staffSlot(ctx, env, &f.slots.Staff[j].Who, fmt.Sprintf("staff[%d].who", j))
		if err != nil {
			return nil, err
		}
		if got != nil {
			f.staffIDs[j], f.staffNames[j] = got.id, got.label
		}
	}
	for i := range f.slots.ExtraItems {
		f.extraStaff[i] = make([]uuid.UUID, len(f.slots.ExtraItems[i].Staff))
		for j := range f.slots.ExtraItems[i].Staff {
			got, err := f.staffSlot(ctx, env, &f.slots.ExtraItems[i].Staff[j].Who, fmt.Sprintf("extra_items[%d].staff[%d].who", i, j))
			if err != nil {
				return nil, err
			}
			if got != nil {
				f.extraStaff[i][j] = got.id
			}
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
