package filler

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/orders"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/slotfill"
)

// orderFill 是一次开单填槽位的进行中状态：解析好的编号写回 slots，要点选的和缺的记在 outcome。
type orderFill struct {
	outcome
	slots slotfill.OrderSlots

	customer   *dbgen.Customer
	itemIDs    []uuid.UUID
	itemLabels []string
	staffIDs   [][]uuid.UUID
	staffNames [][]string
}

// cloneSlots 深拷贝槽位：解析时把编号写进拷贝，不动调用方的输入。
func cloneSlots(in slotfill.OrderSlots) slotfill.OrderSlots {
	out := in
	out.Customer = clonePtr(in.Customer)
	out.NewCustomer = clonePtr(in.NewCustomer)
	out.Items = cloneFillItems(in.Items)
	out.Staff = slices.Clone(in.Staff)
	if in.Checkout != nil {
		out.Checkout = &slotfill.OrderCheckoutSlots{Payments: cloneFillPayments(in.Checkout.Payments)}
	}
	return out
}

// spreadStaff 把整单的 staff 归一化到各个项目，之后的解析、卡片和存下的槽位都只看项目里的。
// 项目全都没写时每个项目抄一份；有项目写了自己的，就要和整单的逐项相同，整单的丢掉。
// 还没有项目时整单的原样留着，等补齐项目。
func spreadStaff(s *slotfill.OrderSlots) error {
	if len(s.Staff) == 0 || len(s.Items) == 0 {
		return nil
	}
	own := false
	for _, it := range s.Items {
		if len(it.Staff) == 0 {
			continue
		}
		if !slices.EqualFunc(it.Staff, s.Staff, sameFillStaff) {
			return &ops.ToolError{Messages: []string{"整单的 staff 和项目里的 staff 不一样：把员工写到各自项目的 items[].staff 下，不要再填整单的 staff"}}
		}
		own = true
	}
	if !own {
		for i := range s.Items {
			s.Items[i].Staff = slices.Clone(s.Staff)
		}
	}
	s.Staff = nil
	return nil
}

func sameFillStaff(a, b slotfill.FillStaff) bool {
	sameID := a.Who.ID == b.Who.ID || (a.Who.ID != nil && b.Who.ID != nil && *a.Who.ID == *b.Who.ID)
	return sameID && a.Who.Text == b.Who.Text && a.Role == b.Role
}

// oneCustomer 处理 customer 和 new_customer 都填了的情况，返回应该保留的 customer。
// 建新客时（creating），没带编号、叫法就是新客姓名或手机号的 customer 说的是同一个人，丢掉；其余照旧拒绝。
func oneCustomer(customer *slotfill.FillRef, newCustomer *slotfill.FillNewCustomer, creating bool) (*slotfill.FillRef, error) {
	if customer == nil || newCustomer == nil {
		return customer, nil
	}
	text := strings.TrimSpace(customer.Text)
	if creating && customer.ID == nil && text != "" && (text == strings.TrimSpace(newCustomer.Name) || text == newCustomer.Phone) {
		return nil, nil
	}
	return nil, &ops.ToolError{Messages: []string{"customer 和 new_customer 只填一个：老顾客填 customer，员工说是新客才填 new_customer"}}
}

func idPtr(id uuid.UUID) *uuid.UUID { return &id }

