package storeobs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/privacy"
)

// 调用过程里一步（AIChatTraceStep）的种类。
const (
	// traceStepUser 是员工本人说的话。
	traceStepUser = "user"
	// traceStepEvent 是系统转来的草稿处理结果。
	traceStepEvent = "event"
	// traceStepNotice 是系统塞进对话的其他话：压缩摘要、召回的记忆、续写提示、数字核对的打回。
	traceStepNotice = "notice"
	// traceStepReply 是模型回复的文字。
	traceStepReply = "reply"
	// traceStepToolCall 是模型发起的一次工具调用，连同它的结果。
	traceStepToolCall = "tool_call"
)

// registerChatTrace 声明后台看员工对话每一轮调用过程（#639）的两个只读操作；不向 AI 开放。
// 可见范围和对话本身一样：员工只看自己的对话，老板看本店任何员工的，见 traceConversation。
func registerChatTrace(r *ops.Registry) {
	ops.Register(r, ops.Operation[ListAIChatTurnsInput, AIChatTurnList]{
		Name: "list_ai_chat_turns", Summary: "列出一段员工对话的各轮调用过程：开始时间、耗时、结果、工具调用次数、有没有失败的工具调用，已过保留期的标出过期", Kind: ops.Read,
		Permission: ops.LoggedIn, AI: ops.AINone, Handle: listAIChatTurns,
	})
	ops.Register(r, ops.Operation[GetAIChatTurnInput, AIChatTurnDetail]{
		Name: "get_ai_chat_turn", Summary: "取员工对话一轮的调用过程：按顺序的员工的话、模型回复、工具调用（参数、结果、是否失败）；调用过程已过期时返回 expired", Kind: ops.Read,
		Permission: ops.LoggedIn, AI: ops.AINone, Handle: getAIChatTurn,
	})
}

// ListAIChatTurnsInput 选一段员工对话。
type ListAIChatTurnsInput struct {
	ConversationID uuid.UUID `json:"conversation_id"`
}

// AIChatTurn 是员工对话的一轮（一次提问到回答结束）的概览。
type AIChatTurn struct {
	ID        uuid.UUID `json:"id" doc:"这一轮的编号，传给 get_ai_chat_turn"`
	StartedAt time.Time `json:"started_at"`
	OK        bool      `json:"ok" doc:"这一轮有没有产出回答"`
	Failure   *string   `json:"failure" doc:"失败类型（ai.CallErrorText，如 model_http_400）；成功或调用过程已过期为空"`
	Expired   bool      `json:"expired" doc:"调用过程已过保留期被清掉（对话消息还在）；过期的轮没有工具调用和步骤，只剩延迟记录里的耗时"`
	// DurationMs 等三项来自延迟记录（ai_chat_turns），没存上时为空。
	DurationMs   *int32 `json:"duration_ms" doc:"整轮耗时（毫秒）"`
	FirstReplyMs *int32 `json:"first_reply_ms" doc:"首个回复文字出现用的毫秒；没有为空"`
	ModelCalls   *int32 `json:"model_calls" doc:"这一轮调了几次模型"`
	// ToolCalls 和 FailedToolCalls 由调用过程算出，过期的轮为空。
	ToolCalls       *int `json:"tool_calls" doc:"工具调用次数；过期为空"`
	FailedToolCalls *int `json:"failed_tool_calls" doc:"失败（出错、被拦下或被中断）的工具调用次数；过期为空"`
}

// AIChatTurnList 是一段对话的各轮，最早的在前。
type AIChatTurnList struct {
	Turns []AIChatTurn `json:"turns"`
}

// GetAIChatTurnInput 选一段对话里的一轮。
type GetAIChatTurnInput struct {
	ConversationID uuid.UUID `json:"conversation_id"`
	ID             uuid.UUID `json:"id" doc:"list_ai_chat_turns 给的轮编号"`
}

// AIChatTraceStep 是一轮里按顺序的一步：员工的话、模型回复的文字，或一次工具调用（连同结果）。
type AIChatTraceStep struct {
	Kind string `json:"kind" enum:"user,event,notice,reply,tool_call"`
	// Text 是 user、event、notice、reply 步骤的文字。
	Text string `json:"text"`
	// 以下只有 tool_call 步骤有。
	ToolCallID      string `json:"tool_call_id"`
	ToolName        string `json:"tool_name"`
	Arguments       string `json:"arguments" doc:"参数原文"`
	Finished        bool   `json:"finished" doc:"这次调用有结果；没有说明这一轮在它出结果前就停了"`
	Failed          bool   `json:"failed" doc:"调用出错、被拦下或被中断；失败原因就是 result（模型看到的那段文字）"`
	Result          string `json:"result"`
	ResultTruncated bool   `json:"result_truncated" doc:"结果超长，result 只是预览，原文不在调用过程里"`
}

