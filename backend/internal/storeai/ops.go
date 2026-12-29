package storeai

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/aibriefs"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// Register 声明「我的提醒」的读和已读操作。
func Register(r *ops.Registry) {
	ops.Register(r, ops.Operation[struct{}, MyReminderList]{
		Name: "list_my_reminders", Summary: "查看本人的 AI 提醒和未读数", Kind: ops.Read, Self: true,
		Permission: ops.LoggedIn, AI: ops.AINone,
		Handle: func(ctx context.Context, env ops.Env, in *struct{}) (*MyReminderList, error) {
			return listMyReminders(ctx, r, env, in)
		},
	})
	ops.Register(r, ops.Operation[MarkMyReminderReadInput, MarkMyReminderReadResult]{
		Name: "mark_my_reminder_read", Summary: "把一条 AI 提醒和它的回复标为已读", Kind: ops.Write,
		Permission: ops.LoggedIn, AI: ops.AINone, Handle: markMyReminderRead,
	})
	registerRequestOps(r)
	registerRevisitOps(r)
	aibriefs.RegisterPayrollPrecheckOps(r)
}

// MyReminder 是「我的提醒」里的一条话题，replies 是同一话题已发出的后续。
type MyReminder struct {
	ID          uuid.UUID         `json:"id"`
	Tier        string            `json:"tier" enum:"now,daily,weekly"`
	SubjectKind string            `json:"subject_kind" doc:"digest 表示这是一条当日或每周汇总"`
	SubjectID   uuid.UUID         `json:"subject_id" doc:"汇总时是触发汇总的收件箱事件编号"`
	Body        string            `json:"body"`
	SentAt      time.Time         `json:"sent_at"`
	ReadAt      *time.Time        `json:"read_at" nullable:"true"`
	Replies     []MyReminderReply `json:"replies"`
	// Notifications 是汇总带上来的通知；非汇总为空数组。被带上的通知不再单独作为顶层条目。
	Notifications []MyReminderNotification `json:"notifications" doc:"汇总带上来的通知，每条含正文、档位、对象和已读状态"`
	// Drafts 是员工收件箱运行因为这条提醒起草、本人现在能在待确认里处理的草稿；汇总条目恒为空数组。
	Drafts []MyReminderDraft `json:"drafts" doc:"这条提醒带出的、本人可见且仍待确认（未过期）的草稿"`
	// Request 是本人在同一对象上仍 open 的交办（取最新一条），没有或汇总条目为空。
	Request *MyReminderRequest `json:"request,omitempty" doc:"本人在同一对象上仍待处理的交办；没有、或这是汇总条目时省略此字段"`
}

// MyReminderRequest 是一条提醒对应的、本人还没处理的交办：前端据此在提醒里提供处理入口。
type MyReminderRequest struct {
	ID      uuid.UUID `json:"id"`
	Kind    string    `json:"kind" enum:"inform,ask,review"`
	Options []string  `json:"options" doc:"可选答案的短代码；inform 为空数组"`
}

// MyReminderDraft 是一条提醒带出的待确认草稿的摘要。
type MyReminderDraft struct {
	ID      uuid.UUID `json:"id"`
	Summary string    `json:"summary"`
	Status  string    `json:"status" enum:"pending"`
	// CanConfirm 是本人现在能不能确认这张草稿，口径同 list_drafts（含双人确认）。
	CanConfirm bool `json:"can_confirm"`
	// HighRisk 是这张草稿是不是高风险，口径同 list_drafts。
	HighRisk bool `json:"high_risk"`
}

// MyReminderReply 是同一话题下已发出的一条后续，不再嵌套 replies。
type MyReminderReply struct {
	ID          uuid.UUID  `json:"id"`
	Tier        string     `json:"tier" enum:"now,daily,weekly"`
	SubjectKind string     `json:"subject_kind"`
	SubjectID   uuid.UUID  `json:"subject_id"`
	Body        string     `json:"body"`
	SentAt      time.Time  `json:"sent_at"`
	ReadAt      *time.Time `json:"read_at" nullable:"true"`
}

// MyReminderNotification 是一条被汇总带上的通知。
type MyReminderNotification struct {
	ID          uuid.UUID  `json:"id"`
	Tier        string     `json:"tier" enum:"now,daily,weekly"`
	SubjectKind string     `json:"subject_kind"`
	SubjectID   uuid.UUID  `json:"subject_id"`
	Body        string     `json:"body"`
	SentAt      time.Time  `json:"sent_at"`
	ReadAt      *time.Time `json:"read_at" nullable:"true"`
}

// MyReminderList 是本人已发出的 AI 提醒，按话题最近一次发出时间倒序。
type MyReminderList struct {
	Items       []MyReminder `json:"items"`
	UnreadCount int64        `json:"unread_count"`
}

// MarkMyReminderReadInput 是要标为已读的话题父条。
type MarkMyReminderReadInput struct {
	ID uuid.UUID `json:"id" format:"uuid"`
}

// MarkMyReminderReadResult 是已读操作的结果。
type MarkMyReminderReadResult struct {
	ID uuid.UUID `json:"id"`
}

