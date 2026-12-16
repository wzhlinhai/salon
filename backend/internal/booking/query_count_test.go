package booking_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/booking"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestListAppointmentsQueryCount(t *testing.T) {
	s := openBooking(t)
	oneDay := settings.Date(s.Now()).AddDate(0, 0, 1)
	// 每条预约都挂一张单，挂单现状那一查也在算的里头（设计审查 P1-9）。
	items := []any{map[string]any{"item_id": s.item, "staff": []any{}}}
	linked := func(starts time.Time) {
		appointment := s.booked(map[string]any{"staff_id": s.staff, "starts_at": starts})
		order := s.call("open_order", map[string]any{"customer_id": s.customer, "gender": "female", "designated": false, "items": items}, 200)
		s.call("complete_appointment", map[string]any{"id": appointment["id"], "order_id": order["id"]}, 200)
	}
	linked(s.at(1, "10:00"))
	for _, clock := range []string{"12:00", "14:00", "16:00"} {
		linked(s.at(2, clock))
	}
	dayArg := func(d time.Time) map[string]any {
		return map[string]any{"from": d.Format(settings.DateLayout), "to": d.Format(settings.DateLayout)}
	}
	s.AssertQueryCountEqual(t, "list_appointments", dayArg(oneDay), dayArg(oneDay.AddDate(0, 0, 1)), nil)
}

func TestOccupiedStaffQueryCount(t *testing.T) {
	s := openBooking(t)
	s.block(s.staff, s.Now(), s.Now().Add(time.Hour), 200)
	pool, counter := dbtest.CountingPool(t, s.Pool)
	count := func(ids []uuid.UUID) int64 {
		counter.Reset()
		err := db.InTenant(context.Background(), pool, s.Res.TenantID, func(q *dbgen.Queries) error {
			occupied, err := booking.OccupiedStaff(context.Background(), q, s.Res.StoreID, ids, s.Now())
			if err != nil {
				return err
			}
			if !occupied[ids[0]] {
				t.Fatalf("staff %s should be occupied", ids[0])
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return counter.Count()
	}
	one := count([]uuid.UUID{s.staff})
	many := count([]uuid.UUID{s.staff, s.other, uuid.New(), uuid.New(), uuid.New()})
	if one != many {
		t.Fatalf("occupancy query count grew with staff: one=%d many=%d", one, many)
	}
}
