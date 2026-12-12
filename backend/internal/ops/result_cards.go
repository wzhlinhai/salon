package ops

// 结果卡片（工单 #616 第三部分，ADR-0020）：员工对话里这些只读工具调成功后，对话里另显示一张卡片。
// 卡片只带操作名和参数，不带结果：前端用员工本人的权限按同样的参数再取一次，显示真名和卡片上的几项数，
// 和报表页、档案页取的是同一个接口，数字不会和页面对不上；模型拿到的工具结果照旧去标识，回答只做解读。
// 前端认得的操作才显示卡片（admin/app/components/AiResultCard.vue）；登记新的要两处一起加。

// 卡片的种类。
const (
	ResultCardReport       = "report"        // 报表：走势图和合计，点开报表页
	ResultCardCustomer     = "customer"      // 一位顾客：档案小卡，点开档案
	ResultCardCustomerList = "customer_list" // 顾客名单：一行一位，点开档案
)

// ResultCardKinds 是全部卡片种类；ai.ResultCard.Kind 的枚举要和它一致，有测试核对。
var ResultCardKinds = []string{ResultCardReport, ResultCardCustomer, ResultCardCustomerList}

var resultCards = map[string]string{
	"get_business_report": ResultCardReport,
	"get_customer":        ResultCardCustomer,
	"search_customers":    ResultCardCustomerList,
}

// ResultCardOf 返回只读工具在员工对话里出的卡片种类；不出卡片时为空。
func ResultCardOf(name string) string {
	return resultCards[name]
}

// DeclaredResultCards 返回登记了卡片的全部操作名；供覆盖测试核对登记的都是 AI 能调的读操作。
func DeclaredResultCards() []string {
	out := make([]string, 0, len(resultCards))
	for name := range resultCards {
		out = append(out, name)
	}
	return out
}
