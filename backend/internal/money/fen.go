package money

import (
	"math/big"

	"github.com/shopspring/decimal"
)

// Fen 返回金额对应的整数分，用于守恒分摊。
func (a Amount) Fen() int64 { return a.value.Shift(2).IntPart() }

// FromFen 将非负整数分转为单笔金额，越过金额范围时返回错误。
func FromFen(fen int64) (Amount, error) {
	var out Amount
	err := out.Scan(decimal.NewFromInt(fen).Shift(-2).StringFixed(2))
	return out, err
}

// ProrateDown 返回金额按 part 占 whole 的比例分得的部分，向下截到分；whole 为零时返回零。
func (a Amount) ProrateDown(part Amount, whole Total) Amount {
	if whole.Fen() == 0 {
		return Amount{}
	}
	n := new(big.Int).Mul(big.NewInt(a.Fen()), big.NewInt(part.Fen()))
	n.Quo(n, big.NewInt(whole.Fen()))
	out, err := FromFen(n.Int64())
	if err != nil {
		panic("money: prorated share exceeds amount")
	}
	return out
}
