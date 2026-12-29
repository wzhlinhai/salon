package storeai

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/privacy"
)

const (
	// maxVerifyRejects 是一次运行里收尾核对最多把 finish(closed) 打回几次；再不过就交还给人。
	maxVerifyRejects = 2
	// maxVerifyResultRunes 是核对输入里每条工具结果（和每条参数、每条要办的事）的字数上限。
	maxVerifyResultRunes = 1500
	// maxVerifyToolBytes 是核对输入里工具调用部分的总字节上限；超出时从最早的整条丢起。
	maxVerifyToolBytes = 24000
	// verifyReasonRunes 和 verifyDetailRunes 是交还给人时，没通过原因的字数和整段说明的字数上限：说明会进失败原因和老板的提醒（正文 200 字）。
	verifyReasonRunes = 60
	verifyDetailRunes = 100
	// verifyRejectPrefix 是打回消息和交还说明的开头；打回消息是 user 消息，数「这次要办的事」和选当前请求时据此认出它。
	verifyRejectPrefix = "收尾核对没通过："
	// verifyRejectTail 是打回消息里原因后面的话；后台运行记录据此从打回消息里取出原因。
	verifyRejectTail = "。办完后再 finish(closed)；办不了就 finish(waiting) 并写清在等什么。"
	// verifyNoReason 是核对没通过却没写原因时的原因。
	verifyNoReason = "没说明缺什么"
	// verifyReserve 是软收尾期间核对结束后给运行留的剩余时间（保存结果、收尾）；剩余减去它不到 minVerifyTime 就跳过核对。
	verifyReserve = 10 * time.Second
	// minVerifyTime 是软收尾期间核对至少要有的时间。
	minVerifyTime = 10 * time.Second
)

// VerifyTimeout 是收尾核对每一次模型调用的期限；到期按没法判断处理。实际期限不超过运行剩余期限：核对的 ctx 是运行 ctx 的子 ctx。
// 是变量只为让测试缩短。核对输入最大约 24KB，30 秒不够（#477），所以放到 90 秒。
var VerifyTimeout = 90 * time.Second

// verifyUnknownError 是核对调了两次都没法给出结论：不是运行撞上限，普通可重试错误，事件排队重试，到次数上限才置 failed 并提醒老板。
type verifyUnknownError struct{ cause string }

func (e *verifyUnknownError) Error() string { return "收尾核对暂时没法判断：" + e.cause }

// 没法判断的三种原因，写进 verifyUnknownError。
const (
	verifyCauseTimeout = "超时"
	verifyCauseModel   = "模型出错"
	verifyCauseParse   = "回复解析不出来"
)

// verifyCause 说明一次核对为什么没给出结论：err 为空时是回复解析不出来。
func verifyCause(err error) string {
	switch {
	case err == nil:
		return verifyCauseParse
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, ai.ErrTimeout):
		return verifyCauseTimeout
	}
	return verifyCauseModel
}

// verifySystemPrompt 是收尾核对的系统提示：只信工具结果，模型自己的话不算依据。
const verifySystemPrompt = "你是门店 AI 的收尾核对员。下面给你一次运行要办的事、计划清单、和这次运行里实际发生的工具调用及其结果。" +
	"请只根据工具结果判断这些事是否真的办完了：清单里的每一步、事件要求的每件事都要有工具结果能证明。工具结果里出错的调用不算办成；模型自己的说法不算依据，也没有提供给你。\n" +
	"输出一个 JSON 对象：{\"done\":true或false,\"reason\":\"没办完时缺什么，不超过 200 字\"}。"

// verifyVerdict 是收尾核对的回复。
type verifyVerdict struct {
	Done   *bool  `json:"done"`
	Reason string `json:"reason"`
}

// isRunNotice 报告一条 user 消息是不是运行自己追加的提醒或打回（不是要办的事，也不是压缩时要原样留着的当前请求）。
func isRunNotice(message ai.Message) bool {
	return message.Role == ai.RoleUser &&
		(strings.HasPrefix(message.Content, planReminderPrefix) || strings.HasPrefix(message.Content, verifyRejectPrefix))
}

