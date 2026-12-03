package rotation

import (
	"context"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// leaveQueuesOnDeactivate 在员工停用的事务里把他移出本店所有轮牌队列成员。
// 当天已有轮牌行且不是未到岗的，按离岗处理（状态 off、位置不变、记 leave 事件）；正在服务的不能停用，与离岗一致。
// 先锁全部队列行再锁轮牌行，加锁顺序与 set_queue_members 相同。
func leaveQueuesOnDeactivate(ctx context.Context, env ops.Env, staffID uuid.UUID) error {
	store := env.Caller.StoreID
	queues, err := env.Q.LockAllRotationQueues(ctx, store)
	if err != nil {
		return err
	}
	members, err := env.Q.ListAllRotationMembers(ctx, store)
	if err != nil {
		return err
	}
	joined := map[uuid.UUID]bool{}
	for _, m := range members {
		if m.StaffID == staffID {
			joined[m.QueueID] = true
		}
	}
	if len(joined) == 0 {
		return nil
	}
	day, err := settings.BusinessDate(ctx, env.Q, store, env.Now)
	if err != nil {
		return err
	}
	for _, queue := range queues {
		if !joined[queue.ID] {
			continue
		}
		turns, err := loadTurns(ctx, env, queue.ID, day)
		if err != nil {
			return err
		}
		if index := indexOf(turns, staffID); index >= 0 && turns[index].turn.Status != StatusOff {
			turn := &turns[index]
			if turn.turn.Status == StatusServing {
				return ops.Rule("员工正在服务中，请先结账或撤销接客再停用")
			}
			turn.turn.Status = StatusOff
			turn.turn.RestUntil = timeValue(nil)
			turn.dirty = true
			if err := recordEvent(ctx, env, queue.ID, day, &staffID, "leave", nil, nil, position(turn.turn.Position), position(turn.turn.Position), nil, nil, nil); err != nil {
				return err
			}
			if err := persistTurns(ctx, env, queue.ID, day, turns, true); err != nil {
				return err
			}
		}
		if err := env.Q.DeleteRotationMember(ctx, dbgen.DeleteRotationMemberParams{StoreID: store, QueueID: queue.ID, StaffID: staffID}); err != nil {
			return err
		}
	}
	return nil
}
