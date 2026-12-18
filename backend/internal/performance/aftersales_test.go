package performance

import (
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/money"
)

func mustAmount(t *testing.T, s string) money.Amount {
	t.Helper()
	var a money.Amount
	if err := a.Scan(s); err != nil {
		t.Fatal(err)
	}
	return a
}

// 部分退款、多次部分退款累计到全额、只扣业绩不扣提成、余数归属和封顶都按分计算，不连库。
func TestDeductAftersaleTargetsAndDeltas(t *testing.T) {
	// 实收 100 的订单拆三条项目行 34/33/33，各自 ratio=100 category=100。
	entries := []dbgen.PerformanceEntry{}
	for i, paid := range []string{"34.00", "33.00", "33.00"} {
		a := mustAmount(t, paid)
		entries = append(entries, dbgen.PerformanceEntry{ID: uuid.New(), PaidAmount: a, CommissionPaidAmount: a, Ratio: 100, CategoryRatio: 100, Amount: a, CommissionAmount: a})
		_ = i
	}
	// 第一次退 33 勾扣业绩：每条目标 = floor(原实收×33/100)，合计 34×33=1122 分、33×33=1089 分×2，共 3300 分；逐行向下取整、余数不补分。
	first := make([]int64, len(entries))
	var total int64
	for i, e := range entries {
		paid, amount, cp, ca, err := deductionTargets(e, 3300, 10000)
		if err != nil || paid != amount || cp != amount || ca != amount {
			t.Fatal(i, paid, amount, cp, ca, err)
		}
		first[i] = paid
		total += paid
	}
	if total != 3300 || first[0] != 1122 || first[1] != 1089 || first[2] != 1089 {
		t.Fatalf("first targets = %v total=%d", first, total)
	}
	// 第二次再退 33（累计 66%）：目标按累计 66% 算，减去此前 33% 的部分。
	second := make([]int64, len(entries))
	for i, e := range entries {
		paid, _, _, _, err := deductionTargets(e, 6600, 10000)
		if err != nil {
			t.Fatal(err)
		}
		second[i] = paid
	}
	if second[0] != 2244 || second[1] != 2178 || second[2] != 2178 {
		t.Fatalf("second targets = %v", second)
	}
	// 第三次退剩余 34（累计 100% 全额）：目标 3400/3300/3300，正数总额超过原实收的余分从后往前补或按行向上取整后一致：mulDiv 向下取整后为 3400/3300/3300。
	// 实际全额目标可能因向下取整略小于原实收（34×100% / 33×100% 正好等于原值）；把累计截到 10000 时每条正好等于原业绩（工单要求的「整单退完时每条正好归零」）。
	for i, e := range entries {
		paid, _, _, _, err := deductionTargets(e, 10000, 10000)
		if err != nil || paid != e.PaidAmount.Fen() {
			t.Fatalf("full target %d = %d want %d err=%v", i, paid, e.PaidAmount.Fen(), err)
		}
	}
	// 只扣业绩不扣提成：CommissionPaidAmount=0 的行目标提成份额为 0，实收类仍按比例。
	noComm := mustAmount(t, "34.00")
	e := dbgen.PerformanceEntry{PaidAmount: noComm, CommissionPaidAmount: money.Amount{}, Ratio: 100, CategoryRatio: 100, Amount: noComm, CommissionAmount: money.Amount{}}
	paid, amount, cp, ca, err := deductionTargets(e, 5000, 10000)
	if err != nil || paid != 1700 || amount != 1700 || cp != 0 || ca != 0 {
		t.Fatalf("no commission: %d %d %d %d err=%v", paid, amount, cp, ca, err)
	}
	// 封顶：累计超过实收（如调用方传入更大）截到原业绩；0 实收目标全 0。
	paid, _, _, _, _ = deductionTargets(e, 20000, 10000)
	if paid != 3400 {
		t.Fatalf("capped paid = %d", paid)
	}
	zero := dbgen.PerformanceEntry{PaidAmount: money.Amount{}, CommissionPaidAmount: money.Amount{}, Ratio: 100, CategoryRatio: 100}
	paid, amount, cp, ca, err = deductionTargets(zero, 5000, 10000)
	if err != nil || paid != 0 || amount != 0 || cp != 0 || ca != 0 {
		t.Fatalf("zero entry = %d %d %d %d", paid, amount, cp, ca)
	}
	// 增量：第 2 次从第 1 次已冲回累计到目标；不倒退（目标低于已冲回则 0）；金额不超过实收类、提成金额不超过提成实收类。
	p, a, c, d := deductionDelta(second[0], second[0], second[0], second[0], first[0], first[0], first[0], first[0])
	if p != 1122 || a != 1122 || c != 1122 || d != 1122 {
		t.Fatalf("second delta = %d %d %d %d", p, a, c, d)
	}
	p, a, c, d = deductionDelta(1000, 1000, 1000, 1000, 2000, 2000, 2000, 2000)
	if p != 0 || a != 0 || c != 0 || d != 0 {
		t.Fatalf("negative delta must be zero: %d %d %d %d", p, a, c, d)
	}
	p, a, c, d = deductionDelta(1000, 1000, 1000, 1000, 0, 0, 5000, 5000)
	if p != 1000 || a != 1000 || c != 0 || d != 0 {
		t.Fatalf("commission clamped: %d %d %d %d", p, a, c, d)
	}
	// 比例带余数：33.33 元，33% → floor(3333×33/100)=1099 分，余数不补分。
	x := mustAmount(t, "33.33")
	ex := dbgen.PerformanceEntry{PaidAmount: x, CommissionPaidAmount: x, Ratio: 70, CategoryRatio: 90, Amount: x.PercentOfProduct(70, 90), CommissionAmount: x.PercentOfProduct(70, 90)}
	p, a, c, d, err = deductionTargets(ex, 3300, 10000)
	if err != nil {
		t.Fatal(err)
	}
	// 实收目标 floor(3333×3300/10000)=1099 分 → 金额 = 10.99×70%×90% 四舍五入到分（money.PercentOfProduct 是 Round(2)）。
	wantAmount := mustAmountFromFenTest(1099).PercentOfProduct(70, 90).Fen()
	if p != 1099 || a != wantAmount || c != 1099 || d != wantAmount {
		t.Fatalf("ratio entry = %d %d %d %d want amount %d", p, a, c, d, wantAmount)
	}
	// 分摊余数归属：34/33/33 累计 33.33% 逐行 floor(实收×3333/10000) = 1133/1099/1099，合计 3331 分，余下 2 分不补给任何行。
	var remTotal int64
	for _, paid := range []string{"34.00", "33.00", "33.00"} {
		paidFen, _, _, _, _ := deductionTargets(dbgen.PerformanceEntry{PaidAmount: mustAmount(t, paid), Ratio: 100, CategoryRatio: 100}, 3333, 10000)
		remTotal += paidFen
	}
	if remTotal != 3331 {
		t.Fatalf("remainder allocation changed: sum=%d want 3331 (2 fen floor remainder unallocated)", remTotal)
	}
	// 多次部分累计到全额：40% 部分 + 余下 60% 的增量之和等于全额目标，不重复扣。
	var sum100 int64
	for _, paid := range []string{"34.00", "33.00", "33.00"} {
		e := dbgen.PerformanceEntry{PaidAmount: mustAmount(t, paid), Ratio: 100, CategoryRatio: 100}
		t40, _, _, _, _ := deductionTargets(e, 4000, 10000)
		t100, _, _, _, _ := deductionTargets(e, 10000, 10000)
		p1, a1, cp1, ca1 := deductionDelta(t40, t40, t40, t40, 0, 0, 0, 0)
		p2, a2, cp2, ca2 := deductionDelta(t100, t100, t100, t100, t40, t40, t40, t40)
		if p1 != t40 || a1 != t40 || cp1 != t40 || ca1 != t40 || p2 != t100-t40 || a2 != t100-t40 || cp2 != t100-t40 || ca2 != t100-t40 {
			t.Fatalf("partial deltas for %s: %d/%d/%d/%d + %d/%d/%d/%d", paid, p1, a1, cp1, ca1, p2, a2, cp2, ca2)
		}
		sum100 += p1 + p2
	}
	if sum100 != 10000 {
		t.Fatalf("cumulative to full = %d", sum100)
	}
}

func mustAmountFromFenTest(fen int64) money.Amount {
	a, err := money.FromFen(fen)
	if err != nil {
		panic(err)
	}
	return a
}
