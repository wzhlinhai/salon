// Package money 提供精确到两位小数的金额和百分比。
package money

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/danielgtaylor/huma/v2"
	"github.com/shopspring/decimal"
)

const amountPattern = `^(0|[1-9][0-9]{0,7})(\.[0-9]{1,2})?$`
const percentPattern = `^((0|[1-9][0-9]?)(\.[0-9]{1,2})?|100(\.0{1,2})?)$`

var (
	amountRegexp  = regexp.MustCompile(amountPattern)
	percentRegexp = regexp.MustCompile(percentPattern)
)

// Amount 是精确到分的非负人民币金额，JSON 使用字符串。
type Amount struct{ value decimal.Decimal }

// String 返回固定两位小数。
func (a Amount) String() string { return a.value.StringFixed(2) }

// Format 返回金额的固定两位小数显示文本，供业务层拼提示文字。
func (a Amount) Format() string { return a.value.StringFixed(2) }

// Cmp 精确比较两个金额，依次返回 -1、0 或 1。
func (a Amount) Cmp(b Amount) int { return a.value.Cmp(b.value) }

// MarshalJSON 将数值编码为两位小数的字符串。
func (a Amount) MarshalJSON() ([]byte, error) { return json.Marshal(a.String()) }

// UnmarshalJSON 只接受最多两位小数的非负十进制字符串。
func (a *Amount) UnmarshalJSON(data []byte) error {
	return a.Scan(json.RawMessage(data))
}

// Schema 将金额格式提供给 OpenAPI 和 AI 工具。
func (Amount) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: "string", Pattern: amountPattern}
}

// Value 将精确十进制文本交给数据库驱动。
func (a Amount) Value() (driver.Value, error) { return a.String(), nil }

// Scan 读取 PostgreSQL NUMERIC 的十进制文本，不经过浮点。
func (a *Amount) Scan(src any) error {
	return scanDecimal(&a.value, src, amountRegexp)
}

// Percent 是零到一百之间的百分比，JSON 使用字符串。
type Percent struct{ value decimal.Decimal }

// String 返回固定两位小数。
func (a Percent) String() string { return a.value.StringFixed(2) }

// Format 是展示用的文本；比较和运算用 money 方法。
func (a Percent) Format() string { return a.value.StringFixed(2) }

// MarshalJSON 将数值编码为两位小数的字符串。
func (a Percent) MarshalJSON() ([]byte, error) { return json.Marshal(a.String()) }

// UnmarshalJSON 只接受最多两位小数的非负十进制字符串。
func (a *Percent) UnmarshalJSON(data []byte) error {
	return a.Scan(json.RawMessage(data))
}

// Schema 将百分比格式提供给 OpenAPI 和 AI 工具。
func (Percent) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: "string", Pattern: percentPattern}
}

// Value 将精确十进制文本交给数据库驱动。
func (a Percent) Value() (driver.Value, error) { return a.String(), nil }

// Scan 读取 PostgreSQL NUMERIC 的十进制文本，不经过浮点。
func (a *Percent) Scan(src any) error {
	return scanDecimal(&a.value, src, percentRegexp)
}

func scanDecimal(value *decimal.Decimal, src any, pattern *regexp.Regexp) error {
	var s string
	switch v := src.(type) {
	case json.RawMessage:
		if err := json.Unmarshal(v, &s); err != nil {
			return err
		}
	case string:
		s = v
	case []byte:
		s = string(v)
	default:
		return fmt.Errorf("不能将 %T 读取为十进制数值", src)
	}
	if !pattern.MatchString(s) {
		return fmt.Errorf("无效的十进制数值: %q", s)
	}
	d, err := decimal.NewFromString(s)
	if err != nil {
		return err
	}
	*value = d
	return nil
}

// Add 精确相加，超过金额上限 99999999.99 时返回错误。
func (a Amount) Add(b Amount) (Amount, error) {
	var out Amount
	err := out.Scan(a.value.Add(b.value).StringFixed(2))
	return out, err
}

// WholeDiv 返回金额除以正整数 n 后向下取整的结果，n 非正时 panic。
func (a Amount) WholeDiv(n int64) int64 {
	if n <= 0 {
		panic("money: WholeDiv divisor must be positive")
	}
	quotient, _ := a.value.QuoRem(decimal.NewFromInt(n), 0)
	return quotient.IntPart()
}

// Share 返回金额按百分比分得的份额，四舍五入到分（恰好半分时远离零）。
func (a Amount) Share(percent Percent) Amount {
	return Amount{value: a.value.Mul(percent.value).Div(decimal.NewFromInt(100)).Round(2)}
}

// Discount 返回按折扣率收取并四舍五入到分后减免的金额。
func (a Amount) Discount(percent Percent) Amount {
	return Amount{value: a.value.Sub(a.Share(percent).value)}
}

// IsDiscount 判断折扣率是否大于零且小于一百。
func (a Percent) IsDiscount() bool {
	return a.value.IsPositive() && a.value.LessThan(decimal.NewFromInt(100))
}

// PercentOf 返回金额的整数百分比，四舍五入到分，百分比须在零到一百之间。
func (a Amount) PercentOf(percent int) Amount {
	return Amount{value: percentOf(a.value, percent)}
}

// PercentOfProduct 返回金额依次乘两个百分比后除以 10000、四舍五入到分的金额；两个百分比须在零到一百之间。
func (a Amount) PercentOfProduct(first, second int) Amount {
	if first < 0 || first > 100 || second < 0 || second > 100 {
		panic("money: percents must be between 0 and 100")
	}
	return Amount{value: a.value.Mul(decimal.NewFromInt(int64(first))).Mul(decimal.NewFromInt(int64(second))).Div(decimal.NewFromInt(10000)).Round(2)}
}

func percentOf(value decimal.Decimal, percent int) decimal.Decimal {
	if percent < 0 || percent > 100 {
		panic("money: percent must be between 0 and 100")
	}
	return value.Mul(decimal.NewFromInt(int64(percent))).Div(decimal.NewFromInt(100)).Round(2)
}
