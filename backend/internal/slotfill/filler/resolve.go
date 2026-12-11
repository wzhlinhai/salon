package filler

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/alias"
	"github.com/wzhlinhai/salon/backend/internal/customers"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/privacy"
	"github.com/wzhlinhai/salon/backend/internal/slotfill"
)

// candidate 是解析出的一个可能：编号、给人看的名字和一句补充。
type candidate struct {
	id    uuid.UUID
	label string
	hint  string
}

// selfWords 是员工说自己时的叫法：「我来做」就填「我」。
var selfWords = []string{"我", "我自己", "自己", "本人"}

// layered 按「完整名称 → 完整别名 → 包含」分层，取第一个有命中的层（工单 #615 的解析顺序）。
// 只留 keep 认可的命中（项目、员工要启用或在职）。
func layered(found []alias.Match, keep func(alias.Match) bool) []alias.Match {
	var name, nick, contains []alias.Match
	for _, m := range found {
		if !keep(m) {
			continue
		}
		switch {
		case m.Exact && m.Alias == "":
			name = append(name, m)
		case m.Exact:
			nick = append(nick, m)
		default:
			contains = append(contains, m)
		}
	}
	for _, layer := range [][]alias.Match{name, nick, contains} {
		if len(layer) > 0 {
			return layer
		}
	}
	return nil
}

// matchHint 是候选上的补充：命中的是别名时说出那个别名。
func matchHint(m alias.Match) string {
	if m.Alias != "" {
		return "也叫" + m.Alias
	}
	return ""
}

// digitsOnly 去掉空白和短横线后，全是数字时返回数字串。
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

// customerLabel 是卡片上顾客的名字：姓名加打码的手机号，没留名的写「未留名」。
func customerLabel(row dbgen.Customer) string {
	name := "未留名"
	if row.Name != nil && *row.Name != "" {
		name = *row.Name
	}
	if row.Phone != nil && *row.Phone != "" {
		return name + " " + privacy.MaskPhone(*row.Phone)
	}
	return name
}

// visibleCustomers 只留调用者看得到、没被合并的顾客。
func visibleCustomers(caller ops.Caller, rows []dbgen.Customer) []dbgen.Customer {
	var out []dbgen.Customer
	for _, row := range rows {
		if row.MergedInto == nil && customers.CanView(caller, row) {
			out = append(out, row)
		}
	}
	return out
}

// resolveCustomer 按「手机号全号 → 后四位 → 全名 → 别名 → 包含」找本店调用者看得到的顾客，返回第一个有命中的层。
// 给了编号就只认这个编号：不在本店、看不到或已合并都按工具错误返回，让模型按叫法重新填。
func resolveCustomer(ctx context.Context, env ops.Env, ref slotfill.FillRef) ([]dbgen.Customer, []string, error) {
	store := env.Caller.StoreID
	if ref.ID != nil {
		rows, err := env.Q.GetCustomers(ctx, dbgen.GetCustomersParams{StoreID: store, Ids: []uuid.UUID{*ref.ID}})
		if err != nil {
			return nil, nil, err
		}
		rows = visibleCustomers(env.Caller, rows)
		if len(rows) == 0 {
			return nil, nil, &ops.ToolError{Messages: []string{"customer.id 不是本店能看到的顾客；不确定就不要填编号，只填员工说的叫法"}}
		}
		return rows, nil, nil
	}
	text := strings.TrimSpace(ref.Text)
	if digits, ok := digitsOnly(text); ok && (len(digits) == 11 || len(digits) == 4) {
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
		return visibleCustomers(env.Caller, rows), nil, nil
	}
	found, err := alias.Resolve(ctx, env.Q, store, alias.KindCustomer, text)
	if err != nil {
		return nil, nil, err
	}
	byID := map[uuid.UUID]alias.Match{}
	ids := make([]uuid.UUID, 0, len(found))
	for _, m := range found {
		byID[m.ID] = m
		ids = append(ids, m.ID)
	}
	rows, err := env.Q.GetCustomers(ctx, dbgen.GetCustomersParams{StoreID: store, Ids: ids})
	if err != nil {
		return nil, nil, err
	}
	visible := map[uuid.UUID]dbgen.Customer{}
	for _, row := range visibleCustomers(env.Caller, rows) {
		visible[row.ID] = row
	}
	layer := layered(found, func(m alias.Match) bool { _, ok := visible[m.ID]; return ok })
	out := make([]dbgen.Customer, 0, len(layer))
	hints := make([]string, 0, len(layer))
	for _, m := range layer {
		out = append(out, visible[m.ID])
		hints = append(hints, matchHint(byID[m.ID]))
	}
	return out, hints, nil
}

