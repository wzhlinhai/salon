package storeai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/auth"
	"github.com/wzhlinhai/salon/backend/internal/closing"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 零模型确定性预扫描器的周期键和常量。
const (
	// LateArrivalScan 是营业时段内每 10 分钟运行一次的迟到/爽约扫描定时器 key。
	LateArrivalScan = "late_arrival_scan"
	// EndOfDaySweep 是关门前 15 分钟运行的打烊清扫定时器 key。
	EndOfDaySweep = "end_of_day_sweep"

	lateArrivalInterval   = 10 * time.Minute
	lateArrivalWarnAfter  = 15 * time.Minute
	lateArrivalDraftAfter = 30 * time.Minute
	endOfDayLeadTime      = 15 * time.Minute
	expiringCardDays      = 14
)

// alignLateArrivalTimer 每轮把本店的迟到/爽约扫描定时器对齐到营业时段内下一个 10 分钟整点。
func alignLateArrivalTimer(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) (int64, error) {
	tenantID, err := q.StoreTenant(ctx, storeID)
	if err != nil {
		return 0, err
	}
	_, rules, err := settings.CurrentRules(ctx, q, storeID, now)
	if err != nil {
		return 0, err
	}
	inbox, err := EnsureInbox(ctx, q, storeID, nil)
	if err != nil {
		return 0, err
	}
	due, err := nextLateArrivalDue(now, rules)
	if err != nil {
		return 0, err
	}
	// ai_timers.repeat 约束仅允许 hourly/daily/weekly；runScheduler 识别 LateArrivalScan 按 10 分钟重排。
	key, repeat := LateArrivalScan, "hourly"
	return q.EnsurePeriodicTimer(ctx, dbgen.EnsurePeriodicTimerParams{
		TenantID: tenantID, StoreID: storeID, InboxID: inbox.ID,
		PeriodicKey: &key, Repeat: &repeat, DueAt: timestamp(due), CreatedAt: timestamp(now), Now: timestamp(now),
	})
}

// alignEndOfDaySweepTimer 每轮把本店的打烊清扫定时器对齐到营业结束前 15 分钟。
func alignEndOfDaySweepTimer(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) (int64, error) {
	tenantID, err := q.StoreTenant(ctx, storeID)
	if err != nil {
		return 0, err
	}
	_, rules, err := settings.CurrentRules(ctx, q, storeID, now)
	if err != nil {
		return 0, err
	}
	inbox, err := EnsureInbox(ctx, q, storeID, nil)
	if err != nil {
		return 0, err
	}
	due, err := nextEndOfDaySweepDue(now, rules)
	if err != nil {
		return 0, err
	}
	key, repeat := EndOfDaySweep, "daily"
	return q.EnsurePeriodicTimer(ctx, dbgen.EnsurePeriodicTimerParams{
		TenantID: tenantID, StoreID: storeID, InboxID: inbox.ID,
		PeriodicKey: &key, Repeat: &repeat, DueAt: timestamp(due), CreatedAt: timestamp(now), Now: timestamp(now),
	})
}

func businessHoursForDay(dayStart time.Time, rules settings.Rules) (open, closeAt time.Time, err error) {
	bh := rules.BusinessHours()
	openClock, err := time.ParseInLocation("15:04", bh.Open, settings.Location)
	if err != nil {
		return time.Time{}, time.Time{}, ErrInvalidPeriodic
	}
	closeClock, err := time.ParseInLocation("15:04", bh.Close, settings.Location)
	if err != nil {
		return time.Time{}, time.Time{}, ErrInvalidPeriodic
	}
	open = time.Date(dayStart.Year(), dayStart.Month(), dayStart.Day(), openClock.Hour(), openClock.Minute(), 0, 0, settings.Location)
	closeAt = time.Date(dayStart.Year(), dayStart.Month(), dayStart.Day(), closeClock.Hour(), closeClock.Minute(), 0, 0, settings.Location)
	return open, closeAt, nil
}

