package aiusage

import "time"

// Summarize 让外部测试用指定单价直接跑汇总，不经注册表。
var Summarize = summarize

// NewTurnMeterWithClock 用指定的计时函数建计时器，测试里按需要拨动时间。
func NewTurnMeterWithClock(elapsed func() time.Duration) *TurnMeter {
	return &TurnMeter{elapsed: elapsed}
}
