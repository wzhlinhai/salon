package groupbuy

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

func revocableUntil(platform string, redeemedAt time.Time) *time.Time {
	if platform != "douyin" {
		return nil
	}
	until := redeemedAt.Add(inboxevent.DouyinRevokeWindow)
	return &until
}

func couponSubject(id uuid.UUID) inboxevent.Subject {
	return inboxevent.Subject{Kind: inboxevent.SubjectCouponRedemption, ID: id}
}

func emitCouponEvent(ctx context.Context, env ops.Env, kind, sourceKey string, id uuid.UUID, payload map[string]any) error {
	q, tenantID, storeID, now := env.Q, env.Caller.TenantID, env.Caller.StoreID, env.Now
	inbox, err := inboxevent.EnsureInbox(ctx, q, storeID, nil)
	if err != nil {
		return err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	emitted, err := inboxevent.Emit(ctx, q, now, inboxevent.EmitInput{
		TenantID: tenantID, StoreID: storeID, InboxID: inbox.ID,
		Kind: kind, SourceKey: sourceKey, Subject: couponSubject(id), Payload: body,
	})
	if err != nil {
		return err
	}
	if emitted {
		env.AfterCommit(inboxevent.Wake)
	}
	return nil
}

func emitCouponRedeemed(ctx context.Context, env ops.Env, row dbgen.CouponRedemption) error {
	payload := map[string]any{
		"redemption_id":   row.ID,
		"platform":        row.Platform,
		"redeemed_by":     row.RedeemedBy,
		"redeemed_at":     row.RedeemedAt.Time,
		"revocable_until": revocableUntil(row.Platform, row.RedeemedAt.Time),
	}
	return emitCouponEvent(ctx, env, inboxevent.EventCouponRedeemed, "coupon_redeemed:"+row.ID.String(), row.ID, payload)
}

func emitCouponRevoked(ctx context.Context, env ops.Env, row dbgen.CouponRedemption) error {
	if err := inboxevent.ResolveSubject(ctx, env.Q, env.Now, row.StoreID, couponSubject(row.ID)); err != nil {
		return err
	}
	payload := map[string]any{
		"redemption_id": row.ID,
		"revoked_at":    row.RevokedAt.Time,
	}
	return emitCouponEvent(ctx, env, inboxevent.EventCouponRevoked, "coupon_revoked:"+row.ID.String(), row.ID, payload)
}

func emitCouponLinked(ctx context.Context, env ops.Env, row dbgen.CouponRedemption) error {
	if err := inboxevent.ResolveSubject(ctx, env.Q, env.Now, row.StoreID, couponSubject(row.ID)); err != nil {
		return err
	}
	payload := map[string]any{
		"redemption_id": row.ID,
		"order_id":      row.OrderID,
		"linked_at":     row.LinkedAt.Time,
	}
	return emitCouponEvent(ctx, env, inboxevent.EventCouponLinked,
		fmt.Sprintf("coupon_linked:%s:%d", row.ID, row.LinkedAt.Time.UnixNano()), row.ID, payload)
}

func emitCouponUnlinked(ctx context.Context, env ops.Env, id, orderID uuid.UUID) error {
	emitted, err := inboxevent.EmitCouponUnlinked(ctx, env.Q, env.Caller.TenantID, env.Caller.StoreID, env.Now, id, orderID)
	if err != nil {
		return err
	}
	if emitted {
		env.AfterCommit(inboxevent.Wake)
	}
	return nil
}
