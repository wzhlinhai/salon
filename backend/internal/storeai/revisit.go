package storeai

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 回访清单的周期定时器 key、原因和话术里的称呼占位。
const (
	RevisitList = "revisit_list"

	// RevisitReasonCardExpiring 是 14 天内到期且有余量的卡；RevisitReasonCardBalance 是卡里还有余量；RevisitReasonLapsed 是好久没来。
	RevisitReasonCardExpiring = "card_expiring"
	RevisitReasonCardBalance  = "card_balance"
	RevisitReasonLapsed       = "lapsed"

	// revisitNoAnswerRetryDays 是上次标「没接」后的重试间隔天数（7 天而非默认冷却期）。
	revisitNoAnswerRetryDays = 7

	// RevisitNamePlaceholder 是话术里代表顾客称呼的占位，员工看到时才换成称呼。
	RevisitNamePlaceholder = "{称呼}"
	revisitScriptMaxRunes  = 120
	unnamedCustomer        = "未留姓名的顾客"

	// maxRevisitCandidates 是一次候选最多返回的行数：每行约 200 字，60 行约 12000 字，留在工具结果上限（ai.MaxToolResultRunes）之内。
	maxRevisitCandidates = 60
)

var elevenDigits = regexp.MustCompile(`[0-9]{11}`)

// revisitPeriodicEvent 报告这是不是回访清单的周期事件。
func revisitPeriodicEvent(event dbgen.AiInboxEvent) bool {
	if event.Kind != EventPeriodicDue {
		return false
	}
	var payload struct {
		PeriodicKey string `json:"periodic_key"`
	}
	return json.Unmarshal(event.Payload, &payload) == nil && payload.PeriodicKey == RevisitList
}

// onlyRevisitEvents 报告这批事件非空且全是回访清单的周期事件。
func onlyRevisitEvents(events []dbgen.AiInboxEvent) bool {
	if len(events) == 0 {
		return false
	}
	for _, event := range events {
		if !revisitPeriodicEvent(event) {
			return false
		}
	}
	return true
}

func registerRevisitOps(r *ops.Registry) {
	ops.Register(r, ops.Operation[struct{}, RevisitCandidateList]{
		Name: "list_revisit_candidates", Summary: "按门店设置算出今天可以回访的顾客候选，按负责员工分组；不含姓名和手机号",
		Kind: ops.Read, Permission: perm.CustomerAssign, AlsoRequires: []ops.Permission{perm.CustomerView}, ScopedBy: perm.CustomerView,
		AI: ops.AIDirect, Handle: listRevisitCandidates,
	})
	ops.Register(r, ops.Operation[struct{}, MyRevisitList]{
		Name: "list_my_revisits", Summary: "查看本人今天营业日的回访清单", Kind: ops.Read, Self: true,
		Permission: perm.CustomerView, AI: ops.AINone, Handle: listMyRevisits,
	})
	ops.Register(r, ops.Operation[MarkRevisitInput, MarkRevisitResult]{
		Name: "mark_revisit", Summary: "把本人今天的一条回访标为已回访或跳过", Kind: ops.Write,
		Permission: perm.CustomerView, AI: ops.AINone, Handle: markRevisit,
	})
}

// RevisitCandidate 是一位可以回访的顾客：只有编号和事实，没有姓名、手机号和备注。
type RevisitCandidate struct {
	CustomerID         uuid.UUID  `json:"customer_id"`
	StaffID            uuid.UUID  `json:"staff_id" doc:"负责员工：这位顾客最近一次已结账单里第一位在职的服务员工"`
	Reason             string     `json:"reason" enum:"card_expiring,card_balance,lapsed" doc:"card_expiring 是 14 天内到期且有余量的卡，card_balance 是卡里还有余量，lapsed 是好久没来"`
	DaysSinceLastVisit int        `json:"days_since_last_visit"`
	RemainingCount     *int64     `json:"remaining_count" nullable:"true" doc:"有效次卡或套餐剩余的次数，没有为空"`
	RemainingAmount    *string    `json:"remaining_amount" nullable:"true" doc:"有效储值卡剩余的金额，没有为空"`
	LastServiceItem    *string    `json:"last_service_item,omitempty" nullable:"true" doc:"最近一次已结账服务的项目名称，没有为空"`
	PreferredStaffID   *uuid.UUID `json:"preferred_staff_id,omitempty" nullable:"true" doc:"常服务发型师编号，没有为空"`
	CardExpiresOn      *string    `json:"card_expires_on,omitempty" nullable:"true" doc:"14 天内到期卡的到期日（YYYY-MM-DD），仅 card_expiring 有值"`
}

