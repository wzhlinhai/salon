package rotation

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/booking"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// AdvanceAfterCheckout 在收银成功后推进这张单上的服务员工：点客按设置决定占轮，整轮或半轮按设置排到队尾；没关联单的轮牌由这段服务开始之后开的、有这名员工的单认领；有穿插点客时先扣穿插数，一段服务只算一次轮；挂在这张单上但单上没有该员工的轮牌放回等待（#476）。
func AdvanceAfterCheckout(ctx context.Context, env ops.Env, orderID uuid.UUID) error {
	rows, err := env.Q.OrderServiceStaff(ctx, dbgen.OrderServiceStaffParams{StoreID: env.Caller.StoreID, OrderID: orderID})
	if err != nil {
		return err
	}
	staffIDs := make(map[uuid.UUID]bool, len(rows))
	staffList := make([]uuid.UUID, 0, len(rows))
	for _, id := range rows {
		staffIDs[id] = true
		staffList = append(staffList, id)
	}
	day, err := settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return err
	}
	rules, err := settings.Effective(ctx, env.Q, env.Caller.StoreID, day)
	if err != nil {
		return err
	}
	half, err := checkoutHalf(ctx, env, orderID, rules)
	if err != nil {
		return err
	}
	queues, err := env.Q.LockAllRotationQueues(ctx, env.Caller.StoreID)
	if err != nil {
		return err
	}
	if len(queues) == 0 {
		return nil
	}
	queueByID := make(map[uuid.UUID]dbgen.RotationQueue, len(queues))
	for _, queue := range queues {
		queueByID[queue.ID] = queue
	}
	groups, err := loadServingLinks(ctx, env, nil, orderID)
	if err != nil {
		return err
	}
	var linkedTurns []uuid.UUID
	for id, group := range groups {
		if group.orders[orderID] {
			linkedTurns = append(linkedTurns, id)
		}
	}
	serving, err := env.Q.LockCheckoutRotationTurns(ctx, dbgen.LockCheckoutRotationTurnsParams{StoreID: env.Caller.StoreID, OrderID: orderID, StaffIds: staffList, LinkedTurnIds: linkedTurns})
	if err != nil {
		return err
	}
	type turnDay struct {
		queueID uuid.UUID
		day     time.Time
	}
	order := []turnDay{}
	targets := map[turnDay][]uuid.UUID{}
	seen := map[turnDay]map[uuid.UUID]bool{}
	for _, row := range serving {
		// 开单时间和员工相符，只能认领这一段里确实没选单的名额。
		group := groups[row.ID]
		if group != nil && !group.orders[orderID] && group.unlinked <= 0 && (row.ServingOrderID == nil || *row.ServingOrderID != orderID) {
			continue
		}
		key := turnDay{queueID: row.QueueID, day: row.BusinessDate.Time}
		if seen[key] == nil {
			seen[key] = map[uuid.UUID]bool{}
			order = append(order, key)
		}
		if seen[key][row.StaffID] {
			continue
		}
		seen[key][row.StaffID] = true
		targets[key] = append(targets[key], row.StaffID)
	}
	for _, key := range order {
		turns, err := prepareTurnsWrite(ctx, env, queueByID[key.queueID], key.day, rules)
		if err != nil {
			return err
		}
		b := newBoard(turns)
		changed := false
		for _, staffID := range targets[key] {
			index := b.indexOf(staffID)
			if index < 0 {
				continue
			}
			turn := &b.turns[index]
			if turn.turn.Status != StatusServing {
				continue
			}
			group := groups[turn.turn.ID]
			linked := turn.turn.ServingOrderID != nil && *turn.turn.ServingOrderID == orderID
			left := turn.turn.ServingExtra
			if group != nil {
				left = group.pending - 1
			}
			orderWorked := staffIDs[staffID]
			hasCredit := orderWorked
			// 有明确的穿插单时，轮次明细能逐单抵掉改派的接客；没选单的穿插仍沿用 #476。
			linkedParallel := group != nil && group.linkedParallel
			// 最后一张换人了，按本段最后实际服务的单推进，不给改派单计次。
			// advance_parallel 和最终推进指向同一单时，统计仍按员工和订单去重。
			creditID, creditHalf := orderID, half
			if left <= 0 && !orderWorked && group != nil && group.lastServed != nil {
				creditID = *group.lastServed
				creditHalf, err = checkoutHalf(ctx, env, creditID, rules)
				if err != nil {
					return err
				}
				hasCredit = true
			}
			designated := turn.turn.ServingDesignated
			takesDesignatedRule := designated
			if left <= 0 && group != nil && group.firstOrder != nil && *group.firstOrder != creditID {
				designated = true // 记这一位点客，但整段是否占轮仍看实际做没做首单。
				if !group.firstServed {
					takesDesignatedRule = true
				}
			}
			events, updated := b.advanceCheckout(staffID, orderID, orderWorked, hasCredit, creditID, creditHalf, designated, takesDesignatedRule, left, linked, linkedParallel, rulesFromSettings(rules))
			if err := recordBoardEvents(ctx, env, key.queueID, key.day, events); err != nil {
				return err
			}
			if updated {
				changed = true
			}
		}
		if changed {
			if err := persistTurns(ctx, env, key.queueID, key.day, b.turns, true); err != nil {
				return err
			}
		}
	}
	return nil
}

// 只有实际做过的服务单才能决定半轮。最后结的是改派走的单时，改用这段里上一张实际做过的单。
func checkoutHalf(ctx context.Context, env ops.Env, orderID uuid.UUID, rules settings.Rules) (bool, error) {
	items, err := env.Q.OrderServiceItems(ctx, dbgen.OrderServiceItemsParams{StoreID: env.Caller.StoreID, OrderID: orderID})
	if err != nil {
		return false, err
	}
	byAppointment := false
	if rules.RotationHalfRule() == "by_appointment" {
		byAppointment, err = booking.OrderHasCompletedAppointment(ctx, env.Q, env.Caller.StoreID, orderID)
		if err != nil {
			return false, err
		}
	}
	return halfTurn(items, rulesFromSettings(rules), byAppointment)
}
