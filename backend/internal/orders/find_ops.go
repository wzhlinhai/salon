package orders

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/alias"
	"github.com/wzhlinhai/salon/backend/internal/customers"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/privacy"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

const (
	maxFindOrderDays       = 92
	maxFindOrderScan       = 5000
	defaultFindOrderLimit  = 50
	maxFindOrderCandidates = 10
)

// FindOrdersInput 是按顾客叫法或 ID、营业日范围和状态查找单据的参数。
type FindOrdersInput struct {
	CustomerID    *uuid.UUID `json:"customer_id,omitempty" doc:"顾客 ID（可选）；填了则优先按它筛选"`
	CustomerQuery string     `json:"customer_query,omitempty" maxLength:"60" doc:"顾客姓名、别名、完整手机号或后四位（可选，需要 customer.view 权限）"`
	From          string     `json:"from,omitempty" format:"date" doc:"开始营业日 YYYY-MM-DD；不填默认今天营业日"`
	To            string     `json:"to,omitempty" format:"date" doc:"结束营业日 YYYY-MM-DD；不填默认与 from 相同（都不填默认今天营业日）"`
	Status        string     `json:"status,omitempty" enum:"all,open,paid,voided" doc:"单据状态：all（挂单+已结+已撤）、open、paid、voided；不填为 all"`
	Limit         int32      `json:"limit,omitempty" minimum:"0" maximum:"100" doc:"每页条数，不填默认 50"`
	Offset        int32      `json:"offset,omitempty" minimum:"0" doc:"分页偏移量"`
}

// FindOrderCustomerCandidate 是按顾客叫法命中多位顾客时的候选摘要，手机号按调用者权限打码。
type FindOrderCustomerCandidate struct {
	ID          uuid.UUID `json:"id"`
	Name        *string   `json:"name"`
	Phone       *string   `json:"phone"`
	PhoneMasked bool      `json:"phone_masked"`
	MatchAlias  string    `json:"match_alias,omitempty"`
}

// FindOrdersResult 是按条件查找单据的结果。
type FindOrdersResult struct {
	Status     string                       `json:"status" enum:"found,ambiguous,not_found"`
	From       string                       `json:"from" format:"date"`
	To         string                       `json:"to" format:"date"`
	CustomerID *uuid.UUID                   `json:"customer_id,omitempty"`
	Items      []Order                      `json:"items"`
	Total      int64                        `json:"total"`
	Candidates []FindOrderCustomerCandidate `json:"candidates"`
}

func registerFindOrders(r *ops.Registry) {
	ops.Register(r, ops.Operation[FindOrdersInput, FindOrdersResult]{
		Name:       "find_orders",
		Summary:    "查挂单、已结账单或撤单的首选工具：按顾客姓名/别名/手机号（或 ID）、营业日范围（默认今天，最多 92 天）和状态（open 挂单/paid 已结/voided 已撤/all 全部）一次查出本店单据及顾客与项目明细",
		Kind:       ops.Read,
		Permission: perm.OrderCreate,
		AI:         ops.AIDirect,
		Handle:     findOrders,
	})
}