// nextLateArrivalDue 返回营业时段内严格晚于 now 的下一个 10 分钟扫描时刻。
func nextLateArrivalDue(now time.Time, rules settings.Rules) (time.Time, error) {
	local := now.In(settings.Location)
	dayStart := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, settings.Location)
	open, closeAt, err := businessHoursForDay(dayStart, rules)
	if err != nil {
		return time.Time{}, err
	}
	if local.Before(open) {
		return open.Add(lateArrivalInterval), nil
	}
	next := local.Truncate(lateArrivalInterval).Add(lateArrivalInterval)
	if !next.Before(closeAt) {
		tomorrowOpen, _, err := businessHoursForDay(dayStart.AddDate(0, 0, 1), rules)
		if err != nil {
			return time.Time{}, err
		}
		return tomorrowOpen.Add(lateArrivalInterval), nil
	}
	return next, nil
}

// nextEndOfDaySweepDue 返回严格晚于 now 的下一个「关门前 15 分钟」时刻。
func nextEndOfDaySweepDue(now time.Time, rules settings.Rules) (time.Time, error) {
	local := now.In(settings.Location)
	dayStart := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, settings.Location)
	_, closeAt, err := businessHoursForDay(dayStart, rules)
	if err != nil {
		return time.Time{}, err
	}
	due := closeAt.Add(-endOfDayLeadTime)
	if !due.After(now) {
		_, tomorrowClose, err := businessHoursForDay(dayStart.AddDate(0, 0, 1), rules)
		if err != nil {
			return time.Time{}, err
		}
		due = tomorrowClose.Add(-endOfDayLeadTime)
	}
	return due, nil
}

func scannerPeriodicKey(event dbgen.AiInboxEvent) string {
	if event.Kind != EventPeriodicDue {
		return ""
	}
	var payload struct {
		PeriodicKey string `json:"periodic_key"`
	}
	if json.Unmarshal(event.Payload, &payload) != nil {
		return ""
	}
	if payload.PeriodicKey == LateArrivalScan || payload.PeriodicKey == EndOfDaySweep {
		return payload.PeriodicKey
	}
	return ""
}

func isProactiveScannerEvent(event dbgen.AiInboxEvent) bool {
	if scannerPeriodicKey(event) != "" {
		return true
	}
	return event.Kind == EventAppointmentSelfBooked || event.Kind == EventBookingClashDetected || event.Kind == EventStaffEscalation
}

func allProactiveScannerEvents(events []dbgen.AiInboxEvent) bool {
	return len(events) > 0 && !slices.ContainsFunc(events, func(e dbgen.AiInboxEvent) bool { return !isProactiveScannerEvent(e) })
}

// runProactiveScanners 零模型执行所有主动预扫描与自动预起草事件（迟到/爽约扫描、自助预约预起草、
// 挂单冲突告警、打烊清扫），全部走 db.InTenant、auth.LoadCaller 权限校验和 ops.Registry.CallTool。
func (r *Runner) runProactiveScanners(ctx context.Context, in RunInput) (RunResult, error) {
	var notes []string
	var pendingNotify []inboxNotification
	for _, event := range in.Events {
		switch {
		case scannerPeriodicKey(event) == LateArrivalScan:
			summary, notified, err := r.runLateArrivalScan(ctx, in)
			if err != nil {
				return RunResult{}, err
			}
			notes = append(notes, summary)
			pendingNotify = append(pendingNotify, notified...)
		case scannerPeriodicKey(event) == EndOfDaySweep:
			summary, err := r.runEndOfDaySweep(ctx, in)
			if err != nil {
				return RunResult{}, err
			}
			notes = append(notes, summary)
		case event.Kind == EventAppointmentSelfBooked:
			summary, notified, err := r.handleSelfBookingEvent(ctx, in, event)
			if err != nil {
				return RunResult{}, err
			}
			notes = append(notes, summary)
			pendingNotify = append(pendingNotify, notified...)
		case event.Kind == EventBookingClashDetected:
			summary, err := r.handleBookingClashEvent(ctx, in, event)
			if err != nil {
				return RunResult{}, err
			}
			notes = append(notes, summary)
		case event.Kind == EventStaffEscalation:
			summary, err := r.handleStaffEscalationEvent(ctx, in, event)
			if err != nil {
				return RunResult{}, err
			}
			notes = append(notes, summary)
		}
	}
	notifyInboxBatch(pendingNotify)
	raw, err := json.Marshal([]ai.Message{{Role: ai.RoleAssistant, Content: strings.Join(notes, "；")}})
	if err != nil {
		return RunResult{}, err
	}
	status := "closed"
	if len(in.Events) > 0 && scannerPeriodicKey(in.Events[0]) != "" {
		status = "active"
	}
	return RunResult{Messages: raw, Status: status, EndReason: EndNatural}, nil
}

