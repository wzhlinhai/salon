package customers

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/alias"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

const (
	defaultRecentPaidOrders = 5
	maxRecentPaidOrders     = 20
	maxContextCandidates    = 10
	maxContextAppointments  = 20
	customerNotFoundHint    = "已在当前权限范围内按姓名、别名与手机号检索无匹配顾客；若用户未提供其他别名或手机号，无需反复调用搜索或列表接口，直接如实说明未找到即可。"
)

// LookupCustomerContextInput 是按顾客 ID 或姓名/别名/手机号一次查齐顾客上下文的参数。
type LookupCustomerContextInput struct {
	CustomerID  *uuid.UUID `json:"customer_id,omitempty" doc:"顾客 ID；与 query 二选一"`
	Query       string     `json:"query,omitempty" maxLength:"60" doc:"顾客姓名、别名、完整手机号或手机后四位；与 customer_id 二选一"`
	RecentLimit int32      `json:"recent_limit,omitempty" minimum:"0" maximum:"20" doc:"最多返回多少条近期已结账单，不填默认 5 条"`
}

// CustomerContextCandidate 是查询命中多位顾客时的候选摘要，手机号按调用者权限打码。
type CustomerContextCandidate struct {
	ID          uuid.UUID `json:"id"`
	Name        *string   `json:"name"`
	Phone       *string   `json:"phone"`
	PhoneMasked bool      `json:"phone_masked"`
	Gender      *string   `json:"gender"`
	Aliases     []string  `json:"aliases"`
	MatchAlias  string    `json:"match_alias,omitempty"`
}

// CustomerContextCardCount 是有效卡上单个项目的剩余次数。
type CustomerContextCardCount struct {
	ItemID   uuid.UUID `json:"item_id"`
	ItemName string    `json:"item_name" aitext:"staff"`
	Paid     int32     `json:"paid"`
	Gift     int32     `json:"gift"`
}

// CustomerContextCard 是顾客名下未退且未过期的有效卡摘要。
type CustomerContextCard struct {
	ID           uuid.UUID                  `json:"id"`
	CardTypeID   uuid.UUID                  `json:"card_type_id"`
	CardTypeName string                     `json:"card_type_name" aitext:"staff"`
	Kind         string                     `json:"kind"`
	Principal    money.Amount               `json:"principal"`
	Bonus        money.Amount               `json:"bonus"`
	Balance      string                     `json:"balance"`
	Points       int64                      `json:"points"`
	ExpiresOn    *string                    `json:"expires_on,omitempty"`
	Counts       []CustomerContextCardCount `json:"counts"`
}

// CustomerContextOrderItem 是顾客单据摘要里的一条有效项目行。
type CustomerContextOrderItem struct {
	ID          uuid.UUID    `json:"id"`
	ItemID      uuid.UUID    `json:"item_id"`
	ItemName    string       `json:"item_name" aitext:"staff"`
	Price       money.Amount `json:"price"`
	Discount    money.Amount `json:"discount"`
	PriceSource string       `json:"price_source"`
	StaffNames  []string     `json:"staff_names"`
}

// CustomerContextOrder 是顾客的挂单或近期已结账单摘要。
type CustomerContextOrder struct {
	ID           uuid.UUID                  `json:"id"`
	Status       string                     `json:"status"`
	BusinessDate string                     `json:"business_date" format:"date"`
	OpenedAt     time.Time                  `json:"opened_at"`
	Designated   bool                       `json:"designated"`
	Receivable   string                     `json:"receivable"`
	Discount     string                     `json:"discount"`
	Net          string                     `json:"net"`
	Items        []CustomerContextOrderItem `json:"items"`
	PayMethods   []string                   `json:"pay_methods"`
}

// CustomerContextAppointment 是顾客未来待到店的预约摘要。
type CustomerContextAppointment struct {
	ID        uuid.UUID `json:"id"`
	Status    string    `json:"status"`
	StartsAt  time.Time `json:"starts_at"`
	EndsAt    time.Time `json:"ends_at"`
	StaffID   uuid.UUID `json:"staff_id"`
	StaffName string    `json:"staff_name"`
	ItemNames []string  `json:"item_names"`
	Note      *string   `json:"note,omitempty" aitext:"staff"`
}

