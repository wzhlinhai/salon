package analysisdata

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/privacy"
)

const (
	// maxNameRunes 是导出 CSV 中员工自定义名称列的最大字数（超出截断并加省略号）。
	maxNameRunes = 80
	// sameNameCustomers 是多位顾客同名或同别名、无法唯一确定时替换成的文字，与 storeai/memory_privacy.go 一致。
	sameNameCustomers = "某位顾客"
)

// customerRef 是清洗后指代唯一顾客的代号写法，与 storeai/memory_privacy.go 一致。
func customerRef(id uuid.UUID) string { return "顾客（" + id.String() + "）" }

// nameScrubber 在单次 CSV 导出内缓存本店员工名单与已清洗的名称，避免大表逐行查库。
type nameScrubber struct {
	storeID uuid.UUID
	isStaff map[string]bool
	cache   map[string]string
}

func newNameScrubber(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID) (*nameScrubber, error) {
	staff, err := q.ListStaffNames(ctx, storeID)
	if err != nil {
		return nil, err
	}
	isStaff := make(map[string]bool, len(staff))
	for _, name := range staff {
		isStaff[strings.ToLower(strings.TrimSpace(name))] = true
	}
	return &nameScrubber{
		storeID: storeID,
		isStaff: isStaff,
		cache:   make(map[string]string),
	}, nil
}

// scrub 按与记忆清洗相同的规则处理一个员工自定义名称：
// 1. 手机号打码（privacy.MaskPhonesInText）；
// 2. 本店顾客姓名与别名（至少两个字、与本店员工姓名/别名不重名、符合 ai.NameInText）换成顾客编号或「某位顾客」；
// 3. 超过 maxNameRunes 字时截断并加省略号。
func (s *nameScrubber) scrub(ctx context.Context, q *dbgen.Queries, raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if cached, ok := s.cache[raw]; ok {
		return cached, nil
	}
	text := privacy.MaskPhonesInText(raw)
	who := map[string]map[uuid.UUID]bool{}
	add := func(spelling string, id uuid.UUID) {
		spelling = strings.TrimSpace(spelling)
		if s.isStaff[strings.ToLower(spelling)] || !ai.NameInText(text, spelling) {
			return
		}
		if who[spelling] == nil {
			who[spelling] = map[uuid.UUID]bool{}
		}
		who[spelling][id] = true
	}
	named, err := q.ListCustomersNamedInText(ctx, dbgen.ListCustomersNamedInTextParams{StoreID: s.storeID, Body: text})
	if err != nil {
		return "", err
	}
	for _, row := range named {
		if row.Name != nil {
			add(*row.Name, row.ID)
		}
	}
	aliased, err := q.ListCustomersAliasedInText(ctx, dbgen.ListCustomersAliasedInTextParams{StoreID: s.storeID, Body: text})
	if err != nil {
		return "", err
	}
	for _, row := range aliased {
		add(row.Alias, row.CustomerID)
	}
	if len(who) > 0 {
		to := make(map[string]string, len(who))
		for spelling, ids := range who {
			to[spelling] = sameNameCustomers
			if len(ids) == 1 {
				for id := range ids {
					to[spelling] = customerRef(id)
				}
			}
		}
		text = ai.ReplaceNames(text, to)
	}
	text = truncateName(text, maxNameRunes)
	s.cache[raw] = text
	return text, nil
}

func truncateName(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	runes := []rune(text)
	return string(runes[:limit]) + "…"
}
