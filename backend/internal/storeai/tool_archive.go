package storeai

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// toolArchive 是 ai.Archive 的数据库实现（工单 #445）：超长工具结果存进 ai_tool_results，
// 归属是一个后台会话（sessionID）或一个员工对话（conversationID），二者给一个；读的时候同时带门店和归属做条件，
// 所以读不到别的会话、别的对话存的结果。
type toolArchive struct {
	tx             func(context.Context, func(*dbgen.Queries) error) error
	tenantID       uuid.UUID
	storeID        uuid.UUID
	sessionID      *uuid.UUID
	conversationID *uuid.UUID
	now            time.Time
}

// Save 存下一条工具结果的完整原文，返回编号。
func (a toolArchive) Save(ctx context.Context, toolCallID, content string) (uuid.UUID, error) {
	var id uuid.UUID
	err := a.tx(ctx, func(q *dbgen.Queries) error {
		var err error
		id, err = q.InsertAIToolResult(ctx, dbgen.InsertAIToolResultParams{
			TenantID: a.tenantID, StoreID: a.storeID, SessionID: a.sessionID, ConversationID: a.conversationID,
			ToolCallID: toolCallID, Content: content, CreatedAt: timestamp(a.now),
		})
		return err
	})
	return id, err
}

// Load 取回本归属下存过的完整原文；编号不存在或属于别的归属时返回给模型看的规则错误。
func (a toolArchive) Load(ctx context.Context, id uuid.UUID) (string, error) {
	var content string
	err := a.tx(ctx, func(q *dbgen.Queries) error {
		var err error
		if a.sessionID != nil {
			content, err = q.GetAISessionToolResult(ctx, dbgen.GetAISessionToolResultParams{StoreID: a.storeID, SessionID: a.sessionID, ID: id})
		} else {
			content, err = q.GetAIConversationToolResult(ctx, dbgen.GetAIConversationToolResultParams{StoreID: a.storeID, ConversationID: a.conversationID, ID: id})
		}
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ops.Rule("找不到这条工具结果的存档")
	}
	return content, err
}
