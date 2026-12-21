package rotation

import (
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func makeBoardTurn(id uuid.UUID, name string, pos int32, status string) turnState {
	return turnState{
		turn: dbgen.RotationTurn{
			StaffID:  id,
			Position: pos,
			Status:   status,
		},
		staffName: name,
	}
}

func boardNames(b *board) []string {
	out := make([]string, len(b.turns))
	for i, t := range b.turns {
		out[i] = t.staffName
	}
	return out
}

func boardPositions(b *board) []int32 {
	out := make([]int32, len(b.turns))
	for i, t := range b.turns {
		out[i] = t.turn.Position
	}
	return out
}

func assertBoardNames(t *testing.T, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("names = %v, want %v", got, want)
	}
}

func assertRuleMsg(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected rule error %q, got nil", want)
	}
	if err.Error() != ops.Rule(want).Error() {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}
}

func TestBoardNextUp(t *testing.T) {
	a, bID, c, d, e := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	b := newBoard([]turnState{
		makeBoardTurn(a, "甲", 1, StatusOff),
		makeBoardTurn(bID, "乙", 2, StatusWaiting), // inactive
		makeBoardTurn(c, "丙", 3, StatusWaiting),   // booked
		makeBoardTurn(d, "丁", 4, StatusResting),
		makeBoardTurn(e, "戊", 5, StatusWaiting),
	})
	active := map[uuid.UUID]bool{a: true, bID: false, c: true, d: true, e: true}
	occupied := map[uuid.UUID]bool{c: true}

	next, booked := b.nextUp(active, occupied)
	if next != 4 {
		t.Fatalf("next = %d, want 4", next)
	}
	if !reflect.DeepEqual(booked, []int{2}) {
		t.Fatalf("booked = %v, want [2]", booked)
	}

	occupied[e] = true
	next, booked = b.nextUp(active, occupied)
	if next != -1 {
		t.Fatalf("next = %d, want -1", next)
	}
	if !reflect.DeepEqual(booked, []int{2, 4}) {
		t.Fatalf("booked = %v, want [2 4]", booked)
	}
}

func TestBoardMoveAndDrag(t *testing.T) {
	a, bID, c := uuid.New(), uuid.New(), uuid.New()
	b := newBoard([]turnState{
		makeBoardTurn(a, "甲", 1, StatusWaiting),
		makeBoardTurn(bID, "乙", 2, StatusWaiting),
		makeBoardTurn(c, "丙", 3, StatusWaiting),
	})

	from, to, ok := b.moveToTail(a)
	if !ok || from != 1 || to != 3 {
		t.Fatalf("moveToTail = (%d, %d, %v), want (1, 3, true)", from, to, ok)
	}
	assertBoardNames(t, boardNames(b), []string{"乙", "丙", "甲"})
	if !reflect.DeepEqual(boardPositions(b), []int32{1, 2, 3}) || !b.renumber {
		t.Fatalf("positions = %v, renumber = %v", boardPositions(b), b.renumber)
	}

	ev, err := b.drag(a, 1, "调整")
	if err != nil {
		t.Fatalf("drag: %v", err)
	}
	assertBoardNames(t, boardNames(b), []string{"甲", "乙", "丙"})
	if ev.kind != "drag" || *ev.from != 3 || *ev.to != 1 || *ev.reason != "调整" {
		t.Fatalf("unexpected drag event: %+v", ev)
	}

	_, err = b.drag(a, 4, "越界")
	assertRuleMsg(t, err, "目标位置超出轮牌范围")
	_, err = b.drag(a, 0, "越界")
	assertRuleMsg(t, err, "目标位置超出轮牌范围")

	b.turns[0].turn.Status = StatusCovered
	_, err = b.drag(a, 2, "盖牌中")
	assertRuleMsg(t, err, "员工当前状态不能执行这个操作")
}

