package booking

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

// 低风险操作的声明（ADR-0014）：建占位和取消占位互为反向；建预约的反向是取消预约；改约的反向是改回原来的时间和发型师。
// 确认预约（待确认到已确认）没有反向操作，状态机不允许退回待确认，所以不在名单里。

// undoNote 是撤回建预约时写进取消说明的话。
const undoNote = "AI 直接执行后员工撤回"

// overtimeNeedsStaff 是加班预约不直接办、改成起草的原因。
const overtimeNeedsStaff = "超过关门时间算加班，要店员确认"

func clock(t time.Time) string { return t.In(settings.Location).Format("1月2日 15:04") }

func span(starts, ends time.Time) string {
	return clock(starts) + "–" + ends.In(settings.Location).Format("15:04")
}

func staffName(ctx context.Context, env ops.Env, id uuid.UUID) (string, error) {
	rows, err := env.Q.StaffNames(ctx, dbgen.StaffNamesParams{StoreID: env.Caller.StoreID, Ids: []uuid.UUID{id}})
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", ops.Rule("员工不存在")
	}
	return rows[0].Name, nil
}

func customerName(ctx context.Context, env ops.Env, id uuid.UUID) (string, error) {
	rows, err := env.Q.GetCustomers(ctx, dbgen.GetCustomersParams{StoreID: env.Caller.StoreID, Ids: []uuid.UUID{id}})
	if err != nil {
		return "", err
	}
	if len(rows) == 0 || rows[0].Name == nil || *rows[0].Name == "" {
		return "顾客", nil
	}
	return *rows[0].Name, nil
}

