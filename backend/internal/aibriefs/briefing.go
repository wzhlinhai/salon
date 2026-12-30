package aibriefs

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// ShiftBriefingFacts 是当日汇总里按员工角色与权限生成的班前简报事实，全部由代码计算且不含顾客姓名与手机号。
type ShiftBriefingFacts struct {
	BusinessDate         string `json:"-"`
	Day                  string `json:"business_date"`
	TodayAppointments    int    `json:"today_appointments,omitempty"`
	ArrivingSafetyAlerts int    `json:"arriving_safety_alerts,omitempty"`
	PendingRevisits      int    `json:"pending_revisits,omitempty"`
	PendingSelfBookings  int    `json:"pending_self_bookings,omitempty"`
	ExpiringCardsToday   int    `json:"expiring_cards_today,omitempty"`
}

func (f *ShiftBriefingFacts) empty() bool {
	return f == nil || (f.TodayAppointments == 0 && f.ArrivingSafetyAlerts == 0 &&
		f.PendingRevisits == 0 && f.PendingSelfBookings == 0 && f.ExpiringCardsToday == 0)
}

// BuildShiftBriefingFacts 按调用者权限与 ScopeFilter 汇总当日班前简报事实；没有任何值得提醒的项目时返回 nil。
// 发型师看本人今日预约、到店顾客安全/过敏标签数与本人待回访数；
// 店长/前台（拥有全店预约管理或日结权限）额外看全店待确认自助预约与今日到店顾客中 14 天内到期卡数。
func BuildShiftBriefingFacts(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, businessDate, now time.Time, caller ops.Caller) (*ShiftBriefingFacts, error) {
	businessDate = settings.Date(businessDate)
	dayStart := time.Date(businessDate.Year(), businessDate.Month(), businessDate.Day(), 0, 0, 0, 0, settings.Location)
	dayEnd := dayStart.AddDate(0, 0, 1)

	facts := &ShiftBriefingFacts{
		BusinessDate: businessDate.Format(settings.DateLayout),
		Day:          dayText(businessDate),
	}

	appts, err := q.ListAppointments(ctx, dbgen.ListAppointmentsParams{
		StoreID: storeID, FromAt: timestamp(dayStart), ToAt: timestamp(dayEnd),
	})
	if err != nil {
		return nil, err
	}

	hasBookingAll := false
	if caller.Has(perm.BookingManage) {
		_, self := caller.ScopeFilter(perm.BookingManage)
		hasBookingAll = self == nil
	}
	isManagerOrFrontDesk := hasBookingAll || caller.Has(perm.ClosingDaily)

	arrivingCustomers := map[uuid.UUID]bool{}
	arrivingIDs := make([]uuid.UUID, 0, len(appts))
	for _, appt := range appts {
		if appt.Kind != "appointment" {
			continue
		}
		if appt.Status == "pending" && appt.CreatedByCustomer != nil && isManagerOrFrontDesk {
			facts.PendingSelfBookings++
		}
		if appt.Status != "confirmed" && appt.Status != "pending" {
			continue
		}
		inScope := hasBookingAll || appt.StaffID == caller.StaffID
		if !inScope {
			continue
		}
		facts.TodayAppointments++
		if appt.CustomerID != nil && !arrivingCustomers[*appt.CustomerID] {
			arrivingCustomers[*appt.CustomerID] = true
			arrivingIDs = append(arrivingIDs, *appt.CustomerID)
		}
	}

	if caller.Has(perm.CustomerView) && len(arrivingIDs) > 0 {
		labels, err := q.ListCustomerViewSafetyLabels(ctx, arrivingIDs)
		if err != nil {
			return nil, err
		}
		withSafety := map[uuid.UUID]bool{}
		for _, label := range labels {
			if !label.RevokedAt.Valid {
				withSafety[label.CustomerID] = true
			}
		}
		facts.ArrivingSafetyAlerts = len(withSafety)
	}

	if caller.Has(perm.CustomerView) && caller.StaffID != uuid.Nil {
		revisits, err := q.ListMyRevisits(ctx, dbgen.ListMyRevisitsParams{
			StoreID: storeID, StaffID: caller.StaffID,
			BusinessDate: pgtype.Date{Time: businessDate, Valid: true},
		})
		if err != nil {
			return nil, err
		}
		for _, rev := range revisits {
			if rev.Status == "open" {
				facts.PendingRevisits++
			}
		}
	}

	if isManagerOrFrontDesk && len(arrivingCustomers) > 0 {
		deadline := businessDate.AddDate(0, 0, expiringCardDays)
		var selfID *uuid.UUID
		if caller.Has(perm.CustomerView) {
			_, selfID = caller.ScopeFilter(perm.CustomerView)
		}
		cards, err := q.ReportCardBalanceRows(ctx, dbgen.ReportCardBalanceRowsParams{
			StoreID: storeID, ExpiringBefore: pgtype.Date{Time: deadline, Valid: true},
			SelfID: selfID, RowLimit: 200,
		})
		if err != nil {
			return nil, err
		}
		expiringArriving := map[uuid.UUID]bool{}
		for _, c := range cards {
			if c.ExpiresOn.Valid && !c.ExpiresOn.Time.Before(businessDate) && arrivingCustomers[c.CustomerID] {
				expiringArriving[c.CustomerID] = true
			}
		}
		facts.ExpiringCardsToday = len(expiringArriving)
	}

	if facts.empty() {
		return nil, nil
	}
	return facts, nil
}