type preDraftTask struct {
	caller     ops.Caller
	reminderID uuid.UUID
	subject    Subject
	opName     string
	args       json.RawMessage
}

func canManageBooking(caller ops.Caller, appointmentStaffID uuid.UUID) bool {
	if !caller.Has(perm.BookingManage) {
		return false
	}
	_, self := caller.ScopeFilter(perm.BookingManage)
	return self == nil || *self == appointmentStaffID
}

// runLateArrivalScan 扫描当前营业日已确认但超过 15 分钟未开单的预约：
// >15m 给发型师与当班前台发 tier=now 提醒；>30m 额外按权限预起草 mark_no_show 草稿并挂到提醒上。
func (r *Runner) runLateArrivalScan(ctx context.Context, in RunInput) (string, []inboxNotification, error) {
	var tasks []preDraftTask
	warned, drafted := 0, 0
	if err := in.Tx(ctx, func(q *dbgen.Queries) error {
		day, _, err := settings.CurrentRules(ctx, q, in.StoreID, in.Now)
		if err != nil {
			return err
		}
		dayStart := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, settings.Location)
		appts, err := q.ListAppointments(ctx, dbgen.ListAppointmentsParams{
			StoreID: in.StoreID, FromAt: timestamp(dayStart), ToAt: timestamp(dayStart.AddDate(0, 0, 1)),
		})
		if err != nil {
			return err
		}
		var lateRows []dbgen.Appointment
		for _, appt := range appts {
			if appt.Kind != "appointment" || appt.Status != "confirmed" || appt.OrderID != nil {
				continue
			}
			if in.Now.Sub(appt.StartsAt.Time) > lateArrivalWarnAfter {
				lateRows = append(lateRows, appt)
			}
		}
		if len(lateRows) == 0 {
			return nil
		}
		roster, err := loadHandoverStore(ctx, q, in.StoreID, day)
		if err != nil {
			return err
		}
		frontDesk, err := bookingRecipients(ctx, q, roster)
		if err != nil {
			return err
		}
		for _, appt := range lateRows {
			late := in.Now.Sub(appt.StartsAt.Time)
			shouldDraft := late > lateArrivalDraftAfter
			recipients := mergeUniqueStaff(appt.StaffID, frontDesk, roster)
			startClock := appt.StartsAt.Time.In(settings.Location).Format("15:04")
			subject := Subject{Kind: SubjectAppointment, ID: appt.ID}
			for _, staffID := range recipients {
				caller, ok, err := auth.LoadCaller(ctx, q, staffID)
				if err != nil {
					return err
				}
				if !ok || caller.StoreID != in.StoreID {
					continue
				}
				canDraft := shouldDraft && r.Registry != nil && canManageBooking(caller, appt.StaffID)
				body := fmt.Sprintf("%s 预约已迟到超过 15 分钟且尚未开单，请确认顾客是否到店。", startClock)
				if shouldDraft && canDraft {
					body = fmt.Sprintf("%s 预约已迟到超过 30 分钟仍未到店，已为您起草爽约草稿，请确认。", startClock)
				} else if shouldDraft {
					body = fmt.Sprintf("%s 预约已迟到超过 30 分钟仍未到店，请及时处理或标记爽约。", startClock)
				}
				reminder, err := PutReminder(ctx, q, in.Now, PutReminderInput{
					StoreID: in.StoreID, RecipientID: staffID, Tier: "now",
					Subject: subject, Body: body, SessionID: &in.Session.ID,
				})
				if err != nil {
					return err
				}
				warned++
				if canDraft {
					rawArgs, err := json.Marshal(map[string]any{
						"id":      appt.ID,
						"summary": fmt.Sprintf("记为爽约（%s 预约迟到超 30 分钟）", startClock),
					})
					if err != nil {
						return err
					}
					tasks = append(tasks, preDraftTask{
						caller: caller, reminderID: reminder.ID, subject: subject,
						opName: "mark_no_show", args: rawArgs,
					})
				}
			}
		}
		return nil
	}); err != nil {
		return "", nil, err
	}
	notified, created, err := r.executePreDrafts(ctx, in, tasks)
	if err != nil {
		return "", nil, err
	}
	drafted = created
	return fmt.Sprintf("迟到扫描：提醒 %d 条，预起草爽约 %d 张", warned, drafted), notified, nil
}

