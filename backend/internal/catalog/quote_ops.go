package catalog

import (
	"context"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/alias"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/privacy"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

var selfStaffWords = []string{"我", "我自己", "自己", "本人"}

const maxQuoteCandidates = 10

// QuotePriceInput 是按名称/别名或 ID 一次查齐标准价、级别价和会员/持卡价的参数。
type QuotePriceInput struct {
	ItemID     *uuid.UUID `json:"item_id,omitempty" doc:"项目 ID；与 item 二选一"`
	Item       string     `json:"item,omitempty" maxLength:"60" doc:"项目名称或别名；与 item_id 二选一"`
	StaffID    *uuid.UUID `json:"staff_id,omitempty" doc:"员工 ID（可选）；填了则查该员工级别价"`
	Staff      string     `json:"staff,omitempty" maxLength:"60" doc:"员工姓名、别名或「我」（可选）；填了则查该员工级别价"`
	CustomerID *uuid.UUID `json:"customer_id,omitempty" doc:"顾客 ID（可选）；有 customer.view 权限时查该顾客有效卡的适用价"`
	Customer   string     `json:"customer,omitempty" maxLength:"60" doc:"顾客姓名、别名或手机号（可选）；有 customer.view 权限时查该顾客有效卡的适用价"`
}

// QuoteCandidate 是按名称/别名解析出现多个候选时的条目。
type QuoteCandidate struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Phone       *string   `json:"phone,omitempty"`
	PhoneMasked bool      `json:"phone_masked,omitempty"`
	MatchAlias  string    `json:"match_alias,omitempty"`
}

// QuoteItemSummary 是报价命中的项目摘要。
type QuoteItemSummary struct {
	ID            uuid.UUID    `json:"id"`
	Name          string       `json:"name" aitext:"staff"`
	Kind          string       `json:"kind"`
	Discountable  bool         `json:"discountable"`
	StandardPrice money.Amount `json:"standard_price"`
}

// QuoteStaffSummary 是报价命中的员工及级别摘要。
type QuoteStaffSummary struct {
	ID        uuid.UUID  `json:"id"`
	Name      string     `json:"name"`
	LevelID   *uuid.UUID `json:"level_id,omitempty"`
	LevelName string     `json:"level_name,omitempty"`
}

// QuoteCustomerSummary 是报价命中的顾客摘要，手机号按调用者权限打码。
type QuoteCustomerSummary struct {
	ID          uuid.UUID `json:"id"`
	Name        *string   `json:"name"`
	Phone       *string   `json:"phone"`
	PhoneMasked bool      `json:"phone_masked"`
}

// QuoteMemberPrice 是项目按卡类型配置的会员价及按门店规则算出的适用价。
type QuoteMemberPrice struct {
	CardTypeID      uuid.UUID    `json:"card_type_id"`
	CardTypeName    string       `json:"card_type_name" aitext:"staff"`
	MemberPrice     money.Amount `json:"member_price"`
	ApplicablePrice money.Amount `json:"applicable_price"`
	Source          string       `json:"source" enum:"standard,level,member"`
}

// QuoteCardPrice 是顾客名下一张有效卡在本项目上的计价结果（含会员价或卡折扣）。
type QuoteCardPrice struct {
	CardID          uuid.UUID      `json:"card_id"`
	CardTypeID      uuid.UUID      `json:"card_type_id"`
	CardTypeName    string         `json:"card_type_name" aitext:"staff"`
	Kind            string         `json:"kind"`
	Balance         string         `json:"balance"`
	DiscountPercent *money.Percent `json:"discount_percent,omitempty"`
	MemberPrice     *money.Amount  `json:"member_price,omitempty"`
	Discount        money.Amount   `json:"discount"`
	NetPrice        money.Amount   `json:"net_price"`
	Source          string         `json:"source" enum:"standard,level,member,card_discount"`
}

// QuotePriceResult 是一次查价返回的标准价、级别价、会员价和顾客持卡价。
type QuotePriceResult struct {
	Status             string                `json:"status" enum:"quoted,ambiguous,not_found"`
	Item               *QuoteItemSummary     `json:"item,omitempty"`
	Staff              *QuoteStaffSummary    `json:"staff,omitempty"`
	Customer           *QuoteCustomerSummary `json:"customer,omitempty"`
	CustomerNote       string                `json:"customer_note,omitempty"`
	StandardPrice      *money.Amount         `json:"standard_price,omitempty"`
	LevelPrice         *money.Amount         `json:"level_price,omitempty"`
	BasePrice          *money.Amount         `json:"base_price,omitempty"`
	BaseSource         string                `json:"base_source,omitempty" enum:"standard,level"`
	MemberPriceRule    string                `json:"member_price_rule,omitempty"`
	MemberPrices       []QuoteMemberPrice    `json:"member_prices"`
	CardPrices         []QuoteCardPrice      `json:"card_prices"`
	ItemCandidates     []QuoteCandidate      `json:"item_candidates"`
	StaffCandidates    []QuoteCandidate      `json:"staff_candidates"`
	CustomerCandidates []QuoteCandidate      `json:"customer_candidates"`
}

