// Package postingguard 是「入账闸门」的唯一入口：业务写入只说明门店、营业日、写的是哪类入账（posting.Kind）以及是否只是预览，
// 封账检查、锁月检查、咨询锁的先后顺序都在这里按 kinds 表决定（#710）。
//
// 写入前的调用方式：postingguard.Guard(ctx, q, storeID, day, posting.X) 在同一个事务里先按表取锁、再复查闸门；
// 只读事务的预览用 postingguard.Check(ctx, q, storeID, day, posting.X)（不加锁，只检查）。
// 这里只统一「营业日 D 的入账」；结算月编辑（底薪/加减项/锁月）与锁月本身是另一套按月的操作，见 payrollmonth。
package postingguard

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/payrollmonth"
)

// Kind 是一类入账写入。既有调用点的组合原样搬到 kinds 表；表是行为基准，#710 只统一入口、不改任何一类的行为。
type Kind string

const (
	// 卡务：开卡、充值、调整、退款、转余额、升级（cards/cardPostingDay）——当日入账，已封账拒、已锁月拒；拿共享封账锁→共享锁月锁。
	CardPosting Kind = "card_posting"
	// 卖红包：issue_red_packet 的 kind=sold（有业绩/收款）——与卡务一样两闸都查；送红包不锁定月（无工资入账）。
	RedPacketSold Kind = "red_packet_sold"
	// 送红包（kind=gift，不收款、不计销售业绩）：只查封账，不查锁月。
	RedPacketGift Kind = "red_packet_gift"
	// 普通现收结账（checkout_orders 非补录）内层：锁单后按当前营业日只查锁月（共享锁月锁或预览不加锁）。
	// 整笔结账另外在 changeWithDay 的 OrderEdit 里按每张单的营业日查封账（见 OrderEdit）；这里不是整类写入的全部闸门。
	CheckoutCurrent Kind = "checkout_current"
	// 结账补录单（按纸单营业日）内层：只查锁月（排他锁月锁、开店月下限、未锁定）；整笔结账先在 OrderEdit 按单营业日查封账。
	CheckoutBackfill Kind = "checkout_backfill"
	// 开单：新开挂单（普通/补录），锁后重读营业日；当日单查封账，补录单查封账+锁月（Guard("补录")）。
	OpenOrderCurrent  Kind = "open_order_current"
	OpenOrderBackfill Kind = "open_order_backfill"
	// 开单/改单类（按单营业日）：add/remove/reprice/staff 等 changeOne 及 merge（按每张单营业日：只查封账）。
	OrderEdit Kind = "order_edit"
	// 改单窗口检查（changeWithDay 的 guardDate/改已结账单）：封账+锁月。
	PaidStaffEdit Kind = "paid_staff_edit"
	// 撤单内层：锁单后按重读的当前营业日只查锁月（共享锁月锁）；整笔撤单先在 changeWithDay 的 OrderEdit 按单营业日查封账。
	VoidOrder Kind = "void_order"
	// 售后退款/退回卡（approveAftersale partial/full_refund）：按当前营业日查封账+锁月。
	AftersaleRefund Kind = "aftersale_refund"
	// 历史欠款登记：按欠款发生日只查封账（不查锁月，工单指出的既有组合，本单不改）。
	HistoricalDebt Kind = "historical_debt"
	// 欠款还款：按当前营业日只查封账（不查锁月，本单不改）。
	DebtRepayment Kind = "debt_repayment"
	// 收款撤销/退款（collections）：按收款营业日只查封账；预览不加锁。
	CollectionChange Kind = "collection_change"
	// 数据导入撤销（dataio undo）：按每个受影响营业日只查封账。
	ImportUndo Kind = "import_undo"
	// 其他读/预览专用：只查封账、不查锁月；预览不加锁。
	OrderPreview Kind = "order_preview"
)

// gate 是一类写入的两个闸门和锁模式。
type gate struct {
	closing bool // 查营业日封账（closingguard）
	payroll bool // 查结算月锁定（payrollmonth）
	// 锁模式由执行/预览两列在 Guard/Check 选择：这里只声明查哪些闸门，加锁顺序固定：共享封账锁（若 closing）→ 共享锁月锁（若 payroll；补录用排他锁）。
	// 缺省封账锁一律先取（有 closing 时 Guard 才取共享锁）；预览不加任何咨询锁。
	// payrollLock 仅用于区分补录类（CheckoutBackfill、OpenOrderBackfill）的排他锁月锁（与锁月互斥、按纸单月下限）；其余 payroll 均为共享锁月锁。
	payrollLock bool
}