// CustomerContext 是一次查询返回的顾客完整上下文：档案、有效卡、挂单、未来预约和近期已结账单。
type CustomerContext struct {
	Status               string                       `json:"status" enum:"found,ambiguous,not_found"`
	Hint                 string                       `json:"hint,omitempty" doc:"未命中时的操作提示"`
	Customer             *Customer                    `json:"customer,omitempty"`
	Candidates           []CustomerContextCandidate   `json:"candidates"`
	ActiveCards          []CustomerContextCard        `json:"active_cards"`
	OpenOrders           []CustomerContextOrder       `json:"open_orders"`
	UpcomingAppointments []CustomerContextAppointment `json:"upcoming_appointments"`
	RecentPaidOrders     []CustomerContextOrder       `json:"recent_paid_orders"`
}

func registerContext(r *ops.Registry) {
	ops.Register(r, ops.Operation[LookupCustomerContextInput, CustomerContext]{
		Name:       "lookup_customer_context",
		Summary:    "查单个顾客档案、备注、有效卡、挂单、未来预约和近期消费的首选综合工具：按顾客 ID 或姓名、别名、手机号一次查齐；重名返回候选列表，未找到时直接按提示说明即可，无需反复搜索",
		Kind:       ops.Read,
		Permission: perm.CustomerView,
		ScopedBy:   perm.CustomerView,
		AI:         ops.AIDirect,
		Handle:     lookupCustomerContext,
	})
}

func emptyCustomerContext(status string) *CustomerContext {
	return &CustomerContext{
		Status:               status,
		Candidates:           []CustomerContextCandidate{},
		ActiveCards:          []CustomerContextCard{},
		OpenOrders:           []CustomerContextOrder{},
		UpcomingAppointments: []CustomerContextAppointment{},
		RecentPaidOrders:     []CustomerContextOrder{},
	}
}

func lookupCustomerContext(ctx context.Context, env ops.Env, in *LookupCustomerContextInput) (*CustomerContext, error) {
	query := strings.TrimSpace(in.Query)
	if in.CustomerID == nil && query == "" {
		return nil, ops.Rule("请填写顾客编号（customer_id）或姓名、别名、手机号（query）")
	}
	var target dbgen.Customer
	if in.CustomerID != nil {
		row, err := env.Q.GetCustomer(ctx, *in.CustomerID)
		if err != nil {
			return nil, rowError(err)
		}
		if !canView(env.Caller, row) {
			return nil, ops.ErrNotFound
		}
		target = row
	} else {
		rows, matchAliases, err := resolveCustomerQuery(ctx, env, query)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			out := emptyCustomerContext("not_found")
			out.Hint = customerNotFoundHint
			return out, nil
		}
		if len(rows) > 1 {
			return ambiguousCustomerContext(ctx, env, rows, matchAliases)
		}
		target = rows[0]
	}

	profile, err := view(ctx, env, target)
	if err != nil {
		return nil, err
	}
	out := emptyCustomerContext("found")
	out.Customer = mask(env, profile)

	today, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return nil, err
	}
	activeCards, err := loadContextCards(ctx, env, target.ID, today)
	if err != nil {
		return nil, err
	}
	out.ActiveCards = activeCards

	recentLimit := in.RecentLimit
	if recentLimit == 0 {
		recentLimit = defaultRecentPaidOrders
	}
	if recentLimit > maxRecentPaidOrders {
		recentLimit = maxRecentPaidOrders
	}

	openRowsAll, err := env.Q.ListOpenOrders(ctx, env.Caller.StoreID)
	if err != nil {
		return nil, err
	}
	openRows := make([]dbgen.Order, 0)
	for _, o := range openRowsAll {
		if o.CustomerID == target.ID {
			openRows = append(openRows, o)
		}
	}

	histRows, err := env.Q.ListCustomerOrders(ctx, dbgen.ListCustomerOrdersParams{
		StoreID:    env.Caller.StoreID,
		CustomerID: target.ID,
		RowLimit:   recentLimit * 2,
	})
	if err != nil {
		return nil, err
	}
	paidRows := make([]dbgen.Order, 0, recentLimit)
	for _, o := range histRows {
		if o.Status == "paid" {
			paidRows = append(paidRows, o)
			if int32(len(paidRows)) >= recentLimit {
				break
			}
		}
	}

	apptRowsAll, err := env.Q.ListCustomerAppointments(ctx, dbgen.ListCustomerAppointmentsParams{
		StoreID:    env.Caller.StoreID,
		CustomerID: &target.ID,
		Now:        pgtype.Timestamptz{Time: env.Now, Valid: true},
		RowLimit:   maxContextAppointments,
	})
	if err != nil {
		return nil, err
	}
	upcomingRows := make([]dbgen.Appointment, 0)
	for _, a := range apptRowsAll {
		if (a.Status == "pending" || a.Status == "confirmed") && !a.EndsAt.Time.Before(env.Now) {
			upcomingRows = append(upcomingRows, a)
		}
	}

	openOrders, paidOrders, upcomingAppts, err := buildContextOrdersAndAppts(ctx, env, openRows, paidRows, upcomingRows)
	if err != nil {
		return nil, err
	}
	out.OpenOrders = openOrders
	out.RecentPaidOrders = paidOrders
	out.UpcomingAppointments = upcomingAppts
	return out, nil
}

