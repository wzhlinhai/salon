package ai

import "time"

// SetRecordTimeout 让测试用短期限替换记账超时，返回还原函数。
func SetRecordTimeout(d time.Duration) (restore func()) {
	old := recordTimeout
	recordTimeout = d
	return func() { recordTimeout = old }
}
