package rotation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 低风险操作的声明（ADR-0014）：入轮牌和离轮牌互为反向，休息和结束休息互为反向。

// describeTurn 用名字说清「谁、在哪个轮牌、要怎么样」，不含编号。
func describeTurn(ctx context.Context, env ops.Env, queueID, staffID uuid.UUID, what string) (string, error) {
	queue, err := env.Q.GetRotationQueue(ctx, dbgen.GetRotationQueueParams{StoreID: env.Caller.StoreID, ID: queueID})
	if err != nil {
		return "", queueError(err)
	}
	refs, err := names(ctx, env.Q, env.Caller.StoreID, []uuid.UUID{staffID})
	if err != nil {
		return "", err
	}
	ref, ok := refs[staffID]
	if !ok {
		return "", ops.Rule("员工不存在")
	}
	return fmt.Sprintf("%s%s（%s）", ref.Name, what, queue.Name), nil
}

// currentTurn 读调用者门店当前营业日里 staffID 在 queueID 的轮牌状态，只读；没有这一行时 ok 为 false。
func currentTurn(ctx context.Context, env ops.Env, queueID, staffID uuid.UUID) (dbgen.RotationTurn, bool, error) {
	day, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return dbgen.RotationTurn{}, false, err
	}
	turns, err := loadTurnsRead(ctx, env, queueID, day)
	if err != nil {
		return dbgen.RotationTurn{}, false, err
	}
	at := newBoard(turns).indexOf(staffID)
	if at < 0 {
		return dbgen.RotationTurn{}, false, nil
	}
	return turns[at].turn, true, nil
}

// eventState 是这个员工在这个队列当天最新一条轮牌事件的编号：执行之后别人再动他（接客、跳过、离开、休息……）都会多一条事件，
// 所以编号变了就是又被改过。没有事件时编号为空。
type eventState struct {
	EventID   *uuid.UUID `json:"event_id"`
	RestUntil *time.Time `json:"rest_until,omitempty"`
}

