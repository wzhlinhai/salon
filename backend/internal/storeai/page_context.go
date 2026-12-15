package storeai

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/customers"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/privacy"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 页面上下文的对象种类。
const (
	PageCustomer    = "customer"
	PageOrder       = "order"
	PageAppointment = "appointment"
)

const (
	// maxPageName 是页面上下文里顾客姓名最长几个字，再长就只写编号。
	maxPageName = 40
	// maxPageContextRunes 是存进 ai_conversation_messages.page_context 的最大字数（匹配数据库 CHECK <= 500）。
	maxPageContextRunes = 500
	maxPageFieldRunes   = 36
	maxPageVisitHistory = 2
)

// PageContext 是员工说这句话时页面的焦点（工单 #616，ADR-0020）：在哪一页、看着哪位顾客、哪张单、哪个预约、选的哪一天。
// 它只是提示：后端按编号重新查、按调用者权限过滤，查不到或没权限的对象不带，也不改变任何权限。
type PageContext struct {
	Page string     `json:"page,omitempty" pattern:"^[\\p{Han}A-Za-z0-9·]{1,20}$" doc:"员工所在页面的中文名，例如「顾客档案」「收银台」「预约看板」"`
	Kind string     `json:"kind,omitempty" enum:"customer,order,appointment" doc:"页面正在看的对象种类；和 id 一起给"`
	ID   *uuid.UUID `json:"id,omitempty" doc:"页面正在看的对象编号；后端按调用者权限重新查，查不到或没权限就不带"`
	Date string     `json:"date,omitempty" format:"date" doc:"页面选中的日期（YYYY-MM-DD），例如预约看板正在看的那天"`
}

// renderPageContext 把页面上下文渲染成存在员工这句话上的一行（不含 aiconversations.PagePrefix）；什么都没有时返回 nil。
// 顾客写姓名、编号和紧凑去标识快照（姓名交给模型前照常换成代号，编号让 fill_order 这类工具直接填，绝不带手机号）；
// 单和预约只写编号，模型要细节自己查，查看它们要的权限按对应的读操作（get_order、get_appointment）算。
func renderPageContext(ctx context.Context, env ops.Env, r *ops.Registry, in *PageContext) (*string, error) {
	if in == nil {
		return nil, nil
	}
	var headParts []string
	if page := strings.TrimSpace(in.Page); page != "" {
		headParts = append(headParts, "页面："+page)
	}
	var datePart string
	if in.Date != "" {
		datePart = "选中的日期：" + in.Date
	}

	var focus string
	var snapshotParts []string
	if in.ID != nil {
		var err error
		focus, snapshotParts, err = pageFocus(ctx, env, r, in.Kind, *in.ID)
		if err != nil {
			return nil, err
		}
		if focus != "" {
			headParts = append(headParts, focus)
		}
	}
	if datePart != "" {
		headParts = append(headParts, datePart)
	}
	if len(headParts) == 0 {
		return nil, nil
	}
	line := strings.Join(headParts, "；")
	// 在 500 字预算内按优先级追加聚焦顾客快照：绝不截断顾客姓名、编号或日期。
	if len(snapshotParts) > 0 {
		line = appendWithinRuneCap(line, snapshotParts, maxPageContextRunes)
	}
	return &line, nil
}

// pageFocus 按调用者权限查页面正在看的对象；不在本店、看不到、已合并的顾客，或没有查看权限时返回空串。
func pageFocus(ctx context.Context, env ops.Env, r *ops.Registry, kind string, id uuid.UUID) (string, []string, error) {
	store := env.Caller.StoreID
	switch kind {
	case PageCustomer:
		rows, err := env.Q.GetCustomers(ctx, dbgen.GetCustomersParams{StoreID: store, Ids: []uuid.UUID{id}})
		if err != nil {
			return "", nil, err
		}
		if len(rows) == 0 || rows[0].MergedInto != nil || !customers.CanView(env.Caller, rows[0]) {
			return "", nil, nil
		}
		row := rows[0]
		name := "未留名"
		if row.Name != nil && strings.TrimSpace(*row.Name) != "" {
			name = strings.TrimSpace(*row.Name)
		}
		// 姓名没有长度上限，存进消息的这一行有（≤500 字）。过长的不写名字只写编号：
		// 去标识只认完整的姓名，截一半的名字换不成代号，会原样发给模型。
		base := "正在看的顾客：" + name + "（顾客编号 " + id.String() + "）"
		if utf8.RuneCountInString(name) > maxPageName {
			base = "正在看的顾客：顾客编号 " + id.String()
		}
		snapshot, err := buildCustomerPageSnapshot(ctx, env, row)
		if err != nil {
			return "", nil, err
		}
		return base, snapshot, nil
	case PageOrder:
		if r.Authorize(env.Caller, "get_order") != nil {
			return "", nil, nil
		}
		if _, err := env.Q.GetOrder(ctx, dbgen.GetOrderParams{StoreID: store, ID: id}); err != nil {
			return "", nil, ignoreNoRows(err)
		}
		return "正在看的单：单据编号 " + id.String(), nil, nil
	case PageAppointment:
		if r.Authorize(env.Caller, "get_appointment") != nil {
			return "", nil, nil
		}
		row, err := env.Q.GetAppointment(ctx, dbgen.GetAppointmentParams{StoreID: store, ID: id})
		if err != nil {
			return "", nil, ignoreNoRows(err)
		}
		// 和 get_appointment 一样：预约权限只到本人的，别人的预约当作查不到。
		if _, self := env.Caller.ScopeFilter(perm.BookingManage); self != nil && row.StaffID != *self {
			return "", nil, nil
		}
		return "正在看的预约：预约编号 " + id.String(), nil, nil
	}
	return "", nil, nil
}

