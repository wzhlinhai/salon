package ops

import (
	"strconv"
	"strings"

	"github.com/google/uuid"
)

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

// YuanFormatter 是能格式化为两位小数金额文字的值（如 money.Amount、money.Total）。
type YuanFormatter interface{ Format() string }

// YuanOf 把金额值写成「¥50.00」或「-¥50.00」。
func YuanOf(v YuanFormatter) string { return Yuan(v.Format()) }

// SignedYuan 把有正负的金额写成「+¥50.00」「-¥50.00」。
func SignedYuan(amount string) string {
	if amount != "" && amount[0] == '-' {
		return Yuan(amount)
	}
	return "+" + Yuan(amount)
}

// Move 写「改前 → 改后」，两边已是写好的文字。
func Move(before, after string) string { return before + " → " + after }

// MoveYuan 把改前、改后两个金额写成「¥100.00 → ¥80.00」。
func MoveYuan(before, after YuanFormatter) string { return Move(YuanOf(before), YuanOf(after)) }

// RowMove 生成「改前 → 改后」的一行预览。
func RowMove(label, before, after string) PreviewRow { return Row(label, Move(before, after)) }

// RowMoveYuan 生成金额「改前 → 改后」的一行预览。
func RowMoveYuan(label string, before, after YuanFormatter) PreviewRow {
	return Row(label, MoveYuan(before, after))
}

// CountMove 把整数计数写成「1 条 → 3 条」。
func CountMove(before, after int, unit string) string {
	return Move(strconv.Itoa(before)+" "+unit, strconv.Itoa(after)+" "+unit)
}

// DateText 返回日期指针指向的文字，为空时返回 fallback。
func DateText(d *string, fallback string) string {
	if d == nil {
		return fallback
	}
	return *d
}

// StaffLabel 返回员工编号对应的预览姓名：空指针写「空」，找不到写「员工」。
func StaffLabel(names map[uuid.UUID]string, id *uuid.UUID) string {
	if id == nil {
		return "空"
	}
	if name, ok := names[*id]; ok && name != "" {
		return name
	}
	return "员工"
}

// JoinNames 用顿号连接一组名称。
func JoinNames(names []string) string { return strings.Join(names, "、") }
