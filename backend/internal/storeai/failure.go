package storeai

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// SubjectAIFailure 是「AI 没办成」提醒在发件箱里的对象类别：和别的提醒分开，
// 失败提醒不会被同一对象上的写提醒替换、撤回，也不会和它们互相算重复。
// 对象编号用失败事件的对象编号；事件没有对象时用事件自己的编号。
const SubjectAIFailure = "ai_failure"

// SubjectAIQuota 是「今天的 AI 额度用完了」提醒的对象类别；对象编号由门店和营业日算出，
// 所以同一营业日对同一位老板只发一条，重启进程也不会重发（靠发件箱里已有的提醒判重）。
const SubjectAIQuota = "ai_quota"

// quotaNamespace 是额度提醒对象编号的命名空间。
var quotaNamespace = uuid.MustParse("6f1c2c9e-3a0e-4d57-9a43-6b7d1d2f8a10")

// maxFailureBodyRunes 是失败提醒正文的字数上限，和发件箱正文的限制一致。
const maxFailureBodyRunes = 200

// 失败原因的固定说法：正文由代码拼，不带运行错误的原文，免得把内部文字或顾客信息写进提醒。
const (
	failureReasonInterrupted = "多次运行中断"
	failureReasonRetries     = "多次重试仍失败"
)

var eventKindNames = map[string]string{
	EventFollowUpDue:       "跟进到点",
	EventPeriodicDue:       "定时汇总",
	EventRequest:           "交办",
	EventRequestAnswered:   "交办已回复",
	EventLateAnswer:        "交办迟到的回复",
	EventCouponRedeemed:    "团购券核销",
	EventCouponLinked:      "团购券已关联",
	EventCouponUnlinked:    "团购券取消关联",
	EventCouponRevoked:     "团购券撤销",
	EventAftersaleCreated:  "售后单创建",
	EventAftersaleResolved: "售后单已处理",
}

var subjectKindNames = map[string]string{
	SubjectCouponRedemption: "团购核销记录",
	SubjectAftersale:        "售后单",
	SubjectPayrollMonth:     "工资结算月",
	SubjectDigest:           "汇总",
}

func nameOrRaw(names map[string]string, kind string) string {
	if name, ok := names[kind]; ok {
		return name
	}
	return kind
}

// failureReason 把一次运行错误压成提醒里的简短中文原因；撞上限的错误带自己的说明，其余只说重试用完。
func failureReason(runErr error) string {
	var limit *RunLimitError
	if errors.As(runErr, &limit) {
		return limit.Error()
	}
	var unknown *verifyUnknownError
	if errors.As(runErr, &unknown) {
		return unknown.Error()
	}
	return failureReasonRetries
}

// failureBody 拼「AI 没办成」提醒正文：事件类型、对象类型、对象编号前 8 位和原因，不写 payload 里的任何内容。
func failureBody(event dbgen.AiInboxEvent, reason string) string {
	object := "无"
	if event.SubjectKind != nil && event.SubjectID != nil {
		object = fmt.Sprintf("%s（%s）", nameOrRaw(subjectKindNames, *event.SubjectKind), event.SubjectID.String()[:8])
	}
	body := fmt.Sprintf("AI 没办成：%s，对象：%s。原因：%s", nameOrRaw(eventKindNames, event.Kind), object, reason)
	return truncateRunes(body, maxFailureBodyRunes)
}

func failureSubject(event dbgen.AiInboxEvent) Subject {
	if event.SubjectID != nil {
		return Subject{Kind: SubjectAIFailure, ID: *event.SubjectID}
	}
	return Subject{Kind: SubjectAIFailure, ID: event.ID}
}