func registerQuotePrice(r *ops.Registry) {
	ops.Register(r, ops.Operation[QuotePriceInput, QuotePriceResult]{
		Name:       "quote_price",
		Summary:    "按项目名称/别名（或 ID）、可选员工名称/别名/「我」和可选顾客名称/别名，一次查齐标准价、级别价、会员价及顾客持卡价",
		Kind:       ops.Read,
		Permission: ops.LoggedIn,
		AI:         ops.AIDirect,
		Handle:     quotePrice,
	})
}

func emptyQuotePrice(status string) *QuotePriceResult {
	return &QuotePriceResult{
		Status:             status,
		MemberPrices:       []QuoteMemberPrice{},
		CardPrices:         []QuoteCardPrice{},
		ItemCandidates:     []QuoteCandidate{},
		StaffCandidates:    []QuoteCandidate{},
		CustomerCandidates: []QuoteCandidate{},
	}
}

func quotePrice(ctx context.Context, env ops.Env, in *QuotePriceInput) (*QuotePriceResult, error) {
	itemTerm := strings.TrimSpace(in.Item)
	if in.ItemID == nil && itemTerm == "" {
		return nil, ops.Rule("请填写项目编号（item_id）或项目名称/别名（item）")
	}

	itemRow, itemCands, err := resolveQuoteItem(ctx, env, in.ItemID, itemTerm)
	if err != nil {
		return nil, err
	}
	if len(itemCands) > 1 {
		out := emptyQuotePrice("ambiguous")
		out.ItemCandidates = itemCands
		return out, nil
	}
	if itemRow == nil {
		return emptyQuotePrice("not_found"), nil
	}

	staffTerm := strings.TrimSpace(in.Staff)
	var staffRow *dbgen.ListSlotStaffRow
	if in.StaffID != nil || staffTerm != "" {
		var staffCands []QuoteCandidate
		staffRow, staffCands, err = resolveQuoteStaff(ctx, env, in.StaffID, staffTerm)
		if err != nil {
			return nil, err
		}
		if len(staffCands) > 1 {
			out := emptyQuotePrice("ambiguous")
			out.StaffCandidates = staffCands
			return out, nil
		}
		if staffRow == nil {
			return emptyQuotePrice("not_found"), nil
		}
	}

	customerTerm := strings.TrimSpace(in.Customer)
	var customerRow *dbgen.Customer
	customerNote := ""
	if in.CustomerID != nil || customerTerm != "" {
		if !env.Caller.Has(perm.CustomerView) {
			customerNote = "当前账号没有查看顾客档案的权限，未查询顾客持卡价"
		} else {
			var custCands []QuoteCandidate
			customerRow, custCands, err = resolveQuoteCustomer(ctx, env, in.CustomerID, customerTerm)
			if err != nil {
				return nil, err
			}
			if len(custCands) > 1 {
				out := emptyQuotePrice("ambiguous")
				out.CustomerCandidates = custCands
				return out, nil
			}
			if customerRow == nil {
				customerNote = "未找到可见顾客，仅返回项目标准价、级别价和会员价"
			}
		}
	}

	day, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return nil, err
	}
	rules, err := settings.Effective(ctx, env.Q, env.Caller.StoreID, day)
	if err != nil {
		return nil, err
	}

	out := emptyQuotePrice("quoted")
	out.CustomerNote = customerNote
	out.MemberPriceRule = rules.MemberPriceRule()
	out.Item = &QuoteItemSummary{
		ID:            itemRow.ID,
		Name:          itemRow.Name,
		Kind:          itemRow.Kind,
		Discountable:  itemRow.Discountable,
		StandardPrice: itemRow.Price,
	}
	stdPrice := itemRow.Price
	out.StandardPrice = &stdPrice

	var levelID *uuid.UUID
	var levelPrice *money.Amount
	if staffRow != nil {
		slRows, err := env.Q.StaffLevels(ctx, dbgen.StaffLevelsParams{StoreID: env.Caller.StoreID, Ids: []uuid.UUID{staffRow.ID}})
		if err != nil {
			return nil, err
		}
		if len(slRows) == 1 {
			levelID = slRows[0].LevelID
		}
		staffSum := &QuoteStaffSummary{ID: staffRow.ID, Name: staffRow.Name, LevelID: levelID}
		if levelID != nil {
			levels, err := env.Q.ListLevels(ctx, env.Caller.StoreID)
			if err != nil {
				return nil, err
			}
			for _, lv := range levels {
				if lv.ID == *levelID {
					staffSum.LevelName = lv.Name
					break
				}
			}
			lpRows, err := env.Q.ListItemLevelPrices(ctx, dbgen.ListItemLevelPricesParams{StoreID: env.Caller.StoreID, ItemIds: []uuid.UUID{itemRow.ID}})
			if err != nil {
				return nil, err
			}
			for _, lp := range lpRows {
				if lp.LevelID == *levelID {
					p := lp.Price
					levelPrice = &p
					break
				}
			}
		}
		out.Staff = staffSum
	}
	base := PriceFor(*itemRow, levelID, levelPrice, nil, nil, rules.MemberPriceRule())
	out.LevelPrice = levelPrice
	out.BasePrice = &base.Price
	out.BaseSource = base.Source

	memberRows, err := env.Q.ListItemMemberPrices(ctx, dbgen.ListItemMemberPricesParams{StoreID: env.Caller.StoreID, ItemIds: []uuid.UUID{itemRow.ID}})
	if err != nil {
		return nil, err
	}
	memberByType := map[uuid.UUID]money.Amount{}
	typeIDSet := map[uuid.UUID]bool{}
	typeIDs := []uuid.UUID{}
	addTypeID := func(id uuid.UUID) {
		if !typeIDSet[id] {
			typeIDSet[id] = true
			typeIDs = append(typeIDs, id)
		}
	}
	for _, m := range memberRows {
		memberByType[m.CardTypeID] = m.Price
		addTypeID(m.CardTypeID)
	}

	var customerCards []dbgen.ListCustomerCardsRow
	if customerRow != nil {
		phone := customerRow.Phone
		masked := false
		if phone != nil && !env.Caller.Has(perm.CustomerFullPhone) {
			m := privacy.MaskPhone(*phone)
			phone = &m
			masked = true
		}
		out.Customer = &QuoteCustomerSummary{
			ID:          customerRow.ID,
			Name:        customerRow.Name,
			Phone:       phone,
			PhoneMasked: masked,
		}
		allCards, err := env.Q.ListCustomerCards(ctx, dbgen.ListCustomerCardsParams{
			StoreID:    env.Caller.StoreID,
			CustomerID: customerRow.ID,
		})
		if err != nil {
			return nil, err
		}
		for _, c := range allCards {
			if c.Card.Status != "active" {
				continue
			}
			if c.Card.ExpiresOn.Valid && c.Card.ExpiresOn.Time.Before(day) {
				continue
			}
			customerCards = append(customerCards, c)
			addTypeID(c.Card.CardTypeID)
		}
	}

	cardTypes := map[uuid.UUID]dbgen.CardType{}
	if len(typeIDs) > 0 {
		ctRows, err := env.Q.GetCardTypes(ctx, dbgen.GetCardTypesParams{StoreID: env.Caller.StoreID, Ids: typeIDs})
		if err != nil {
			return nil, err
		}
		for _, ct := range ctRows {
			cardTypes[ct.ID] = ct
		}
	}

	for _, m := range memberRows {
		mp := m.Price
		quoted := PriceFor(*itemRow, levelID, levelPrice, &mp, &m.CardTypeID, rules.MemberPriceRule())
		out.MemberPrices = append(out.MemberPrices, QuoteMemberPrice{
			CardTypeID:      m.CardTypeID,
			CardTypeName:    cardTypes[m.CardTypeID].Name,
			MemberPrice:     mp,
			ApplicablePrice: quoted.Price,
			Source:          quoted.Source,
		})
	}

	for _, c := range customerCards {
		ct := cardTypes[c.Card.CardTypeID]
		bal := money.Total{}.AddProduct(c.PrincipalAfter, 1).AddProduct(c.BonusAfter, 1)
		var mpPtr *money.Amount
		if mp, ok := memberByType[c.Card.CardTypeID]; ok {
			mpCopy := mp
			mpPtr = &mpCopy
		}
		cp := QuoteCardPrice{
			CardID:          c.Card.ID,
			CardTypeID:      c.Card.CardTypeID,
			CardTypeName:    c.CardTypeName,
			Kind:            c.Kind,
			Balance:         bal.Format(),
			DiscountPercent: ct.DiscountPercent,
			MemberPrice:     mpPtr,
			NetPrice:        base.Price,
			Source:          base.Source,
		}
		if UseMemberPrice(itemRow.Discountable, mpPtr, base.Price, rules.MemberPriceRule()) {
			cp.NetPrice = *mpPtr
			cp.Source = "member"
		} else if itemRow.Discountable && ct.DiscountPercent != nil {
			disc := base.Price.Discount(*ct.DiscountPercent)
			net, err := base.Price.Apply(money.Amount{}.Sub(disc))
			if err != nil {
				return nil, err
			}
			cp.Discount = disc
			cp.NetPrice = net
			cp.Source = "card_discount"
		}
		out.CardPrices = append(out.CardPrices, cp)
	}
	return out, nil
}

