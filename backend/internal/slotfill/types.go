// Package slotfill 是高频起草的填槽位工具（工单 #615，ADR-0019）的槽位和点选卡片类型，实现在 slotfill/filler。
// 模型只把员工原话里说到的顾客、项目、员工叫法填进槽位，
// 后端确定性地解析、消歧、组装成现有操作的参数并试跑起草；有重名等歧义时给员工出点选卡片（不再让模型追问），
// 缺项时返回一句后端拼好的问话，模型照问一次。起草出来的草稿仍是原来的操作（open_order，新顾客时是 compose_draft 组），
// 确认、预览、撤回和待处理页都不变；属于低风险（ADR-0014）的目标操作在员工对话里经直接执行器核对授权后直接办并支持撤回。
package slotfill

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/money"
)

// 全部填槽位工具的操作名。
const (
	// OpFillOrder 是开单（含可选连着结账）的填槽位工具。
	OpFillOrder = "fill_order"
	// OpFillAppointment 是新建预约、改约和取消预约的填槽位工具。
	OpFillAppointment = "fill_appointment"
	// OpFillRotation 是轮牌到岗、离岗、临时休息和结束休息的填槽位工具。
	OpFillRotation = "fill_rotation"
	// OpFillBlock 是私约占位登记和取消的填槽位工具。
	OpFillBlock = "fill_block"
	// OpFillCheckout 是挂单结账的填槽位工具。
	OpFillCheckout = "fill_checkout"
	// OpFillOrderEdit 是挂单加项、删项、换人和改价的填槽位工具。
	OpFillOrderEdit = "fill_order_edit"
	// OpFillCard 是开卡、充值和调卡的填槽位工具。
	OpFillCard = "fill_card"
	// OpFillGroupbuyOrder 是团购核销券开单并关联的填槽位工具。
	OpFillGroupbuyOrder = "fill_groupbuy_order"
)

// DirectTarget 是填槽位工具在员工对话里解析出低风险目标操作后交给对话直接执行器的载荷，由 ai 包消费，不发给模型。
type DirectTarget struct {
	Operation string          `json:"operation"`
	Params    json.RawMessage `json:"params"`
	Summary   string          `json:"summary,omitempty"`
	Utterance string          `json:"utterance,omitempty"`
}

// FillRef 是一个「指人、指物」的槽位：模型只填员工原话里的叫法，编号只在已经确定时填（员工在卡片上点过，或上文拿到过确切编号）。
type FillRef struct {
	Text string     `json:"text" minLength:"1" maxLength:"40" doc:"员工原话里的叫法：名字、昵称、手机号、手机后四位或项目叫法；员工说「我」就填「我」"`
	ID   *uuid.UUID `json:"id,omitempty" doc:"已经确定是哪一个时的编号；不确定不要填，后端会按叫法查"`
}

// FillStaff 是一个项目里的一位员工：谁做、做哪个岗位。
type FillStaff struct {
	Who  FillRef `json:"who"`
	Role string  `json:"role,omitempty" maxLength:"20" doc:"岗位名（如 大工、助理）；员工没说就不填，按给出的顺序填岗位 1、2…"`
}

// FillItem 是一个项目和做它的员工。
type FillItem struct {
	Item  FillRef     `json:"item"`
	Staff []FillStaff `json:"staff,omitempty" maxItems:"5" doc:"员工原话里说到的做这个项目的人；没说到的岗位不填"`
}

// FillNewCustomer 是员工说要新建档的顾客。
type FillNewCustomer struct {
	Name  string `json:"name" minLength:"1" maxLength:"40"`
	Phone string `json:"phone,omitempty" pattern:"^[0-9]{11}$" doc:"11 位手机号；没给可以不填（建成未识别顾客）"`
}

// FillPayment 是结账的一笔支付方式槽位；单笔或最后一笔省略 amount 时由后端按试算后的剩余实收自动补齐。
type FillPayment struct {
	Method      string        `json:"method" enum:"cash,unionpay,wechat,alipay,debt,card,count,red_packet" doc:"支付方式：cash 现金、unionpay 银联、wechat 微信、alipay 支付宝、debt 挂账、card 卡余额、count 扣次、red_packet 红包"`
	Amount      *money.Amount `json:"amount,omitempty" doc:"本笔金额；单笔结清或组合支付的最后一笔不填，后端按试算剩余实收自动计算"`
	Card        *FillRef      `json:"card,omitempty" doc:"卡余额或扣次时员工说的卡名/卡型；顾客只有一张可用卡或门店自动选卡时可不填"`
	RedPacket   *FillRef      `json:"red_packet,omitempty" doc:"红包支付时员工说的红包；只有一张可用红包时可不填"`
	CountItem   *FillRef      `json:"count_item,omitempty" doc:"扣次时扣哪个项目；单上只有一个可扣次项目时可不填"`
	ExternalRef *string       `json:"external_ref,omitempty" maxLength:"100" doc:"银联小票号；员工说了才填"`
}

