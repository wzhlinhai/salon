package db_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// directActionsState 报告 ai_direct_actions（#644）在不在、有没有开行级安全，以及 salon_app 能不能插入、能不能删。
func directActionsState(t *testing.T, s *optest.Shop) (exists, rls, appCanInsert, appCanDelete bool) {
	t.Helper()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	if err := tx.QueryRow(t.Context(), `SELECT to_regclass('ai_direct_actions') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		return false, false, false, false
	}
	if err := tx.QueryRow(t.Context(), `SELECT relrowsecurity FROM pg_class WHERE oid = 'ai_direct_actions'::regclass`).Scan(&rls); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(t.Context(), `SELECT has_table_privilege('salon_app', 'ai_direct_actions', 'INSERT'), has_table_privilege('salon_app', 'ai_direct_actions', 'DELETE')`).Scan(&appCanInsert, &appCanDelete); err != nil {
		t.Fatal(err)
	}
	return exists, rls, appCanInsert, appCanDelete
}

func TestAIDirectActionsMigrationUpAndDown(t *testing.T) {
	s := optest.OpenShop(t)
	// 记录只能加、只能改撤回相关的几列，不能删。
	if exists, rls, canInsert, canDelete := directActionsState(t, s); !exists || !rls || !canInsert || canDelete {
		t.Fatalf("after up: exists = %v, rls = %v, insert = %v, delete = %v", exists, rls, canInsert, canDelete)
	}
	// 退到 00105（迁移 00106 之前的版本），表应当消失，再升回来。
	dbtest.MigrateDownTo(t, s.Pool, 105)
	if exists, _, _, _ := directActionsState(t, s); exists {
		t.Fatal("ai_direct_actions still exists after down")
	}
	if err := db.MigrateUp(t.Context(), s.Pool); err != nil {
		t.Fatal(err)
	}
	if exists, rls, canInsert, canDelete := directActionsState(t, s); !exists || !rls || !canInsert || canDelete {
		t.Fatalf("after up again: exists = %v, rls = %v, insert = %v, delete = %v", exists, rls, canInsert, canDelete)
	}
}