// notifyFailed 给本店每位在职老板（不要求当班）为每个失败对象写一条 tier=now 的提醒。
// 必须和把事件置 failed 的更新在同一个事务里调用：写提醒出错时整个事务回滚、事件回到原状态，
// 下一轮重试会再走一遍，失败不会无人知道地被记下。
// 同一对象只发一条：老板在这个对象上已有待发或已发的失败提醒就跳过；先拿对象的咨询锁再判断，并发的两组同对象失败也只有一条。
// 收件人是本店所有老板角色的员工；是否在职由 notifyOwner 锁住行后判断（停用的不发）。
func notifyFailed(ctx context.Context, q *dbgen.Queries, now time.Time, failed []dbgen.AiInboxEvent, reason string) error {
	if len(failed) == 0 {
		return nil
	}
	owners, err := q.ListOwnerIDs(ctx, failed[0].StoreID)
	if err != nil {
		return err
	}
	for _, event := range failed {
		subject := failureSubject(event)
		if err := q.LockOutboxSubject(ctx, dbgen.LockOutboxSubjectParams{
			StoreID: event.StoreID, SubjectKind: subject.Kind, SubjectID: subject.ID,
		}); err != nil {
			return err
		}
		for _, owner := range owners {
			if err := notifyOwner(ctx, q, now, event.TenantID, event.StoreID, subject, owner, failureBody(event, reason)); err != nil {
				return err
			}
		}
	}
	return nil
}

// quotaSubject 是某门店某营业日额度提醒的对象：编号由门店和营业日算出，同一天同一家店固定不变。
func quotaSubject(storeID uuid.UUID, day time.Time) Subject {
	return Subject{Kind: SubjectAIQuota, ID: uuid.NewSHA1(quotaNamespace, []byte(storeID.String()+day.Format("2006-01-02")))}
}

// quotaBody 是额度提醒的正文。
func quotaBody(limit *ai.DailyLimitError) string {
	return truncateRunes(fmt.Sprintf("AI 今天的额度用完了（上限 %d 元）：后台运行已暂停、员工对话暂时不能用，新的营业日自动恢复。"+
		"要现在继续用，请在设置里调高「AI 每天最多花多少钱」。", limit.LimitYuan), maxFailureBodyRunes)
}

// notifyQuota 在本营业日第一次撞上每日花费上限时，给本店每位在职老板写一条 tier=now 的提醒；
// 同一营业日、同一位老板只一条：判重靠发件箱里已有的同对象提醒（对象编号由门店和营业日算出），不靠进程内存。
// 必须和置 failed 的更新在同一个事务里调用，理由同 notifyFailed。
func notifyQuota(ctx context.Context, q *dbgen.Queries, now time.Time, tenantID, storeID uuid.UUID, limit *ai.DailyLimitError) error {
	subject := quotaSubject(storeID, limit.Day)
	owners, err := q.ListOwnerIDs(ctx, storeID)
	if err != nil {
		return err
	}
	if err := q.LockOutboxSubject(ctx, dbgen.LockOutboxSubjectParams{StoreID: storeID, SubjectKind: subject.Kind, SubjectID: subject.ID}); err != nil {
		return err
	}
	for _, owner := range owners {
		if err := notifyOwner(ctx, q, now, tenantID, storeID, subject, owner, quotaBody(limit)); err != nil {
			return err
		}
	}
	return nil
}

// notifyOwner 给一位老板写一条 tier=now 的提醒；该老板在这个对象上已有待发或已发的提醒就跳过。
func notifyOwner(ctx context.Context, q *dbgen.Queries, now time.Time, tenantID, storeID uuid.UUID, subject Subject, owner uuid.UUID, body string) error {
	// 锁住收件人行再写，写的时候老板刚被停用就不发。
	if _, err := q.GetActiveStaffForShare(ctx, dbgen.GetActiveStaffForShareParams{
		TenantID: tenantID, StoreID: storeID, StaffID: owner,
	}); errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	exists, err := q.HasOutboxForSubject(ctx, dbgen.HasOutboxForSubjectParams{
		StoreID: storeID, RecipientID: owner, SubjectKind: subject.Kind, SubjectID: subject.ID,
	})
	if err != nil || exists {
		return err
	}
	_, err = q.InsertOutbox(ctx, dbgen.InsertOutboxParams{
		TenantID: tenantID, StoreID: storeID, RecipientID: owner, Tier: "now",
		SubjectKind: subject.Kind, SubjectID: subject.ID, Body: body, QueuedAt: timestamp(now),
	})
	return err
}

// failedEvents 取出一次更新返回的行里已经是 failed 的事件。
func failedEvents(rows []dbgen.AiInboxEvent) []dbgen.AiInboxEvent {
	var out []dbgen.AiInboxEvent
	for _, row := range rows {
		if row.Status == "failed" {
			out = append(out, row)
		}
	}
	return out
}
