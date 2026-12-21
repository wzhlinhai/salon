package storeai_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func seedHandoffAppointment(t *testing.T, s *optest.Shop, now time.Time) storeai.Subject {
	t.Helper()
	cust := s.Call(t, s.Owner, "create_customer", map[string]any{"name": "张小姐", "phone": "13800001234", "gender": "female"}, 200).Body["customer"].(map[string]any)
	starts := now.Add(24 * time.Hour).Truncate(time.Hour)
	apptID := s.Call(t, s.Owner, "create_appointment", map[string]any{
		"customer_id": cust["id"], "staff_id": s.Res.OwnerID,
		"starts_at": starts.Format(time.RFC3339),
	}, 200).Body["id"].(string)
	return storeai.Subject{Kind: storeai.SubjectAppointment, ID: uuid.MustParse(apptID)}
}

func TestHandoffCreateDedupe(t *testing.T) {
	s := optest.OpenShop(t)
	now := settings.Date(time.Now()).Add(12 * time.Hour)
	s.SetNow(now)
	subject := seedHandoffAppointment(t, s, now)
	next := now.Add(30 * time.Minute)

	var first, second storeai.CreateHandoffResult
	if err := db.InTenant(context.Background(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		first, err = storeai.CreateHandoff(context.Background(), q, now, s.Res.StoreID, storeai.CreateHandoffInput{
			ToStaffID: s.Res.OwnerID, Kind: "review", Subject: subject,
			Options: []string{"resolved", "rejected"}, NextFollowUp: next,
		})
		if err != nil {
			return err
		}
		second, err = storeai.CreateHandoff(context.Background(), q, now, s.Res.StoreID, storeai.CreateHandoffInput{
			ToStaffID: s.Res.OwnerID, Kind: "review", Subject: subject,
			Options: []string{"resolved", "rejected"}, NextFollowUp: next.Add(time.Minute),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if first.Duplicate || first.NextFollowUp == nil {
		t.Fatalf("first handoff = %+v, want created with follow-up", first)
	}
	if !second.Duplicate || second.Request.ID != first.Request.ID || second.NextFollowUp != nil {
		t.Fatalf("second handoff = %+v, want duplicate of %s", second, first.Request.ID)
	}
	if err := db.InTenant(context.Background(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		inbox, err := storeai.EnsureInbox(context.Background(), q, s.Res.StoreID, nil)
		if err != nil {
			return err
		}
		timers, err := q.ListTimers(context.Background(), inbox.ID)
		if err != nil {
			return err
		}
		count := 0
		for _, tm := range timers {
			if tm.Kind == "follow_up" && tm.Status == "scheduled" && tm.SubjectID != nil && *tm.SubjectID == subject.ID {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("scheduled follow-up timers = %d, want 1", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestHandoffCancelCancelsFollowUpAndNotifiesEscalation(t *testing.T) {
	s := optest.OpenShop(t)
	now := settings.Date(time.Now()).Add(12 * time.Hour)
	s.SetNow(now)
	subject := seedHandoffAppointment(t, s, now)
	next := now.Add(30 * time.Minute)

	var convID, reqID uuid.UUID
	if err := db.InTenant(context.Background(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		conv, err := aiconversations.OpenConversation(context.Background(), q, s.MustCaller(s.Owner), now, nil, "升级测试")
		if err != nil {
			return err
		}
		convID = conv.ID
		out, err := storeai.CreateHandoff(context.Background(), q, now, s.Res.StoreID, storeai.CreateHandoffInput{
			ToStaffID: s.Res.OwnerID, Kind: "review", Subject: subject,
			Options: []string{"resolved", "rejected"}, NextFollowUp: next,
			OriginStaffID: s.Res.OwnerID, OriginConversationID: convID,
		})
		if err != nil {
			return err
		}
		reqID = out.Request.ID
		return storeai.CancelHandoff(context.Background(), q, now, s.Res.StoreID, reqID)
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.InTenant(context.Background(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		inbox, err := storeai.EnsureInbox(context.Background(), q, s.Res.StoreID, nil)
		if err != nil {
			return err
		}
		timers, err := q.ListTimers(context.Background(), inbox.ID)
		if err != nil {
			return err
		}
		for _, tm := range timers {
			if tm.Kind == "follow_up" && tm.SubjectID != nil && *tm.SubjectID == subject.ID && tm.Status != "cancelled" {
				t.Fatalf("follow-up timer was not cancelled: %+v", tm)
			}
		}
		staffInbox, err := storeai.EnsureInbox(context.Background(), q, s.Res.StoreID, &s.Res.OwnerID)
		if err != nil {
			return err
		}
		events, err := q.ListInboxEvents(context.Background(), staffInbox.ID)
		if err != nil {
			return err
		}
		found := false
		for _, ev := range events {
			if ev.Kind == storeai.EventEscalationResolved && strings.Contains(string(ev.Payload), `"rejected"`) {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected escalation_resolved rejected event, got %+v", events)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestHandoffAnswerNotifiesEscalation(t *testing.T) {
	s := optest.OpenShop(t)
	now := settings.Date(time.Now()).Add(12 * time.Hour)
	s.SetNow(now)
	subject := seedHandoffAppointment(t, s, now)
	next := now.Add(30 * time.Minute)

	var convID, reqID uuid.UUID
	if err := db.InTenant(context.Background(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		conv, err := aiconversations.OpenConversation(context.Background(), q, s.MustCaller(s.Owner), now, nil, "升级答复回执")
		if err != nil {
			return err
		}
		convID = conv.ID
		out, err := storeai.CreateHandoff(context.Background(), q, now, s.Res.StoreID, storeai.CreateHandoffInput{
			ToStaffID: s.Res.OwnerID, Kind: "review", Subject: subject,
			Options: []string{"resolved", "rejected"}, NextFollowUp: next,
			OriginStaffID: s.Res.OwnerID, OriginConversationID: convID,
		})
		if err != nil {
			return err
		}
		reqID = out.Request.ID
		_, err = storeai.AnswerRequest(context.Background(), q, now, reqID, s.Res.OwnerID, "resolved", "")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.InTenant(context.Background(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		staffInbox, err := storeai.EnsureInbox(context.Background(), q, s.Res.StoreID, &s.Res.OwnerID)
		if err != nil {
			return err
		}
		events, err := q.ListInboxEvents(context.Background(), staffInbox.ID)
		if err != nil {
			return err
		}
		found := false
		for _, ev := range events {
			if ev.Kind == storeai.EventEscalationResolved && strings.Contains(string(ev.Payload), `"resolved"`) {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected escalation_resolved resolved event, got %+v", events)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