func TestBoardExpireRests(t *testing.T) {
	a, bID := uuid.New(), uuid.New()
	now := time.Date(2026, 6, 12, 12, 0, 0, 0, settings.Location)
	past := now
	future := now.Add(5 * time.Minute)
	b := newBoard([]turnState{
		makeBoardTurn(a, "甲", 1, StatusResting),
		makeBoardTurn(bID, "乙", 2, StatusResting),
	})
	b.turns[0].turn.RestUntil = pgtype.Timestamptz{Time: past, Valid: true}
	b.turns[1].turn.RestUntil = pgtype.Timestamptz{Time: future, Valid: true}

	events := b.expireRests(now)
	if len(events) != 1 {
		t.Fatalf("len(events) = %d, want 1", len(events))
	}
	if events[0].kind != "rest_end" || *events[0].staffID != a || !events[0].at.Equal(past) {
		t.Fatalf("unexpected event: %+v", events[0])
	}
	if b.turns[0].turn.Status != StatusWaiting || b.turns[0].turn.RestUntil.Valid || !b.turns[0].dirty {
		t.Fatalf("expired turn not reset: %+v", b.turns[0])
	}
	if b.turns[1].turn.Status != StatusResting || !b.turns[1].turn.RestUntil.Valid {
		t.Fatalf("future rest should remain resting: %+v", b.turns[1])
	}
}

func TestBoardAssignAutoAndSkipRules(t *testing.T) {
	now := time.Date(2026, 6, 12, 12, 0, 0, 0, settings.Location)
	a, bID, c := uuid.New(), uuid.New(), uuid.New()
	active := map[uuid.UUID]bool{a: true, bID: true, c: true}

	t.Run("auto skip serving designated to tail", func(t *testing.T) {
		b := newBoard([]turnState{
			makeBoardTurn(a, "甲", 1, StatusServing),
			makeBoardTurn(bID, "乙", 2, StatusWaiting),
			makeBoardTurn(c, "丙", 3, StatusWaiting),
		})
		b.turns[0].turn.ServingDesignated = true
		occupied := map[uuid.UUID]bool{bID: true}
		rules := queueRules{skipWhenServingDesignated: true, skipToTail: true}

		events, err := b.assignAuto(now, nil, active, occupied, rules)
		if err != nil {
			t.Fatalf("assignAuto: %v", err)
		}
		assertBoardNames(t, boardNames(b), []string{"乙", "丙", "甲"})
		if !b.renumber {
			t.Fatalf("expected renumber=true")
		}
		if len(events) != 3 {
			t.Fatalf("len(events) = %d, want 3", len(events))
		}
		if events[0].kind != "auto_skip" || *events[0].staffID != bID || *events[0].reason != BookingOccupiedReason {
			t.Fatalf("event[0] = %+v", events[0])
		}
		if events[1].kind != "auto_skip" || *events[1].staffID != a || *events[1].reason != AutoSkipReason || *events[1].from != 1 || *events[1].to != 3 {
			t.Fatalf("event[1] = %+v", events[1])
		}
		if events[2].kind != "assign" || *events[2].staffID != c || *events[2].designated {
			t.Fatalf("event[2] = %+v", events[2])
		}
		if b.turns[1].turn.Status != StatusServing || !b.turns[1].turn.ServingSince.Time.Equal(now) {
			t.Fatalf("chosen turn = %+v", b.turns[1])
		}
	})

	t.Run("auto skip serving designated keep position", func(t *testing.T) {
		b := newBoard([]turnState{
			makeBoardTurn(a, "甲", 1, StatusServing),
			makeBoardTurn(bID, "乙", 2, StatusWaiting),
		})
		b.turns[0].turn.ServingDesignated = true
		rules := queueRules{skipWhenServingDesignated: true, skipToTail: false}

		events, err := b.assignAuto(now, nil, active, nil, rules)
		if err != nil {
			t.Fatalf("assignAuto: %v", err)
		}
		assertBoardNames(t, boardNames(b), []string{"甲", "乙"})
		if b.renumber {
			t.Fatalf("expected renumber=false")
		}
		if len(events) != 2 || events[0].kind != "auto_skip" || *events[0].from != 1 || *events[0].to != 1 {
			t.Fatalf("unexpected events: %+v", events)
		}
	})

	t.Run("auto skip disabled", func(t *testing.T) {
		b := newBoard([]turnState{
			makeBoardTurn(a, "甲", 1, StatusServing),
			makeBoardTurn(bID, "乙", 2, StatusWaiting),
		})
		b.turns[0].turn.ServingDesignated = true
		rules := queueRules{skipWhenServingDesignated: false, skipToTail: true}

		events, err := b.assignAuto(now, nil, active, nil, rules)
		if err != nil {
			t.Fatalf("assignAuto: %v", err)
		}
		assertBoardNames(t, boardNames(b), []string{"甲", "乙"})
		if len(events) != 1 || events[0].kind != "assign" || *events[0].staffID != bID {
			t.Fatalf("unexpected events: %+v", events)
		}
	})

	t.Run("none available", func(t *testing.T) {
		b := newBoard([]turnState{
			makeBoardTurn(a, "甲", 1, StatusWaiting),
		})
		events, err := b.assignAuto(now, nil, active, map[uuid.UUID]bool{a: true}, queueRules{})
		assertRuleMsg(t, err, "没有可接客的员工")
		if len(events) != 1 || events[0].kind != "auto_skip" || *events[0].reason != BookingOccupiedReason {
			t.Fatalf("unexpected events: %+v", events)
		}
	})
}

