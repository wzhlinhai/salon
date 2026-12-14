package storeai_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"

	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func newInboxStreamEcho(hub *storeai.InboxHub, auth func(*http.Request) (ops.Caller, bool)) *echo.Echo {
	e := echo.New()
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			if auth != nil {
				if caller, ok := auth(c.Request()); ok {
					c.SetRequest(c.Request().WithContext(ops.WithCaller(c.Request().Context(), caller)))
				}
			}
			return next(c)
		}
	})
	hub.Register(e)
	return e
}

func TestInboxStreamRejectsUnauthenticatedAndCustomerCallers(t *testing.T) {
	hub := storeai.NewInboxHub()
	tenantID, storeID, customerID := uuid.New(), uuid.New(), uuid.New()

	e := newInboxStreamEcho(hub, func(r *http.Request) (ops.Caller, bool) {
		if r.Header.Get("Authorization") == "Bearer customer-token" {
			return ops.Caller{
				TenantID:   tenantID,
				StoreID:    storeID,
				CustomerID: &customerID,
			}, true
		}
		return ops.Caller{}, false
	})

	for _, tc := range []struct {
		name string
		auth string
	}{
		{name: "missing auth", auth: ""},
		{name: "customer caller without staff id", auth: "Bearer customer-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, storeai.InboxStreamPath, nil)
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
			}
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("unmarshal body: %v", err)
			}
			if body["detail"] != "unauthenticated" {
				t.Fatalf("detail = %q, want %q", body["detail"], "unauthenticated")
			}
		})
	}
}

func TestInboxStreamIsolationByStaffStoreAndTenant(t *testing.T) {
	hub := storeai.NewInboxHub()
	tenantA, tenantB := uuid.New(), uuid.New()
	storeA, storeB := uuid.New(), uuid.New()
	staffA, staffB := uuid.New(), uuid.New()

	chA, cancelA := hub.Subscribe(tenantA, storeA, staffA)
	defer cancelA()
	chB, cancelB := hub.Subscribe(tenantA, storeA, staffB)
	defer cancelB()
	chOtherStore, cancelOtherStore := hub.Subscribe(tenantA, storeB, staffA)
	defer cancelOtherStore()
	chOtherTenant, cancelOtherTenant := hub.Subscribe(tenantB, storeA, staffA)
	defer cancelOtherTenant()

	remID := uuid.New()
	want := storeai.InboxEvent{
		Kind:       storeai.InboxEventUrgentReminder,
		ReminderID: &remID,
		Tier:       "now",
	}
	hub.Notify(tenantA, storeA, staffA, want)

	select {
	case got := <-chA:
		if got.Kind != want.Kind || got.Tier != want.Tier || got.ReminderID == nil || *got.ReminderID != remID {
			t.Fatalf("staff A got %+v, want %+v", got, want)
		}
	case <-time.After(time.Second):
		t.Fatal("staff A did not receive event")
	}

	for name, ch := range map[string]<-chan storeai.InboxEvent{
		"staff B":      chB,
		"other store":  chOtherStore,
		"other tenant": chOtherTenant,
	} {
		select {
		case got := <-ch:
			t.Fatalf("%s unexpectedly received %+v", name, got)
		default:
		}
	}
}

func readOneSSE(t *testing.T, r *bufio.Reader) (string, storeai.InboxEvent) {
	t.Helper()
	var eventName string
	var dataLine string
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE line: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if eventName != "" || dataLine != "" {
				break
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if after, ok := strings.CutPrefix(line, "event: "); ok {
			eventName = after
		} else if after, ok := strings.CutPrefix(line, "data: "); ok {
			dataLine = after
		}
	}
	var ev storeai.InboxEvent
	if err := json.Unmarshal([]byte(dataLine), &ev); err != nil {
		t.Fatalf("unmarshal SSE data %q: %v", dataLine, err)
	}
	return eventName, ev
}