// AIChatTurnDetail 是一轮的详情。
type AIChatTurnDetail struct {
	Turn    AIChatTurn        `json:"turn"`
	Expired bool              `json:"expired" doc:"调用过程已过期：steps 为空，turn 里只有延迟记录的内容；不是 404"`
	Steps   []AIChatTraceStep `json:"steps"`
}

// traceConversation 取调用者能看的一段员工对话：老板（Caller.Owner，同 AI 记忆的门店范围 memoryInbox）看本店任何员工的，
// 其他人只看自己的（同对话本身 GetAIConversation 的 store_id + staff_id）。
// 别人的、别的门店或租户的、不存在的编号一律 ErrNotFound，不区分「不存在」和「没权限」。
func traceConversation(ctx context.Context, env ops.Env, id uuid.UUID) error {
	params := dbgen.GetAIConversationForTraceParams{StoreID: env.Caller.StoreID, ID: id}
	if !env.Caller.Owner {
		params.StaffID = &env.Caller.StaffID
	}
	if _, err := env.Q.GetAIConversationForTrace(ctx, params); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ops.ErrNotFound
		}
		return err
	}
	return nil
}

func listAIChatTurns(ctx context.Context, env ops.Env, in *ListAIChatTurnsInput) (*AIChatTurnList, error) {
	if err := traceConversation(ctx, env, in.ConversationID); err != nil {
		return nil, err
	}
	rows, err := env.Q.ListAIChatTurnTraces(ctx, dbgen.ListAIChatTurnTracesParams{StoreID: env.Caller.StoreID, ConversationID: in.ConversationID})
	if err != nil {
		return nil, err
	}
	mask := privacy.PhoneMasker(env.Caller.Has(perm.CustomerFullPhone))
	out := &AIChatTurnList{Turns: []AIChatTurn{}}
	for _, row := range rows {
		turn := AIChatTurn{ID: row.ID, StartedAt: row.StartedAt.Time, OK: row.Ok, Expired: row.Expired, FirstReplyMs: row.FirstReplyMs}
		applyTurnFigures(&turn, row.TotalMs, row.ModelCalls)
		if row.Error != nil {
			failure := mask(*row.Error)
			turn.Failure = &failure
		}
		if !row.Expired {
			messages, err := traceMessages(row.Messages)
			if err != nil {
				return nil, err
			}
			steps := chatTraceSteps(aiconversations.ChatThisRound(messages), mask)
			calls, failed := countToolCalls(steps)
			turn.ToolCalls, turn.FailedToolCalls = &calls, &failed
		}
		out.Turns = append(out.Turns, turn)
	}
	return out, nil
}

// applyTurnFigures 把延迟记录的耗时和模型调用次数放进一轮；负数是查询里「没有延迟记录」的标记，保持为空，不造数字。
func applyTurnFigures(turn *AIChatTurn, totalMs, modelCalls int32) {
	if totalMs >= 0 {
		turn.DurationMs = &totalMs
	}
	if modelCalls >= 0 {
		turn.ModelCalls = &modelCalls
	}
}

