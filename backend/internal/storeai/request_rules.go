package storeai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aibriefs"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

var errRequestRuleFallback = errors.New("store ai: request rule could not settle events")

type requestRule struct {
	kind    string
	subject Subject
	payroll aibriefs.PayrollPrecheckInput
}

// requestRuleOf 只处理同一对象的同类事件；混合事件和续跑仍交给原来的模型流程。
func requestRuleOf(events []dbgen.AiInboxEvent) (requestRule, bool) {
	var rule requestRule
	for i, event := range events {
		next := requestRule{kind: event.Kind}
		switch event.Kind {
		case EventAftersaleCreated, EventAftersaleResolved:
			if event.SubjectKind == nil || *event.SubjectKind != SubjectAftersale || event.SubjectID == nil || *event.SubjectID == uuid.Nil {
				return requestRule{}, false
			}
			next.subject = Subject{Kind: SubjectAftersale, ID: *event.SubjectID}
		case EventPeriodicDue:
			outer, err := inboxevent.DecodePayload[inboxevent.PeriodicDuePayload](event.Payload)
			if err != nil || outer.PeriodicKey != aibriefs.PayrollPrecheck {
				if err != nil {
					slog.Error("invalid periodic_due event payload", "event_id", event.ID, "err", err)
				}
				return requestRule{}, false
			}
			var inner aibriefs.PayrollPrecheckInput
			if err := json.Unmarshal(outer.Payload, &inner); err != nil || inner.Month == "" {
				return requestRule{}, false
			}
			next.payroll = inner
		default:
			return requestRule{}, false
		}
		if i > 0 && next != rule {
			return requestRule{}, false
		}
		rule = next
	}
	return rule, len(events) > 0
}

// settleRequests 在同一事务里调用 CreateHandoff 一次提交整批结果，不再替换 in.Tx；规则拒绝时回滚并留给模型判断。
func (rc *runContext) settleRequests(ctx context.Context) (RunResult, bool, error) {
	rule, ok := requestRuleOf(rc.in.Events)
	if rc.kind != RunStore || !ok || len(rc.in.Session.RunEventIds) > 0 {
		return RunResult{}, false, nil
	}
	history, err := sessionMessages(rc.in.Session.Messages)
	if err != nil {
		return RunResult{}, false, err
	}
	input, err := eventBatch(rc.in.Events, nil)
	if err != nil {
		return RunResult{}, false, err
	}
	history = append(history, ai.Message{Role: ai.RoleUser, Content: string(input)})

	var saved []byte
	next := rc.in.Now.Add(time.Duration(rc.rules.AIHandoverRemindMinutes()) * time.Minute)
	if err := rc.in.Tx(ctx, func(q *dbgen.Queries) error {
		requests, err := rc.planRequests(ctx, q, rule)
		if err != nil {
			return err
		}
		for _, request := range requests {
			out, err := CreateHandoff(ctx, q, rc.in.Now, rc.in.StoreID, CreateHandoffInput{
				ToStaffID: request.ToStaffID, Kind: request.Kind, Subject: request.Subject,
				Options: request.Options, NextFollowUp: next,
			})
			if err != nil {
				return err
			}
			args := map[string]any{
				"kind": request.Kind, "to_staff_id": request.ToStaffID, "subject_kind": request.Subject.Kind, "subject_id": request.Subject.ID,
			}
			if len(request.Options) > 0 {
				args["options"] = request.Options
			}
			argsRaw, err := json.Marshal(args)
			if err != nil {
				return err
			}
			resRaw, err := json.Marshal(map[string]any{"request_id": out.Request.ID, "to_staff_id": out.Request.ToStaffID, "next_follow_up": out.NextFollowUp})
			if err != nil {
				return err
			}
			history = appendRuleToolCall(history, "request-rule", "create_request", string(argsRaw), resRaw)
		}
		finishRaw, err := rc.execute(ctx, "finish", `{"status":"closed"}`)
		if err != nil {
			return err
		}
		history = appendRuleToolCall(history, "request-rule", "finish", `{"status":"closed"}`, finishRaw)
		saved, err = json.Marshal(history)
		return err
	}); err != nil {
		var ruleErr *ops.RuleError
		if errors.Is(err, errRequestRuleFallback) || errors.As(err, &ruleErr) {
			return RunResult{}, false, nil
		}
		return RunResult{}, false, err
	}
	return RunResult{Messages: saved, Status: rc.status, EndReason: EndNatural}, true, nil
}

