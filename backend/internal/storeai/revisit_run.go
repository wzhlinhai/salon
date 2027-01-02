package storeai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 回访清单的运行：列谁、分给谁、因为什么都由代码从候选里取，模型只给每位写一句话术。
// 话术不合格或模型用不了时换成固定话术，清单照出。

// 话术是谁写的，记在运行记录的结果里。
const (
	revisitScriptByModel = "model"
	revisitScriptFixed   = "fixed"
)

// revisitScriptPrompt 是写话术的系统提示；输入里没有编号、姓名和手机号。
const revisitScriptPrompt = `你替美发店写回访顾客的话，每位一句，由员工发给顾客。
输入 items 里每条有序号 n、原因 reason（card_expiring 卡快到期、里面还有余量；card_balance 卡里还有余量；lapsed 好久没来）、没来的天数 days_since_last_visit、剩余次数 remaining_count、剩余金额 remaining_amount；没有的不给。带 problem 的是上一次没写合格，照它改。
每句的要求：
- 1 到 120 字，用「{称呼}」称呼顾客，原样写出来，不要换成别的。
- 说明原因，邀请预约；不写价格承诺、优惠、手机号和姓名。
- 数字只能用这一条给出的，写成阿拉伯数字；也可以不写数字。不用中文数字，包括「一个」「一次」「一天」。
只回一个 JSON 对象，每个序号一条：{"items":[{"n":1,"script":"话术"}]}`

// fixedRevisitScript 是模型写不出合格话术时用的话，每种原因一句，不带数字。
func fixedRevisitScript(reason string) string {
	switch reason {
	case RevisitReasonCardExpiring:
		return "{称呼}，您的卡快到期了，里面还有余量没用完，这几天有空来店里吗？我帮您约时间。"
	case RevisitReasonCardBalance:
		return "{称呼}，您卡里还有余量没用完，最近有空来店里打理头发吗？我帮您约时间。"
	default:
		return "{称呼}，好久没见您了，最近有空来店里打理头发吗？我帮您约时间。"
	}
}

// runRevisitList 出今天的回访清单。每一批：取候选，每人按返回顺序补到上限，写话术，逐位写入；
// 被规则拒绝的跳过，下一批再补。每位顾客一次运行只试一次，没有新的可试就结束，所以一定会停。
// 中途失败重试时，已写入的顾客在冷却期内、员工名额已占，不会重复分配。
func (r *Runner) runRevisitList(ctx context.Context, in RunInput) (RunResult, error) {
	rc := &runContext{runner: r, in: in, kind: RunStore, caller: storeCaller(in.TenantID, in.StoreID)}
	if err := in.Tx(ctx, func(q *dbgen.Queries) error {
		var err error
		rc.businessDay, rc.rules, err = settings.CurrentRules(ctx, q, in.StoreID, in.Now)
		return err
	}); err != nil {
		return RunResult{}, err
	}
	history, err := sessionMessages(in.Session.Messages)
	if err != nil {
		return RunResult{}, err
	}
	input, err := eventBatch(in.Events, nil)
	if err != nil {
		return RunResult{}, err
	}
	history = append(history, ai.Message{Role: ai.RoleUser, Content: string(input)})

	// 写话术最多用掉一半的运行期限，剩下的留给写库：模型卡住时清单照出。
	modelCtx, cancel := context.WithTimeout(ctx, RunTimeout/2)
	defer cancel()
	writer := r.newRevisitWriter(in)
	tried := map[uuid.UUID]bool{}
	for {
		picks, err := rc.pickRevisits(ctx, tried)
		if err != nil {
			return RunResult{}, err
		}
		if len(picks) == 0 {
			break
		}
		for i, script := range writer.write(modelCtx, picks) {
			tried[picks[i].CustomerID] = true
			if history, err = rc.recordRevisit(ctx, history, picks[i], script); err != nil {
				return RunResult{}, err
			}
		}
	}
	raw, err := rc.execute(ctx, "finish", `{"status":"closed"}`)
	if err != nil {
		return RunResult{}, err
	}
	history = appendRuleToolCall(history, "revisit-rule", "finish", `{"status":"closed"}`, raw)
	saved, err := json.Marshal(history)
	if err != nil {
		return RunResult{}, err
	}
	return RunResult{Messages: saved, Status: rc.status, EndReason: EndNatural}, nil
}

// pickRevisits 取下一批要分配的候选：按候选的顺序，每位员工最多补到今天的上限，跳过这次运行已经试过的顾客。
func (rc *runContext) pickRevisits(ctx context.Context, tried map[uuid.UUID]bool) ([]RevisitCandidate, error) {
	var picks []RevisitCandidate
	err := rc.in.Tx(ctx, func(q *dbgen.Queries) error {
		list, err := listRevisitCandidates(ctx, ops.Env{Q: q, Caller: rc.caller, Now: rc.in.Now}, nil)
		if err != nil {
			return err
		}
		taken := map[uuid.UUID]int64{}
		for _, item := range list.Items {
			if tried[item.CustomerID] {
				continue
			}
			if _, known := taken[item.StaffID]; !known {
				taken[item.StaffID], err = q.CountStaffRevisitsOnDay(ctx, dbgen.CountStaffRevisitsOnDayParams{
					StoreID: rc.in.StoreID, StaffID: item.StaffID, BusinessDate: pgDate(rc.businessDay),
				})
				if err != nil {
					return err
				}
			}
			if taken[item.StaffID] >= int64(list.PerStaff) {
				continue
			}
			taken[item.StaffID]++
			picks = append(picks, item)
		}
		return nil
	})
	return picks, err
}

