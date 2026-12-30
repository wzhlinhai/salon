package booking

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 填槽位起草预约（工单 #615，slotfill/filler）在起草前用这两个函数先算出时段、查出冲突，
// 好把「阿峰 15:00–16:00 已有预约」这样的话交给模型去问员工；起草时 create_appointment / reschedule_appointment 照旧再检查一遍。

// SlotConflict 是一位员工某段时间已经被占：和另一个预约或私约占位重叠，或者正在服务到店顾客。
type SlotConflict struct {
	Kind     string    // KindAppointment、KindBlock，或 ConflictWalkin
	StartsAt time.Time // 占用的开始；到店顾客的占用记成要约的开始时刻（只用 EndsAt 说预计几点结束）
	EndsAt   time.Time // 占用的结束；到店顾客是预计结束
}

// ConflictWalkin 是 SlotConflict.Kind 里「在服务到店顾客」。
const ConflictWalkin = "walk_in"

// plannedEnd 是新建预约的结束时刻：给了就用给的，否则按项目时长相加，项目都没设时长用门店默认时长。
func plannedEnd(rules settings.Rules, startsAt time.Time, itemMinutes int, endsAt *time.Time) time.Time {
	if endsAt != nil {
		return *endsAt
	}
	if itemMinutes > 0 {
		return startsAt.Add(time.Duration(itemMinutes) * time.Minute)
	}
	return startsAt.Add(time.Duration(rules.BookingDefaultMinutes()) * time.Minute)
}

// PlannedEnd 按 create_appointment 的规则算新建预约的结束时刻。项目不存在、重复按规则错误返回。
func PlannedEnd(ctx context.Context, env ops.Env, startsAt time.Time, itemIDs []uuid.UUID, endsAt *time.Time) (time.Time, error) {
	rules, err := rulesFor(ctx, env, startsAt)
	if err != nil {
		return time.Time{}, err
	}
	in := make([]AppointmentItemInput, len(itemIDs))
	for i, id := range itemIDs {
		in[i] = AppointmentItemInput{ItemID: id}
	}
	_, total, err := selectedItems(ctx, env, in)
	if err != nil {
		return time.Time{}, err
	}
	return plannedEnd(rules, startsAt, total, endsAt), nil
}

// IsOvertime 说这段预约有没有超过那天的关门时间：超过的要店员确认加班。
func IsOvertime(ctx context.Context, env ops.Env, startsAt, endsAt time.Time) (bool, error) {
	rules, err := rulesFor(ctx, env, startsAt)
	if err != nil {
		return false, err
	}
	s, err := loadSchedule(ctx, env.Q, env.Caller.StoreID, rules, env.Now, startsAt)
	if err != nil {
		return false, err
	}
	return s.overtime(endsAt), nil
}

// FindSlotConflict 查这位员工这段时间有没有被占，判断和 create_appointment / reschedule_appointment 相同：
// 待确认、已确认的预约和私约占位不能重叠（相切可以，exclude 是改约时自己那条），也不能和服务到店顾客重叠（customerID 自己的挂单不算）。
// 不冲突返回 nil。
func FindSlotConflict(ctx context.Context, env ops.Env, staffID uuid.UUID, customerID uuid.UUID, startsAt, endsAt time.Time, exclude *uuid.UUID) (*SlotConflict, error) {
	row, err := findOverlap(ctx, env, staffID, startsAt, endsAt, exclude)
	if err == nil {
		return &SlotConflict{Kind: row.Kind, StartsAt: row.StartsAt.Time, EndsAt: row.EndsAt.Time}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	busyUntil, err := walkinBusyUntil(ctx, env, staffID, customerID, startsAt, endsAt)
	if err != nil || busyUntil.IsZero() {
		return nil, err
	}
	return &SlotConflict{Kind: ConflictWalkin, StartsAt: startsAt, EndsAt: busyUntil}, nil
}

// InStaffScope 说调用者能不能看、改这位员工的预约：只限本人的（发型师）只认自己。
func InStaffScope(env ops.Env, staffID uuid.UUID) bool { return inStaffScope(env, staffID) }