// OrderCheckoutSlots 是 fill_order 一句话连着开单并结账时的支付槽位。
type OrderCheckoutSlots struct {
	Payments []FillPayment `json:"payments,omitempty" maxItems:"10" doc:"支付方式列表；单笔或最后一笔省略 amount 时自动按试算剩余实收补齐"`
}

// OrderSlots 是 fill_order 的槽位，也是点选卡片带回来的槽位（submit_fill）。
type OrderSlots struct {
	Customer    *FillRef            `json:"customer,omitempty" doc:"员工说的顾客叫法；散客不填；和 new_customer 只填一个"`
	NewCustomer *FillNewCustomer    `json:"new_customer,omitempty" doc:"员工给了新客的姓名（和手机号）、说是新客时才填"`
	Gender      string              `json:"gender,omitempty" enum:"male,female" doc:"员工说了男客、女客才填；没说不填，老顾客按档案"`
	Designated  *bool               `json:"designated,omitempty" doc:"员工说了是否指定才填；说了员工没说指定就不填（按指定开）"`
	Items       []FillItem          `json:"items,omitempty" maxItems:"30"`
	Checkout    *OrderCheckoutSlots `json:"checkout,omitempty" doc:"一句话要连着开单并结账时填；后端自动试算实收与折扣后起组合草稿"`
	PaperDate   *string             `json:"paper_date,omitempty" format:"date" doc:"断网后补纸单时纸单上的营业日；正常开单不填"`
	Utterance   string              `json:"utterance,omitempty" maxLength:"500" doc:"员工原话；没有可以不填"`
	Summary     string              `json:"summary,omitempty" maxLength:"200" doc:"面向人的草稿摘要；不填按顾客和项目生成"`
}

// CheckoutSlots 是 fill_checkout 的槽位，用于已有挂单的结账。
type CheckoutSlots struct {
	OrderID   *uuid.UUID    `json:"order_id,omitempty" doc:"已确定的挂单编号；不确定不要填，填 customer 让后端查"`
	Customer  *FillRef      `json:"customer,omitempty" doc:"要结账的顾客叫法或手机号；不填且本店只有一张挂单时自动选中"`
	Payments  []FillPayment `json:"payments,omitempty" maxItems:"10" doc:"支付方式列表；单笔或最后一笔省略 amount 时自动按试算剩余实收补齐"`
	Utterance string        `json:"utterance,omitempty" maxLength:"500" doc:"员工原话；没有可以不填"`
	Summary   string        `json:"summary,omitempty" maxLength:"200" doc:"面向人的草稿摘要；不填自动生成"`
}

// AppointmentRef 是改约、取消预约或取消私约占位时指代的目标记录：员工原话里的说法和原来那天。
type AppointmentRef struct {
	Text string     `json:"text" minLength:"1" maxLength:"60" doc:"员工原话里指这个预约/占位的说法，如「王姐明天那个」"`
	On   *string    `json:"on,omitempty" format:"date" doc:"原来那个预约/占位在哪一天（营业日）；员工说了才填"`
	ID   *uuid.UUID `json:"id,omitempty" doc:"已经确定是哪个预约/占位时的编号；不确定不要填，后端按顾客/员工和日子找"`
}