// getAIChatTurn 取一轮的详情。id 应传 list_ai_chat_turns 给的轮编号：调用过程在时那是调用过程的编号；
// 传仍在保留期内那一轮的延迟记录编号（ai_chat_turns.id，和调用过程编号不同）会查不到调用过程，被当成已过期。
func getAIChatTurn(ctx context.Context, env ops.Env, in *GetAIChatTurnInput) (*AIChatTurnDetail, error) {
	if err := traceConversation(ctx, env, in.ConversationID); err != nil {
		return nil, err
	}
	storeID := env.Caller.StoreID
	mask := privacy.PhoneMasker(env.Caller.Has(perm.CustomerFullPhone))
	trace, err := env.Q.GetAIChatTrace(ctx, dbgen.GetAIChatTraceParams{StoreID: storeID, ConversationID: in.ConversationID, ID: in.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		// 调用过程没了：编号若是这段对话的延迟记录，就是已过期；否则没有这一轮。
		return expiredChatTurn(ctx, env, in)
	}
	if err != nil {
		return nil, err
	}
	turn := AIChatTurn{ID: trace.ID, StartedAt: trace.CreatedAt.Time, OK: trace.Ok, Expired: false}
	if trace.Error != nil {
		failure := mask(*trace.Error)
		turn.Failure = &failure
	}
	record, err := env.Q.GetAIChatTurnAt(ctx, dbgen.GetAIChatTurnAtParams{StoreID: storeID, ConversationID: in.ConversationID, StartedAt: trace.CreatedAt})
	switch {
	case err == nil:
		turn.FirstReplyMs = record.FirstReplyMs
		applyTurnFigures(&turn, record.TotalMs, record.ModelCalls)
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, err
	}
	messages, err := traceMessages(trace.Messages)
	if err != nil {
		return nil, err
	}
	steps := chatTraceSteps(aiconversations.ChatThisRound(messages), mask)
	calls, failed := countToolCalls(steps)
	turn.ToolCalls, turn.FailedToolCalls = &calls, &failed
	return &AIChatTurnDetail{Turn: turn, Steps: steps}, nil
}

// expiredChatTurn 返回调用过程已被清掉的一轮：状态明确（expired），没有步骤；耗时等来自还在的延迟记录。
// 它只凭「这个编号是本对话的延迟记录」判断，不核对调用过程是否真被清了：列表里没过期的轮给的是调用过程编号，
// 所以调用方要传列表给的编号；传仍在保留期内那轮的延迟记录编号会被误当成已过期。
func expiredChatTurn(ctx context.Context, env ops.Env, in *GetAIChatTurnInput) (*AIChatTurnDetail, error) {
	record, err := env.Q.GetAIChatTurn(ctx, dbgen.GetAIChatTurnParams{StoreID: env.Caller.StoreID, ConversationID: in.ConversationID, ID: in.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	turn := AIChatTurn{ID: record.ID, StartedAt: record.StartedAt.Time, OK: record.Ok, Expired: true, FirstReplyMs: record.FirstReplyMs}
	applyTurnFigures(&turn, record.TotalMs, record.ModelCalls)
	return &AIChatTurnDetail{Turn: turn, Expired: true, Steps: []AIChatTraceStep{}}, nil
}

func traceMessages(raw []byte) ([]ai.Message, error) {
	var messages []ai.Message
	if err := json.Unmarshal(raw, &messages); err != nil {
		return nil, err
	}
	return messages, nil
}

// chatTraceSteps 把一轮的模型消息按顺序列成步骤：user 消息分员工的话、草稿结果、系统转来的其他话；
// assistant 的文字是一步回复（有才给），它发起的每次工具调用各是一步，结果按调用编号取自后面的 tool 消息；系统提示和压缩记录不给。
// 内容是模型和工具实际看到的原文：去标识只发生在发给外部模型的那一层（r.deidentify 包在模型外面），trace 记的是包装之内、还原后的真实内容。
func chatTraceSteps(messages []ai.Message, mask func(string) string) []AIChatTraceStep {
	results := map[string]ai.Message{}
	for _, message := range messages {
		if message.Role == ai.RoleTool {
			results[message.ToolCallID] = message
		}
	}
	steps := []AIChatTraceStep{}
	for _, message := range messages {
		switch message.Role {
		case ai.RoleUser:
			kind := traceStepNotice
			switch {
			case aiconversations.StaffSpoke(message), strings.HasPrefix(message.Content, aiconversations.TaskPrefix):
				kind = traceStepUser
			case strings.HasPrefix(message.Content, aiconversations.EventPrefix):
				kind = traceStepEvent
			}
			steps = append(steps, AIChatTraceStep{Kind: kind, Text: mask(message.Content)})
		case ai.RoleAssistant:
			if strings.TrimSpace(message.Content) != "" {
				steps = append(steps, AIChatTraceStep{Kind: traceStepReply, Text: mask(message.Content)})
			}
			for _, call := range message.ToolCalls {
				step := AIChatTraceStep{Kind: traceStepToolCall, ToolCallID: call.ID, ToolName: call.Name, Arguments: mask(call.Arguments)}
				if result, ok := results[call.ID]; ok {
					step.Finished, step.Failed, step.Result = true, result.Failed, mask(result.Content)
					step.ResultTruncated = result.ArchiveID != nil
				}
				steps = append(steps, step)
			}
		}
	}
	return steps
}

func countToolCalls(steps []AIChatTraceStep) (calls, failed int) {
	for _, step := range steps {
		if step.Kind != traceStepToolCall {
			continue
		}
		calls++
		if step.Failed {
			failed++
		}
	}
	return calls, failed
}

// RegisterOps 声明可观测只读操作：技能使用统计（ai_skill_stats）与员工对话调用过程（list_ai_chat_turns/get_ai_chat_turn）。
func RegisterOps(r *ops.Registry) {
	registerSkillStats(r)
	registerChatTrace(r)
}
