package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/devclock"
	"github.com/wzhlinhai/salon/backend/internal/httpapi"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

func serverWithDevClock(t *testing.T, clock *devclock.Clock) http.Handler {
	t.Helper()
	pool := dbtest.NewPool(t)
	e, _ := httpapi.New(pool, httpapi.Config{
		Authenticate: func(*http.Request) (ops.Caller, bool) { return ops.Caller{}, false },
		Login:        func(context.Context, string, string) (string, error) { return "", errors.New("no login") },
		DevClock:     clock,
	})
	return e
}

func TestDevClockRouteAbsentWithoutClock(t *testing.T) {
	rec := httptest.NewRecorder()
	serverWithDevClock(t, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, httpapi.DevClockPath, nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("没有开发时钟时 %s 应是 404，得到 %d", httpapi.DevClockPath, rec.Code)
	}
}

func TestDevClockRouteReportsNowAndSpeed(t *testing.T) {
	start := time.Date(2026, 9, 19, 9, 0, 0, 0, time.FixedZone("CST", 8*3600))
	clock, err := devclock.New(start, 12, func() time.Time { return time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC) })
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	serverWithDevClock(t, clock).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, httpapi.DevClockPath, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("状态 %d", rec.Code)
	}
	var body struct {
		Now   string  `json:"now"`
		Speed float64 `json:"speed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	got, err := time.Parse(time.RFC3339Nano, body.Now)
	if err != nil || !got.Equal(start) || body.Speed != 12 {
		t.Fatalf("got %+v (%v)", body, err)
	}
}
