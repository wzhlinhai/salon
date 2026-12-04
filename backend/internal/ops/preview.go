package ops

// PreviewRow 是预览里的一行关键数字，例如「卡余额」「¥300.00 → ¥250.00」。
type PreviewRow struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// Preview 是代码按参数和当前数据算出的草稿预览：Title 是一句话（动作、对象、金额），Rows 逐行列出关键数字，适用时写成「改前 → 改后」。
type Preview struct {
	Title string       `json:"title" doc:"代码按参数和当前数据生成的一句话：做什么、对谁、多少钱"`
	Rows  []PreviewRow `json:"rows" doc:"关键数字，适用时写成「改前 → 改后」"`
}

// NewPreview 生成预览；rows 没有时返回空列表而不是 null。
func NewPreview(title string, rows ...PreviewRow) *Preview {
	if rows == nil {
		rows = []PreviewRow{}
	}
	return &Preview{Title: title, Rows: rows}
}

// Row 生成一行预览。
func Row(label, value string) PreviewRow { return PreviewRow{Label: label, Value: value} }

// Yuan 把两位小数的金额文字写成「¥50.00」；负数写成「-¥50.00」。
func Yuan(amount string) string {
	if len(amount) > 0 && amount[0] == '-' {
		return "-¥" + amount[1:]
	}
	return "¥" + amount
}

// Move 写「改前 → 改后」，两边已是写好的文字。
func Move(before, after string) string { return before + " → " + after }
