package filler

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/alias"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/orders"
	"github.com/wzhlinhai/salon/backend/internal/slotfill"
)

type orderEditFill struct {
	outcome
	slots slotfill.OrderEditSlots

	customer *dbgen.Customer
	orderRow *dbgen.Order
}

func cloneOrderEditSlots(in slotfill.OrderEditSlots) slotfill.OrderEditSlots {
	out := in
	if in.OrderID != nil {
		id := *in.OrderID
		out.OrderID = &id
	}
	if in.Customer != nil {
		c := *in.Customer
		out.Customer = &c
	}
	if in.OrderItem != nil {
		oi := *in.OrderItem
		out.OrderItem = &oi
	}
	if in.Item != nil {
		it := slotfill.FillItem{Item: in.Item.Item, Staff: append([]slotfill.FillStaff(nil), in.Item.Staff...)}
		out.Item = &it
	}
	if len(in.Staff) > 0 {
		out.Staff = append([]slotfill.FillStaff(nil), in.Staff...)
	}
	if in.Price != nil {
		p := *in.Price
		out.Price = &p
	}
	return out
}

func (f *orderEditFill) card() slotfill.FillCard {
	slots := f.slots
	return slotfill.FillCard{Op: slotfill.OpFillOrderEdit, OrderEdit: &slots}
}

// fillOrderEdit 解析挂单修改槽位（加项、删项、换人、改价）：
// 先按目标操作核对调用者权限，再定位挂单与项目行（有歧义出点选卡片）；
// 换人时把局部岗位更新合并到该行已有岗位上，自动保留未改动的大工/其他岗位。
func fillOrderEdit(ctx context.Context, env ops.Env, registry *ops.Registry, in slotfill.OrderEditSlots) (*FillResult, error) {
	var targetOp string
	switch in.Action {
	case "add_item":
		targetOp = "add_order_item"
	case "remove_item":
		targetOp = "remove_order_item"
	case "set_staff":
		targetOp = "set_order_item_staff"
	case "reprice":
		targetOp = "reprice_order_item"
	default:
		return nil, &ops.ToolError{Messages: []string{"action 只能是 add_item、remove_item、set_staff 或 reprice"}}
	}
	if err := registry.Authorize(env.Caller, targetOp); err != nil {
		return nil, err
	}
	f := &orderEditFill{slots: cloneOrderEditSlots(in)}
	orderRow, customer, err := resolveOpenOrder(ctx, env, &f.outcome, &f.slots.OrderID, f.slots.Customer)
	if err != nil {
		return nil, err
	}
	f.orderRow, f.customer = orderRow, customer
	switch f.slots.Action {
	case "add_item":
		return f.addItem(ctx, env, registry)
	case "remove_item":
		return f.removeItem(ctx, env, registry)
	case "set_staff":
		return f.setStaff(ctx, env, registry)
	default:
		return f.reprice(ctx, env, registry)
	}
}

func (f *orderEditFill) addItem(ctx context.Context, env ops.Env, registry *ops.Registry) (*FillResult, error) {
	if f.slots.Item == nil {
		f.miss("item", "要加什么项目？")
		return f.unresolved(f.card()), nil
	}
	itemCand, err := f.itemSlot(ctx, env, &f.slots.Item.Item, "item.item")
	if err != nil {
		return nil, err
	}
	var positions []dbgen.ListSlotItemPositionsRow
	if itemCand != nil {
		rows, err := env.Q.ListSlotItemPositions(ctx, dbgen.ListSlotItemPositionsParams{StoreID: env.Caller.StoreID, ItemIds: []uuid.UUID{itemCand.id}})
		if err != nil {
			return nil, err
		}
		positions = rows
	}
	staffIDs := make([]uuid.UUID, len(f.slots.Item.Staff))
	staffNames := make([]string, len(f.slots.Item.Staff))
	if itemCand != nil && len(f.slots.Item.Staff) > 0 && len(positions) == 0 {
		return nil, &ops.ToolError{Messages: []string{"项目" + quote(itemCand.label) + "没有岗位，不用填员工"}}
	}
	for j := range f.slots.Item.Staff {
		got, err := f.staffSlot(ctx, env, &f.slots.Item.Staff[j].Who, fmt.Sprintf("item.staff[%d].who", j))
		if err != nil {
			return nil, err
		}
		if got != nil {
			staffIDs[j], staffNames[j] = got.id, got.label
		}
	}
	if out := f.unresolved(f.card()); out != nil {
		return out, nil
	}
	assigned, err := assignItemStaff(itemCand.label, positions, f.slots.Item.Staff, staffIDs)
	if err != nil {
		return nil, err
	}
	params := orders.AddOrderItemInput{
		OrderID: f.orderRow.ID,
		Item:    orders.OrderItemInput{ItemID: itemCand.id, Staff: assigned},
	}
	summary := "加项目：" + customerDisplayName(f.customer) + "，加" + itemCand.label
	if len(staffNames) > 0 {
		summary += "（" + strings.Join(staffNames, "、") + "）"
	}
	return f.draftEdit(ctx, env, registry, "add_order_item", params, summary)
}