// buildCustomerPageSnapshot 为正在查看的顾客构造紧凑、去标识的档案摘要（按安全提醒 → 档案偏好 → 有效卡 → 近 2 次服务排序）；
// 严格遵守调用者门店隔离与零手机号原则（绝不读取 Phone 列，并剥离自由文本中的手机号）。
func buildCustomerPageSnapshot(ctx context.Context, env ops.Env, row dbgen.Customer) ([]string, error) {
	store := env.Caller.StoreID
	var parts []string

	// 1. 安全提醒（如过敏、头皮敏感、近期烫染）：最高优先级。
	labels, err := env.Q.ListCustomerViewSafetyLabels(ctx, []uuid.UUID{row.ID})
	if err != nil {
		return nil, err
	}
	var safetyItems []string
	for _, l := range labels {
		if l.StoreID != store {
			continue
		}
		item := safetyLabelText(l.Kind)
		if l.Note != nil {
			if note := sanitizePageField(*l.Note, 24); note != "" {
				item += "(" + note + ")"
			}
		}
		safetyItems = append(safetyItems, item)
	}
	if len(safetyItems) > 0 {
		parts = append(parts, "安全提醒："+strings.Join(safetyItems, "、"))
	}

	// 2. 发质、喜好、忌讳（已去除手机号与控制字符）。
	if row.HairTexture != nil {
		if v := sanitizePageField(*row.HairTexture, 24); v != "" {
			parts = append(parts, "发质："+v)
		}
	}
	if row.Preferences != nil {
		if v := sanitizePageField(*row.Preferences, maxPageFieldRunes); v != "" {
			parts = append(parts, "偏好："+v)
		}
	}
	if row.Dislikes != nil {
		if v := sanitizePageField(*row.Dislikes, maxPageFieldRunes); v != "" {
			parts = append(parts, "忌讳："+v)
		}
	}

	// 3. 有效卡摘要（本店发行、未退、未过期）：卡数、储值余额、剩余次数。
	cardSummary, err := buildCustomerCardSummary(ctx, env, store, row.ID)
	if err != nil {
		return nil, err
	}
	if cardSummary != "" {
		parts = append(parts, cardSummary)
	}

	// 4. 最近 2 次已结服务及配方/效果记录。
	visitSummary, err := buildCustomerRecentVisits(ctx, env, store, row.ID)
	if err != nil {
		return nil, err
	}
	if visitSummary != "" {
		parts = append(parts, visitSummary)
	}

	return parts, nil
}

func buildCustomerCardSummary(ctx context.Context, env ops.Env, store, customerID uuid.UUID) (string, error) {
	cards, err := env.Q.ListCustomerCards(ctx, dbgen.ListCustomerCardsParams{StoreID: store, CustomerID: customerID})
	if err != nil {
		return "", err
	}
	if len(cards) == 0 {
		return "", nil
	}
	today := settings.Date(env.Now)
	if day, err := settings.BusinessDate(ctx, env.Q, store, env.Now); err == nil {
		today = day
	}
	var activeIDs []uuid.UUID
	var totalBalance money.Amount
	for _, c := range cards {
		if c.Card.Status != "active" {
			continue
		}
		if c.Card.ExpiresOn.Valid && c.Card.ExpiresOn.Time.Before(today) {
			continue
		}
		activeIDs = append(activeIDs, c.Card.ID)
		if sum, addErr := totalBalance.Add(c.PrincipalAfter); addErr == nil {
			totalBalance = sum
		}
		if sum, addErr := totalBalance.Add(c.BonusAfter); addErr == nil {
			totalBalance = sum
		}
	}
	if len(activeIDs) == 0 {
		return "", nil
	}
	counts, err := env.Q.RemainingCounts(ctx, activeIDs)
	if err != nil {
		return "", err
	}
	var remaining int64
	for _, row := range counts {
		remaining += int64(row.PaidAfter) + int64(row.GiftAfter)
	}
	var details []string
	if totalBalance.Cmp(money.Amount{}) > 0 {
		details = append(details, "余额¥"+totalBalance.Format())
	}
	if remaining > 0 {
		details = append(details, fmt.Sprintf("余次%d次", remaining))
	}
	if len(details) == 0 {
		return fmt.Sprintf("有效卡：%d张", len(activeIDs)), nil
	}
	return fmt.Sprintf("有效卡：%d张(%s)", len(activeIDs), strings.Join(details, "，")), nil
}

