package orders_test

import (
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestGuestVisitQueryCount(t *testing.T) {
	s := open(t)
	s.paid(s.customerOrder(s.checkoutLine()), payment("cash", "100"))
	day := settings.Date(time.Now()).Format(time.DateOnly)
	s.AssertQueryCountStable(t, "list_guest_visits", map[string]any{"date_from": day, "date_to": day}, func() {
		s.paid(s.customerOrder(s.performanceLine(nil, nil)), payment("cash", "100"))
	}, nil)
}
