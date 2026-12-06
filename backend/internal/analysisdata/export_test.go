package analysisdata

// SetMaxRows 临时改小单个数据集的行数上限，返回恢复函数；线上常量 MaxRows 不变。
func SetMaxRows(n int) (restore func()) {
	old := maxRows
	maxRows = n
	return func() { maxRows = old }
}
