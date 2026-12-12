// Package slotfill 是高频起草的填槽位工具（工单 #615，ADR-0019）的槽位和点选卡片类型，实现在 slotfill/filler。
// 模型只把员工原话里说到的顾客、项目、员工叫法填进槽位，
// 后端确定性地解析、消歧、组装成现有操作的参数并试跑起草；有重名等歧义时给员工出点选卡片（不再让模型追问），
// 缺项时返回一句后端拼好的问话，模型照问一次。起草出来的草稿仍是原来的操作（open_order，新顾客时是 compose_draft 组），
// 确认、预览、撤回和待处理页都不变。
package slotfill

import (
	"time"

	"github.com/google/uuid"
)

// OpFillOrder 是开单的填槽位工具。
const OpFillOrder = "fill_order"

// OpFillAppointment 是新建预约和改约的填槽位工具。
const OpFillAppointment = "fill_appointment"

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

// OrderSlots 是 fill_order 的槽位，也是点选卡片带回来的槽位（submit_fill）。
type OrderSlots struct {
	Customer    *FillRef         `json:"customer,omitempty" doc:"员工说的顾客叫法；散客不填；和 new_customer 只填一个"`
	NewCustomer *FillNewCustomer `json:"new_customer,omitempty" doc:"员工给了新客的姓名（和手机号）、说是新客时才填"`
	Gender      string           `json:"gender,omitempty" enum:"male,female" doc:"员工说了男客、女客才填；没说不填，老顾客按档案"`
	Designated  *bool            `json:"designated,omitempty" doc:"员工说了是否指定才填；说了员工没说指定就不填（按指定开）"`
	Items       []FillItem       `json:"items,omitempty" maxItems:"30"`
	PaperDate   *string          `json:"paper_date,omitempty" format:"date" doc:"断网后补纸单时纸单上的营业日；正常开单不填"`
	Utterance   string           `json:"utterance,omitempty" maxLength:"500" doc:"员工原话；没有可以不填"`
	Summary     string           `json:"summary,omitempty" maxLength:"200" doc:"面向人的草稿摘要；不填按顾客和项目生成"`
}

// AppointmentRef 是改约时要改的那个预约：员工原话里的说法，和员工说了的原来那天。
type AppointmentRef struct {
	Text string     `json:"text" minLength:"1" maxLength:"60" doc:"员工原话里指这个预约的说法，如「王姐明天那个」"`
	On   *string    `json:"on,omitempty" format:"date" doc:"原来那个预约在哪一天（营业日）；员工说了才填"`
	ID   *uuid.UUID `json:"id,omitempty" doc:"已经确定是哪个预约时的编号；不确定不要填，后端按顾客和日子找"`
}

// AppointmentSlots 是 fill_appointment 的槽位，也是点选卡片带回来的槽位（submit_fill）。
// 填了 appointment 是改约（starts_at、staff 是改成的样子），没填是新建预约。
type AppointmentSlots struct {
	Appointment *AppointmentRef  `json:"appointment,omitempty" doc:"改约时填：要改的那个预约；新建预约不填"`
	Customer    *FillRef         `json:"customer,omitempty" doc:"员工说的顾客叫法；改约时是谁的预约；和 new_customer 只填一个"`
	NewCustomer *FillNewCustomer `json:"new_customer,omitempty" doc:"新建预约时员工给了新客的姓名（和手机号）才填"`
	Items       []FillRef        `json:"items,omitempty" maxItems:"20" doc:"新建预约时员工说的项目叫法；没说不填"`
	Staff       *FillRef         `json:"staff,omitempty" doc:"新建预约：约哪位员工；改约：换成哪位，不换不填"`
	StartsAt    *time.Time       `json:"starts_at,omitempty" doc:"新建预约：开始时刻；改约：改到的开始时刻，不改时间不填。门店时区为北京时间（UTC+08:00），必须写成带 +08:00 的 RFC3339，例如 2026-11-11T15:00:00+08:00"`
	EndsAt      *time.Time       `json:"ends_at,omitempty" doc:"员工说了结束时刻才填；不填按项目时长或原来的时长。门店时区为北京时间（UTC+08:00），必须写成带 +08:00 的 RFC3339，例如 2026-11-11T15:00:00+08:00"`
	Note        string           `json:"note,omitempty" maxLength:"200" doc:"新建预约的备注；员工说了才填"`
	Reason      string           `json:"reason,omitempty" maxLength:"200" doc:"改约原因；员工说了才填"`
	Utterance   string           `json:"utterance,omitempty" maxLength:"500" doc:"员工原话；没有可以不填"`
	Summary     string           `json:"summary,omitempty" maxLength:"200" doc:"面向人的草稿摘要；不填按顾客、时间和员工生成"`
}

// MaxCandidates 是一个槽位卡片上最多给几个候选；超过时只给前几个，并提示员工说具体点。
const MaxCandidates = 5

// FillCandidate 是卡片上的一个候选。
type FillCandidate struct {
	ID    string `json:"id" doc:"顾客、项目、员工的编号；性别槽位是 male 或 female"`
	Label string `json:"label" doc:"给员工看的名字，顾客带打码的手机号"`
	Hint  string `json:"hint,omitempty" doc:"一句补充：命中的叫法、岗位等"`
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
	ToolCallID string            `json:"tool_call_id,omitempty" doc:"出这张卡片的那次工具调用；点选时带回来，找到要更新的卡片"`
	Op         string            `json:"op" enum:"fill_order,fill_appointment"`
	Slots      OrderSlots        `json:"slots" doc:"开单的槽位：模型填的，加上已经唯一确定的编号；点选时把选中的编号填进对应路径再提交。预约卡片上为空"`
	Booking    *AppointmentSlots `json:"booking,omitempty" doc:"预约卡片（op 为 fill_appointment）的槽位，用法和 slots 一样"`
	Fields     []FillField       `json:"fields" doc:"还要点选的槽位；点选完建成草稿后为空"`
	Ask        string            `json:"ask,omitempty" doc:"点选后还缺的项，要在对话里补"`
	DraftID    *uuid.UUID        `json:"draft_id,omitempty" doc:"点选后建成的草稿；有它就是已经选过"`
}