// AppointmentSlots 是 fill_appointment 的槽位，也是点选卡片带回来的槽位（submit_fill）。
// action 为 cancel 时是取消预约；否则填了 appointment 是改约（starts_at、staff 是改成的样子），没填是新建预约。
type AppointmentSlots struct {
	Action       string           `json:"action,omitempty" enum:"create,reschedule,cancel" doc:"动作：create 新建预约、reschedule 改约、cancel 取消预约；不填时填了 appointment 按改约，没填按新建"`
	Appointment  *AppointmentRef  `json:"appointment,omitempty" doc:"改约或取消时填：要改/取消的那个预约；新建预约不填"`
	Customer     *FillRef         `json:"customer,omitempty" doc:"员工说的顾客叫法；改约/取消时是谁的预约；和 new_customer 只填一个"`
	NewCustomer  *FillNewCustomer `json:"new_customer,omitempty" doc:"新建预约时员工给了新客的姓名（和手机号）才填"`
	Items        []FillRef        `json:"items,omitempty" maxItems:"20" doc:"新建预约时员工说的项目叫法；没说不填"`
	Staff        *FillRef         `json:"staff,omitempty" doc:"新建预约：约哪位员工；改约：换成哪位，不换不填"`
	StartsAt     *time.Time       `json:"starts_at,omitempty" doc:"新建预约：开始时刻；改约：改到的开始时刻，不改时间不填。门店时区为北京时间（UTC+08:00），必须写成带 +08:00 的 RFC3339，例如 2026-11-11T15:00:00+08:00"`
	EndsAt       *time.Time       `json:"ends_at,omitempty" doc:"员工说了结束时刻才填；不填按项目时长或原来的时长。门店时区为北京时间（UTC+08:00），必须写成带 +08:00 的 RFC3339，例如 2026-11-11T15:00:00+08:00"`
	Note         string           `json:"note,omitempty" maxLength:"200" doc:"新建预约的备注，或取消原因为「其他」时的说明"`
	Reason       string           `json:"reason,omitempty" maxLength:"200" doc:"改约原因；员工说了才填"`
	CancelReason string           `json:"cancel_reason,omitempty" enum:"顾客取消,门店取消,改约,其他" doc:"取消预约原因：顾客取消、门店取消、改约或其他；选其他时 note 必填"`
	Utterance    string           `json:"utterance,omitempty" maxLength:"500" doc:"员工原话；没有可以不填"`
	Summary      string           `json:"summary,omitempty" maxLength:"200" doc:"面向人的草稿摘要；不填按顾客、时间和员工生成"`
}

// RotationSlots 是 fill_rotation 的槽位，涵盖到岗加入轮牌、离岗、临时休息和提前结束休息。
type RotationSlots struct {
	Action    string   `json:"action" enum:"join,leave,rest,end_rest" doc:"动作：join 到岗加入轮牌、leave 离岗、rest 临时休息、end_rest 提前结束休息"`
	Staff     *FillRef `json:"staff,omitempty" doc:"员工叫法或「我」"`
	Queue     *FillRef `json:"queue,omitempty" doc:"轮牌队列名称或编号；不填时自动选该员工所在的唯一启用队列"`
	Minutes   *int     `json:"minutes,omitempty" minimum:"1" maximum:"240" doc:"临时休息分钟数（1 到 240）；action 为 rest 时必填"`
	Utterance string   `json:"utterance,omitempty" maxLength:"500" doc:"员工原话；没有可以不填"`
	Summary   string   `json:"summary,omitempty" maxLength:"200" doc:"面向人的草稿摘要；不填自动生成"`
}

// BlockSlots 是 fill_block 的槽位，涵盖私约占位登记和取消。
type BlockSlots struct {
	Action    string          `json:"action,omitempty" enum:"create,cancel" doc:"动作：create 登记私约占位、cancel 取消私约占位；不填时填了 block 按 cancel，否则按 create"`
	Staff     *FillRef        `json:"staff,omitempty" doc:"员工叫法或「我」"`
	Block     *AppointmentRef `json:"block,omitempty" doc:"取消私约占位时指代的占位；登记时不填"`
	StartsAt  *time.Time      `json:"starts_at,omitempty" doc:"私约占位开始时刻。门店时区为北京时间（UTC+08:00），必须写成带 +08:00 的 RFC3339，例如 2026-11-11T15:00:00+08:00"`
	EndsAt    *time.Time      `json:"ends_at,omitempty" doc:"私约占位结束时刻。门店时区为北京时间（UTC+08:00），必须写成带 +08:00 的 RFC3339，例如 2026-11-11T15:00:00+08:00"`
	Note      string          `json:"note,omitempty" maxLength:"200" doc:"私约占位备注；员工说了才填"`
	Utterance string          `json:"utterance,omitempty" maxLength:"500" doc:"员工原话；没有可以不填"`
	Summary   string          `json:"summary,omitempty" maxLength:"200" doc:"面向人的草稿摘要；不填自动生成"`
}

