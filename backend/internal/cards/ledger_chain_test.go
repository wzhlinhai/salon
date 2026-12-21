package cards_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
)

func TestCardLedgerChainContinuity(t *testing.T) {
	s := open(t)
	card := s.call("open_card", s.opening(), 200)

	t.Run("rejects broken principal before", func(t *testing.T) {
		tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
		_, err := tx.Exec(context.Background(), `INSERT INTO card_ledger (tenant_id,store_id,card_id,kind,principal_before,principal_delta,principal_after,bonus_before,bonus_delta,bonus_after,business_date,actor_id) VALUES ($1,$2,$3,'recharge',999,10,1009,0,0,0,current_date,$4)`, s.Res.TenantID, s.Res.StoreID, card["id"], s.Res.OwnerID)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "23514" || !strings.Contains(pg.Message, "卡流水余额链断裂") {
			t.Fatalf("want chain violation (23514), got %v", err)
		}
	})

	t.Run("rejects broken bonus before", func(t *testing.T) {
		tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
		_, err := tx.Exec(context.Background(), `INSERT INTO card_ledger (tenant_id,store_id,card_id,kind,principal_before,principal_delta,principal_after,bonus_before,bonus_delta,bonus_after,business_date,actor_id) VALUES ($1,$2,$3,'recharge',1000,0,1000,99,1,100,current_date,$4)`, s.Res.TenantID, s.Res.StoreID, card["id"], s.Res.OwnerID)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "23514" || !strings.Contains(pg.Message, "卡流水余额链断裂") {
			t.Fatalf("want chain violation (23514), got %v", err)
		}
	})
}
