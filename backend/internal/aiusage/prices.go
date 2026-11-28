package aiusage

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// PricesEnv 是模型单价的环境变量名。
const PricesEnv = "AI_MODEL_PRICES"

// priceScale 是单价的小数位：单价按「万分之一元每百万 token」存成整数，花费用整数算，不碰浮点。
const priceScale = 10000

// costScale 是花费整数的单位：token 数乘单价整数得到的是 1e-10 元。
const costScale int64 = 10_000_000_000

// Price 是一个模型每百万 token 的单价，单位是万分之一元。
type Price struct {
	Input       int64
	CachedInput int64
	Output      int64
}

// Prices 是按模型名配的单价；没配的模型没有花费估算。
type Prices map[string]Price

// ParsePrices 解析 AI_MODEL_PRICES：`模型名=输入,缓存命中输入,输出`，多个模型用分号分隔，
// 单价是每百万 token 的元数，最多 4 位小数，例如 `deepseek-flash=1,0.02,2;other=3,0.3,6`。空串表示都没配。
func ParsePrices(spec string) (Prices, error) {
	prices := Prices{}
	for _, entry := range strings.Split(spec, ";") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		cut := strings.LastIndex(entry, "=")
		if cut <= 0 {
			return nil, fmt.Errorf("%s：%q 不是「模型名=输入,缓存命中输入,输出」", PricesEnv, entry)
		}
		name := strings.TrimSpace(entry[:cut])
		parts := strings.Split(entry[cut+1:], ",")
		if name == "" || len(parts) != 3 {
			return nil, fmt.Errorf("%s：%q 需要模型名和三个单价", PricesEnv, entry)
		}
		if _, dup := prices[name]; dup {
			return nil, fmt.Errorf("%s：模型 %q 重复", PricesEnv, name)
		}
		var price Price
		for i, target := range []*int64{&price.Input, &price.CachedInput, &price.Output} {
			value, err := parseYuan(strings.TrimSpace(parts[i]))
			if err != nil {
				return nil, fmt.Errorf("%s：模型 %q 的单价 %q 不合法", PricesEnv, name, parts[i])
			}
			*target = value
		}
		prices[name] = price
	}
	return prices, nil
}

// PricesFromEnv 读取环境变量里的单价。
func PricesFromEnv() (Prices, error) { return ParsePrices(os.Getenv(PricesEnv)) }

// maxYuanPerMillion 是单价上限：每百万 token 一万元。远超任何真实模型的价格，
// 只用来挡配置笔误，并保证 Cost 里 token 数乘单价整数不会溢出 int64。
const maxYuanPerMillion = 10_000

// parseYuan 把「元」的十进制文本（最多 4 位小数）转成万分之一元。
func parseYuan(text string) (int64, error) {
	whole, frac, _ := strings.Cut(text, ".")
	if whole == "" || len(frac) > 4 || strings.HasPrefix(whole, "-") || strings.HasPrefix(whole, "+") {
		return 0, fmt.Errorf("invalid")
	}
	units, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || units > maxYuanPerMillion {
		return 0, fmt.Errorf("invalid")
	}
	fracUnits := int64(0)
	if frac != "" {
		fracUnits, err = strconv.ParseInt(frac+strings.Repeat("0", 4-len(frac)), 10, 64)
		if err != nil || fracUnits < 0 {
			return 0, fmt.Errorf("invalid")
		}
	}
	if value := units*priceScale + fracUnits; value <= maxYuanPerMillion*priceScale {
		return value, nil
	}
	return 0, fmt.Errorf("invalid")
}

// Tokens 是一组调用里已知的 token 合计：Input 含缓存命中的部分。
type Tokens struct {
	Input, Cached, Output int64
}

// Cost 返回模型 model 用掉 u 的估算花费（1e-10 元为单位）；没配单价时 ok 为 false。
// 缓存命中按缓存价，输入里其余部分按输入价。
func (p Prices) Cost(model string, u Tokens) (int64, bool) {
	price, ok := p[model]
	if !ok {
		return 0, false
	}
	cached := min(u.Cached, u.Input)
	return (u.Input-cached)*price.Input + cached*price.CachedInput + u.Output*price.Output, true
}

// FormatYuan 把 1e-10 元为单位的花费四舍五入到 4 位小数的元。
func FormatYuan(cost int64) string {
	units := (cost + costScale/priceScale/2) / (costScale / priceScale)
	return fmt.Sprintf("%d.%04d", units/priceScale, units%priceScale)
}
