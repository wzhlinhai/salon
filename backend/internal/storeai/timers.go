package storeai

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func ensurePeriodicTimer(ctx context.Context, q *dbgen.Queries, tenantID, storeID, inboxID uuid.UUID, key, repeat string, due, now time.Time) (int64, error) {
	return q.EnsurePeriodicTimer(ctx, dbgen.EnsurePeriodicTimerParams{
		TenantID: tenantID, StoreID: storeID, InboxID: inboxID,
		PeriodicKey: &key, Repeat: &repeat, DueAt: timestamp(due), CreatedAt: timestamp(now), Now: timestamp(now),
	})
}

func ensureStorePeriodicTimer(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time, key, repeat string, dueFn func() (time.Time, error)) (int64, error) {
	tenantID, err := q.StoreTenant(ctx, storeID)
	if err != nil {
		return 0, err
	}
	inbox, err := EnsureInbox(ctx, q, storeID, nil)
	if err != nil {
		return 0, err
	}
	due, err := dueFn()
	if err != nil {
		return 0, err
	}
	return ensurePeriodicTimer(ctx, q, tenantID, storeID, inbox.ID, key, repeat, due, now)
}

func ensureStoreRuleTimer(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time, key, repeat string, dueFn func(settings.Rules) (time.Time, error)) (int64, error) {
	return ensureStorePeriodicTimer(ctx, q, storeID, now, key, repeat, func() (time.Time, error) {
		_, rules, err := settings.CurrentRules(ctx, q, storeID, now)
		if err != nil {
			return time.Time{}, err
		}
		return dueFn(rules)
	})
}

// alignDigestTimers 每轮把本店每位在职员工的当日、每周汇总定时器对齐到当前设置。
// due_at 已经是应有值时 EnsurePeriodicTimer 不写；停用或离开本店的员工，定时器置 cancelled。
func alignDigestTimers(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) (int64, error) {
	var writes int64
	tenantID, err := q.StoreTenant(ctx, storeID)
	if err != nil {
		return 0, err
	}
	_, rules, err := settings.CurrentRules(ctx, q, storeID, now)
	if err != nil {
		return 0, err
	}
	staff, err := q.ListStaff(ctx, storeID)
	if err != nil {
		return 0, err
	}
	for _, member := range staff {
		if member.StoreID != storeID || !member.Active {
			continue
		}
		inbox, err := EnsureInbox(ctx, q, storeID, &member.ID)
		if err != nil {
			return writes, err
		}
		dayStart, dayEnd := digestDayRange(now)
		dailySent, err := q.HasSentDigestBetween(ctx, dbgen.HasSentDigestBetweenParams{
			StoreID: storeID, RecipientID: member.ID, Tier: "daily",
			FromAt: timestamp(dayStart), ToAt: timestamp(dayEnd),
		})
		if err != nil {
			return writes, err
		}
		dailyDue, err := nextDailyDigestDue(now, rules.AIDailyDigestAt(), dailySent)
		if err != nil {
			return writes, err
		}
		n, err := ensurePeriodicTimer(ctx, q, tenantID, storeID, inbox.ID, DigestDaily, "daily", dailyDue, now)
		if err != nil {
			return writes, err
		}
		writes += n
		weekStart, weekEnd, err := digestWeekRange(now, rules.AIWeeklyDigestWeekday())
		if err != nil {
			return writes, err
		}
		weeklySent, err := q.HasSentDigestBetween(ctx, dbgen.HasSentDigestBetweenParams{
			StoreID: storeID, RecipientID: member.ID, Tier: "weekly",
			FromAt: timestamp(weekStart), ToAt: timestamp(weekEnd),
		})
		if err != nil {
			return writes, err
		}
		weeklyDue, err := nextWeeklyDigestDue(now, rules.AIWeeklyDigestWeekday(), rules.AIWeeklyDigestAt(), weeklySent)
		if err != nil {
			return writes, err
		}
		n, err = ensurePeriodicTimer(ctx, q, tenantID, storeID, inbox.ID, DigestWeekly, "weekly", weeklyDue, now)
		if err != nil {
			return writes, err
		}
		writes += n
	}
	n, err := q.CancelDigestTimersForInactiveStaff(ctx, storeID)
	if err != nil {
		return writes, err
	}
	return writes + n, nil
}

