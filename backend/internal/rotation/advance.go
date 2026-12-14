package rotation

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/booking"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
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
		if id != nil {
			staffIDs[*id] = true
			staffList = append(staffList, *id)
		}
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
		changed := false
		for _, staffID := range targets[key] {
			index := indexOf(turns, staffID)
			if index < 0 {
				continue
			}
			turn := &turns[index]
			if turn.turn.Status != StatusServing {
				continue
			}
			from := turn.turn.Position
			to := from
			group := groups[turn.turn.ID]
			linked := turn.turn.ServingOrderID != nil && *turn.turn.ServingOrderID == orderID
			left := turn.turn.ServingExtra
			if group != nil {
				left = group.pending - 1
			}
			worked := staffIDs[staffID]
			// 有明确的穿插单时，轮次明细能逐单抵掉改派的接客；没选单的穿插仍沿用 #476。
			linkedParallel := group != nil && group.linkedParallel
			if !worked && (left <= 0 || linkedParallel) {
				if err := recordEvent(ctx, env, key.queueID, key.day, &staffID, "release_on_checkout", nil, nil, position(from), position(to), nil, &orderID, nil); err != nil {
					return err
				}
			}
			if left > 0 {
				// 仍有客人未结账。换人只去掉本单，不能清掉还在做的另一张。
				if linked {
					turn.turn.ServingOrderID = nil
				}
				turn.turn.ServingExtra = left - 1
				// 首单换人，剩下的全是穿插客。已选单时把一位点客作为当前客，不重复算进「另有」。
				if !worked && linked {
					if linkedParallel {
						turn.turn.ServingDesignated = true
					} else {
						turn.turn.ServingExtra = left
					}
				}
				turn.dirty = true
				changed = true
				if worked {
					// 有明确首单时按实际单记点客/轮牌；没选单时保留先结算穿插、最后再记首客的规则。
					parallelDesignated := !linked || turn.turn.ServingDesignated
					if err := recordEvent(ctx, env, key.queueID, key.day, &staffID, "advance_parallel", nil, nil, position(from), position(to), nil, &orderID, &parallelDesignated); err != nil {
						return err
					}
				}
				continue
			}

			// 最后一张换人了，按本段最后实际服务的单推进，不给改派单计次。
			// advance_parallel 和最终推进指向同一单时，统计仍按员工和订单去重。
			creditID, creditHalf := orderID, half
			if !worked && group != nil && group.lastServed != nil {
				creditID = *group.lastServed
				creditHalf, err = checkoutHalf(ctx, env, creditID, rules)
				if err != nil {
					return err
				}
				worked = true
			}
			designated := turn.turn.ServingDesignated
			takesDesignatedRule := designated
			if group != nil && group.firstOrder != nil && *group.firstOrder != creditID {
				designated = true // 记这一位点客，但整段是否占轮仍看实际做没做首单。
				if !group.firstServed {
					takesDesignatedRule = true
				}
			}
			switch {
			case !worked:
				setWaiting(turn)
				clearServing(turn)
			case takesDesignatedRule && rules.RotationDesignatedTakesTurn() == "no":
				setWaiting(turn)
				clearServing(turn)
				if err := recordEvent(ctx, env, key.queueID, key.day, &staffID, "advance_designated_no_turn", nil, nil, position(from), position(to), nil, &creditID, &designated); err != nil {
					return err
				}
			case creditHalf:
				if turn.turn.HalfPending {
					from, to, _ = moveToTail(turns, staffID)
					turn = &turns[indexOf(turns, staffID)]
					turn.turn.HalfPending = false
				} else {
					turn.turn.HalfPending = true
				}
				setWaiting(turn)
				clearServing(turn)
				if err := recordEvent(ctx, env, key.queueID, key.day, &staffID, "advance_half", nil, nil, position(from), position(to), nil, &creditID, &designated); err != nil {
					return err
				}
			default:
				from, to, _ = moveToTail(turns, staffID)
				turn = &turns[indexOf(turns, staffID)]
				turn.turn.HalfPending = false
				setWaiting(turn)
				clearServing(turn)
				if err := recordEvent(ctx, env, key.queueID, key.day, &staffID, "advance_whole", nil, nil, position(from), position(to), nil, &creditID, &designated); err != nil {
					return err
				}
			}
			changed = true
		}
		if changed {
			if err := persistTurns(ctx, env, key.queueID, key.day, turns, true); err != nil {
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
	return halfTurn(items, rules, byAppointment)
}

func halfTurn(items []dbgen.OrderServiceItemsRow, rules settings.Rules, byAppointment bool) (bool, error) {
	switch rules.RotationHalfRule() {
	case "by_price":
		threshold := rules.RotationHalfPriceBelow()
		if threshold <= 0 {
			return false, nil
		}
		net := money.Amount{}
		for _, item := range items {
			line, err := money.Amount{}.Apply(item.Price.Sub(item.Discount))
			if err != nil {
				return false, err
			}
			if net, err = net.Add(line); err != nil {
				return false, err
			}
		}
		var limit money.Amount
		if err := limit.Scan(fmt.Sprintf("%d", threshold)); err != nil {
			return false, err
		}
		return net.Cmp(limit) < 0, nil
	case "by_item":
		if len(items) == 0 {
			return false, nil
		}
		for _, item := range items {
			if !item.HalfItem {
				return false, nil
			}
		}
		return true, nil
	case "by_appointment":
		return byAppointment, nil
	default:
		return false, nil
	}
}
