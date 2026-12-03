package db_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// 00084 清掉已停用员工遗留的队列成员行，在职成员和历史轮牌行不动。
func TestDeactivatedStaffQueueMembersMigration(t *testing.T) {
	s := optest.OpenShop(t)
	gone, _ := s.Hire("离职", "301", "gone")
	kept, _ := s.Hire("在职", "302", "kept")
	dbtest.MigrateDownTo(t, s.Pool, 83)
	queue := uuid.New()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO rotation_queues (id,tenant_id,store_id,name,created_by) VALUES ($1,$2,$3,'剪发牌',$4)`, queue, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID)
	dbtest.Exec(t, tx, `INSERT INTO rotation_members (tenant_id,store_id,queue_id,staff_id,sort_order) VALUES ($1,$2,$3,$4,1),($1,$2,$3,$5,2)`, s.Res.TenantID, s.Res.StoreID, queue, gone, kept)
	dbtest.Exec(t, tx, `INSERT INTO rotation_turns (tenant_id,store_id,queue_id,business_date,staff_id,position,status) VALUES ($1,$2,$3,'2026-06-11',$4,1,'off')`, s.Res.TenantID, s.Res.StoreID, queue, gone)
	dbtest.Exec(t, tx, `UPDATE staff SET active = false, deactivated_at = now() WHERE id = $1`, gone)
	dbtest.Commit(t, tx)

	if err := db.MigrateUp(t.Context(), s.Pool); err != nil {
		t.Fatal(err)
	}
	tx = dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	var members, goneMembers, turns int
	if err := tx.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM rotation_members WHERE queue_id = $1), (SELECT count(*) FROM rotation_members WHERE staff_id = $2), (SELECT count(*) FROM rotation_turns WHERE staff_id = $2)`, queue, gone).Scan(&members, &goneMembers, &turns); err != nil {
		t.Fatal(err)
	}
	if members != 1 || goneMembers != 0 || turns != 1 {
		t.Fatalf("members=%d goneMembers=%d turns=%d", members, goneMembers, turns)
	}
}
