package inboxevent_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
)

func TestPayloadRoundTripTable(t *testing.T) {
	id1 := uuid.New()
	id2 := uuid.New()
	id3 := uuid.New()
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	t.Run("PeriodicDuePayload", func(t *testing.T) {
		in := inboxevent.PeriodicDuePayload{PeriodicKey: "payroll_precheck", Payload: json.RawMessage(`{"month":"2026-10"}`)}
		raw, err := inboxevent.MarshalPayload(in)
		if err != nil {
			t.Fatal(err)
		}
		got, err := inboxevent.DecodePayload[inboxevent.PeriodicDuePayload](raw)
		if err != nil || got.PeriodicKey != in.PeriodicKey || string(got.Payload) != string(in.Payload) {
			t.Fatalf("got = %+v, err = %v", got, err)
		}
	})

	t.Run("RequestPayload", func(t *testing.T) {
		due := now.Add(time.Hour)
		in := inboxevent.RequestPayload{RequestID: id1, Kind: "review", DueAt: &due}
		raw, err := inboxevent.MarshalPayload(in)
		if err != nil {
			t.Fatal(err)
		}
		got, err := inboxevent.DecodePayload[inboxevent.RequestPayload](raw)
		if err != nil || got.RequestID != id1 || got.Kind != "review" || got.DueAt == nil || !got.DueAt.Equal(due) {
			t.Fatalf("got = %+v, err = %v", got, err)
		}
	})

	t.Run("CouponRedeemedPayload", func(t *testing.T) {
		until := now.Add(inboxevent.DouyinRevokeWindow)
		in := inboxevent.CouponRedeemedPayload{RedemptionID: id1, Platform: "douyin", RedeemedBy: id2, RedeemedAt: now, RevocableUntil: &until}
		raw, err := inboxevent.MarshalPayload(in)
		if err != nil {
			t.Fatal(err)
		}
		got, err := inboxevent.DecodePayload[inboxevent.CouponRedeemedPayload](raw)
		if err != nil || got.RedemptionID != id1 || got.Platform != "douyin" || got.RedeemedBy != id2 || got.RevocableUntil == nil {
			t.Fatalf("got = %+v, err = %v", got, err)
		}
	})

	t.Run("CouponLinkedPayload", func(t *testing.T) {
		in := inboxevent.CouponLinkedPayload{RedemptionID: id1, OrderID: &id2, LinkedAt: now}
		raw, err := inboxevent.MarshalPayload(in)
		if err != nil {
			t.Fatal(err)
		}
		got, err := inboxevent.DecodePayload[inboxevent.CouponLinkedPayload](raw)
		if err != nil || got.RedemptionID != id1 || got.OrderID == nil || *got.OrderID != id2 {
			t.Fatalf("got = %+v, err = %v", got, err)
		}
	})

	t.Run("CouponUnlinkedPayload", func(t *testing.T) {
		in := inboxevent.CouponUnlinkedPayload{RedemptionID: id1, OrderID: id2, UnlinkedAt: now}
		raw, err := inboxevent.MarshalPayload(in)
		if err != nil {
			t.Fatal(err)
		}
		got, err := inboxevent.DecodePayload[inboxevent.CouponUnlinkedPayload](raw)
		if err != nil || got.RedemptionID != id1 || got.OrderID != id2 || !got.UnlinkedAt.Equal(now) {
			t.Fatalf("got = %+v, err = %v", got, err)
		}
	})

	t.Run("CouponRevokedPayload", func(t *testing.T) {
		in := inboxevent.CouponRevokedPayload{RedemptionID: id1, RevokedAt: now}
		raw, err := inboxevent.MarshalPayload(in)
		if err != nil {
			t.Fatal(err)
		}
		got, err := inboxevent.DecodePayload[inboxevent.CouponRevokedPayload](raw)
		if err != nil || got.RedemptionID != id1 || !got.RevokedAt.Equal(now) {
			t.Fatalf("got = %+v, err = %v", got, err)
		}
	})

	t.Run("AftersalePayload", func(t *testing.T) {
		in := inboxevent.AftersalePayload{AftersaleID: id1, OrderID: id2, Type: "redo", Status: "approved", OrderBusinessDate: "2026-12-21", ServiceStaffIDs: []uuid.UUID{id3}, CreatedBy: id2}
		raw, err := inboxevent.MarshalPayload(in)
		if err != nil {
			t.Fatal(err)
		}
		got, err := inboxevent.DecodePayload[inboxevent.AftersalePayload](raw)
		if err != nil || got.AftersaleID != id1 || len(got.ServiceStaffIDs) != 1 || got.ServiceStaffIDs[0] != id3 {
			t.Fatalf("got = %+v, err = %v", got, err)
		}
	})

	t.Run("AppointmentSelfBookedPayload", func(t *testing.T) {
		in := inboxevent.AppointmentSelfBookedPayload{AppointmentID: id1, StaffID: id2, StartsAt: now, EndsAt: now.Add(time.Hour), CreatedAt: now, CustomerID: &id3}
		raw, err := inboxevent.MarshalPayload(in)
		if err != nil {
			t.Fatal(err)
		}
		got, err := inboxevent.DecodePayload[inboxevent.AppointmentSelfBookedPayload](raw)
		if err != nil || got.AppointmentID != id1 || got.CustomerID == nil || *got.CustomerID != id3 {
			t.Fatalf("got = %+v, err = %v", got, err)
		}
	})

	t.Run("BookingClashPayload", func(t *testing.T) {
		in := inboxevent.BookingClashPayload{OrderID: id1, AppointmentID: id2, Kind: "appointment", StaffID: id3, StartsAt: now, EndsAt: now.Add(time.Hour), OccupiedUntil: now.Add(time.Hour)}
		raw, err := inboxevent.MarshalPayload(in)
		if err != nil {
			t.Fatal(err)
		}
		got, err := inboxevent.DecodePayload[inboxevent.BookingClashPayload](raw)
		if err != nil || got.OrderID != id1 || got.AppointmentID != id2 || got.Kind != "appointment" || got.StaffID != id3 {
			t.Fatalf("got = %+v, err = %v", got, err)
		}
	})

	t.Run("StaffEscalationPayload", func(t *testing.T) {
		in := inboxevent.StaffEscalationPayload{Intent: "approve", SubjectKind: "aftersale", SubjectID: id1, OriginStaffID: id2, OriginConversationID: id3}
		raw, err := inboxevent.MarshalPayload(in)
		if err != nil {
			t.Fatal(err)
		}
		got, err := inboxevent.DecodePayload[inboxevent.StaffEscalationPayload](raw)
		if err != nil || got.Intent != "approve" || got.SubjectID != id1 || got.OriginConversationID != id3 {
			t.Fatalf("got = %+v, err = %v", got, err)
		}
	})

	t.Run("EscalationResolvedPayload", func(t *testing.T) {
		in := inboxevent.EscalationResolvedPayload{SubjectKind: "aftersale", SubjectID: id1.String(), Outcome: "approved"}
		raw, err := inboxevent.MarshalPayload(in)
		if err != nil {
			t.Fatal(err)
		}
		got, err := inboxevent.DecodePayload[inboxevent.EscalationResolvedPayload](raw)
		if err != nil || got.SubjectKind != "aftersale" || got.SubjectID != id1.String() || got.Outcome != "approved" {
			t.Fatalf("got = %+v, err = %v", got, err)
		}
	})

	t.Run("ChatMessagePayload", func(t *testing.T) {
		in := inboxevent.ChatMessagePayload{MessageID: id1, DraftID: &id2}
		raw, err := inboxevent.MarshalPayload(in)
		if err != nil {
			t.Fatal(err)
		}
		got, err := inboxevent.DecodePayload[inboxevent.ChatMessagePayload](raw)
		if err != nil || got.MessageID != id1 || got.DraftID == nil || *got.DraftID != id2 {
			t.Fatalf("got = %+v, err = %v", got, err)
		}
	})

	t.Run("DraftResolvedPayload", func(t *testing.T) {
		in := inboxevent.DraftResolvedPayload{DraftID: &id1, Outcome: "rejected", Reason: "价格不对"}
		raw, err := inboxevent.MarshalPayload(in)
		if err != nil {
			t.Fatal(err)
		}
		got, err := inboxevent.DecodePayload[inboxevent.DraftResolvedPayload](raw)
		if err != nil || got.DraftID == nil || *got.DraftID != id1 || got.Outcome != "rejected" || got.Reason != "价格不对" {
			t.Fatalf("got = %+v, err = %v", got, err)
		}
	})
}

