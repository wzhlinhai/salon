package trends

import (
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 采集时刻：每周日 22:00（门店时区）。一周从周一算起，快照的 week_start 是这一周的周一，所以周日晚上采的就是刚过完的这一周。
// 周日的 time.Weekday 是 0，所以「回到本周的周日」就是日期减去星期几。
const collectHour = 22

// civilDate 是不带时区的日期：UTC 零点。
func civilDate(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

// DateString 是日期的 YYYY-MM-DD 写法。
func DateString(d time.Time) string { return d.Format("2006-01-02") }

// PgDate 是 pgtype 日期。
func PgDate(d time.Time) pgtype.Date { return pgtype.Date{Time: d, Valid: true} }

// CollectionWeek 返回 now 之前（含）最近一次采集时刻所属的那一周：周一的日期，和那一周周一零点的时刻（门店时区，给来源当时间下限）。
// 一直有值：从来没采过的门店启用后，下一轮就补采最近这一周。
func CollectionWeek(now time.Time) (weekStart time.Time, since time.Time) {
	local := now.In(settings.Location)
	slot := time.Date(local.Year(), local.Month(), local.Day()-int(local.Weekday()), collectHour, 0, 0, 0, settings.Location)
	if slot.After(local) {
		slot = slot.AddDate(0, 0, -7)
	}
	monday := civilDate(slot.Year(), slot.Month(), slot.Day()-6)
	return monday, time.Date(monday.Year(), monday.Month(), monday.Day(), 0, 0, 0, 0, settings.Location)
}

// WeekEnd 是采集周的结束时刻：下一个周一零点（门店时区），即周日 24:00。来源的时间窗是 [周一零点, WeekEnd)。
func WeekEnd(since time.Time) time.Time {
	local := since.In(settings.Location)
	return time.Date(local.Year(), local.Month(), local.Day()+7, 0, 0, 0, 0, settings.Location)
}

// PreviousWeek 是 week（周一）的上一周周一。
func PreviousWeek(week time.Time) time.Time { return week.AddDate(0, 0, -7) }

// MonthRange 返回 now 所在的自然月（门店时区）的起止时刻 [from, to)。每月调用次数按它算。
func MonthRange(now time.Time) (from, to time.Time) {
	local := now.In(settings.Location)
	from = time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, settings.Location)
	return from, from.AddDate(0, 1, 0)
}
