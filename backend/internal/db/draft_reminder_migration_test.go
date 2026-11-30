package db_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/wzhlinhai/salon/backend/internal/db"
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
	var columns int
	tx = dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM information_schema.columns WHERE table_name = 'ai_drafts' AND column_name = 'reminder_id'`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if columns != 0 {
		t.Fatalf("reminder_id column still exists after down")
	}
	var drafts int
	if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM ai_drafts`).Scan(&drafts); err != nil {
		t.Fatal(err)
	}
	if drafts != 1 {
		t.Fatalf("down lost the draft: %d rows", drafts)
	}
	_, err := tx.Exec(t.Context(), `INSERT INTO ai_drafts(tenant_id,store_id,initiator,operation,utterance,params,original_params,summary,status,business_date,expires_at,created_at,reminder_id) VALUES($1,$2,$3,'create_customer','口述','{}','{}','摘要','pending','2026-11-27',$4,$4,$5)`,
		s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, now, outboxID)
	dbtest.Rollback(t, tx)
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "42703" {
		t.Fatalf("insert with reminder_id after down = %v", err)
	}

	if err := db.MigrateUp(t.Context(), s.Pool); err != nil {
		t.Fatal(err)
	}
	tx = dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	dbtest.Exec(t, tx, insert, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, now, outboxID)
	dbtest.Commit(t, tx)
}
