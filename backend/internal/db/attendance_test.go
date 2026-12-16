package db_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestAttendanceConstraints(t *testing.T) {
	s := optest.OpenShop(t)
	other := secondTenant(t, s.Pool)
	shiftSQL := `INSERT INTO shifts(tenant_id,store_id,name,start_time,end_time,created_by) VALUES($1,$2,'班次','09:00','18:00',$3) RETURNING id`
	insertShift := func(tenantID, storeID, ownerID uuid.UUID) uuid.UUID {
		tx := dbtest.AppTx(t, s.Pool, tenantID)
		var id uuid.UUID
		if err := tx.QueryRow(t.Context(), shiftSQL, tenantID, storeID, ownerID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		dbtest.Commit(t, tx)
		return id
	}
	shift := insertShift(s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID)
	foreignShift := insertShift(other.TenantID, other.StoreID, other.OwnerID)
	for _, tc := range []struct{ name, sql string }{
		{"name empty", strings.Replace(shiftSQL, "'班次'", "''", 1)},
		{"name length", strings.Replace(shiftSQL, "'班次'", "'"+strings.Repeat("名", 21)+"'", 1)},
		{"equal times", strings.Replace(shiftSQL, "'09:00'", "'18:00'", 1)},
		{"reverse times", strings.Replace(shiftSQL, "'09:00'", "'19:00'", 1)},
		{"start seconds", strings.Replace(shiftSQL, "'09:00'", "'09:00:01'", 1)},
		{"end seconds", strings.Replace(shiftSQL, "'18:00'", "'18:00:00.1'", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireExecPgErr(t, s.Pool, s.Res.TenantID, "23514", "", tc.sql, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID)
		})
	}
	requireExecPgErr(t, s.Pool, s.Res.TenantID, "23505", "", shiftSQL, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID)
	assignment := `INSERT INTO staff_shifts(tenant_id,store_id,staff_id,shift_id,effective_from,saved_by) VALUES($1,$2,$3,$4,'2026-06-12',$5)`
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	dbtest.Exec(t, tx, assignment, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, shift, s.Res.OwnerID)
	dbtest.Exec(t, tx, assignment, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, nil, s.Res.OwnerID)
	dbtest.Commit(t, tx)
	for _, tc := range []struct {
		name, sql, code string
		args            []any
	}{
		{"shift store FK", strings.Replace(shiftSQL, "'班次'", "'新班次'", 1), "23503", []any{s.Res.TenantID, other.StoreID, s.Res.OwnerID}},
		{"shift creator FK", strings.Replace(shiftSQL, "'班次'", "'新班次'", 1), "23503", []any{s.Res.TenantID, s.Res.StoreID, other.OwnerID}},
		{"shift write RLS", strings.TrimSuffix(strings.Replace(shiftSQL, "'班次'", "'写入隔离'", 1), " RETURNING id"), "42501", []any{other.TenantID, other.StoreID, other.OwnerID}},
		{"assignment store FK", assignment, "23503", []any{s.Res.TenantID, other.StoreID, s.Res.OwnerID, shift, s.Res.OwnerID}},
		{"assignment staff FK", assignment, "23503", []any{s.Res.TenantID, s.Res.StoreID, other.OwnerID, shift, s.Res.OwnerID}},
		{"assignment actor FK", assignment, "23503", []any{s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, shift, other.OwnerID}},
		{"assignment shift FK", assignment, "23503", []any{s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, foreignShift, s.Res.OwnerID}},
		{"assignment write RLS", assignment, "42501", []any{other.TenantID, other.StoreID, other.OwnerID, foreignShift, other.OwnerID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireExecPgErr(t, s.Pool, s.Res.TenantID, tc.code, "", tc.sql, tc.args...)
		})
	}
	for table, want := range map[string]int{"shifts": 1, "staff_shifts": 0} {
		if n := dbtest.Count(t, s.Pool, other.TenantID, table, ""); n != want {
			t.Fatal(table, n, want)
		}
	}
	for _, tc := range []struct {
		tenant uuid.UUID
		want   int64
	}{{other.TenantID, 0}, {s.Res.TenantID, 1}} {
		tx := dbtest.AppTx(t, s.Pool, tc.tenant)
		tag, err := tx.Exec(t.Context(), "UPDATE shifts SET active=false WHERE id=$1", shift)
		dbtest.Rollback(t, tx)
		if err != nil || tag.RowsAffected() != tc.want {
			t.Fatal(tag, err)
		}
	}
	assertDeniedAppExecs(t, s.Pool, s.Res.TenantID,
		"UPDATE shifts SET start_time='08:00'", "UPDATE shifts SET end_time='19:00'", "UPDATE shifts SET name='新名'",
		"DELETE FROM shifts", "UPDATE staff_shifts SET effective_from='2026-06-13'", "DELETE FROM staff_shifts")
	assertTenantUnique(t, s.Pool, "shifts", "staff_shifts")
}

func TestAttendanceRequiredColumns(t *testing.T) {
	assertRequiredColumns(t, optest.OpenShop(t).Pool, map[string][]string{
		"shifts":       {"tenant_id", "store_id", "id", "name", "start_time", "end_time", "active", "created_by", "created_at"},
		"staff_shifts": {"tenant_id", "store_id", "id", "staff_id", "effective_from", "saved_by", "saved_at"},
	})
}

func TestAttendanceMigrationDown(t *testing.T) {
	assertAuditMigrationDown(t, optest.OpenShop(t), 35, []string{"shifts", "staff_shifts"}, []string{"shift", "staff_shift"}, []string{"payroll_month"})
}