func (f *orderEditFill) removeItem(ctx context.Context, env ops.Env, registry *ops.Registry) (*FillResult, error) {
	line, err := f.resolveLine(ctx, env)
	if err != nil {
		return nil, err
	}
	if out := f.unresolved(f.card()); out != nil {
		return out, nil
	}
	params := orders.RemoveOrderItemInput{OrderID: f.orderRow.ID, OrderItemID: line.ID}
	summary := "去掉项目：" + customerDisplayName(f.customer) + "，" + line.ItemName
	return f.draftEdit(ctx, env, registry, "remove_order_item", params, summary)
}

func (f *orderEditFill) setStaff(ctx context.Context, env ops.Env, registry *ops.Registry) (*FillResult, error) {
	line, err := f.resolveLine(ctx, env)
	if err != nil {
		return nil, err
	}
	if len(f.slots.Staff) == 0 {
		f.miss("staff", "要换成哪位员工？")
	}
	resolvedStaff := make([]candidate, len(f.slots.Staff))
	for j := range f.slots.Staff {
		got, err := f.staffSlot(ctx, env, &f.slots.Staff[j].Who, fmt.Sprintf("staff[%d].who", j))
		if err != nil {
			return nil, err
		}
		if got != nil {
			resolvedStaff[j] = *got
		}
	}
	if out := f.unresolved(f.card()); out != nil {
		return out, nil
	}
	merged, err := mergeOrderLineStaff(ctx, env, *line, f.slots.Staff, resolvedStaff)
	if err != nil {
		return nil, err
	}
	params := orders.SetOrderItemStaffInput{OrderID: f.orderRow.ID, OrderItemID: line.ID, Staff: merged}
	names := make([]string, 0, len(resolvedStaff))
	for _, s := range resolvedStaff {
		names = append(names, s.label)
	}
	summary := "换员工：" + customerDisplayName(f.customer) + "，" + line.ItemName + "（" + strings.Join(names, "、") + "）"
	return f.draftEdit(ctx, env, registry, "set_order_item_staff", params, summary)
}

func (f *orderEditFill) reprice(ctx context.Context, env ops.Env, registry *ops.Registry) (*FillResult, error) {
	line, err := f.resolveLine(ctx, env)
	if err != nil {
		return nil, err
	}
	if f.slots.Price == nil {
		f.miss("price", "改成多少钱？")
	}
	reason := strings.TrimSpace(f.slots.Reason)
	if reason == "" {
		f.miss("reason", "改价原因是什么？")
	}
	if out := f.unresolved(f.card()); out != nil {
		return out, nil
	}
	params := orders.RepriceOrderItemInput{
		OrderID:     f.orderRow.ID,
		OrderItemID: line.ID,
		Price:       *f.slots.Price,
		Reason:      reason,
	}
	summary := fmt.Sprintf("改价：%s，%s 改为 %s 元（%s）", customerDisplayName(f.customer), line.ItemName, f.slots.Price.Format(), reason)
	return f.draftEdit(ctx, env, registry, "reprice_order_item", params, summary)
}

