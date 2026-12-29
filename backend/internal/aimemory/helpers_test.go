package aimemory_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func open(t *testing.T) *optest.Shop {
	t.Helper()
	return optest.OpenShop(t)
}

func inTenant[T any](t *testing.T, shop *optest.Shop, fn func(q *dbgen.Queries) (T, error)) T {
	t.Helper()
	var out T
	if err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		out, err = fn(q)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func ensureInbox(t *testing.T, shop *optest.Shop, staffID *uuid.UUID) dbgen.AiInbox {
	t.Helper()
	return inTenant(t, shop, func(q *dbgen.Queries) (dbgen.AiInbox, error) {
		return inboxevent.EnsureInbox(context.Background(), q, shop.Res.StoreID, staffID)
	})
}

func storeInbox(t *testing.T, shop *optest.Shop) dbgen.AiInbox {
	t.Helper()
	return ensureInbox(t, shop, nil)
}

func staffInbox(t *testing.T, shop *optest.Shop, staffID uuid.UUID) dbgen.AiInbox {
	t.Helper()
	return ensureInbox(t, shop, &staffID)
}

func waitLockWaiters(t *testing.T, shop *optest.Shop, want int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		waiting, err := dbtest.LockWaits(ctx, shop.Pool)
		if err != nil {
			t.Fatal(err)
		}
		if waiting >= want {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("expected at least %d lock waiters, observed %d", want, waiting)
		case <-ticker.C:
		}
	}
}