// RevisitCandidateList 是今天的回访候选，按员工分组，每人最多 per_staff 的两倍条，有余量的在前，其次没来天数长的在前。
type RevisitCandidateList struct {
	PerStaff int                `json:"per_staff" doc:"门店设置每员工每日回访人数；0 表示今天不出回访清单"`
	Items    []RevisitCandidate `json:"items"`
	More     bool               `json:"more" doc:"还有没列出来的候选；写完这一批再调一次，直到为 false"`
}

// listRevisitCandidates 只列调用者看得到的顾客：查看顾客的范围是"本人"时只含本人负责的顾客。
// 门店 AI 运行用 storeCaller，查看顾客是全店范围，清单不收窄。
func listRevisitCandidates(ctx context.Context, env ops.Env, _ *struct{}) (*RevisitCandidateList, error) {
	// 操作已用 AlsoRequires 要求 customer.view，这里只取范围。
	_, self := env.Caller.ScopeFilter(perm.CustomerView)
	storeID := env.Caller.StoreID
	day, rules, err := settings.CurrentRules(ctx, env.Q, storeID, env.Now)
	if err != nil {
		return nil, err
	}
	out := &RevisitCandidateList{PerStaff: rules.AIRevisitPerStaff(), Items: []RevisitCandidate{}}
	if out.PerStaff == 0 {
		return out, nil
	}
	cooldown := rules.AIRevisitCooldownDays()
	dayStart := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, settings.Location)
	todayDate := pgtype.Date{Time: day, Valid: true}
	rows, err := env.Q.ListRevisitCandidates(ctx, dbgen.ListRevisitCandidatesParams{
		PerStaff: int32(out.PerStaff), CardIdleDays: int32(rules.AIRevisitCardIdleDays()), MaxRows: maxRevisitCandidates + 1, StoreID: storeID, Today: todayDate,
		LapsedDays: int32(rules.AIRevisitLapsedDays()), CooldownDays: int32(cooldown),
		TodayStart: timestamp(dayStart), TodayEnd: timestamp(dayStart.AddDate(0, 0, 1)), SelfID: self,
	})
	if err != nil {
		return nil, err
	}
	if len(rows) > maxRevisitCandidates {
		rows = rows[:maxRevisitCandidates]
		out.More = true
	}

	// 过滤掉上次反馈 not_needed 且仍在 2 倍冷却期内的顾客。
	notNeeded, err := recentNotNeededCustomers(ctx, env.Q, storeID, day, cooldown)
	if err != nil {
		return nil, err
	}

	// 1) 高优先级：14 天内到期且有余量、无未来预约的会员卡候选（card_expiring）。
	seenCustomer := map[uuid.UUID]bool{}
	expiring, err := listExpiringCardCandidates(ctx, env.Q, storeID, day, env.Now, self)
	if err != nil {
		return nil, err
	}
	if len(expiring) > 0 {
		expIDs := make([]uuid.UUID, len(expiring))
		for i, c := range expiring {
			expIDs[i] = c.CustomerID
		}
		facts, err := env.Q.ListRevisitFacts(ctx, dbgen.ListRevisitFactsParams{StoreID: storeID, Today: todayDate, CustomerIds: expIDs})
		if err != nil {
			return nil, err
		}
		factByCustomer := make(map[uuid.UUID]dbgen.ListRevisitFactsRow, len(facts))
		for _, f := range facts {
			factByCustomer[f.CustomerID] = f
		}
		customers, err := env.Q.GetCustomers(ctx, dbgen.GetCustomersParams{StoreID: storeID, Ids: expIDs})
		if err != nil {
			return nil, err
		}
		respStaff := make(map[uuid.UUID]uuid.UUID, len(customers))
		for _, cu := range customers {
			if cu.ResponsibleStaffID != nil {
				respStaff[cu.ID] = *cu.ResponsibleStaffID
			}
		}
		for _, exp := range expiring {
			if notNeeded[exp.CustomerID] {
				continue
			}
			inCooldown, err := env.Q.HasRevisitInCooldown(ctx, dbgen.HasRevisitInCooldownParams{
				StoreID: storeID, CustomerID: exp.CustomerID, Today: todayDate, CooldownDays: int32(cooldown),
			})
			if err != nil {
				return nil, err
			}
			if inCooldown {
				continue
			}
			staffID, lastItem, err := preferredStaffAndLastItem(ctx, env.Q, storeID, exp.CustomerID, respStaff[exp.CustomerID])
			if err != nil {
				return nil, err
			}
			if staffID == uuid.Nil {
				continue
			}
			expDate := exp.ExpiresOn
			pref := staffID
			item := RevisitCandidate{
				CustomerID:         exp.CustomerID,
				StaffID:            staffID,
				Reason:             RevisitReasonCardExpiring,
				DaysSinceLastVisit: int(factByCustomer[exp.CustomerID].DaysSinceLastVisit),
				RemainingCount:     exp.RemainingCount,
				RemainingAmount:    exp.RemainingAmount,
				LastServiceItem:    lastItem,
				PreferredStaffID:   &pref,
				CardExpiresOn:      &expDate,
			}
			out.Items = append(out.Items, item)
			seenCustomer[exp.CustomerID] = true
		}
	}

	// 2) 常规候选（card_balance / lapsed），补充脱敏的最近服务项目和常服务发型师。
	for _, row := range rows {
		if row.StaffID == nil || seenCustomer[row.CustomerID] || notNeeded[row.CustomerID] {
			continue
		}
		pref := *row.StaffID
		_, lastItem, err := preferredStaffAndLastItem(ctx, env.Q, storeID, row.CustomerID, pref)
		if err != nil {
			return nil, err
		}
		item := RevisitCandidate{
			CustomerID: row.CustomerID, StaffID: pref, Reason: row.Reason,
			DaysSinceLastVisit: int(row.DaysSinceLastVisit),
			LastServiceItem:    lastItem,
			PreferredStaffID:   &pref,
		}
		item.RemainingCount, item.RemainingAmount = remainingFacts(row.RemainingCount, row.RemainingAmount)
		out.Items = append(out.Items, item)
		seenCustomer[row.CustomerID] = true
	}

	// 3) 上次标「没接（no_answer）」满 7 天的重试候选。
	retries, err := noAnswerRetryCandidates(ctx, env.Q, storeID, day, self, seenCustomer, notNeeded)
	if err != nil {
		return nil, err
	}
	out.Items = append(out.Items, retries...)
	if len(out.Items) > maxRevisitCandidates {
		out.Items = out.Items[:maxRevisitCandidates]
		out.More = true
	}
	return out, nil
}