func buildCustomerRecentVisits(ctx context.Context, env ops.Env, store, customerID uuid.UUID) (string, error) {
	history, err := env.Q.ListServiceHistory(ctx, dbgen.ListServiceHistoryParams{
		StoreID: store, CustomerID: customerID, RowLimit: maxPageVisitHistory, RowOffset: 0,
	})
	if err != nil {
		return "", err
	}
	if len(history) == 0 {
		return "", nil
	}
	itemIDs := make([]uuid.UUID, len(history))
	for i, h := range history {
		itemIDs[i] = h.OrderItemID
	}
	records, err := env.Q.ListServiceRecordsByItems(ctx, dbgen.ListServiceRecordsByItemsParams{
		TenantID: env.Caller.TenantID, ItemIds: itemIDs,
	})
	if err != nil {
		return "", err
	}
	byItem := make(map[uuid.UUID]dbgen.ServiceRecord, len(records))
	for _, rec := range records {
		if rec.StoreID == store {
			byItem[rec.OrderItemID] = rec
		}
	}
	visits := make([]string, 0, len(history))
	for _, h := range history {
		entry := sanitizePageField(h.ItemName, 20)
		if h.BusinessDate.Valid {
			entry = h.BusinessDate.Time.Format(time.DateOnly) + " " + entry
		}
		if rec, ok := byItem[h.OrderItemID]; ok {
			if rec.Formula != nil {
				if f := sanitizePageField(*rec.Formula, 28); f != "" {
					entry += "(配方:" + f + ")"
				}
			} else if rec.Result != nil {
				if r := sanitizePageField(*rec.Result, 24); r != "" {
					entry += "(效果:" + r + ")"
				}
			}
		}
		visits = append(visits, entry)
	}
	if len(visits) == 0 {
		return "", nil
	}
	return "近次服务：" + strings.Join(visits, "、"), nil
}

func safetyLabelText(kind string) string {
	switch kind {
	case "allergy":
		return "过敏"
	case "scalp_sensitive":
		return "头皮敏感"
	case "recent_chemical":
		return "近期烫染"
	default:
		return kind
	}
}

// sanitizePageField 清理页面上下文里的自由文本：去掉换行与控制字符、剥离完整及打码手机号并限长。
func sanitizePageField(raw string, limit int) string {
	clean := privacy.ReplacePhones(raw, maskedPhone)
	clean = maskedPhoneText.ReplaceAllString(clean, maskedPhone)
	var b strings.Builder
	prevSpace := false
	for _, r := range clean {
		if r == '\n' || r == '\r' || r == '\t' || unicode.IsControl(r) {
			if !prevSpace {
				b.WriteRune(' ')
				prevSpace = true
			}
			continue
		}
		if unicode.IsSpace(r) {
			if !prevSpace {
				b.WriteRune(' ')
				prevSpace = true
			}
			continue
		}
		prevSpace = false
		b.WriteRune(r)
	}
	return truncateRunes(strings.TrimSpace(b.String()), limit)
}

func appendWithinRuneCap(base string, extras []string, capRunes int) string {
	used := utf8.RuneCountInString(base)
	if used >= capRunes {
		return base
	}
	var b strings.Builder
	b.WriteString(base)
	for _, part := range extras {
		if part == "" {
			continue
		}
		need := 1 + utf8.RuneCountInString(part) // 「；」+ part
		if used+need <= capRunes {
			b.WriteString("；")
			b.WriteString(part)
			used += need
			continue
		}
		remain := capRunes - used - 1
		if remain >= 12 {
			b.WriteString("；")
			b.WriteString(truncateRunes(part, remain-1))
			b.WriteString("…")
		}
		break
	}
	return b.String()
}

func ignoreNoRows(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}