// fillOrder 解析开单槽位，能确定就起草开单草稿（新顾客时连建档一起起一组）。
// onCard 为真时是员工在卡片上点选后提交：缺性别也做成卡片上的点选，不在对话里问。
// 缺项优先于点选：有缺的就只返回问话，点选等补齐后再出。
func fillOrder(ctx context.Context, env ops.Env, registry *ops.Registry, in slotfill.OrderSlots, state *fillRun[slotfill.OrderSlots]) (*FillResult, error) {
	customer, err := oneCustomer(in.Customer, in.NewCustomer, true)
	if err != nil {
		return nil, err
	}
	in.Customer = customer
	f := &orderFill{slots: cloneSlots(in)}
	state.final = &f.slots
	if err := spreadStaff(&f.slots); err != nil {
		return nil, err
	}
	onCard := state.card != nil
	if err := f.resolveCustomer(ctx, env); err != nil {
		return nil, err
	}
	f.resolveGender(&f.slots.Gender, f.customer, f.slots.Customer, f.slots.NewCustomer, onCard)
	positions, err := f.resolveItems(ctx, env)
	if err != nil {
		return nil, err
	}
	if err := f.resolveStaff(ctx, env, positions, onCard); err != nil {
		return nil, err
	}
	if f.slots.Checkout != nil {
		if err := registry.Authorize(env.Caller, "checkout_orders"); err != nil {
			return nil, err
		}
		if len(f.slots.Checkout.Payments) == 0 {
			f.miss("checkout.payments", "怎么结账（现金、微信、支付宝、银联、扣卡还是挂账）？")
		}
	}
	if out, err := f.unresolved(slotfill.OpFillOrder, f.slots); out != nil || err != nil {
		return out, err
	}
	items, err := f.assign(positions)
	if err != nil {
		return nil, err
	}
	if f.slots.Checkout != nil {
		return f.draftWithCheckout(ctx, env, registry, items, state.card)
	}
	return f.draft(ctx, env, registry, items)
}

func (f *orderFill) resolveCustomer(ctx context.Context, env ops.Env) error {
	if f.slots.Customer == nil {
		return nil
	}
	customer, err := f.customerSlot(ctx, env, f.slots.Customer, newCustomerHint)
	f.customer = customer
	return err
}

// inferGenderFromName 从顾客姓名/称呼末尾的明确中文敬称推断性别；不明确时返回空串。
func inferGenderFromName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	for _, suffix := range []string{"小姐", "女士", "阿姨", "太太", "奶奶", "姑娘", "姐"} {
		if strings.HasSuffix(name, suffix) {
			return "female"
		}
	}
	for _, suffix := range []string{"先生", "男士", "大爷", "哥", "叔"} {
		if strings.HasSuffix(name, suffix) {
			return "male"
		}
	}
	return ""
}

func (f *orderFill) resolveItems(ctx context.Context, env ops.Env) (map[uuid.UUID][]dbgen.ListSlotItemPositionsRow, error) {
	if len(f.slots.Items) == 0 {
		f.miss("items", "做什么项目？")
		return nil, nil
	}
	f.itemIDs = make([]uuid.UUID, len(f.slots.Items))
	f.itemLabels = make([]string, len(f.slots.Items))
	var resolved []uuid.UUID
	for i := range f.slots.Items {
		ref := &f.slots.Items[i].Item
		f.itemLabels[i] = ref.Text
		got, err := f.itemSlot(ctx, env, ref, itemPath(i))
		if err != nil {
			return nil, err
		}
		if got != nil {
			f.itemIDs[i] = got.id
			f.itemLabels[i] = got.label
			resolved = append(resolved, got.id)
		}
	}
	return loadItemPositions(ctx, env, resolved)
}

// onCard 为真时（员工在卡片上点过），有岗位的项目没说谁做，做成卡片上点选这个项目第一个岗位的人，不在对话里问：
// 对话里补的那句话模型会从员工原话重填槽位，卡片上点过的编号带不过去，又出同一张卡片。
func (f *orderFill) resolveStaff(ctx context.Context, env ops.Env, positions map[uuid.UUID][]dbgen.ListSlotItemPositionsRow, onCard bool) error {
	f.staffIDs = make([][]uuid.UUID, len(f.slots.Items))
	f.staffNames = make([][]string, len(f.slots.Items))
	for i := range f.slots.Items {
		it := &f.slots.Items[i]
		itemID := f.itemIDs[i]
		if len(it.Staff) == 0 {
			if itemID == uuid.Nil || len(positions[itemID]) == 0 {
				continue
			}
			if !onCard {
				f.miss(fmt.Sprintf("items[%d].staff", i), quote(f.itemLabels[i])+"谁做？")
				continue
			}
			if err := f.chooseWho(ctx, env, i, positions[itemID][0].PositionName); err != nil {
				return err
			}
			continue
		}
		if itemID != uuid.Nil && len(positions[itemID]) == 0 {
			return &ops.ToolError{Messages: []string{"项目" + quote(f.itemLabels[i]) + "没有岗位，不用填员工"}}
		}
		var err error
		f.staffIDs[i], f.staffNames[i], err = f.resolveStaffSlots(ctx, env, it.Staff, func(j int) string { return staffPath(i, j) })
		if err != nil {
			return err
		}
	}
	return nil
}