func findOrders(ctx context.Context, env ops.Env, in *FindOrdersInput) (*FindOrdersResult, error) {
	fromDate, toDate, err := parseFindOrderRange(ctx, env, in.From, in.To)
	if err != nil {
		return nil, err
	}
	fromStr := fromDate.Format(settings.DateLayout)
	toStr := toDate.Format(settings.DateLayout)

	customerID := in.CustomerID
	query := strings.TrimSpace(in.CustomerQuery)
	if customerID == nil && query != "" {
		if !env.Caller.Has(perm.CustomerView) {
			return nil, ops.Rule("需要查看顾客档案权限才能按顾客姓名、别名或手机号筛选单据")
		}
		rows, matchAliases, err := resolveOrderCustomerQuery(ctx, env, query)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return &FindOrdersResult{
				Status:     "not_found",
				From:       fromStr,
				To:         toStr,
				Items:      []Order{},
				Candidates: []FindOrderCustomerCandidate{},
			}, nil
		}
		if len(rows) > 1 {
			if len(rows) > maxFindOrderCandidates {
				rows = rows[:maxFindOrderCandidates]
			}
			cands := make([]FindOrderCustomerCandidate, 0, len(rows))
			for _, r := range rows {
				phone := r.Phone
				masked := false
				if phone != nil && !env.Caller.Has(perm.CustomerFullPhone) {
					m := privacy.MaskPhone(*phone)
					phone = &m
					masked = true
				}
				cands = append(cands, FindOrderCustomerCandidate{
					ID:          r.ID,
					Name:        r.Name,
					Phone:       phone,
					PhoneMasked: masked,
					MatchAlias:  matchAliases[r.ID],
				})
			}
			return &FindOrdersResult{
				Status:     "ambiguous",
				From:       fromStr,
				To:         toStr,
				Items:      []Order{},
				Candidates: cands,
			}, nil
		}
		id := rows[0].ID
		customerID = &id
	}

	statusFilter := in.Status
	if statusFilter == "" {
		statusFilter = "all"
	}

	rawRows, err := env.Q.AnalysisOrders(ctx, dbgen.AnalysisOrdersParams{
		StoreID:  env.Caller.StoreID,
		DateFrom: pgtype.Date{Time: fromDate, Valid: true},
		DateTo:   pgtype.Date{Time: toDate, Valid: true},
		RowLimit: maxFindOrderScan,
	})
	if err != nil {
		return nil, err
	}

	matched := make([]dbgen.Order, 0, len(rawRows))
	for _, r := range rawRows {
		if r.Status == "merged" {
			continue
		}
		if statusFilter != "all" && r.Status != statusFilter {
			continue
		}
		cid, err := uuid.Parse(r.CustomerID)
		if err != nil {
			continue
		}
		if customerID != nil && cid != *customerID {
			continue
		}
		oid, err := uuid.Parse(r.OrderID)
		if err != nil {
			continue
		}
		openedBy, _ := uuid.Parse(r.OpenedBy)
		bdate, _ := time.Parse(settings.DateLayout, r.BusinessDate)
		openedAt, _ := time.ParseInLocation("2006-01-02 15:04", r.OpenedAt, settings.Location)
		var mergedInto *uuid.UUID
		if r.MergedInto != "" {
			if mid, err := uuid.Parse(r.MergedInto); err == nil {
				mergedInto = &mid
			}
		}
		matched = append(matched, dbgen.Order{
			ID:           oid,
			TenantID:     env.Caller.TenantID,
			StoreID:      env.Caller.StoreID,
			CustomerID:   cid,
			Gender:       r.Gender,
			Designated:   r.Designated == "true",
			Status:       r.Status,
			MergedInto:   mergedInto,
			BusinessDate: pgtype.Date{Time: bdate, Valid: true},
			OpenedBy:     openedBy,
			OpenedAt:     pgtype.Timestamptz{Time: openedAt, Valid: true},
			Backfill:     r.Backfill == "true",
		})
	}

	slices.SortFunc(matched, func(a, b dbgen.Order) int {
		if !a.BusinessDate.Time.Equal(b.BusinessDate.Time) {
			if a.BusinessDate.Time.After(b.BusinessDate.Time) {
				return -1
			}
			return 1
		}
		if !a.OpenedAt.Time.Equal(b.OpenedAt.Time) {
			if a.OpenedAt.Time.After(b.OpenedAt.Time) {
				return -1
			}
			return 1
		}
		return strings.Compare(b.ID.String(), a.ID.String())
	})

	total := int64(len(matched))
	limit := int(in.Limit)
	if limit == 0 {
		limit = defaultFindOrderLimit
	}
	offset := int(in.Offset)
	var page []dbgen.Order
	if offset < len(matched) {
		end := min(offset+limit, len(matched))
		page = matched[offset:end]
	}

	items := []Order{}
	if len(page) > 0 {
		items, err = views(ctx, env, page)
		if err != nil {
			return nil, err
		}
	}
	return &FindOrdersResult{
		Status:     "found",
		From:       fromStr,
		To:         toStr,
		CustomerID: customerID,
		Items:      items,
		Total:      total,
		Candidates: []FindOrderCustomerCandidate{},
	}, nil
}

func parseFindOrderRange(ctx context.Context, env ops.Env, fromStr, toStr string) (time.Time, time.Time, error) {
	today, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	fromDate, toDate := today, today
	if fromStr != "" {
		d, err := time.Parse(settings.DateLayout, fromStr)
		if err != nil {
			// rule-untested: from 的 schema format=date 在调用前校验
			return time.Time{}, time.Time{}, ops.Rule("开始日期的格式是 YYYY-MM-DD")
		}
		fromDate = d
		if toStr == "" {
			toDate = fromDate
		}
	}
	if toStr != "" {
		d, err := time.Parse(settings.DateLayout, toStr)
		if err != nil {
			// rule-untested: to 的 schema format=date 在调用前校验
			return time.Time{}, time.Time{}, ops.Rule("结束日期的格式是 YYYY-MM-DD")
		}
		toDate = d
		if fromStr == "" {
			fromDate = toDate
		}
	}
	if toDate.Before(fromDate) {
		return time.Time{}, time.Time{}, ops.Rule("结束日期不能早于开始日期")
	}
	days := int(toDate.Sub(fromDate).Hours()/24) + 1
	if days > maxFindOrderDays {
		return time.Time{}, time.Time{}, ops.Rule("查询范围不能超过 92 天")
	}
	return fromDate, toDate, nil
}

func orderDigitsOnly(text string) (string, bool) {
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

func resolveOrderCustomerQuery(ctx context.Context, env ops.Env, query string) ([]dbgen.Customer, map[uuid.UUID]string, error) {
	store := env.Caller.StoreID
	matchAliases := map[uuid.UUID]string{}
	if digits, ok := orderDigitsOnly(query); ok && (len(digits) == 11 || len(digits) == 4) {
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
			if r.MergedInto == nil && customers.CanView(env.Caller, r) {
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
		if r.MergedInto == nil && customers.CanView(env.Caller, r) {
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
	for _, cand := range [][]alias.Match{exactName, exactAlias, contains} {
		if len(cand) > 0 {
			layer = cand
			break
		}
	}
	out := make([]dbgen.Customer, 0, len(layer))
	for _, m := range layer {
		out = append(out, visible[m.ID])
	}
	return out, matchAliases, nil
}
