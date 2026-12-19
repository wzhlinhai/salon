// Package orders 管理开单、项目行和挂单。
package orders

import (
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

// Order 是单据视图，只引用顾客 ID，不包含顾客姓名或手机号。
type Order struct {
	Void             *OrderVoid         `json:"void"`
	CheckoutID       *uuid.UUID         `json:"checkout_id" nullable:"true"`
	Actions          *OrderActions      `json:"actions,omitempty" doc:"当前调用者现在能在这张单上做的修改类动作，由后端按权限、时间窗口、封账与售后状态计算；只附在单据读取结果上"`
	Payments         []OrderPayment     `json:"payments"`
	Groupbuy         []OrderGroupbuy    `json:"groupbuy"`
	ID               uuid.UUID          `json:"id"`
	CustomerID       uuid.UUID          `json:"customer_id"`
	Gender           string             `json:"gender" enum:"male,female"`
	Designated       bool               `json:"designated"`
	Status           string             `json:"status" enum:"open,merged,paid,voided"`
	MergedInto       *uuid.UUID         `json:"merged_into" nullable:"true"`
	BusinessDate     string             `json:"business_date" format:"date"`
	Backfill         bool               `json:"backfill" doc:"断网后用纸单补录的单，营业日是纸单上的日期"`
	OpenedBy         uuid.UUID          `json:"opened_by"`
	OpenedAt         time.Time          `json:"opened_at"`
	Items            []OrderItem        `json:"items"`
	StaffChanges     []OrderStaffChange `json:"staff_changes" doc:"已结账单的改人历史"`
	BookingConflicts []BookingConflict  `json:"booking_conflicts"`
	Discount         string             `json:"discount"`
	Net              string             `json:"net"`
	Receivable       string             `json:"receivable"`
}

// OrderActions 是调用者现在能在一张单上做的修改类动作。它只是界面提示，写操作仍会在事务里重新判定。
type OrderActions struct {
	AddItem     bool `json:"add_item" doc:"能向这张挂单加项目"`
	Edit        bool `json:"edit" doc:"能去掉、恢复项目行或更换岗位员工"`
	Reprice     bool `json:"reprice" doc:"能改项目行价格"`
	ChangeStaff bool `json:"change_staff" doc:"能更换已结账单的项目岗位员工"`
	Void        bool `json:"void" doc:"能撤这张单"`
}

// OrderStaffChange 是一次已结账单改人，保留项目行和改前改后的岗位员工。
type OrderStaffChange struct {
	ID          uuid.UUID              `json:"id"`
	At          time.Time              `json:"at"`
	By          uuid.UUID              `json:"by" doc:"操作人"`
	OrderItemID uuid.UUID              `json:"order_item_id"`
	Before      []OrderStaffChangeSlot `json:"before" doc:"改前各岗位员工，空岗位的员工为 null"`
	After       []OrderStaffChangeSlot `json:"after" doc:"改后各岗位员工，空岗位的员工为 null"`
}

// OrderStaffChangeSlot 是改人历史里一个岗位的员工，空岗位的 StaffID 为 null。
type OrderStaffChangeSlot struct {
	Slot    int16      `json:"slot"`
	StaffID *uuid.UUID `json:"staff_id" nullable:"true"`
}

// BookingConflict 是挂单占用与已有预约或私约占位的冲突，供前台改约或换人。
type BookingConflict struct {
	AppointmentID uuid.UUID  `json:"appointment_id"`
	Kind          string     `json:"kind" enum:"appointment,block"`
	Staff         staff.Ref  `json:"staff"`
	StartsAt      time.Time  `json:"starts_at"`
	EndsAt        time.Time  `json:"ends_at"`
	CustomerID    *uuid.UUID `json:"customer_id" nullable:"true" doc:"预约的顾客；私约占位为空"`
	OccupiedUntil time.Time  `json:"occupied_until" doc:"这张单占这位员工到几点；比 starts_at 晚出来的就是预约会晚多少"`
}

// OrderGroupbuy 是一张单上关联的团购券及其平台购买价、门店标价和抵扣金额。
type OrderGroupbuy struct {
	RedemptionID  uuid.UUID    `json:"redemption_id"`
	DealID        uuid.UUID    `json:"deal_id"`
	DealName      string       `json:"deal_name" aitext:"staff"`
	Platform      string       `json:"platform"`
	PurchasePrice money.Amount `json:"purchase_price"`
	StorePrice    money.Amount `json:"store_price"`
	Amount        money.Amount `json:"amount" doc:"这笔团购支付实际抵扣的金额"`
}

// OrderItem 是只记录一次价格的项目行。
type OrderItem struct {
	LaborFeeAmount  *money.Amount       `json:"labor_fee_amount" nullable:"true" doc:"加项目时随项目行留存的手工费"`
	LaborFeePercent *money.Percent      `json:"labor_fee_percent" nullable:"true" doc:"加项目时随项目行留存的手工费"`
	ItemKind        string              `json:"item_kind" enum:"service,goods"`
	CardTypeID      *uuid.UUID          `json:"card_type_id" nullable:"true"`
	Discount        money.Amount        `json:"discount"`
	ID              uuid.UUID           `json:"id"`
	ItemID          uuid.UUID           `json:"item_id"`
	ItemName        string              `json:"item_name"`
	Price           money.Amount        `json:"price"`
	PriceSource     string              `json:"price_source" enum:"standard,level,manual,member"`
	LevelID         *uuid.UUID          `json:"level_id" nullable:"true"`
	RemovedAt       *time.Time          `json:"removed_at" nullable:"true"`
	RemovedBy       *uuid.UUID          `json:"removed_by" nullable:"true"`
	RepriceReason   *string             `json:"reprice_reason" nullable:"true" aitext:"staff"`
	AddedAt         time.Time           `json:"added_at"`
	CategoryRatio   int16               `json:"-" doc:"加项目时留存的类别业绩比例"`
	Positions       []OrderItemPosition `json:"positions"`
}

// OrderItemPosition 是项目行保留的岗位及参与员工。
type OrderItemPosition struct {
	SharePercent *int16     `json:"share_percent" nullable:"true" minimum:"0" maximum:"100" doc:"岗位比例，添加项目行时留存"`
	Slot         int16      `json:"slot"`
	PositionID   uuid.UUID  `json:"position_id"`
	Required     bool       `json:"required"`
	StaffID      *uuid.UUID `json:"staff_id" nullable:"true"`
}

// OrderItemStaffInput 是一个项目岗位上的员工。
type OrderItemStaffInput struct {
	Slot    int16     `json:"slot"`
	StaffID uuid.UUID `json:"staff_id"`
}

// OrderItemInput 是添加项目及其岗位员工的参数。
type OrderItemInput struct {
	ItemID uuid.UUID             `json:"item_id"`
	Staff  []OrderItemStaffInput `json:"staff" maxItems:"20"`
}

// OpenOrderInput 是开单时选择的顾客、男客女客、指定和项目。
type OpenOrderInput struct {
	CustomerID *uuid.UUID       `json:"customer_id,omitempty"`
	PaperDate  *string          `json:"paper_date,omitempty" format:"date" doc:"补录单纸单上的营业日；不填为正常开单"`
	Gender     string           `json:"gender" enum:"male,female"`
	Designated bool             `json:"designated"`
	Items      []OrderItemInput `json:"items" maxItems:"30"`
}

// OpenAppointmentOrderInput 是预约到店开单的参数：项目和服务人员可调整，顾客必须与预约一致。
type OpenAppointmentOrderInput struct {
	AppointmentID uuid.UUID        `json:"appointment_id"`
	CustomerID    uuid.UUID        `json:"customer_id" doc:"必须和预约的顾客一致"`
	Gender        string           `json:"gender" enum:"male,female"`
	Designated    bool             `json:"designated"`
	Items         []OrderItemInput `json:"items" maxItems:"30"`
}

// AddOrderItemInput 是向单中添加一个项目的参数。
type AddOrderItemInput struct {
	OrderID uuid.UUID      `json:"order_id"`
	Item    OrderItemInput `json:"item"`
}

// ListOpenOrdersInput 是查看本店挂单的参数。
type ListOpenOrdersInput struct {
	IncludeActions bool `json:"include_actions,omitempty" doc:"是否附带当前调用者能做的修改类动作；界面读取时传 true"`
}

// ListOrdersInput 是按营业日查看本店已结和已撤的单的参数。
type ListOrdersInput struct {
	BusinessDate   string     `json:"business_date,omitempty" format:"date" doc:"营业日 YYYY-MM-DD；不填为当前营业日"`
	Status         string     `json:"status,omitempty" enum:"all,paid,voided" doc:"all 为已结和已撤；不填为 all"`
	CustomerID     *uuid.UUID `json:"customer_id,omitempty"`
	Limit          int32      `json:"limit,omitempty" minimum:"0" maximum:"100" doc:"不填为 50"`
	Offset         int32      `json:"offset,omitempty" minimum:"0"`
	IncludeActions bool       `json:"include_actions,omitempty" doc:"是否附带当前调用者能做的修改类动作；界面读取时传 true"`
}

// GetOrderInput 是查看一张单的参数。
type GetOrderInput struct {
	ID             uuid.UUID `json:"id"`
	IncludeActions bool      `json:"include_actions,omitempty" doc:"是否附带当前调用者能做的修改类动作；界面读取时传 true"`
}

// OrderList 是单据列表，结账时按输入顺序返回。
type OrderList struct {
	Items []Order `json:"items"`
}

// OrderPage 是一页单据，以及符合筛选条件、不受分页限制的总数。
type OrderPage struct {
	Items []Order `json:"items"`
	Total int64   `json:"total"`
}

// RemoveOrderItemInput 是去掉项目行的参数。
type RemoveOrderItemInput struct {
	OrderID     uuid.UUID `json:"order_id"`
	OrderItemID uuid.UUID `json:"order_item_id"`
}

// SetOrderItemStaffInput 是替换项目行全部岗位员工的参数。
type SetOrderItemStaffInput struct {
	OrderID     uuid.UUID             `json:"order_id"`
	OrderItemID uuid.UUID             `json:"order_item_id"`
	Staff       []OrderItemStaffInput `json:"staff" maxItems:"20" doc:"这个项目全部岗位的员工，整体替换：不改的岗位也要照原样填上，没填的岗位会被清空；第一个岗位换人或没填时，未手工改价的项目重新计价"`
}

// SetPaidItemStaffInput 是已结账的单替换项目行全部岗位员工的参数。
type SetPaidItemStaffInput struct {
	OrderID     uuid.UUID             `json:"order_id"`
	OrderItemID uuid.UUID             `json:"order_item_id"`
	Staff       []OrderItemStaffInput `json:"staff" maxItems:"20" doc:"这个项目全部岗位的员工，整体替换：不改的岗位也要照原样填上，没填的岗位会被清空；已结账的单不重新计价"`
}

// SetPaidItemsStaffInput 是一次性更换一张已结账单上多个项目行岗位员工的参数。
type SetPaidItemsStaffInput struct {
	OrderID uuid.UUID                `json:"order_id"`
	Items   []SetPaidItemStaffChange `json:"items" doc:"要改做的项目行，各行全部一次成功或者一次都不改"`
}

// SetPaidItemStaffChange 是其中一行要换的员工。
type SetPaidItemStaffChange struct {
	OrderItemID uuid.UUID             `json:"order_item_id"`
	Staff       []OrderItemStaffInput `json:"staff" maxItems:"20" doc:"这个项目全部岗位的员工，整体替换：不改的岗位也要照原样填上，没填的岗位会被清空；已结账的单不重新计价"`
}

// RepriceOrderItemInput 是项目行改价的金额和原因。
type RepriceOrderItemInput struct {
	OrderID     uuid.UUID    `json:"order_id"`
	OrderItemID uuid.UUID    `json:"order_item_id"`
	Price       money.Amount `json:"price"`
	Reason      string       `json:"reason" minLength:"1" maxLength:"200"`
}

// MergeOrdersInput 是保留的单及并入的挂单。
type MergeOrdersInput struct {
	OrderID        uuid.UUID   `json:"order_id"`
	MergedOrderIDs []uuid.UUID `json:"merged_order_ids" minItems:"1" maxItems:"10"`
}

// OrderPayment 是单上的一笔支付，按登记顺序返回。
type OrderPayment struct {
	RedPacketID        *uuid.UUID         `json:"red_packet_id" nullable:"true"`
	DebtID             *uuid.UUID         `json:"debt_id" nullable:"true"`
	CouponRedemptionID *uuid.UUID         `json:"coupon_redemption_id" nullable:"true"`
	Count              *OrderPaymentCount `json:"count"`
	Card               *OrderPaymentCard  `json:"card"`
	ID                 uuid.UUID          `json:"id"`
	Method             string             `json:"method" enum:"cash,unionpay,wechat,alipay,groupbuy,debt,card,count,red_packet"`
	Amount             money.Amount       `json:"amount"`
}

// PaymentInput 是支付方式和登记金额。
type PaymentInput struct {
	ExternalRef        *string      `json:"external_ref,omitempty" doc:"银联登记小票号"`
	RedPacketID        *uuid.UUID   `json:"red_packet_id,omitempty"`
	OrderItemID        *uuid.UUID   `json:"order_item_id,omitempty"`
	CardID             *uuid.UUID   `json:"card_id,omitempty"`
	CouponRedemptionID *uuid.UUID   `json:"-" doc:"-"`
	Method             string       `json:"method" enum:"cash,unionpay,wechat,alipay,debt,card,count,red_packet"`
	Amount             money.Amount `json:"amount"`
}

// CheckoutOrderInput 是一张挂单及其支付。
type CheckoutOrderInput struct {
	OrderID  uuid.UUID      `json:"order_id"`
	Payments []PaymentInput `json:"payments" maxItems:"10" doc:"现场补差等支付；团购支付由系统按关联的团购券生成，不在此填写"`
}

// CheckoutOrdersInput 是一起结账的挂单，各单分别登记支付。
type CheckoutOrdersInput struct {
	Orders []CheckoutOrderInput `json:"orders" minItems:"1" maxItems:"10"`
}

// OrderPaymentCard 是一笔卡余额支付扣除的本金与赠送金。
type OrderPaymentCard struct {
	CardID    uuid.UUID    `json:"card_id"`
	Principal money.Amount `json:"principal"`
	Bonus     money.Amount `json:"bonus"`
}

// PreviewCheckoutInput 是试算一张挂单及可选计价卡的参数。
type PreviewCheckoutInput struct {
	AutoCard      bool                  `json:"auto_card,omitempty"`
	OrderID       uuid.UUID             `json:"order_id" doc:"挂单 id；草稿 id 不行，开单草稿确认前不要调用"`
	CardID        *uuid.UUID            `json:"card_id,omitempty"`
	CountPayments []PreviewCountPayment `json:"count_payments,omitempty" maxItems:"20" doc:"本次打算用次卡抵扣的项目行和卡；只用于算待收金额，不改数据"`
}

// PreviewCountPayment 是试算时打算用次卡抵扣的一行：项目行与次卡。抵扣金额由后端按当前计价与该卡的可用性算（不接受前端金额）。
type PreviewCountPayment struct {
	OrderItemID uuid.UUID `json:"order_item_id"`
	CardID      uuid.UUID `json:"card_id"`
}

// PreviewCountOption 是试算结果里某项目行可用的一张次卡及剩余次数（#709：前端不再自己判断卡有效期/余额和算抵扣）。
type PreviewCountOption struct {
	OrderItemID   uuid.UUID    `json:"order_item_id"`
	CardID        uuid.UUID    `json:"card_id"`
	CardTypeID    uuid.UUID    `json:"card_type_id"`
	CardTypeName  string       `json:"card_type_name"`
	PaidRemaining int32        `json:"paid_remaining" doc:"付费次数还剩多少"`
	GiftRemaining int32        `json:"gift_remaining" doc:"赠送次数还剩多少"`
	Remaining     int32        `json:"remaining" doc:"剩余次数合计"`
	Amount        money.Amount `json:"amount" doc:"这一行按当前计价折后的金额（用次卡抵扣的金额）"`
}

// TransformSchema 声明支付卡和扣次对象或空值，兼容 Huma 的对象引用格式。
func (OrderPayment) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["count"] = &huma.Schema{AnyOf: []*huma.Schema{s.Properties["count"], {Type: "null"}}}
	s.Properties["card"] = &huma.Schema{AnyOf: []*huma.Schema{s.Properties["card"], {Type: "null"}}}
	return s
}

