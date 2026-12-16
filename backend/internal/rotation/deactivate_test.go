package rotation_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func (s *fixture) queueMemberIDs() []string {
	s.t.Helper()
	out := []string{}
	for _, queue := range s.call("list_rotation_queues", map[string]any{}, 200)["entries"].([]any) {
		for _, m := range queue.(map[string]any)["members"].([]any) {
			out = append(out, m.(map[string]any)["staff"].(map[string]any)["id"].(string))
		}
	}
	return out
}

// 停用员工同事务移出队列成员；成员窗口原样再存一次不再被拒绝（#268）。
func TestDeactivateLeavesQueueMembers(t *testing.T) {
	s := openRotation(t)
	gone := s.members[1]
	s.call("deactivate_staff", map[string]any{"staff_id": gone}, 200)
	if got := s.queueMemberIDs(); slices.Contains(got, gone.String()) || len(got) != 2 {
		t.Fatal(got)
	}
	s.setMembers([]uuid.UUID{s.members[0], s.members[2]})
	s.setMembers([]uuid.UUID{s.members[2], s.members[0], s.members[3]})
}

// 当天在牌上的员工停用后按离岗处理：状态 off、位置不变、记 leave 事件，其余人的顺序不变。
func TestDeactivateLeavesBoard(t *testing.T) {
	s := openRotation(t)
	s.joinThree()
	gone := s.members[1]
	s.call("deactivate_staff", map[string]any{"staff_id": gone}, 200)
	view := s.today()
	if got := s.names(view); !slices.Equal(got, []string{"甲", "乙", "丙"}) {
		t.Fatal(got)
	}
	if got := s.statuses(view); !slices.Equal(got, []string{"waiting", "off", "waiting"}) {
		t.Fatal(got)
	}
	if ev := s.eventsOf("leave"); len(ev) != 1 || ev[0]["staff"].(map[string]any)["id"] != gone.String() {
		t.Fatal(ev)
	}
	s.call("assign_turn", map[string]any{"queue_id": s.queue}, 200)
	if got := s.entry(s.members[0]); got["status"] != "serving" {
		t.Fatal(got)
	}
}

// 正在服务的员工不能停用，与离岗一致；整个停用回滚，仍在职且仍是成员。
func TestDeactivateServingStaffRejected(t *testing.T) {
	s := openRotation(t)
	s.joinThree()
	order := s.openFor(s.members[0], false, s.item)
	s.assign(s.members[0], false, order)
	optest.RequireRejected(t, s.HTTPWithToken(t, s.Owner, "deactivate_staff", map[string]any{"staff_id": s.members[0]}), 409, "员工正在服务中，请先结账或撤销接客再停用")
	if got := s.queueMemberIDs(); len(got) != 3 {
		t.Fatal(got)
	}
	s.call("release_turn", map[string]any{"queue_id": s.queue, "staff_id": s.members[0]}, 200)
	s.call("deactivate_staff", map[string]any{"staff_id": s.members[0]}, 200)
}

// 不在任何队列的员工停用，不动轮牌数据。
func TestDeactivateNonMemberLeavesRotationUntouched(t *testing.T) {
	s := openRotation(t)
	s.joinThree()
	before := s.snapshot()
	s.call("deactivate_staff", map[string]any{"staff_id": s.members[4]}, 200)
	if after := s.snapshot(); after != before {
		t.Fatal("rotation data changed")
	}
}
