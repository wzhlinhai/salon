package storeai_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/closing"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// 自动封账不要求先日结：没日结就封了的日子不能再日结，跟进要当作已完成，后一天仍要跟。
func TestClosingFollowUpEndsWhenDayAutoSealed(t *testing.T) {
	shop := open(t)
	now := at("2026-06-12", 11, 0)
	shop.SetNow(now)
	if _, err := shop.Pool.Exec(t.Context(), "UPDATE stores SET created_at=$2 WHERE id=$1", shop.Res.StoreID, at("2026-05-01", 11, 0)); err != nil {
		t.Fatal(err)
	}
	if err := closing.AutoSealStore(t.Context(), shop.Pool, shop.Res.TenantID, shop.Res.StoreID, now); err != nil {
		t.Fatal(err)
	}
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	defer dbtest.Rollback(t, tx)
	for offset, want := range map[int]bool{-4: true, -3: false} {
		day := settings.Date(now).AddDate(0, 0, offset)
		_, closed, found, err := storeai.ClosingDayBySubjectForTest(t.Context(), dbgen.New(tx), shop.Res.StoreID, now, storeai.ClosingDaySubjectID(shop.Res.StoreID, day))
		if err != nil || !found || closed != want {
			t.Fatalf("%s: closed=%v found=%v err=%v, want closed=%v", day.Format(settings.DateLayout), closed, found, err, want)
		}
	}
}
