package ai

import (
	"context"
	"strings"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// LoadStaffNameSet 读本店员工姓名和别名集合（小写、去首尾空白）：员工名放行优先，顾客别名和它们相同时不进代号字典。
func LoadStaffNameSet(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID) (map[string]bool, error) {
	names, err := q.ListStaffNames(ctx, storeID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(names))
	for _, name := range names {
		out[strings.ToLower(strings.TrimSpace(name))] = true
	}
	return out, nil
}

// FindCustomersMentionedInText 找出 text 中按姓名或别名提到的、尚未在 have 中的本店顾客编号，并记入 have。
func FindCustomersMentionedInText(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, text string, staff map[string]bool, have map[uuid.UUID]bool) ([]uuid.UUID, error) {
	var found []uuid.UUID
	named, err := q.ListCustomersNamedInText(ctx, dbgen.ListCustomersNamedInTextParams{StoreID: storeID, Body: text})
	if err != nil {
		return nil, err
	}
	for _, row := range named {
		// SQL 的子串匹配只是粗筛；整词和 UUID 的规则在 NameInText，和替换共用。
		if !have[row.ID] && row.Name != nil && NameInText(text, *row.Name) {
			have[row.ID] = true
			found = append(found, row.ID)
		}
	}
	aliased, err := q.ListCustomersAliasedInText(ctx, dbgen.ListCustomersAliasedInTextParams{StoreID: storeID, Body: text})
	if err != nil {
		return nil, err
	}
	for _, row := range aliased {
		if !have[row.CustomerID] && !staff[strings.ToLower(strings.TrimSpace(row.Alias))] && NameInText(text, row.Alias) {
			have[row.CustomerID] = true
			found = append(found, row.CustomerID)
		}
	}
	return found, nil
}

// LoadCustomerNamesByIDs 读这些编号里本店顾客的姓名；没有姓名的顾客姓名为空串，不是顾客的编号不在结果里。
func LoadCustomerNamesByIDs(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	out := map[uuid.UUID]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.ListCustomerNamesByIDs(ctx, dbgen.ListCustomerNamesByIDsParams{StoreID: storeID, Ids: ids})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		name := ""
		if row.Name != nil {
			name = *row.Name
		}
		out[row.ID] = name
	}
	return out, nil
}

// LoadCustomerAliasesByIDs 读这些顾客的别名；和本店员工姓名或别名相同的（不分大小写）跳过。
func LoadCustomerAliasesByIDs(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, ids []uuid.UUID, staff map[string]bool) (map[uuid.UUID][]string, error) {
	out := map[uuid.UUID][]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.ListCustomerAliasesByIDs(ctx, dbgen.ListCustomerAliasesByIDsParams{StoreID: storeID, Ids: ids})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if staff[strings.ToLower(strings.TrimSpace(row.Alias))] {
			continue
		}
		out[row.CustomerID] = append(out[row.CustomerID], row.Alias)
	}
	return out, nil
}
