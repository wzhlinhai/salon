// Package privacy 提供返回业务数据时共用的隐私处理。
package privacy

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"unicode/utf8"
)

// phonePattern 匹配规范化后的手机号：11 位连写，或 3-4-4、3-8、5-6、4-7 分组，组间 1 到 2 个分隔符，可带 +86/0086 前缀。
// 取舍同产品对完整手机号的定义：11 位、以 1[3-9] 开头的数字串一律当手机号，宁可误杀。
var phonePattern = regexp.MustCompile(`(?:(?:\+?86|0086)[ \-._]{0,2})?(?:1[3-9][0-9]{9}` +
	`|1[3-9][0-9][ \-._]{1,2}[0-9]{4}[ \-._]{1,2}[0-9]{4}` +
	`|1[3-9][0-9][ \-._]{1,2}[0-9]{8}` +
	`|1[3-9][0-9]{3}[ \-._]{1,2}[0-9]{6}` +
	`|1[3-9][0-9]{2}[ \-._]{1,2}[0-9]{7})`)

// MobilePhone 保留给需要直接匹配规范化 ASCII 文本的调用方；自由文本请用 ContainsPhone、ReplacePhones 或 MaskPhonesInText，
// 它们会先处理全角数字、全角分隔符和 UUID。
var MobilePhone = phonePattern

// MaskedPhonePattern 匹配规范化后的打码手机号（138****5678，全角半角星号都算）及手机尾号写法（尾号 5678 / 后四位 5678）。
var MaskedPhonePattern = regexp.MustCompile(`1[3-9][0-9][*＊]{4}[0-9]{4}|(?:手机)?(?:尾号|后四位)\s*[:：]?\s*[0-9]{4}`)

// uuidText 匹配标准 UUID 文本（8-4-4-4-12 十六进制，大小写都算）。编号末段 12 位可能含 11 位连续数字，不能当手机号打码。
var uuidText = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// phoneSpan 是原文里一处手机号命中的字节范围，以及规范化后的手机号。
type phoneSpan struct {
	start, end int
	text       string
}

// phoneSpans 找出文字里的全部完整手机号：先把全角数字/分隔符换成半角，跳过标准 UUID，且不把夹在更长数字串里的 11 位数字当手机号。
func phoneSpans(text string) []phoneSpan {
	normalized, positions := normalizePhoneText(text)
	normalized = uuidText.ReplaceAllStringFunc(normalized, func(match string) string {
		return strings.Repeat("_", len(match))
	})
	var out []phoneSpan
	for _, loc := range phonePattern.FindAllStringIndex(normalized, -1) {
		if loc[0] > 0 && isASCIIDigit(normalized[loc[0]-1]) {
			continue
		}
		if loc[1] < len(normalized) && isASCIIDigit(normalized[loc[1]]) {
			continue
		}
		out = append(out, phoneSpan{
			start: positions[loc[0]].start,
			end:   positions[loc[1]-1].end,
			text:  normalized[loc[0]:loc[1]],
		})
	}
	return out
}

type sourceSpan struct{ start, end int }

// normalizePhoneText 把全角数字和常见全角分隔符换成半角，并记录规范化文本每个字节对应原文的范围，供按原文位置替换。
func normalizePhoneText(text string) (string, []sourceSpan) {
	var out strings.Builder
	out.Grow(len(text))
	positions := make([]sourceSpan, 0, len(text))
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		normalized := normalizePhoneRune(r)
		encoded := string(normalized)
		out.WriteString(encoded)
		for range len(encoded) {
			positions = append(positions, sourceSpan{start: i, end: i + size})
		}
		i += size
	}
	return out.String(), positions
}

func normalizePhoneRune(r rune) rune {
	switch {
	case r >= '０' && r <= '９':
		return r - '０' + '0'
	case r == '＋':
		return '+'
	case r == '－' || r == '—' || r == '‐':
		return '-'
	case r == '．':
		return '.'
	case r == '　':
		return ' '
	case r == '＿':
		return '_'
	default:
		return r
	}
}

func isASCIIDigit(b byte) bool { return b >= '0' && b <= '9' }

// ContainsPhone 报告自由文字里有没有完整手机号（含全角数字、点/下划线/多空格分隔和 3-8/5-6/4-7 分组）。
func ContainsPhone(text string) bool { return len(phoneSpans(text)) > 0 }

// maskedPhoneSpans 找出自由文字里的打码手机号与手机尾号（先规范化全角数字和空格，再按原文字节位置返回）。
func maskedPhoneSpans(text string) []sourceSpan {
	normalized, positions := normalizePhoneText(text)
	locs := MaskedPhonePattern.FindAllStringIndex(normalized, -1)
	if len(locs) == 0 {
		return nil
	}
	out := make([]sourceSpan, 0, len(locs))
	for _, loc := range locs {
		out = append(out, sourceSpan{
			start: positions[loc[0]].start,
			end:   positions[loc[1]-1].end,
		})
	}
	return out
}