// chooseWho 给第 i 个项目添一位待点选的员工，岗位填 position，候选是在职的这个岗位的人；这个岗位没有人时列出全部在职员工。
// 员工点了之后按岗位名排进那个岗位（assign）。
func (f *orderFill) chooseWho(ctx context.Context, env ops.Env, i int, position string) error {
	active, err := f.activeStaff(ctx, env)
	if err != nil {
		return err
	}
	var same, all []candidate
	for _, row := range active {
		c := candidate{id: row.ID, label: row.Name, hint: row.PositionName}
		all = append(all, c)
		if row.PositionName == position {
			same = append(same, c)
		}
	}
	if len(same) > 0 {
		all = same
	}
	if len(all) == 0 {
		f.miss(fmt.Sprintf("items[%d].staff", i), "店里没有在职员工能做"+quote(f.itemLabels[i])+"。")
		return nil
	}
	it := &f.slots.Items[i]
	it.Staff = []slotfill.FillStaff{{Who: slotfill.FillRef{Text: position}, Role: position}}
	// 列的是查出来的在职员工，不是按叫法模糊找的，全给：截断后员工只能回对话里说，又会从原话重填。
	field := cardFieldUpTo(staffPath(i, 0), position, all, len(all))
	field.Question = quote(f.itemLabels[i]) + "谁做？"
	f.fields = append(f.fields, field)
	f.staffIDs[i] = make([]uuid.UUID, 1)
	f.staffNames[i] = make([]string, 1)
	return nil
}

// assign 把每个项目的员工排进岗位：说了岗位的按岗位名（先完全一样，再包含）对上，没说的按顺序填进还空着的岗位。
func (f *orderFill) assign(positions map[uuid.UUID][]dbgen.ListSlotItemPositionsRow) ([]orders.OrderItemInput, error) {
	out := make([]orders.OrderItemInput, len(f.slots.Items))
	for i, it := range f.slots.Items {
		staff, err := assignItemStaff(f.itemLabels[i], positions[f.itemIDs[i]], it.Staff, f.staffIDs[i])
		if err != nil {
			return nil, err
		}
		out[i] = orders.OrderItemInput{ItemID: f.itemIDs[i], Staff: staff}
	}
	return out, nil
}

// matchPosition 在还空着的岗位里找岗位名和 role 对上的：先完全一样（不分大小写），再互相包含。
func matchPosition(pos []dbgen.ListSlotItemPositionsRow, taken []bool, role string) int {
	for k, p := range pos {
		if !taken[k] && strings.EqualFold(p.PositionName, role) {
			return k
		}
	}
	for k, p := range pos {
		if !taken[k] && (strings.Contains(p.PositionName, role) || strings.Contains(role, p.PositionName)) {
			return k
		}
	}
	return -1
}

func positionNames(pos []dbgen.ListSlotItemPositionsRow) string {
	names := make([]string, len(pos))
	for k, p := range pos {
		names[k] = p.PositionName
	}
	return strings.Join(names, "、")
}

func (f *orderFill) openOrderInput(items []orders.OrderItemInput) orders.OpenOrderInput {
	open := orders.OpenOrderInput{
		PaperDate:  f.slots.PaperDate,
		Gender:     f.slots.Gender,
		Designated: resolveDesignated(items, f.slots.Designated),
		Items:      items,
	}
	if f.customer != nil {
		open.CustomerID = idPtr(f.customer.ID)
	}
	return open
}

