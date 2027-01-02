package storeai

import (
	"context"

	"github.com/wzhlinhai/salon/backend/internal/aimemory"
)

// runtimeHandler 是一套收件箱运行的接入点：匹配、追踪名和运行本身在这里成组注册。
// 调度只按顺序选出第一个匹配的 handler，不再在 Run 和 traceAgent 里各写一份分支。
type runtimeHandler struct {
	name  func(RunInput) string
	match func(RunInput) bool
	run   func(context.Context, RunInput) (RunResult, error)
}

func runtimeName(name string) func(RunInput) string {
	return func(RunInput) string { return name }
}

func (r *Runner) runtimeHandlers() []runtimeHandler {
	return []runtimeHandler{
		{
			name: runtimeName("staff_conversation"),
			match: func(in RunInput) bool {
				return len(in.Events) > 0 && in.Events[0].SubjectKind != nil && *in.Events[0].SubjectKind == SubjectAIConversation
			},
			run: r.runConversation,
		},
		{
			name:  runtimeName("memory_nightly"),
			match: func(in RunInput) bool { return aimemory.AllNightlyEvents(in.Events) },
			run:   r.runMemoryNightly,
		},
		{
			name:  runtimeName("ai_alerts"),
			match: func(in RunInput) bool { return allAIAlertEvents(in.Events) },
			run:   r.runAIAlerts,
		},
		{
			name:  runtimeName("proactive_scanners"),
			match: func(in RunInput) bool { return in.Inbox.StaffID == nil && allProactiveScannerEvents(in.Events) },
			run:   r.runProactiveScanners,
		},
		{
			name:  runtimeName("revisit_list"),
			match: func(in RunInput) bool { return in.Inbox.StaffID == nil && onlyRevisitEvents(in.Events) },
			run:   r.runRevisitList,
		},
		{
			name: func(in RunInput) string {
				if in.Inbox.StaffID == nil {
					return "store_run"
				}
				return "staff_run"
			},
			match: func(RunInput) bool { return true },
			run:   r.runAgent,
		},
	}
}

func (r *Runner) runMemoryNightly(ctx context.Context, in RunInput) (RunResult, error) {
	model := r.classifierModel(in)
	res, err := aimemory.RunNightly(ctx, aimemory.NightlyInput{
		TenantID:    in.TenantID,
		StoreID:     in.StoreID,
		Inbox:       in.Inbox,
		Events:      in.Events,
		Now:         in.Now,
		Tx:          in.Tx,
		Model:       model,
		MaxAttempts: MaxAttempts,
		Limits:      r.nightly,
		Logger:      r.logger(),
	})
	if err != nil {
		return RunResult{}, err
	}
	return RunResult{Messages: res.Messages, Status: res.Status}, nil
}

// runtimeFor 选出本次运行唯一的 handler；最后一项通用运行兜底。
func (r *Runner) runtimeFor(in RunInput) runtimeHandler {
	for _, runtime := range r.runtimeHandlers() {
		if runtime.match(in) {
			return runtime
		}
	}
	panic("storeai: no runtime handler")
}
