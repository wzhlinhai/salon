package money

import (
	"encoding/json"
	"regexp"

	"github.com/danielgtaylor/huma/v2"
	"github.com/shopspring/decimal"
)

const totalPattern = `^(0|[1-9][0-9]*)(\.[0-9]{1,2})?$`

var totalRegexp = regexp.MustCompile(totalPattern)

// Total 是不受单笔金额上限限制的非负累计金额。
type Total struct{ value decimal.Decimal }

// String 返回固定两位小数。
func (a Total) String() string { return a.value.StringFixed(2) }

// MarshalJSON 将数值编码为两位小数的字符串。
func (a Total) MarshalJSON() ([]byte, error) { return json.Marshal(a.String()) }

// UnmarshalJSON 只接受最多两位小数的非负十进制字符串。
func (a *Total) UnmarshalJSON(data []byte) error {
	return a.Scan(json.RawMessage(data))
}

// Schema 将累计金额格式提供给 OpenAPI 和 AI 工具。
func (Total) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: "string", Pattern: totalPattern}
}

// Scan 读取 PostgreSQL 汇总金额的十进制文本，不经过浮点。
func (a *Total) Scan(src any) error { return scanDecimal(&a.value, src, totalRegexp) }

// Cmp 精确比较累计金额和单笔金额，依次返回 -1、0 或 1。
func (a Total) Cmp(b Amount) int { return a.value.Cmp(b.value) }

// AddProduct 将单价乘以非负数量后累加，数量为负时 panic。
func (a Total) AddProduct(price Amount, count int64) Total {
	if count < 0 {
		panic("money: AddProduct count must be nonnegative")
	}
	return Total{value: a.value.Add(price.value.Mul(decimal.NewFromInt(count)))}
}

// Fen 返回累计金额对应的整数分。
func (a Total) Fen() int64 { return a.value.Shift(2).IntPart() }

// Format 返回累计金额的固定两位小数显示文本。
func (a Total) Format() string { return a.value.StringFixed(2) }

// CmpTotal 精确比较两个累计金额，依次返回 -1、0 或 1。
func (a Total) CmpTotal(b Total) int { return a.value.Cmp(b.value) }

// Limit 返回累计金额与单笔上限中较小的金额。
func (a Total) Limit(limit Amount) Amount {
	if a.Cmp(limit) < 0 {
		return Amount(a)
	}
	return limit
}

// AddTotal 精确相加两份不受单笔上限限制的累计金额。
func (a Total) AddTotal(b Total) Total { return Total{value: a.value.Add(b.value)} }

// Deduct 返回累计金额扣减后的金额，扣减超过累计金额时 panic。
func (a Total) Deduct(deduction Amount) Total {
	value := a.value.Sub(deduction.value)
	if value.IsNegative() {
		panic("money: deduction exceeds total")
	}
	return Total{value: value}
}

// DeductTotal 返回累计金额扣减另一份累计金额后的金额，扣减超过累计金额时 panic。
func (a Total) DeductTotal(deduction Total) Total {
	value := a.value.Sub(deduction.value)
	if value.IsNegative() {
		panic("money: deduction exceeds total")
	}
	return Total{value: value}
}

// PercentOf 返回累计金额的整数百分比，四舍五入到分，百分比须在零到一百之间。
func (a Total) PercentOf(percent int) Total {
	return Total{value: percentOf(a.value, percent)}
}

// Split 将累计金额按份数向下均分到分，返回每份金额和余数；份数必须为正。
func (a Total) Split(parts int) (Total, Total) {
	if parts <= 0 {
		panic("money: split parts must be positive")
	}
	share, remainder := a.value.QuoRem(decimal.NewFromInt(int64(parts)), 2)
	return Total{value: share}, Total{value: remainder}
}
