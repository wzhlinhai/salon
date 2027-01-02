package storeai

import (
	"github.com/wzhlinhai/salon/backend/internal/aibriefs"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// scheduleFollowUpTool 是门店运行给自己定跟进的工具。
var scheduleFollowUpTool = ops.Tool{
	Name: "schedule_follow_up", Description: "给自己（门店收件箱）定一个跟进；同一对象已有跟进时替换。",
	Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"subject_kind": map[string]any{"type": "string", "enum": []string{SubjectCouponRedemption, SubjectAftersale, aibriefs.SubjectPayrollMonth}},
			"subject_id":   map[string]any{"type": "string", "format": "uuid"},
			"minutes":      map[string]any{"type": "integer", "minimum": 5, "maximum": 1440},
		},
		"required": []string{"subject_kind", "subject_id", "minutes"},
	},
}

// createRequestTool 是门店运行把事情交办给员工的工具。
var createRequestTool = ops.Tool{
	Name: "create_request", Description: "把一件事交办给本店员工，同时按门店设置定这个交办的跟进。",
	Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"to_staff_id":  map[string]any{"type": "string", "format": "uuid"},
			"kind":         map[string]any{"type": "string", "enum": []string{"inform", "ask", "review"}},
			"subject_kind": map[string]any{"type": "string", "enum": []string{SubjectCouponRedemption, SubjectAftersale, aibriefs.SubjectPayrollMonth}},
			"subject_id":   map[string]any{"type": "string", "format": "uuid"},
			"options":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"due_at":       map[string]any{"type": "string", "format": "date-time"},
		},
		"required": []string{"to_staff_id", "kind", "subject_kind", "subject_id"},
	},
}

// handOverTool 是门店运行推进一条交办的工具。
var handOverTool = ops.Tool{
	Name: "hand_over", Description: "执行一条交办的下一步：再提醒、改交当班同岗位，或交店长；并按结果定下一次跟进。",
	Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"request_id": map[string]any{"type": "string", "format": "uuid"},
		},
		"required": []string{"request_id"},
	},
}

// cancelRequestTool 是门店运行取消交办的工具。
var cancelRequestTool = ops.Tool{
	Name: "cancel_request", Description: "取消一条还没处理的交办。",
	Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"request_id": map[string]any{"type": "string", "format": "uuid"},
		},
		"required": []string{"request_id"},
	},
}

// assignRevisitTool 是门店运行分派当天回访的工具。
var assignRevisitTool = ops.Tool{
	Name: "assign_revisit", Description: "把一位顾客今天的回访交给负责员工，附一句话术；话术用「{称呼}」代替顾客称呼，不写手机号，1 到 120 字。",
	Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"staff_id":    map[string]any{"type": "string", "format": "uuid"},
			"customer_id": map[string]any{"type": "string", "format": "uuid"},
			"reason":      map[string]any{"type": "string", "enum": []string{RevisitReasonCardBalance, RevisitReasonLapsed}},
			"script":      map[string]any{"type": "string", "minLength": 1, "maxLength": 120},
		},
		"required": []string{"staff_id", "customer_id", "reason", "script"},
	},
}

// remindMeTool 是员工运行给本人写提醒的工具。
var remindMeTool = ops.Tool{
	Name: "remind_me", Description: "给本人写一条 AI 提醒；提醒的档位由系统按时限算，不用你选。",
	Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"subject_kind": map[string]any{"type": "string", "enum": []string{SubjectCouponRedemption, SubjectAftersale, aibriefs.SubjectPayrollMonth}},
			"subject_id":   map[string]any{"type": "string", "format": "uuid"},
			"body":         map[string]any{"type": "string", "minLength": 1, "maxLength": 200},
		},
		"required": []string{"subject_kind", "subject_id", "body"},
	},
}

// sendDigestTool 是汇总运行发出汇总的工具。
var sendDigestTool = ops.Tool{
	Name: "send_digest", Description: "把这次汇总写成一条给本人的消息；正文 1 到 200 字，不写顾客姓名和手机号。",
	Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"body": map[string]any{"type": "string", "minLength": 1, "maxLength": 200},
		},
		"required": []string{"body"},
	},
}

// finishRunTool 是门店运行和员工运行的 finish。
var finishRunTool = ops.Tool{
	Name: "finish", Description: "结束这次运行：closed 表示这件事办完了；waiting 表示在等别人。",
	Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"status":      map[string]any{"type": "string", "enum": []string{"closed", "waiting"}},
			"waiting_for": map[string]any{"type": "string", "maxLength": 100},
		},
		"required": []string{"status"},
	},
}

// digestFinishTool 是汇总运行的 finish：只能 closed，没有 waiting_for。
var digestFinishTool = ops.Tool{
	Name: "finish", Description: "结束这次运行；汇总不发时也结束。",
	Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"status": map[string]any{"type": "string", "enum": []string{"closed"}},
		},
		"required": []string{"status"},
	},
}