// preferredStaffAndLastItem 返回顾客最近一次已结账服务项目的名称与优先服务发型师编号（不含姓名和手机号）。
func preferredStaffAndLastItem(ctx context.Context, q *dbgen.Queries, storeID, customerID, fallbackStaff uuid.UUID) (uuid.UUID, *string, error) {
	history, err := q.ListServiceHistory(ctx, dbgen.ListServiceHistoryParams{
		StoreID: storeID, CustomerID: customerID, RowLimit: 1, RowOffset: 0,
	})
	if err != nil {
		return uuid.Nil, nil, err
	}
	var lastItem *string
	staffID := fallbackStaff
	if len(history) > 0 {
		if name := strings.TrimSpace(history[0].ItemName); name != "" {
			lastItem = &name
		}
		if staffID == uuid.Nil {
			staffRows, err := q.ListServiceHistoryStaff(ctx, dbgen.ListServiceHistoryStaffParams{
				StoreID: storeID, ItemIds: []uuid.UUID{history[0].OrderItemID},
			})
			if err != nil {
				return uuid.Nil, nil, err
			}
			for _, sr := range staffRows {
				if sr.StaffID != uuid.Nil {
					staffID = sr.StaffID
					break
				}
			}
		}
	}
	return staffID, lastItem, nil
}

// revisitCooldownForReaction 按上次顾客反馈计算有效冷却天数：
// not_needed 延长至 2 倍冷却期；no_answer 缩短至 7 天重试；其余沿用门店基础冷却天数。
func revisitCooldownForReaction(baseCooldown int, reaction string) int {
	if baseCooldown < 1 {
		baseCooldown = 1
	}
	switch reaction {
	case "not_needed":
		return baseCooldown * 2
	case "no_answer":
		return min(baseCooldown, revisitNoAnswerRetryDays)
	default:
		return baseCooldown
	}
}