func (f *orderFill) newCustomerParams() map[string]any {
	nc := f.slots.NewCustomer
	if nc == nil {
		return nil
	}
	create := map[string]any{"name": nc.Name, "gender": f.slots.Gender}
	if nc.Phone != "" {
		create["phone"] = nc.Phone
	}
	return create
}

func runTrialOp[Out any](ctx context.Context, env ops.Env, registry *ops.Registry, operation string, params any) (Out, error) {
	var zero Out
	raw, err := json.Marshal(params)
	if err != nil {
		return zero, err
	}
	run, err := registry.PrepareDraft(env.Caller, operation, raw)
	if err != nil {
		return zero, err
	}
	out, err := run(ctx, env)
	if err != nil {
		return zero, err
	}
	rawOut, err := json.Marshal(out)
	if err != nil {
		return zero, err
	}
	var decoded Out
	if err := json.Unmarshal(rawOut, &decoded); err != nil {
		return zero, err
	}
	return decoded, nil
}

// draft 用解析好的槽位起草：老顾客或散客起一张 open_order；新客先 create_customer 再开单，起一组。
func (f *orderFill) draft(ctx context.Context, env ops.Env, registry *ops.Registry, items []orders.OrderItemInput) (*FillResult, error) {
	open := f.openOrderInput(items)
	if create := f.newCustomerParams(); create != nil {
		params, err := toJSONMap(open)
		if err != nil {
			return nil, err
		}
		params["customer_id"] = "$1.customer.id"
		d, err := drafts.Compose(ctx, registry, env, &drafts.ComposeInput{
			Steps:     []drafts.ComposeStepInput{{Operation: "create_customer", Params: create}, {Operation: "open_order", Params: params}},
			Summary:   pickSummary(f.slots.Summary, f.summary()),
			Utterance: f.slots.Utterance,
		})
		if err != nil {
			return nil, err
		}
		return &FillResult{Status: StatusDrafted, Draft: d}, nil
	}
	return finishDraft(ctx, env, registry, "open_order", open, f.slots.Utterance, f.slots.Summary, f.summary())
}

