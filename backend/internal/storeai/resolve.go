package storeai

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
)

// ResolveSubject 转发到收件箱事件接缝。
func ResolveSubject(ctx context.Context, q *dbgen.Queries, now time.Time, storeID uuid.UUID, subject Subject) error {
	return inboxevent.ResolveSubject(ctx, q, now, storeID, subject)
}
