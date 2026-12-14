package drafts

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// customerResult 是 create_customer 真实结果的形状：顶层 customer 对象，手机号等值只能出现在值里。
const customerResult = `{"customer":{"id":"7f1c0000-0000-4000-8000-000000000001","name":"李小姐","phone":"13900001111","tags":["新客"],"cards":[{"id":"card-1"}],"balance":null,"vip":false},"duplicate":false}`

func resolveError(t *testing.T, ref string, results ...string) string {
	t.Helper()
	decoded := make([]any, len(results))
	for i, raw := range results {
		v, err := decodeJSON([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		decoded[i] = v
	}
	_, err := resolveParams(len(results)+1, json.RawMessage(fmt.Sprintf(`{"customer_id":%q}`, ref)), decoded)
	var tool *ops.ToolError
	if !errors.As(err, &tool) {
		t.Fatalf("resolveParams(%s) err = %v, want ToolError", ref, err)
	}
	return strings.Join(tool.Messages, "；")
}

func TestResolveRefHintListsPathsNotValues(t *testing.T) {
	msg := resolveError(t, "$1.id", customerResult)
	for _, want := range []string{
		"引用 $1.id 在第 1 步的结果里取不到值；第 1 步的结果里能引用的有：",
		"$1.customer.id", "$1.customer.name", "$1.customer.phone", "$1.customer.tags.0", "$1.customer.vip", "$1.duplicate",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("hint missing %q: %s", want, msg)
		}
	}
	for _, leak := range []string{"13900001111", "李小姐", "7f1c0000", "新客", "card-1", "cards"} {
		if strings.Contains(msg, leak) {
			t.Fatalf("hint leaks value %q: %s", leak, msg)
		}
	}
	// null 取不到值，不会是可引用的路径。
	if strings.Contains(msg, "balance") {
		t.Fatalf("hint lists a null leaf: %s", msg)
	}
	// 按路径排序。
	if strings.Index(msg, "$1.customer.id") > strings.Index(msg, "$1.customer.name") || strings.Index(msg, "$1.customer.vip") > strings.Index(msg, "$1.duplicate") {
		t.Fatalf("hint not sorted: %s", msg)
	}
	if strings.HasSuffix(msg, " 等") {
		t.Fatalf("short hint must not end with 等: %s", msg)
	}
}

func TestResolveRefHintNamesTheReferencedStep(t *testing.T) {
	msg := resolveError(t, "$2.nope", `{"first":"a"}`, `{"second":"b"}`)
	if !strings.Contains(msg, "第 2 步的结果里能引用的有：$2.second") || strings.Contains(msg, "$1.first") {
		t.Fatalf("hint = %s", msg)
	}
}

func TestResolveRefHintCapsPathCount(t *testing.T) {
	fields := make([]string, 40)
	for i := range fields {
		fields[i] = fmt.Sprintf(`"f%02d":"v"`, i)
	}
	msg := resolveError(t, "$1.id", "{"+strings.Join(fields, ",")+"}")
	if got := strings.Count(msg, "$1.f"); got != maxHintPaths {
		t.Fatalf("listed %d paths, want %d: %s", got, maxHintPaths, msg)
	}
	if !strings.Contains(msg, "$1.f29 等") || strings.Contains(msg, "$1.f30") || !strings.HasSuffix(msg, " 等") {
		t.Fatalf("hint = %s", msg)
	}
}

func TestResolveRefHintCapsDepth(t *testing.T) {
	// 路径最多 3 段：第 3 段的叶子列出，第 4 段的不列。
	msg := resolveError(t, "$1.id", `{"a":{"b":{"c":"x","d":{"e":"deep"}},"f":"y"}}`)
	if !strings.Contains(msg, "$1.a.b.c") || !strings.Contains(msg, "$1.a.f") || strings.Contains(msg, "$1.a.b.d") {
		t.Fatalf("hint = %s", msg)
	}
}

func TestResolveRefHintExpandsOnlyFirstArrayElement(t *testing.T) {
	msg := resolveError(t, "$1.id", `{"items":[{"id":"a"},{"id":"b","extra":"c"}]}`)
	if !strings.Contains(msg, "$1.items.0.id") || strings.Contains(msg, "$1.items.1") || strings.Contains(msg, "extra") {
		t.Fatalf("hint = %s", msg)
	}
}

func TestResolveRefHintOmittedWithoutLeaves(t *testing.T) {
	msg := resolveError(t, "$1.id", `{"items":[],"x":null}`)
	if msg != "引用 $1.id 在第 1 步的结果里取不到值" {
		t.Fatalf("msg = %s", msg)
	}
}

func TestResolveRefOutOfRangeMessageUnchanged(t *testing.T) {
	msg := resolveError(t, "$2.id", customerResult)
	if msg != "引用 $2.id 不对：第 2 步只能引用前面的步" {
		t.Fatalf("msg = %s", msg)
	}
}

func TestResolveRefHintListsNumberLeavesWithoutValues(t *testing.T) {
	msg := resolveError(t, "$1.id", `{"total":12345,"items":[{"qty":987}]}`)
	if !strings.Contains(msg, "$1.total") || !strings.Contains(msg, "$1.items.0.qty") || strings.Contains(msg, "12345") || strings.Contains(msg, "987") {
		t.Fatalf("hint = %s", msg)
	}
}

func fieldsJSON(n int) string {
	fields := make([]string, n)
	for i := range fields {
		fields[i] = fmt.Sprintf(`"f%02d":"v"`, i)
	}
	return "{" + strings.Join(fields, ",") + "}"
}

func TestResolveRefHintCapBoundary(t *testing.T) {
	exact := resolveError(t, "$1.id", fieldsJSON(maxHintPaths))
	if strings.Count(exact, "$1.f") != maxHintPaths || strings.HasSuffix(exact, "等") {
		t.Fatalf("exactly %d paths must be listed without 等: %s", maxHintPaths, exact)
	}
	over := resolveError(t, "$1.id", fieldsJSON(maxHintPaths+1))
	if strings.Count(over, "$1.f") != maxHintPaths || !strings.HasSuffix(over, " 等") {
		t.Fatalf("%d paths must be cut to %d with 等: %s", maxHintPaths+1, maxHintPaths, over)
	}
}

func TestResolveRefHintCapsDepthInsideArrays(t *testing.T) {
	msg := resolveError(t, "$1.id", `{"a":{"b":{"c":["x"]}},"z":"y"}`)
	if strings.Contains(msg, "$1.a.b.c") || !strings.Contains(msg, "$1.z") {
		t.Fatalf("hint = %s", msg)
	}
}

func TestResolveRefHintSkipsKeysThatAreNotFieldNames(t *testing.T) {
	msg := resolveError(t, "$1.id", `{"by_phone":{"13800000000":{"name":"x"}},"a.b":"v","ok":"v","_x1":"v"}`)
	for _, leak := range []string{"13800000000", "a.b", "$1.by_phone"} {
		if strings.Contains(msg, leak) {
			t.Fatalf("hint lists %q: %s", leak, msg)
		}
	}
	if !strings.Contains(msg, "$1.ok") || !strings.Contains(msg, "$1._x1") {
		t.Fatalf("hint = %s", msg)
	}
}

func TestResolveRefHintSuggestsClosestPath(t *testing.T) {
	// $1.id 缺失时应提示最接近的路径 $1.customer.id。
	if msg := resolveError(t, "$1.id", customerResult); !strings.Contains(msg, "（最接近的路径可能是 $1.customer.id）") {
		t.Fatalf("expected closest path $1.customer.id, got: %s", msg)
	}
	// 拼写接近时提示编辑距离最近的字段。
	if msg := resolveError(t, "$1.statu", `{"status":"open","other":"x"}`); !strings.Contains(msg, "（最接近的路径可能是 $1.status）") {
		t.Fatalf("expected closest path $1.status, got: %s", msg)
	}
	// 完全不相关的字段不强行猜测。
	if msg := resolveError(t, "$1.zzz", `{"status":"open","name":"a"}`); strings.Contains(msg, "最接近的路径") {
		t.Fatalf("unexpected closest path suggestion: %s", msg)
	}
}
