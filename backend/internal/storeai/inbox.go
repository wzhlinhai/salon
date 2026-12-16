package storeai

import (
	"context"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
)

// EnsureInbox 转发到收件箱事件接缝。
func EnsureInbox(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, staffID *uuid.UUID) (dbgen.AiInbox, error) {
	return inboxevent.EnsureInbox(ctx, q, storeID, staffID)
}
