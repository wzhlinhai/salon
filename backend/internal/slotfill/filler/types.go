package filler

import (
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/slotfill"
	writeoutcome "github.com/wzhlinhai/salon/backend/internal/storeai/outcome"
)

// 工具结果的状态，复用 storeai/outcome 的唯一定义（#714）。
const (
	StatusDrafted = string(writeoutcome.KindDrafted)
	StatusDirect  = string(writeoutcome.KindDirect)
	StatusChoose  = string(writeoutcome.KindChoose)
	StatusMissing = string(writeoutcome.KindMissing)
	// StatusConflict 是预约的员工那段时间已经被占（工单 #615 设计里的 conflict）。
	StatusConflict = string(writeoutcome.KindConflict)
)

// chooseNote 是 choose 结果里给模型的话：卡片已经出了，等员工点。
const chooseNote = "已给员工出点选卡片，等员工点选；回复一句请员工在卡片上点选，不要再问是哪一位、哪一个"

// FillResult 是填槽位工具和 submit_fill 的结果。给模型的结果由对话去掉 choices 和 direct_target（internal/ai），模型看不到候选人的姓名。
type FillResult = Result[slotfill.StoredFillCard]

// SubmitResult 只返回公共卡片。
type SubmitResult = Result[slotfill.FillCard]

// Result 是填槽位及点选共用的结果，按接收方区分卡片。
type Result[C any] struct {
	Status       string                 `json:"status" enum:"drafted,direct,choose,missing,conflict"`
	Draft        *drafts.Draft          `json:"draft,omitempty" doc:"status 为 drafted 时是建成的草稿，和起草工具的结果相同"`
	DirectTarget *slotfill.DirectTarget `json:"direct_target,omitempty" doc:"status 为 direct 时交给员工对话直接执行器的低风险目标操作，由对话层消费，不返回给模型"`
	Fields       []string               `json:"fields,omitempty" doc:"choose：要员工点选的槽位；missing：缺的槽位；conflict：可以换的槽位"`
	Ask          string                 `json:"ask,omitempty" doc:"missing、conflict 时后端拼好的一句问话，照问、一次问齐"`
	Detail       string                 `json:"detail,omitempty" doc:"conflict 时员工那段时间被什么占了"`
	Note         string                 `json:"note,omitempty"`
	Choices      *C                     `json:"choices,omitempty" doc:"status 为 choose 时的点选卡片；只给人看"`
}