// recordRevisit 写入一位的回访，把过程按 assign_revisit 的参数和结果记进会话；规则拒绝也记下，不算失败。
func (rc *runContext) recordRevisit(ctx context.Context, history []ai.Message, pick RevisitCandidate, script revisitScript) ([]ai.Message, error) {
	args, err := json.Marshal(map[string]any{
		"staff_id": pick.StaffID, "customer_id": pick.CustomerID, "reason": pick.Reason, "script": script.text,
	})
	if err != nil {
		return nil, err
	}
	id, err := rc.assignRevisit(ctx, pick, script.text)
	var rule *ops.RuleError
	if errors.As(err, &rule) {
		history = appendRuleToolCall(history, "revisit-rule", "assign_revisit", string(args), json.RawMessage(rule.Error()))
		history[len(history)-1].Failed = true
		return history, nil
	}
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(map[string]any{
		"revisit_id": id, "staff_id": pick.StaffID, "customer_id": pick.CustomerID, "script_by": script.by,
	})
	if err != nil {
		return nil, err
	}
	return appendRuleToolCall(history, "revisit-rule", "assign_revisit", string(args), raw), nil
}

// revisitScript 是一句话术和它的来源。
type revisitScript struct{ text, by string }

// revisitWriter 让模型写一次运行里各批的话术；model 为 nil 表示没有模型，或已经报过错、这次运行不再调。
type revisitWriter struct {
	model  ai.Model
	meta   ai.ModelCall
	record ai.CallRecorder
	logger *slog.Logger
}

func (r *Runner) newRevisitWriter(in RunInput) *revisitWriter {
	w := &revisitWriter{
		meta: ai.ModelCall{
			TenantID: in.TenantID, StoreID: in.StoreID, RunKind: ai.RunKindStore,
			InboxID: &in.Inbox.ID, SessionID: &in.Session.ID, CalledAt: in.Now,
		},
		record: aiusage.TxRecorder(aiusage.Tx(in.Tx), r.logger()),
		logger: r.logger(),
	}
	if r.Model != nil {
		w.model = r.deidentify(r.gate(r.Model(), in), in)
	}
	return w
}

// revisitScriptItem 是给模型的一条：只有序号和事实，没有编号、姓名和手机号。
type revisitScriptItem struct {
	N                  int     `json:"n"`
	Reason             string  `json:"reason"`
	DaysSinceLastVisit int     `json:"days_since_last_visit,omitempty"`
	RemainingCount     *int64  `json:"remaining_count,omitempty"`
	RemainingAmount    *string `json:"remaining_amount,omitempty"`
	Problem            string  `json:"problem,omitempty"`
}

// numbers 是这位顾客可以写进话术的数字。
func (i revisitScriptItem) numbers() map[string]bool {
	out := map[string]bool{}
	if i.DaysSinceLastVisit > 0 {
		ai.AddNumbers(fmt.Sprint(i.DaysSinceLastVisit), out)
	}
	if i.RemainingCount != nil {
		ai.AddNumbers(fmt.Sprint(*i.RemainingCount), out)
	}
	if i.RemainingAmount != nil {
		ai.AddNumbers(*i.RemainingAmount, out)
	}
	return out
}

// write 返回和 picks 一一对应的话术：先整批问一次，缺的和不合格的再问一次，还不行就用固定话术。
func (w *revisitWriter) write(ctx context.Context, picks []RevisitCandidate) []revisitScript {
	out := make([]revisitScript, len(picks))
	todo := make([]revisitScriptItem, len(picks))
	for i, pick := range picks {
		out[i] = revisitScript{text: fixedRevisitScript(pick.Reason), by: revisitScriptFixed}
		todo[i] = revisitScriptItem{
			N: i + 1, Reason: pick.Reason, DaysSinceLastVisit: pick.DaysSinceLastVisit,
			RemainingCount: pick.RemainingCount, RemainingAmount: pick.RemainingAmount,
		}
	}
	for attempt := 0; attempt < 2 && len(todo) > 0 && w.model != nil; attempt++ {
		scripts, err := w.ask(ctx, todo)
		if err != nil {
			w.logger.Warn("store ai: revisit scripts fall back to fixed text", "store_id", w.meta.StoreID, "err", err)
			w.model = nil
			break
		}
		var failed []revisitScriptItem
		for _, item := range todo {
			script := strings.TrimSpace(scripts[item.N])
			if item.Problem = revisitScriptProblem(script, item.numbers()); item.Problem != "" {
				failed = append(failed, item)
				continue
			}
			out[item.N-1] = revisitScript{text: script, by: revisitScriptByModel}
		}
		todo = failed
	}
	return out
}

// ask 调一次模型，返回序号到话术；不是要求的 JSON 时返回空表（全部算没写）。多余的序号没人取，等于丢掉。
func (w *revisitWriter) ask(ctx context.Context, items []revisitScriptItem) (map[int]string, error) {
	input, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		return nil, err
	}
	reply, err := ai.ChatRecorded(ai.WithJSONMode(ctx), w.model, []ai.Message{
		{Role: ai.RoleSystem, Content: revisitScriptPrompt},
		{Role: ai.RoleUser, Content: string(input)},
	}, nil, w.meta, w.record)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Items []struct {
			N      int    `json:"n"`
			Script string `json:"script"`
		} `json:"items"`
	}
	out := map[int]string{}
	if !ai.ParseJSONReply(reply, &parsed) {
		return out, nil
	}
	for _, item := range parsed.Items {
		out[item.N] = item.Script
	}
	return out, nil
}
