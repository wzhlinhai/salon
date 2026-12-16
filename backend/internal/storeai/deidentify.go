package storeai

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// customerCodeBook 是 ai.CodeBook 的数据库实现（工单 #491）：一个后台会话（sessionID）或一个员工对话（conversationID）里，
// 顾客编号到代号的账本，存在 ai_customer_codes。只落编号和代号，姓名每次从顾客档案读，所以账本里没有真名。
type customerCodeBook struct {
	tx             func(context.Context, func(*dbgen.Queries) error) error
	tenantID       uuid.UUID
	storeID        uuid.UUID
	sessionID      *uuid.UUID
	conversationID *uuid.UUID
}

// Resolve 给 ids 里和姓名出现在 text 里、还没有代号的本店顾客依次分配下一个代号（先编号后姓名），返回账本里的全部代号和顾客当前的姓名。
// 按姓名找是为了抓到没有编号的人名（记忆、备注、模型自己写的话里的名字）；同名的、名字是常用词的顾客也一并换掉，换回去时还原，人看到的不变。
// 同一归属的分配用咨询锁串行；一位顾客的代号分出去就不再变，所以同一对话的各轮、同一会话的各次运行里它始终是同一个。
func (b customerCodeBook) Resolve(ctx context.Context, ids []uuid.UUID, text string) ([]ai.CustomerCode, error) {
	var out []ai.CustomerCode
	err := b.tx(ctx, func(q *dbgen.Queries) error {
		owner := b.ownerID()
		if err := q.LockAICustomerCodes(ctx, owner); err != nil {
			return err
		}
		rows, err := q.ListAICustomerCodes(ctx, dbgen.ListAICustomerCodesParams{
			StoreID: b.storeID, SessionID: b.sessionID, ConversationID: b.conversationID,
		})
		if err != nil {
			return err
		}
		have := make(map[uuid.UUID]bool, len(rows))
		for _, row := range rows {
			have[row.CustomerID] = true
		}
		var missing []uuid.UUID
		for _, id := range ids {
			if !have[id] {
				have[id] = true
				missing = append(missing, id)
			}
		}
		staff, err := loadStaffNameSet(ctx, q, b.storeID)
		if err != nil {
			return err
		}
		mentioned, err := findCustomersMentionedInText(ctx, q, b.storeID, text, staff, have)
		if err != nil {
			return err
		}
		missing = append(missing, mentioned...)
		known := make([]uuid.UUID, 0, len(rows)+len(missing))
		for _, row := range rows {
			known = append(known, row.CustomerID)
		}
		names, err := loadCustomerNamesByIDs(ctx, q, b.storeID, append(known, missing...))
		if err != nil {
			return err
		}
		for _, id := range missing {
			if _, isCustomer := names[id]; !isCustomer {
				continue
			}
			code := ai.CustomerCodeFor(len(rows) + 1)
			if err := q.InsertAICustomerCode(ctx, dbgen.InsertAICustomerCodeParams{
				TenantID: b.tenantID, StoreID: b.storeID, SessionID: b.sessionID, ConversationID: b.conversationID,
				CustomerID: id, Code: code,
			}); err != nil {
				return err
			}
			rows = append(rows, dbgen.ListAICustomerCodesRow{CustomerID: id, Code: code})
		}
		customerIDs := make([]uuid.UUID, 0, len(names))
		for id := range names {
			customerIDs = append(customerIDs, id)
		}
		aliases, err := loadCustomerAliasesByIDs(ctx, q, b.storeID, customerIDs, staff)
		if err != nil {
			return err
		}
		out = make([]ai.CustomerCode, 0, len(rows))
		for _, row := range rows {
			out = append(out, ai.CustomerCode{ID: row.CustomerID, Code: row.Code, Name: names[row.CustomerID], Aliases: aliases[row.CustomerID]})
		}
		return nil
	})
	return out, err
}