func TestInboxStreamLiveHTTPDeliveryAndDisconnectCleanup(t *testing.T) {
	hub := storeai.NewInboxHub()
	tenantID, storeID, staffA, staffB := uuid.New(), uuid.New(), uuid.New(), uuid.New()

	e := newInboxStreamEcho(hub, func(r *http.Request) (ops.Caller, bool) {
		switch r.Header.Get("Authorization") {
		case "Bearer staff-a":
			return ops.Caller{TenantID: tenantID, StoreID: storeID, StaffID: staffA}, true
		case "Bearer staff-b":
			return ops.Caller{TenantID: tenantID, StoreID: storeID, StaffID: staffB}, true
		default:
			return ops.Caller{}, false
		}
	})

	srv := httptest.NewServer(e)
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+storeai.InboxStreamPath, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer staff-a")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("Cache-Control = %q, want no-cache", got)
	}
	if got := resp.Header.Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("X-Accel-Buffering = %q, want no", got)
	}

	if hub.SubscriberCount(tenantID, storeID, staffA) != 1 {
		t.Fatalf("subscriber count = %d, want 1", hub.SubscriberCount(tenantID, storeID, staffA))
	}

	// 发送给 staff B 的事件不应被 staff A 收到。
	hub.Notify(tenantID, storeID, staffB, storeai.InboxEvent{Kind: storeai.InboxEventChanged})

	remID := uuid.New()
	draftID := uuid.New()
	wantEvents := []storeai.InboxEvent{
		{Kind: storeai.InboxEventUrgentReminder, ReminderID: &remID, Tier: "now"},
		{Kind: storeai.InboxEventDraftCreated, DraftID: &draftID},
		{Kind: storeai.InboxEventChanged},
	}
	for _, ev := range wantEvents {
		hub.Notify(tenantID, storeID, staffA, ev)
	}

	reader := bufio.NewReader(resp.Body)
	for _, want := range wantEvents {
		name, got := readOneSSE(t, reader)
		if name != want.Kind {
			t.Fatalf("SSE event name = %q, want %q", name, want.Kind)
		}
		if got.Kind != want.Kind || got.Tier != want.Tier {
			t.Fatalf("SSE payload = %+v, want %+v", got, want)
		}
		if want.ReminderID != nil && (got.ReminderID == nil || *got.ReminderID != *want.ReminderID) {
			t.Fatalf("reminder_id = %v, want %v", got.ReminderID, want.ReminderID)
		}
		if want.DraftID != nil && (got.DraftID == nil || *got.DraftID != *want.DraftID) {
			t.Fatalf("draft_id = %v, want %v", got.DraftID, want.DraftID)
		}
	}

	// 客户端断开后，订阅应被干净清理。
	cancel()
	_ = resp.Body.Close()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if hub.SubscriberCount(tenantID, storeID, staffA) == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("subscriber count after disconnect = %d, want 0", hub.SubscriberCount(tenantID, storeID, staffA))
}

func TestInboxStreamSlowSubscriberAndConcurrentNotify(t *testing.T) {
	hub := storeai.NewInboxHub()
	tenantID, storeID, staffID := uuid.New(), uuid.New(), uuid.New()

	slow, cancelSlow := hub.Subscribe(tenantID, storeID, staffID)
	defer cancelSlow()
	fast, cancelFast := hub.Subscribe(tenantID, storeID, staffID)
	defer cancelFast()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 500 {
			hub.Notify(tenantID, storeID, staffID, storeai.InboxEvent{Kind: storeai.InboxEventChanged})
		}
	}()
	go func() {
		defer wg.Done()
		for range 500 {
			select {
			case <-fast:
			default:
			}
		}
	}()
	wg.Wait()

	received := 0
	for range slow {
		received++
	}
	if received == 0 || received >= 500 {
		t.Fatalf("slow subscriber received %d events, want buffer drained then closed", received)
	}
	// 重复取消不会 panic。
	cancelSlow()
	cancelSlow()
}