// draftWithCheckout 在回滚事务里试跑建档（如有）→ 开单 → 结账试算，算出精确到分的实收与支付金额，
// 再组装成经真实试跑验证的 compose_draft（[create_customer?, open_order, checkout_orders]）。
func (f *orderFill) draftWithCheckout(ctx context.Context, env ops.Env, registry *ops.Registry, items []orders.OrderItemInput, card *slotfill.StoredFillCard) (*FillResult, error) {
	open := f.openOrderInput(items)
	createParams := f.newCustomerParams()
	var builtPayments []orders.PaymentInput
	var resolvedSet resolvedPaymentSet
	var pricedNet string
	err := registry.RunRolledBack(ctx, env.Caller, env.Now, func(txCtx context.Context, txEnv ops.Env) error {
		trialOpen := open
		if createParams != nil {
			created, err := runTrialOp[struct {
				Customer struct {
					ID uuid.UUID `json:"id"`
				} `json:"customer"`
			}](txCtx, txEnv, registry, "create_customer", createParams)
			if err != nil {
				return err
			}
			trialOpen.CustomerID = &created.Customer.ID
		}
		opened, err := runTrialOp[orders.Order](txCtx, txEnv, registry, "open_order", trialOpen)
		if err != nil {
			return err
		}
		day, err := settings.BusinessDate(txCtx, txEnv.Q, txEnv.Caller.StoreID, txEnv.Now)
		if err != nil {
			return err
		}
		if opened.Backfill {
			if parsed, perr := time.ParseInLocation(settings.DateLayout, opened.BusinessDate, settings.Location); perr == nil {
				day = parsed
			}
		}
		rules, err := settings.Effective(txCtx, txEnv.Q, txEnv.Caller.StoreID, day)
		if err != nil {
			return err
		}
		resolved, err := resolvePaymentRefs(txCtx, txEnv, &f.outcome, opened.CustomerID, &opened, day, rules, f.slots.Checkout.Payments, paymentPaths{trial: true, card: card})
		if err != nil {
			return err
		}
		if len(f.missing) > 0 || len(f.fields) > 0 {
			return nil
		}
		priced, err := priceTrialOrder(txCtx, txEnv, opened, day, rules, resolved.pricingCardID, resolved.autoCard)
		if err != nil {
			return err
		}
		ps, err := buildCheckoutPayments(priced, resolved)
		if err != nil {
			return err
		}
		builtPayments = ps
		resolvedSet = resolved
		pricedNet = priced.Net.Format()
		return nil
	})
	if err != nil {
		return nil, err
	}
	if out, err := f.unresolved(slotfill.OpFillOrder, f.slots); out != nil || err != nil {
		return out, err
	}
	openParams, err := toJSONMap(open)
	if err != nil {
		return nil, err
	}
	var steps []drafts.ComposeStepInput
	openStep := 1
	if createParams != nil {
		openParams["customer_id"] = "$1.customer.id"
		steps = append(steps, drafts.ComposeStepInput{Operation: "create_customer", Params: createParams})
		openStep = 2
	}
	steps = append(steps, drafts.ComposeStepInput{Operation: "open_order", Params: openParams})

	payMaps := make([]any, len(builtPayments))
	for i, p := range builtPayments {
		pm := map[string]any{"method": p.Method, "amount": p.Amount.Format()}
		if p.CardID != nil {
			pm["card_id"] = p.CardID.String()
		}
		if p.RedPacketID != nil {
			pm["red_packet_id"] = p.RedPacketID.String()
		}
		if p.ExternalRef != nil {
			pm["external_ref"] = *p.ExternalRef
		}
		if p.Method == "count" && i < len(resolvedSet.items) && resolvedSet.items[i].orderItemIdx >= 0 {
			pm["order_item_id"] = fmt.Sprintf("$%d.items.%d.id", openStep, resolvedSet.items[i].orderItemIdx)
		}
		payMaps[i] = pm
	}
	checkoutParams := map[string]any{
		"orders": []any{map[string]any{
			"order_id": fmt.Sprintf("$%d.id", openStep),
			"payments": payMaps,
		}},
	}
	steps = append(steps, drafts.ComposeStepInput{Operation: "checkout_orders", Params: checkoutParams})

	summary := f.slots.Summary
	if summary == "" {
		summary = truncateSummary(f.summary() + "并结账（实收 " + pricedNet + " 元）")
	}
	d, err := drafts.Compose(ctx, registry, env, &drafts.ComposeInput{
		Steps:     steps,
		Summary:   summary,
		Utterance: f.slots.Utterance,
	})
	if err != nil {
		return nil, err
	}
	return &FillResult{Status: StatusDrafted, Draft: d}, nil
}

// summary 是员工没给摘要时按顾客和项目生成的一句：「开单：王姐，剪发（阿峰）」。
func (f *orderFill) summary() string {
	who := "散客"
	switch {
	case f.slots.NewCustomer != nil:
		who = "新客" + f.slots.NewCustomer.Name
	case f.customer != nil && f.customer.Name != nil && *f.customer.Name != "":
		who = *f.customer.Name
	case f.customer != nil:
		who = "未留名顾客"
	}
	parts := make([]string, len(f.itemLabels))
	for i, label := range f.itemLabels {
		var names []string
		for _, n := range f.staffNames[i] {
			if n != "" {
				names = append(names, n)
			}
		}
		parts[i] = label
		if len(names) > 0 {
			parts[i] += "（" + strings.Join(names, "、") + "）"
		}
	}
	return truncateSummary("开单：" + who + "，" + strings.Join(parts, "、"))
}

func bindOrder(s *slotfill.OrderSlots, t *slotfill.Targets) {
	t.Ref("customer", "customer_id", s.Customer)
	t.Gender(&s.Gender, true)
	bindItems(t, s.Items, itemPath, staffPath)
	if s.Checkout != nil {
		bindPayments(t, paymentPaths{trial: true}, s.Checkout.Payments)
	}
}
