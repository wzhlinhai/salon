package cardrules_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/cardrules"
)

// #709：卡有效性与次卡可用性收成一个判断。过期、停用、非次卡、次数用完均不可用。
func TestCardRules(t *testing.T) {
	day := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	date := func(y int, m time.Month, d int) pgtype.Date {
		return pgtype.Date{Time: time.Date(y, m, d, 0, 0, 0, 0, time.UTC), Valid: true}
	}
	none := pgtype.Date{}
	if !cardrules.ActiveOn("active", none, day) || !cardrules.ActiveOn("active", date(2026, 10, 1), day) {
		t.Fatal("active card with no expiry or expiring today should be active on day")
	}
	if cardrules.ActiveOn("active", date(2026, 9, 30), day) {
		t.Fatal("expired yesterday should be inactive")
	}
	if cardrules.ActiveOn("refunded", none, day) || cardrules.ActiveOn("frozen", none, day) {
		t.Fatal("non-active card should be inactive")
	}
	if !cardrules.CountKind("count") || !cardrules.CountKind("package") || cardrules.CountKind("stored_value") {
		t.Fatal("count kinds wrong")
	}
	if !cardrules.CountUsable("count", date(2026, 10, 2), day, "active", 0, 1) {
		t.Fatal("count card with gift remaining and not expired should be usable")
	}
	if !cardrules.CountUsable("package", none, day, "active", 2, 0) {
		t.Fatal("package card with paid remaining should be usable")
	}
	for _, tc := range []struct {
		name string
		kind string
		exp  pgtype.Date
		st   string
		p, g int32
	}{
		{"expired", "count", date(2026, 9, 30), "active", 2, 0},
		{"inactive", "count", none, "refunded", 2, 0},
		{"stored value is not count", "stored_value", none, "active", 2, 2},
		{"used up", "count", none, "active", 0, 0},
	} {
		if cardrules.CountUsable(tc.kind, tc.exp, day, tc.st, tc.p, tc.g) {
			t.Fatalf("%s: should not be usable", tc.name)
		}
	}
}
