package storeai

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// 记忆里不留顾客姓名和手机号（工单 #602 真实数据实测）：发给模型的顾客姓名会换成代号，但模型回复里的代号在工具参数和夜间整理的回复里
// 都换回了真名；员工自己的话外发前也换代号（#726），但模型回复还原后仍可能写回真名或打了码的手机号。所以模型写进记忆的内容（记忆工具写的、夜间整理写的）
// 落库前在这里统一处理：顾客姓名和别名换成顾客编号，打了码的手机号、手机尾号删掉。人在后台写的不动。

// maskedPhoneText 匹配打了码的手机号（138****5678，星号全角半角都算）和「尾号 5678」「后四位 5678」这类手机尾号的写法。
var maskedPhoneText = regexp.MustCompile(`1[3-9][0-9][*＊]{4}[0-9]{4}|(?:手机)?(?:尾号|后四位)\s*[:：]?\s*[0-9]{4}`)

// droppedPhoneText 是删掉手机号的地方留下的字。
const droppedPhoneText = "（手机号不记）"

// sameNameCustomers 是几位顾客同名、认不出是哪位时换上的字。
const sameNameCustomers = "某位顾客"

// customerRef 是记忆里指一位顾客的写法：编号。
func customerRef(id uuid.UUID) string { return "顾客（" + id.String() + "）" }

// scrubCustomers 把记忆内容里本店顾客的姓名和别名（至少两个字，按去标识的整词规则出现；和本店员工姓名、别名相同的不算）换成顾客编号，
// 几位顾客同名的换成「某位顾客」，再删掉打了码的手机号和手机尾号。完整手机号由 checkMemoryContent 拒绝，这里不管。
func scrubCustomers(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, content string) (string, error) {
	staff, err := q.ListStaffNames(ctx, storeID)
	if err != nil {
		return "", err
	}
	isStaff := make(map[string]bool, len(staff))
	for _, name := range staff {
		isStaff[strings.ToLower(strings.TrimSpace(name))] = true
	}
	who := map[string]map[uuid.UUID]bool{}
	add := func(spelling string, id uuid.UUID) {
		spelling = strings.TrimSpace(spelling)
		if isStaff[strings.ToLower(spelling)] || !ai.NameInText(content, spelling) {
			return
		}
		if who[spelling] == nil {
			who[spelling] = map[uuid.UUID]bool{}
		}
		who[spelling][id] = true
	}
	named, err := q.ListCustomersNamedInText(ctx, dbgen.ListCustomersNamedInTextParams{StoreID: storeID, Body: content})
	if err != nil {
		return "", err
	}
	for _, row := range named {
		if row.Name != nil {
			add(*row.Name, row.ID)
		}
	}
	aliased, err := q.ListCustomersAliasedInText(ctx, dbgen.ListCustomersAliasedInTextParams{StoreID: storeID, Body: content})
	if err != nil {
		return "", err
	}
	for _, row := range aliased {
		add(row.Alias, row.CustomerID)
	}
	to := make(map[string]string, len(who))
	for spelling, ids := range who {
		to[spelling] = sameNameCustomers
		if len(ids) == 1 {
			for id := range ids {
				to[spelling] = customerRef(id)
			}
		}
	}
	return maskedPhoneText.ReplaceAllString(ai.ReplaceNames(content, to), droppedPhoneText), nil
}

// scrubInboxMemory 把收件箱里模型写过的现有记忆（notes/、progress/、topics/、core.md、reported.md，人在后台写的除外）按 scrubCustomers 处理，
// 改过的写回（来源记整理）；夜间整理每晚做一次，清掉修这个问题之前就留在记忆里的姓名和手机尾号。返回改了几份。调用方已锁住收件箱行。
func scrubInboxMemory(ctx context.Context, q *dbgen.Queries, now time.Time, storeID, inboxID uuid.UUID, by MemoryChange) (int, error) {
	rows, err := q.ListRecallMemoryFiles(ctx, inboxID)
	if err != nil {
		return 0, err
	}
	files := make([]memoryEntry, 0, len(rows)+2)
	for _, row := range rows {
		files = append(files, memoryEntry{Path: row.Path, Kind: stringValue(row.Kind), Source: row.Source, Durable: row.Durable, Content: row.Content})
	}
	for _, path := range []string{coreMemoryPath, "reported.md"} {
		file, err := q.GetMemoryFile(ctx, dbgen.GetMemoryFileParams{InboxID: inboxID, Path: path})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return 0, err
		}
		files = append(files, memoryEntry{Path: file.Path, Kind: stringValue(file.Kind), Source: file.Source, Durable: file.Durable, Content: file.Content})
	}
	changed := 0
	for _, file := range files {
		if file.Source == SourceManual {
			continue
		}
		clean, err := scrubCustomers(ctx, q, storeID, file.Content)
		if err != nil {
			return changed, err
		}
		if clean == file.Content {
			continue
		}
		meta := MemoryMeta{Kind: file.Kind, Source: file.Source, Durable: file.Durable}
		if err := StoreWriteMemory(ctx, q, now, storeID, inboxID, WriterScrub, file.Path, clean, meta, by); err != nil {
			return changed, err
		}
		changed++
	}
	return changed, nil
}
