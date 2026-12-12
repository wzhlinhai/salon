package rotation

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/booking"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

// GetStaffFloorInput 没有参数：在岗状态总是本店此刻的。
type GetStaffFloorInput struct{}

// StaffFloor 是在岗状态：每位在职员工的岗位、手上没结账的单、今天下一个预约，以及每个在用轮牌此刻轮到谁。
// 前台派人、首页「在岗」、轮牌页都从这里读同一份状态，不各自推算。
type StaffFloor struct {
	Staff  []FloorStaff `json:"staff" doc:"本店在职员工，按建档顺序"`
	Queues []FloorQueue `json:"queues" doc:"在用的轮牌队列"`
}

// FloorStaff 是一位员工此刻的状态。
type FloorStaff struct {
	PositionID        *uuid.UUID     `json:"position_id" nullable:"true" doc:"岗位，见 list_positions"`
	PositionName      *string        `json:"position_name" nullable:"true"`
	NextAppointmentAt *time.Time     `json:"next_appointment_at" nullable:"true" doc:"今天还没结束的下一个预约或私约占位的开始时刻"`
	Staff             staff.Ref      `json:"staff"`
	Serving           []FloorServing `json:"serving" doc:"今天还没结账的单在他身上的占用，按开始时刻"`
}

// FloorServing 是一张没结账的单在这位员工身上的一段占用，至几点按项目时长推算。
type FloorServing struct {
	StartsAt   time.Time `json:"starts_at"`
	EndsAt     time.Time `json:"ends_at"`
	OrderID    uuid.UUID `json:"order_id"`
	CustomerID uuid.UUID `json:"customer_id"`
}

// FloorQueue 是一个在用轮牌此刻的顺序。
type FloorQueue struct {
	NextStaffID *uuid.UUID  `json:"next_staff_id" nullable:"true" doc:"现在按接散客会接到的人：跳过离岗、休息、盖牌、服务中和被预约占住的人；没人可接为空"`
	Name        string      `json:"name"`
	Entries     []FloorTurn `json:"entries" doc:"今天的牌，按位置"`
	ID          uuid.UUID   `json:"id"`
}

// FloorTurn 是牌上的一位员工。
type FloorTurn struct {
	RestUntil *time.Time `json:"rest_until" nullable:"true"`
	Status    string     `json:"status" enum:"off,waiting,serving,resting,covered"`
	StaffID   uuid.UUID  `json:"staff_id"`
}

func getStaffFloor(ctx context.Context, env ops.Env, _ *GetStaffFloorInput) (*StaffFloor, error) {
	day, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return nil, err
	}
	dayEnd, err := settings.BusinessDayDeadline(ctx, env.Q, env.Caller.StoreID, day)
	if err != nil {
		return nil, err
	}
	rows, err := env.Q.ListFloorStaff(ctx, dbgen.ListFloorStaffParams{StoreID: env.Caller.StoreID, Now: timeValue(&env.Now), DayEnd: timeValue(&dayEnd)})
	if err != nil {
		return nil, err
	}
	occupancies, err := booking.WalkinOccupancies(ctx, env, nil)
	if err != nil {
		return nil, err
	}
	serving := map[uuid.UUID][]FloorServing{}
	for _, o := range occupancies {
		serving[o.StaffID] = append(serving[o.StaffID], FloorServing{OrderID: o.OrderID, CustomerID: o.CustomerID, StartsAt: o.StartsAt, EndsAt: o.EndsAt})
	}
	out := &StaffFloor{Staff: make([]FloorStaff, 0, len(rows)), Queues: []FloorQueue{}}
	for _, row := range rows {
		entry := FloorStaff{
			Staff: staff.Ref{ID: row.ID, Name: row.Name}, PositionID: row.PositionID, PositionName: row.PositionName,
			NextAppointmentAt: timePtr(row.NextAppointmentAt), Serving: serving[row.ID],
		}
		if entry.Serving == nil {
			entry.Serving = []FloorServing{}
		}
		out.Staff = append(out.Staff, entry)
	}
	queues, err := env.Q.ListRotationQueues(ctx, env.Caller.StoreID)
	if err != nil {
		return nil, err
	}
	members, err := env.Q.ListAllRotationMembers(ctx, env.Caller.StoreID)
	if err != nil {
		return nil, err
	}
	// 停用员工在同一事务里移出队列成员（deactivate_staff），成员就都是在职的。
	activeMembers := map[uuid.UUID]map[uuid.UUID]bool{}
	for _, m := range members {
		if activeMembers[m.QueueID] == nil {
			activeMembers[m.QueueID] = map[uuid.UUID]bool{}
		}
		activeMembers[m.QueueID][m.StaffID] = true
	}
	rules, err := settings.Effective(ctx, env.Q, env.Caller.StoreID, day)
	if err != nil {
		return nil, err
	}
	perQueue := make([][]turnState, 0, len(queues))
	waiting := []uuid.UUID{}
	for _, queue := range queues {
		if !queue.Active {
			continue
		}
		turns, err := prepareTurnsRead(ctx, env, queue, day, rules)
		if err != nil {
			return nil, err
		}
		perQueue = append(perQueue, turns)
		for _, t := range turns {
			if t.turn.Status == StatusWaiting {
				waiting = append(waiting, t.turn.StaffID)
			}
		}
	}
	occupied, err := booking.OccupiedStaff(ctx, env.Q, env.Caller.StoreID, waiting, env.Now)
	if err != nil {
		return nil, err
	}
	i := 0
	for _, queue := range queues {
		if !queue.Active {
			continue
		}
		turns := perQueue[i]
		i++
		view := FloorQueue{ID: queue.ID, Name: queue.Name, Entries: make([]FloorTurn, 0, len(turns))}
		for _, t := range turns {
			view.Entries = append(view.Entries, FloorTurn{StaffID: t.turn.StaffID, Status: t.turn.Status, RestUntil: timePtr(t.turn.RestUntil)})
		}
		if next, _ := nextUp(turns, activeMembers[queue.ID], occupied); next >= 0 {
			view.NextStaffID = &turns[next].turn.StaffID
		}
		out.Queues = append(out.Queues, view)
	}
	return out, nil
}
