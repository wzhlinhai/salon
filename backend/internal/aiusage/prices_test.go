package aiusage_test

import (
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/aiusage"
)

func TestParsePricesAndCost(t *testing.T) {
	prices, err := aiusage.ParsePrices("deepseek-flash=1,0.02,2; other=3.5,0.35,7.0001")
	if err != nil {
		t.Fatal(err)
	}
	if len(prices) != 2 || prices["deepseek-flash"] != (aiusage.Price{Input: 10000, CachedInput: 200, Output: 20000}) {
		t.Fatalf("prices = %+v", prices)
	}
	// 100 万输入里 40 万命中缓存、50 万输出：0.6*1 + 0.4*0.02 + 0.5*2 = 1.608 元。
	cost, ok := prices.Cost("deepseek-flash", aiusage.Tokens{Input: 1_000_000, Cached: 400_000, Output: 500_000})
	if !ok || aiusage.FormatYuan(cost) != "1.6080" {
		t.Fatalf("cost = %d %v %s", cost, ok, aiusage.FormatYuan(cost))
	}
	if _, ok := prices.Cost("unpriced", aiusage.Tokens{Input: 1}); ok {
		t.Fatal("a model without a configured price must have no cost")
	}
	if got := aiusage.FormatYuan(0); got != "0.0000" {
		t.Fatalf("zero = %s", got)
	}
}

func TestParsePricesRejectsMalformed(t *testing.T) {
	for _, spec := range []string{"x", "x=1,2", "=1,2,3", "x=1,2,a", "x=1,2,-3", "x=1,2,0.12345", "x=1,2,3;x=1,2,3", "x=10000.0001,1,1", "x=10001,1,1", "x=1,2,99999999999"} {
		if _, err := aiusage.ParsePrices(spec); err == nil || !strings.Contains(err.Error(), aiusage.PricesEnv) {
			t.Fatalf("spec %q: err = %v", spec, err)
		}
	}
	if prices, err := aiusage.ParsePrices(""); err != nil || len(prices) != 0 {
		t.Fatalf("empty spec: %v %v", prices, err)
	}
}

func TestParsePricesCapsUnitPrice(t *testing.T) {
	prices, err := aiusage.ParsePrices("x=10000,0,10000.0000")
	if err != nil || prices["x"].Input != 100_000_000 {
		t.Fatalf("the cap itself must be accepted: %v %v", prices, err)
	}
	if _, err := aiusage.ParsePrices("x=10000.0001,0,0"); err == nil {
		t.Fatal("a price above the cap must be rejected")
	}
}