// verifyFinish 在模型调了 finish(closed)、运行准备结束时核对一次（门店运行和员工运行；汇总运行、waiting、没调 finish、运行期限已到都不核对）：
// 用分类器同款模型（没有就用主模型）只读地看工具结果，判断事情是否真的办完。
// 办完了返回空，运行照常结束；没办完就返回一条打回的 user 消息让循环继续（每次运行最多 maxVerifyRejects 次）；
// 第 3 次仍没办完按未完成交还给人（RunLimitError，事件失败、不重试）。
// 模型出错、回复解析不出来、超时（没法判断）先在同一次运行里再核对一次；第二次给出结论就照结论走，
// 两次都没法判断返回 verifyUnknownError（普通可重试错误：事件排队重试，会话检查点保留，不提醒老板）。
// 被打回后模型不再 finish 就停下，同样按未完成交还（原因取最后一次打回的）。打回次数不跨续跑保留：续跑从 0 开始数。
func (rc *runContext) verifyFinish(ctx context.Context, history []ai.Message) ([]ai.Message, error) {
	if rc.kind == RunDigest || runDeadlineHit(ctx) {
		return nil, nil
	}
	if rc.runner != nil && rc.runner.ConstraintsOff.Has(ai.ConstraintFinishVerify) {
		return nil, nil
	}
	wrapUp := rc.guard.Reason() != ""
	if rc.status == "" && rc.verifyRejects > 0 {
		if wrapUp {
			// 软收尾里不把没办完的运行记成失败：放行为 waiting，写明卡在哪。
			return nil, rc.releaseWaiting(rc.verifyReason)
		}
		// 被打回后模型没再 finish 就停了：事情还没办完，不能当作办完，按未完成交还给人。
		return nil, rc.handBack(planFromHistory(history), rc.verifyReason)
	}
	if rc.status != "closed" {
		return nil, nil
	}
	timeout := VerifyTimeout
	if wrapUp {
		// 软收尾期间时间紧：核对的期限不超过运行剩余减去保留的时间，剩余太短就跳过核对直接放行。
		if left, ok := rc.guard.Remaining(ctx); ok {
			timeout = min(timeout, left-verifyReserve)
			if timeout < minVerifyTime {
				return nil, nil
			}
		}
	}
	plan := planFromHistory(history)
	input := rc.verifyInput(history, plan)
	verifyCtx, finishCircuit := ai.BeginCircuitCall(ctx)
	verdict, ok, err := rc.askVerifier(verifyCtx, input, timeout)
	if ctx.Err() == nil && !errors.Is(err, ai.ErrDailyLimit) && !errors.Is(err, ai.ErrCircuitOpen) && (err != nil || !ok) {
		// 没法判断：同一次运行里再核对一次。
		verdict, ok, err = rc.askVerifier(verifyCtx, input, timeout)
	}
	finishCircuit(ctx, err)
	if ctx.Err() != nil {
		if runDeadlineHit(ctx) {
			// 核对在途时运行期限到了：和别处一样按超时撞上限处理。
			rc.limit = &RunLimitError{Detail: runTimeoutDetail}
			return nil, rc.limit
		}
		// 父 ctx 被取消（进程退出）：不是核对没通过，原样交回，事件照旧重试。
		return nil, ctx.Err()
	}
	if err == nil && ok && *verdict.Done {
		return nil, nil
	}
	if errors.Is(err, ai.ErrDailyLimit) {
		// 核对模型撞上今天的额度：和主循环撞上限同一条路，说明写额度用完，老板收到额度提醒。
		rc.limit = &RunLimitError{Detail: err.Error(), Cause: err}
		return nil, rc.limit
	}
	if err != nil || !ok {
		// 两次都没法判断：不交还、不算撞上限，交回普通错误让事件重试（原因取第二次的）。
		return nil, &verifyUnknownError{cause: verifyCause(err)}
	}
	reason := strings.TrimRight(strings.TrimSpace(verdict.Reason), "。")
	if reason == "" {
		reason = verifyNoReason
	}
	if wrapUp {
		// 软收尾里没时间再来回打回：直接放行为 waiting，把核对指出的缺口写进 waiting_for。
		return nil, rc.releaseWaiting(reason)
	}
	rc.status, rc.waitingFor = "", nil
	if rc.verifyRejects < maxVerifyRejects {
		rc.verifyRejects++
		rc.verifyReason = reason
		// 模型补做后可能原样再 finish 一次：别让「同一调用连续重复」拦下它。
		rc.lastCall = ""
		return []ai.Message{{Role: ai.RoleUser, Content: verifyRejectPrefix + truncateRunes(reason, 200) + verifyRejectTail}}, nil
	}
	return nil, rc.handBack(plan, reason)
}

// releaseWaiting 在软收尾期间放行没办完的运行：状态置为 waiting，waiting_for 写明核对指出的缺口；不是失败，也不提醒老板。
func (rc *runContext) releaseWaiting(reason string) error {
	value := truncateRunes(verifyRejectPrefix+truncateRunes(reason, verifyReasonRunes), 100)
	rc.status, rc.waitingFor = "waiting", &value
	return nil
}

