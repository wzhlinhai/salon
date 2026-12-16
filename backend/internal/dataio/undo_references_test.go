package dataio_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

type importedIDs struct {
	batch    string
	customer string
	stored   string
	count    string
}

func imported(t *testing.T) (*fixture, importedIDs) {
	t.Helper()
	f := open(t)
	batch, _ := f.previewDefault()
	f.commit(batch)
	return f, importedIDs{
		batch:    batch,
		customer: dbtest.QueryScalar[string](t, f.Pool, f.Res.TenantID, "SELECT id::text FROM customers WHERE phone='13700139999'"),
		stored:   dbtest.QueryScalar[string](t, f.Pool, f.Res.TenantID, "SELECT id::text FROM cards WHERE card_type_id=$1", f.storedType),
		count:    dbtest.QueryScalar[string](t, f.Pool, f.Res.TenantID, "SELECT id::text FROM cards WHERE card_type_id=$1", f.countType),
	}
}

func requireUndoBlocked(t *testing.T, f *fixture, batch, want string) {
	t.Helper()
	r := f.Call(t, f.Owner, "undo_import", map[string]any{"batch_id": batch}, 0)
	if r.Status != http.StatusConflict || !strings.Contains(r.Detail(), "不能撤销这次导入：") || !strings.Contains(r.Detail(), want) {
		t.Fatalf("undo = %d %q, want %q", r.Status, r.Detail(), want)
	}
}