// loadStaffNameSet 是本店员工姓名和别名（小写、去首尾空白）的集合：员工名放行优先，顾客别名和它们相同时不进代号字典。
func loadStaffNameSet(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID) (map[string]bool, error) {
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

// findCustomersMentionedInText 找出 text 中按姓名或别名提到的、尚未在 have 中的本店顾客编号，并记入 have。
func findCustomersMentionedInText(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, text string, staff map[string]bool, have map[uuid.UUID]bool) ([]uuid.UUID, error) {
	var found []uuid.UUID
	named, err := q.ListCustomersNamedInText(ctx, dbgen.ListCustomersNamedInTextParams{StoreID: storeID, Body: text})
	if err != nil {
		return nil, err
	}
	for _, row := range named {
		// SQL 的子串匹配只是粗筛；整词和 UUID 的规则在 ai.NameInText，和替换共用。
		if !have[row.ID] && row.Name != nil && ai.NameInText(text, *row.Name) {
			have[row.ID] = true
			found = append(found, row.ID)
		}
	}
	aliased, err := q.ListCustomersAliasedInText(ctx, dbgen.ListCustomersAliasedInTextParams{StoreID: storeID, Body: text})
	if err != nil {
		return nil, err
	}
	for _, row := range aliased {
		if !have[row.CustomerID] && !staff[strings.ToLower(strings.TrimSpace(row.Alias))] && ai.NameInText(text, row.Alias) {
			have[row.CustomerID] = true
			found = append(found, row.CustomerID)
		}
	}
	return found, nil
}

// loadCustomerNamesByIDs 读这些编号里本店顾客的姓名；没有姓名的顾客姓名为空串，不是顾客的编号不在结果里。
func loadCustomerNamesByIDs(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]string, error) {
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

// loadCustomerAliasesByIDs 读这些顾客的别名；和本店员工姓名或别名相同的（不分大小写）跳过。
func loadCustomerAliasesByIDs(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, ids []uuid.UUID, staff map[string]bool) (map[uuid.UUID][]string, error) {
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

// StaffNames 实现 ai.StaffNameBook：本店全部员工的姓名和别名（含已停用），自由文本人名识别对它们放行。
func (b customerCodeBook) StaffNames(ctx context.Context) ([]string, error) {
	var names []string
	err := b.tx(ctx, func(q *dbgen.Queries) error {
		var err error
		names, err = q.ListStaffNames(ctx, b.storeID)
		return err
	})
	return names, err
}

func (b customerCodeBook) ownerID() uuid.UUID {
	if b.conversationID != nil {
		return *b.conversationID
	}
	return *b.sessionID
}

// deidentify 把发往外部模型的模型包上去标识（ai.Deidentify）：代号账本归属这次运行的会话，员工对话事件则归属那个对话。
// 取模型的地方都经它：主模型、分类器、记忆、子运行、核对、压缩用的都是它包出来的模型。exempt 是原样发的消息（员工自己说的话）。
// 没有归属可挂（既不是员工对话也没有会话）时返回一个每次调用都报错的模型：不知道代号记在哪，就不发请求。
func (r *Runner) deidentify(model ai.Model, in RunInput, exempt func(ai.Message) bool) ai.Model {
	if model == nil {
		return nil
	}
	book := customerCodeBook{tx: in.Tx, tenantID: in.TenantID, storeID: in.StoreID}
	switch {
	case len(in.Events) > 0 && in.Events[0].SubjectKind != nil && *in.Events[0].SubjectKind == SubjectAIConversation && in.Events[0].SubjectID != nil:
		id := *in.Events[0].SubjectID
		book.conversationID = &id
	case in.Session.ID != uuid.Nil:
		id := in.Session.ID
		book.sessionID = &id
	default:
		return refusingModel{}
	}
	return ai.Deidentify(model, book, exempt)
}

// refusingModel 是没有去标识归属时用的模型：每次调用都报错，不把任何东西发出去。
type refusingModel struct{}

var errNoDeidentifyOwner = errors.New("storeai: 没有去标识归属，不发请求")

func (refusingModel) Chat(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
	return ai.Message{}, errNoDeidentifyOwner
}

// employeeWords 返回「员工自己说的话」的判断：员工对话历史里员工发的 user 消息原样发给模型（工单 #491 第 5 条），
// 系统转来的草稿结果说明、摘要和召回的记忆不算。按正文匹配，所以别的 user 消息即使正文相同也只是原样发，不会多泄露什么。
func employeeWords(history []ai.Message) func(ai.Message) bool {
	words := map[string]bool{}
	for _, message := range history {
		if message.Role == ai.RoleUser && !strings.HasPrefix(message.Content, aiconversations.EventPrefix) && !strings.HasPrefix(message.Content, aiconversations.PagePrefix) && !strings.HasPrefix(message.Content, ai.SummaryPrefix) {
			words[message.Content] = true
		}
	}
	return func(message ai.Message) bool { return message.Role == ai.RoleUser && words[message.Content] }
}
