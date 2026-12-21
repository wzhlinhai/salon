package filler

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/booking"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/orders"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/slotfill"
	writeoutcome "github.com/wzhlinhai/salon/backend/internal/storeai/outcome"
)

// outcome 是开单、预约填槽位共用的进行中结果：要员工点选的槽位进 fields，缺的进 missing 和 asks。
type outcome struct {
	fields  []slotfill.FillField
	missing []string
	asks    []string
	active  []dbgen.ListSlotActiveStaffRow // 在职员工，卡片上补选员工时才查，一次填槽位只查一次
}

func (o *outcome) miss(path, ask string) {
	o.missing = append(o.missing, path)
	o.asks = append(o.asks, ask)
}

// unresolved 在有缺项或要点选时返回结果，都确定了返回 nil。缺项优先于点选：有缺的就只返回问话，点选等补齐后再出。
// 只有实际出卡时才序列化工具的槽位。
func (o *outcome) unresolved(op string, slots any) (*FillResult, error) {
	if len(o.missing) > 0 {
		return &FillResult{Status: StatusMissing, Fields: o.missing, Ask: strings.Join(o.asks, "")}, nil
	}
	if len(o.fields) == 0 {
		return nil, nil
	}
	paths := make([]string, len(o.fields))
	for i, field := range o.fields {
		paths[i] = field.Path
	}
	payload, err := json.Marshal(slots)
	if err != nil {
		return nil, err
	}
	card := slotfill.StoredFillCard{FillCard: slotfill.FillCard{Op: op, Fields: o.fields}, Payload: payload}
	return &FillResult{Status: StatusChoose, Fields: paths, Note: chooseNote, Choices: &card}, nil
}

// newCustomerHint 是开单、新建预约找不到顾客时问话的后半句；改约不能建新客，不提新客。
const newCustomerHint = "可以说手机号，或者说是新客。"

// customerSlot 解析一个顾客槽位：唯一就把编号写回 ref 并返回，没有记缺项（问话后接 hint），多个出卡片。
func (o *outcome) customerSlot(ctx context.Context, env ops.Env, ref *slotfill.FillRef, hint string) (*dbgen.Customer, error) {
	rows, hints, err := resolveCustomer(ctx, env, *ref)
	if err != nil {
		return nil, err
	}
	switch len(rows) {
	case 0:
		o.miss("customer", "没找到"+quote(ref.Text)+"这位顾客，是哪位？"+hint)
	case 1:
		ref.ID = idPtr(rows[0].ID)
		return &rows[0], nil
	default:
		cands := make([]candidate, len(rows))
		for i, row := range rows {
			cands[i] = candidate{id: row.ID, label: customerLabel(row)}
			if hints != nil {
				cands[i].hint = hints[i]
			}
		}
		o.fields = append(o.fields, cardField("customer", ref.Text, cands))
	}
	return nil, nil
}

// itemSlot 解析一个项目槽位，规则同 customerSlot；path 是它在卡片和结果里的路径。
func (o *outcome) itemSlot(ctx context.Context, env ops.Env, ref *slotfill.FillRef, path string) (*candidate, error) {
	cands, err := resolveItem(ctx, env, *ref)
	if err != nil {
		return nil, err
	}
	return o.pick(ref, path, cands, "没找到项目"+quote(ref.Text)+"，是哪个项目？"), nil
}

// staffSlot 解析一个员工槽位，规则同 customerSlot。
func (o *outcome) staffSlot(ctx context.Context, env ops.Env, ref *slotfill.FillRef, path string) (*candidate, error) {
	cands, err := resolveStaff(ctx, env, *ref)
	if err != nil {
		return nil, err
	}
	return o.pick(ref, path, cands, "没找到员工"+quote(ref.Text)+"，是哪位？"), nil
}

func (o *outcome) pick(ref *slotfill.FillRef, path string, cands []candidate, missAsk string) *candidate {
	switch len(cands) {
	case 0:
		o.miss(path, missAsk)
	case 1:
		ref.ID = idPtr(cands[0].id)
		return &cands[0]
	default:
		o.fields = append(o.fields, cardField(path, ref.Text, cands))
	}
	return nil
}