// OrderEditSlots 是 fill_order_edit 的槽位，涵盖挂单加项、去掉项目、更换岗位员工（局部合并保留未改动岗位）和改价。
type OrderEditSlots struct {
	Action    string        `json:"action" enum:"add_item,remove_item,set_staff,reprice" doc:"动作：add_item 加项目、remove_item 去掉项目（不需要原因）、set_staff 换员工、reprice 改价（必须填原因）"`
	OrderID   *uuid.UUID    `json:"order_id,omitempty" doc:"已确定的挂单编号；不确定不要填，填 customer 让后端查"`
	Customer  *FillRef      `json:"customer,omitempty" doc:"挂单的顾客叫法或手机号；不填且本店只有一张挂单时自动选中"`
	Item      *FillRef      `json:"item,omitempty" doc:"项目叫法（或编号）：add_item 时是要加的新项目；remove_item、set_staff、reprice 时是挂单上要改的项目行（单上只有一个有效项目时可不填）"`
	Staff     []FillStaff   `json:"staff,omitempty" maxItems:"5" doc:"add_item 时做该项目的员工和岗位，或 set_staff 时要改的员工和岗位；只填要改的岗位，后端自动保留未改动的原岗位员工"`
	Price     *money.Amount `json:"price,omitempty" doc:"reprice 时的目标价格"`
	Reason    string        `json:"reason,omitempty" maxLength:"200" doc:"仅 reprice 时必填的改价原因；remove_item、add_item、set_staff 不需要原因"`
	Utterance string        `json:"utterance,omitempty" maxLength:"500" doc:"员工原话；没有可以不填"`
	Summary   string        `json:"summary,omitempty" maxLength:"200" doc:"面向人的草稿摘要；不填自动生成"`
}

// FillSalePayment 是开卡或充值时的一笔收款方式；单笔或最后一笔省略 amount 时自动按应收本金补齐。
type FillSalePayment struct {
	Method string        `json:"method" enum:"cash,unionpay,wechat,alipay" doc:"收款方式：cash 现金、unionpay 银联、wechat 微信、alipay 支付宝"`
	Amount *money.Amount `json:"amount,omitempty" doc:"本笔收款金额；不填时自动按应收金额补齐"`
}

// CardSlots 是 fill_card 的槽位，涵盖开卡、充值和调卡。
type CardSlots struct {
	Action     string            `json:"action" enum:"open,recharge,adjust" doc:"动作：open 开卡、recharge 充值、adjust 调卡"`
	Customer   *FillRef          `json:"customer,omitempty" doc:"顾客叫法或手机号"`
	CardType   *FillRef          `json:"card_type,omitempty" doc:"开卡时的卡类型名称，或调卡时要改成的目标卡类型"`
	Card       *FillRef          `json:"card,omitempty" doc:"充值或调卡时顾客的哪张卡；只有一张符合条件的有效卡时可不填"`
	Principal  *money.Amount     `json:"principal,omitempty" doc:"开卡/充值的本金，或调卡时的目标本金"`
	Bonus      *money.Amount     `json:"bonus,omitempty" doc:"开卡/充值的赠送金（不填按 0.00），或调卡时的目标赠送金"`
	SalesStaff []FillRef         `json:"sales_staff,omitempty" maxItems:"10" doc:"开卡/充值的业绩归属员工叫法或「我」"`
	Payments   []FillSalePayment `json:"payments,omitempty" maxItems:"4" doc:"开卡/充值的实际收款方式；金额不填时自动按应收合计补齐"`
	Points     *int32            `json:"points,omitempty" minimum:"0" maximum:"99999999" doc:"调卡时的目标积分"`
	ExpiresOn  *string           `json:"expires_on,omitempty" format:"date" doc:"调卡时的目标有效期（YYYY-MM-DD）"`
	Reason     string            `json:"reason,omitempty" maxLength:"200" doc:"调卡原因；action 为 adjust 时必填"`
	Utterance  string            `json:"utterance,omitempty" maxLength:"500" doc:"员工原话；没有可以不填"`
	Summary    string            `json:"summary,omitempty" maxLength:"200" doc:"面向人的草稿摘要；不填自动生成"`
}