func (rc *runContext) planRequests(ctx context.Context, q *dbgen.Queries, rule requestRule) ([]CreateRequestInput, error) {
	if rule.kind == EventPeriodicDue {
		return rc.planPayrollRequests(ctx, q, rule.payroll)
	}
	row, err := q.LockAftersaleSubject(ctx, dbgen.LockAftersaleSubjectParams{StoreID: rc.in.StoreID, ID: rule.subject.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errRequestRuleFallback
	}
	if err != nil {
		return nil, err
	}
	if rule.kind == EventAftersaleCreated {
		if row.Status != "pending" {
			return nil, nil
		}
		roster, err := loadHandoverStore(ctx, q, rc.in.StoreID, rc.businessDay)
		if err != nil {
			return nil, err
		}
		approvers, err := roster.activeStaffWithPermission(ctx, q, perm.AfterSalesManage)
		if err != nil {
			return nil, err
		}
		approvers = slices.DeleteFunc(approvers, func(id uuid.UUID) bool { return id == row.CreatedBy })
		if len(approvers) == 0 {
			return nil, errRequestRuleFallback
		}
		target, ok := roster.earliestOnDuty(nil, func(id uuid.UUID) bool { return slices.Contains(approvers, id) })
		if !ok {
			target = approvers[0]
		}
		return []CreateRequestInput{{ToStaffID: target, Kind: "review", Subject: rule.subject, Options: []string{"approved", "rejected"}}}, nil
	}
	if row.Status != "approved" || (row.Type != "redo" && row.Type != "repair") {
		return nil, nil
	}
	// 使用审批时写入事件的原单服务员工快照，只向仍在本店任职的人交办。
	payload, err := inboxevent.DecodePayload[inboxevent.AftersalePayload](rc.in.Events[0].Payload)
	if err != nil || payload.ServiceStaffIDs == nil {
		if err != nil {
			slog.Error("invalid aftersale event payload", "event_id", rc.in.Events[0].ID, "err", err)
		}
		return nil, errRequestRuleFallback
	}
	if len(payload.ServiceStaffIDs) == 0 {
		return nil, nil
	}
	active, err := q.StaffLevels(ctx, dbgen.StaffLevelsParams{StoreID: rc.in.StoreID, Ids: payload.ServiceStaffIDs})
	if err != nil {
		return nil, err
	}
	staff := make([]uuid.UUID, 0, len(active))
	for _, row := range active {
		staff = append(staff, row.ID)
	}
	slices.SortFunc(staff, uuidCompare)
	return informRequests(rule.subject, staff), nil
}

func (rc *runContext) planPayrollRequests(ctx context.Context, q *dbgen.Queries, input aibriefs.PayrollPrecheckInput) ([]CreateRequestInput, error) {
	facts, err := aibriefs.PayrollPrecheckFactsOf(ctx, ops.Env{Q: q, Caller: rc.caller, Now: rc.in.Now}, &input)
	if err != nil {
		return nil, err
	}
	if facts.Locked || (len(facts.MissingPunches) == 0 && facts.UnlinkedCoupons.Count == 0 && facts.PendingAftersales.Count == 0) {
		return nil, nil
	}
	roster, err := loadHandoverStore(ctx, q, rc.in.StoreID, rc.businessDay)
	if err != nil {
		return nil, err
	}
	recipients, err := roster.activeStaffWithPermission(ctx, q, perm.PayrollManage)
	if err != nil {
		return nil, err
	}
	if len(recipients) == 0 {
		return nil, errRequestRuleFallback
	}
	for _, missing := range facts.MissingPunches {
		recipients = append(recipients, missing.StaffID)
	}
	slices.SortFunc(recipients, uuidCompare)
	return informRequests(Subject{Kind: aibriefs.SubjectPayrollMonth, ID: facts.SubjectID}, slices.Compact(recipients)), nil
}

func (s *handoverStore) activeStaffWithPermission(ctx context.Context, q *dbgen.Queries, permission ops.Permission) ([]uuid.UUID, error) {
	roleIDs := make([]uuid.UUID, 0, len(s.roles))
	granted := make(map[uuid.UUID]bool, len(s.roles))
	for id, role := range s.roles {
		roleIDs = append(roleIDs, id)
		granted[id] = role.IsOwner
	}
	rows, err := q.ListRolePermissions(ctx, roleIDs)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.Permission == string(permission) {
			granted[row.RoleID] = true
		}
	}
	var staff []uuid.UUID
	for id, employee := range s.staff {
		if employee.Active && slices.ContainsFunc(s.staffRoles[id], func(roleID uuid.UUID) bool { return granted[roleID] }) {
			staff = append(staff, id)
		}
	}
	// 不在班的候选按工号和编号打破平局，和员工列表的顺序一致。
	slices.SortFunc(staff, func(a, b uuid.UUID) int {
		if n := strings.Compare(s.staff[a].Number, s.staff[b].Number); n != 0 {
			return n
		}
		return uuidCompare(a, b)
	})
	return staff, nil
}

func uuidCompare(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) }

func informRequests(subject Subject, staff []uuid.UUID) []CreateRequestInput {
	requests := make([]CreateRequestInput, 0, len(staff))
	for _, id := range staff {
		requests = append(requests, CreateRequestInput{ToStaffID: id, Kind: "inform", Subject: subject})
	}
	return requests
}