// alignRevisitTimer 每轮把门店收件箱的回访清单定时器对齐到 ai_revisit_list_at。
// 今天回访表里已经有行（清单已出过）时，落在今天的下一次推到明天，避免同一天出两次。
func alignRevisitTimer(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) (int64, error) {
	return ensureStoreRuleTimer(ctx, q, storeID, now, RevisitList, "daily", func(rules settings.Rules) (time.Time, error) {
		dayStart, dayEnd := digestDayRange(now)
		listed, err := q.HasRevisitsBetween(ctx, dbgen.HasRevisitsBetweenParams{
			StoreID: storeID, FromAt: timestamp(dayStart), ToAt: timestamp(dayEnd),
		})
		if err != nil {
			return time.Time{}, err
		}
		due, err := nextDailyDigestDue(now, rules.AIRevisitListAt(), listed)
		return due, err
	})
}

// alignPayrollPrecheckTimer 每轮把门店收件箱的工资锁定前检查定时器对齐到 ai_payroll_precheck_at。
// 要不要真的发事件由 runScheduler 到点时用代码判断。
func alignPayrollPrecheckTimer(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) (int64, error) {
	return ensureStoreRuleTimer(ctx, q, storeID, now, PayrollPrecheck, "daily", func(rules settings.Rules) (time.Time, error) {
		return nextDailyDigestDue(now, rules.AIPayrollPrecheckAt(), false)
	})
}

// nextDailyDigestDue 返回严格晚于 now 的下一个 HH:MM。
// 如果今天已经发过当日汇总，就把落在今天的下一次推到明天，避免同一天发两条。
func nextDailyDigestDue(now time.Time, clock string, alreadySent bool) (time.Time, error) {
	local := now.In(settings.Location)
	at, err := time.ParseInLocation("15:04", clock, settings.Location)
	if err != nil {
		return time.Time{}, ErrInvalidPeriodic
	}
	due := time.Date(local.Year(), local.Month(), local.Day(), at.Hour(), at.Minute(), 0, 0, settings.Location)
	if !due.After(now) {
		due = due.AddDate(0, 0, 1)
	}
	_, dayEnd := digestDayRange(now)
	if alreadySent && due.Before(dayEnd) {
		due = due.AddDate(0, 0, 1)
	}
	return due, nil
}

// nextWeeklyDigestDue 返回严格晚于 now 的下一个「星期几 + HH:MM」。
// 如果这一周已经发过每周汇总，就把落在这一周的下一次推到下一周。
func nextWeeklyDigestDue(now time.Time, weekday, clock string, alreadySent bool) (time.Time, error) {
	target, ok := digestWeekday(weekday)
	if !ok {
		return time.Time{}, ErrInvalidPeriodic
	}
	local := now.In(settings.Location)
	at, err := time.ParseInLocation("15:04", clock, settings.Location)
	if err != nil {
		return time.Time{}, ErrInvalidPeriodic
	}
	days := (int(target) - int(local.Weekday()) + 7) % 7
	due := time.Date(local.Year(), local.Month(), local.Day(), at.Hour(), at.Minute(), 0, 0, settings.Location)
	due = due.AddDate(0, 0, days)
	if !due.After(now) {
		due = due.AddDate(0, 0, 7)
	}
	_, weekEnd, err := digestWeekRange(now, weekday)
	if err != nil {
		return time.Time{}, err
	}
	if alreadySent && due.Before(weekEnd) {
		due = due.AddDate(0, 0, 7)
	}
	return due, nil
}

// digestDayRange 返回 now 所在本地自然日的 [开始, 结束)。
func digestDayRange(now time.Time) (time.Time, time.Time) {
	local := now.In(settings.Location)
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, settings.Location)
	return start, start.AddDate(0, 0, 1)
}

// digestWeekRange 返回按设置的星期几起算、now 所在这一周的 [开始, 结束)。
func digestWeekRange(now time.Time, weekday string) (time.Time, time.Time, error) {
	target, ok := digestWeekday(weekday)
	if !ok {
		return time.Time{}, time.Time{}, ErrInvalidPeriodic
	}
	local := now.In(settings.Location)
	days := (int(local.Weekday()) - int(target) + 7) % 7
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, settings.Location).AddDate(0, 0, -days)
	return start, start.AddDate(0, 0, 7), nil
}

func digestWeekday(value string) (time.Weekday, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "sun", "sunday", "0", "7":
		return time.Sunday, true
	case "mon", "monday", "1":
		return time.Monday, true
	case "tue", "tuesday", "2":
		return time.Tuesday, true
	case "wed", "wednesday", "3":
		return time.Wednesday, true
	case "thu", "thursday", "4":
		return time.Thursday, true
	case "fri", "friday", "5":
		return time.Friday, true
	case "sat", "saturday", "6":
		return time.Saturday, true
	default:
		return 0, false
	}
}