func digitsOnly(text string) (string, bool) {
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

func resolveCustomerQuery(ctx context.Context, env ops.Env, query string) ([]dbgen.Customer, map[uuid.UUID]string, error) {
	store := env.Caller.StoreID
	matchAliases := map[uuid.UUID]string{}
	if digits, ok := digitsOnly(query); ok && (len(digits) == 11 || len(digits) == 4) {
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
		out := make([]dbgen.Customer, 0, len(rows))
		for _, r := range rows {
			if r.MergedInto == nil && canView(env.Caller, r) {
				out = append(out, r)
			}
		}
		return out, matchAliases, nil
	}

	found, err := alias.Resolve(ctx, env.Q, store, alias.KindCustomer, query)
	if err != nil {
		return nil, nil, err
	}
	if len(found) == 0 {
		return nil, matchAliases, nil
	}
	ids := make([]uuid.UUID, 0, len(found))
	for _, m := range found {
		ids = append(ids, m.ID)
		if m.Alias != "" {
			matchAliases[m.ID] = m.Alias
		}
	}
	rows, err := env.Q.GetCustomers(ctx, dbgen.GetCustomersParams{StoreID: store, Ids: ids})
	if err != nil {
		return nil, nil, err
	}
	visible := make(map[uuid.UUID]dbgen.Customer, len(rows))
	for _, r := range rows {
		if r.MergedInto == nil && canView(env.Caller, r) {
			visible[r.ID] = r
		}
	}
	var exactName, exactAlias, contains []alias.Match
	for _, m := range found {
		if _, ok := visible[m.ID]; !ok {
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
	var layer []alias.Match
	for _, candidateLayer := range [][]alias.Match{exactName, exactAlias, contains} {
		if len(candidateLayer) > 0 {
			layer = candidateLayer
			break
		}
	}
	out := make([]dbgen.Customer, 0, len(layer))
	for _, m := range layer {
		out = append(out, visible[m.ID])
	}
	return out, matchAliases, nil
}

func ambiguousCustomerContext(ctx context.Context, env ops.Env, rows []dbgen.Customer, matchAliases map[uuid.UUID]string) (*CustomerContext, error) {
	if len(rows) > maxContextCandidates {
		rows = rows[:maxContextCandidates]
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	aliases, err := alias.Load(ctx, env.Q, env.Caller.StoreID, alias.KindCustomer, ids)
	if err != nil {
		return nil, err
	}
	out := emptyCustomerContext("ambiguous")
	for _, r := range rows {
		c := mask(env, &Customer{ID: r.ID, Name: r.Name, Phone: r.Phone, Gender: r.Gender})
		out.Candidates = append(out.Candidates, CustomerContextCandidate{
			ID:          c.ID,
			Name:        c.Name,
			Phone:       c.Phone,
			PhoneMasked: c.PhoneMasked,
			Gender:      c.Gender,
			Aliases:     alias.Of(aliases, r.ID),
			MatchAlias:  matchAliases[r.ID],
		})
	}
	return out, nil
}

func loadContextCards(ctx context.Context, env ops.Env, customerID uuid.UUID, today time.Time) ([]CustomerContextCard, error) {
	rows, err := env.Q.ListCustomerCards(ctx, dbgen.ListCustomerCardsParams{
		StoreID:    env.Caller.StoreID,
		CustomerID: customerID,
	})
	if err != nil {
		return nil, err
	}
	active := make([]dbgen.ListCustomerCardsRow, 0, len(rows))
	cardIDs := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		if r.Card.Status != "active" {
			continue
		}
		if r.Card.ExpiresOn.Valid && r.Card.ExpiresOn.Time.Before(today) {
			continue
		}
		active = append(active, r)
		cardIDs = append(cardIDs, r.Card.ID)
	}
	if len(active) == 0 {
		return []CustomerContextCard{}, nil
	}
	countRows, err := env.Q.RemainingCounts(ctx, cardIDs)
	if err != nil {
		return nil, err
	}
	pointRows, err := env.Q.CardPoints(ctx, cardIDs)
	if err != nil {
		return nil, err
	}
	countsByCard := map[uuid.UUID][]CustomerContextCardCount{}
	for _, cr := range countRows {
		if cr.PaidAfter == 0 && cr.GiftAfter == 0 {
			continue
		}
		countsByCard[cr.CardItem.CardID] = append(countsByCard[cr.CardItem.CardID], CustomerContextCardCount{
			ItemID:   cr.CardItem.ItemID,
			ItemName: cr.ItemName,
			Paid:     cr.PaidAfter,
			Gift:     cr.GiftAfter,
		})
	}
	pointsByCard := map[uuid.UUID]int64{}
	for _, pr := range pointRows {
		pointsByCard[pr.CardID] = int64(pr.After)
	}
	out := make([]CustomerContextCard, 0, len(active))
	for _, r := range active {
		bal := money.Total{}.AddProduct(r.PrincipalAfter, 1).AddProduct(r.BonusAfter, 1)
		var expires *string
		if r.Card.ExpiresOn.Valid {
			s := r.Card.ExpiresOn.Time.Format(time.DateOnly)
			expires = &s
		}
		counts := countsByCard[r.Card.ID]
		if counts == nil {
			counts = []CustomerContextCardCount{}
		}
		out = append(out, CustomerContextCard{
			ID:           r.Card.ID,
			CardTypeID:   r.Card.CardTypeID,
			CardTypeName: r.CardTypeName,
			Kind:         r.Kind,
			Principal:    r.PrincipalAfter,
			Bonus:        r.BonusAfter,
			Balance:      bal.Format(),
			Points:       pointsByCard[r.Card.ID],
			ExpiresOn:    expires,
			Counts:       counts,
		})
	}
	return out, nil
}

func buildContextOrdersAndAppts(ctx context.Context, env ops.Env, openRows, paidRows []dbgen.Order, apptRows []dbgen.Appointment) ([]CustomerContextOrder, []CustomerContextOrder, []CustomerContextAppointment, error) {
	store := env.Caller.StoreID
	orderIDs := make([]uuid.UUID, 0, len(openRows)+len(paidRows))
	for _, o := range openRows {
		orderIDs = append(orderIDs, o.ID)
	}
	for _, o := range paidRows {
		orderIDs = append(orderIDs, o.ID)
	}

	var items []dbgen.OrderItem
	var positions []dbgen.OrderItemPosition
	var payments []dbgen.ListOrderPaymentsRow
	if len(orderIDs) > 0 {
		var err error
		items, err = env.Q.ListOrderItems(ctx, dbgen.ListOrderItemsParams{StoreID: store, OrderIds: orderIDs})
		if err != nil {
			return nil, nil, nil, err
		}
		itemIDs := make([]uuid.UUID, 0, len(items))
		for _, it := range items {
			if !it.RemovedAt.Valid {
				itemIDs = append(itemIDs, it.ID)
			}
		}
		if len(itemIDs) > 0 {
			positions, err = env.Q.ListOrderItemPositions(ctx, dbgen.ListOrderItemPositionsParams{StoreID: store, ItemIds: itemIDs})
			if err != nil {
				return nil, nil, nil, err
			}
		}
		payments, err = env.Q.ListOrderPayments(ctx, dbgen.ListOrderPaymentsParams{StoreID: store, OrderIds: orderIDs})
		if err != nil {
			return nil, nil, nil, err
		}
	}

	var apptItems []dbgen.ListAppointmentItemsRow
	if len(apptRows) > 0 {
		apptIDs := make([]uuid.UUID, len(apptRows))
		for i, a := range apptRows {
			apptIDs[i] = a.ID
		}
		var err error
		apptItems, err = env.Q.ListAppointmentItems(ctx, dbgen.ListAppointmentItemsParams{StoreID: store, AppointmentIds: apptIDs})
		if err != nil {
			return nil, nil, nil, err
		}
	}

	staffSet := map[uuid.UUID]bool{}
	staffIDs := make([]uuid.UUID, 0)
	addStaff := func(id uuid.UUID) {
		if !staffSet[id] {
			staffSet[id] = true
			staffIDs = append(staffIDs, id)
		}
	}
	for _, p := range positions {
		if p.StaffID != nil {
			addStaff(*p.StaffID)
		}
	}
	for _, a := range apptRows {
		addStaff(a.StaffID)
	}
	staffNames := map[uuid.UUID]string{}
	if len(staffIDs) > 0 {
		rows, err := env.Q.StaffNames(ctx, dbgen.StaffNamesParams{StoreID: store, Ids: staffIDs})
		if err != nil {
			return nil, nil, nil, err
		}
		for _, s := range rows {
			staffNames[s.ID] = s.Name
		}
	}

	posByItem := map[uuid.UUID][]string{}
	for _, p := range positions {
		if p.StaffID == nil {
			continue
		}
		if name := staffNames[*p.StaffID]; name != "" && !slices.Contains(posByItem[p.OrderItemID], name) {
			posByItem[p.OrderItemID] = append(posByItem[p.OrderItemID], name)
		}
	}
	itemsByOrder := map[uuid.UUID][]CustomerContextOrderItem{}
	receivables := map[uuid.UUID]money.Total{}
	discounts := map[uuid.UUID]money.Total{}
	nets := map[uuid.UUID]money.Total{}
	for _, it := range items {
		if it.RemovedAt.Valid {
			continue
		}
		names := posByItem[it.ID]
		if names == nil {
			names = []string{}
		}
		itemsByOrder[it.OrderID] = append(itemsByOrder[it.OrderID], CustomerContextOrderItem{
			ID:          it.ID,
			ItemID:      it.ItemID,
			ItemName:    it.ItemName,
			Price:       it.Price,
			Discount:    it.Discount,
			PriceSource: it.PriceSource,
			StaffNames:  names,
		})
		receivables[it.OrderID] = receivables[it.OrderID].AddProduct(it.Price, 1)
		discounts[it.OrderID] = discounts[it.OrderID].AddProduct(it.Discount, 1)
		net, err := it.Price.Apply(money.Amount{}.Sub(it.Discount))
		if err != nil {
			return nil, nil, nil, err
		}
		nets[it.OrderID] = nets[it.OrderID].AddProduct(net, 1)
	}
	methodsByOrder := map[uuid.UUID][]string{}
	for _, p := range payments {
		if !slices.Contains(methodsByOrder[p.OrderID], p.Method) {
			methodsByOrder[p.OrderID] = append(methodsByOrder[p.OrderID], p.Method)
		}
	}
	toOrders := func(rows []dbgen.Order) []CustomerContextOrder {
		out := make([]CustomerContextOrder, 0, len(rows))
		for _, o := range rows {
			oi := itemsByOrder[o.ID]
			if oi == nil {
				oi = []CustomerContextOrderItem{}
			}
			pm := methodsByOrder[o.ID]
			if pm == nil {
				pm = []string{}
			}
			out = append(out, CustomerContextOrder{
				ID:           o.ID,
				Status:       o.Status,
				BusinessDate: o.BusinessDate.Time.Format(time.DateOnly),
				OpenedAt:     o.OpenedAt.Time,
				Designated:   o.Designated,
				Receivable:   receivables[o.ID].Format(),
				Discount:     discounts[o.ID].Format(),
				Net:          nets[o.ID].Format(),
				Items:        oi,
				PayMethods:   pm,
			})
		}
		return out
	}

	apptItemNames := map[uuid.UUID][]string{}
	for _, ai := range apptItems {
		apptItemNames[ai.AppointmentID] = append(apptItemNames[ai.AppointmentID], ai.Name)
	}
	appts := make([]CustomerContextAppointment, 0, len(apptRows))
	for _, a := range apptRows {
		names := apptItemNames[a.ID]
		if names == nil {
			names = []string{}
		}
		appts = append(appts, CustomerContextAppointment{
			ID:        a.ID,
			Status:    a.Status,
			StartsAt:  a.StartsAt.Time,
			EndsAt:    a.EndsAt.Time,
			StaffID:   a.StaffID,
			StaffName: staffNames[a.StaffID],
			ItemNames: names,
			Note:      a.Note,
		})
	}
	return toOrders(openRows), toOrders(paidRows), appts, nil
}
