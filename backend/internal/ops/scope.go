package ops

import (
	"bytes"
	"encoding/json"
	"errors"
)

// scopeNotes 是读工具结果里 scope 为 self 时的说明，给模型看，按操作声明的 ScopedBy 权限各一句（默认角色里业绩、预约和顾客的范围可以各不相同）。
// 「当前员工」指正在对话的员工（对话里「你」是模型自己）。固定文字，不含任何顾客姓名或手机号。
// 新增能设本人范围的权限时在这里补一句，没补的 ScopedBy 注册时 panic。
var scopeNotes = map[Permission]string{
	"performance.view": "当前员工的权限只含他本人的业绩、提成和客数，不是全店；回答全店的问题时要说明这一点，不能把这里的数当成全店的数。",
	"booking.manage":   "当前员工的权限只含他本人的预约，不是全店；回答全店的问题时要说明这一点，不能把这里的数当成全店的数。",
	"customer.view":    "当前员工只能看他负责的顾客，结果里涉及顾客的部分只含这些顾客，不是全店；回答全店的问题时要说明这一点。",
}

// ScopeNote 返回权限 p 的本人范围说明；p 不是已声明的范围权限时为空。
func ScopeNote(p Permission) string { return scopeNotes[p] }

// ScopeToolNote 是这类读工具说明末尾固定追加的一句。
const ScopeToolNote = "（当前员工的权限只到本人范围时，结果顶层 scope 为 self，涉及的数据不是全店）"

// toolSummary 是工具定义里的说明：按权限范围收窄结果的读操作多一句 ScopeToolNote。
func (e *entry) toolSummary() string {
	if e.scopedBy != "" {
		return e.summary + ScopeToolNote
	}
	return e.summary
}

// withScope 给读工具结果加范围：声明了 ScopedBy 且调用者在该权限上只有本人范围时，
// 结果顶层最前面加 "scope":"self" 和 "scope_note"；全店范围或没有声明时原样返回，不带 scope 字段，
// 因为结果还可能受参数（员工、日期）限制，写 store 会让模型以为一定是全店。
func (e *entry) withScope(caller Caller, out json.RawMessage) (json.RawMessage, error) {
	if e.scopedBy == "" || caller.Grant(e.scopedBy).Scope != ScopeSelf {
		return out, nil
	}
	body := bytes.TrimSpace(out)
	if len(body) < 2 || body[0] != '{' {
		return nil, errors.New("ops: scoped read result must be a JSON object: " + e.name)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, err
	}
	if _, clash := fields["scope"]; clash {
		return nil, errors.New("ops: scoped read result already has a scope field: " + e.name)
	}
	if _, clash := fields["scope_note"]; clash {
		return nil, errors.New("ops: scoped read result already has a scope_note field: " + e.name)
	}
	note, err := json.Marshal(scopeNotes[e.scopedBy])
	if err != nil {
		return nil, err
	}
	head := `{"scope":"` + string(ScopeSelf) + `","scope_note":` + string(note)
	if len(fields) > 0 {
		head += ","
	}
	return json.RawMessage(head + string(body[1:])), nil
}