func (f *orderEditFill) draftEdit(ctx context.Context, env ops.Env, registry *ops.Registry, operation string, params any, summary string) (*FillResult, error) {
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

// resolveLine 在挂单的有效项目行里定位要改的那一行；有歧义出点选卡片。
func (f *orderEditFill) resolveLine(ctx context.Context, env ops.Env) (*dbgen.OrderItem, error) {
	if f.orderRow == nil {
		return nil, nil
	}
	rows, err := env.Q.ListOrderItems(ctx, dbgen.ListOrderItemsParams{StoreID: env.Caller.StoreID, OrderIds: []uuid.UUID{f.orderRow.ID}})
	if err != nil {
		return nil, err
	}
	var active []dbgen.OrderItem
	for _, row := range rows {
		if !row.RemovedAt.Valid {
			active = append(active, row)
		}
	}
	if len(active) == 0 {
		f.miss("order_item", "这张挂单上没有有效的项目行。")
		return nil, nil
	}
	if ref := f.slots.OrderItem; ref != nil && ref.ID != nil {
		for i := range active {
			if active[i].ID == *ref.ID {
				return &active[i], nil
			}
		}
		return nil, &ops.ToolError{Messages: []string{"order_item.id 不是这张挂单上的有效项目行；不确定就不要填编号，只填项目名"}}
	}
	matched := active
	if ref := f.slots.OrderItem; ref != nil && strings.TrimSpace(ref.Text) != "" {
		term := strings.TrimSpace(ref.Text)
		var exact, contains []dbgen.OrderItem
		for _, row := range active {
			switch {
			case strings.EqualFold(row.ItemName, term):
				exact = append(exact, row)
			case strings.Contains(strings.ToLower(row.ItemName), strings.ToLower(term)) || strings.Contains(strings.ToLower(term), strings.ToLower(row.ItemName)):
				contains = append(contains, row)
			}
		}
		switch {
		case len(exact) > 0:
			matched = exact
		case len(contains) > 0:
			matched = contains
		default:
			found, err := alias.Resolve(ctx, env.Q, env.Caller.StoreID, alias.KindItem, term)
			if err != nil {
				return nil, err
			}
			itemIDSet := map[uuid.UUID]bool{}
			for _, m := range found {
				itemIDSet[m.ID] = true
			}
			var byAlias []dbgen.OrderItem
			for _, row := range active {
				if itemIDSet[row.ItemID] {
					byAlias = append(byAlias, row)
				}
			}
			if len(byAlias) == 0 {
				f.miss("order_item", "这张挂单上没找到项目"+quote(term)+"，要改哪一个项目？")
				return nil, nil
			}
			matched = byAlias
		}
	}
	if len(matched) == 1 {
		f.slots.OrderItem = &slotfill.FillRef{Text: matched[0].ItemName, ID: idPtr(matched[0].ID)}
		return &matched[0], nil
	}
	cands := make([]candidate, len(matched))
	for i, row := range matched {
		cands[i] = candidate{id: row.ID, label: row.ItemName, hint: row.Price.Format() + " 元"}
	}
	if f.slots.OrderItem == nil {
		f.slots.OrderItem = &slotfill.FillRef{Text: "项目"}
	}
	field := cardField("order_item", f.slots.OrderItem.Text, cands)
	field.Question = "要改哪一个项目？"
	f.fields = append(f.fields, field)
	return nil, nil
}

// mergeOrderLineStaff 把局部岗位更新合并到项目行现有的全部岗位上，保留未改动的岗位员工（例如改助理时自动保留岗位 1 大工）。
func mergeOrderLineStaff(ctx context.Context, env ops.Env, line dbgen.OrderItem, updates []slotfill.FillStaff, resolved []candidate) ([]orders.OrderItemStaffInput, error) {
	existing, err := env.Q.ListOrderItemPositions(ctx, dbgen.ListOrderItemPositionsParams{StoreID: env.Caller.StoreID, ItemIds: []uuid.UUID{line.ID}})
	if err != nil {
		return nil, err
	}
	if len(existing) == 0 {
		return nil, &ops.ToolError{Messages: []string{"项目" + quote(line.ItemName) + "没有岗位，不能更换员工"}}
	}
	posRows, err := env.Q.ListSlotItemPositions(ctx, dbgen.ListSlotItemPositionsParams{StoreID: env.Caller.StoreID, ItemIds: []uuid.UUID{line.ItemID}})
	if err != nil {
		return nil, err
	}
	posNameBySlot := map[int16]string{}
	for _, p := range posRows {
		posNameBySlot[p.Slot] = p.PositionName
	}
	// 查每个更新员工的岗位名，用于未显式说 role 时按岗位匹配。
	staffIDs := make([]uuid.UUID, len(resolved))
	for i, s := range resolved {
		staffIDs[i] = s.id
	}
	staffRows, err := env.Q.ListSlotStaff(ctx, dbgen.ListSlotStaffParams{StoreID: env.Caller.StoreID, Ids: staffIDs})
	if err != nil {
		return nil, err
	}
	staffPos := map[uuid.UUID]string{}
	for _, sr := range staffRows {
		staffPos[sr.ID] = sr.PositionName
	}

	merged := make(map[int16]*uuid.UUID, len(existing))
	slots := make([]dbgen.ListSlotItemPositionsRow, len(existing))
	for i, ep := range existing {
		merged[ep.Slot] = ep.StaffID
		slots[i] = dbgen.ListSlotItemPositionsRow{ItemID: line.ItemID, Slot: ep.Slot, Required: ep.Required, PositionName: posNameBySlot[ep.Slot]}
	}
	touched := make([]bool, len(slots))
	// 先按显式 role 匹配，再按员工自身岗位名匹配，最后按第一个空岗位或第 1 个未改动岗位落位。
	for j, upd := range updates {
		role := strings.TrimSpace(upd.Role)
		if role == "" {
			continue
		}
		k := matchPosition(slots, touched, role)
		if k < 0 {
			return nil, &ops.ToolError{Messages: []string{"项目" + quote(line.ItemName) + "没有" + quote(role) + "岗位，它的岗位是：" + positionNames(slots)}}
		}
		touched[k] = true
		id := resolved[j].id
		merged[slots[k].Slot] = &id
	}
	for j, upd := range updates {
		if strings.TrimSpace(upd.Role) != "" {
			continue
		}
		k := -1
		if len(slots) == 1 && !touched[0] {
			k = 0
		}
		if k < 0 {
			if pos := strings.TrimSpace(staffPos[resolved[j].id]); pos != "" {
				k = matchPosition(slots, touched, pos)
			}
		}
		if k < 0 {
			for n, sl := range slots {
				if !touched[n] && merged[sl.Slot] == nil {
					k = n
					break
				}
			}
		}
		if k < 0 {
			for n := range slots {
				if !touched[n] {
					k = n
					break
				}
			}
		}
		if k < 0 {
			return nil, &ops.ToolError{Messages: []string{fmt.Sprintf("项目%s只有 %d 个岗位（%s），填的员工多了", quote(line.ItemName), len(slots), positionNames(slots))}}
		}
		touched[k] = true
		id := resolved[j].id
		merged[slots[k].Slot] = &id
	}
	slotNums := make([]int16, 0, len(merged))
	for s := range merged {
		slotNums = append(slotNums, s)
	}
	slices.Sort(slotNums)
	out := make([]orders.OrderItemStaffInput, 0, len(slotNums))
	for _, s := range slotNums {
		if merged[s] != nil {
			out = append(out, orders.OrderItemStaffInput{Slot: s, StaffID: *merged[s]})
		}
	}
	return out, nil
}

// assignItemStaff 把一个项目的员工列表排进岗位（供 add_item 和 groupbuy 复用）。
func assignItemStaff(itemLabel string, pos []dbgen.ListSlotItemPositionsRow, staffSlots []slotfill.FillStaff, staffIDs []uuid.UUID) ([]orders.OrderItemStaffInput, error) {
	taken := make([]bool, len(pos))
	out := make([]orders.OrderItemStaffInput, 0, len(staffSlots))
	place := func(k, j int) {
		taken[k] = true
		out = append(out, orders.OrderItemStaffInput{Slot: pos[k].Slot, StaffID: staffIDs[j]})
	}
	for j, s := range staffSlots {
		role := strings.TrimSpace(s.Role)
		if role == "" {
			continue
		}
		k := matchPosition(pos, taken, role)
		if k < 0 {
			return nil, &ops.ToolError{Messages: []string{"项目" + quote(itemLabel) + "没有空着的" + quote(role) + "岗位，它的岗位是：" + positionNames(pos)}}
		}
		place(k, j)
	}
	for j, s := range staffSlots {
		if strings.TrimSpace(s.Role) != "" {
			continue
		}
		k := -1
		for n := range pos {
			if !taken[n] {
				k = n
				break
			}
		}
		if k < 0 {
			return nil, &ops.ToolError{Messages: []string{fmt.Sprintf("项目%s只有 %d 个岗位（%s），填的员工多了", quote(itemLabel), len(pos), positionNames(pos))}}
		}
		place(k, j)
	}
	return out, nil
}
