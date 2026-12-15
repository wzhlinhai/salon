package filler

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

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
	if in.Customer != nil {
		c := *in.Customer
		out.Customer = &c
	}
	if in.NewCustomer != nil {
		c := *in.NewCustomer
		out.NewCustomer = &c
	}
	out.Items = make([]slotfill.FillItem, len(in.Items))
	for i, it := range in.Items {
		out.Items[i] = slotfill.FillItem{Item: it.Item, Staff: append([]slotfill.FillStaff(nil), it.Staff...)}
	}
	if in.Checkout != nil {
		out.Checkout = &slotfill.OrderCheckoutSlots{Payments: cloneFillPayments(in.Checkout.Payments)}
	}
	return out
}

func idPtr(id uuid.UUID) *uuid.UUID { return &id }

// fillOrder 解析开单槽位，能确定就起草开单草稿（新顾客时连建档一起起一组）。
// onCard 为真时是员工在卡片上点选后提交：缺性别也做成卡片上的点选，不在对话里问。
// 缺项优先于点选：有缺的就只返回问话，点选等补齐后再出。
func fillOrder(ctx context.Context, env ops.Env, registry *ops.Registry, in slotfill.OrderSlots, onCard bool) (*FillResult, error) {
	if in.Customer != nil && in.NewCustomer != nil {
		return nil, &ops.ToolError{Messages: []string{"customer 和 new_customer 只填一个：老顾客填 customer，员工说是新客才填 new_customer"}}
	}
	f := &orderFill{slots: cloneSlots(in)}
	if err := f.resolveCustomer(ctx, env); err != nil {
		return nil, err
	}
	f.resolveGender(onCard)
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
	if out := f.unresolved(slotfill.FillCard{Op: slotfill.OpFillOrder, Slots: f.slots}); out != nil {
		return out, nil
	}
	items, err := f.assign(positions)
	if err != nil {
		return nil, err
	}
	if f.slots.Checkout != nil {
		return f.draftWithCheckout(ctx, env, registry, items)
	}
	d, err := f.draft(ctx, env, registry, items)
	if err != nil {
		return nil, err
	}
	return &FillResult{Status: StatusDrafted, Draft: d}, nil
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

// resolveGender 定男客女客：员工说了的为准，其次是顾客档案，再次是新客/未留性别顾客称呼里的明确中文敬称；顾客还没定（要点选）时先不问。
func (f *orderFill) resolveGender(onCard bool) {
	if f.slots.Gender == "" && f.customer != nil && f.customer.Gender != nil {
		f.slots.Gender = *f.customer.Gender
	}
	if f.slots.Gender != "" || (f.slots.Customer != nil && f.customer == nil) {
		return
	}
	switch {
	case f.slots.NewCustomer != nil:
		f.slots.Gender = inferGenderFromName(f.slots.NewCustomer.Name)
	case f.customer != nil:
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
	rows, err := env.Q.ListSlotItemPositions(ctx, dbgen.ListSlotItemPositionsParams{StoreID: env.Caller.StoreID, ItemIds: resolved})
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID][]dbgen.ListSlotItemPositionsRow{}
	for _, row := range rows {
		out[row.ItemID] = append(out[row.ItemID], row)
	}
	return out, nil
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
		f.staffIDs[i] = make([]uuid.UUID, len(it.Staff))
		f.staffNames[i] = make([]string, len(it.Staff))
		for j := range it.Staff {
			got, err := f.staffSlot(ctx, env, &it.Staff[j].Who, staffPath(i, j))
			if err != nil {
				return err
			}
			if got != nil {
				f.staffIDs[i][j] = got.id
				f.staffNames[i][j] = got.label
			}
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
		pos := positions[f.itemIDs[i]]
		taken := make([]bool, len(pos))
		staff := make([]orders.OrderItemStaffInput, 0, len(it.Staff))
		place := func(k, j int) {
			taken[k] = true
			staff = append(staff, orders.OrderItemStaffInput{Slot: pos[k].Slot, StaffID: f.staffIDs[i][j]})
		}
		for j, s := range it.Staff {
			role := strings.TrimSpace(s.Role)
			if role == "" {
				continue
			}
			k := matchPosition(pos, taken, role)
			if k < 0 {
				return nil, &ops.ToolError{Messages: []string{"项目" + quote(f.itemLabels[i]) + "没有空着的" + quote(role) + "岗位，它的岗位是：" + positionNames(pos)}}
			}
			place(k, j)
		}
		for j, s := range it.Staff {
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
				return nil, &ops.ToolError{Messages: []string{fmt.Sprintf("项目%s只有 %d 个岗位（%s），填的员工多了", quote(f.itemLabels[i]), len(pos), positionNames(pos))}}
			}
			place(k, j)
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

// draft 用解析好的槽位起草：老顾客或散客起一张 open_order；新客先 create_customer 再开单，起一组。
func (f *orderFill) draft(ctx context.Context, env ops.Env, registry *ops.Registry, items []orders.OrderItemInput) (*drafts.Draft, error) {
	designated := false
	for _, it := range items {
		if len(it.Staff) > 0 {
			designated = true
		}
	}
	if f.slots.Designated != nil {
		designated = *f.slots.Designated
	}
	open := orders.OpenOrderInput{PaperDate: f.slots.PaperDate, Gender: f.slots.Gender, Designated: designated, Items: items}
	if f.customer != nil {
		open.CustomerID = idPtr(f.customer.ID)
	}
	summary := f.slots.Summary
	if summary == "" {
		summary = f.summary()
	}
	if nc := f.slots.NewCustomer; nc != nil {
		var params map[string]any
		raw, err := json.Marshal(open)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		params["customer_id"] = "$1.customer.id"
		create := map[string]any{"name": nc.Name, "gender": f.slots.Gender}
		if nc.Phone != "" {
			create["phone"] = nc.Phone
		}
		return drafts.Compose(ctx, registry, env, &drafts.ComposeInput{
			Steps:     []drafts.ComposeStepInput{{Operation: "create_customer", Params: create}, {Operation: "open_order", Params: params}},
			Summary:   summary,
			Utterance: f.slots.Utterance,
		})
	}
	raw, err := json.Marshal(open)
	if err != nil {
		return nil, err
	}
	return drafts.Create(ctx, registry, env, "open_order", raw, f.slots.Utterance, summary)
}

// draftWithCheckout 在回滚事务里试跑建档（如有）→ 开单 → 结账试算，算出精确到分的实收与支付金额，
// 再组装成经真实试跑验证的 compose_draft（[create_customer?, open_order, checkout_orders]）。
func (f *orderFill) draftWithCheckout(ctx context.Context, env ops.Env, registry *ops.Registry, items []orders.OrderItemInput) (*FillResult, error) {
	designated := false
	for _, it := range items {
		if len(it.Staff) > 0 {
			designated = true
		}
	}
	if f.slots.Designated != nil {
		designated = *f.slots.Designated
	}
	open := orders.OpenOrderInput{PaperDate: f.slots.PaperDate, Gender: f.slots.Gender, Designated: designated, Items: items}
	if f.customer != nil {
		open.CustomerID = idPtr(f.customer.ID)
	}
	var createParams map[string]any
	if nc := f.slots.NewCustomer; nc != nil {
		createParams = map[string]any{"name": nc.Name, "gender": f.slots.Gender}
		if nc.Phone != "" {
			createParams["phone"] = nc.Phone
		}
	}
	var builtPayments []orders.PaymentInput
	var resolvedSet resolvedPaymentSet
	var pricedNet string
	err := registry.RunRolledBack(ctx, env.Caller, env.Now, func(txCtx context.Context, txEnv ops.Env) error {
		trialOpen := open
		if createParams != nil {
			createRaw, err := json.Marshal(createParams)
			if err != nil {
				return err
			}
			runCreate, err := registry.PrepareDraft(txEnv.Caller, "create_customer", createRaw)
			if err != nil {
				return err
			}
			createdOut, err := runCreate(txCtx, txEnv)
			if err != nil {
				return err
			}
			rawOut, err := json.Marshal(createdOut)
			if err != nil {
				return err
			}
			var created struct {
				Customer struct {
					ID uuid.UUID `json:"id"`
				} `json:"customer"`
			}
			if err := json.Unmarshal(rawOut, &created); err != nil {
				return err
			}
			trialOpen.CustomerID = &created.Customer.ID
		}
		openRaw, err := json.Marshal(trialOpen)
		if err != nil {
			return err
		}
		runOpen, err := registry.PrepareDraft(txEnv.Caller, "open_order", openRaw)
		if err != nil {
			return err
		}
		openedOut, err := runOpen(txCtx, txEnv)
		if err != nil {
			return err
		}
		rawOrder, err := json.Marshal(openedOut)
		if err != nil {
			return err
		}
		var opened orders.Order
		if err := json.Unmarshal(rawOrder, &opened); err != nil {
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
		resolved, err := resolvePaymentRefs(txCtx, txEnv, &f.outcome, opened.CustomerID, &opened, day, rules, f.slots.Checkout.Payments, "checkout.payments")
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
		pricedNet = priced.Net
		return nil
	})
	if err != nil {
		return nil, err
	}
	if out := f.unresolved(slotfill.FillCard{Op: slotfill.OpFillOrder, Slots: f.slots}); out != nil {
		return out, nil
	}
	var openParams map[string]any
	openRaw, err := json.Marshal(open)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(openRaw, &openParams); err != nil {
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
		summary = f.summary() + "并结账（实收 " + pricedNet + " 元）"
		if utf8.RuneCountInString(summary) > 200 {
			summary = string([]rune(summary)[:199]) + "…"
		}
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
	out := "开单：" + who + "，" + strings.Join(parts, "、")
	if utf8.RuneCountInString(out) > 200 {
		out = string([]rune(out)[:199]) + "…"
	}
	return out
}
