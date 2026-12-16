package db_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestDraftReminderMigrationDown(t *testing.T) {
	s := optest.OpenShop(t)
	now := time.Now()
	var outboxID uuid.UUID
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	if err := tx.QueryRow(t.Context(), `INSERT INTO ai_outbox(tenant_id,store_id,recipient_id,tier,subject_kind,subject_id,body,status,queued_at) VALUES($1,$2,$3,'now','coupon_redemption',$4,'提醒','queued',$5) RETURNING id`,
		s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, uuid.New(), now).Scan(&outboxID); err != nil {
		t.Fatal(err)
	}
	insert := `INSERT INTO ai_drafts(tenant_id,store_id,initiator,operation,utterance,params,original_params,summary,status,business_date,expires_at,created_at,reminder_id) VALUES($1,$2,$3,'create_customer','口述','{}','{}','摘要','pending','2026-11-27',$4,$4,$5)`
	dbtest.Exec(t, tx, insert, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, now, outboxID)
	dbtest.Commit(t, tx)

	dbtest.MigrateDownTo(t, s.Pool, 73)
	if columnExists(t, s.Pool, "ai_drafts", "reminder_id") {
		t.Fatal("reminder_id column still exists after down")
	}
	if drafts := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_drafts", ""); drafts != 1 {
		t.Fatalf("down lost the draft: %d rows", drafts)
	}
	requireExecPgErr(t, s.Pool, s.Res.TenantID, "42703", "", insert, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, now, outboxID)

	migrateUp(t, s.Pool)
	dbtest.ExecTenant(t, s.Pool, s.Res.TenantID, insert, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, now, outboxID)
}
