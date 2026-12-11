package filler

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/orders"
	"github.com/wzhlinhai/salon/backend/internal/slotfill"
)

// orderFill 是一次开单填槽位的进行中状态：解析好的编号写回 slots，要点选的进 fields，缺的进 missing 和 asks。
type orderFill struct {
	slots   slotfill.OrderSlots
	fields  []slotfill.FillField
	missing []string
	asks    []string

	customer   *dbgen.Customer
	itemIDs    []uuid.UUID
	itemLabels []string
	staffIDs   [][]uuid.UUID
	staffNames [][]string
	active     []dbgen.ListSlotActiveStaffRow // 在职员工，卡片上补选谁做时才查，一次填槽位只查一次
}

func (f *orderFill) miss(path, ask string) {
	f.missing = append(f.missing, path)
	f.asks = append(f.asks, ask)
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
	if len(f.missing) > 0 {
		return &FillResult{Status: StatusMissing, Fields: f.missing, Ask: strings.Join(f.asks, "")}, nil
	}
	if len(f.fields) > 0 {
		paths := make([]string, len(f.fields))
		for i, field := range f.fields {
			paths[i] = field.Path
		}
		return &FillResult{Status: StatusChoose, Fields: paths, Note: chooseNote, Choices: &slotfill.FillCard{Op: slotfill.OpFillOrder, Slots: f.slots, Fields: f.fields}}, nil
	}
	items, err := f.assign(positions)
	if err != nil {
		return nil, err
	}
	d, err := f.draft(ctx, env, registry, items)
	if err != nil {
		return nil, err
	}
	return &FillResult{Status: StatusDrafted, Draft: d}, nil
}

func (f *orderFill) resolveCustomer(ctx context.Context, env ops.Env) error {
	ref := f.slots.Customer
	if ref == nil {
		return nil
	}
	rows, hints, err := resolveCustomer(ctx, env, *ref)
	if err != nil {
		return err
	}
	switch len(rows) {
	case 0:
		f.miss("customer", "没找到"+quote(ref.Text)+"这位顾客，是哪位？可以说手机号，或者说是新客。")
	case 1:
		f.customer = &rows[0]
		ref.ID = idPtr(rows[0].ID)
	default:
		cands := make([]candidate, len(rows))
		for i, row := range rows {
			cands[i] = candidate{id: row.ID, label: customerLabel(row)}
			if hints != nil {
				cands[i].hint = hints[i]
			}
		}
		f.fields = append(f.fields, cardField("customer", ref.Text, cands))
	}
	return nil
}

// resolveGender 定男客女客：员工说了的为准，其次是顾客档案；顾客还没定（要点选）时先不问。
func (f *orderFill) resolveGender(onCard bool) {
	if f.slots.Gender == "" && f.customer != nil && f.customer.Gender != nil {
		f.slots.Gender = *f.customer.Gender
	}
	if f.slots.Gender != "" || (f.slots.Customer != nil && f.customer == nil) {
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
		cands, err := resolveItem(ctx, env, *ref)
		if err != nil {
			return nil, err
		}
		switch len(cands) {
		case 0:
			f.miss(itemPath(i), "没找到项目"+quote(ref.Text)+"，是哪个项目？")
		case 1:
			ref.ID = idPtr(cands[0].id)
			f.itemIDs[i] = cands[0].id
			f.itemLabels[i] = cands[0].label
			resolved = append(resolved, cands[0].id)
		default:
			f.fields = append(f.fields, cardField(itemPath(i), ref.Text, cands))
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
			ref := &it.Staff[j].Who
			cands, err := resolveStaff(ctx, env, *ref)
			if err != nil {
				return err
			}
			switch len(cands) {
			case 0:
				f.miss(staffPath(i, j), "没找到员工"+quote(ref.Text)+"，是哪位？")
			case 1:
				ref.ID = idPtr(cands[0].id)
				f.staffIDs[i][j] = cands[0].id
				f.staffNames[i][j] = cands[0].label
			default:
				f.fields = append(f.fields, cardField(staffPath(i, j), ref.Text, cands))
			}
		}
	}
	return nil
}

// chooseWho 给第 i 个项目添一位待点选的员工，岗位填 position，候选是在职的这个岗位的人；这个岗位没有人时列出全部在职员工。
// 员工点了之后按岗位名排进那个岗位（assign）。
func (f *orderFill) chooseWho(ctx context.Context, env ops.Env, i int, position string) error {
	if f.active == nil {
		rows, err := env.Q.ListSlotActiveStaff(ctx, env.Caller.StoreID)
		if err != nil {
			return err
		}
		f.active = rows
	}
	var same, all []candidate
	for _, row := range f.active {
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
