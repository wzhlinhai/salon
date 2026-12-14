// Package alias 管顾客、项目、员工的别名（工单 #618）：店里平时叫「张姐」「大波浪」「阿峰」，档案里是全名。
// 别名存在一张表（aliases）里，同一门店同一种实体里不重复；这里提供读（视图用）、整组替换、追加和按叫法解析。
// 各业务包用自己的操作和权限包住这里的函数：改顾客别名要有改顾客的权限，改项目别名要有改项目的权限，员工同理。
package alias

import (
	"context"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// Kind 是别名属于哪一种实体。
type Kind string

// 三种有别名的实体。
const (
	KindCustomer Kind = "customer"
	KindItem     Kind = "item"
	KindStaff    Kind = "staff"
)

// 别名的限制：一个别名 2 到 20 个字（单字太泛，会把整段文字换成代号），一个实体最多 10 个别名。
const (
	MinRunes     = 2
	MaxRunes     = 20
	MaxPerEntity = 10
)

func (k Kind) noun() string {
	switch k {
	case KindCustomer:
		return "顾客"
	case KindItem:
		return "项目"
	default:
		return "员工"
	}
}

// Entity 是要改别名的那个顾客、项目或员工；Name 是它现在的正式名称（顾客可能没有姓名，为空）。
type Entity struct {
	Kind Kind
	ID   uuid.UUID
	Name string
}

// Load 读本店一批实体各自的别名，按加入先后；没有别名的实体不在结果里。
func Load(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, kind Kind, ids []uuid.UUID) (map[uuid.UUID][]string, error) {
	out := map[uuid.UUID][]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.ListAliases(ctx, dbgen.ListAliasesParams{StoreID: storeID, Kind: string(kind), EntityIds: ids})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.EntityID] = append(out[row.EntityID], row.Alias)
	}
	return out, nil
}

// Of 返回一个实体的别名；没有别名返回空数组（不是 nil），视图里序列化成 []。
func Of(loaded map[uuid.UUID][]string, id uuid.UUID) []string {
	if list := loaded[id]; list != nil {
		return list
	}
	return []string{}
}

// Normalize 整理员工填的别名：去掉首尾空白和空项，不分大小写去重，和正式名称一样的不存（不是错误）。
// 单个别名少于 MinRunes 个字或超过 MaxRunes 个字、整理后超过 MaxPerEntity 个都拒绝。
func Normalize(raw []string, official string) ([]string, error) {
	out := make([]string, 0, len(raw))
	seen := map[string]bool{strings.ToLower(strings.TrimSpace(official)): true}
	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if utf8.RuneCountInString(item) < MinRunes {
			return nil, ops.Rule("别名至少 2 个字")
		}
		if utf8.RuneCountInString(item) > MaxRunes {
			return nil, ops.Rule("别名最多 20 个字")
		}
		key := strings.ToLower(item)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, item)
	}
	if len(out) > MaxPerEntity {
		return nil, ops.Rule("一个对象最多 10 个别名")
	}
	return out, nil
}

