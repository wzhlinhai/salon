package ops

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// RepairJSONSyntax 仅对非合法 JSON 的工具参数做无歧义的语法清理（去掉 UTF-8 BOM、首尾空白、外层单段 Markdown 代码块围栏，
// 以及字符串字面量之外紧贴 } 或 ] 的尾逗号）；本来合法或清理后仍不合法的原样返回，绝不猜测或改写任何字段值。
func RepairJSONSyntax(raw []byte) []byte {
	if len(raw) == 0 || json.Valid(raw) {
		return raw
	}
	candidate := bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
	candidate = bytes.TrimSpace(candidate)
	if len(candidate) == 0 {
		return raw
	}
	candidate = stripMarkdownJSONFence(candidate)
	candidate = stripTrailingCommas(candidate)
	if !json.Valid(candidate) {
		return raw
	}
	return candidate
}

func stripMarkdownJSONFence(b []byte) []byte {
	if !bytes.HasPrefix(b, []byte("```")) {
		return b
	}
	nl := bytes.IndexByte(b, '\n')
	if nl < 0 {
		return b
	}
	header := bytes.TrimSpace(b[3:nl])
	if len(header) > 0 && !bytes.EqualFold(header, []byte("json")) {
		return b
	}
	body := b[nl+1:]
	if !bytes.HasSuffix(body, []byte("```")) {
		return b
	}
	inner := bytes.TrimSpace(body[:len(body)-3])
	if len(inner) == 0 {
		return b
	}
	return inner
}

