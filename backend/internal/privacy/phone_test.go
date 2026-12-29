package privacy

import (
	"reflect"
	"strings"
	"testing"
)

func TestMaskPhone(t *testing.T) {
	for _, tt := range []struct {
		name, phone, want string
	}{
		{"eleven digits", "13812345678", "138****5678"},
		{"spaced", "138 1234 5678", "138****5678"},
		{"dashed", "138-1234-5678", "138****5678"},
		{"whitespace", " 138\t1234\n5678\r", "138****5678"},
		{"too short", "1381234", "*******"},
		{"too long", "138123456789", "************"},
		{"non-digit text", "abc", "abc"},
		{"mixed text", "order 138-1234", "order ***-****"},
		{"already masked", "138****5678", "***********"},
		{"empty", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := MaskPhone(tt.phone); got != tt.want {
				t.Fatalf("MaskPhone(%q) = %q, want %q", tt.phone, got, tt.want)
			}
		})
	}
}

func TestPhoneKey(t *testing.T) {
	for _, tt := range []struct {
		key  string
		want bool
	}{
		{"phone", true},
		{"customer_phone", true},
		{"need_phone", true},
		{"phones", false},
		{"phone_number", false},
		{"telephone", false},
		{"PHONE", false},
		{"", false},
	} {
		if got := PhoneKey(tt.key); got != tt.want {
			t.Errorf("PhoneKey(%q) = %v, want %v", tt.key, got, tt.want)
		}
	}
}

func TestPhoneField(t *testing.T) {
	type input struct {
		Phone           string  `json:"phone"`
		CustomerPhone   *string `json:"customer_phone"`
		NeedPhone       bool    `json:"need_phone"`
		OtherNeedPhone  bool    `json:"other"`
		MobilePhone     string  `json:"contact"`
		PhoneNumber     string  `json:"phone_number"`
		StringPhone     *string `json:"other_phone,string"`
		IgnoredPhone    string  `json:"-"`
		Name            string  `json:"name"`
		unexportedPhone string
	}
	tp := reflect.TypeFor[input]()
	_ = input{}.unexportedPhone
	for _, tt := range []struct {
		name       string
		field      string
		serialised bool
		want       string
	}{
		{"conforming phone", "Phone", true, ""},
		{"conforming suffix", "CustomerPhone", true, ""},
		{"non-string ignored", "NeedPhone", true, ""},
		{"non-string non-conforming key", "OtherNeedPhone", true, ""},
		{"non-conforming key", "MobilePhone", true, `input.MobilePhone has JSON key "contact"`},
		{"non-conforming suffix", "PhoneNumber", true, `input.PhoneNumber has JSON key "phone_number"`},
		{"string option", "StringPhone", true, "uses the JSON string option"},
		{"ignored", "IgnoredPhone", false, ""},
		{"ordinary string", "Name", true, ""},
		{"unexported", "unexportedPhone", false, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			field, ok := tp.FieldByName(tt.field)
			if !ok {
				t.Fatalf("field %s not found", tt.field)
			}
			serialised, err := PhoneField(tp, field)
			if serialised != tt.serialised {
				t.Fatalf("PhoneField(%s) serialised = %v, want %v", tt.field, serialised, tt.serialised)
			}
			if tt.want == "" {
				if err != nil {
					t.Fatalf("PhoneField(%s) err = %v", tt.field, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("PhoneField(%s) err = %v, want containing %q", tt.field, err, tt.want)
			}
		})
	}
}

func TestMaskPhonesInText(t *testing.T) {
	for _, tt := range []struct {
		name, text, want string
	}{
		{"inside a sentence", "客人电话13812345678，约明天", "客人电话138****5678，约明天"},
		{"two numbers", "13812345678 和 13912345678", "138****5678 和 139****5678"},
		{"spaced", "138 1234 5678", "138****5678"},
		{"country prefix hides every digit", "+8613812345678", "+*************"},
		{"inside JSON text", `{"phone":"13812345678","n":2}`, `{"phone":"138****5678","n":2}`},
		{"full-width digits", "电话 １３８００１３８０００ 到店", "电话 138****8000 到店"},
		{"dotted", "138.0013.8000", "138****8000"},
		{"3-8", "138 00138000", "138****8000"},
		{"5-6", "13800 000010", "138****0010"},
		{"4-7", "1380 0000010", "138****0010"},
		{"underscore", "138_0013_8000", "138****8000"},
		{"two separators", "138 0000  0010", "138****0010"},
		{"full-width prefix", "＋８６　１３８　００００　００１０", "+** *** **** ****"},
		{"no phone", "单号 12345，金额 99.5", "单号 12345，金额 99.5"},
		{"uuid tail of eleven digits is left alone", "顾客 019a0000-0000-7000-8000-113800000000 电话 13812345678", "顾客 019a0000-0000-7000-8000-113800000000 电话 138****5678"},
		{"empty", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := MaskPhonesInText(tt.text); got != tt.want {
				t.Fatalf("MaskPhonesInText(%q) = %q, want %q", tt.text, got, tt.want)
			}
		})
	}
}

func TestMaskedPhones(t *testing.T) {
	for _, tt := range []struct {
		name, text, want string
		contains         bool
	}{
		{"ascii masked", "参考 138****5678 客户记录", "参考 [x] 客户记录", true},
		{"fullwidth digits and stars", "联系 １３８＊＊＊＊５６７８ 到店", "联系 [x] 到店", true},
		{"tail number", "手机尾号：8999 预约染发", "[x] 预约染发", true},
		{"fullwidth tail number", "由尾号８９９９触发", "由[x]触发", true},
		{"clean text", "烫发前先测试发质弹性", "烫发前先测试发质弹性", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := ContainsMaskedPhone(tt.text); got != tt.contains {
				t.Fatalf("ContainsMaskedPhone(%q) = %v, want %v", tt.text, got, tt.contains)
			}
			if got := ReplaceMaskedPhones(tt.text, "[x]"); got != tt.want {
				t.Fatalf("ReplaceMaskedPhones(%q) = %q, want %q", tt.text, got, tt.want)
			}
		})
	}
}