// Replace 把实体的别名整组换成 raw（先 Normalize）：只删去掉的、只加新增的。
// 同一门店同一种实体里别名已被另一个对象用了就拒绝（规则错误，写明是谁用的种类）。返回改前和改后的别名，调用方记日志。
func Replace(ctx context.Context, env ops.Env, e Entity, raw []string) (before, after []string, err error) {
	want, err := Normalize(raw, e.Name)
	if err != nil {
		return nil, nil, err
	}
	store := env.Caller.StoreID
	if err := env.Q.LockAliases(ctx, dbgen.LockAliasesParams{StoreID: store, Kind: string(e.Kind)}); err != nil {
		return nil, nil, err
	}
	loaded, err := Load(ctx, env.Q, store, e.Kind, []uuid.UUID{e.ID})
	if err != nil {
		return nil, nil, err
	}
	before = Of(loaded, e.ID)
	var removed, added []string
	for _, old := range before {
		if !slices.Contains(want, old) {
			removed = append(removed, old)
		}
	}
	for _, name := range want {
		if !slices.Contains(before, name) {
			added = append(added, name)
		}
	}
	if len(removed) > 0 {
		if err := env.Q.DeleteAliases(ctx, dbgen.DeleteAliasesParams{StoreID: store, Kind: string(e.Kind), EntityID: e.ID, Removed: removed}); err != nil {
			return nil, nil, err
		}
	}
	for _, name := range added {
		holder, err := env.Q.FindAliasHolder(ctx, dbgen.FindAliasHolderParams{StoreID: store, Kind: string(e.Kind), Alias: name})
		if err == nil && holder != e.ID {
			return nil, nil, ops.Rule("别名「" + name + "」已被另一个" + e.Kind.noun() + "用了")
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, err
		}
		if err := insert(ctx, env, e, name); err != nil {
			return nil, nil, err
		}
	}
	loaded, err = Load(ctx, env.Q, store, e.Kind, []uuid.UUID{e.ID})
	if err != nil {
		return nil, nil, err
	}
	return before, Of(loaded, e.ID), nil
}

// Add 给实体追加一个别名；已经有或和正式名称一样时什么也不改。
func Add(ctx context.Context, env ops.Env, e Entity, name string) (before, after []string, err error) {
	loaded, err := Load(ctx, env.Q, env.Caller.StoreID, e.Kind, []uuid.UUID{e.ID})
	if err != nil {
		return nil, nil, err
	}
	return Replace(ctx, env, e, append(slices.Clone(Of(loaded, e.ID)), name))
}

func insert(ctx context.Context, env ops.Env, e Entity, name string) error {
	params := dbgen.InsertAliasParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, Kind: string(e.Kind), Alias: name}
	switch e.Kind {
	case KindCustomer:
		params.CustomerID = &e.ID
	case KindItem:
		params.ItemID = &e.ID
	default:
		params.StaffID = &e.ID
	}
	err := env.Q.InsertAlias(ctx, params)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		// 咨询锁已经串行了同一种实体的改动，走到这里是别的路径绕过了锁；按重名处理。
		return ops.Rule("别名「" + name + "」已被另一个" + e.Kind.noun() + "用了")
	}
	return err
}

// Match 是按叫法解析出的一个实体：Name 是它的正式名称；命中的是别名时 Alias 是那个别名，命中的是名称时为空。
// Exact 表示叫法和名称或别名整个一样（不分大小写），否则是包含。Active 对项目和员工是启用或在职，顾客恒为真。
type Match struct {
	ID     uuid.UUID
	Name   string
	Alias  string
	Exact  bool
	Active bool
}

// Resolve 按员工口中的叫法找本店的顾客、项目或员工，同时匹配名称和别名（不分大小写，包含匹配），
// 每个实体只出现一次，取最好的命中：整个一样的在前，同样好时名称命中在别名命中前，其余按名称排。
// 原词查不到时，先去掉空白和标点重试；项目叫法仍查不到时，再按常见口语动词/量词去噪后重试（如「剪个发」→「剪发」）。
// 它不看调用者的查看范围：顾客要按自己的可见规则再过滤；已合并的顾客不会返回。
// 工单 #615 的槽位解析直接用它，不另做一套名字匹配。
func Resolve(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, kind Kind, term string) ([]Match, error) {
	term = strings.TrimSpace(term)
	if term == "" {
		return nil, nil
	}
	found, err := resolveRaw(ctx, q, storeID, kind, term)
	if err != nil || len(found) > 0 {
		return bestPerEntity(found), err
	}
	for _, candidate := range fallbackTerms(kind, term) {
		found, err = resolveRaw(ctx, q, storeID, kind, candidate)
		if err != nil {
			return nil, err
		}
		if len(found) > 0 {
			return bestPerEntity(found), nil
		}
	}
	return nil, nil
}

