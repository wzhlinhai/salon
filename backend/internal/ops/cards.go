package ops

// 结果卡片（工单 #616 第三部分，ADR-0020）：员工对话里这些只读工具调成功后，对话里另显示一张卡片。
// 卡片只带操作名和参数，不带结果：前端用员工本人的权限按同样的参数再取一次，显示真名和全部数字，
// 和报表页、档案页取的是同一个接口，数字不会和页面对不上；模型拿到的工具结果照旧去标识，回答只做解读。
// 前端认得的操作才显示卡片（admin/app/components/AiResultCard.vue）；登记新的要两处一起加。

// 卡片的种类。
const (
	CardReport       = "report"        // 报表：走势图和合计，点开报表页
	CardCustomer     = "customer"      // 一位顾客：档案小卡，点开档案
	CardCustomerList = "customer_list" // 顾客名单：一行一位，点开档案
)

// CardKinds 是全部卡片种类；ai.ResultCard.Kind 的枚举要和它一致，有测试核对。
var CardKinds = []string{CardReport, CardCustomer, CardCustomerList}

var cards = map[string]string{
	"get_business_report": CardReport,
	"get_customer":        CardCustomer,
	"search_customers":    CardCustomerList,
}

// CardOf 返回只读工具在员工对话里出的卡片种类；不出卡片时为空。
func CardOf(name string) string {
	return cards[name]
}

// DeclaredCards 返回登记了卡片的全部操作名；供覆盖测试核对登记的都是 AI 能调的读操作。
func DeclaredCards() []string {
	out := make([]string, 0, len(cards))
	for name := range cards {
		out = append(out, name)
	}
	return out
}
