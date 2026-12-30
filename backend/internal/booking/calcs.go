package booking

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 预约状态只能沿这张表前进；任何表外的变化都拒绝。
var statusTransitions = map[string]map[string]bool{
	StatusPending:   {StatusConfirmed: true, StatusCancelled: true},
	StatusConfirmed: {StatusCompleted: true, StatusCancelled: true, StatusNoShow: true},
}

func requireTransition(row dbgen.Appointment, to string) error {
	if statusTransitions[row.Status][to] {
		return nil
	}
	return ops.Rule("预约状态不能从 " + row.Status + " 变更为 " + to)
}

// CheckLeadTime 检查顾客自助预约是否满足提前量；前台代约不调用它，P0-19 自助预约复用。
func CheckLeadTime(requiredMinutes int, now, startsAt time.Time) error {
	if requiredMinutes <= 0 {
		return nil
	}
	if startsAt.Before(now.Add(time.Duration(requiredMinutes) * time.Minute)) {
		return ops.Rule(fmt.Sprintf("预约至少要提前 %d 分钟", requiredMinutes))
	}
	return nil
}

// schedule 是检查预约时间要用的营业日：现在是哪一天、预约开始算哪一天、那天几点关门、几点算第二天。
type schedule struct {
	today    time.Time // 现在所属的营业日
	day      time.Time // 预约开始所属的营业日
	open     time.Time
	close    time.Time
	deadline time.Time // 营业日 day 的结束时刻，加班最晚到这里
	rules    settings.Rules
}

// loadSchedule 按预约开始的时刻读出它所属营业日的时间；rules 是那个营业日执行的设置。
func loadSchedule(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, rules settings.Rules, now, startsAt time.Time) (schedule, error) {
	days, err := settings.BusinessDates(ctx, q, storeID, []time.Time{now, startsAt})
	if err != nil {
		return schedule{}, err
	}
	deadline, err := settings.BusinessDayDeadline(ctx, q, storeID, days[1])
	if err != nil {
		return schedule{}, err
	}
	start, err := localDayStart(days[1])
	if err != nil {
		return schedule{}, err
	}
	open, err := localClock(start, rules.BusinessHours().Open)
	if err != nil {
		return schedule{}, err
	}
	closes, err := localClock(start, rules.BusinessHours().Close)
	if err != nil {
		return schedule{}, err
	}
	return schedule{today: days[0], day: days[1], open: open, close: closes, deadline: deadline, rules: rules}, nil
}

// overtime 说这段时间有没有超过关门时间。
func (s schedule) overtime(endsAt time.Time) bool { return endsAt.After(s.close) }

// check 检查预约是否落在营业时段、可约天数和今天之内；allowOvertime 时可以晚过关门，最晚到这个营业日结束。
func (s schedule) check(now, startsAt, endsAt time.Time, allowOvertime bool) error {
	if !endsAt.After(startsAt) {
		return ops.Rule("结束时间要晚于开始时间")
	}
	hours := s.rules.BusinessHours()
	if startsAt.Before(s.open) {
		return ops.Rule("预约时间要在营业时段（" + hours.Open + "–" + hours.Close + "）内")
	}
	if endsAt.After(s.deadline) {
		if s.rules.BusinessDayEnd() == "00:00" {
			return ops.Rule("预约不能跨天")
		}
		return ops.Rule("预约最晚到次日 " + s.rules.BusinessDayEnd())
	}
	if s.overtime(endsAt) && !allowOvertime {
		return ops.Rule("超过营业时间（" + hours.Close + " 关门），要按加班预约")
	}
	if s.day.Before(s.today) {
		return ops.Rule("预约日期不能早于今天")
	}
	max := s.rules.BookingMaxDaysAhead()
	if s.day.After(s.today.AddDate(0, 0, max)) {
		return ops.Rule(fmt.Sprintf("最多只能预约 %d 天内的时段", max))
	}
	if startsAt.Before(now.Add(-5 * time.Minute)) {
		return ops.Rule("不能预约已经过去的时段")
	}
	return nil
}

// checkSchedule 读出营业日再检查，供新建和改约用。
func checkSchedule(ctx context.Context, env ops.Env, rules settings.Rules, startsAt, endsAt time.Time, allowOvertime bool) error {
	s, err := loadSchedule(ctx, env.Q, env.Caller.StoreID, rules, env.Now, startsAt)
	if err != nil {
		return err
	}
	return s.check(env.Now, startsAt, endsAt, allowOvertime)
}

// normalizeCancelNote 校验取消原因，返回 trim 后的说明。
func normalizeCancelNote(reason string, note *string) (*string, error) {
	if reason == CancelReasonOther && (note == nil || strings.TrimSpace(*note) == "") {
		return nil, ops.Rule("取消原因为其他时要填写说明")
	}
	if note == nil {
		return nil, nil
	}
	trimmed := strings.TrimSpace(*note)
	if trimmed == "" {
		return nil, nil
	}
	return &trimmed, nil
}

func trimNote(note *string) *string {
	if note == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*note)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func conflictRule(row *dbgen.Appointment) error {
	if row == nil {
		return ops.Rule("该时段已有预约或占位")
	}
	return ops.Rule("该时段已有预约或占位：" + row.ID.String())
}

func isExclusionViolation(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	return pgErr.Code == "23P01"
}
