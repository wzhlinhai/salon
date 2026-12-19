package orders

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/cards"
	"github.com/wzhlinhai/salon/backend/internal/catalog"
	"github.com/wzhlinhai/salon/backend/internal/customers"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/postingguard"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// DraftPreview 是开单类草稿的只读预览：逐行价格和顾客可用的卡。
type DraftPreview struct {
	Title string             `json:"title" doc:"代码生成的一句话：开什么单、对谁、应收多少"`
	Rows  []ops.PreviewRow   `json:"rows" doc:"关键数字：每个项目的价格，以及应收合计"`
	Lines []DraftPreviewLine `json:"lines"`
	Cards []DraftPreviewCard `json:"cards"`
}

// DraftPreviewLine 是一行项目的预览，价格按第一个岗位的员工计算。
type DraftPreviewLine struct {
	ItemID      uuid.UUID           `json:"item_id"`
	ItemName    string              `json:"item_name"`
	Price       money.Amount        `json:"price"`
	PriceSource string              `json:"price_source" enum:"standard,level,member"`
	LevelID     *uuid.UUID          `json:"level_id,omitempty"`
	Staff       []DraftPreviewStaff `json:"staff"`
}

// DraftPreviewStaff 是项目岗位上的员工。
type DraftPreviewStaff struct {
	Slot      int16     `json:"slot"`
	StaffID   uuid.UUID `json:"staff_id"`
	StaffName string    `json:"staff_name"`
}

// DraftPreviewCard 是顾客一张可用卡的余额、次数和每行会员价。
type DraftPreviewCard struct {
	CardID       uuid.UUID                 `json:"card_id"`
	CardTypeID   uuid.UUID                 `json:"card_type_id"`
	CardTypeName string                    `json:"card_type_name"`
	Kind         string                    `json:"kind"`
	Principal    money.Amount              `json:"principal"`
	Bonus        money.Amount              `json:"bonus"`
	Balance      money.Amount              `json:"balance"`
	Counts       []DraftPreviewCardCount   `json:"counts"`
	MemberPrices []DraftPreviewMemberPrice `json:"member_prices"`
}

// DraftPreviewCardCount 是卡上某个项目的剩余次数。
type DraftPreviewCardCount struct {
	ItemID   uuid.UUID `json:"item_id"`
	ItemName string    `json:"item_name"`
	Paid     int32     `json:"paid"`
	Gift     int32     `json:"gift"`
}

// DraftPreviewMemberPrice 是某张卡对某一行按第一个岗位员工计算的适用价格。
type DraftPreviewMemberPrice struct {
	Line        int          `json:"line"`
	ItemID      uuid.UUID    `json:"item_id"`
	Price       money.Amount `json:"price"`
	PriceSource string       `json:"price_source" enum:"standard,level,member"`
	LevelID     *uuid.UUID   `json:"level_id,omitempty"`
	CardTypeID  *uuid.UUID   `json:"card_type_id,omitempty"`
}

// PreviewOpenOrder 用当前生效规则或补录日规则预览一张开单草稿，供团购开单复用。
func PreviewOpenOrder(ctx context.Context, env ops.Env, in OpenOrderInput) (*DraftPreview, error) {
	day, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return nil, err
	}
	if in.PaperDate != nil {
		day, err = backfillDay(ctx, env, *in.PaperDate)
		if err != nil {
			return nil, err
		}
	}
	rules, err := settings.Effective(ctx, env.Q, env.Caller.StoreID, day)
	if err != nil {
		return nil, err
	}
	return buildDraftPreview(ctx, env, in.CustomerID, in.Items, rules, day)
}

func previewOpenOrder(ctx context.Context, env ops.Env, in *OpenOrderInput) (any, error) {
	out, err := PreviewOpenOrder(ctx, env, *in)
	if err != nil {
		return nil, err
	}
	who, err := PreviewCustomer(ctx, env, in.CustomerID)
	if err != nil {
		return nil, err
	}
	out.Title = "给" + who + "开单：" + strconv.Itoa(len(out.Lines)) + " 个项目，应收 " + ops.Yuan(draftTotal(out.Lines).Format())
	return out, nil
}