func TestUndoReferenceBranches(t *testing.T) {
	cases := []struct {
		name, want string
		setup      func(t *testing.T, f *fixture, ids importedIDs)
	}{
		{"debt", "已有欠款", func(t *testing.T, f *fixture, ids importedIDs) {
			dbtest.ExecTenant(t, f.Pool, f.Res.TenantID, `INSERT INTO debts (tenant_id,store_id,customer_id,amount,business_date,recorded_by) VALUES ($1,$2,$3,1,'2020-01-01',$4)`, f.Res.TenantID, f.Res.StoreID, ids.customer, f.Res.OwnerID)
		}},
		{"red packet", "已有红包", func(t *testing.T, f *fixture, ids importedIDs) {
			dbtest.ExecTenant(t, f.Pool, f.Res.TenantID, `INSERT INTO red_packets (tenant_id,store_id,customer_id,kind,face_value,expires_on,business_date,issued_by) VALUES ($1,$2,$3,'gift',1,'2030-01-01','2020-01-01',$4)`, f.Res.TenantID, f.Res.StoreID, ids.customer, f.Res.OwnerID)
		}},
		{"safety label", "已有安全标签", func(t *testing.T, f *fixture, ids importedIDs) {
			dbtest.ExecTenant(t, f.Pool, f.Res.TenantID, `INSERT INTO customer_safety_labels (tenant_id,store_id,customer_id,kind,source,observed_on,recorded_by) VALUES ($1,$2,$3,'allergy','customer_said','2020-01-01',$4)`, f.Res.TenantID, f.Res.StoreID, ids.customer, f.Res.OwnerID)
		}},
		{"other card", "还有其他卡", func(t *testing.T, f *fixture, ids importedIDs) {
			f.call("open_card", map[string]any{"customer_id": ids.customer, "card_type_id": f.storedType, "principal": "5", "bonus": "0", "sales_staff_ids": []any{f.Res.OwnerID}, "payments": []any{map[string]any{"method": "cash", "amount": "5"}}})
		}},
		{"adjustment", "有调整单", func(t *testing.T, f *fixture, ids importedIDs) {
			dbtest.ExecTenant(t, f.Pool, f.Res.TenantID, `INSERT INTO card_adjustments (tenant_id,store_id,card_id,reason,expires_before,expires_after,expiry_changed,business_date,actor_id) VALUES ($1,$2,$3,'调整','2030-01-01','2031-01-01',true,'2020-01-01',$4)`, f.Res.TenantID, f.Res.StoreID, ids.stored, f.Res.OwnerID)
		}},
		{"upgrade", "有升级记录", func(t *testing.T, f *fixture, ids importedIDs) {
			dbtest.ExecTenant(t, f.Pool, f.Res.TenantID, `INSERT INTO card_upgrades (tenant_id,store_id,card_id,type_before,type_after,trigger,business_date,actor_id) VALUES ($1,$2,$3,$4,$5,'manual','2020-01-01',$6)`, f.Res.TenantID, f.Res.StoreID, ids.stored, f.storedType, f.countType, f.Res.OwnerID)
		}},
		{"refund", "有退款记录", func(t *testing.T, f *fixture, ids importedIDs) {
			dbtest.ExecTenant(t, f.Pool, f.Res.TenantID, `INSERT INTO card_refunds (tenant_id,store_id,card_id,method,principal,bonus,counts_amount,bonus_policy,bonus_deducted,fee_percent,fee,amount,business_date,refunded_by) VALUES ($1,$2,$3,'cash',0,0,0,'forfeit',0,0,0,0,'2020-01-01',$4)`, f.Res.TenantID, f.Res.StoreID, ids.stored, f.Res.OwnerID)
		}},
		{"transfer", "有转余额记录", func(t *testing.T, f *fixture, ids importedIDs) {
			fromLedger := dbtest.QueryScalar[string](t, f.Pool, f.Res.TenantID, "SELECT id::text FROM card_ledger WHERE card_id=$1 AND kind='import'", ids.stored)
			toLedger := dbtest.QueryScalar[string](t, f.Pool, f.Res.TenantID, "SELECT id::text FROM card_ledger WHERE card_id=$1 AND kind='import'", ids.count)
			dbtest.ExecTenant(t, f.Pool, f.Res.TenantID, `INSERT INTO card_transfers (tenant_id,store_id,from_card_id,to_card_id,reason,from_ledger_id,to_ledger_id,business_date,actor_id) VALUES ($1,$2,$3,$4,'转余额',$5,$6,'2020-01-01',$7)`, f.Res.TenantID, f.Res.StoreID, ids.stored, ids.count, fromLedger, toLedger, f.Res.OwnerID)
		}},
		{"appointment", "已有预约", func(t *testing.T, f *fixture, ids importedIDs) {
			f.SetNow(optest.At("2026-06-12", 12, 0))
			f.call("create_appointment", map[string]any{"customer_id": ids.customer, "staff_id": f.Res.OwnerID, "starts_at": optest.At("2026-06-12", 13, 0)})
		}},
		{"merged", "已合并", func(t *testing.T, f *fixture, ids importedIDs) {
			f.call("merge_customers", map[string]any{"keep_id": f.nativeCustomer, "merged_id": ids.customer})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, ids := imported(t)
			tc.setup(t, f, ids)
			requireUndoBlocked(t, f, ids.batch, tc.want)
			if tc.name == "appointment" {
				if n := f.count("SELECT count(*) FROM appointments"); n != 1 {
					t.Fatalf("appointments after rejected undo = %d, want 1", n)
				}
				if n := f.count("SELECT count(*) FROM customers WHERE id=$1", ids.customer); n != 1 {
					t.Fatalf("customer after rejected undo = %d, want 1", n)
				}
			}
		})
	}
}

func TestUndoWaitsForConcurrentReferenceAndReturns409(t *testing.T) {
	f, ids := imported(t)
	tx := dbtest.AppTx(t, f.Pool, f.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO debts (tenant_id,store_id,customer_id,amount,business_date,recorded_by) VALUES ($1,$2,$3,1,'2020-01-01',$4)`, f.Res.TenantID, f.Res.StoreID, ids.customer, f.Res.OwnerID)
	done := make(chan optest.Result, 1)
	go func() {
		done <- f.HTTPWithToken(t, f.Owner, "undo_import", map[string]any{"batch_id": ids.batch})
	}()
	dbtest.WaitForLockWait(t, f.Pool)
	dbtest.Commit(t, tx)
	r := optest.WaitResult(t, done, http.StatusConflict)
	if !strings.Contains(r.Detail(), "已有欠款") {
		t.Fatalf("concurrent undo = %q", r.Detail())
	}
}
