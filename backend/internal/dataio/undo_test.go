package dataio_test

import (
	"net/http"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestUndoRestoresSnapshotAndAllowsReimport(t *testing.T) {
	f := open(t)
	tables := []string{"customers", "cards", "card_items", "card_ledger", "card_count_ledger", "card_points_ledger", "performance_entries", "guest_visits"}
	before := dbtest.Snapshot(t, f.Pool, f.Res.TenantID, tables...)
	batch, _ := f.previewDefault()
	f.commit(batch)
	if n := f.count("SELECT count(*) FROM cards"); n != 2 {
		t.Fatal(n)
	}
	if out := f.call("undo_import", map[string]any{"batch_id": batch}); out["status"] != "undone" {
		t.Fatal(out)
	}
	if after := dbtest.Snapshot(t, f.Pool, f.Res.TenantID, tables...); after != before {
		t.Fatalf("undo did not restore snapshot\nbefore=%s\nafter=%s", before, after)
	}
	if n := f.count("SELECT count(*) FROM audit_log WHERE target_kind='import_batch' AND action='undo_import'"); n != 1 {
		t.Fatalf("undo audit = %d", n)
	}
	// 手机号释放后，同一文件可以重新导入并提交。
	again, _ := f.previewDefault()
	f.commit(again)
	if n := f.count("SELECT count(*) FROM cards"); n != 2 {
		t.Fatal(n)
	}
}

func TestUndoRefusedAfterCustomerGotOrder(t *testing.T) {
	f, ids := imported(t)
	f.call("open_order", map[string]any{"customer_id": ids.customer, "gender": "female", "designated": false, "items": []any{}})
	requireUndoBlocked(t, f, ids.batch, "已有单据")
	if n := f.count("SELECT count(*) FROM cards"); n != 2 {
		t.Fatal(n)
	}
}

func TestUndoRefusedAfterCardLedgerEntry(t *testing.T) {
	f, ids := imported(t)
	f.call("recharge_card", map[string]any{"card_id": ids.stored, "principal": "1", "bonus": "0", "sales_staff_ids": []any{f.Res.OwnerID}, "payments": []any{map[string]any{"method": "cash", "amount": "1"}}})
	requireUndoBlocked(t, f, ids.batch, "有其他余额流水")
}

func TestUndoRefusedAfterCustomerEdit(t *testing.T) {
	f, ids := imported(t)
	f.call("update_customer_profile", map[string]any{"id": ids.customer, "name": "改过"})
	optest.RequireRejected(t, f.Call(t, f.Owner, "undo_import", map[string]any{"batch_id": ids.batch}, 0), http.StatusConflict, "已被修改")
}

func TestUndoRejectsNonCommittedBatch(t *testing.T) {
	f := open(t)
	batch, _ := f.previewDefault()
	optest.RequireRejected(t, f.Call(t, f.Owner, "undo_import", map[string]any{"batch_id": batch}, 0), http.StatusConflict, "只能撤销已提交的导入批次")
}

func TestCommitRejectsCommittedBatch(t *testing.T) {
	f := open(t)
	batch, _ := f.previewDefault()
	f.commit(batch)
	optest.RequireRejected(t, f.Call(t, f.Owner, "commit_import", map[string]any{"batch_id": batch}, 0), http.StatusConflict, "只能提交预览状态的导入批次")
}