// stripTrailingCommas 仅移除 JSON 字符串字面量之外、紧邻 } 或 ] 前的尾逗号，不触碰任何字符串内容。
func stripTrailingCommas(b []byte) []byte {
	out := make([]byte, 0, len(b))
	inString := false
	escaped := false
	for i := 0; i < len(b); i++ {
		c := b[i]
		if inString {
			out = append(out, c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			out = append(out, c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(b) && (b[j] == ' ' || b[j] == '\t' || b[j] == '\r' || b[j] == '\n') {
				j++
			}
			if j < len(b) && (b[j] == '}' || b[j] == ']') {
				continue
			}
		}
		out = append(out, c)
	}
	return out
}

// protectedFieldTokens 是绝对红线字段词根：涉及金额/费率、卡号/券码、顾客/员工/手机号或业务主键的字段一律禁止任何自动规整或类型转换。
var protectedFieldTokens = map[string]bool{
	// 金额与财务字段
	"price": true, "amount": true, "balance": true, "discount": true, "fee": true, "cost": true,
	"principal": true, "bonus": true, "total": true, "subtotal": true, "paid": true, "pay": true,
	"payment": true, "payments": true, "refund": true, "debt": true, "salary": true, "wage": true,
	"commission": true, "tip": true, "yuan": true, "fen": true, "money": true, "cash": true,
	"revenue": true, "income": true, "expense": true, "charge": true, "deduct": true,
	"credit": true, "debit": true, "gross": true, "net": true, "rate": true, "ratio": true,
	"percent": true, "cap": true, "threshold": true,
	// 卡号、券码与红包
	"card": true, "cards": true, "coupon": true, "coupons": true, "voucher": true, "packet": true,
	// 顾客、人员与联系方式
	"customer": true, "customers": true, "phone": true, "mobile": true, "tel": true,
	"staff": true, "member": true, "openid": true, "unionid": true, "account": true, "password": true,
	// 业务主键与外部编号
	"id": true, "ids": true, "no": true, "nos": true, "number": true, "numbers": true,
	"code": true, "codes": true, "ref": true, "refs": true, "key": true, "token": true,
}

// isProtectedField 判断字段是否命中红线（业务主键、金额、卡号、顾客编号、UUID 或带正则模式约束），命中时禁止做任何值规整。
func isProtectedField(name string, schema map[string]any) bool {
	if schema != nil {
		if format, _ := schema["format"].(string); format == "uuid" {
			return true
		}
		if pattern, _ := schema["pattern"].(string); pattern != "" {
			return true
		}
	}
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	if protectedFieldTokens[lower] {
		return true
	}
	for _, tok := range strings.Split(lower, "_") {
		if protectedFieldTokens[tok] {
			return true
		}
	}
	return false
}

// repairToolArgs 在严格 schema 校验前对 AI 工具参数做安全白名单格式自愈：
// 1) 无歧义 JSON 语法清理（BOM/空白/外层 json 代码块/尾逗号）；
// 2) 仅对非红线字段做白名单标量规整（字符串 "true"/"false" → boolean、纯十进制整数串 → integer、enum 枚举首尾空白、严格合法 date/date-time 首尾空白）。
// 任何金额、卡号、顾客编号或业务主键字段绝不触碰，畸形值原样交由严格校验拒绝。
func (r *Registry) repairToolArgs(e *entry, args json.RawMessage) json.RawMessage {
	repairedSyntax := RepairJSONSyntax(args)
	if !json.Valid(repairedSyntax) {
		return args
	}
	dec := json.NewDecoder(bytes.NewReader(repairedSyntax))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return repairedSyntax
	}
	obj, ok := doc.(map[string]any)
	if !ok {
		return repairedSyntax
	}
	schema := r.toolSchema(e)
	changed := repairObject(obj, schema)
	if !changed {
		return repairedSyntax
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(obj); err != nil {
		return repairedSyntax
	}
	return json.RawMessage(bytes.TrimSuffix(buf.Bytes(), []byte("\n")))
}

func repairObject(obj map[string]any, schema map[string]any) bool {
	if schema == nil {
		return false
	}
	props, _ := schema["properties"].(map[string]any)
	if len(props) == 0 {
		return false
	}
	changed := false
	for k, v := range obj {
		propSchema, ok := props[k].(map[string]any)
		if !ok || v == nil {
			continue
		}
		if nv, ok := repairValue(k, v, propSchema); ok {
			obj[k] = nv
			changed = true
		}
	}
	return changed
}

func repairValue(field string, v any, schema map[string]any) (any, bool) {
	if isProtectedField(field, schema) {
		return v, false
	}
	typ, _ := schema["type"].(string)
	switch typ {
	case "object":
		m, ok := v.(map[string]any)
		if !ok {
			return v, false
		}
		if repairObject(m, schema) {
			return m, true
		}
		return v, false
	case "array":
		arr, ok := v.([]any)
		if !ok {
			return v, false
		}
		itemSchema, _ := schema["items"].(map[string]any)
		if itemSchema == nil {
			return v, false
		}
		changed := false
		for i, elem := range arr {
			if elem == nil {
				continue
			}
			if ne, ok := repairValue(field, elem, itemSchema); ok {
				arr[i] = ne
				changed = true
			}
		}
		return arr, changed
	case "boolean":
		s, ok := v.(string)
		if !ok {
			return v, false
		}
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "true":
			return true, true
		case "false":
			return false, true
		default:
			return v, false
		}
	case "integer":
		s, ok := v.(string)
		if !ok {
			return v, false
		}
		trimmed := strings.TrimSpace(s)
		if !isStrictBase10Integer(trimmed) {
			return v, false
		}
		if _, err := strconv.ParseInt(trimmed, 10, 64); err != nil {
			return v, false
		}
		return json.Number(trimmed), true
	case "string":
		s, ok := v.(string)
		if !ok {
			return v, false
		}
		trimmed := strings.TrimSpace(s)
		if trimmed == s {
			return v, false
		}
		if enumVals, ok := schema["enum"].([]any); ok && len(enumVals) > 0 {
			for _, ev := range enumVals {
				if es, ok := ev.(string); ok && es == trimmed {
					return trimmed, true
				}
			}
			return v, false
		}
		switch format, _ := schema["format"].(string); format {
		case "date":
			if _, err := time.Parse(time.DateOnly, trimmed); err == nil {
				return trimmed, true
			}
		case "date-time":
			if _, err := time.Parse(time.RFC3339, trimmed); err == nil {
				return trimmed, true
			}
		}
		return v, false
	default:
		return v, false
	}
}

// isStrictBase10Integer 只接受无前导零、无正号、无小数点或单位的纯十进制整数（如 "0"、"20"、"-5"）。
func isStrictBase10Integer(s string) bool {
	if s == "" {
		return false
	}
	start := 0
	if s[0] == '-' {
		if len(s) == 1 {
			return false
		}
		start = 1
	}
	if s[start] == '0' && len(s)-start > 1 {
		return false
	}
	for i := start; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