func TestBoardManualSkipAndStateTransitions(t *testing.T) {
	now := time.Date(2026, 6, 12, 12, 0, 0, 0, settings.Location)
	a, bID, c := uuid.New(), uuid.New(), uuid.New()
	b := newBoard([]turnState{
		makeBoardTurn(a, "甲", 1, StatusWaiting),
		makeBoardTurn(bID, "乙", 2, StatusWaiting),
		makeBoardTurn(c, "丙", 3, StatusOff),
	})

	ev, err := b.skip(a, SkipReasonLate, nil, queueRules{skipToTail: true})
	if err != nil {
		t.Fatalf("skip to_tail: %v", err)
	}
	assertBoardNames(t, boardNames(b), []string{"乙", "丙", "甲"})
	if ev.kind != "skip" || *ev.from != 1 || *ev.to != 3 {
		t.Fatalf("unexpected event: %+v", ev)
	}

	b.renumber = false
	ev, err = b.skip(bID, SkipReasonLate, nil, queueRules{skipToTail: false})
	if err != nil {
		t.Fatalf("skip keep_position: %v", err)
	}
	assertBoardNames(t, boardNames(b), []string{"乙", "丙", "甲"})
	if b.renumber || *ev.from != 1 || *ev.to != 1 {
		t.Fatalf("unexpected skip keep_position: renumber=%v ev=%+v", b.renumber, ev)
	}

	// cover / uncover
	if _, err := b.cover(a); err != nil {
		t.Fatalf("cover: %v", err)
	}
	if _, err := b.cover(a); err == nil {
		t.Fatalf("double cover should fail")
	}
	if _, err := b.uncover(a); err != nil {
		t.Fatalf("uncover: %v", err)
	}

	// rest / endRest
	if _, err := b.rest(a, now, 15); err != nil {
		t.Fatalf("rest: %v", err)
	}
	if b.turns[2].turn.Status != StatusResting || !b.turns[2].turn.RestUntil.Time.Equal(now.Add(15*time.Minute)) {
		t.Fatalf("unexpected rest state: %+v", b.turns[2])
	}
	if _, err := b.endRest(a); err != nil {
		t.Fatalf("endRest: %v", err)
	}
	if b.turns[2].turn.Status != StatusWaiting || b.turns[2].turn.RestUntil.Valid {
		t.Fatalf("unexpected endRest state: %+v", b.turns[2])
	}

	// joinExisting / leave
	if _, existed, err := b.joinExisting(c); err != nil || !existed {
		t.Fatalf("joinExisting(c) = (%v, %v)", existed, err)
	}
	if _, _, err := b.joinExisting(c); err == nil {
		t.Fatalf("double join should fail")
	}
	if _, existed, err := b.joinExisting(uuid.New()); err != nil || existed {
		t.Fatalf("joinExisting(new) = (%v, %v)", existed, err)
	}
	if _, err := b.leave(c); err != nil {
		t.Fatalf("leave: %v", err)
	}
	_, err = b.leave(c)
	assertRuleMsg(t, err, "员工不在轮牌中")
}