// ContainsMaskedPhone 报告自由文字里有没有打码手机号或手机尾号（含全角数字和全角星号）。
func ContainsMaskedPhone(text string) bool { return len(maskedPhoneSpans(text)) > 0 }

// ReplaceMaskedPhones 把自由文字里的打码手机号和手机尾号替换为 replacement（含全角数字和全角星号）。
func ReplaceMaskedPhones(text, replacement string) string {
	spans := maskedPhoneSpans(text)
	if len(spans) == 0 {
		return text
	}
	var out strings.Builder
	last := 0
	for _, span := range spans {
		out.WriteString(text[last:span.start])
		out.WriteString(replacement)
		last = span.end
	}
	out.WriteString(text[last:])
	return out.String()
}

// ReplacePhones 把自由文字里识别到的每个完整手机号换成 replacement；标准 UUID 原样保留。
func ReplacePhones(text, replacement string) string {
	spans := phoneSpans(text)
	if len(spans) == 0 {
		return text
	}
	var out strings.Builder
	last := 0
	for _, span := range spans {
		out.WriteString(text[last:span.start])
		out.WriteString(replacement)
		last = span.end
	}
	out.WriteString(text[last:])
	return out.String()
}

// MaskPhonesInText 把自由文字里识别到的每个手机号按 MaskPhone 打码，其余文字原样保留；标准 UUID 文本整段跳过，编号不会被打坏。
func MaskPhonesInText(text string) string {
	spans := phoneSpans(text)
	if len(spans) == 0 {
		return text
	}
	var out strings.Builder
	last := 0
	for _, span := range spans {
		out.WriteString(text[last:span.start])
		out.WriteString(MaskPhone(span.text))
		last = span.end
	}
	out.WriteString(text[last:])
	return out.String()
}

// PhoneMasker 返回自由文字里的手机号遮掩函数：allowFullPhone 为真时原样返回，否则用 MaskPhonesInText 打码。
func PhoneMasker(allowFullPhone bool) func(string) string {
	if allowFullPhone {
		return func(text string) string { return text }
	}
	return MaskPhonesInText
}

// MaskName 保留姓名第一个字，其余每个字替换为 *；空姓名返回空串。
func MaskName(name string) string {
	name = strings.TrimSpace(name)
	runes := []rune(name)
	if len(runes) == 0 {
		return ""
	}
	return string(runes[0]) + strings.Repeat("*", len(runes)-1)
}

// MaskPhone 先按 normalizePhone 的规则去掉空白和短横线；得到十一位数字时保留前三位和后四位，
// 否则把输入中的每个 ASCII 数字替换为 *。
func MaskPhone(phone string) string {
	normalized := strings.Map(normalizePhoneRune, phone)
	cleaned := strings.Map(func(r rune) rune {
		switch r {
		case '-', ' ', '\t', '\n', '\r', '.', '_':
			return -1
		}
		return r
	}, normalized)
	if len(cleaned) == 11 {
		digits := true
		for _, r := range cleaned {
			if r < '0' || r > '9' {
				digits = false
				break
			}
		}
		if digits {
			return cleaned[:3] + "****" + cleaned[7:]
		}
	}
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' || r >= '０' && r <= '９' {
			return '*'
		}
		return r
	}, phone)
}

// PhoneKey 报告 JSON 键名是否承载手机号：键名为 phone 或以 _phone 结尾。
func PhoneKey(key string) bool {
	return key == "phone" || strings.HasSuffix(key, "_phone")
}

// PhoneKeyword 报告键名是否像手机号字段名；供无法读取字段名的动态键使用。
func PhoneKeyword(key string) bool {
	return strings.Contains(strings.ToLower(key), "phone")
}

// PhoneField 判断结构体字段是否参与序列化，并检查其中的手机号字段。
// 返回 false 表示字段不会进入日志或草稿，调用者不应检查也不应递归。
func PhoneField(t reflect.Type, field reflect.StructField) (bool, error) {
	fieldType := field.Type
	if fieldType.Kind() == reflect.Pointer {
		fieldType = fieldType.Elem()
	}
	if !field.IsExported() && (!field.Anonymous || fieldType.Kind() != reflect.Struct) {
		return false, nil
	}
	tag := field.Tag.Get("json")
	if tag == "-" {
		return false, nil
	}
	key, options, _ := strings.Cut(tag, ",")
	if key == "" {
		key = field.Name
	}
	if !PhoneKeyword(field.Name) || fieldType.Kind() != reflect.String {
		return true, nil
	}
	if !PhoneKey(key) {
		return true, fmt.Errorf("privacy: field %s.%s has JSON key %q; phone numbers must use the key \"phone\" or a key ending in \"_phone\" so they can be masked", t.Name(), field.Name, key)
	}
	if strings.Contains(","+options+",", ",string,") {
		return true, fmt.Errorf("privacy: field %s.%s has JSON key %q and uses the JSON string option; quoted phone numbers cannot be masked", t.Name(), field.Name, key)
	}
	return true, nil
}
