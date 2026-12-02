package storeai

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// subRunStore 是 ai.SubRunStore 的数据库实现（工单 #447）：子运行存进 ai_subruns，
// 归属是一个后台会话（sessionID）或一个员工对话（conversationID），二者给一个；读写都带门店和归属做条件。
type subRunStore struct {
	tx             func(context.Context, func(*dbgen.Queries) error) error
	tenantID       uuid.UUID
	storeID        uuid.UUID
	sessionID      *uuid.UUID
	conversationID *uuid.UUID
	now            time.Time
}

// Open 按父调用编号找回子运行；没有就新开一行。
func (s subRunStore) Open(ctx context.Context, parentToolCallID, task string) (ai.SubRun, error) {
	var out ai.SubRun
	err := s.tx(ctx, func(q *dbgen.Queries) error {
		var id uuid.UUID
		var messages []byte
		var storedTask, status, conclusion string
		var err error
		if s.sessionID != nil {
			var row dbgen.GetAISessionSubRunRow
			row, err = q.GetAISessionSubRun(ctx, dbgen.GetAISessionSubRunParams{StoreID: s.storeID, SessionID: s.sessionID, ParentToolCallID: parentToolCallID})
			id, storedTask, messages, status, conclusion = row.ID, row.Task, row.Messages, row.Status, row.Conclusion
		} else {
			var row dbgen.GetAIConversationSubRunRow
			row, err = q.GetAIConversationSubRun(ctx, dbgen.GetAIConversationSubRunParams{StoreID: s.storeID, ConversationID: s.conversationID, ParentToolCallID: parentToolCallID})
			id, storedTask, messages, status, conclusion = row.ID, row.Task, row.Messages, row.Status, row.Conclusion
		}
		if errors.Is(err, pgx.ErrNoRows) {
			id, err = q.InsertAISubRun(ctx, dbgen.InsertAISubRunParams{
				TenantID: s.tenantID, StoreID: s.storeID, SessionID: s.sessionID, ConversationID: s.conversationID,
				ParentToolCallID: parentToolCallID, Task: task, Now: timestamp(s.now),
			})
			out = ai.SubRun{ID: id, Task: task}
			return err
		}
		if err != nil {
			return err
		}
		out = ai.SubRun{ID: id, Task: storedTask, Done: status == "done", Conclusion: conclusion}
		return json.Unmarshal(messages, &out.Messages)
	})
	return out, err
}

// Save 写子运行的当前消息、状态和结论。
func (s subRunStore) Save(ctx context.Context, id uuid.UUID, messages []ai.Message, status, conclusion string) error {
	saved, err := json.Marshal(messages)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(q *dbgen.Queries) error {
		return q.SaveAISubRun(ctx, dbgen.SaveAISubRunParams{StoreID: s.storeID, ID: id, Messages: saved, Status: status, Conclusion: conclusion, Now: timestamp(s.now)})
	})
}