func TestBoardAssignStaffParallel(t *testing.T) {
	now := time.Date(2026, 6, 12, 12, 0, 0, 0, settings.Location)
	a := uuid.New()
	o1, o2 := uuid.New(), uuid.New()
	b := newBoard([]turnState{makeBoardTurn(a, "甲", 1, StatusWaiting)})

	ev, err := b.assignStaff(a, now, &o1, false, nil)
	if err != nil || ev.kind != "assign" || *ev.designated {
		t.Fatalf("assignStaff = (%+v, %v)", ev, err)
	}
	_, err = b.assignStaff(a, now.Add(time.Minute), &o2, false, nil)
	assertRuleMsg(t, err, "员工当前不能接客")
	_, err = b.assignStaff(a, now.Add(time.Minute), &o1, true, nil)
	assertRuleMsg(t, err, "这张单已经在他手上，不用再点客")
	_, err = b.assignStaff(a, now.Add(time.Minute), &o2, true, map[uuid.UUID]bool{o2: true})
	assertRuleMsg(t, err, "这张单已经在他手上，不用再点客")

	ev, err = b.assignStaff(a, now.Add(time.Minute), &o2, true, nil)
	if err != nil || ev.kind != "assign_parallel" || !*ev.designated {
		t.Fatalf("parallel assignStaff = (%+v, %v)", ev, err)
	}
	if b.turns[0].turn.ServingExtra != 1 || *b.turns[0].turn.ServingOrderID != o1 || !b.turns[0].turn.ServingSince.Time.Equal(now) {
		t.Fatalf("parallel should preserve primary order and since: %+v", b.turns[0])
	}

	if _, err := b.leave(a); err == nil {
		t.Fatalf("leave while serving should fail")
	}
	ev, err = b.release(a)
	if err != nil || ev.kind != "release" || b.turns[0].turn.Status != StatusWaiting || b.turns[0].turn.ServingExtra != 0 {
		t.Fatalf("release = (%+v, %v, %+v)", ev, err, b.turns[0])
	}
}

