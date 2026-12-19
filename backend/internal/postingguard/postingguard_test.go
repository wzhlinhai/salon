package postingguard_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/payrollmonth"
	"github.com/wzhlinhai/salon/backend/internal/postingguard"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 表驱动：每类入账写入 × 封账/锁月/都没有 × 正式/预览，断言放行或拒绝及错误文字（#710）。
func TestGateTable(t *testing.T) {
	s := optest.OpenShop(t)
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	q := dbgen.New(tx)
	storeID := s.Res.StoreID
	day, err := settings.BusinessDate(t.Context(), dbgen.New(tx), storeID, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	// 任一闸门都没有：正式和预览都放行。
	for _, kind := range []postingguard.Kind{
		postingguard.CardPosting, postingguard.RedPacketSold, postingguard.RedPacketGift,
		postingguard.CheckoutCurrent, postingguard.CheckoutBackfill,
		postingguard.OpenOrderCurrent, postingguard.OpenOrderBackfill,
		postingguard.OrderEdit, postingguard.PaidStaffEdit, postingguard.VoidOrder,
		postingguard.AftersaleRefund, postingguard.HistoricalDebt, postingguard.DebtRepayment,
		postingguard.CollectionChange, postingguard.ImportUndo, postingguard.OrderPreview,
	} {
		if err := postingguard.Guard(t.Context(), q, storeID, day, kind); err != nil {
			t.Fatalf("no gates %s guard: %v", kind, err)
		}
		if err := postingguard.Check(t.Context(), q, storeID, day, kind); err != nil {
			t.Fatalf("no gates %s check: %v", kind, err)
		}
	}

	// 封账/锁月矩阵：用门店开店月内的一天做被封账、已锁月的营业日。
	store, err := q.GetStore(t.Context(), storeID)
	if err != nil {
		t.Fatal(err)
	}
	openedDay, err := settings.BusinessDate(t.Context(), q, storeID, store.CreatedAt.Time)
	if err != nil {
		t.Fatal(err)
	}
	openedMonth := payrollmonth.Of(openedDay)
	workDay := openedDay
	if _, err := tx.Exec(t.Context(), `INSERT INTO store_sealings(tenant_id,store_id,sealed_through) VALUES($1,$2,$3) ON CONFLICT (tenant_id,store_id) DO UPDATE SET sealed_through=EXCLUDED.sealed_through`, s.Res.TenantID, storeID, workDay.Format(time.DateOnly)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `INSERT INTO commission_settlements(tenant_id,store_id,month,settled_by) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, s.Res.TenantID, storeID, pgtype.Date{Time: openedMonth.First(), Valid: true}, s.Res.OwnerID); err != nil {
		t.Fatal(err)
	}
	type exp struct{ closing, payroll bool }
	table := map[postingguard.Kind]exp{
		postingguard.CardPosting:       {true, true},
		postingguard.RedPacketSold:     {true, true},
		postingguard.RedPacketGift:     {true, false},
		postingguard.CheckoutCurrent:   {false, true}, // 不查封账，只查锁月
		postingguard.CheckoutBackfill:  {false, true},
		postingguard.OpenOrderCurrent:  {true, false},
		postingguard.OpenOrderBackfill: {true, true},
		postingguard.OrderEdit:         {true, false},
		postingguard.PaidStaffEdit:     {true, true},
		postingguard.VoidOrder:         {false, true},
		postingguard.AftersaleRefund:   {true, true},
		postingguard.HistoricalDebt:    {true, false},
		postingguard.DebtRepayment:     {true, false},
		postingguard.CollectionChange:  {true, false},
		postingguard.ImportUndo:        {true, false},
		postingguard.OrderPreview:      {true, false},
	}
	ruleText := func(err error, want string) {
		t.Helper()
		var re *ops.RuleError
		if !errors.As(err, &re) || re.Message != want {
			t.Fatalf("err = %v, want RuleError %q", err, want)
		}
	}
	for kind, want := range table {
		sealText := "该营业日已封账（" + workDay.Format(time.DateOnly) + "）"
		lockText := openedMonth.String() + " 已经锁定，不能再记账，请按新营业日重试"
		if kind == postingguard.CheckoutBackfill || kind == postingguard.OpenOrderBackfill {
			lockText = openedMonth.String() + " 已经锁定，不能再补录"
		}
		// both sealed and locked: 封账 gate 先检查（表顺序 closing → payroll）。
		wantBoth := ""
		if want.closing {
			wantBoth = sealText
		} else if want.payroll {
			wantBoth = lockText
		}
		for _, preview := range []bool{false, true} {
			var err error
			if preview {
				err = postingguard.Check(t.Context(), q, storeID, workDay, kind)
			} else {
				err = postingguard.Guard(t.Context(), q, storeID, workDay, kind)
			}
			if wantBoth == "" {
				if err != nil {
					t.Fatalf("%s preview=%v day=%v: got %v, want pass", kind, preview, workDay, err)
				}
			} else {
				ruleText(err, wantBoth)
			}
		}
	}
}

// 预览不得加锁：另一事务独占锁月排他锁时，Check 仍应立刻返回（不会等锁）；同时验证封账预览也不等锁。
func TestPreviewTakesNoAdvisoryLock(t *testing.T) {
	s := optest.OpenShop(t)
	day, err := settings.BusinessDate(t.Context(), dbgen.New(s.Pool), s.Res.StoreID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	holder := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	// 持有排他锁月锁+排他封账锁，模拟正在锁月/封账；预览 Check 不得阻塞。
	if _, err := holder.Exec(t.Context(), `SELECT pg_advisory_xact_lock(hashtextextended($1::text || '/payroll', 0))`, s.Res.StoreID.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(t.Context(), `SELECT pg_advisory_xact_lock(hashtextextended($1::text || '/closing', 0))`, s.Res.StoreID.String()); err != nil {
		t.Fatal(err)
	}
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	q := dbgen.New(tx)
	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		done <- postingguard.Check(ctx, q, s.Res.StoreID, day, postingguard.CardPosting)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("preview Check returned unexpected error (should not block on locks): %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("preview Check blocked on advisory lock")
	}
	dbtest.Rollback(t, tx)
	dbtest.Rollback(t, holder)
}

// 分别验证只有封账、只有锁月、都没有时每类的放行/拒绝（含预览）。表与 TestGateTable 同一份。
func TestGateTableSingleGates(t *testing.T) {
	expect := map[postingguard.Kind][2]bool{ // closing, payroll
		postingguard.CardPosting: {true, true}, postingguard.RedPacketSold: {true, true}, postingguard.RedPacketGift: {true, false},
		postingguard.CheckoutCurrent: {false, true}, postingguard.CheckoutBackfill: {false, true},
		postingguard.OpenOrderCurrent: {true, false}, postingguard.OpenOrderBackfill: {true, true},
		postingguard.OrderEdit: {true, false}, postingguard.PaidStaffEdit: {true, true}, postingguard.VoidOrder: {false, true},
		postingguard.AftersaleRefund: {true, true}, postingguard.HistoricalDebt: {true, false}, postingguard.DebtRepayment: {true, false},
		postingguard.CollectionChange: {true, false}, postingguard.ImportUndo: {true, false}, postingguard.OrderPreview: {true, false},
	}
	type scenarioShop struct {
		s       *optest.Shop
		storeID uuid.UUID
		day     time.Time
		month   payrollmonth.Month
	}
	openShop := func(t *testing.T) scenarioShop {
		s := optest.OpenShop(t)
		store, err := dbgen.New(s.Pool).GetStore(t.Context(), s.Res.StoreID)
		if err != nil {
			t.Fatal(err)
		}
		day, err := settings.BusinessDate(t.Context(), dbgen.New(s.Pool), s.Res.StoreID, store.CreatedAt.Time)
		if err != nil {
			t.Fatal(err)
		}
		return scenarioShop{s: s, storeID: s.Res.StoreID, day: day, month: payrollmonth.Of(day)}
	}
	sealText := func(sc scenarioShop) string { return "该营业日已封账（" + sc.day.Format(time.DateOnly) + "）" }
	lockText := func(sc scenarioShop, kind postingguard.Kind) string {
		if kind == postingguard.CheckoutBackfill || kind == postingguard.OpenOrderBackfill {
			return sc.month.String() + " 已经锁定，不能再补录"
		}
		return sc.month.String() + " 已经锁定，不能再记账，请按新营业日重试"
	}
	setSeal := func(sc scenarioShop, on bool) {
		t.Helper()
		tx := dbtest.AppTx(t, sc.s.Pool, sc.s.Res.TenantID)
		if on {
			dbtest.Exec(t, tx, `INSERT INTO store_sealings(tenant_id,store_id,sealed_through) VALUES($1,$2,$3)`, sc.s.Res.TenantID, sc.storeID, sc.day.Format(time.DateOnly))
		} else {
			dbtest.Exec(t, tx, `UPDATE store_sealings SET sealed_through=NULL WHERE store_id=$1`, sc.storeID)
		}
		dbtest.Commit(t, tx)
	}
	setLock := func(sc scenarioShop) {
		t.Helper()
		tx := dbtest.AppTx(t, sc.s.Pool, sc.s.Res.TenantID)
		dbtest.Exec(t, tx, `INSERT INTO commission_settlements(tenant_id,store_id,month,settled_by) VALUES($1,$2,$3,$4)`, sc.s.Res.TenantID, sc.storeID, sc.month.First(), sc.s.Res.OwnerID)
		dbtest.Commit(t, tx)
	}
	checkAll := func(sc scenarioShop, scenario string, wantErr func(kind postingguard.Kind) string) {
		t.Helper()
		for _, preview := range []bool{false, true} {
			for kind := range expect {
				tx := dbtest.AppTx(t, sc.s.Pool, sc.s.Res.TenantID)
				q := dbgen.New(tx)
				var err error
				if preview {
					err = postingguard.Check(t.Context(), q, sc.storeID, sc.day, kind)
				} else {
					err = postingguard.Guard(t.Context(), q, sc.storeID, sc.day, kind)
				}
				dbtest.Rollback(t, tx)
				want := wantErr(kind)
				if want == "" {
					if err != nil {
						t.Fatalf("%s %s preview=%v: got %v, want pass", scenario, kind, preview, err)
					}
					continue
				}
				var re *ops.RuleError
				if !errors.As(err, &re) || re.Message != want {
					t.Fatalf("%s %s preview=%v: err=%v want %q", scenario, kind, preview, err, want)
				}
			}
		}
	}
	// 1) 只有封账（新店，未插锁月记录）：受封账约束的拒、其余放行（预览同规则）。
	sc := openShop(t)
	setSeal(sc, true)
	checkAll(sc, "sealed-only", func(kind postingguard.Kind) string {
		if expect[kind][0] {
			return sealText(sc)
		}
		return ""
	})
	// 2) 撤封账、插入锁月：只看锁月的按表拒、其余放行。
	setSeal(sc, false)
	setLock(sc)
	checkAll(sc, "locked-only", func(kind postingguard.Kind) string {
		if expect[kind][1] {
			return lockText(sc, kind)
		}
		return ""
	})
	// 3) 新店两个闸门都没有：正式与预览全放行。
	none := openShop(t)
	checkAll(none, "none", func(postingguard.Kind) string { return "" })
}

// 锁模式：正式写入封账取共享锁、锁月取共享锁（当日），可与另一次同类 Guard 并发通过；补录结账/开单取排他锁月锁，必须等排他锁释放。
// 锁序固定为封账共享锁→锁月共享/排他锁：同时持两把锁的并发写入不应死锁（这里以两种持锁顺序并发验证）。
func TestGuardLockModesAndOrder(t *testing.T) {
	s := optest.OpenShop(t)
	storeID := s.Res.StoreID
	day, err := settings.BusinessDate(t.Context(), dbgen.New(s.Pool), storeID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// 1) 另一事务持有共享封账锁：CardPosting（取共享封账锁+共享锁月锁）应可同时通过。
	holder := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	if _, err := holder.Exec(t.Context(), `SELECT pg_advisory_xact_lock_shared(hashtextextended($1::text || '/closing', 0))`, storeID.String()); err != nil {
		t.Fatal(err)
	}
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	err = postingguard.Guard(ctx, dbgen.New(tx), storeID, day, postingguard.CardPosting)
	cancel()
	if err != nil {
		t.Fatalf("Guard under shared closing lock should pass (shared lock should be compatible): %v", err)
	}
	dbtest.Rollback(t, tx)
	dbtest.Rollback(t, holder)
	// 1b) 另一事务持有共享锁月锁（锁月写入保护期间不拥有排他锁）：CardPosting 的共享锁月锁必须与之兼容、立刻通过。
	holderShared := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	if _, err := holderShared.Exec(t.Context(), `SELECT pg_advisory_xact_lock_shared(hashtextextended($1::text || '/payroll', 0))`, storeID.String()); err != nil {
		t.Fatal(err)
	}
	txShared := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	ctxShared, cancelShared := context.WithTimeout(context.Background(), 2*time.Second)
	err = postingguard.Guard(ctxShared, dbgen.New(txShared), storeID, day, postingguard.CardPosting)
	cancelShared()
	if err != nil {
		t.Fatalf("Guard under shared payroll lock should pass (shared lock should be compatible): %v", err)
	}
	dbtest.Rollback(t, txShared)
	dbtest.Rollback(t, holderShared)
	// 2) 另一事务持有排他锁月锁：CardPosting 的共享锁月锁必须等它释放；补录开单的排他锁月锁也必须等。
	for _, kind := range []postingguard.Kind{postingguard.CardPosting, postingguard.CheckoutBackfill, postingguard.OpenOrderBackfill} {
		holder := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
		if _, err := holder.Exec(t.Context(), `SELECT pg_advisory_xact_lock(hashtextextended($1::text || '/payroll', 0))`, storeID.String()); err != nil {
			t.Fatal(err)
		}
		tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		err := postingguard.Guard(ctx, dbgen.New(tx), storeID, day, kind)
		_ = tx.Rollback(context.Background())
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("%s: Guard under exclusive payroll lock err=%v, want timeout (must wait for lock)", kind, err)
		}
		dbtest.Rollback(t, holder)
	}
	// 2b) 另一事务仅持共享锁月锁：CardPosting（共享）应放行，而两类补录（排他锁月锁）必须等待超时——区分共享/排他模式。
	for _, kind := range []postingguard.Kind{postingguard.CheckoutBackfill, postingguard.OpenOrderBackfill} {
		holderShared := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
		if _, err := holderShared.Exec(t.Context(), `SELECT pg_advisory_xact_lock_shared(hashtextextended($1::text || '/payroll', 0))`, storeID.String()); err != nil {
			t.Fatal(err)
		}
		tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		err := postingguard.Guard(ctx, dbgen.New(tx), storeID, day, kind)
		_ = tx.Rollback(context.Background())
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("%s: Guard under shared payroll lock err=%v, want timeout (backfill must take exclusive payroll lock)", kind, err)
		}
		dbtest.Rollback(t, holderShared)
	}
	// 3) 共享锁兼容性：两个事务按相反顺序各取封账共享锁和锁月共享锁（共享锁之间不冲突，不会死锁）；
	// 这里只验证共享模式可共存，真实 Guard 的并发互斥见上面的 1/1b/2/2b 与 internal/closing、orders 的并发用例。
	a := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	b := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	if _, err := a.Exec(t.Context(), `SELECT pg_advisory_xact_lock_shared(hashtextextended($1::text || '/closing', 0))`, storeID.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Exec(t.Context(), `SELECT pg_advisory_xact_lock_shared(hashtextextended($1::text || '/payroll', 0))`, storeID.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Exec(t.Context(), `SELECT pg_advisory_xact_lock_shared(hashtextextended($1::text || '/payroll', 0))`, storeID.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Exec(t.Context(), `SELECT pg_advisory_xact_lock_shared(hashtextextended($1::text || '/closing', 0))`, storeID.String()); err != nil {
		t.Fatal(err)
	}
	dbtest.Rollback(t, a)
	dbtest.Rollback(t, b)
}

// 未登记的 Kind 在 Guard/Check 直接 panic，避免新调用方悄悄漏闸门。
func TestUnknownKindPanics(t *testing.T) {
	s := optest.OpenShop(t)
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	q := dbgen.New(tx)
	day, err := settings.BusinessDate(t.Context(), q, s.Res.StoreID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range []func(){
		func() {
			_ = postingguard.Check(t.Context(), q, s.Res.StoreID, day, postingguard.Kind("not_registered"))
		},
		func() {
			_ = postingguard.Guard(t.Context(), q, s.Res.StoreID, day, postingguard.Kind("not_registered"))
		},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatal("unregistered Kind did not panic")
				}
			}()
			call()
		}()
	}
	dbtest.Rollback(t, tx)
}