// recentNotNeededCustomers 找出处于 [cooldown, 2*cooldown) 天前且反馈为 not_needed 的顾客。
// 先用 HasRevisitsBetween 做单次索引存在性探测，区间内无回访记录时直接返回。
func recentNotNeededCustomers(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, today time.Time, cooldown int) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	if cooldown < 1 {
		return out, nil
	}
	extended := revisitCooldownForReaction(cooldown, "not_needed")
	fromDay := today.AddDate(0, 0, -(extended - 1))
	toDay := today.AddDate(0, 0, -cooldown)
	fromAt := time.Date(fromDay.Year(), fromDay.Month(), fromDay.Day(), 0, 0, 0, 0, settings.Location)
	toAt := time.Date(toDay.Year(), toDay.Month(), toDay.Day(), 0, 0, 0, 0, settings.Location).AddDate(0, 0, 1)
	hasAny, err := q.HasRevisitsBetween(ctx, dbgen.HasRevisitsBetweenParams{
		StoreID: storeID, FromAt: timestamp(fromAt), ToAt: timestamp(toAt),
	})
	if err != nil || !hasAny {
		return out, err
	}
	staffRows, err := q.ListStaff(ctx, storeID)
	if err != nil {
		return out, err
	}
	for d := fromDay; !d.After(toDay); d = d.AddDate(0, 0, 1) {
		dateParam := pgtype.Date{Time: d, Valid: true}
		for _, member := range staffRows {
			if member.StoreID != storeID {
				continue
			}
			rows, err := q.ListMyRevisits(ctx, dbgen.ListMyRevisitsParams{
				StoreID: storeID, StaffID: member.ID, BusinessDate: dateParam,
			})
			if err != nil {
				return out, err
			}
			for _, r := range rows {
				if r.Reaction != nil && *r.Reaction == "not_needed" {
					out[r.CustomerID] = true
				}
			}
		}
	}
	return out, nil
}

// noAnswerRetryCandidates 找出 7 天前反馈为 no_answer、今天可重试回访的顾客。
func noAnswerRetryCandidates(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, today time.Time, selfID *uuid.UUID, seen, excluded map[uuid.UUID]bool) ([]RevisitCandidate, error) {
	retryDay := today.AddDate(0, 0, -revisitNoAnswerRetryDays)
	retryStart := time.Date(retryDay.Year(), retryDay.Month(), retryDay.Day(), 0, 0, 0, 0, settings.Location)
	hasAny, err := q.HasRevisitsBetween(ctx, dbgen.HasRevisitsBetweenParams{
		StoreID: storeID, FromAt: timestamp(retryStart), ToAt: timestamp(retryStart.AddDate(0, 0, 1)),
	})
	if err != nil || !hasAny {
		return nil, err
	}
	staffRows, err := q.ListStaff(ctx, storeID)
	if err != nil {
		return nil, err
	}
	todayDate := pgtype.Date{Time: today, Valid: true}
	retryDate := pgtype.Date{Time: retryDay, Valid: true}
	var out []RevisitCandidate
	for _, member := range staffRows {
		if member.StoreID != storeID || !member.Active {
			continue
		}
		if selfID != nil && member.ID != *selfID {
			continue
		}
		rows, err := q.ListMyRevisits(ctx, dbgen.ListMyRevisitsParams{
			StoreID: storeID, StaffID: member.ID, BusinessDate: retryDate,
		})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if r.Reaction == nil || *r.Reaction != "no_answer" {
				continue
			}
			if seen[r.CustomerID] || excluded[r.CustomerID] {
				continue
			}
			// 若 7 天内已经重新回访过则不再重试。
			recent, err := q.HasRevisitInCooldown(ctx, dbgen.HasRevisitInCooldownParams{
				StoreID: storeID, CustomerID: r.CustomerID, Today: todayDate, CooldownDays: revisitNoAnswerRetryDays,
			})
			if err != nil {
				return nil, err
			}
			if recent {
				continue
			}
			facts, err := q.ListRevisitFacts(ctx, dbgen.ListRevisitFactsParams{
				StoreID: storeID, Today: todayDate, CustomerIds: []uuid.UUID{r.CustomerID},
			})
			if err != nil {
				return nil, err
			}
			var fact dbgen.ListRevisitFactsRow
			if len(facts) > 0 {
				fact = facts[0]
			}
			_, lastItem, err := preferredStaffAndLastItem(ctx, q, storeID, r.CustomerID, member.ID)
			if err != nil {
				return nil, err
			}
			pref := member.ID
			cand := RevisitCandidate{
				CustomerID:         r.CustomerID,
				StaffID:            member.ID,
				Reason:             r.Reason,
				DaysSinceLastVisit: int(fact.DaysSinceLastVisit),
				LastServiceItem:    lastItem,
				PreferredStaffID:   &pref,
			}
			cand.RemainingCount, cand.RemainingAmount = remainingFacts(fact.RemainingCount, fact.RemainingAmount)
			out = append(out, cand)
			seen[r.CustomerID] = true
		}
	}
	return out, nil
}