func layeredMatches(found []alias.Match, keep func(alias.Match) bool) []alias.Match {
	var exactName, exactAlias, contains []alias.Match
	for _, m := range found {
		if !keep(m) {
			continue
		}
		switch {
		case m.Exact && m.Alias == "":
			exactName = append(exactName, m)
		case m.Exact:
			exactAlias = append(exactAlias, m)
		default:
			contains = append(contains, m)
		}
	}
	for _, layer := range [][]alias.Match{exactName, exactAlias, contains} {
		if len(layer) > 0 {
			return layer
		}
	}
	return nil
}

func resolveQuoteItem(ctx context.Context, env ops.Env, id *uuid.UUID, term string) (*dbgen.Item, []QuoteCandidate, error) {
	store := env.Caller.StoreID
	if id != nil {
		rows, err := env.Q.GetItems(ctx, dbgen.GetItemsParams{StoreID: store, Ids: []uuid.UUID{*id}})
		if err != nil {
			return nil, nil, err
		}
		if len(rows) == 0 {
			return nil, nil, ops.ErrNotFound
		}
		if !rows[0].Active {
			return nil, nil, ops.Rule("项目已停用")
		}
		return &rows[0], nil, nil
	}
	found, err := alias.Resolve(ctx, env.Q, store, alias.KindItem, term)
	if err != nil {
		return nil, nil, err
	}
	layer := layeredMatches(found, func(m alias.Match) bool { return m.Active })
	if len(layer) == 0 {
		return nil, nil, nil
	}
	if len(layer) > 1 {
		if len(layer) > maxQuoteCandidates {
			layer = layer[:maxQuoteCandidates]
		}
		cands := make([]QuoteCandidate, 0, len(layer))
		for _, m := range layer {
			cands = append(cands, QuoteCandidate{ID: m.ID, Name: m.Name, MatchAlias: m.Alias})
		}
		return nil, cands, nil
	}
	rows, err := env.Q.GetItems(ctx, dbgen.GetItemsParams{StoreID: store, Ids: []uuid.UUID{layer[0].ID}})
	if err != nil {
		return nil, nil, err
	}
	if len(rows) == 0 {
		return nil, nil, nil
	}
	return &rows[0], nil, nil
}