// handBack 把没办完的运行交还给人：RunLimitError，事件失败、不重试、提醒老板；说明是没通过的原因加未完成的清单步骤。
func (rc *runContext) handBack(plan []planItem, reason string) error {
	detail := verifyRejectPrefix + truncateRunes(reason, verifyReasonRunes)
	if steps := unfinishedSteps(plan); len(steps) > 0 {
		detail += "；未完成：" + strings.Join(steps, "、")
	}
	rc.limit = &RunLimitError{Detail: truncateRunes(detail, verifyDetailRunes)}
	return rc.limit
}

// askVerifier 调一次核对模型（run_kind classifier，记用量，挂在本运行的收件箱和会话下），解析回复。
// ok 为 false 表示回复里没有可用的 done。
func (rc *runContext) askVerifier(ctx context.Context, input string, timeout time.Duration) (verdict verifyVerdict, ok bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	reply, err := ai.ChatRecorded(ai.WithJSONMode(ctx), rc.verifyModel, []ai.Message{
		{Role: ai.RoleSystem, Content: verifySystemPrompt}, {Role: ai.RoleUser, Content: input},
	}, nil, ai.ModelCall{
		TenantID: rc.in.TenantID, StoreID: rc.in.StoreID, RunKind: ai.RunKindClassifier,
		InboxID: &rc.in.Inbox.ID, SessionID: &rc.in.Session.ID, CalledAt: rc.in.Now,
	}, rc.record)
	if err != nil {
		rc.logger.Warn("store ai: finish verification model", "inbox_id", rc.in.Inbox.ID, "err", err)
		return verdict, false, err
	}
	if !ai.ParseJSONReply(reply, &verdict) || verdict.Done == nil {
		rc.logger.Warn("store ai: finish verification reply unparsable", "inbox_id", rc.in.Inbox.ID)
		return verdict, false, nil
	}
	return verdict, true, nil
}

// verifyInput 拼核对的输入：这次运行要办的事（本次运行里接进来的事件和排队输入）、当前计划清单、
// 本次运行的工具调用和结果。模型自己的文字不给；手机号遮掉。
func (rc *runContext) verifyInput(history []ai.Message, plan []planItem) string {
	history = history[rc.runStart:]
	var b strings.Builder
	b.WriteString("这次运行要办的事：\n")
	for _, message := range history {
		if message.Role == ai.RoleUser && !isRunNotice(message) {
			b.WriteString(verifyText(message.Content) + "\n")
		}
	}
	b.WriteString("\n当前计划清单：\n")
	if len(plan) == 0 {
		b.WriteString("（没有）\n")
	}
	for _, item := range plan {
		fmt.Fprintf(&b, "- [%s] %s\n", item.Status, item.Step)
	}
	b.WriteString("\n本次运行的工具调用和结果（从早到晚）：\n")
	b.WriteString(verifyToolLines(history))
	return b.String()
}

// verifyText 是核对输入里的一段文字：遮掉手机号，限长。
func verifyText(text string) string {
	return truncateRunes(privacy.ReplacePhones(strings.TrimSpace(text), maskedPhone), maxVerifyResultRunes)
}

// verifyToolLines 把本次运行的工具调用（工具名、参数、结果文字）按顺序列出，不含 plan_update 和 finish（清单单独给，finish 是模型自己的结论）；
// 总量超过 maxVerifyToolBytes 时从最早的整条丢起。
func verifyToolLines(history []ai.Message) string {
	results := map[string]string{}
	for _, message := range history {
		if message.Role == ai.RoleTool {
			results[message.ToolCallID] = message.Content
		}
	}
	var lines []string
	for _, message := range history {
		for _, call := range message.ToolCalls {
			if call.Name == planUpdateName || call.Name == "finish" {
				continue
			}
			result, answered := results[call.ID]
			if !answered {
				result = "（没有结果）"
			}
			lines = append(lines, fmt.Sprintf("工具 %s 参数 %s 结果：%s\n", call.Name, verifyText(call.Arguments), verifyText(result)))
		}
	}
	total := 0
	for _, line := range lines {
		total += byteLen(line)
	}
	for len(lines) > 0 && total > maxVerifyToolBytes {
		total -= byteLen(lines[0])
		lines = lines[1:]
	}
	if len(lines) == 0 {
		return "（没有）\n"
	}
	return strings.Join(lines, "")
}
