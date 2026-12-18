package performance

import "github.com/wzhlinhai/salon/backend/internal/settings"

type paymentMethod struct {
	name, ratioKey, group string
}

// MethodsInGroup 返回业绩分组表里属于分组 group（"cash"/"card"）的收款方式名单，供报表按分组统计，不在查询或售后里另写一份名单。
func MethodsInGroup(group string) []string {
	out := make([]string, 0, len(paymentMethods))
	for _, m := range paymentMethods {
		if m.group == group {
			out = append(out, m.name)
		}
	}
	return out
}

// 非 count 组按表序参与项目分配和补分；count 组只用于耗卡业绩。
var paymentMethods = []paymentMethod{
	{"cash", settings.KeyPerformanceRatioCash, "cash"},
	{"unionpay", settings.KeyPerformanceRatioUnionpay, "cash"},
	{"wechat", settings.KeyPerformanceRatioWechat, "cash"},
	{"alipay", settings.KeyPerformanceRatioAlipay, "cash"},
	{"groupbuy", settings.KeyPerformanceRatioGroupbuy, ""},
	{"debt", settings.KeyPerformanceRatioDebt, "cash"},
	{"red_packet", settings.KeyPerformanceRatioRedPacket, ""},
	{"card_principal", settings.KeyPerformanceRatioCardPrincipal, "card"},
	{"card_bonus", settings.KeyPerformanceRatioCardBonus, "card"},
	{"count_paid", settings.KeyPerformanceRatioCountPaid, "count"},
	{"count_gift", settings.KeyPerformanceRatioCountGift, "count"},
}

func allocationMethods() []string {
	out := make([]string, 0, len(paymentMethods))
	for _, m := range paymentMethods {
		if m.group != "count" {
			out = append(out, m.name)
		}
	}
	return out
}