// handleSelfBookingEvent 收到顾客自助预约事件后，确定性路由给有 booking.manage + customer.view 的
// 发型师或当班前台，并预起草 confirm_appointment 草稿（关联到 reminder_id）。
func (r *Runner) handleSelfBookingEvent(ctx context.Context, in RunInput, event dbgen.AiInboxEvent) (string, []inboxNotification, error) {
	if event.SubjectID == nil || *event.SubjectID == uuid.Nil {
		return "自助预约事件缺少对象编号，已跳过", nil, nil
	}
	apptID := *event.SubjectID
	var tasks []preDraftTask
	notifiedCount := 0
	if err := in.Tx(ctx, func(q *dbgen.Queries) error {
		appt, err := q.LockAppointment(ctx, dbgen.LockAppointmentParams{StoreID: in.StoreID, ID: apptID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if appt.Status != "pending" {
			return nil
		}
		day, err := settings.BusinessDate(ctx, q, in.StoreID, in.Now)
		if err != nil {
			return err
		}
		roster, err := loadHandoverStore(ctx, q, in.StoreID, day)
		if err != nil {
			return err
		}
		frontDesk, err := bookingRecipients(ctx, q, roster)
		if err != nil {
			return err
		}
		candidates := mergeUniqueStaff(appt.StaffID, frontDesk, roster)
		dateStr := appt.StartsAt.Time.In(settings.Location).Format(settings.DateLayout)
		startStr := appt.StartsAt.Time.In(settings.Location).Format("15:04")
		endStr := appt.EndsAt.Time.In(settings.Location).Format("15:04")
		subject := Subject{Kind: SubjectAppointment, ID: appt.ID}
		for _, staffID := range candidates {
			caller, ok, err := auth.LoadCaller(ctx, q, staffID)
			if err != nil {
				return err
			}
			if !ok || caller.StoreID != in.StoreID {
				continue
			}
			// 自助预约确认需同时具备 booking.manage 与 customer.view，且在本人查看/预约范围内。
			if !canManageBooking(caller, appt.StaffID) || !caller.Has(perm.CustomerView) {
				continue
			}
			body := fmt.Sprintf("收到顾客自助预约（%s %s-%s），已为您起草确认预约草稿，请确认。", dateStr, startStr, endStr)
			if r.Registry == nil {
				body = fmt.Sprintf("收到顾客自助预约（%s %s-%s），请及时确认。", dateStr, startStr, endStr)
			}
			reminder, err := PutReminder(ctx, q, in.Now, PutReminderInput{
				StoreID: in.StoreID, RecipientID: staffID, Tier: "now",
				Subject: subject, Body: body, SessionID: &in.Session.ID,
			})
			if err != nil {
				return err
			}
			notifiedCount++
			if r.Registry != nil {
				rawArgs, err := json.Marshal(map[string]any{
					"id":      appt.ID,
					"summary": fmt.Sprintf("确认顾客自助预约（%s %s-%s）", dateStr, startStr, endStr),
				})
				if err != nil {
					return err
				}
				tasks = append(tasks, preDraftTask{
					caller: caller, reminderID: reminder.ID, subject: subject,
					opName: "confirm_appointment", args: rawArgs,
				})
			}
		}
		return nil
	}); err != nil {
		return "", nil, err
	}
	notified, drafted, err := r.executePreDrafts(ctx, in, tasks)
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf("自助预约处理：通知 %d 位，预起草确认预约 %d 张", notifiedCount, drafted), notified, nil
}

// handleBookingClashEvent 收到挂单与预约冲突事件后，立即（tier=now）通知受影响发型师与当班前台。
func (r *Runner) handleBookingClashEvent(ctx context.Context, in RunInput, event dbgen.AiInboxEvent) (string, error) {
	var payload struct {
		OrderID       uuid.UUID `json:"order_id"`
		AppointmentID uuid.UUID `json:"appointment_id"`
		Kind          string    `json:"kind"`
		StaffID       uuid.UUID `json:"staff_id"`
		StartsAt      time.Time `json:"starts_at"`
		OccupiedUntil time.Time `json:"occupied_until"`
	}
	if err := json.Unmarshal(event.Payload, &payload); err != nil || payload.AppointmentID == uuid.Nil {
		return "预约冲突事件载荷无效，已跳过", nil
	}
	sent := 0
	if err := in.Tx(ctx, func(q *dbgen.Queries) error {
		appt, err := q.GetAppointment(ctx, dbgen.GetAppointmentParams{StoreID: in.StoreID, ID: payload.AppointmentID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if appt.Status != "pending" && appt.Status != "confirmed" {
			return nil
		}
		if payload.OrderID != uuid.Nil {
			order, err := q.GetOrder(ctx, dbgen.GetOrderParams{StoreID: in.StoreID, ID: payload.OrderID})
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && order.Status != "open") {
				return nil
			}
			if err != nil {
				return err
			}
		}
		day, err := settings.BusinessDate(ctx, q, in.StoreID, in.Now)
		if err != nil {
			return err
		}
		roster, err := loadHandoverStore(ctx, q, in.StoreID, day)
		if err != nil {
			return err
		}
		frontDesk, err := bookingRecipients(ctx, q, roster)
		if err != nil {
			return err
		}
		recipients := mergeUniqueStaff(appt.StaffID, frontDesk, roster)
		startStr := appt.StartsAt.Time.In(settings.Location).Format("15:04")
		occStr := payload.OccupiedUntil.In(settings.Location).Format("15:04")
		label := "预约"
		if payload.Kind == "block" {
			label = "私约占位"
		}
		body := fmt.Sprintf("当前挂单预计服务至 %s，与 %s %s 冲突，请及时协调或改约。", occStr, startStr, label)
		subject := Subject{Kind: SubjectAppointment, ID: appt.ID}
		for _, staffID := range recipients {
			if _, err := PutReminder(ctx, q, in.Now, PutReminderInput{
				StoreID: in.StoreID, RecipientID: staffID, Tier: "now",
				Subject: subject, Body: body, SessionID: &in.Session.ID,
			}); err != nil {
				return err
			}
			sent++
		}
		return nil
	}); err != nil {
		return "", err
	}
	return fmt.Sprintf("预约冲突提醒：通知 %d 位", sent), nil
}

// runEndOfDaySweep 关门前 15 分钟检查未结挂单、未关联团购券和昨日未日结，按权限路由给收银与日结负责人。
func (r *Runner) runEndOfDaySweep(ctx context.Context, in RunInput) (string, error) {
	var openOrders, unlinkedCoupons int
	yesterdayUnclosed := false
	notified := 0
	if err := in.Tx(ctx, func(q *dbgen.Queries) error {
		day, err := settings.BusinessDate(ctx, q, in.StoreID, in.Now)
		if err != nil {
			return err
		}
		orders, err := q.ListOpenOrders(ctx, in.StoreID)
		if err != nil {
			return err
		}
		openOrders = len(orders)

		dayStart := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, settings.Location)
		redemptions, err := q.ListRedemptions(ctx, dbgen.ListRedemptionsParams{
			StoreID: in.StoreID, FromTime: timestamp(dayStart), ToTime: timestamp(dayStart.AddDate(0, 0, 1)),
		})
		if err != nil {
			return err
		}
		for _, row := range redemptions {
			if row.Status == "redeemed" && row.OrderID == nil {
				unlinkedCoupons++
			}
		}

		yesterday := day.AddDate(0, 0, -1)
		env := ops.Env{Now: in.Now, Caller: ops.Caller{StoreID: in.StoreID}, Q: q}
		days, err := closing.BusinessDaysIn(ctx, env, yesterday, yesterday)
		if err != nil {
			return err
		}
		if len(days) > 0 {
			_, closed, err := closing.CurrentDayClose(ctx, env, yesterday)
			if err != nil {
				return err
			}
			yesterdayUnclosed = !closed
		}
		if openOrders == 0 && unlinkedCoupons == 0 && !yesterdayUnclosed {
			return nil
		}
		roster, err := loadHandoverStore(ctx, q, in.StoreID, day)
		if err != nil {
			return err
		}
		cashiers, err := roster.activeStaffWithPermission(ctx, q, perm.PaymentCollect)
		if err != nil {
			return err
		}
		closers, err := roster.activeStaffWithPermission(ctx, q, perm.ClosingDaily)
		if err != nil {
			return err
		}
		isCloser := map[uuid.UUID]bool{}
		for _, id := range closers {
			isCloser[id] = true
		}
		isCashier := map[uuid.UUID]bool{}
		for _, id := range cashiers {
			isCashier[id] = true
		}
		all := make([]uuid.UUID, 0, len(cashiers)+len(closers))
		all = append(all, cashiers...)
		for _, id := range closers {
			if !isCashier[id] {
				all = append(all, id)
			}
		}
		subject := Subject{Kind: SubjectClosingDay, ID: ClosingDaySubjectID(in.StoreID, day)}
		for _, staffID := range all {
			var parts []string
			if isCashier[staffID] || isCloser[staffID] {
				if openOrders > 0 {
					parts = append(parts, fmt.Sprintf("%d 张未结挂单", openOrders))
				}
				if unlinkedCoupons > 0 {
					parts = append(parts, fmt.Sprintf("%d 张未关联团购券", unlinkedCoupons))
				}
			}
			if isCloser[staffID] && yesterdayUnclosed {
				parts = append(parts, fmt.Sprintf("昨日（%s）尚未日结", yesterday.Format(settings.DateLayout)))
			}
			if len(parts) == 0 {
				continue
			}
			body := "即将打烊，请核对：" + strings.Join(parts, "、") + "。"
			if _, err := PutReminder(ctx, q, in.Now, PutReminderInput{
				StoreID: in.StoreID, RecipientID: staffID, Tier: "now",
				Subject: subject, Body: body, SessionID: &in.Session.ID,
			}); err != nil {
				return err
			}
			notified++
		}
		return nil
	}); err != nil {
		return "", err
	}
	return fmt.Sprintf("打烊清扫：未结挂单 %d、未关联团购券 %d、昨日未日结 %t，通知 %d 位", openOrders, unlinkedCoupons, yesterdayUnclosed, notified), nil
}

// executePreDrafts 逐条以收件人本人权限调 ops.Registry.CallTool 创建草稿，并把草稿挂到对应提醒上；
// 若该提醒下已有同操作的待确认草稿则跳过，避免重复起草。
func (r *Runner) executePreDrafts(ctx context.Context, in RunInput, tasks []preDraftTask) ([]inboxNotification, int, error) {
	if r.Registry == nil || len(tasks) == 0 {
		return nil, 0, nil
	}
	var notified []inboxNotification
	created := 0
	for _, task := range tasks {
		exists := false
		if err := in.Tx(ctx, func(q *dbgen.Queries) error {
			existing, err := q.ListDraftsByReminders(ctx, dbgen.ListDraftsByRemindersParams{
				StoreID: in.StoreID, ReminderIds: []uuid.UUID{task.reminderID},
			})
			if err != nil {
				return err
			}
			for _, d := range existing {
				if d.Operation == task.opName && d.Status == "pending" {
					exists = true
					break
				}
			}
			return nil
		}); err != nil {
			return notified, created, err
		}
		if exists {
			continue
		}
		raw, err := r.Registry.CallTool(ctx, task.caller, task.opName, task.args)
		if err != nil {
			// 业务规则拒绝（例如期间已被确认/取消、超出权限范围）不中断整批扫描。
			var ruleErr *ops.RuleError
			if errors.As(err, &ruleErr) || ops.StatusOf(err) == 403 || ops.StatusOf(err) == 404 {
				continue
			}
			return notified, created, err
		}
		var res struct {
			ID uuid.UUID `json:"id"`
		}
		if err := json.Unmarshal(raw, &res); err != nil || res.ID == uuid.Nil {
			continue
		}
		if err := in.Tx(ctx, func(q *dbgen.Queries) error {
			if err := q.LockOutboxSubject(ctx, dbgen.LockOutboxSubjectParams{
				StoreID: in.StoreID, SubjectKind: task.subject.Kind, SubjectID: task.subject.ID,
			}); err != nil {
				return err
			}
			return q.SetDraftsReminder(ctx, dbgen.SetDraftsReminderParams{
				StoreID: in.StoreID, Initiator: task.caller.StaffID, ReminderID: &task.reminderID, Ids: []uuid.UUID{res.ID},
			})
		}); err != nil {
			return notified, created, err
		}
		created++
		notified = append(notified, inboxNotification{
			tenantID: in.TenantID, storeID: in.StoreID, staffID: task.caller.StaffID, kind: InboxEventDraftCreated, reminderID: task.reminderID, tier: "now",
		})
	}
	return notified, created, nil
}

// bookingRecipients 返回有 booking.manage 权限的当班员工；都没打卡时兜底全部在职持权员工。
func bookingRecipients(ctx context.Context, q *dbgen.Queries, roster *handoverStore) ([]uuid.UUID, error) {
	all, err := roster.activeStaffWithPermission(ctx, q, perm.BookingManage)
	if err != nil {
		return nil, err
	}
	var onDuty []uuid.UUID
	for _, id := range all {
		if d, ok := roster.duty[id]; ok && d.onDuty {
			onDuty = append(onDuty, id)
		}
	}
	if len(onDuty) > 0 {
		return onDuty, nil
	}
	return all, nil
}

func mergeUniqueStaff(primary uuid.UUID, others []uuid.UUID, roster *handoverStore) []uuid.UUID {
	seen := map[uuid.UUID]bool{}
	var out []uuid.UUID
	if primary != uuid.Nil {
		if row, ok := roster.staff[primary]; ok && row.Active {
			seen[primary] = true
			out = append(out, primary)
		}
	}
	for _, id := range others {
		if id != uuid.Nil && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// expiringCardCandidate 是 14 天内将过期且有余量、近期无预约的卡回访候选。
type expiringCardCandidate struct {
	CustomerID      uuid.UUID
	CardID          uuid.UUID
	ExpiresOn       string
	RemainingCount  *int64
	RemainingAmount *string
}

// hasLateArrivalCandidates 快速检查当前营业日是否存在已确认且超过 15 分钟未开单的预约。
func hasLateArrivalCandidates(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) (bool, error) {
	day, err := settings.BusinessDate(ctx, q, storeID, now)
	if err != nil {
		return false, err
	}
	dayStart := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, settings.Location)
	appts, err := q.ListAppointments(ctx, dbgen.ListAppointmentsParams{
		StoreID: storeID, FromAt: timestamp(dayStart), ToAt: timestamp(dayStart.AddDate(0, 0, 1)),
	})
	if err != nil {
		return false, err
	}
	for _, appt := range appts {
		if appt.Kind == "appointment" && appt.Status == "confirmed" && appt.OrderID == nil && now.Sub(appt.StartsAt.Time) > lateArrivalWarnAfter {
			return true, nil
		}
	}
	return false, nil
}

// hasEndOfDayIssues 快速检查当前是否存在未结挂单、当日未关联团购券或昨日有营业未日结。
func hasEndOfDayIssues(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) (bool, error) {
	day, err := settings.BusinessDate(ctx, q, storeID, now)
	if err != nil {
		return false, err
	}
	orders, err := q.ListOpenOrders(ctx, storeID)
	if err != nil {
		return false, err
	}
	if len(orders) > 0 {
		return true, nil
	}
	dayStart := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, settings.Location)
	redemptions, err := q.ListRedemptions(ctx, dbgen.ListRedemptionsParams{
		StoreID: storeID, FromTime: timestamp(dayStart), ToTime: timestamp(dayStart.AddDate(0, 0, 1)),
	})
	if err != nil {
		return false, err
	}
	for _, row := range redemptions {
		if row.Status == "redeemed" && row.OrderID == nil {
			return true, nil
		}
	}
	yesterday := day.AddDate(0, 0, -1)
	env := ops.Env{Now: now, Caller: ops.Caller{StoreID: storeID}, Q: q}
	days, err := closing.BusinessDaysIn(ctx, env, yesterday, yesterday)
	if err != nil {
		return false, err
	}
	if len(days) > 0 {
		_, closed, err := closing.CurrentDayClose(ctx, env, yesterday)
		if err != nil {
			return false, err
		}
		if !closed {
			return true, nil
		}
	}
	return false, nil
}

// listExpiringCardCandidates 扫描本店 14 天内到期、有效且有余额/余次、没有未来待到店预约的卡。
func listExpiringCardCandidates(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, today, now time.Time, selfID *uuid.UUID) ([]expiringCardCandidate, error) {
	deadline := today.AddDate(0, 0, expiringCardDays)
	cards, err := q.ReportCardBalanceRows(ctx, dbgen.ReportCardBalanceRowsParams{
		StoreID:        storeID,
		ExpiringBefore: pgtype.Date{Time: deadline, Valid: true},
		SelfID:         selfID,
		RowLimit:       200,
	})
	if err != nil {
		return nil, err
	}
	if len(cards) == 0 {
		return nil, nil
	}
	upcoming, err := q.ListAppointments(ctx, dbgen.ListAppointmentsParams{
		StoreID: storeID,
		FromAt:  timestamp(now),
		ToAt:    timestamp(now.AddDate(0, 0, 30)),
	})
	if err != nil {
		return nil, err
	}
	hasBooking := map[uuid.UUID]bool{}
	for _, appt := range upcoming {
		if appt.CustomerID != nil && (appt.Status == "pending" || appt.Status == "confirmed") {
			hasBooking[*appt.CustomerID] = true
		}
	}
	seenCustomer := map[uuid.UUID]bool{}
	var out []expiringCardCandidate
	for _, row := range cards {
		if !row.ExpiresOn.Valid || row.ExpiresOn.Time.Before(today) {
			continue
		}
		if hasBooking[row.CustomerID] || seenCustomer[row.CustomerID] {
			continue
		}
		seenCustomer[row.CustomerID] = true
		remCount, remAmount := remainingFacts(row.RemainingCounts, row.RemainingValue)
		if remCount == nil && remAmount == nil {
			continue
		}
		out = append(out, expiringCardCandidate{
			CustomerID:      row.CustomerID,
			CardID:          row.CardID,
			ExpiresOn:       row.ExpiresOn.Time.Format(settings.DateLayout),
			RemainingCount:  remCount,
			RemainingAmount: remAmount,
		})
	}
	return out, nil
}