func resolveQuoteStaff(ctx context.Context, env ops.Env, id *uuid.UUID, term string) (*dbgen.ListSlotStaffRow, []QuoteCandidate, error) {
	store := env.Caller.StoreID
	var ids []uuid.UUID
	matchAlias := map[uuid.UUID]string{}
	switch {
	case id != nil:
		ids = []uuid.UUID{*id}
	case slices.Contains(selfStaffWords, term):
		if env.Caller.StaffID == uuid.Nil {
			// rule-untested: quote_price 要求 ops.LoggedIn，调用方必有员工身份
			return nil, nil, ops.Rule("当前调用没有员工身份，不能使用「我」")
		}
		ids = []uuid.UUID{env.Caller.StaffID}
	default:
		found, err := alias.Resolve(ctx, env.Q, store, alias.KindStaff, term)
		if err != nil {
			return nil, nil, err
		}
		for _, m := range layeredMatches(found, func(m alias.Match) bool { return m.Active }) {
			ids = append(ids, m.ID)
			matchAlias[m.ID] = m.Alias
		}
	}
	if len(ids) == 0 {
		return nil, nil, nil
	}
	rows, err := env.Q.ListSlotStaff(ctx, dbgen.ListSlotStaffParams{StoreID: store, Ids: ids})
	if err != nil {
		return nil, nil, err
	}
	byID := map[uuid.UUID]dbgen.ListSlotStaffRow{}
	for _, r := range rows {
		if r.Active {
			byID[r.ID] = r
		}
	}
	active := make([]dbgen.ListSlotStaffRow, 0, len(ids))
	for _, sid := range ids {
		if r, ok := byID[sid]; ok {
			active = append(active, r)
		}
	}
	if len(active) == 0 {
		if id != nil {
			return nil, nil, ops.ErrNotFound
		}
		return nil, nil, nil
	}
	if len(active) > 1 {
		if len(active) > maxQuoteCandidates {
			active = active[:maxQuoteCandidates]
		}
		cands := make([]QuoteCandidate, 0, len(active))
		for _, r := range active {
			cands = append(cands, QuoteCandidate{ID: r.ID, Name: r.Name, MatchAlias: matchAlias[r.ID]})
		}
		return nil, cands, nil
	}
	return &active[0], nil, nil
}