// ScheduleFollowUp 给一个对象定一个跟进；同一收件箱同一对象已有 scheduled 的跟进时替换它。
func ScheduleFollowUp(ctx context.Context, q *dbgen.Queries, now time.Time, inbox dbgen.AiInbox, subject Subject, dueAt time.Time, payload json.RawMessage) (dbgen.AiTimer, error) {
	if subject.Empty() || !subject.Valid() {
		return dbgen.AiTimer{}, ErrInvalidEvent
	}
	if !dueAt.After(now) {
		return dbgen.AiTimer{}, ErrFollowUpDue
	}
	if payload == nil {
		payload = json.RawMessage(`{}`)
	}
	body, err := objectPayload(payload)
	if err != nil {
		return dbgen.AiTimer{}, err
	}
	kind, id := subjectColumns(subject)
	return q.UpsertFollowUpTimer(ctx, dbgen.UpsertFollowUpTimerParams{
		TenantID: inbox.TenantID, StoreID: inbox.StoreID, InboxID: inbox.ID,
		SubjectKind: kind, SubjectID: id, DueAt: timestamp(dueAt), Payload: body, CreatedAt: timestamp(now),
	})
}

// CancelFollowUps 取消一个对象在这个收件箱里所有 scheduled 的跟进。
func CancelFollowUps(ctx context.Context, q *dbgen.Queries, inbox dbgen.AiInbox, subject Subject) error {
	if subject.Empty() || !subject.Valid() {
		return ErrInvalidEvent
	}
	kind, id := subjectColumns(subject)
	return q.CancelFollowUpTimers(ctx, dbgen.CancelFollowUpTimersParams{
		StoreID: inbox.StoreID, InboxID: inbox.ID, SubjectKind: kind, SubjectID: id,
	})
}

// SchedulePeriodic 按 periodic_key 建或更新一个周期定时器。
func SchedulePeriodic(ctx context.Context, q *dbgen.Queries, inbox dbgen.AiInbox, key string, firstDue time.Time, repeat string) (dbgen.AiTimer, error) {
	if key == "" || (repeat != "hourly" && repeat != "daily" && repeat != "weekly") {
		return dbgen.AiTimer{}, ErrInvalidPeriodic
	}
	keyCopy, repeatCopy := key, repeat
	return q.UpsertPeriodicTimer(ctx, dbgen.UpsertPeriodicTimerParams{
		TenantID: inbox.TenantID, StoreID: inbox.StoreID, InboxID: inbox.ID,
		PeriodicKey: &keyCopy, Repeat: &repeatCopy, DueAt: timestamp(firstDue), CreatedAt: timestamp(firstDue),
	})
}