// OrderPaymentCount 是一笔扣次支付所用的卡、项目行和购买或赠送次数。
type OrderPaymentCount struct {
	CardID      uuid.UUID `json:"card_id"`
	OrderItemID uuid.UUID `json:"order_item_id"`
	ItemID      uuid.UUID `json:"item_id"`
	Paid        int32     `json:"paid"`
	Gift        int32     `json:"gift"`
}

// PreviewCheckout 是保留单据字段和本次计价卡的试算视图。
type PreviewCheckout struct {
	Order
	PricingCardID     *uuid.UUID           `json:"pricing_card_id" nullable:"true"`
	PricingCardReason string               `json:"pricing_card_reason" enum:"explicit,auto,none" doc:"计价卡怎么定的：显式指定、按规则自动选、没有用卡计价"`
	ExpectedCash      money.Amount         `json:"expected_cash" doc:"待收金额：实收减团购抵扣，再减本次提交的次卡抵扣（不小于 0）"`
	CountOptions      []PreviewCountOption `json:"count_options" doc:"每个未去掉项目行当前可用的次卡及剩余次数、可抵扣金额"`
}

// OrderVoid 是保留原单的反向单。
type OrderVoid struct {
	ID           uuid.UUID `json:"id"`
	Reason       string    `json:"reason" aitext:"staff"`
	BusinessDate string    `json:"business_date" format:"date"`
	VoidedBy     uuid.UUID `json:"voided_by"`
	At           time.Time `json:"at"`
}

// VoidOrderInput 是撤单所需的原单和原因。
type VoidOrderInput struct {
	OrderID uuid.UUID `json:"order_id"`
	Reason  string    `json:"reason" maxLength:"200"`
}

// TransformSchema 声明反向单对象或空值。
func (Order) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["void"] = &huma.Schema{AnyOf: []*huma.Schema{s.Properties["void"], {Type: "null"}}}
	return s
}
