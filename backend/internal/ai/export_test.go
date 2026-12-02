package ai

import "time"

// SetRecordTimeout 让测试用短期限替换记账超时，返回还原函数。
func SetRecordTimeout(d time.Duration) (restore func()) {
	old := recordTimeout
	recordTimeout = d
	return func() { recordTimeout = old }
}

// SetModelCompactConfig 让测试给模型名加一条压缩参数，返回还原函数。
func SetModelCompactConfig(model string, cfg CompactConfig) (restore func()) {
	old, had := modelCompactConfigs[model]
	modelCompactConfigs[model] = cfg
	return func() {
		if had {
			modelCompactConfigs[model] = old
		} else {
			delete(modelCompactConfigs, model)
		}
	}
}

// SetMCPClock 让测试给 MCP 的列表缓存换时钟。
func SetMCPClock(m *MCP, now func() time.Time) { m.now = now }

// SetMCPTimeouts 让测试给 MCP 换列工具和调工具的期限。
func SetMCPTimeouts(m *MCP, list, call time.Duration) {
	m.listTimeout = list
	m.callTimeout = call
}