// PreviewCustomer 返回开单预览标题里称呼顾客的话：本店可查看的顾客写「顾客 姓名」；没填顾客或看不到时写「顾客」，不泄露看不到的人。
func PreviewCustomer(ctx context.Context, env ops.Env, id *uuid.UUID) (string, error) {
	if id == nil {
		return "顾客", nil
	}
	name, err := customers.PreviewName(ctx, env, *id)
	if errors.Is(err, ops.ErrNotFound) {
		return "顾客", nil
	}
	if err != nil {
		return "", err
	}
	return "顾客 " + name, nil
}

func draftTotal(lines []DraftPreviewLine) money.Total {
	total := money.Total{}
	for _, line := range lines {
		total = total.AddProduct(line.Price, 1)
	}
	return total
}

func priceSourceName(source string) string {
	switch source {
	case "level":
		return "级别价"
	case "member":
		return "会员价"
	}
	return "标准价"
}

// draftRows 是开单预览的关键数字：每个项目一行（价格和价格来源），再加应收合计。
// base 非空时是加项目前的应收，应收一行写成「改前 → 改后」。
func draftRows(lines []DraftPreviewLine, base *money.Total) []ops.PreviewRow {
	rows := make([]ops.PreviewRow, 0, len(lines)+1)
	for _, line := range lines {
		rows = append(rows, ops.Row(line.ItemName, ops.Yuan(line.Price.Format())+"（"+priceSourceName(line.PriceSource)+"）"))
	}
	total := draftTotal(lines)
	if base == nil {
		return append(rows, ops.Row("应收", ops.Yuan(total.Format())))
	}
	return append(rows, ops.Row("应收", ops.Move(ops.Yuan(base.Format()), ops.Yuan(base.AddTotal(total).Format()))))
}

func previewAddOrderItem(ctx context.Context, env ops.Env, in *AddOrderItemInput) (any, error) {
	order, err := env.Q.GetOrder(ctx, dbgen.GetOrderParams{StoreID: env.Caller.StoreID, ID: in.OrderID})
	if err != nil {
		return nil, ops.RowError(err)
	}
	if err := checkOrderState(order, "open"); err != nil {
		return nil, err
	}
	// 预览只读：闸门用 Check（不加咨询锁）并做同样的改单窗口/范围检查（#710）。
	if err := postingguard.Check(ctx, env.Q, env.Caller.StoreID, order.BusinessDate.Time, postingguard.OrderEdit); err != nil {
		return nil, err
	}
	if err := checkEdit(ctx, env, order, env.Now); err != nil {
		return nil, err
	}
	rules, err := settings.LoadSnapshot(ctx, env.Q, env.Caller.StoreID, order.SettingsSnapshotID)
	if err != nil {
		return nil, err
	}
	out, err := buildDraftPreview(ctx, env, &order.CustomerID, []OrderItemInput{in.Item}, rules, order.BusinessDate.Time)
	if err != nil {
		return nil, err
	}
	current, err := view(ctx, env, order)
	if err != nil {
		return nil, err
	}
	who, err := PreviewCustomer(ctx, env, &order.CustomerID)
	if err != nil {
		return nil, err
	}
	var before money.Total
	if err := before.Scan(current.Receivable); err != nil {
		return nil, err
	}
	out.Title = "给" + who + "的挂单加项目：" + joinNames(out.Lines) + "，应收增加 " + ops.Yuan(draftTotal(out.Lines).Format())
	out.Rows = draftRows(out.Lines, &before)
	return out, nil
}

func joinNames(lines []DraftPreviewLine) string {
	names := make([]string, len(lines))
	for i, line := range lines {
		names[i] = line.ItemName
	}
	return strings.Join(names, "、")
}