func isNoAnswerRetryEligible(ctx context.Context, q *dbgen.Queries, storeID, customerID uuid.UUID, today time.Time) (bool, error) {
	recent, err := q.HasRevisitInCooldown(ctx, dbgen.HasRevisitInCooldownParams{
		StoreID: storeID, CustomerID: customerID, Today: pgtype.Date{Time: today, Valid: true}, CooldownDays: revisitNoAnswerRetryDays,
	})
	if err != nil || recent {
		return false, err
	}
	retryDay := today.AddDate(0, 0, -revisitNoAnswerRetryDays)
	retryDate := pgtype.Date{Time: retryDay, Valid: true}
	staffRows, err := q.ListStaff(ctx, storeID)
	if err != nil {
		return false, err
	}
	for _, member := range staffRows {
		if member.StoreID != storeID {
			continue
		}
		rows, err := q.ListMyRevisits(ctx, dbgen.ListMyRevisitsParams{
			StoreID: storeID, StaffID: member.ID, BusinessDate: retryDate,
		})
		if err != nil {
			return false, err
		}
		for _, r := range rows {
			if r.CustomerID == customerID && r.Reaction != nil && *r.Reaction == "no_answer" {
				return true, nil
			}
		}
	}
	return false, nil
}

// remainingFacts 把余量事实换成可空字段：次数 0、金额 0 都算没有。
func remainingFacts(count int64, amount string) (*int64, *string) {
	var c *int64
	var a *string
	if count > 0 {
		c = &count
	}
	if strings.Trim(amount, "0.") != "" && !strings.HasPrefix(amount, "-") {
		a = &amount
	}
	return c, a
}

