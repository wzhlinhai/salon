package db_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestPayrollLockConstraints(t *testing.T) {
	s := optest.OpenShop(t)
	other := secondTenant(t, s.Pool)
	settlement, foreignSettlement := uuid.New(), uuid.New()
	insertSettlement := `INSERT INTO commission_settlements(tenant_id,store_id,id,month,settled_by) VALUES($1,$2,$3,'2099-01-01',$4)`
	dbtest.ExecTenant(t, s.Pool, s.Res.TenantID, insertSettlement, s.Res.TenantID, s.Res.StoreID, settlement, s.Res.OwnerID)
	dbtest.ExecTenant(t, s.Pool, other.TenantID, insertSettlement, other.TenantID, other.StoreID, foreignSettlement, other.OwnerID)

	payroll := `INSERT INTO payroll_lines(tenant_id,store_id,settlement_id,staff_id,mode,applied_amount,base_pay,item_commission,consume_commission,labor_commission,sale_commission,commission_total,guarantee_top_up,adjustments_total,total) VALUES($1,$2,$3,$4,'base',10,10,1,2,3,4,10,0,-1,19)`
	guarantee := strings.Replace(payroll, "'base',10,10,1,2,3,4,10,0,-1,19", "'guarantee',20,0,1,2,3,4,10,10,-1,19", 1)
	commissions := `INSERT INTO settled_commissions(tenant_id,store_id,settlement_id,month,id,business_date,source,staff_id,amount,reversal,explanation,unit_created_at) VALUES($1,$2,$3,'2099-01-01',uuidv7(),'2099-01-02','item',$4,-1,true,'{}',now())`
	check := func(sql, code string, tenant, store, sid, employee uuid.UUID) {
		t.Helper()
		requireExecPgErr(t, s.Pool, s.Res.TenantID, code, "", sql, tenant, store, sid, employee)
	}
	for _, tc := range []struct{ name, sql string }{
		{"mode", strings.Replace(payroll, "'base'", "'bad'", 1)},
		{"applied nonnegative", strings.ReplaceAll(strings.Replace(payroll, "'base',10,10", "'base',-1,-1", 1), "-1,19", "-1,8")},
		{"commission sum", strings.Replace(payroll, "3,4,10,0,-1,19", "3,4,11,0,-1,20", 1)},
		{"total sum", strings.Replace(payroll, "-1,19", "-1,20", 1)},
		{"base pay", strings.ReplaceAll(strings.Replace(payroll, "'base',10,10", "'base',10,9", 1), "-1,19", "-1,18")},
		{"base topup", strings.Replace(payroll, "10,0,-1,19", "10,1,-1,20", 1)},
		{"guarantee base", strings.ReplaceAll(strings.Replace(guarantee, "'guarantee',20,0", "'guarantee',20,1", 1), "-1,19", "-1,20")},
		{"guarantee topup", strings.Replace(guarantee, "10,10,-1,19", "10,11,-1,20", 1)},
		{"commission month", strings.Replace(commissions, "2099-01-02", "2099-02-02", 1)},
		{"commission source", strings.Replace(commissions, "'item'", "'bad'", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) { check(tc.sql, "23514", s.Res.TenantID, s.Res.StoreID, settlement, s.Res.OwnerID) })
	}
	// 有效保底与底薪记录、负提成记录均可写入。
	for _, sql := range []string{payroll, guarantee, commissions} {
		tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
		dbtest.Exec(t, tx, sql, s.Res.TenantID, s.Res.StoreID, settlement, s.Res.OwnerID)
		dbtest.Rollback(t, tx)
	}
	check(strings.Replace(insertSettlement, "2099-01-01", "2099-01-02", 1), "23514", s.Res.TenantID, s.Res.StoreID, uuid.New(), s.Res.OwnerID)
	check(insertSettlement, "23505", s.Res.TenantID, s.Res.StoreID, uuid.New(), s.Res.OwnerID)
	for _, sql := range []string{payroll, commissions} {
		check(sql, "23503", s.Res.TenantID, other.StoreID, settlement, s.Res.OwnerID)
		check(sql, "23503", s.Res.TenantID, s.Res.StoreID, foreignSettlement, s.Res.OwnerID)
		check(sql, "23503", s.Res.TenantID, s.Res.StoreID, settlement, other.OwnerID)
		check(sql, "42501", other.TenantID, other.StoreID, foreignSettlement, other.OwnerID)
	}
	check(strings.Replace(insertSettlement, "2099-01-01", "2099-02-01", 1), "23503", s.Res.TenantID, other.StoreID, uuid.New(), s.Res.OwnerID)
	check(strings.Replace(insertSettlement, "2099-01-01", "2099-02-01", 1), "23503", s.Res.TenantID, s.Res.StoreID, uuid.New(), other.OwnerID)
	check(insertSettlement, "42501", other.TenantID, other.StoreID, uuid.New(), other.OwnerID)
	// 组合外键不仅关联结算 ID，也保证结算月份相同。
	check(strings.ReplaceAll(commissions, "2099-01", "2099-02"), "23503", s.Res.TenantID, s.Res.StoreID, settlement, s.Res.OwnerID)
	for _, sql := range []string{payroll, commissions} {
		dbtest.ExecTenant(t, s.Pool, s.Res.TenantID, sql, s.Res.TenantID, s.Res.StoreID, settlement, s.Res.OwnerID)
	}
	check(payroll, "23505", s.Res.TenantID, s.Res.StoreID, settlement, s.Res.OwnerID)
	// 同笔提成 ID 不能在另一结算重复存储。
	requireExecPgErr(t, s.Pool, s.Res.TenantID, "23505", "", `INSERT INTO settled_commissions SELECT * FROM settled_commissions`)
	for _, table := range []string{"commission_settlements", "settled_commissions", "payroll_lines"} {
		if n := dbtest.Count(t, s.Pool, other.TenantID, table, "tenant_id=$1", s.Res.TenantID); n != 0 {
			t.Fatal(table, n)
		}
		assertDeniedAppExecs(t, s.Pool, s.Res.TenantID, "UPDATE "+table+" SET tenant_id=tenant_id", "DELETE FROM "+table)
	}
}

