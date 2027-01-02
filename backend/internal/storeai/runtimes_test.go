package storeai

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/storeobs"
)

func periodicEvent(t *testing.T, key string) dbgen.AiInboxEvent {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"periodic_key": key})
	if err != nil {
		t.Fatal(err)
	}
	return dbgen.AiInboxEvent{Kind: EventPeriodicDue, Payload: payload}
}

func TestRuntimeHandlersMatchInOrder(t *testing.T) {
	staff := uuid.New()
	convKind := SubjectAIConversation
	convID := uuid.New()
	cases := []struct {
		name string
		in   RunInput
		want string
	}{
		{
			name: "conversation first",
			in:   RunInput{Inbox: dbgen.AiInbox{StaffID: &staff}, Events: []dbgen.AiInboxEvent{{Kind: EventChatMessage, SubjectKind: &convKind, SubjectID: &convID}}},
			want: "staff_conversation",
		},
		{name: "memory nightly", in: RunInput{Events: []dbgen.AiInboxEvent{periodicEvent(t, aimemory.MemoryNightly)}}, want: "memory_nightly"},
		{name: "ai alerts", in: RunInput{Events: []dbgen.AiInboxEvent{periodicEvent(t, storeobs.AIAlertCheck)}}, want: "ai_alerts"},
		{name: "revisit list", in: RunInput{Events: []dbgen.AiInboxEvent{periodicEvent(t, RevisitList)}}, want: "revisit_list"},
		{name: "proactive scanner", in: RunInput{Events: []dbgen.AiInboxEvent{{Kind: EventAppointmentSelfBooked}}}, want: "proactive_scanners"},
		{name: "staff fallback", in: RunInput{Inbox: dbgen.AiInbox{StaffID: &staff}, Events: []dbgen.AiInboxEvent{{Kind: EventRequest}}}, want: "staff_run"},
		{name: "store fallback", in: RunInput{Events: []dbgen.AiInboxEvent{{Kind: EventRequest}}}, want: "store_run"},
	}
	r := &Runner{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runtime := r.runtimeFor(tc.in)
			if got := runtime.name(tc.in); got != tc.want {
				t.Fatalf("runtime name = %q, want %q", got, tc.want)
			}
		})
	}
}
