package storeai

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// stopLimitDetail 是 BeforeStop 连续要求继续超过上限（ai.ErrStopLimit）时写进失败原因的说明。
const stopLimitDetail = "排队输入连续不断，已中止"

// roundLimitDetail 是模型调用轮数撞上上限（ai.ErrRoundLimit）时写进失败原因的说明。
var roundLimitDetail = fmt.Sprintf("模型调用满 %d 轮还没办完，已中止", ai.DefaultMaxRounds)

// 这个文件是后台运行挂在 ai.Loop 上的钩子：运行自己的规则（重复调用、起草上限、运行期限、写过数据、结束状态、排队输入）都在这里。

// recordCompaction 是 Loop.OnCompact：把压缩记录写进 history。modelContext 里的下标比 sent 少一条开头的 system，所以第一条保留消息要减 1；
// 压缩前的用量记的是旧上下文，清掉，免得下一次估算还按旧值触发压缩。
func (rc *runContext) recordCompaction(history []ai.Message, compaction *ai.Compaction, origin []int) []ai.Message {
	history = append(history, ai.Message{Role: ai.RoleCompaction, Summary: compaction.Summary, FirstKept: origin[compaction.FirstKept-1], Request: compaction.Request})
	for i := range history {
		history[i].Usage = nil
	}
	return history
}

// modelDone 是 Loop.ModelDone：模型调用失败时，运行期限到了按撞上限结束；先前已有写操作成功就照常保存并完成；否则把错误交回调用方。
func (rc *runContext) modelDone(ctx context.Context, err error) *ai.Stop {
	if err == nil {
		return nil
	}
	if runDeadlineHit(ctx) {
		// 每条 assistant 工具调用后面都已补齐工具结果，history 是完整的，照常保存。
		rc.limit = &RunLimitError{Detail: runTimeoutDetail}
		return &ai.Stop{Err: rc.limit}
	}
	if rc.wrote {
		rc.logger.Warn("store ai: model failed after a successful write; saving and finishing events", "inbox_id", rc.in.Inbox.ID, "err", err)
		return &ai.Stop{}
	}
	return nil
}

// beforeTool 是 BeforeTool：被运行期限打断后的其余调用不执行；软收尾后只放行收尾工具；
// 循环检测和重复查询（护栏）；同一调用连续重复（只管会改数据的工具）就停；员工运行的起草次数超上限就拦下。第一条拦下就停。
func (rc *runContext) beforeTool(_ context.Context, call ai.ToolCall) (string, bool) {
	if rc.limit != nil {
		// 前面有调用被运行期限打断，这一批其余调用不再执行。
		return "已中止：" + runTimeoutDetail, true
	}
	if rc.guard.Reason() != "" && !rc.endingTool(call.Name) {
		return ai.WrapUpToolBlocked, false
	}
	if text, replay := rc.guard.BeforeCall(call); replay {
		rc.lastCall = ai.CallKey(call)
		return text, false
	}
	// 重复的只读调用没有真查（返回上次的结果），不计入直接查的次数。
	if rc.kind == RunStore && rc.runner.Registry.IsReadTool(call.Name) {
		rc.directReads++
	}
	key := ai.CallKey(call)
	if key == rc.lastCall && !rc.readOnly(call.Name) {
		// 工具名是模型写的：不属于本次工具列表的不原样写进失败说明和老板的提醒。
		name := call.Name
		if !rc.toolNames[name] {
			name = "未知工具"
		}
		rc.limit = &RunLimitError{Detail: "重复调用 " + name}
		// 重复的和之后的调用都不执行。
		return "已停止：重复调用 " + name, true
	}
	rc.lastCall = key
	if rc.employeeDrafting() && rc.runner.Registry.DraftTool(call.Name) {
		rc.draftCalls++
		if rc.draftCalls > ai.MaxDraftCallsPerAsk {
			return ai.DraftLimitError().Error(), false
		}
	}
	return "", false
}

// afterTool 是 AfterTool：每个调用的结果（含被拦下的）都经过这里。被运行期限打断的调用换成中止说明；
// 员工运行记下起草工具创建的草稿编号；5xx 原文只进日志、换固定文字；记下写过数据。结果限长（超长的存档）由循环统一做。
func (rc *runContext) afterTool(ctx context.Context, call ai.ToolCall, result *ai.ToolResult) {
	defer rc.guard.AfterCall(call, result)
	if result.Err != nil && runDeadlineHit(ctx) {
		// 期限到时被打断的调用，结果不可信，不当作模型能看到的工具错误。
		rc.limit = &RunLimitError{Detail: runTimeoutDetail}
		result.Text = "已中止：" + runTimeoutDetail
		return
	}
	if !result.Blocked {
		draft := rc.employeeDrafting() && rc.runner.Registry.DraftTool(call.Name)
		if draft && result.Err == nil {
			var created struct {
				ID uuid.UUID `json:"id"`
			}
			if err := json.Unmarshal(result.Raw, &created); err != nil || created.ID == uuid.Nil {
				result.Err = fmt.Errorf("store ai: draft tool %s returned no draft id", call.Name)
			} else {
				rc.draftIDs = append(rc.draftIDs, created.ID)
			}
		}
		if result.Err != nil {
			if ops.StatusOf(result.Err) >= 500 {
				// 5xx 原文只进日志，模型和老板的提醒只看到固定文字。
				rc.logger.Error("store ai: tool failed", "inbox_id", rc.in.Inbox.ID, "tool", call.Name, "err", result.Err)
			}
			result.Text = ai.ToolErrorText(result.Err)
		} else if isWriteTool(call.Name) || draft {
			rc.wrote = true
		}
		rc.addToolNumbers(call.Name, result.Text)
	}
}

// afterRound 是 AfterRound：一批工具调用都有结果后，撞上限（重复调用、运行期限）就结束；
// finish、wait、hand_over 等工具设了运行状态（rc.status）就想结束，先问 BeforeStop 有没有排队输入。
func (rc *runContext) afterRound(context.Context, []ai.ToolCall) *ai.Stop {
	if rc.limit != nil {
		return &ai.Stop{Err: rc.limit}
	}
	if rc.status != "" {
		return &ai.Stop{Soft: true}
	}
	return nil
}

// beforeStop 是 BeforeStop：先做收尾核对（verifyFinish，只在 finish(closed) 时），没通过就把打回的话接进会话继续；
// 通过了再查一次排队输入（followUp），有就接进会话继续；「同一调用连续重复」的比较也从头算。
func (rc *runContext) beforeStop(ctx context.Context, history []ai.Message) ([]ai.Message, error) {
	if messages, err := rc.verifyFinish(ctx, history); err != nil || len(messages) > 0 {
		return messages, err
	}
	if rc.guard.Reason() != "" {
		// 软收尾：不再接排队输入（会要求继续查），留给下一次运行。
		return nil, nil
	}
	messages, err := rc.followUp(ctx)
	if len(messages) > 0 {
		rc.lastCall = ""
	}
	return messages, err
}
