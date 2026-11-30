package storeai

import (
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// 员工对话是一问一答，汇总不和其他事件混跑：这两种组不接排队输入，别的组接。
func TestFollowUpGroupEligibility(t *testing.T) {
	digest := dbgen.AiInboxEvent{Kind: EventPeriodicDue, Payload: []byte(`{"periodic_key":"` + DigestDaily + `"}`)}
	request := dbgen.AiInboxEvent{Kind: EventRequest, Payload: []byte(`{}`)}
	object := Subject{Kind: SubjectCouponRedemption, ID: uuid.New()}
	cases := []struct {
		name  string
		group eventGroup
		want  bool
	}{
		{"conversation", eventGroup{subject: Subject{Kind: SubjectAIConversation, ID: uuid.New()}, events: []dbgen.AiInboxEvent{request}}, false},
		{"digest", eventGroup{events: []dbgen.AiInboxEvent{digest}}, false},
		{"object", eventGroup{subject: object, events: []dbgen.AiInboxEvent{request}}, true},
		{"no object", eventGroup{events: []dbgen.AiInboxEvent{request}}, true},
	}
	for _, tc := range cases {
		if got := followUpGroup(tc.group); got != tc.want {
			t.Errorf("%s: followUpGroup = %v, want %v", tc.name, got, tc.want)
		}
	}
}
