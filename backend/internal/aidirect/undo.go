package aidirect

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/audit"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// UndoInput 是撤回一次 AI 直接执行的输入。
type UndoInput struct {
	ID uuid.UUID `json:"id" doc:"对话里那条「已改」的记录 ID"`
}

// Register 注册撤回操作 undo_ai_action。它是人才能调的操作（AINone）：
// 按记录里存的反向操作，用撤回人自己的权限和业务规则撤回；只能当天营业日内撤一次。
// 谁能撤：反向操作要什么权限，撤回人就要有什么权限（执行的员工和他人一视同仁，没有这个权限就撤不了）。
func Register(r *ops.Registry) {
	s := undoService{registry: r}
	ops.Register(r, ops.Operation[UndoInput, ActionView]{
		Name: "undo_ai_action", Summary: "撤回 AI 在对话里直接改的一项数据（当天营业日内，只能撤一次）",
		Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AINone, Compaction: ops.CompactionMeta{Entity: "action", Invalidates: []string{"action_id", "id"}}, Handle: s.undo,
	})
}

type undoService struct{ registry *ops.Registry }

func (s undoService) undo(ctx context.Context, env ops.Env, in *UndoInput) (*ActionView, error) {
	row, err := env.Q.LockAIDirectAction(ctx, lockParams(env, in.ID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.Rule("没找到这条记录")
	}
	if err != nil {
		return nil, err
	}
	if row.UndoneAt.Valid {
		return nil, ops.Rule("这一项已经撤回过了，不能再撤")
	}
	today, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return nil, err
	}
	if !row.BusinessDay.Time.Equal(today) {
		return nil, ops.Rule("已经过了当天营业日，不能再撤回，请手动改")
	}
	// 先核对对象有没有被改过：执行之后又被别人改过的，撤回会盖掉他们的改动，一律拒绝；执行的效果自己失效了（休息到点）按撤回成功处理。
	check, err := s.registry.CheckUndo(ctx, env, row.Operation, row.Input, row.Output, row.Before, row.After)
	if err != nil {
		return nil, err
	}
	lapsed := false
	switch check {
	case ops.UndoChanged:
		return nil, ops.Rule("执行之后又被改过，不能撤回，请手动改")
	case ops.UndoLapsed:
		lapsed = true
	default:
		if err := s.registry.RunInverse(ctx, env, row.InverseOperation, row.InverseParams); err != nil {
			var rule *ops.RuleError
			if errors.As(err, &rule) {
				return nil, ops.Rule("撤回不了：" + rule.Message + "（执行之后又有变化用到了它，请手动改）")
			}
			return nil, err
		}
	}
	n, err := env.Q.MarkAIDirectActionUndone(ctx, markParams(env, row.ID))
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, ops.Rule("这一项已经撤回过了，不能再撤")
	}
	if err := audit.Record(ctx, env, AuditUndo, audit.AIDirectActionTarget(row.ID), nil,
		map[string]any{"operation": row.Operation, "inverse": row.InverseOperation, "summary": row.Summary, "lapsed": lapsed, "note": undoNote(lapsed)}); err != nil {
		return nil, err
	}
	row.UndoneAt = pgtype.Timestamptz{Time: env.Now, Valid: true}
	row.UndoneBy = &env.Caller.StaffID
	end, err := settings.BusinessDayDeadline(ctx, env.Q, env.Caller.StoreID, row.BusinessDay.Time)
	if err != nil {
		return nil, err
	}
	view := newView(row, today, end, false)
	return &view, nil
}

func lockParams(env ops.Env, id uuid.UUID) dbgen.LockAIDirectActionParams {
	return dbgen.LockAIDirectActionParams{StoreID: env.Caller.StoreID, ID: id}
}

func markParams(env ops.Env, id uuid.UUID) dbgen.MarkAIDirectActionUndoneParams {
	staff := env.Caller.StaffID
	return dbgen.MarkAIDirectActionUndoneParams{StoreID: env.Caller.StoreID, ID: id, UndoneAt: pgtype.Timestamptz{Time: env.Now, Valid: true}, UndoneBy: &staff}
}

// undoNote 是写进审计日志的撤回说明：效果已经自然失效的单独写明，方便事后分辨没有真的调过反向操作。
func undoNote(lapsed bool) string {
	if lapsed {
		return "已自然结束（例如休息到点），没有再调反向操作"
	}
	return "已通过反向操作撤回"
}