func buildDraftPreview(ctx context.Context, env ops.Env, customerID *uuid.UUID, in []OrderItemInput, rules settings.Rules, day time.Time) (*DraftPreview, error) {
	itemIDs := []uuid.UUID{}
	staffIDs := []uuid.UUID{}
	for _, line := range in {
		itemIDs = append(itemIDs, line.ItemID)
		for _, staff := range line.Staff {
			staffIDs = append(staffIDs, staff.StaffID)
		}
	}
	itemIDs = compactIDs(itemIDs)
	staffIDs = compactIDs(staffIDs)
	itemRows, err := env.Q.GetItems(ctx, dbgen.GetItemsParams{StoreID: env.Caller.StoreID, Ids: itemIDs})
	if err != nil {
		return nil, err
	}
	items := map[uuid.UUID]dbgen.Item{}
	for _, row := range itemRows {
		items[row.ID] = row
	}
	for _, id := range itemIDs {
		if _, ok := items[id]; !ok {
			return nil, ops.ErrNotFound
		}
	}
	positions, err := env.Q.ListItemPositions(ctx, dbgen.ListItemPositionsParams{StoreID: env.Caller.StoreID, ItemIds: itemIDs})
	if err != nil {
		return nil, err
	}
	slots := map[uuid.UUID]map[int16]bool{}
	for _, p := range positions {
		if slots[p.ItemID] == nil {
			slots[p.ItemID] = map[int16]bool{}
		}
		slots[p.ItemID][p.Slot] = true
	}
	levels, err := env.Q.ListItemLevelPrices(ctx, dbgen.ListItemLevelPricesParams{StoreID: env.Caller.StoreID, ItemIds: itemIDs})
	if err != nil {
		return nil, err
	}
	levelPrices := map[uuid.UUID]map[uuid.UUID]money.Amount{}
	for _, row := range levels {
		if levelPrices[row.ItemID] == nil {
			levelPrices[row.ItemID] = map[uuid.UUID]money.Amount{}
		}
		levelPrices[row.ItemID][row.LevelID] = row.Price
	}
	staffRows, err := env.Q.StaffLevels(ctx, dbgen.StaffLevelsParams{StoreID: env.Caller.StoreID, Ids: staffIDs})
	if err != nil {
		return nil, err
	}
	staff := map[uuid.UUID]dbgen.StaffLevelsRow{}
	for _, row := range staffRows {
		staff[row.ID] = row
	}
	out := &DraftPreview{Lines: make([]DraftPreviewLine, 0, len(in)), Cards: []DraftPreviewCard{}, Rows: []ops.PreviewRow{}}
	for _, line := range in {
		item := items[line.ItemID]
		preview := DraftPreviewLine{ItemID: item.ID, ItemName: item.Name, Staff: []DraftPreviewStaff{}}
		seen := map[int16]bool{}
		for _, assigned := range line.Staff {
			if !slots[item.ID][assigned.Slot] {
				return nil, ops.Rule("项目没有这个岗位")
			}
			if seen[assigned.Slot] {
				return nil, ops.Rule("同一岗位不能重复填员工")
			}
			seen[assigned.Slot] = true
			employee, ok := staff[assigned.StaffID]
			if !ok {
				return nil, ops.Rule("岗位上的员工必须是本店在职员工")
			}
			preview.Staff = append(preview.Staff, DraftPreviewStaff{Slot: assigned.Slot, StaffID: employee.ID, StaffName: employee.Name})
		}
		first := slotOneStaff(line.Staff)
		var levelID *uuid.UUID
		var levelPrice *money.Amount
		if first != nil {
			if employee, ok := staff[first.StaffID]; ok {
				levelID = employee.LevelID
				if levelID != nil {
					if price, ok := levelPrices[item.ID][*levelID]; ok {
						levelPrice = &price
					}
				}
			}
		}
		price := catalog.PriceFor(item, levelID, levelPrice, nil, nil, rules.MemberPriceRule())
		preview.Price, preview.PriceSource, preview.LevelID = price.Price, price.Source, price.LevelID
		out.Lines = append(out.Lines, preview)
	}
	out.Rows = draftRows(out.Lines, nil)
	if customerID == nil {
		return out, nil
	}
	if err := customers.CheckViewable(ctx, env, *customerID); err != nil {
		if errors.Is(err, ops.ErrNotFound) {
			return out, nil
		}
		return nil, err
	}
	cardRows, err := env.Q.ListCustomerCards(ctx, dbgen.ListCustomerCardsParams{StoreID: env.Caller.StoreID, CustomerID: *customerID})
	if err != nil {
		return nil, err
	}
	cardIDs := make([]uuid.UUID, len(cardRows))
	for i, row := range cardRows {
		cardIDs[i] = row.Card.ID
	}
	countRows, err := env.Q.RemainingCounts(ctx, cardIDs)
	if err != nil {
		return nil, err
	}
	counts := map[uuid.UUID][]dbgen.RemainingCountsRow{}
	for _, row := range countRows {
		counts[row.CardItem.CardID] = append(counts[row.CardItem.CardID], row)
	}
	wantedItems := map[uuid.UUID]bool{}
	for _, id := range itemIDs {
		wantedItems[id] = true
	}
	members, err := env.Q.ListItemMemberPrices(ctx, dbgen.ListItemMemberPricesParams{StoreID: env.Caller.StoreID, ItemIds: itemIDs})
	if err != nil {
		return nil, err
	}
	memberPrices := map[uuid.UUID]map[uuid.UUID]money.Amount{}
	for _, row := range members {
		if memberPrices[row.ItemID] == nil {
			memberPrices[row.ItemID] = map[uuid.UUID]money.Amount{}
		}
		memberPrices[row.ItemID][row.CardTypeID] = row.Price
	}
	for _, row := range cardRows {
		if row.Card.Status != "active" {
			continue
		}
		if row.Card.ExpiresOn.Valid && row.Card.ExpiresOn.Time.Before(day) {
			continue
		}
		balance, err := row.PrincipalAfter.Add(row.BonusAfter)
		if err != nil {
			return nil, err
		}
		hasBalance := row.Kind != cards.CountCard && balance.Cmp(money.Amount{}) > 0
		card := DraftPreviewCard{CardID: row.Card.ID, CardTypeID: row.Card.CardTypeID, CardTypeName: row.CardTypeName, Kind: row.Kind, Principal: row.PrincipalAfter, Bonus: row.BonusAfter, Balance: balance, Counts: []DraftPreviewCardCount{}, MemberPrices: []DraftPreviewMemberPrice{}}
		hasCounts := false
		for _, count := range counts[row.Card.ID] {
			if !wantedItems[count.CardItem.ItemID] || count.PaidAfter == 0 && count.GiftAfter == 0 {
				continue
			}
			hasCounts = true
			card.Counts = append(card.Counts, DraftPreviewCardCount{ItemID: count.CardItem.ItemID, ItemName: count.ItemName, Paid: count.PaidAfter, Gift: count.GiftAfter})
		}
		if !hasBalance && !hasCounts {
			continue
		}
		if row.Kind != cards.CountCard {
			for i, line := range out.Lines {
				item := items[line.ItemID]
				member, ok := memberPrices[item.ID][row.Card.CardTypeID]
				if !ok {
					continue
				}
				var levelPrice *money.Amount
				if line.LevelID != nil {
					if price, ok := levelPrices[item.ID][*line.LevelID]; ok {
						levelPrice = &price
					}
				}
				price := catalog.PriceFor(item, line.LevelID, levelPrice, &member, &row.Card.CardTypeID, rules.MemberPriceRule())
				card.MemberPrices = append(card.MemberPrices, DraftPreviewMemberPrice{Line: i, ItemID: item.ID, Price: price.Price, PriceSource: price.Source, LevelID: price.LevelID, CardTypeID: price.CardTypeID})
			}
		}
		out.Cards = append(out.Cards, card)
	}
	return out, nil
}

func slotOneStaff(staff []OrderItemStaffInput) *OrderItemStaffInput {
	for i := range staff {
		if staff[i].Slot == 1 {
			return &staff[i]
		}
	}
	return nil
}

func compactIDs(ids []uuid.UUID) []uuid.UUID {
	seen := map[uuid.UUID]bool{}
	out := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}
