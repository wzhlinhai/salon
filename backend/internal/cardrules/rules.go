// Package cardrules 是不依赖其它业务包的卡规则（#709）：卡在某个营业日是否有效。
// 放在独立叶子包，让 cards、catalog、customers、orders、slotfill 都能共用同一个判断而不产生导入环。
package cardrules

import (
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// ActiveOn 报告卡在营业日是否有效：status 为 active 且未过期（expires_on 在营业日之前算过期）。
// expiresOn 是数据库 date，day 是营业日（零点）。
func ActiveOn(status string, expiresOn pgtype.Date, day time.Time) bool {
	if status != "active" {
		return false
	}
	if expiresOn.Valid && expiresOn.Time.Before(day) {
		return false
	}
	return true
}

// CountKind 报告卡类型是否能用于次卡抵扣（次卡 count 或套餐 package）。
func CountKind(kind string) bool { return kind == "count" || kind == "package" }

// CountUsable 是「这张卡此刻能用这个项目的次卡抵扣」的唯一判断：卡有效（ActiveOn）、是次卡或套餐、该项目剩余付费或赠送次数 > 0。
func CountUsable(kind string, expiresOn pgtype.Date, day time.Time, status string, paidRemaining, giftRemaining int32) bool {
	return CountKind(kind) && ActiveOn(status, expiresOn, day) && (paidRemaining > 0 || giftRemaining > 0)
}