// runScheduler 把到点的定时器变成收件箱事件，从不直接运行。跟进置 fired；
// 周期定时器把 due_at 挪到严格晚于 now 的下一次，错过的几次只发一条。
func runScheduler(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) error {
	timers, err := q.DueTimers(ctx, dbgen.DueTimersParams{StoreID: storeID, Now: timestamp(now)})
	if err != nil {
		return err
	}
	for _, timer := range timers {
		dueAt := timer.DueAt.Time
		kind := EventFollowUpDue
		sourceKey := fmt.Sprintf("timer:%s:%d", timer.ID, dueAt.Unix())
		switch timer.Kind {
		case "follow_up":
			if err := q.FireTimer(ctx, dbgen.FireTimerParams{ID: timer.ID, StoreID: storeID}); err != nil {
				return err
			}
		case "periodic":
			kind = EventPeriodicDue
			if timer.Repeat == nil {
				return ErrInvalidPeriodic
			}
			var next time.Time
			if timer.PeriodicKey != nil && *timer.PeriodicKey == LateArrivalScan {
				_, rules, err := settings.CurrentRules(ctx, q, storeID, now)
				if err != nil {
					return err
				}
				next, err = nextLateArrivalDue(now, rules)
				if err != nil {
					return err
				}
			} else {
				var err error
				next, err = nextPeriodic(dueAt, now, *timer.Repeat)
				if err != nil {
					return err
				}
			}
			if err := q.RescheduleTimer(ctx, dbgen.RescheduleTimerParams{ID: timer.ID, StoreID: storeID, DueAt: timestamp(next)}); err != nil {
				return err
			}
			if timer.PeriodicKey != nil && *timer.PeriodicKey == PayrollPrecheck {
				// 工资锁定前检查由代码判断：不在提醒期不发事件；同一结算月的 source_key 相同，只发一次。
				month, due, err := payrollPrecheckMonth(ctx, q, storeID, now)
				if err != nil {
					return err
				}
				if !due {
					continue
				}
				sourceKey = PayrollPrecheck + ":" + month
				timer.Payload = json.RawMessage(fmt.Sprintf(`{"month":%q}`, month))
			}
			if timer.PeriodicKey != nil && *timer.PeriodicKey == TrendBrief {
				// 名单还空着就先发一次起草事件（一次性）；简报要等采到数据才有，两件事互不影响。
				if err := emitTrendDraft(ctx, q, now, timer); err != nil {
					return err
				}
				// 趋势简报由代码判断：本周没有快照或文章、或简报已写过就不发事件；同一周的 source_key 相同，只发一次。
				week, payload, due, err := trendBriefWeek(ctx, q, storeID, now)
				if err != nil {
					return err
				}
				if !due {
					continue
				}
				sourceKey = TrendBrief + ":" + week
				timer.Payload = payload
			}
			if timer.PeriodicKey != nil && *timer.PeriodicKey == LateArrivalScan {
				// 迟到扫描由代码判断：当前没有超过 15 分钟未开单的已确认预约时不发事件，避免空跑会话。
				due, err := hasLateArrivalCandidates(ctx, q, storeID, now)
				if err != nil {
					return err
				}
				if !due {
					continue
				}
			}
			if timer.PeriodicKey != nil && *timer.PeriodicKey == EndOfDaySweep {
				// 打烊清扫由代码判断：无未结挂单、无未关联团购券且昨日已日结时不发事件。
				due, err := hasEndOfDayIssues(ctx, q, storeID, now)
				if err != nil {
					return err
				}
				if !due {
					continue
				}
			}
		default:
			return ErrInvalidPeriodic
		}
		subject := Subject{}
		if timer.SubjectKind != nil && timer.SubjectID != nil {
			subject = Subject{Kind: *timer.SubjectKind, ID: *timer.SubjectID}
		}
		if kind == EventPeriodicDue && timer.PeriodicKey != nil && *timer.PeriodicKey == AIAlertCheck {
			// 告警检查事件带门店对象：每个门店固定一个会话，每小时的结果追加进去。
			subject = Subject{Kind: SubjectAIAlertCheck, ID: storeID}
		}
		if kind == EventPeriodicDue && timer.PeriodicKey != nil && (*timer.PeriodicKey == LateArrivalScan || *timer.PeriodicKey == EndOfDaySweep) {
			// 确定性扫描固定落在门店对象的会话里，避免每 10 分钟或每天多出一条运行记录。
			subject = Subject{Kind: *timer.PeriodicKey, ID: storeID}
		}
		payload := timerPayload(timer)
		if _, err := Emit(ctx, q, now, EmitInput{
			TenantID: timer.TenantID, StoreID: timer.StoreID, InboxID: timer.InboxID,
			Kind: kind, SourceKey: sourceKey,
			Subject: subject, Payload: payload,
		}); err != nil {
			return err
		}
	}
	return nil
}

func timerPayload(timer dbgen.AiTimer) json.RawMessage {
	body := map[string]any{
		"timer_id": timer.ID,
		"payload":  json.RawMessage(timer.Payload),
	}
	if timer.SubjectKind != nil && timer.SubjectID != nil {
		body["subject_kind"] = *timer.SubjectKind
		body["subject_id"] = *timer.SubjectID
	}
	if timer.PeriodicKey != nil {
		body["periodic_key"] = *timer.PeriodicKey
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return raw
}

func nextPeriodic(dueAt, now time.Time, repeat string) (time.Time, error) {
	step := 1
	switch repeat {
	case "hourly":
		// 每小时一次：按整小时推，不看本地日期。
		next := dueAt
		for !next.After(now) {
			next = next.Add(time.Hour)
		}
		return next, nil
	case "daily":
	case "weekly":
		step = 7
	default:
		return time.Time{}, ErrInvalidPeriodic
	}
	next := dueAt.In(settings.Location)
	for !next.After(now) {
		next = next.AddDate(0, 0, step)
	}
	return next, nil
}
