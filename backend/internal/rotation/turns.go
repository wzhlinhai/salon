package rotation

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/booking"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

func daySetup(ctx context.Context, env ops.Env, queueID uuid.UUID, requireActive bool) (dbgen.RotationQueue, time.Time, settings.Rules, []turnState, error) {
	var queue dbgen.RotationQueue
	var err error
	if requireActive {
		queue, err = lockQueue(ctx, env, queueID)
	} else {
		queue, err = lockQueueAny(ctx, env, queueID)
	}
	if err != nil {
		return queue, time.Time{}, settings.Rules{}, nil, err
	}
	day, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return queue, time.Time{}, settings.Rules{}, nil, err
	}
	rules, err := settings.Effective(ctx, env.Q, env.Caller.StoreID, day)
	if err != nil {
		return queue, time.Time{}, settings.Rules{}, nil, err
	}
	turns, err := prepareTurnsWrite(ctx, env, queue, day, rules)
	if err != nil {
		return queue, time.Time{}, settings.Rules{}, nil, err
	}
	return queue, day, rules, turns, nil
}

func lockOpenOrder(ctx context.Context, env ops.Env, id uuid.UUID) (dbgen.Order, error) {
	row, err := env.Q.LockOrder(ctx, dbgen.LockOrderParams{StoreID: env.Caller.StoreID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return dbgen.Order{}, ops.ErrNotFound
	}
	if err != nil {
		return dbgen.Order{}, err
	}
	if row.Status != "open" {
		return dbgen.Order{}, ops.Rule("只能对未结账未撤单的单接客")
	}
	return row, nil
}

func finish(ctx context.Context, env ops.Env, queue dbgen.RotationQueue, day time.Time, turns []turnState) (*Rotation, error) {
	members, err := listQueueMembers(ctx, env, queue.ID)
	if err != nil {
		return nil, err
	}
	ids := []uuid.UUID{queue.CreatedBy}
	for _, turn := range turns {
		ids = append(ids, turn.turn.StaffID)
	}
	for _, member := range members {
		ids = append(ids, member.StaffID)
	}
	refs, err := names(ctx, env.Q, env.Caller.StoreID, ids)
	if err != nil {
		return nil, err
	}
	view := rotationView(queue, day, turns, refs)
	view.Queue.Members = make([]Member, 0, len(members))
	// 停用员工在同一事务里移出队列成员，成员就都是在职的。
	active := make(map[uuid.UUID]bool, len(members))
	for _, member := range members {
		view.Queue.Members = append(view.Queue.Members, Member{Staff: refs[member.StaffID], SortOrder: int(member.SortOrder)})
		active[member.StaffID] = true
	}
	// 轮到谁和 assign_turn 用同一个 nextUp；轮牌页直接用这个，不必等另一个请求。停用的队列接不了散客，没有轮到谁。
	if !queue.Active {
		return &view, nil
	}
	waiting := []uuid.UUID{}
	for _, t := range turns {
		if t.turn.Status == StatusWaiting {
			waiting = append(waiting, t.turn.StaffID)
		}
	}
	occupied, err := booking.OccupiedStaff(ctx, env.Q, env.Caller.StoreID, waiting, env.Now)
	if err != nil {
		return nil, err
	}
	if next, _ := newBoard(turns).nextUp(active, occupied); next >= 0 {
		view.NextStaffID = &turns[next].turn.StaffID
	}
	return &view, nil
}

func joinRotation(ctx context.Context, env ops.Env, in *JoinRotationInput) (*Rotation, error) {
	queue, day, _, turns, err := daySetup(ctx, env, in.QueueID, true)
	if err != nil {
		return nil, err
	}
	if err := requireMember(ctx, env, queue.ID, in.StaffID); err != nil {
		return nil, err
	}
	if err := staff.LockAssignable(ctx, env.Q, env.Caller.StoreID, in.StaffID); err != nil {
		if errors.Is(err, staff.ErrNotAssignable) {
			return nil, ops.Rule("员工必须是本店在职员工")
		}
		return nil, err
	}
	b := newBoard(turns)
	event, existed, err := b.joinExisting(in.StaffID)
	if err != nil {
		return nil, err
	}
	if existed {
		if err := recordBoardEvents(ctx, env, queue.ID, day, []boardEvent{event}); err != nil {
			return nil, err
		}
	} else {
		max, err := env.Q.MaxRotationPosition(ctx, dbgen.MaxRotationPositionParams{StoreID: env.Caller.StoreID, QueueID: queue.ID, BusinessDate: dateValue(day)})
		if err != nil {
			return nil, err
		}
		_, err = env.Q.InsertRotationTurn(ctx, dbgen.InsertRotationTurnParams{
			TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, QueueID: queue.ID,
			BusinessDate: dateValue(day), StaffID: in.StaffID, Position: max + 1, Status: StatusWaiting,
		})
		if err != nil {
			return nil, err
		}
		turns, err = loadTurns(ctx, env, queue.ID, day)
		if err != nil {
			return nil, err
		}
		if err := recordEvent(ctx, env, queue.ID, day, &in.StaffID, "join", nil, nil, nil, position(max+1), nil, nil, nil); err != nil {
			return nil, err
		}
	}
	if err := persistTurns(ctx, env, queue.ID, day, turns, true); err != nil {
		return nil, err
	}
	return finish(ctx, env, queue, day, turns)
}

func leaveRotation(ctx context.Context, env ops.Env, in *LeaveRotationInput) (*Rotation, error) {
	queue, day, _, turns, err := daySetup(ctx, env, in.QueueID, true)
	if err != nil {
		return nil, err
	}
	if err := requireMember(ctx, env, queue.ID, in.StaffID); err != nil {
		return nil, err
	}
	event, err := newBoard(turns).leave(in.StaffID)
	if err != nil {
		return nil, err
	}
	if err := recordBoardEvents(ctx, env, queue.ID, day, []boardEvent{event}); err != nil {
		return nil, err
	}
	if err := persistTurns(ctx, env, queue.ID, day, turns, true); err != nil {
		return nil, err
	}
	return finish(ctx, env, queue, day, turns)
}

func assignTurn(ctx context.Context, env ops.Env, in *AssignTurnInput) (*Rotation, error) {
	if in.OrderID != nil {
		row, err := lockOpenOrder(ctx, env, *in.OrderID)
		if err != nil {
			return nil, err
		}
		if row.Backfill {
			return nil, ops.Rule("补录单不能接轮牌")
		}
	}
	queue, day, rules, turns, err := daySetup(ctx, env, in.QueueID, true)
	if err != nil {
		return nil, err
	}
	b := newBoard(turns)
	if in.StaffID != nil {
		if err := requireMember(ctx, env, queue.ID, *in.StaffID); err != nil {
			return nil, err
		}
		if err := staff.LockAssignable(ctx, env.Q, env.Caller.StoreID, *in.StaffID); err != nil {
			if errors.Is(err, staff.ErrNotAssignable) {
				return nil, ops.Rule("员工必须是本店在职员工")
			}
			return nil, err
		}
		var linkedOrders map[uuid.UUID]bool
		if index := b.indexOf(*in.StaffID); index >= 0 && b.turns[index].turn.Status == StatusServing && in.Designated && in.OrderID != nil {
			groups, err := loadServingLinks(ctx, env, &b.turns[index].turn.ID, uuid.Nil)
			if err != nil {
				return nil, err
			}
			if links := groups[b.turns[index].turn.ID]; links != nil {
				linkedOrders = links.orders
			}
		}
		event, err := b.assignStaff(*in.StaffID, env.Now, in.OrderID, in.Designated, linkedOrders)
		if err != nil {
			return nil, err
		}
		if err := recordBoardEvents(ctx, env, queue.ID, day, []boardEvent{event}); err != nil {
			return nil, err
		}
	} else {
		activeMembers, err := queueActiveMembers(ctx, env, queue.ID)
		if err != nil {
			return nil, err
		}
		waiting := make([]uuid.UUID, 0, len(turns))
		for i := range turns {
			if turns[i].turn.Status == StatusWaiting && activeMembers[turns[i].turn.StaffID] {
				waiting = append(waiting, turns[i].turn.StaffID)
			}
		}
		occupied, err := booking.OccupiedStaff(ctx, env.Q, env.Caller.StoreID, waiting, env.Now)
		if err != nil {
			return nil, err
		}
		events, assignErr := b.assignAuto(env.Now, in.OrderID, activeMembers, occupied, rulesFromSettings(rules))
		if err := recordBoardEvents(ctx, env, queue.ID, day, events); err != nil {
			return nil, err
		}
		if assignErr != nil {
			return nil, assignErr
		}
	}
	if err := persistTurns(ctx, env, queue.ID, day, b.turns, b.renumber); err != nil {
		return nil, err
	}
	return finish(ctx, env, queue, day, b.turns)
}

func releaseTurn(ctx context.Context, env ops.Env, in *ReleaseTurnInput) (*Rotation, error) {
	queue, day, _, turns, err := daySetup(ctx, env, in.QueueID, false)
	if err != nil {
		return nil, err
	}
	if err := requireMember(ctx, env, queue.ID, in.StaffID); err != nil {
		return nil, err
	}
	event, err := newBoard(turns).release(in.StaffID)
	if err != nil {
		return nil, err
	}
	if err := recordBoardEvents(ctx, env, queue.ID, day, []boardEvent{event}); err != nil {
		return nil, err
	}
	if err := persistTurns(ctx, env, queue.ID, day, turns, true); err != nil {
		return nil, err
	}
	return finish(ctx, env, queue, day, turns)
}

func skipStaff(ctx context.Context, env ops.Env, in *SkipStaffInput) (*Rotation, error) {
	var note *string
	if in.Note != nil {
		trimmed := strings.TrimSpace(*in.Note)
		if trimmed == "" {
			return nil, &ops.ToolError{Messages: []string{"跳过说明不能为空"}}
		}
		note = &trimmed
	}
	if in.Reason == SkipReasonOther && note == nil {
		return nil, ops.Rule("跳过原因为其他时要填写说明")
	}
	queue, day, rules, turns, err := daySetup(ctx, env, in.QueueID, true)
	if err != nil {
		return nil, err
	}
	if err := requireMember(ctx, env, queue.ID, in.StaffID); err != nil {
		return nil, err
	}
	event, err := newBoard(turns).skip(in.StaffID, in.Reason, note, rulesFromSettings(rules))
	if err != nil {
		return nil, err
	}
	if err := recordBoardEvents(ctx, env, queue.ID, day, []boardEvent{event}); err != nil {
		return nil, err
	}
	if err := persistTurns(ctx, env, queue.ID, day, turns, true); err != nil {
		return nil, err
	}
	return finish(ctx, env, queue, day, turns)
}

func coverTurn(ctx context.Context, env ops.Env, in *CoverTurnInput) (*Rotation, error) {
	queue, day, _, turns, err := daySetup(ctx, env, in.QueueID, true)
	if err != nil {
		return nil, err
	}
	if err := requireMember(ctx, env, queue.ID, in.StaffID); err != nil {
		return nil, err
	}
	event, err := newBoard(turns).cover(in.StaffID)
	if err != nil {
		return nil, err
	}
	if err := recordBoardEvents(ctx, env, queue.ID, day, []boardEvent{event}); err != nil {
		return nil, err
	}
	if err := persistTurns(ctx, env, queue.ID, day, turns, true); err != nil {
		return nil, err
	}
	return finish(ctx, env, queue, day, turns)
}

func uncoverTurn(ctx context.Context, env ops.Env, in *UncoverTurnInput) (*Rotation, error) {
	queue, day, _, turns, err := daySetup(ctx, env, in.QueueID, true)
	if err != nil {
		return nil, err
	}
	if err := requireMember(ctx, env, queue.ID, in.StaffID); err != nil {
		return nil, err
	}
	event, err := newBoard(turns).uncover(in.StaffID)
	if err != nil {
		return nil, err
	}
	if err := recordBoardEvents(ctx, env, queue.ID, day, []boardEvent{event}); err != nil {
		return nil, err
	}
	if err := persistTurns(ctx, env, queue.ID, day, turns, true); err != nil {
		return nil, err
	}
	return finish(ctx, env, queue, day, turns)
}

func restStaff(ctx context.Context, env ops.Env, in *RestStaffInput) (*Rotation, error) {
	queue, day, _, turns, err := daySetup(ctx, env, in.QueueID, true)
	if err != nil {
		return nil, err
	}
	if err := requireMember(ctx, env, queue.ID, in.StaffID); err != nil {
		return nil, err
	}
	event, err := newBoard(turns).rest(in.StaffID, env.Now, in.Minutes)
	if err != nil {
		return nil, err
	}
	if err := recordBoardEvents(ctx, env, queue.ID, day, []boardEvent{event}); err != nil {
		return nil, err
	}
	if err := persistTurns(ctx, env, queue.ID, day, turns, true); err != nil {
		return nil, err
	}
	return finish(ctx, env, queue, day, turns)
}

func endRest(ctx context.Context, env ops.Env, in *EndRestInput) (*Rotation, error) {
	queue, day, _, turns, err := daySetup(ctx, env, in.QueueID, true)
	if err != nil {
		return nil, err
	}
	if err := requireMember(ctx, env, queue.ID, in.StaffID); err != nil {
		return nil, err
	}
	event, err := newBoard(turns).endRest(in.StaffID)
	if err != nil {
		return nil, err
	}
	if err := recordBoardEvents(ctx, env, queue.ID, day, []boardEvent{event}); err != nil {
		return nil, err
	}
	if err := persistTurns(ctx, env, queue.ID, day, turns, true); err != nil {
		return nil, err
	}
	return finish(ctx, env, queue, day, turns)
}

func dragTurn(ctx context.Context, env ops.Env, in *DragTurnInput) (*Rotation, error) {
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		return nil, &ops.ToolError{Messages: []string{"拖动原因不能为空"}}
	}
	queue, day, _, turns, err := daySetup(ctx, env, in.QueueID, true)
	if err != nil {
		return nil, err
	}
	if err := requireMember(ctx, env, queue.ID, in.StaffID); err != nil {
		return nil, err
	}
	event, err := newBoard(turns).drag(in.StaffID, in.ToPosition, reason)
	if err != nil {
		return nil, err
	}
	if err := recordBoardEvents(ctx, env, queue.ID, day, []boardEvent{event}); err != nil {
		return nil, err
	}
	if err := persistTurns(ctx, env, queue.ID, day, turns, true); err != nil {
		return nil, err
	}
	return finish(ctx, env, queue, day, turns)
}
