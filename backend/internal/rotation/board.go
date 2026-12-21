package rotation

import (
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// queueRules 是内存轮牌队列使用的规则快照。
type queueRules struct {
	orderRule                 string
	designatedTakesTurn       bool
	skipWhenServingDesignated bool
	skipToTail                bool
	halfRule                  string
	halfPriceBelow            int
}

func rulesFromSettings(r settings.Rules) queueRules {
	return queueRules{
		orderRule:                 r.RotationOrderRule(),
		designatedTakesTurn:       r.RotationDesignatedTakesTurn() != "no",
		skipWhenServingDesignated: r.RotationSkipWhenServingDesignated() == "yes",
		skipToTail:                r.RotationSkipPolicy() == "to_tail",
		halfRule:                  r.RotationHalfRule(),
		halfPriceBelow:            r.RotationHalfPriceBelow(),
	}
}

// boardEvent 描述一次内存操作后需要追加的轮牌事件。
type boardEvent struct {
	staffID    *uuid.UUID
	reason     *string
	note       *string
	from       *int32
	to         *int32
	minutes    *int32
	orderID    *uuid.UUID
	designated *bool
	at         time.Time
	kind       string
}

// board 是单个轮牌队列在一个营业日内的内存状态；数据库层只负责装载与保存。
type board struct {
	turns    []turnState
	renumber bool
}

func newBoard(turns []turnState) *board {
	return &board{turns: turns}
}

func (b *board) indexOf(staffID uuid.UUID) int {
	for i := range b.turns {
		if b.turns[i].turn.StaffID == staffID {
			return i
		}
	}
	return -1
}

func (b *board) renumberTurns() {
	for i := range b.turns {
		b.turns[i].turn.Position = int32(i + 1)
		b.turns[i].dirty = true
	}
	b.renumber = true
}

func (b *board) moveToTail(staffID uuid.UUID) (int32, int32, bool) {
	index := b.indexOf(staffID)
	if index < 0 {
		return 0, 0, false
	}
	from := b.turns[index].turn.Position
	row := b.turns[index]
	copy(b.turns[index:], b.turns[index+1:])
	b.turns[len(b.turns)-1] = row
	b.renumberTurns()
	return from, b.turns[b.indexOf(staffID)].turn.Position, true
}

func (b *board) moveToPosition(staffID uuid.UUID, target int) (int32, int32, bool) {
	index := b.indexOf(staffID)
	if index < 0 || target < 1 || target > len(b.turns) {
		return 0, 0, false
	}
	from := b.turns[index].turn.Position
	row := b.turns[index]
	destination := target - 1
	if destination > index {
		copy(b.turns[index:destination], b.turns[index+1:destination+1])
	} else if destination < index {
		copy(b.turns[destination+1:index+1], b.turns[destination:index])
	}
	b.turns[destination] = row
	b.renumberTurns()
	return from, b.turns[b.indexOf(staffID)].turn.Position, true
}

// nextUp 返回接散客自动取的人在 turns 里的下标（没有人可接为 -1），以及排在他前面、因被预约或私约占位占住而跳过的下标。
// 取法：按位置第一个在等、是在职队员、现在没被占住的人；有挂单的人照样会取到。assign_turn 和在岗状态共用它，保证「轮到」只有一个说法。
func (b *board) nextUp(active, occupied map[uuid.UUID]bool) (int, []int) {
	booked := []int{}
	for i := range b.turns {
		if b.turns[i].turn.Status != StatusWaiting || !active[b.turns[i].turn.StaffID] {
			continue
		}
		if occupied[b.turns[i].turn.StaffID] {
			booked = append(booked, i)
			continue
		}
		return i, booked
	}
	return -1, booked
}

// expireRests 把已经到点的临时休息恢复为等待，并返回对应的 rest_end 事件。
func (b *board) expireRests(now time.Time) []boardEvent {
	var events []boardEvent
	for i := range b.turns {
		t := &b.turns[i]
		if t.turn.Status != StatusResting || !t.turn.RestUntil.Valid || t.turn.RestUntil.Time.After(now) {
			continue
		}
		from := t.turn.Position
		ended := t.turn.RestUntil.Time
		staffID := t.turn.StaffID
		t.turn.Status = StatusWaiting
		t.turn.RestUntil = pgtype.Timestamptz{}
		t.dirty = true
		events = append(events, boardEvent{
			staffID: &staffID, kind: "rest_end", from: position(from), to: position(from), at: ended,
		})
	}
	return events
}

func (b *board) joinExisting(staffID uuid.UUID) (boardEvent, bool, error) {
	at := b.indexOf(staffID)
	if at < 0 {
		return boardEvent{}, false, nil
	}
	turn := &b.turns[at]
	if turn.turn.Status != StatusOff {
		return boardEvent{}, false, ops.Rule("员工已经在轮牌中")
	}
	setWaiting(turn)
	pos := turn.turn.Position
	return boardEvent{staffID: &staffID, kind: "join", from: position(pos), to: position(pos)}, true, nil
}

func (b *board) leave(staffID uuid.UUID) (boardEvent, error) {
	index := b.indexOf(staffID)
	if index < 0 || b.turns[index].turn.Status == StatusOff {
		return boardEvent{}, ops.Rule("员工不在轮牌中")
	}
	turn := &b.turns[index]
	if turn.turn.Status == StatusServing {
		return boardEvent{}, ops.Rule("正在服务的员工不能离开轮牌")
	}
	turn.turn.Status = StatusOff
	turn.turn.RestUntil = timeValue(nil)
	turn.dirty = true
	pos := turn.turn.Position
	return boardEvent{staffID: &staffID, kind: "leave", from: position(pos), to: position(pos)}, nil
}

func (b *board) assignAuto(now time.Time, orderID *uuid.UUID, active, occupied map[uuid.UUID]bool, rules queueRules) ([]boardEvent, error) {
	var events []boardEvent
	candidate, booked := b.nextUp(active, occupied)
	for _, i := range booked {
		reason := BookingOccupiedReason
		staffID := b.turns[i].turn.StaffID
		pos := position(b.turns[i].turn.Position)
		events = append(events, boardEvent{staffID: &staffID, kind: "auto_skip", reason: &reason, from: pos, to: pos})
	}
	if candidate < 0 {
		return events, ops.Rule("没有可接客的员工")
	}
	candidateID := b.turns[candidate].turn.StaffID
	autoSkip := []uuid.UUID{}
	if rules.skipWhenServingDesignated {
		for i := 0; i < candidate; i++ {
			if b.turns[i].turn.Status == StatusServing && b.turns[i].turn.ServingDesignated && active[b.turns[i].turn.StaffID] {
				autoSkip = append(autoSkip, b.turns[i].turn.StaffID)
			}
		}
	}
	for _, staffID := range autoSkip {
		id := staffID
		index := b.indexOf(id)
		from := b.turns[index].turn.Position
		to := from
		if rules.skipToTail {
			from, to, _ = b.moveToTail(id)
		}
		reason := AutoSkipReason
		events = append(events, boardEvent{staffID: &id, kind: "auto_skip", reason: &reason, from: position(from), to: position(to)})
	}
	chosen := &b.turns[b.indexOf(candidateID)]
	startServing(chosen, now, orderID, false)
	designated := chosen.turn.ServingDesignated
	pos := chosen.turn.Position
	events = append(events, boardEvent{staffID: &candidateID, kind: "assign", from: position(pos), to: position(pos), orderID: orderID, designated: &designated})
	return events, nil
}

func (b *board) assignStaff(staffID uuid.UUID, now time.Time, orderID *uuid.UUID, designated bool, linkedOrders map[uuid.UUID]bool) (boardEvent, error) {
	index := b.indexOf(staffID)
	if index < 0 {
		return boardEvent{}, ops.Rule("员工不在轮牌中")
	}
	parallel := b.turns[index].turn.Status == StatusServing && designated
	if b.turns[index].turn.Status != StatusWaiting && !parallel {
		return boardEvent{}, ops.Rule("员工当前不能接客")
	}
	chosen := &b.turns[index]
	if parallel && orderID != nil {
		if (chosen.turn.ServingOrderID != nil && *chosen.turn.ServingOrderID == *orderID) || linkedOrders[*orderID] {
			return boardEvent{}, ops.Rule("这张单已经在他手上，不用再点客")
		}
	}
	id := chosen.turn.StaffID
	pos := chosen.turn.Position
	if parallel {
		// 服务中再接点客：只记穿插数，状态、位置、关联单和这段服务的开始时刻都不变。
		chosen.turn.ServingExtra++
		chosen.dirty = true
		d := true
		return boardEvent{staffID: &id, kind: "assign_parallel", from: position(pos), to: position(pos), orderID: orderID, designated: &d}, nil
	}
	startServing(chosen, now, orderID, designated)
	d := chosen.turn.ServingDesignated
	return boardEvent{staffID: &id, kind: "assign", from: position(pos), to: position(pos), orderID: orderID, designated: &d}, nil
}

func (b *board) release(staffID uuid.UUID) (boardEvent, error) {
	index := b.indexOf(staffID)
	if index < 0 {
		return boardEvent{}, ops.Rule("员工不在轮牌中")
	}
	turn := &b.turns[index]
	if turn.turn.Status != StatusServing {
		return boardEvent{}, ops.Rule("员工当前状态不能执行这个操作")
	}
	setWaiting(turn)
	clearServing(turn)
	pos := turn.turn.Position
	return boardEvent{staffID: &staffID, kind: "release", from: position(pos), to: position(pos)}, nil
}

func (b *board) skip(staffID uuid.UUID, reason string, note *string, rules queueRules) (boardEvent, error) {
	index := b.indexOf(staffID)
	if index < 0 {
		return boardEvent{}, ops.Rule("员工不在轮牌中")
	}
	turn := &b.turns[index]
	if turn.turn.Status != StatusWaiting {
		return boardEvent{}, ops.Rule("员工当前状态不能执行这个操作")
	}
	from := turn.turn.Position
	to := from
	if rules.skipToTail {
		from, to, _ = b.moveToTail(staffID)
	}
	r := reason
	return boardEvent{staffID: &staffID, kind: "skip", reason: &r, note: note, from: position(from), to: position(to)}, nil
}

func (b *board) cover(staffID uuid.UUID) (boardEvent, error) {
	index := b.indexOf(staffID)
	if index < 0 {
		return boardEvent{}, ops.Rule("员工不在轮牌中")
	}
	turn := &b.turns[index]
	if turn.turn.Status != StatusWaiting {
		return boardEvent{}, ops.Rule("员工当前状态不能执行这个操作")
	}
	turn.turn.Status = StatusCovered
	turn.dirty = true
	pos := turn.turn.Position
	return boardEvent{staffID: &staffID, kind: "cover", from: position(pos), to: position(pos)}, nil
}

func (b *board) uncover(staffID uuid.UUID) (boardEvent, error) {
	index := b.indexOf(staffID)
	if index < 0 {
		return boardEvent{}, ops.Rule("员工不在轮牌中")
	}
	turn := &b.turns[index]
	if turn.turn.Status != StatusCovered {
		return boardEvent{}, ops.Rule("员工当前状态不能执行这个操作")
	}
	setWaiting(turn)
	pos := turn.turn.Position
	return boardEvent{staffID: &staffID, kind: "uncover", from: position(pos), to: position(pos)}, nil
}

func (b *board) rest(staffID uuid.UUID, now time.Time, minutes int) (boardEvent, error) {
	index := b.indexOf(staffID)
	if index < 0 {
		return boardEvent{}, ops.Rule("员工不在轮牌中")
	}
	turn := &b.turns[index]
	if turn.turn.Status != StatusWaiting {
		return boardEvent{}, ops.Rule("员工当前状态不能执行这个操作")
	}
	until := now.Add(time.Duration(minutes) * time.Minute)
	turn.turn.Status = StatusResting
	turn.turn.RestUntil = timeValue(&until)
	turn.dirty = true
	mins := int32(minutes)
	pos := turn.turn.Position
	return boardEvent{staffID: &staffID, kind: "rest", from: position(pos), to: position(pos), minutes: &mins}, nil
}

func (b *board) endRest(staffID uuid.UUID) (boardEvent, error) {
	index := b.indexOf(staffID)
	if index < 0 {
		return boardEvent{}, ops.Rule("员工不在轮牌中")
	}
	turn := &b.turns[index]
	if turn.turn.Status != StatusResting {
		return boardEvent{}, ops.Rule("员工当前状态不能执行这个操作")
	}
	setWaiting(turn)
	turn.turn.RestUntil = timeValue(nil)
	pos := turn.turn.Position
	return boardEvent{staffID: &staffID, kind: "rest_end", from: position(pos), to: position(pos)}, nil
}

func (b *board) drag(staffID uuid.UUID, target int, reason string) (boardEvent, error) {
	index := b.indexOf(staffID)
	if index < 0 {
		return boardEvent{}, ops.Rule("员工不在轮牌中")
	}
	if b.turns[index].turn.Status != StatusWaiting {
		return boardEvent{}, ops.Rule("员工当前状态不能执行这个操作")
	}
	if target > len(b.turns) {
		return boardEvent{}, ops.Rule("目标位置超出轮牌范围")
	}
	from, to, ok := b.moveToPosition(staffID, target)
	if !ok {
		return boardEvent{}, ops.Rule("目标位置超出轮牌范围")
	}
	r := reason
	return boardEvent{staffID: &staffID, kind: "drag", reason: &r, from: position(from), to: position(to)}, nil
}

// advanceCheckout 推进一位员工在某张单结账后的轮牌状态，并返回需要记录的事件。
func (b *board) advanceCheckout(
	staffID uuid.UUID,
	orderID uuid.UUID,
	orderWorked bool,
	hasCredit bool,
	creditID uuid.UUID,
	creditHalf bool,
	designated bool,
	takesDesignatedRule bool,
	left int32,
	linked bool,
	linkedParallel bool,
	rules queueRules,
) ([]boardEvent, bool) {
	index := b.indexOf(staffID)
	if index < 0 {
		return nil, false
	}
	turn := &b.turns[index]
	if turn.turn.Status != StatusServing {
		return nil, false
	}
	var events []boardEvent
	id := staffID
	oid := orderID
	from := turn.turn.Position
	to := from
	if !orderWorked && (left <= 0 || linkedParallel) {
		events = append(events, boardEvent{staffID: &id, kind: "release_on_checkout", from: position(from), to: position(to), orderID: &oid})
	}
	if left > 0 {
		// 仍有客人未结账。换人只去掉本单，不能清掉还在做的另一张。
		if linked {
			turn.turn.ServingOrderID = nil
		}
		turn.turn.ServingExtra = left - 1
		// 首单换人，剩下的全是穿插客。已选单时把一位点客作为当前客，不重复算进「另有」。
		if !orderWorked && linked {
			if linkedParallel {
				turn.turn.ServingDesignated = true
			} else {
				turn.turn.ServingExtra = left
			}
		}
		turn.dirty = true
		if orderWorked {
			// 有明确首单时按实际单记点客/轮牌；没选单时保留先结算穿插、最后再记首客的规则。
			parallelDesignated := !linked || turn.turn.ServingDesignated
			events = append(events, boardEvent{staffID: &id, kind: "advance_parallel", from: position(from), to: position(to), orderID: &oid, designated: &parallelDesignated})
		}
		return events, true
	}
	cid := creditID
	d := designated
	switch {
	case !hasCredit:
		setWaiting(turn)
		clearServing(turn)
	case takesDesignatedRule && !rules.designatedTakesTurn:
		setWaiting(turn)
		clearServing(turn)
		events = append(events, boardEvent{staffID: &id, kind: "advance_designated_no_turn", from: position(from), to: position(to), orderID: &cid, designated: &d})
	case creditHalf:
		if turn.turn.HalfPending {
			from, to, _ = b.moveToTail(id)
			turn = &b.turns[b.indexOf(id)]
			turn.turn.HalfPending = false
		} else {
			turn.turn.HalfPending = true
		}
		setWaiting(turn)
		clearServing(turn)
		events = append(events, boardEvent{staffID: &id, kind: "advance_half", from: position(from), to: position(to), orderID: &cid, designated: &d})
	default:
		from, to, _ = b.moveToTail(id)
		turn = &b.turns[b.indexOf(id)]
		turn.turn.HalfPending = false
		setWaiting(turn)
		clearServing(turn)
		events = append(events, boardEvent{staffID: &id, kind: "advance_whole", from: position(from), to: position(to), orderID: &cid, designated: &d})
	}
	return events, true
}

func clearServing(t *turnState) {
	t.turn.ServingOrderID = nil
	t.turn.ServingDesignated = false
	t.turn.ServingSince = pgtype.Timestamptz{}
	t.turn.ServingExtra = 0
	t.dirty = true
}

// startServing 把等待的员工标成服务中：记第一次接客是否点客，穿插点客数清零。这段服务的开始时刻 serving_since 记注入的 Now。
func startServing(t *turnState, now time.Time, orderID *uuid.UUID, designated bool) {
	t.turn.Status = StatusServing
	t.turn.ServingOrderID = orderID
	t.turn.ServingDesignated = designated
	t.turn.ServingSince = timeValue(&now)
	t.turn.ServingExtra = 0
	t.dirty = true
}

func setWaiting(t *turnState) {
	t.turn.Status = StatusWaiting
	t.dirty = true
}

// orderMembersByRule 按轮牌顺序规则排列队列成员。
func orderMembersByRule(members []dbgen.ListAllRotationMembersRow, previous []dbgen.RotationTurn, rule string) []dbgen.ListAllRotationMembersRow {
	ordered := slices.Clone(members)
	if rule == "continue_yesterday" {
		rank := make(map[uuid.UUID]int32, len(previous))
		for _, row := range previous {
			rank[row.StaffID] = row.Position
		}
		slices.SortStableFunc(ordered, func(a, b dbgen.ListAllRotationMembersRow) int {
			ap, aok := rank[a.StaffID]
			bp, bok := rank[b.StaffID]
			switch {
			case aok && bok:
				return int(ap - bp)
			case aok:
				return -1
			case bok:
				return 1
			default:
				return int(a.SortOrder - b.SortOrder)
			}
		})
	} else {
		slices.SortStableFunc(ordered, func(a, b dbgen.ListAllRotationMembersRow) int { return int(a.SortOrder - b.SortOrder) })
	}
	return ordered
}

// halfTurn 判断一次结账的服务是否按设置记为半轮。
func halfTurn(items []dbgen.OrderServiceItemsRow, rules queueRules, byAppointment bool) (bool, error) {
	switch rules.halfRule {
	case "by_price":
		threshold := rules.halfPriceBelow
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
