package money

import "testing"

func TestFen(t *testing.T) {
	for _, fen := range []int64{0, 1, 7, 12345, 9999999999} {
		a, err := FromFen(fen)
		if err != nil || a.Fen() != fen {
			t.Fatal(fen, a, err)
		}
	}
	for _, fen := range []int64{-1, 10000000000} {
		if _, err := FromFen(fen); err == nil {
			t.Fatal(fen)
		}
	}
}

func TestProrateDown(t *testing.T) {
	amount := func(fen int64) Amount {
		a, err := FromFen(fen)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	total := func(fen ...int64) Total {
		var sum Total
		for _, f := range fen {
			sum = sum.AddProduct(amount(f), 1)
		}
		return sum
	}
	for _, tc := range []struct {
		amount, part int64
		whole        Total
		want         int64
	}{
		{4800, 18620, total(111147, 18620), 688},
		{100, 200, total(100, 200), 66},
		{3000, 0, total(10000), 0},
		{3000, 10000, total(10000), 3000},
		{9999999999, 9999999999, total(9999999999, 9999999999), 4999999999},
		{100, 0, Total{}, 0},
	} {
		if got := amount(tc.amount).ProrateDown(amount(tc.part), tc.whole); got.Fen() != tc.want {
			t.Fatal(tc, got)
		}
	}
}