func TestBoardAdvanceCheckout(t *testing.T) {
	a, bID, c := uuid.New(), uuid.New(), uuid.New()
	o1 := uuid.New()

	t.Run("whole turn moves to tail and clears half pending", func(t *testing.T) {
		b := newBoard([]turnState{
			makeBoardTurn(a, "甲", 1, StatusServing),
			makeBoardTurn(bID, "乙", 2, StatusWaiting),
		})
		b.turns[0].turn.HalfPending = true
		events, ok := b.advanceCheckout(a, o1, true, true, o1, false, false, false, 0, true, false, queueRules{designatedTakesTurn: true})
		if !ok || len(events) != 1 || events[0].kind != "advance_whole" {
			t.Fatalf("events = %+v, ok = %v", events, ok)
		}
		assertBoardNames(t, boardNames(b), []string{"乙", "甲"})
		if b.turns[1].turn.HalfPending || b.turns[1].turn.Status != StatusWaiting {
			t.Fatalf("unexpected state: %+v", b.turns[1])
		}
	})

	t.Run("two half turns advance on second", func(t *testing.T) {
		b := newBoard([]turnState{
			makeBoardTurn(a, "甲", 1, StatusServing),
			makeBoardTurn(bID, "乙", 2, StatusWaiting),
		})
		events, _ := b.advanceCheckout(a, o1, true, true, o1, true, false, false, 0, true, false, queueRules{designatedTakesTurn: true})
		if len(events) != 1 || events[0].kind != "advance_half" || !b.turns[0].turn.HalfPending {
			t.Fatalf("first half = %+v, %+v", events, b.turns[0])
		}
		assertBoardNames(t, boardNames(b), []string{"甲", "乙"})

		b.turns[0].turn.Status = StatusServing
		events, _ = b.advanceCheckout(a, o1, true, true, o1, true, false, false, 0, true, false, queueRules{designatedTakesTurn: true})
		if len(events) != 1 || events[0].kind != "advance_half" || *events[0].from != 1 || *events[0].to != 2 {
			t.Fatalf("second half = %+v", events)
		}
		assertBoardNames(t, boardNames(b), []string{"乙", "甲"})
		if b.turns[1].turn.HalfPending {
			t.Fatalf("half pending should clear after second half")
		}
	})

	t.Run("designated no turn stays in place", func(t *testing.T) {
		b := newBoard([]turnState{
			makeBoardTurn(a, "甲", 1, StatusServing),
			makeBoardTurn(bID, "乙", 2, StatusWaiting),
		})
		events, _ := b.advanceCheckout(a, o1, true, true, o1, false, true, true, 0, true, false, queueRules{designatedTakesTurn: false})
		if len(events) != 1 || events[0].kind != "advance_designated_no_turn" {
			t.Fatalf("events = %+v", events)
		}
		assertBoardNames(t, boardNames(b), []string{"甲", "乙"})
		if b.turns[0].turn.Status != StatusWaiting {
			t.Fatalf("status = %s, want waiting", b.turns[0].turn.Status)
		}
	})

	t.Run("not worked releases without moving", func(t *testing.T) {
		b := newBoard([]turnState{
			makeBoardTurn(a, "甲", 1, StatusServing),
			makeBoardTurn(bID, "乙", 2, StatusWaiting),
		})
		events, _ := b.advanceCheckout(a, o1, false, false, o1, false, false, false, 0, true, false, queueRules{designatedTakesTurn: true})
		if len(events) != 1 || events[0].kind != "release_on_checkout" {
			t.Fatalf("events = %+v", events)
		}
		assertBoardNames(t, boardNames(b), []string{"甲", "乙"})
		if b.turns[0].turn.Status != StatusWaiting {
			t.Fatalf("status = %s, want waiting", b.turns[0].turn.Status)
		}
	})

	t.Run("last reassigned order with prior credit emits release and advances", func(t *testing.T) {
		o2 := uuid.New()
		b := newBoard([]turnState{
			makeBoardTurn(a, "甲", 1, StatusServing),
			makeBoardTurn(bID, "乙", 2, StatusWaiting),
		})
		events, _ := b.advanceCheckout(a, o2, false, true, o1, false, false, false, 0, true, true, queueRules{designatedTakesTurn: true})
		if len(events) != 2 || events[0].kind != "release_on_checkout" || *events[0].orderID != o2 || events[1].kind != "advance_whole" || *events[1].orderID != o1 {
			t.Fatalf("events = %+v", events)
		}
		assertBoardNames(t, boardNames(b), []string{"乙", "甲"})
	})

	t.Run("parallel serving decrements extra", func(t *testing.T) {
		b := newBoard([]turnState{
			makeBoardTurn(a, "甲", 1, StatusServing),
			makeBoardTurn(bID, "乙", 2, StatusWaiting),
			makeBoardTurn(c, "丙", 3, StatusWaiting),
		})
		b.turns[0].turn.ServingOrderID = &o1
		b.turns[0].turn.ServingExtra = 1
		events, _ := b.advanceCheckout(a, o1, true, true, o1, false, false, false, 1, true, true, queueRules{designatedTakesTurn: true})
		if len(events) != 1 || events[0].kind != "advance_parallel" {
			t.Fatalf("events = %+v", events)
		}
		if b.turns[0].turn.Status != StatusServing || b.turns[0].turn.ServingExtra != 0 || b.turns[0].turn.ServingOrderID != nil {
			t.Fatalf("unexpected state: %+v", b.turns[0])
		}
	})
}