func quoteDigitsOnly(text string) (string, bool) {
	cleaned := strings.Map(func(r rune) rune {
		switch r {
		case '-', ' ', '\t':
			return -1
		}
		return r
	}, text)
	if cleaned == "" {
		return "", false
	}
	for _, r := range cleaned {
		if r < '0' || r > '9' {
			return "", false
		}
	}
	return cleaned, true
}

func resolveQuoteCustomer(ctx context.Context, env ops.Env, id *uuid.UUID, term string) (*dbgen.Customer, []QuoteCandidate, error) {
	ok, selfID := env.Caller.ScopeFilter(perm.CustomerView)
	if !ok {
		return nil, nil, nil
	}
	canSee := func(r dbgen.Customer) bool {
		return r.MergedInto == nil && (selfID == nil || (r.ResponsibleStaffID != nil && *r.ResponsibleStaffID == *selfID))
	}
	store := env.Caller.StoreID
	if id != nil {
		rows, err := env.Q.GetCustomers(ctx, dbgen.GetCustomersParams{StoreID: store, Ids: []uuid.UUID{*id}})
		if err != nil {
			return nil, nil, err
		}
		if len(rows) == 0 || !canSee(rows[0]) {
			return nil, nil, nil
		}
		return &rows[0], nil, nil
	}
	var matched []dbgen.Customer
	matchAlias := map[uuid.UUID]string{}
	if digits, ok := quoteDigitsOnly(term); ok && (len(digits) == 11 || len(digits) == 4) {
		var rows []dbgen.Customer
		var err error
		if len(digits) == 11 {
			rows, err = env.Q.ListSlotCustomersByPhone(ctx, dbgen.ListSlotCustomersByPhoneParams{StoreID: store, Phone: digits})
		} else {
			rows, err = env.Q.ListSlotCustomersByLast4(ctx, dbgen.ListSlotCustomersByLast4Params{StoreID: store, Last4: digits})
		}
		if err != nil {
			return nil, nil, err
		}
		for _, r := range rows {
			if canSee(r) {
				matched = append(matched, r)
			}
		}
	} else {
		found, err := alias.Resolve(ctx, env.Q, store, alias.KindCustomer, term)
		if err != nil {
			return nil, nil, err
		}
		if len(found) == 0 {
			return nil, nil, nil
		}
		ids := make([]uuid.UUID, 0, len(found))
		for _, m := range found {
			ids = append(ids, m.ID)
			matchAlias[m.ID] = m.Alias
		}
		rows, err := env.Q.GetCustomers(ctx, dbgen.GetCustomersParams{StoreID: store, Ids: ids})
		if err != nil {
			return nil, nil, err
		}
		visible := map[uuid.UUID]dbgen.Customer{}
		for _, r := range rows {
			if canSee(r) {
				visible[r.ID] = r
			}
		}
		for _, m := range layeredMatches(found, func(m alias.Match) bool { _, ok := visible[m.ID]; return ok }) {
			matched = append(matched, visible[m.ID])
		}
	}
	if len(matched) == 0 {
		return nil, nil, nil
	}
	if len(matched) > 1 {
		if len(matched) > maxQuoteCandidates {
			matched = matched[:maxQuoteCandidates]
		}
		cands := make([]QuoteCandidate, 0, len(matched))
		for _, r := range matched {
			name := "未留名"
			if r.Name != nil && *r.Name != "" {
				name = *r.Name
			}
			phone := r.Phone
			masked := false
			if phone != nil && !env.Caller.Has(perm.CustomerFullPhone) {
				m := privacy.MaskPhone(*phone)
				phone = &m
				masked = true
			}
			cands = append(cands, QuoteCandidate{
				ID:          r.ID,
				Name:        name,
				Phone:       phone,
				PhoneMasked: masked,
				MatchAlias:  matchAlias[r.ID],
			})
		}
		return nil, cands, nil
	}
	return &matched[0], nil, nil
}