// assignRevisit 是门店运行的 assign_revisit 工具：把一位顾客的回访交给负责员工，附一句话术。
// 同一营业日的写入用咨询锁排队，上限、冷却期和每顾客一条的检查都在锁内做。
func (rc *runContext) assignRevisit(ctx context.Context, args string) (json.RawMessage, error) {
	var in struct {
		StaffID    uuid.UUID `json:"staff_id"`
		CustomerID uuid.UUID `json:"customer_id"`
		Reason     string    `json:"reason"`
		Script     string    `json:"script"`
	}
	if err := decodeArgs(args, &in); err != nil {
		return nil, err
	}
	if in.StaffID == uuid.Nil || in.CustomerID == uuid.Nil {
		return nil, ops.Rule("要指定员工和顾客")
	}
	if in.Reason != RevisitReasonCardBalance && in.Reason != RevisitReasonLapsed && in.Reason != RevisitReasonCardExpiring {
		return nil, ops.Rule("回访原因只能是 card_expiring、card_balance 或 lapsed")
	}
	dbReason := in.Reason
	if dbReason == RevisitReasonCardExpiring {
		// ai_revisits.reason 表约束仅允许 card_balance / lapsed；到期卡在库里归为 card_balance。
		dbReason = RevisitReasonCardBalance
	}
	script := strings.TrimSpace(in.Script)
	if n := utf8.RuneCountInString(script); n < 1 || n > revisitScriptMaxRunes {
		return nil, ops.Rule("话术须在 1 到 120 字之间")
	}
	if elevenDigits.MatchString(script) || containsMobilePhone(script) {
		return nil, ops.Rule("话术里不能写手机号")
	}
	if !strings.Contains(script, RevisitNamePlaceholder) {
		return nil, ops.Rule("话术里要用「{称呼}」代替顾客称呼")
	}
	perStaff := rc.rules.AIRevisitPerStaff()
	cooldown := rc.rules.AIRevisitCooldownDays()
	day := pgtype.Date{Time: rc.businessDay, Valid: true}
	var id uuid.UUID
	if err := rc.in.Tx(ctx, func(q *dbgen.Queries) error {
		if err := q.LockRevisitDay(ctx, dbgen.LockRevisitDayParams{StoreID: rc.in.StoreID, BusinessDate: day}); err != nil {
			return err
		}
		if _, err := q.GetActiveStaffForShare(ctx, dbgen.GetActiveStaffForShareParams{
			TenantID: rc.in.TenantID, StoreID: rc.in.StoreID, StaffID: in.StaffID,
		}); errors.Is(err, pgx.ErrNoRows) {
			return ops.Rule("员工不是本店在职员工")
		} else if err != nil {
			return err
		}
		if _, err := q.GetCustomerForRevisitShare(ctx, dbgen.GetCustomerForRevisitShareParams{
			TenantID: rc.in.TenantID, StoreID: rc.in.StoreID, CustomerID: in.CustomerID,
		}); errors.Is(err, pgx.ErrNoRows) {
			return ops.Rule("顾客不在本店")
		} else if err != nil {
			return err
		}
		inCooldown, err := q.HasRevisitInCooldown(ctx, dbgen.HasRevisitInCooldownParams{
			StoreID: rc.in.StoreID, CustomerID: in.CustomerID, Today: day, CooldownDays: int32(cooldown),
		})
		if err != nil {
			return err
		}
		if inCooldown {
			// 若 7 天前是 no_answer 且这 7 天内未重排，则允许按 7 天重试窗口再次列入。
			retryAllowed, err := isNoAnswerRetryEligible(ctx, q, rc.in.StoreID, in.CustomerID, rc.businessDay)
			if err != nil {
				return err
			}
			if !retryAllowed {
				return ops.Rule("这位顾客近期已列进回访清单，冷却期内不再列")
			}
		} else {
			notNeeded, err := recentNotNeededCustomers(ctx, q, rc.in.StoreID, rc.businessDay, cooldown)
			if err != nil {
				return err
			}
			if notNeeded[in.CustomerID] {
				return ops.Rule("这位顾客上次反馈不需要，延长冷却期内不再列")
			}
		}
		count, err := q.CountStaffRevisitsOnDay(ctx, dbgen.CountStaffRevisitsOnDayParams{
			StoreID: rc.in.StoreID, StaffID: in.StaffID, BusinessDate: day,
		})
		if err != nil {
			return err
		}
		if count >= int64(perStaff) {
			return ops.Rule("这位员工今天的回访清单已满")
		}
		id, err = q.InsertRevisit(ctx, dbgen.InsertRevisitParams{
			TenantID: rc.in.TenantID, StoreID: rc.in.StoreID, BusinessDate: day, StaffID: in.StaffID,
			CustomerID: in.CustomerID, Reason: dbReason, Script: script, CreatedAt: timestamp(rc.in.Now),
		})
		return err
	}); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"revisit_id": id, "staff_id": in.StaffID, "customer_id": in.CustomerID})
}

// MyRevisit 是本人今天的一条回访：话术里的「{称呼}」已换成顾客称呼。
type MyRevisit struct {
	ID                 uuid.UUID `json:"id"`
	CustomerID         uuid.UUID `json:"customer_id"`
	CustomerName       string    `json:"customer_name" doc:"顾客称呼；没留姓名时是「未留姓名的顾客」"`
	Reason             string    `json:"reason" enum:"card_balance,lapsed"`
	DaysSinceLastVisit int       `json:"days_since_last_visit" doc:"按今天营业日现算"`
	RemainingCount     *int64    `json:"remaining_count" nullable:"true" doc:"有效次卡或套餐剩余的次数，现算，没有为空"`
	RemainingAmount    *string   `json:"remaining_amount" nullable:"true" doc:"有效储值卡剩余的金额，现算，没有为空"`
	Script             string    `json:"script"`
	Status             string    `json:"status" enum:"open,done,skipped"`
	Reaction           *string   `json:"reaction" nullable:"true" enum:"booked,no_answer,not_needed,already_booked" doc:"已回访时顾客的反应：booked 约了、no_answer 没接、not_needed 不需要、already_booked 已经约过；没处理、跳过和早先标的已回访为空"`
}

// MyRevisitList 是本人今天营业日的回访清单。
type MyRevisitList struct {
	Items []MyRevisit `json:"items"`
}

