package storeai

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

func registerRequestOps(r *ops.Registry) {
	ops.Register(r, ops.Operation[AnswerMyRequestInput, AnswerMyRequestResult]{
		Name: "answer_my_request", Summary: "处理发给本人的一条交办：选答案、留一句说明", Kind: ops.Write,
		Permission: ops.LoggedIn, AI: ops.AINone, Handle: answerMyRequest,
	})
}

// AnswerMyRequestInput 是本人对一条交办的处理。
type AnswerMyRequestInput struct {
	ID     uuid.UUID `json:"id" format:"uuid"`
	Choice string    `json:"choice,omitempty" doc:"ask 和 review 必选，是交办 options 里的一项；inform 不能带"`
	Note   string    `json:"note,omitempty" doc:"选填的一句「最后怎么处理的」，最多 200 字，只存在交办记录里"`
}

// AnswerMyRequestResult 是处理后的交办。
type AnswerMyRequestResult struct {
	ID     uuid.UUID `json:"id"`
	Status string    `json:"status" enum:"answered,reassigned" doc:"改交后晚到的回答不改状态，仍是 reassigned"`
}

// answerMyRequest 让收件人本人处理交办，并在同一事务里把本人在这件事上的未读提醒标为已读。
func answerMyRequest(ctx context.Context, env ops.Env, in *AnswerMyRequestInput) (*AnswerMyRequestResult, error) {
	request, emitted, err := answerRequest(ctx, env.Q, env.Now, in.ID, env.Caller.StaffID, in.Choice, in.Note)
	switch {
	case errors.Is(err, ErrRequestNotFound):
		return nil, ops.Rule("没有这条交办")
	case errors.Is(err, ErrRequestClosed):
		return nil, ops.Rule("这条交办已经处理过了")
	case errors.Is(err, ErrInvalidAnswer):
		return nil, ops.Rule("请选择交办给出的选项")
	case errors.Is(err, ErrInformChoice):
		return nil, ops.Rule("这条交办只是通知，不用选答案")
	case errors.Is(err, ErrInvalidNote):
		return nil, ops.Rule("说明最多 200 字")
	case errors.Is(err, ErrNoteControlChar):
		return nil, ops.Rule("说明里不能有特殊控制字符")
	case err != nil:
		return nil, err
	}
	if err := env.Q.MarkMyRemindersReadForSubject(ctx, dbgen.MarkMyRemindersReadForSubjectParams{
		Now: timestamp(env.Now), StoreID: env.Caller.StoreID, RecipientID: env.Caller.StaffID,
		SubjectKind: request.SubjectKind, SubjectID: request.SubjectID,
	}); err != nil {
		return nil, err
	}
	if emitted {
		// 事务里只登记；提交成功才叫醒门店 AI worker，后续标已读失败回滚时回调随事务丢弃（#721）。
		env.AfterCommit(inboxevent.Wake)
	}
	return &AnswerMyRequestResult{ID: request.ID, Status: request.Status}, nil
}