func TestDecodeLegacyPayloadSamples(t *testing.T) {
	// 用现有库里历史事件的 JSON 样本验证 100% 兼容反解。
	id := "11111111-1111-1111-1111-111111111111"
	if got, err := inboxevent.DecodePayload[inboxevent.BookingClashPayload](json.RawMessage(`{"order_id":"` + id + `","appointment_id":"` + id + `","kind":"appointment","staff_id":"` + id + `","starts_at":"2026-12-21T10:00:00+08:00","ends_at":"2026-12-21T11:00:00+08:00","occupied_until":"2026-12-21T11:00:00+08:00"}`)); err != nil || got.Kind != "appointment" {
		t.Fatalf("legacy booking clash failed: %+v, %v", got, err)
	}
	if got, err := inboxevent.DecodePayload[inboxevent.AftersalePayload](json.RawMessage(`{"aftersale_id":"` + id + `","order_id":"` + id + `","type":"redo","status":"approved","order_business_date":"2026-12-21","service_staff_ids":["` + id + `"],"created_by":"` + id + `"}`)); err != nil || len(got.ServiceStaffIDs) != 1 {
		t.Fatalf("legacy aftersale failed: %+v, %v", got, err)
	}
	if got, err := inboxevent.DecodePayload[inboxevent.PeriodicDuePayload](json.RawMessage(`{"periodic_key":"payroll_precheck","payload":{"month":"2026-10"}}`)); err != nil || got.PeriodicKey != "payroll_precheck" {
		t.Fatalf("legacy periodic failed: %+v, %v", got, err)
	}
}

func TestDecodePayloadRejectsInvalidInputs(t *testing.T) {
	cases := []struct {
		name string
		raw  json.RawMessage
	}{
		{"empty", nil},
		{"not object", json.RawMessage(`[1,2,3]`)},
		{"bad json", json.RawMessage(`{broken`)},
		{"wrong field type", json.RawMessage(`{"appointment_id":123}`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := inboxevent.DecodePayload[inboxevent.BookingClashPayload](tc.raw); !errors.Is(err, inboxevent.ErrInvalidPayload) {
				t.Fatalf("err = %v, want ErrInvalidPayload", err)
			}
		})
	}
}
