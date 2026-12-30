package customers

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// IdentifyCustomerInput 是给未识别顾客补手机号的参数。
type IdentifyCustomerInput struct {
	ID    uuid.UUID `json:"id" doc:"未识别顾客"`
	Phone string    `json:"phone"`
	Name  *string   `json:"name,omitempty" maxLength:"100" doc:"怎么称呼；归入已有顾客时不用"`
	// ExistingID 是员工核对过姓名、确认要归入的那位；不填表示这个号码应当没有档案。
	ExistingID *uuid.UUID `json:"existing_id,omitempty" doc:"号码已有档案时，核对后要归入的顾客"`
}

// UnidentifiedOrdersInput 是未识别顾客已结单的筛选和翻页参数。
type UnidentifiedOrdersInput struct {
	ResponsibleStaffID *uuid.UUID `json:"responsible_staff_id,omitempty"`
	Limit              int32      `json:"limit,omitempty" minimum:"0" maximum:"100"`
	Offset             int32      `json:"offset,omitempty" minimum:"0"`
}

// UnidentifiedOrder 是未识别顾客的一张已结单。
type UnidentifiedOrder struct {
	OrderID      uuid.UUID    `json:"order_id"`
	CustomerID   uuid.UUID    `json:"customer_id"`
	BusinessDate string       `json:"business_date" format:"date"`
	OpenedAt     time.Time    `json:"opened_at"`
	Gender       string       `json:"gender" enum:"male,female"`
	Items        []string     `json:"items" doc:"项目名，按加入顺序"`
	Staff        []string     `json:"staff" doc:"做的人，按岗位顺序"`
	Amount       money.Amount `json:"amount" doc:"项目实收，不扣售后退款"`
	Groupbuy     bool         `json:"groupbuy" doc:"这张单用了团购券"`
}

// UnidentifiedOrderList 是一页未识别顾客的单和总单数。
type UnidentifiedOrderList struct {
	Items []UnidentifiedOrder `json:"items"`
	Total int64               `json:"total"`
}

func registerUnidentified(r *ops.Registry) {
	// 这两个操作只供界面：AI 已有 add_customer_phone、merge_customers 和报表数据，不再多给重复的工具。
	ops.Register(r, ops.Operation[IdentifyCustomerInput, Customer]{
		Name: "identify_customer", Summary: "给未识别顾客补手机号：新号码留在原档案，已有档案的号码归入那位顾客", Kind: ops.Write,
		Permission: perm.CustomerEdit, AlsoRequires: []ops.Permission{perm.CustomerView}, AI: ops.AINone,
		Compaction: ops.CompactionMeta{Entity: "customer"},
		Handle:     identifyCustomer,
	})
	ops.Register(r, ops.Operation[UnidentifiedOrdersInput, UnidentifiedOrderList]{
		Name: "list_unidentified_orders", Summary: "按单列出未识别顾客的已结单", Kind: ops.Read,
		Permission: perm.CustomerView, AI: ops.AINone, Handle: listUnidentifiedOrders,
	})
}

func identifyCustomer(ctx context.Context, env ops.Env, in *IdentifyCustomerInput) (*Customer, error) {
	if in.ExistingID == nil {
		return setPhone(ctx, env, "identify_customer", &CustomerPhoneInput{ID: in.ID, Phone: in.Phone}, true, func(row *dbgen.Customer) {
			if in.Name != nil && *in.Name != "" {
				row.Name = in.Name
			}
		})
	}
	pair := &MergeCustomersInput{KeepID: *in.ExistingID, MergedID: in.ID}
	if err := checkMergeIDs(pair); err != nil {
		return nil, err
	}
	phone, err := normalizePhone(&in.Phone)
	if err != nil {
		return nil, err
	}
	// 完整手机号是强线索（ADR-0010），所以不要求合并权限；但只能把没有手机号的那位并进号码的主人。
	items, err := change(ctx, env, "identify_customer", byIDs(pair.MergedID, pair.KeepID), func(rows []dbgen.Customer) error {
		merged, keep := &rows[0], &rows[1]
		if merged.Phone != nil {
			return ops.Rule("该顾客已有手机号，修改请找有权限的人")
		}
		if keep.Phone == nil || *keep.Phone != *phone {
			return ops.Rule("手机号和要归入的顾客对不上，请重新核对")
		}
		if err := checkMergeAliases(ctx, env, pair); err != nil {
			return err
		}
		return absorb(ctx, env, merged, keep)
	})
	if err != nil {
		return nil, err
	}
	return items[1], nil
}

func listUnidentifiedOrders(ctx context.Context, env ops.Env, in *UnidentifiedOrdersInput) (*UnidentifiedOrderList, error) {
	self, err := viewScope(env.Caller)
	if err != nil {
		return nil, err
	}
	limit := in.Limit
	if limit == 0 {
		limit = 50
	}
	total, err := env.Q.CountUnidentifiedOrders(ctx, dbgen.CountUnidentifiedOrdersParams{StoreID: env.Caller.StoreID, ResponsibleStaffID: in.ResponsibleStaffID, SelfID: self})
	if err != nil {
		return nil, err
	}
	rows, err := env.Q.ListUnidentifiedOrders(ctx, dbgen.ListUnidentifiedOrdersParams{StoreID: env.Caller.StoreID, ResponsibleStaffID: in.ResponsibleStaffID, SelfID: self, RowLimit: limit, RowOffset: in.Offset})
	if err != nil {
		return nil, err
	}
	out := &UnidentifiedOrderList{Items: make([]UnidentifiedOrder, len(rows)), Total: total}
	for i, row := range rows {
		amount, err := moneyFromText(row.Amount)
		if err != nil {
			return nil, err
		}
		out.Items[i] = UnidentifiedOrder{
			OrderID: row.ID, CustomerID: row.CustomerID, BusinessDate: row.BusinessDate.Time.Format(settings.DateLayout), OpenedAt: row.OpenedAt.Time,
			Gender: row.Gender, Items: row.ItemNames, Staff: row.StaffNames, Amount: amount, Groupbuy: row.Groupbuy,
		}
	}
	return out, nil
}