// kinds 是每类写入受哪些闸门约束的唯一声明（带理由的注释见 Kind 常量）。
// 新增入账写入时先在这里登记，再调用 Guard/Check；删除任一闸门或改动组合属于行为变更，需同步表测试与 PR 说明。
var kinds = map[Kind]gate{
	CardPosting:       {closing: true, payroll: true},
	RedPacketSold:     {closing: true, payroll: true},
	RedPacketGift:     {closing: true, payroll: false},
	CheckoutCurrent:   {closing: false, payroll: true},
	CheckoutBackfill:  {closing: false, payroll: true, payrollLock: true},
	OpenOrderCurrent:  {closing: true, payroll: false},
	OpenOrderBackfill: {closing: true, payroll: true, payrollLock: true},
	OrderEdit:         {closing: true, payroll: false},
	PaidStaffEdit:     {closing: true, payroll: true},
	VoidOrder:         {closing: false, payroll: true},
	AftersaleRefund:   {closing: true, payroll: true},
	HistoricalDebt:    {closing: true, payroll: false},
	DebtRepayment:     {closing: true, payroll: false},
	CollectionChange:  {closing: true, payroll: false},
	ImportUndo:        {closing: true, payroll: false},
	OrderPreview:      {closing: true, payroll: false},
}

// gateFor 取一类写入的闸门；未登记的 Kind 直接 panic，避免新调用方悄悄漏闸门。
func gateFor(kind Kind) gate {
	g, ok := kinds[kind]
	if !ok {
		panic("postingguard: 未登记的入账写入类型 " + string(kind))
	}
	return g
}

// SealedThrough 读取门店当前封账到哪一天；从未封账返回 nil。
func SealedThrough(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID) (*time.Time, error) {
	row, err := q.GetStoreSealing(ctx, storeID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !row.SealedThrough.Valid {
		return nil, nil
	}
	day := row.SealedThrough.Time
	return &day, nil
}

// CheckClosing 用一次读到的封账日判断任意营业日的封账闸门（只查封账的 Kind），规则与 Guard/Check 同一份；
// 供列表一次读 SealedThrough 后对每张单的不同营业日做无查询的批量判定（#723 决定 3）。
func CheckClosing(sealed *time.Time, day time.Time) error {
	if sealed != nil && !day.After(*sealed) {
		return ops.Rule("该营业日已封账（" + day.Format(time.DateOnly) + "）")
	}
	return nil
}

// checkClosing 是封账规则（不取锁）：营业日不晚于封账日则拒。
func checkClosing(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, day time.Time) error {
	sealed, err := SealedThrough(ctx, q, storeID)
	if err != nil {
		return err
	}
	return CheckClosing(sealed, day)
}

// checkPayroll 是锁月规则（不取锁）：结算月的锁定记录存在则拒；正式当日入账和预览都用同一条未锁定规则（不查开店月下限）。
func checkPayroll(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, day time.Time) error {
	locked, err := payrollmonth.GetSettlement(ctx, q, storeID, payrollmonth.Of(day))
	if err != nil {
		return err
	}
	if locked != nil {
		return ops.Rule(payrollmonth.Of(day).String() + " 已经锁定，不能再记账，请按新营业日重试")
	}
	return nil
}

// checkPayrollBackfill 是补录按纸单结算月的完整锁月检查：排他锁（由 Guard 取）→ 开店月下限 → 未锁定。
func checkPayrollBackfill(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, day time.Time, action string) error {
	return payrollmonth.CheckWrite(ctx, q, storeID, payrollmonth.Of(day), action)
}

// GuardMonth 是结算月本身写入（底薪、加减项）的闸门：lock=true 时先取锁月排他咨询锁再查未锁定和开店月下限；
// 只读预览 lock=false 只检查不加锁。与营业日入账的 Guard/Check 同属入账闸门，调用方只选是否预览。
func GuardMonth(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, m payrollmonth.Month, action string, lock bool) error {
	if lock {
		if err := q.LockPayroll(ctx, storeID); err != nil {
			return err
		}
	}
	return payrollmonth.CheckWrite(ctx, q, storeID, m, action)
}

// Check 是只读预览用的闸门检查：只按 kinds 表检查封账/锁月，不加任何咨询锁（只读事务不允许加锁）。
func Check(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, day time.Time, kind Kind) error {
	return checkGates(ctx, q, storeID, day, kind)
}

// Guard 是正式写入用的闸门：按 kinds 表的闸门顺序先取咨询锁（封账共享锁 → 锁月共享/排他锁），再复查闸门。
// 全部在调用方当前事务里进行；锁随事务提交/回滚释放。调用方不再自己选择 Check/Guard/GuardPosting 或决定锁序。
func Guard(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, day time.Time, kind Kind) error {
	g := gateFor(kind)
	if g.closing {
		if err := q.LockClosingShared(ctx, storeID); err != nil {
			return err
		}
	}
	if g.payroll {
		if g.payrollLock {
			if err := q.LockPayroll(ctx, storeID); err != nil {
				return err
			}
		} else {
			if err := q.LockPayrollShared(ctx, storeID); err != nil {
				return err
			}
		}
	}
	return checkGates(ctx, q, storeID, day, kind)
}

func checkGates(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, day time.Time, kind Kind) error {
	g := gateFor(kind)
	if g.closing {
		if err := checkClosing(ctx, q, storeID, day); err != nil {
			return err
		}
	}
	if g.payroll {
		if g.payrollLock {
			return checkPayrollBackfill(ctx, q, storeID, day, "补录")
		}
		return checkPayroll(ctx, q, storeID, day)
	}
	return nil
}
