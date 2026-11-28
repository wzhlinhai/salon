package storeai

// 外部测试包用它们断言系统提示的固定开头。
const (
	StoreRunFixedPrompt    = storeRunFixedPrompt
	EmployeeRunFixedPrompt = employeeRunFixedPrompt
)

// AssertSharedPrefixForTest 让外部测试包复用同一个前缀断言。
var AssertSharedPrefixForTest = assertSharedPrefix
