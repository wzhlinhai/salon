package db_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

func migrateUp(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if err := db.MigrateUp(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
}

func requireTableRLS(t *testing.T, pool *pgxpool.Pool, tables ...string) {
	t.Helper()
	for _, table := range tables {
		if !tableExists(t, pool, table) {
			t.Fatalf("%s missing", table)
		}
		var rls bool
		if err := pool.QueryRow(t.Context(), `SELECT relrowsecurity FROM pg_class WHERE oid = ('public.' || $1)::regclass`, table).Scan(&rls); err != nil || !rls {
			t.Fatalf("%s row security = %v, err = %v", table, rls, err)
		}
	}
}

func requireTablePriv(t *testing.T, pool *pgxpool.Pool, table, priv string, want bool) {
	t.Helper()
	var got bool
	if err := pool.QueryRow(t.Context(), `SELECT has_table_privilege('salon_app', $1, $2)`, table, priv).Scan(&got); err != nil || got != want {
		t.Fatalf("%s salon_app %s = %v (err %v), want %v", table, priv, got, err, want)
	}
}

func columnExists(t *testing.T, pool *pgxpool.Pool, table, col string) bool {
	t.Helper()
	var ok bool
	if err := pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = $1 AND column_name = $2)`, table, col).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

func requireColumnPriv(t *testing.T, pool *pgxpool.Pool, table, col, priv string) {
	t.Helper()
	var ok bool
	if err := pool.QueryRow(t.Context(), `SELECT has_column_privilege('salon_app', $1, $2, $3)`, table, col, priv).Scan(&ok); err != nil || !ok {
		t.Fatalf("%s.%s salon_app %s = %v, err = %v", table, col, priv, ok, err)
	}
}

func migrateDownUntilTableGone(t *testing.T, pool *pgxpool.Pool, table string) {
	t.Helper()
	for steps := 0; tableExists(t, pool, table); steps++ {
		if steps == 50 {
			t.Fatalf("%s still exists after 50 down steps", table)
		}
		if err := db.MigrateDown(t.Context(), pool); err != nil {
			t.Fatal(err)
		}
	}
}

func assertMigrationRoundTrip(t *testing.T, pool *pgxpool.Pool, downTo int64, checkUp, checkDown func()) {
	t.Helper()
	checkUp()
	dbtest.MigrateDownTo(t, pool, downTo)
	checkDown()
	migrateUp(t, pool)
	checkUp()
}

func assertTableMigration(t *testing.T, downTo int64, table string, allowPrivs, denyPrivs []string) {
	t.Helper()
	pool := dbtest.NewPool(t)
	checkUp := func() {
		requireTableRLS(t, pool, table)
		for _, p := range allowPrivs {
			requireTablePriv(t, pool, table, p, true)
		}
		for _, p := range denyPrivs {
			requireTablePriv(t, pool, table, p, false)
		}
	}
	checkUp()
	if downTo > 0 {
		dbtest.MigrateDownTo(t, pool, downTo)
	} else {
		migrateDownUntilTableGone(t, pool, table)
	}
	if tableExists(t, pool, table) {
		t.Fatalf("%s still exists after down", table)
	}
	migrateUp(t, pool)
	checkUp()
}

func requirePgErr(t *testing.T, err error, code, constraint string) {
	t.Helper()
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || (code != "" && pe.Code != code) || (constraint != "" && pe.ConstraintName != constraint) {
		t.Fatalf("got %v, want SQLSTATE=%q constraint=%q", err, code, constraint)
	}
}

func requireExecPgErr(t *testing.T, pool *pgxpool.Pool, tenantID uuid.UUID, code, constraint, sql string, args ...any) {
	t.Helper()
	tx := dbtest.AppTx(t, pool, tenantID)
	_, err := tx.Exec(t.Context(), sql, args...)
	dbtest.Rollback(t, tx)
	requirePgErr(t, err, code, constraint)
}

func assertDeniedAppExecs(t *testing.T, pool *pgxpool.Pool, tenantID uuid.UUID, sqls ...string) {
	t.Helper()
	for _, sql := range sqls {
		requireExecPgErr(t, pool, tenantID, "42501", "", sql)
	}
}

func secondTenant(t *testing.T, pool *pgxpool.Pool) staff.BootstrapResult {
	t.Helper()
	other, err := staff.Bootstrap(t.Context(), pool, staff.BootstrapInput{
		TenantName: "第二家", StoreName: "第二家", OwnerName: "李老板", OwnerNumber: "001", OwnerAccount: "other", OwnerPassword: optest.OwnerPassword,
	})
	if err != nil {
		t.Fatal(err)
	}
	return other
}

func assertTenantUnique(t *testing.T, pool *pgxpool.Pool, tables ...string) {
	t.Helper()
	for _, table := range tables {
		var unique bool
		if err := pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid=$1::regclass AND contype='u' AND pg_get_constraintdef(oid)='UNIQUE (tenant_id, id)')`, table).Scan(&unique); err != nil || !unique {
			t.Fatalf("%s missing UNIQUE (tenant_id, id): %v", table, err)
		}
	}
}

func assertRequiredColumns(t *testing.T, pool *pgxpool.Pool, spec map[string][]string) {
	t.Helper()
	for table, columns := range spec {
		for _, column := range columns {
			var required bool
			if err := pool.QueryRow(t.Context(), "SELECT attnotnull FROM pg_attribute WHERE attrelid=$1::regclass AND attname=$2", table, column).Scan(&required); err != nil || !required {
				t.Fatalf("%s.%s must be NOT NULL: %v", table, column, err)
			}
		}
		var primary bool
		if err := pool.QueryRow(t.Context(), "SELECT EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid=$1::regclass AND contype='p' AND pg_get_constraintdef(oid)='PRIMARY KEY (id)')", table).Scan(&primary); err != nil || !primary {
			t.Fatalf("%s missing PRIMARY KEY (id): %v", table, err)
		}
	}
}

func assertAuditMigrationDown(t *testing.T, s *optest.Shop, downTo int64, droppedTables, droppedKinds, keptKinds []string) {
	t.Helper()
	insert := `INSERT INTO audit_log(tenant_id,store_id,actor_id,action,target_kind,target_id) VALUES($1,$2,$3,'migration_test',$4,$5)`
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	for _, kind := range append(append([]string(nil), droppedKinds...), keptKinds...) {
		dbtest.Exec(t, tx, insert, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, kind, uuid.New())
	}
	dbtest.Commit(t, tx)
	dbtest.MigrateDownTo(t, s.Pool, downTo)
	for _, table := range droppedTables {
		if tableExists(t, s.Pool, table) {
			t.Fatalf("%s still exists after down", table)
		}
	}
	var n int
	if err := s.Pool.QueryRow(t.Context(), "SELECT count(*) FROM audit_log WHERE target_kind = ANY($1)", droppedKinds).Scan(&n); err != nil || n != 0 {
		t.Fatalf("dropped audit rows after down = %d, err = %v", n, err)
	}
	if len(keptKinds) > 0 {
		if err := s.Pool.QueryRow(t.Context(), "SELECT count(*) FROM audit_log WHERE action='migration_test' AND target_kind = ANY($1)", keptKinds).Scan(&n); err != nil || n != len(keptKinds) {
			t.Fatalf("kept audit rows after down = %d, want %d, err = %v", n, len(keptKinds), err)
		}
	}
	for _, kind := range droppedKinds {
		requireExecPgErr(t, s.Pool, s.Res.TenantID, "23514", "audit_log_target_kind_check", insert, s.Res.TenantID, s.Res.StoreID, s.Res.OwnerID, kind, uuid.New())
	}
}
