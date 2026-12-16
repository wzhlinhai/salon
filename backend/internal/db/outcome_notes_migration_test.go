package db_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestOutcomeNotesMigrationDown(t *testing.T) {
	s := optest.OpenShop(t)
	now := time.Now()
	customer, subject := uuid.New(), uuid.New()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO customers (id,tenant_id,store_id,created_by) VALUES ($1,$2,$3,$4)`, customer, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID)
	dbtest.Exec(t, tx, `INSERT INTO ai_requests(tenant_id,store_id,to_staff_id,kind,subject_kind,subject_id,options,status,answer,answered_at,note,created_at) VALUES($1,$2,$3,'ask','coupon_redemption',$4,'["yes"]','answered','yes',$5,'说明',$5)`,
		s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, subject, now)
	dbtest.Exec(t, tx, `INSERT INTO ai_revisits(tenant_id,store_id,business_date,staff_id,customer_id,reason,script,status,handled_at,reaction) VALUES($1,$2,'2026-11-27',$3,$4,'lapsed','话术','done',$5,'booked')`,
		s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, customer, now)
	dbtest.Commit(t, tx)

	dbtest.MigrateDownTo(t, s.Pool, 74)
	if columnExists(t, s.Pool, "ai_requests", "note") || columnExists(t, s.Pool, "ai_revisits", "reaction") {
		t.Fatal("columns still exist after down")
	}
	if reqs, rev := dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_requests", ""), dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_revisits", ""); reqs != 1 || rev != 1 {
		t.Fatalf("down lost rows: requests=%d revisits=%d", reqs, rev)
	}
	requireExecPgErr(t, s.Pool, s.Res.TenantID, "42703", "", `UPDATE ai_requests SET note = '再写'`)

	migrateUp(t, s.Pool)
	tx = dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	dbtest.Exec(t, tx, `UPDATE ai_requests SET note = '再写'`)
	dbtest.Exec(t, tx, `UPDATE ai_revisits SET reaction = 'no_answer'`)
	dbtest.Commit(t, tx)
}