func resolveRaw(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, kind Kind, term string) ([]Match, error) {
	var found []Match
	switch kind {
	case KindCustomer:
		rows, err := q.ResolveCustomerByName(ctx, dbgen.ResolveCustomerByNameParams{StoreID: storeID, Term: term})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			found = append(found, Match{ID: r.ID, Name: r.Name, Alias: r.Alias, Exact: r.Exact, Active: true})
		}
	case KindItem:
		rows, err := q.ResolveItemByName(ctx, dbgen.ResolveItemByNameParams{StoreID: storeID, Term: term})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			found = append(found, Match{ID: r.ID, Name: r.Name, Alias: r.Alias, Exact: r.Exact, Active: r.Active})
		}
	case KindStaff:
		rows, err := q.ResolveStaffByName(ctx, dbgen.ResolveStaffByNameParams{StoreID: storeID, Term: term})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			found = append(found, Match{ID: r.ID, Name: r.Name, Alias: r.Alias, Exact: r.Exact, Active: r.Active})
		}
	}
	return found, nil
}

// NormalizeTerm 去掉口述词里的空白和标点，便于容错匹配（如「剪 发！」「王 姐」→「剪发」「王姐」）。
func NormalizeTerm(term string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			return -1
		}
		return r
	}, term)
}

var (
	itemLeadingVerbs = []string{"做一个", "做一下", "做个", "来一个", "来个", "弄一下", "弄个", "整一下", "整个", "做", "弄", "整"}
	itemFillers      = []string{"一下", "一点", "一个", "个", "下", "次"}
)

// ItemFallbackTerms 返回项目口语叫法的兜底候选词（不含原词本身），用于原词未命中时的回退匹配。
func ItemFallbackTerms(term string) []string {
	return fallbackTerms(KindItem, term)
}

func fallbackTerms(kind Kind, raw string) []string {
	raw = strings.TrimSpace(raw)
	seen := map[string]bool{strings.ToLower(raw): true}
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if utf8.RuneCountInString(s) < MinRunes {
			return
		}
		key := strings.ToLower(s)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, s)
	}
	norm := NormalizeTerm(raw)
	add(norm)
	if kind != KindItem || norm == "" {
		return out
	}
	// 先去句中/句尾常见口语填充词（如「剪个发」→「剪发」、「洗剪吹一下」→「洗剪吹」）。
	noFiller := norm
	for _, f := range itemFillers {
		noFiller = strings.ReplaceAll(noFiller, f, "")
	}
	add(noFiller)
	// 再试去掉句首常见口语动词（如「做个护理」→「护理」、「来个洗剪吹」→「洗剪吹」）。
	for _, base := range []string{norm, noFiller} {
		for _, v := range itemLeadingVerbs {
			if rest, ok := strings.CutPrefix(base, v); ok {
				add(rest)
				for _, f := range itemFillers {
					rest = strings.ReplaceAll(rest, f, "")
				}
				add(rest)
			}
		}
	}
	// 「剪头发」/「烫头发」/「染头发」等口语收窄为「剪发」/「烫发」/「染发」。
	snapshot := append([]string{norm, noFiller}, out...)
	for _, cand := range snapshot {
		if strings.Contains(cand, "头发") {
			add(strings.ReplaceAll(cand, "头发", "发"))
		}
	}
	return out
}

// bestPerEntity 每个实体只留最好的一条命中，并排好序。
func bestPerEntity(found []Match) []Match {
	best := map[uuid.UUID]Match{}
	for _, m := range found {
		if cur, ok := best[m.ID]; !ok || better(m, cur) {
			best[m.ID] = m
		}
	}
	out := make([]Match, 0, len(best))
	for _, m := range best {
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b Match) int {
		switch {
		case better(a, b):
			return -1
		case better(b, a):
			return 1
		}
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.ID.String(), b.ID.String())
	})
	return out
}

// better 判断命中 a 是否比 b 好：整个一样的好，同样时名称命中好于别名命中。
func better(a, b Match) bool {
	if a.Exact != b.Exact {
		return a.Exact
	}
	return a.Alias == "" && b.Alias != ""
}