// activeStaff 是本店在职员工，第一次用时查。
func (o *outcome) activeStaff(ctx context.Context, env ops.Env) ([]dbgen.ListSlotActiveStaffRow, error) {
	if o.active == nil {
		rows, err := env.Q.ListSlotActiveStaff(ctx, env.Caller.StoreID)
		if err != nil {
			return nil, err
		}
		o.active = rows
	}
	return o.active, nil
}

func (o *outcome) addQuestionField(path, text, question string, cands []candidate) {
	field := cardField(path, text, cands)
	field.Question = question
	o.fields = append(o.fields, field)
}

func (o *outcome) addRefQuestion(ref **slotfill.FillRef, defaultText, path, question string, cands []candidate) {
	if *ref == nil {
		*ref = &slotfill.FillRef{Text: defaultText}
	}
	o.addQuestionField(path, (*ref).Text, question, cands)
}

// resolveGender 定男客女客：员工说了的为准，其次是顾客档案，再次是新客/未留性别顾客称呼里的明确中文敬称；顾客还没定（要点选）时先不问。
func (o *outcome) resolveGender(gender *string, customer *dbgen.Customer, customerRef *slotfill.FillRef, newCustomer *slotfill.FillNewCustomer, onCard bool) {
	if *gender == "" && customer != nil && customer.Gender != nil {
		*gender = *customer.Gender
	}
	if *gender != "" || (customerRef != nil && customer == nil) {
		return
	}
	switch {
	case newCustomer != nil:
		*gender = inferGenderFromName(newCustomer.Name)
	case customer != nil:
		if customer.Name != nil {
			*gender = inferGenderFromName(*customer.Name)
		}
		if *gender == "" && customerRef != nil {
			*gender = inferGenderFromName(customerRef.Text)
		}
	}
	if *gender != "" {
		return
	}
	if onCard {
		o.fields = append(o.fields, slotfill.FillField{Path: "gender", Text: "男客还是女客", Candidates: []slotfill.FillCandidate{{ID: "female", Label: "女客"}, {ID: "male", Label: "男客"}}})
		return
	}
	o.miss("gender", "是男客还是女客？")
}