// resolveItem 按名称、别名找本店启用的项目；给了编号就只认这个编号。
func resolveItem(ctx context.Context, env ops.Env, ref slotfill.FillRef) ([]candidate, error) {
	store := env.Caller.StoreID
	if ref.ID != nil {
		rows, err := env.Q.GetItems(ctx, dbgen.GetItemsParams{StoreID: store, Ids: []uuid.UUID{*ref.ID}})
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 || !rows[0].Active {
			return nil, &ops.ToolError{Messages: []string{"项目编号不是本店启用的项目；不确定就不要填编号，只填员工说的叫法"}}
		}
		return []candidate{{id: rows[0].ID, label: rows[0].Name}}, nil
	}
	found, err := alias.Resolve(ctx, env.Q, store, alias.KindItem, ref.Text)
	if err != nil {
		return nil, err
	}
	var out []candidate
	for _, m := range layered(found, func(m alias.Match) bool { return m.Active }) {
		out = append(out, candidate{id: m.ID, label: m.Name, hint: matchHint(m)})
	}
	return out, nil
}

// resolveStaff 按名称、别名找本店在职员工；「我」是调用者本人；给了编号就只认这个编号。
// 候选的补充是员工的岗位。
func resolveStaff(ctx context.Context, env ops.Env, ref slotfill.FillRef) ([]candidate, error) {
	store := env.Caller.StoreID
	var ids []uuid.UUID
	hints := map[uuid.UUID]string{}
	switch {
	case ref.ID != nil:
		ids = []uuid.UUID{*ref.ID}
	case slices.Contains(selfWords, strings.TrimSpace(ref.Text)):
		if env.Caller.StaffID == uuid.Nil {
			return nil, &ops.ToolError{Messages: []string{"这里没有员工本人，不能填「我」"}}
		}
		ids = []uuid.UUID{env.Caller.StaffID}
	default:
		found, err := alias.Resolve(ctx, env.Q, store, alias.KindStaff, ref.Text)
		if err != nil {
			return nil, err
		}
		for _, m := range layered(found, func(m alias.Match) bool { return m.Active }) {
			ids = append(ids, m.ID)
			hints[m.ID] = matchHint(m)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := env.Q.ListSlotStaff(ctx, dbgen.ListSlotStaffParams{StoreID: store, Ids: ids})
	if err != nil {
		return nil, err
	}
	byID := map[uuid.UUID]dbgen.ListSlotStaffRow{}
	for _, row := range rows {
		byID[row.ID] = row
	}
	var out []candidate
	for _, id := range ids {
		row, ok := byID[id]
		if !ok || !row.Active {
			if ref.ID != nil {
				return nil, &ops.ToolError{Messages: []string{"员工编号不是本店在职员工；不确定就不要填编号，只填员工说的叫法"}}
			}
			continue
		}
		hint := row.PositionName
		if h := hints[id]; h != "" {
			hint = strings.TrimSpace(hint + " " + h)
		}
		out = append(out, candidate{id: row.ID, label: row.Name, hint: hint})
	}
	return out, nil
}

// cardField 把多个候选做成卡片上的一个槽位：最多 slotfill.MaxCandidates 个，多了标出还有。
func cardField(path, text string, cands []candidate) slotfill.FillField {
	return cardFieldUpTo(path, text, cands, slotfill.MaxCandidates)
}

// cardFieldUpTo 同 cardField，最多给 limit 个候选。
func cardFieldUpTo(path, text string, cands []candidate, limit int) slotfill.FillField {
	f := slotfill.FillField{Path: path, Text: text}
	for i, c := range cands {
		if i == limit {
			f.More = true
			break
		}
		f.Candidates = append(f.Candidates, slotfill.FillCandidate{ID: c.id.String(), Label: c.label, Hint: c.hint})
	}
	return f
}

// quote 给员工原话里的叫法加上书名号，过长的截断。
func quote(text string) string {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > 20 {
		text = string([]rune(text)[:20]) + "…"
	}
	return "「" + text + "」"
}

// itemPath、staffPath 是卡片和结果里的槽位路径。
func itemPath(i int) string { return "items[" + strconv.Itoa(i) + "].item" }
func staffPath(i, j int) string {
	return fmt.Sprintf("items[%d].staff[%d].who", i, j)
}
