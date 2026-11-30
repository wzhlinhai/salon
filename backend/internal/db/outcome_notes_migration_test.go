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

func TestOutcomeNotesMigrationDown(t *testing.T) {
	s := optest.OpenShop(t)
	now := time.Now()
	customer := uuid.New()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO customers (id,tenant_id,store_id,created_by) VALUES ($1,$2,$3,$4)`, customer, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID)
	subject := uuid.New()
	dbtest.Exec(t, tx, `INSERT INTO ai_requests(tenant_id,store_id,to_staff_id,kind,subject_kind,subject_id,options,status,answer,answered_at,note,created_at) VALUES($1,$2,$3,'ask','coupon_redemption',$4,'["yes"]','answered','yes',$5,'说明',$5)`,
		s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, subject, now)
	dbtest.Exec(t, tx, `INSERT INTO ai_revisits(tenant_id,store_id,business_date,staff_id,customer_id,reason,script,status,handled_at,reaction) VALUES($1,$2,'2026-11-27',$3,$4,'lapsed','话术','done',$5,'booked')`,
		s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, customer, now)
	dbtest.Commit(t, tx)

	dbtest.MigrateDownTo(t, s.Pool, 74)
	var columns int
	tx = dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM information_schema.columns WHERE (table_name = 'ai_requests' AND column_name = 'note') OR (table_name = 'ai_revisits' AND column_name = 'reaction')`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if columns != 0 {
		t.Fatalf("columns still exist after down: %d", columns)
	}
	var requests, revisits int
	if err := tx.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM ai_requests), (SELECT count(*) FROM ai_revisits)`).Scan(&requests, &revisits); err != nil {
		t.Fatal(err)
	}
	if requests != 1 || revisits != 1 {
		t.Fatalf("down lost rows: requests=%d revisits=%d", requests, revisits)
	}
	_, err := tx.Exec(t.Context(), `UPDATE ai_requests SET note = '再写'`)
	dbtest.Rollback(t, tx)
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "42703" {
		t.Fatalf("update note after down = %v", err)
	}

	if err := db.MigrateUp(t.Context(), s.Pool); err != nil {
		t.Fatal(err)
	}
	tx = dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	dbtest.Exec(t, tx, `UPDATE ai_requests SET note = '再写'`)
	dbtest.Exec(t, tx, `UPDATE ai_revisits SET reaction = 'no_answer'`)
	dbtest.Commit(t, tx)
}
