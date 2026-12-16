package filler

import (
	"context"
	"fmt"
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

// matchHint 是候选上的补充：命中的是别名时说出那个别名。
func matchHint(m alias.Match) string {
	return aliasHint(m.Alias)
}

func aliasHint(nick string) string {
	if nick != "" {
		return "也叫" + nick
	}
	return ""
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
	out, matchAliases, err := alias.ResolveCustomers(ctx, env, strings.TrimSpace(ref.Text), func(r dbgen.Customer) bool {
		return r.MergedInto == nil && customers.CanView(env.Caller, r)
	})
	if err != nil {
		return nil, nil, err
	}
	if len(matchAliases) == 0 {
		return out, nil, nil
	}
	hints := make([]string, len(out))
	for i, row := range out {
		hints[i] = aliasHint(matchAliases[row.ID])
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
	for _, m := range alias.Layered(found, func(m alias.Match) bool { return m.Active }) {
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
	case alias.IsSelfWord(ref.Text):
		if env.Caller.StaffID == uuid.Nil {
			return nil, &ops.ToolError{Messages: []string{"这里没有员工本人，不能填「我」"}}
		}
		ids = []uuid.UUID{env.Caller.StaffID}
	default:
		found, err := alias.Resolve(ctx, env.Q, store, alias.KindStaff, ref.Text)
		if err != nil {
			return nil, err
		}
		for _, m := range alias.Layered(found, func(m alias.Match) bool { return m.Active }) {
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

func staffWhoPath(i int) string { return fmt.Sprintf("staff[%d].who", i) }

func bindStaff(t *slotfill.Targets, path func(int) string, list []slotfill.FillStaff) {
	for i := range list {
		t.Ref(path(i), "", &list[i].Who)
	}
}

func bindItems(t *slotfill.Targets, list []slotfill.FillItem, item func(int) string, staff func(int, int) string) {
	for i := range list {
		t.Ref(item(i), "", &list[i].Item)
		bindStaff(t, func(j int) string { return staff(i, j) }, list[i].Staff)
	}
}