func TestHalfTurnPure(t *testing.T) {
	amt := func(s string) money.Amount {
		var a money.Amount
		if err := a.Scan(s); err != nil {
			t.Fatalf("scan %q: %v", s, err)
		}
		return a
	}

	items := []dbgen.OrderServiceItemsRow{
		{Price: amt("100"), Discount: amt("20"), HalfItem: true},
		{Price: amt("50"), Discount: amt("0"), HalfItem: false},
	}

	if got, err := halfTurn(items, queueRules{halfRule: "none"}, true); err != nil || got {
		t.Fatalf("none = (%v, %v), want (false, nil)", got, err)
	}
	if got, err := halfTurn(items, queueRules{halfRule: "by_price", halfPriceBelow: 0}, false); err != nil || got {
		t.Fatalf("by_price threshold 0 = (%v, %v), want (false, nil)", got, err)
	}
	if got, err := halfTurn(items, queueRules{halfRule: "by_price", halfPriceBelow: 131}, false); err != nil || !got {
		t.Fatalf("by_price 130 < 131 = (%v, %v), want (true, nil)", got, err)
	}
	if got, err := halfTurn(items, queueRules{halfRule: "by_price", halfPriceBelow: 130}, false); err != nil || got {
		t.Fatalf("by_price 130 < 130 = (%v, %v), want (false, nil)", got, err)
	}
	if got, err := halfTurn(items, queueRules{halfRule: "by_item"}, false); err != nil || got {
		t.Fatalf("by_item mixed = (%v, %v), want (false, nil)", got, err)
	}
	if got, err := halfTurn(nil, queueRules{halfRule: "by_item"}, false); err != nil || got {
		t.Fatalf("by_item empty = (%v, %v), want (false, nil)", got, err)
	}
	if got, err := halfTurn(items[:1], queueRules{halfRule: "by_item"}, false); err != nil || !got {
		t.Fatalf("by_item all half = (%v, %v), want (true, nil)", got, err)
	}
	if got, err := halfTurn(items, queueRules{halfRule: "by_appointment"}, true); err != nil || !got {
		t.Fatalf("by_appointment true = (%v, %v), want (true, nil)", got, err)
	}
	if got, err := halfTurn(items, queueRules{halfRule: "by_appointment"}, false); err != nil || got {
		t.Fatalf("by_appointment false = (%v, %v), want (false, nil)", got, err)
	}
}

func TestOrderMembersByRulePure(t *testing.T) {
	a, bID, c := uuid.New(), uuid.New(), uuid.New()
	members := []dbgen.ListAllRotationMembersRow{
		{StaffID: a, StaffName: "甲", SortOrder: 1},
		{StaffID: bID, StaffName: "乙", SortOrder: 2},
		{StaffID: c, StaffName: "丙", SortOrder: 3},
	}
	previous := []dbgen.RotationTurn{
		{StaffID: bID, Position: 1},
		{StaffID: a, Position: 2},
	}

	gotContinue := orderMembersByRule(members, previous, "continue_yesterday")
	assertBoardNames(t, []string{gotContinue[0].StaffName, gotContinue[1].StaffName, gotContinue[2].StaffName}, []string{"乙", "甲", "丙"})

	gotReset := orderMembersByRule(members, previous, "reset_nightly")
	assertBoardNames(t, []string{gotReset[0].StaffName, gotReset[1].StaffName, gotReset[2].StaffName}, []string{"甲", "乙", "丙"})
}
