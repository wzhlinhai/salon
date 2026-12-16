package dataio_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
)

func TestImportKindIsNotSalePerformance(t *testing.T) {
	f := open(t)
	before := dbtest.Snapshot(t, f.Pool, f.Res.TenantID, "performance_entries", "guest_visits")
	batch, _ := f.previewDefault()
	f.commit(batch)
	if after := dbtest.Snapshot(t, f.Pool, f.Res.TenantID, "performance_entries", "guest_visits"); after != before {
		t.Fatal("import changed performance or guest visits")
	}
	today := time.Now().Format(time.DateOnly)
	perf := f.call("list_performance", map[string]any{"date_from": today, "date_to": today, "kind": "sale"})
	for _, raw := range perf["totals"].([]any) {
		total := raw.(map[string]any)
		if total["kind"] == "sale" && (total["amount"] != "0" || total["paid_amount"] != "0") {
			t.Fatalf("sale total after import = %v", total)
		}
	}
	commission := f.call("list_commissions", map[string]any{"date_from": today, "date_to": today, "source": "sale"})
	if commission["total"] != "0" && commission["total"] != "0.00" {
		t.Fatalf("sale commission after import = %v", commission["total"])
	}
}

func TestCommitIsAtomic(t *testing.T) {
	f := open(t)
	batch, _ := f.previewDefault()
	ctx := t.Context()
	if _, err := f.Pool.Exec(ctx, `CREATE OR REPLACE FUNCTION dataio_fail_import() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.kind = 'import' THEN
        RAISE EXCEPTION 'forced import failure';
    END IF;
    RETURN NEW;
END $$;`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Pool.Exec(ctx, `CREATE TRIGGER dataio_fail_import BEFORE INSERT ON card_ledger FOR EACH ROW EXECUTE FUNCTION dataio_fail_import()`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.Pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS dataio_fail_import ON card_ledger`)
		_, _ = f.Pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS dataio_fail_import()`)
	})
	tables := []string{"customers", "cards", "card_ledger", "card_items", "card_count_ledger", "card_points_ledger"}
	before := dbtest.Snapshot(t, f.Pool, f.Res.TenantID, tables...)
	if r := f.Call(t, f.Owner, "commit_import", map[string]any{"batch_id": batch}, 0); r.Status != http.StatusInternalServerError {
		t.Fatalf("commit = %d %v", r.Status, r.Body)
	}
	if after := dbtest.Snapshot(t, f.Pool, f.Res.TenantID, tables...); after != before {
		t.Fatal("failed commit left partial writes")
	}
	if n := f.count("SELECT count(*) FROM import_batches WHERE status='previewed'"); n != 1 {
		t.Fatal(n)
	}
}

func TestImportMigrationDown(t *testing.T) {
	f, ids := imported(t)
	zero := workbook(t,
		sheetWith(customerHeader, []string{"C0", "用完的次卡", "13700131111", ""}),
		sheetWith(storedHeader),
		sheetWith(countHeader, []string{"K0", "C0", "剪发十次", "剪发", "0", "0", ""}),
		sheetWith(summaryHeader, []string{"1", "0", "0", "0", "1"}))
	r := f.upload(f.Owner, zero, "zero-count.xlsx")
	if r.Status != http.StatusOK {
		t.Fatal(r)
	}
	f.commit(r.Body["id"].(string))
	zeroCard := dbtest.QueryScalar[string](t, f.Pool, f.Res.TenantID,
		`SELECT ci.card_id::text FROM card_items ci JOIN cards c ON c.id=ci.card_id WHERE c.card_type_id=$1 AND ci.paid_count_opened=0`, f.countType)
	dbtest.MigrateDownTo(t, f.Pool, 42)
	if opened := dbtest.QueryScalar[int](t, f.Pool, f.Res.TenantID, "SELECT paid_count_opened FROM card_items WHERE card_id=$1", zeroCard); opened != 1 {
		t.Fatalf("zero count after down = %d", opened)
	}
	for _, table := range []string{"import_batches", "import_batch_rows", "import_batch_records"} {
		var name *string
		if err := f.Pool.QueryRow(t.Context(), "SELECT to_regclass($1)::text", table).Scan(&name); err != nil || name != nil {
			t.Fatalf("%s still exists: %v %v", table, name, err)
		}
	}
	for _, tc := range []struct {
		sql, constraint string
		args            []any
	}{
		{`INSERT INTO card_ledger (tenant_id,store_id,card_id,kind,principal_before,principal_delta,principal_after,bonus_before,bonus_delta,bonus_after,business_date,actor_id) VALUES ($1,$2,$3,'import',0,0,0,0,0,0,'2020-01-01',$4)`, "card_ledger_kind_check", []any{f.Res.TenantID, f.Res.StoreID, ids.stored, f.Res.OwnerID}},
		{`INSERT INTO audit_log(tenant_id,store_id,actor_id,action,target_kind,target_id) VALUES($1,$2,$3,'test','import_batch',$4)`, "audit_log_target_kind_check", []any{f.Res.TenantID, f.Res.StoreID, f.Res.OwnerID, ids.stored}},
	} {
		tx := dbtest.AppTx(t, f.Pool, f.Res.TenantID)
		_, err := tx.Exec(t.Context(), tc.sql, tc.args...)
		dbtest.Rollback(t, tx)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.ConstraintName != tc.constraint {
			t.Fatalf("want constraint %s, got %v", tc.constraint, err)
		}
	}
}