// GroupbuyOrderSlots 是 fill_groupbuy_order 的槽位，一次解析当天已核销未关联的团购券、团购商品、顾客和员工。
type GroupbuyOrderSlots struct {
	Platform   string      `json:"platform,omitempty" enum:"meituan,douyin" doc:"团购平台：meituan 美团、douyin 抖音；不填时按当天唯一未关联核销券自动识别"`
	Redemption *FillRef    `json:"redemption,omitempty" doc:"核销券码或核销记录编号；当天只有一张对应平台未关联券时可不填"`
	Deal       *FillRef    `json:"deal,omitempty" doc:"团购商品名称或编号；对应平台只有一个启用商品时可不填"`
	Customer   *FillRef    `json:"customer,omitempty" doc:"顾客叫法或手机号；散客不填"`
	Gender     string      `json:"gender,omitempty" enum:"male,female" doc:"男客或女客；老顾客可不填，后端按档案"`
	Designated *bool       `json:"designated,omitempty" doc:"是否指定；说了员工没说指定时不填（按指定开）"`
	Staff      []FillStaff `json:"staff,omitempty" maxItems:"5" doc:"做团购项目的员工叫法和岗位"`
	ExtraItems []FillItem  `json:"extra_items,omitempty" maxItems:"20" doc:"除了团购项目外同时加做的其他项目"`
	Utterance  string      `json:"utterance,omitempty" maxLength:"500" doc:"员工原话；没有可以不填"`
	Summary    string      `json:"summary,omitempty" maxLength:"200" doc:"面向人的草稿摘要；不填自动生成"`
}

// MaxCandidates 是一个槽位卡片上最多给几个候选；超过时只给前几个，并提示员工说具体点。
const MaxCandidates = 5

// FillCandidate 是卡片上的一个候选。
type FillCandidate struct {
	ID    string `json:"id" doc:"顾客、项目、员工或单据的编号；性别槽位是 male 或 female"`
	Label string `json:"label" doc:"给员工看的名字，顾客带打码的手机号"`
	Hint  string `json:"hint,omitempty" doc:"一句补充：命中的叫法、岗位、金额等"`
}

// FillField 是卡片上一个要点选的槽位。
type FillField struct {
	Path       string          `json:"path" doc:"槽位路径：开单如 customer、gender、items[0].item、items[0].staff[1].who，预约如 customer、items[0]、staff、appointment；点选时 gender 填值，其余填进这个引用的 id"`
	Text       string          `json:"text" doc:"员工原话里的叫法；点完项目后补选谁做时是岗位名"`
	Question   string          `json:"question,omitempty" doc:"卡片上问的话；不填按槽位问「…是哪位」「…是哪个」"`
	Candidates []FillCandidate `json:"candidates"`
	More       bool            `json:"more,omitempty" doc:"候选不止这几个，员工可以说得具体点"`
}

// FillCard 是给员工点选的卡片：只发给前端、存在这一轮回答上，不给模型看（里面有顾客姓名）。
type FillCard struct {
	ToolCallID string              `json:"tool_call_id,omitempty" doc:"出这张卡片的那次工具调用；点选时带回来，找到要更新的卡片"`
	Op         string              `json:"op" enum:"fill_order,fill_appointment,fill_rotation,fill_block,fill_checkout,fill_order_edit,fill_card,fill_groupbuy_order"`
	Slots      OrderSlots          `json:"slots" doc:"开单的槽位：模型填的，加上已经唯一确定的编号；点选时把选中的编号填进对应路径再提交。其他卡片上为空"`
	Booking    *AppointmentSlots   `json:"booking,omitempty" doc:"预约卡片（op 为 fill_appointment）的槽位，用法和 slots 一样"`
	Rotation   *RotationSlots      `json:"rotation,omitempty" doc:"轮牌卡片（op 为 fill_rotation）的槽位"`
	Block      *BlockSlots         `json:"block,omitempty" doc:"私约占位卡片（op 为 fill_block）的槽位"`
	Checkout   *CheckoutSlots      `json:"checkout,omitempty" doc:"结账卡片（op 为 fill_checkout）的槽位"`
	OrderEdit  *OrderEditSlots     `json:"order_edit,omitempty" doc:"改单卡片（op 为 fill_order_edit）的槽位"`
	Card       *CardSlots          `json:"card,omitempty" doc:"卡操作卡片（op 为 fill_card）的槽位"`
	Groupbuy   *GroupbuyOrderSlots `json:"groupbuy,omitempty" doc:"团购开单卡片（op 为 fill_groupbuy_order）的槽位"`
	Fields     []FillField         `json:"fields" doc:"还要点选的槽位；点选完建成草稿后为空"`
	Ask        string              `json:"ask,omitempty" doc:"点选后还缺的项，要在对话里补"`
	DraftID    *uuid.UUID          `json:"draft_id,omitempty" doc:"点选后建成的草稿；有它就是已经选过"`
}