func plainAppointment(ctx context.Context, env ops.Env, id uuid.UUID) (dbgen.Appointment, error) {
	row, err := env.Q.GetAppointment(ctx, dbgen.GetAppointmentParams{StoreID: env.Caller.StoreID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return row, ops.ErrNotFound
	}
	return row, err
}

type placement struct {
	StaffID  uuid.UUID  `json:"staff_id"`
	StartsAt time.Time  `json:"starts_at"`
	EndsAt   time.Time  `json:"ends_at"`
	Note     *string    `json:"note,omitempty"`
	ID       *uuid.UUID `json:"id,omitempty"`
}

func readPlacement(ctx context.Context, env ops.Env, id uuid.UUID) (json.RawMessage, error) {
	row, err := plainAppointment(ctx, env, id)
	if err != nil {
		return nil, err
	}
	return json.Marshal(placement{StaffID: row.StaffID, StartsAt: row.StartsAt.Time, EndsAt: row.EndsAt.Time, Note: row.Note})
}

// appointmentState 是预约（或占位）现在的状态、发型师和时间：执行之后别人再改约、取消，这几项就会变。
type appointmentState struct {
	Status   string    `json:"status"`
	StaffID  uuid.UUID `json:"staff_id"`
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
}

func readAppointmentState(ctx context.Context, env ops.Env, id uuid.UUID) (any, error) {
	row, err := plainAppointment(ctx, env, id)
	if err != nil {
		return nil, err
	}
	return appointmentState{Status: row.Status, StaffID: row.StaffID, StartsAt: row.StartsAt.Time.UTC(), EndsAt: row.EndsAt.Time.UTC()}, nil
}

func createBlockLowRisk() *ops.LowRisk[CreateBlockInput, Appointment] {
	return &ops.LowRisk[CreateBlockInput, Appointment]{
		Inverse: "cancel_block",
		Describe: func(ctx context.Context, env ops.Env, in *CreateBlockInput) (string, error) {
			name, err := staffName(ctx, env, in.StaffID)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("%s私约占位 %s", name, span(in.StartsAt, in.EndsAt)), nil
		},
		State: func(ctx context.Context, env ops.Env, _ *CreateBlockInput, out *Appointment, _ json.RawMessage) (any, error) {
			return readAppointmentState(ctx, env, out.ID)
		},
		Undo: func(_ *CreateBlockInput, out *Appointment, _ json.RawMessage) (any, error) {
			return CancelBlockInput{ID: out.ID}, nil
		},
	}
}

func cancelBlockLowRisk() *ops.LowRisk[CancelBlockInput, Appointment] {
	return &ops.LowRisk[CancelBlockInput, Appointment]{
		Inverse: "create_block",
		Describe: func(ctx context.Context, env ops.Env, in *CancelBlockInput) (string, error) {
			row, err := plainAppointment(ctx, env, in.ID)
			if err != nil {
				return "", err
			}
			name, err := staffName(ctx, env, row.StaffID)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("取消%s的私约占位 %s", name, span(row.StartsAt.Time, row.EndsAt.Time)), nil
		},
		// 撤回就是照原来的发型师、时间、备注重新建一个占位；原值在执行前存下。
		Capture: func(ctx context.Context, env ops.Env, in *CancelBlockInput) (json.RawMessage, error) {
			return readPlacement(ctx, env, in.ID)
		},
		State: func(ctx context.Context, env ops.Env, in *CancelBlockInput, _ *Appointment, _ json.RawMessage) (any, error) {
			return readAppointmentState(ctx, env, in.ID)
		},
		Undo: func(_ *CancelBlockInput, _ *Appointment, before json.RawMessage) (any, error) {
			var p placement
			if err := json.Unmarshal(before, &p); err != nil {
				return nil, err
			}
			return CreateBlockInput{StaffID: p.StaffID, StartsAt: p.StartsAt, EndsAt: p.EndsAt, Note: p.Note}, nil
		},
	}
}

func createAppointmentLowRisk() *ops.LowRisk[CreateAppointmentInput, Appointment] {
	return &ops.LowRisk[CreateAppointmentInput, Appointment]{
		Inverse: "cancel_appointment",
		Describe: func(ctx context.Context, env ops.Env, in *CreateAppointmentInput) (string, error) {
			name, err := staffName(ctx, env, in.StaffID)
			if err != nil {
				return "", err
			}
			who := "顾客"
			if in.CustomerID != nil {
				if who, err = customerName(ctx, env, *in.CustomerID); err != nil {
					return "", err
				}
			}
			return fmt.Sprintf("%s约%s %s", who, name, clock(in.StartsAt)), nil
		},
		// 没指定已有顾客会按名字手机号新建顾客，撤回取消预约时撤不掉这个顾客，不直接办。
		Capture: func(_ context.Context, _ ops.Env, in *CreateAppointmentInput) (json.RawMessage, error) {
			if in.Overtime {
				return nil, ops.NotRevertible(overtimeNeedsStaff)
			}
			if in.CustomerID == nil {
				return nil, ops.NotRevertible("没有指定已有顾客，会新建顾客档案，撤回不了")
			}
			return nil, nil
		},
		State: func(ctx context.Context, env ops.Env, _ *CreateAppointmentInput, out *Appointment, _ json.RawMessage) (any, error) {
			return readAppointmentState(ctx, env, out.ID)
		},
		Undo: func(_ *CreateAppointmentInput, out *Appointment, _ json.RawMessage) (any, error) {
			note := undoNote
			return CancelAppointmentInput{ID: out.ID, Reason: CancelReasonOther, Note: &note}, nil
		},
	}
}

func rescheduleLowRisk() *ops.LowRisk[RescheduleAppointmentInput, Appointment] {
	return &ops.LowRisk[RescheduleAppointmentInput, Appointment]{
		Inverse: "reschedule_appointment",
		Describe: func(ctx context.Context, env ops.Env, in *RescheduleAppointmentInput) (string, error) {
			row, err := plainAppointment(ctx, env, in.ID)
			if err != nil {
				return "", err
			}
			who := "预约"
			if row.CustomerID != nil {
				name, err := customerName(ctx, env, *row.CustomerID)
				if err != nil {
					return "", err
				}
				who = name + "的预约"
			}
			staffID := row.StaffID
			if in.StaffID != nil {
				staffID = *in.StaffID
			}
			name, err := staffName(ctx, env, staffID)
			if err != nil {
				return "", err
			}
			starts := row.StartsAt.Time
			if in.StartsAt != nil {
				starts = *in.StartsAt
			}
			return fmt.Sprintf("把%s改到 %s（%s）", who, clock(starts), name), nil
		},
		Capture: func(ctx context.Context, env ops.Env, in *RescheduleAppointmentInput) (json.RawMessage, error) {
			if in.Overtime {
				return nil, ops.NotRevertible(overtimeNeedsStaff)
			}
			return readPlacement(ctx, env, in.ID)
		},
		State: func(ctx context.Context, env ops.Env, in *RescheduleAppointmentInput, _ *Appointment, _ json.RawMessage) (any, error) {
			return readAppointmentState(ctx, env, in.ID)
		},
		Undo: func(in *RescheduleAppointmentInput, _ *Appointment, before json.RawMessage) (any, error) {
			var p placement
			if err := json.Unmarshal(before, &p); err != nil {
				return nil, err
			}
			// 原来就是加班的预约也要能改回去。
			reason := "AI 直接执行后员工撤回"
			return RescheduleAppointmentInput{ID: in.ID, StaffID: &p.StaffID, StartsAt: &p.StartsAt, EndsAt: &p.EndsAt, Overtime: true, Reason: &reason}, nil
		},
	}
}