func (o *outcome) resolveStaffSlots(ctx context.Context, env ops.Env, list []slotfill.FillStaff, pathFn func(int) string) ([]uuid.UUID, []string, error) {
	ids := make([]uuid.UUID, len(list))
	names := make([]string, len(list))
	for j := range list {
		got, err := o.staffSlot(ctx, env, &list[j].Who, pathFn(j))
		if err != nil {
			return nil, nil, err
		}
		if got != nil {
			ids[j], names[j] = got.id, got.label
		}
	}
	return ids, names, nil
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneFillItems(in []slotfill.FillItem) []slotfill.FillItem {
	if len(in) == 0 {
		return nil
	}
	out := make([]slotfill.FillItem, len(in))
	for i, it := range in {
		out[i] = slotfill.FillItem{Item: it.Item, Staff: slices.Clone(it.Staff)}
	}
	return out
}

func matchByName[T any](items []T, term string, name func(T) string) []T {
	term = strings.TrimSpace(term)
	lowerTerm := strings.ToLower(term)
	var exact, contains []T
	for _, item := range items {
		n := name(item)
		switch {
		case strings.EqualFold(n, term):
			exact = append(exact, item)
		case lowerTerm != "" && (strings.Contains(strings.ToLower(n), lowerTerm) || strings.Contains(lowerTerm, strings.ToLower(n))):
			contains = append(contains, item)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return contains
}

func loadItemPositions(ctx context.Context, env ops.Env, itemIDs []uuid.UUID) (map[uuid.UUID][]dbgen.ListSlotItemPositionsRow, error) {
	out := map[uuid.UUID][]dbgen.ListSlotItemPositionsRow{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	rows, err := env.Q.ListSlotItemPositions(ctx, dbgen.ListSlotItemPositionsParams{StoreID: env.Caller.StoreID, ItemIds: itemIDs})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ItemID] = append(out[row.ItemID], row)
	}
	return out, nil
}

func staffNameByID(ctx context.Context, env ops.Env, id uuid.UUID) (string, error) {
	rows, err := env.Q.ListSlotStaff(ctx, dbgen.ListSlotStaffParams{StoreID: env.Caller.StoreID, Ids: []uuid.UUID{id}})
	if err != nil || len(rows) == 0 {
		return "", err
	}
	return rows[0].Name, nil
}

func resolveDesignated(items []orders.OrderItemInput, explicit *bool) bool {
	if explicit != nil {
		return *explicit
	}
	for _, it := range items {
		if len(it.Staff) > 0 {
			return true
		}
	}
	return false
}

func conflictDetail(staffName string, c *booking.SlotConflict) string {
	switch c.Kind {
	case booking.ConflictWalkin:
		return staffName + "那时在服务到店顾客，预计 " + c.EndsAt.In(settings.Location).Format("15:04") + " 结束"
	case booking.KindBlock:
		return staffName + " " + span(c.StartsAt, c.EndsAt) + " 已有私约占位"
	default:
		return staffName + " " + span(c.StartsAt, c.EndsAt) + " 已有预约"
	}
}

func appointmentBusinessDays(ctx context.Context, env ops.Env, rows []dbgen.Appointment, on *string) ([]time.Time, error) {
	if on == nil || len(rows) == 0 {
		return nil, nil
	}
	starts := make([]time.Time, len(rows))
	for i, row := range rows {
		starts[i] = row.StartsAt.Time
	}
	return settings.BusinessDates(ctx, env.Q, env.Caller.StoreID, starts)
}

func cardBalanceCandidate(row dbgen.ListCustomerCardsRow) candidate {
	bal := money.Total{}.AddProduct(row.PrincipalAfter, 1).AddProduct(row.BonusAfter, 1)
	return candidate{id: row.Card.ID, label: row.CardTypeName, hint: "余额 " + bal.Format() + " 元"}
}

func toJSONMap(v any) (map[string]any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func subClampZero(a, b money.Amount) money.Amount {
	next, err := a.Apply(money.Amount{}.Sub(b))
	if err != nil {
		return money.Amount{}
	}
	return next
}

func truncateSummary(summary string) string {
	if utf8.RuneCountInString(summary) > 200 {
		return string([]rune(summary)[:199]) + "…"
	}
	return summary
}

func pickSummary(override, fallback string) string {
	if override != "" {
		return override
	}
	return fallback
}

// finishDraft 把解析好的目标操作创建成待确认草稿并返回 StatusDrafted。
func finishDraft(ctx context.Context, env ops.Env, registry *ops.Registry, operation string, params any, utterance, overrideSummary, fallbackSummary string) (*FillResult, error) {
	summary := truncateSummary(pickSummary(overrideSummary, fallbackSummary))
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	d, err := drafts.Create(ctx, registry, env, operation, raw, utterance, summary)
	if err != nil {
		return nil, err
	}
	return &FillResult{Status: StatusDrafted, Draft: d}, nil
}

// finishDraftOrDirect 把解析好的目标操作变成结果：
// 只有在员工对话（writeoutcome.IsChatDirect(ctx)）且目标操作在注册表里声明为低风险（IsLowRisk）时，
// 才返回 StatusDirect + DirectTarget 交由员工对话直接执行器核对授权并执行；
// 门店后台运行、卡片提交（submit_fill）或非低风险操作一律走 drafts.Create 创建待确认草稿。
func finishDraftOrDirect(ctx context.Context, env ops.Env, registry *ops.Registry, operation string, params any, utterance, summary string) (*FillResult, error) {
	summary = truncateSummary(summary)
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	if writeoutcome.IsChatDirect(ctx) && registry.IsLowRisk(operation) {
		return &FillResult{
			Status: StatusDirect,
			DirectTarget: &slotfill.DirectTarget{
				Operation: operation,
				Params:    raw,
				Summary:   summary,
				Utterance: utterance,
			},
		}, nil
	}
	d, err := drafts.Create(ctx, registry, env, operation, raw, utterance, summary)
	if err != nil {
		return nil, err
	}
	return &FillResult{Status: StatusDrafted, Draft: d}, nil
}