func latestEvent(ctx context.Context, env ops.Env, queueID, staffID uuid.UUID) (*dbgen.LatestRotationEventForStaffRow, error) {
	day, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return nil, err
	}
	row, err := env.Q.LatestRotationEventForStaff(ctx, dbgen.LatestRotationEventForStaffParams{
		StoreID: env.Caller.StoreID, QueueID: queueID, BusinessDate: dateValue(day), StaffID: &staffID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func staffEventState(ctx context.Context, env ops.Env, queueID, staffID uuid.UUID, withRest bool) (any, error) {
	st := eventState{}
	if row, err := latestEvent(ctx, env, queueID, staffID); err != nil {
		return nil, err
	} else if row != nil {
		st.EventID = &row.ID
	}
	if withRest {
		turn, ok, err := currentTurn(ctx, env, queueID, staffID)
		if err != nil {
			return nil, err
		}
		if ok {
			st.RestUntil = timePtr(turn.RestUntil)
		}
	}
	return st, nil
}

type queueStaff struct {
	QueueID uuid.UUID `json:"queue_id"`
	StaffID uuid.UUID `json:"staff_id"`
}

func joinLowRisk() *ops.LowRisk[JoinRotationInput, Rotation] {
	return &ops.LowRisk[JoinRotationInput, Rotation]{
		Inverse: "leave_rotation",
		State: func(ctx context.Context, env ops.Env, in *JoinRotationInput, _ *Rotation, _ json.RawMessage) (any, error) {
			return staffEventState(ctx, env, in.QueueID, in.StaffID, false)
		},
		Describe: func(ctx context.Context, env ops.Env, in *JoinRotationInput) (string, error) {
			return describeTurn(ctx, env, in.QueueID, in.StaffID, "入轮牌")
		},
		Undo: func(in *JoinRotationInput, _ *Rotation, _ json.RawMessage) (any, error) {
			return queueStaff{QueueID: in.QueueID, StaffID: in.StaffID}, nil
		},
	}
}

func leaveLowRisk() *ops.LowRisk[LeaveRotationInput, Rotation] {
	return &ops.LowRisk[LeaveRotationInput, Rotation]{
		Inverse: "join_rotation",
		State: func(ctx context.Context, env ops.Env, in *LeaveRotationInput, _ *Rotation, _ json.RawMessage) (any, error) {
			return staffEventState(ctx, env, in.QueueID, in.StaffID, false)
		},
		Describe: func(ctx context.Context, env ops.Env, in *LeaveRotationInput) (string, error) {
			return describeTurn(ctx, env, in.QueueID, in.StaffID, "离开轮牌")
		},
		// 入轮牌只能把人放回等待；离开之前不是等待（休息、盖牌）的撤不回原状，不直接办。
		Capture: func(ctx context.Context, env ops.Env, in *LeaveRotationInput) (json.RawMessage, error) {
			turn, ok, err := currentTurn(ctx, env, in.QueueID, in.StaffID)
			if err != nil {
				return nil, err
			}
			if ok && turn.Status != StatusWaiting && turn.Status != StatusOff && turn.Status != StatusServing {
				return nil, ops.NotRevertible("员工现在不是等待状态，离开后再入轮牌回不到原来的状态")
			}
			return nil, nil
		},
		Undo: func(in *LeaveRotationInput, _ *Rotation, _ json.RawMessage) (any, error) {
			return queueStaff{QueueID: in.QueueID, StaffID: in.StaffID}, nil
		},
	}
}

func restLowRisk() *ops.LowRisk[RestStaffInput, Rotation] {
	return &ops.LowRisk[RestStaffInput, Rotation]{
		Inverse: "end_rest",
		State: func(ctx context.Context, env ops.Env, in *RestStaffInput, _ *Rotation, _ json.RawMessage) (any, error) {
			return staffEventState(ctx, env, in.QueueID, in.StaffID, true)
		},
		Describe: func(ctx context.Context, env ops.Env, in *RestStaffInput) (string, error) {
			return describeTurn(ctx, env, in.QueueID, in.StaffID, fmt.Sprintf("休息 %d 分钟", in.Minutes))
		},
		// 休息到点自然结束后员工回到等待，撤回「休息」已没有东西可撤：按撤回成功处理。
		// 条件：到点了，并且之后没有别的事件，或只多了到点自然结束的那一条（事件时刻就是休息结束的时刻）。
		Lapsed: func(ctx context.Context, env ops.Env, in *RestStaffInput, _ *Rotation, _, after json.RawMessage) (bool, error) {
			var st eventState
			if err := json.Unmarshal(after, &st); err != nil || st.RestUntil == nil || st.RestUntil.After(env.Now) {
				return false, nil
			}
			row, err := latestEvent(ctx, env, in.QueueID, in.StaffID)
			if err != nil || row == nil {
				return false, err
			}
			if st.EventID != nil && row.ID == *st.EventID {
				return true, nil
			}
			return row.Kind == "rest_end" && row.CreatedAt.Valid && row.CreatedAt.Time.Equal(*st.RestUntil), nil
		},
		Undo: func(in *RestStaffInput, _ *Rotation, _ json.RawMessage) (any, error) {
			return queueStaff{QueueID: in.QueueID, StaffID: in.StaffID}, nil
		},
	}
}

func endRestLowRisk() *ops.LowRisk[EndRestInput, Rotation] {
	return &ops.LowRisk[EndRestInput, Rotation]{
		Inverse: "rest_staff",
		State: func(ctx context.Context, env ops.Env, in *EndRestInput, _ *Rotation, _ json.RawMessage) (any, error) {
			return staffEventState(ctx, env, in.QueueID, in.StaffID, false)
		},
		Describe: func(ctx context.Context, env ops.Env, in *EndRestInput) (string, error) {
			return describeTurn(ctx, env, in.QueueID, in.StaffID, "结束休息")
		},
		// 撤回要把人放回休息：存下执行时还剩多少分钟（向上取整，至少 1），撤回时从撤回那一刻重新计时。
		Capture: func(ctx context.Context, env ops.Env, in *EndRestInput) (json.RawMessage, error) {
			turn, ok, err := currentTurn(ctx, env, in.QueueID, in.StaffID)
			if err != nil || !ok || turn.Status != StatusResting {
				return nil, err
			}
			minutes := 1
			if until := timePtr(turn.RestUntil); until != nil {
				if left := until.Sub(env.Now); left > 0 {
					minutes = int((left + time.Minute - 1) / time.Minute)
				}
			}
			minutes = min(max(minutes, 1), 240)
			return json.Marshal(struct {
				Minutes int `json:"minutes"`
			}{minutes})
		},
		Undo: func(in *EndRestInput, _ *Rotation, before json.RawMessage) (any, error) {
			var b struct {
				Minutes int `json:"minutes"`
			}
			if err := json.Unmarshal(before, &b); err != nil || b.Minutes < 1 {
				return nil, fmt.Errorf("end_rest low risk: missing rest minutes")
			}
			return RestStaffInput{QueueID: in.QueueID, StaffID: in.StaffID, Minutes: b.Minutes}, nil
		},
	}
}