func listMyReminders(ctx context.Context, registry *ops.Registry, env ops.Env, _ *struct{}) (*MyReminderList, error) {
	storeID, staffID := env.Caller.StoreID, env.Caller.StaffID
	parents, err := env.Q.ListMyReminderParents(ctx, dbgen.ListMyReminderParentsParams{StoreID: storeID, RecipientID: staffID})
	if err != nil {
		return nil, err
	}
	unread, err := env.Q.CountMyUnreadReminders(ctx, dbgen.CountMyUnreadRemindersParams{StoreID: storeID, RecipientID: staffID})
	if err != nil {
		return nil, err
	}
	parentIDs := make([]uuid.UUID, len(parents))
	for i, parent := range parents {
		parentIDs[i] = parent.ID
	}
	replies, err := env.Q.ListMyReminderReplies(ctx, dbgen.ListMyReminderRepliesParams{
		StoreID: storeID, RecipientID: staffID, ParentIds: parentIDs,
	})
	if err != nil {
		return nil, err
	}
	byParent := map[uuid.UUID][]MyReminderReply{}
	for _, reply := range replies {
		if reply.ParentID == nil {
			continue
		}
		byParent[*reply.ParentID] = append(byParent[*reply.ParentID], MyReminderReply{
			ID: reply.ID, Tier: reply.Tier, SubjectKind: reply.SubjectKind, SubjectID: reply.SubjectID,
			Body: reply.Body, SentAt: reply.SentAt.Time, ReadAt: timePointer(reply.ReadAt),
		})
	}
	digestIDs := []uuid.UUID{}
	for _, parent := range parents {
		if parent.SubjectKind == SubjectDigest {
			digestIDs = append(digestIDs, parent.ID)
		}
	}
	digestItems := map[uuid.UUID][]MyReminderNotification{}
	if len(digestIDs) > 0 {
		rows, err := env.Q.ListMyDigestNotifications(ctx, dbgen.ListMyDigestNotificationsParams{
			StoreID: storeID, RecipientID: staffID, DigestIds: digestIDs,
			RowLimit: int32(digestNotificationLimit),
		})
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if row.DigestID == nil {
				continue
			}
			digestItems[*row.DigestID] = append(digestItems[*row.DigestID], MyReminderNotification{
				ID: row.ID, Tier: row.Tier, SubjectKind: row.SubjectKind, SubjectID: row.SubjectID,
				Body: row.Body, SentAt: row.SentAt.Time, ReadAt: timePointer(row.ReadAt),
			})
		}
	}
	// 汇总条目不带草稿：提醒编号里只放非汇总的话题父条，草稿一次查询取回。
	reminderIDs := make([]uuid.UUID, 0, len(parents))
	for _, parent := range parents {
		if parent.SubjectKind != SubjectDigest {
			reminderIDs = append(reminderIDs, parent.ID)
		}
	}
	pendingDrafts, err := drafts.PendingByReminders(ctx, registry, env, reminderIDs)
	if err != nil {
		return nil, err
	}
	// 交办同样只给非汇总的话题父条，按对象编号一次查询取回本人 open 的交办。
	subjectIDs := make([]uuid.UUID, 0, len(reminderIDs))
	for _, parent := range parents {
		if parent.SubjectKind != SubjectDigest {
			subjectIDs = append(subjectIDs, parent.SubjectID)
		}
	}
	myRequests := map[Subject]MyReminderRequest{}
	if len(subjectIDs) > 0 {
		rows, err := env.Q.ListMyOpenRequestsForSubjects(ctx, dbgen.ListMyOpenRequestsForSubjectsParams{
			StoreID: storeID, StaffID: staffID, SubjectIds: subjectIDs,
		})
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			options := requestOptions(row.Options)
			if options == nil {
				options = []string{}
			}
			myRequests[Subject{Kind: row.SubjectKind, ID: row.SubjectID}] = MyReminderRequest{ID: row.ID, Kind: row.Kind, Options: options}
		}
	}
	items := make([]MyReminder, 0, len(parents))
	for _, parent := range parents {
		replies := byParent[parent.ID]
		if replies == nil {
			replies = []MyReminderReply{}
		}
		notifications := digestItems[parent.ID]
		if notifications == nil {
			notifications = []MyReminderNotification{}
		}
		reminderDrafts := make([]MyReminderDraft, 0, len(pendingDrafts[parent.ID]))
		for _, draft := range pendingDrafts[parent.ID] {
			reminderDrafts = append(reminderDrafts, MyReminderDraft{ID: draft.ID, Summary: draft.Summary, Status: draft.Status, CanConfirm: draft.CanConfirm, HighRisk: draft.HighRisk})
		}
		var request *MyReminderRequest
		if found, ok := myRequests[Subject{Kind: parent.SubjectKind, ID: parent.SubjectID}]; ok {
			request = &found
		}
		items = append(items, MyReminder{
			ID: parent.ID, Tier: parent.Tier, SubjectKind: parent.SubjectKind, SubjectID: parent.SubjectID,
			Body: parent.Body, SentAt: parent.SentAt.Time, ReadAt: timePointer(parent.ReadAt), Replies: replies,
			Notifications: notifications, Drafts: reminderDrafts, Request: request,
		})
	}
	return &MyReminderList{Items: items, UnreadCount: unread}, nil
}

func markMyReminderRead(ctx context.Context, env ops.Env, in *MarkMyReminderReadInput) (*MarkMyReminderReadResult, error) {
	params := dbgen.GetMyReminderParentParams{ID: in.ID, StoreID: env.Caller.StoreID, RecipientID: env.Caller.StaffID}
	if _, err := env.Q.GetMyReminderParent(ctx, params); errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.ErrNotFound
	} else if err != nil {
		return nil, err
	}
	if err := env.Q.MarkMyReminderRead(ctx, dbgen.MarkMyReminderReadParams{
		Now: timestamp(env.Now), StoreID: env.Caller.StoreID, RecipientID: env.Caller.StaffID, ID: in.ID,
	}); err != nil {
		return nil, err
	}
	return &MarkMyReminderReadResult{ID: in.ID}, nil
}