func TestPayrollLockMigrationDown(t *testing.T) {
	assertAuditMigrationDown(t, optest.OpenShop(t), 34,
		[]string{"commission_settlements", "settled_commissions", "payroll_lines"},
		[]string{"payroll_month"},
		[]string{"base_salary", "payroll_adjustment", "commission_scheme"})
}

func assertPayrollSettlementStore(t *testing.T, insert string) {
	t.Helper()
	s := optest.OpenShop(t)
	otherStore := s.OtherStore(t, "同租户分店")
	ownSettlement, otherSettlement := uuid.New(), uuid.New()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	for _, row := range []struct{ store, settlement uuid.UUID }{{s.Res.StoreID, ownSettlement}, {otherStore, otherSettlement}} {
		dbtest.Exec(t, tx, `INSERT INTO commission_settlements(tenant_id,store_id,id,month,settled_by) VALUES($1,$2,$3,'2099-01-01',$4)`, s.Res.TenantID, row.store, row.settlement, s.Res.OwnerID)
	}
	dbtest.Commit(t, tx)
	tx = dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	dbtest.Exec(t, tx, insert, s.Res.TenantID, s.Res.StoreID, ownSettlement, s.Res.OwnerID)
	dbtest.Rollback(t, tx)
	requireExecPgErr(t, s.Pool, s.Res.TenantID, "23503", "", insert, s.Res.TenantID, s.Res.StoreID, otherSettlement, s.Res.OwnerID)
}

func TestSettledCommissionsSettlementStore(t *testing.T) {
	assertPayrollSettlementStore(t, `INSERT INTO settled_commissions(tenant_id,store_id,settlement_id,month,id,business_date,source,staff_id,amount,reversal,explanation,unit_created_at) VALUES($1,$2,$3,'2099-01-01',uuidv7(),'2099-01-02','item',$4,1,false,'{}',now())`)
}

func TestPayrollLinesSettlementStore(t *testing.T) {
	assertPayrollSettlementStore(t, `INSERT INTO payroll_lines(tenant_id,store_id,settlement_id,staff_id,mode,applied_amount,base_pay,item_commission,consume_commission,labor_commission,sale_commission,commission_total,guarantee_top_up,adjustments_total,total) VALUES($1,$2,$3,$4,'base',0,0,0,0,0,0,0,0,0,0)`)
}