func listMyRevisits(ctx context.Context, env ops.Env, _ *struct{}) (*MyRevisitList, error) {
	storeID := env.Caller.StoreID
	day, err := settings.BusinessDate(ctx, env.Q, storeID, env.Now)
	if err != nil {
		return nil, err
	}
	date := pgtype.Date{Time: day, Valid: true}
	rows, err := env.Q.ListMyRevisits(ctx, dbgen.ListMyRevisitsParams{StoreID: storeID, StaffID: env.Caller.StaffID, BusinessDate: date})
	if err != nil {
		return nil, err
	}
	out := &MyRevisitList{Items: make([]MyRevisit, 0, len(rows))}
	if len(rows) == 0 {
		return out, nil
	}
	customerIDs := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		customerIDs[i] = row.CustomerID
	}
	facts, err := env.Q.ListRevisitFacts(ctx, dbgen.ListRevisitFactsParams{StoreID: storeID, Today: date, CustomerIds: customerIDs})
	if err != nil {
		return nil, err
	}
	byCustomer := make(map[uuid.UUID]dbgen.ListRevisitFactsRow, len(facts))
	for _, fact := range facts {
		byCustomer[fact.CustomerID] = fact
	}
	for _, row := range rows {
		name := unnamedCustomer
		if row.CustomerName != nil && strings.TrimSpace(*row.CustomerName) != "" {
			name = strings.TrimSpace(*row.CustomerName)
		}
		fact := byCustomer[row.CustomerID]
		item := MyRevisit{
			ID: row.ID, CustomerID: row.CustomerID, CustomerName: name, Reason: row.Reason,
			DaysSinceLastVisit: int(fact.DaysSinceLastVisit),
			Script:             strings.ReplaceAll(row.Script, RevisitNamePlaceholder, name), Status: row.Status, Reaction: row.Reaction,
		}
		item.RemainingCount, item.RemainingAmount = remainingFacts(fact.RemainingCount, fact.RemainingAmount)
		out.Items = append(out.Items, item)
	}
	return out, nil
}

// MarkRevisitInput 是要处理的回访和结果。
type MarkRevisitInput struct {
	ID       uuid.UUID `json:"id" format:"uuid"`
	Status   string    `json:"status" enum:"done,skipped" doc:"done 已回访，skipped 跳过"`
	Reaction string    `json:"reaction,omitempty" enum:"booked,no_answer,not_needed,already_booked" doc:"顾客的反应：booked 约了、no_answer 没接、not_needed 不需要、already_booked 已经约过；标已回访时必填，跳过时不能带"`
}

// MarkRevisitResult 是处理后的回访。
type MarkRevisitResult struct {
	ID       uuid.UUID `json:"id"`
	Status   string    `json:"status" enum:"done,skipped"`
	Reaction *string   `json:"reaction" nullable:"true" enum:"booked,no_answer,not_needed,already_booked"`
}

func markRevisit(ctx context.Context, env ops.Env, in *MarkRevisitInput) (*MarkRevisitResult, error) {
	var reaction *string
	switch {
	case in.Status == "done" && in.Reaction == "":
		return nil, ops.Rule("标已回访要选顾客的反应")
	case in.Status == "skipped" && in.Reaction != "":
		return nil, ops.Rule("跳过不用选反应")
	case in.Reaction != "":
		reaction = &in.Reaction
	}
	storeID := env.Caller.StoreID
	row, err := env.Q.GetRevisitForUpdate(ctx, dbgen.GetRevisitForUpdateParams{StoreID: storeID, ID: in.ID, StaffID: env.Caller.StaffID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.Rule("没有这条回访")
	}
	if err != nil {
		return nil, err
	}
	day, err := settings.BusinessDate(ctx, env.Q, storeID, env.Now)
	if err != nil {
		return nil, err
	}
	if !row.BusinessDate.Time.Equal(day) {
		return nil, ops.Rule("只能处理今天的回访")
	}
	if row.Status != "open" {
		return nil, ops.Rule("这条回访已经处理过")
	}
	if err := env.Q.HandleRevisit(ctx, dbgen.HandleRevisitParams{
		Status: in.Status, HandledAt: timestamp(env.Now), Reaction: reaction, StoreID: storeID, ID: in.ID,
	}); err != nil {
		return nil, err
	}
	return &MarkRevisitResult{ID: in.ID, Status: in.Status, Reaction: reaction}, nil
}
