package cards

import (
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/cardrules"
)

// ActiveOn 是卡在某个营业日是否有效（active 且未过期）的唯一判断（#709）；实现在 internal/cardrules（叶子包，避免导入环）。
func ActiveOn(status string, expiresOn pgtype.Date, day time.Time) bool {
	return cardrules.ActiveOn(status, expiresOn, day)
}

// CountUsable 是「这张卡此刻能用这个项目的次卡抵扣」的唯一判断（#709）：卡有效、是次卡或套餐、剩余付费或赠送次数 > 0。
func CountUsable(kind string, expiresOn pgtype.Date, day time.Time, status string, paidRemaining, giftRemaining int32) bool {
	return cardrules.CountUsable(kind, expiresOn, day, status, paidRemaining, giftRemaining)
}

// CanUseCountOnItem 报告某张卡是否可以对某项目做次卡抵扣。
func CanUseCountOnItem(kind, status string, expiresOn pgtype.Date, day time.Time, paidRemaining, giftRemaining int32) bool {
	return cardrules.CountUsable(kind, expiresOn, day, status, paidRemaining, giftRemaining)
}

// RemainingCount 是某卡某项目的剩余次数（供可用性判断，不依赖 dbgen）。
type RemainingCount struct {
	ItemID    uuid.UUID
	ItemName  string
	PaidAfter int32
	GiftAfter int32
}

// RemainingForItem 返回某卡某项目的剩余付费/赠送次数（无此项目或已用完返回 0,0）。
func RemainingForItem(rows []RemainingCount, itemID uuid.UUID) (paid, gift int32) {
	for _, row := range rows {
		if row.ItemID == itemID {
			return row.PaidAfter, row.GiftAfter
		}
	}
	return 0, 0
}

// CountBalance 返回次卡行剩余次数合计。
func CountBalance(paid, gift int32) int32 { return paid + gift }
