package storeai

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/customers"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

// 页面上下文的对象种类。
const (
	PageCustomer    = "customer"
	PageOrder       = "order"
	PageAppointment = "appointment"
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
// 顾客写姓名和编号（姓名交给模型前照常换成代号，编号让 fill_order 这类工具直接填）；单和预约只写编号，模型要细节自己查，
// 查看它们要的权限按对应的读操作（get_order、get_appointment）算。
func renderPageContext(ctx context.Context, env ops.Env, r *ops.Registry, in *PageContext) (*string, error) {
	if in == nil {
		return nil, nil
	}
	var parts []string
	if page := strings.TrimSpace(in.Page); page != "" {
		parts = append(parts, "页面："+page)
	}
	if in.ID != nil {
		focus, err := pageFocus(ctx, env, r, in.Kind, *in.ID)
		if err != nil {
			return nil, err
		}
		if focus != "" {
			parts = append(parts, focus)
		}
	}
	if in.Date != "" {
		parts = append(parts, "选中的日期："+in.Date)
	}
	if len(parts) == 0 {
		return nil, nil
	}
	line := strings.Join(parts, "；")
	return &line, nil
}

// maxPageName 是页面上下文里顾客姓名最长几个字，再长就只写编号。
const maxPageName = 40

// pageFocus 按调用者权限查页面正在看的对象；不在本店、看不到、已合并的顾客，或没有查看权限时返回空串。
func pageFocus(ctx context.Context, env ops.Env, r *ops.Registry, kind string, id uuid.UUID) (string, error) {
	store := env.Caller.StoreID
	switch kind {
	case PageCustomer:
		rows, err := env.Q.GetCustomers(ctx, dbgen.GetCustomersParams{StoreID: store, Ids: []uuid.UUID{id}})
		if err != nil {
			return "", err
		}
		if len(rows) == 0 || rows[0].MergedInto != nil || !customers.CanView(env.Caller, rows[0]) {
			return "", nil
		}
		name := "未留名"
		if rows[0].Name != nil && strings.TrimSpace(*rows[0].Name) != "" {
			name = strings.TrimSpace(*rows[0].Name)
		}
		// 姓名没有长度上限，存进消息的这一行有（≤500 字）。过长的不写名字只写编号：
		// 去标识只认完整的姓名，截一半的名字换不成代号，会原样发给模型。
		if utf8.RuneCountInString(name) > maxPageName {
			return "正在看的顾客：顾客编号 " + id.String(), nil
		}
		return "正在看的顾客：" + name + "（顾客编号 " + id.String() + "）", nil
	case PageOrder:
		if r.Authorize(env.Caller, "get_order") != nil {
			return "", nil
		}
		if _, err := env.Q.GetOrder(ctx, dbgen.GetOrderParams{StoreID: store, ID: id}); err != nil {
			return "", ignoreNoRows(err)
		}
		return "正在看的单：单据编号 " + id.String(), nil
	case PageAppointment:
		if r.Authorize(env.Caller, "get_appointment") != nil {
			return "", nil
		}
		row, err := env.Q.GetAppointment(ctx, dbgen.GetAppointmentParams{StoreID: store, ID: id})
		if err != nil {
			return "", ignoreNoRows(err)
		}
		// 和 get_appointment 一样：预约权限只到本人的，别人的预约当作查不到。
		if _, self := env.Caller.ScopeFilter(perm.BookingManage); self != nil && row.StaffID != *self {
			return "", nil
		}
		return "正在看的预约：预约编号 " + id.String(), nil
	}
	return "", nil
}

func ignoreNoRows(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}
