package eval

import "testing"

// #711：eval 的 isDraftCall 走唯一的 ai.ClassifyToolCall；runner 把 Registry.FillTool 也放进 draftTools，
// 因此草稿工具集里的 fill_* / submit_fill 仍必须判为起草调用（旧 isDraftCall 返回 true），不能因没有 status 返回 error→false；
// update_draft_params 也仍是起草；普通读/写工具不是起草。
func TestIsDraftCallViaUnifiedClassifierKeepsFillTools(t *testing.T) {
	draftTools := map[string]bool{"create_order": true, "fill_open_order": true, "submit_fill": true, "get_order": false}
	cases := []struct {
		tool string
		want bool
	}{
		{"create_order", true},
		{"fill_open_order", true},
		{"submit_fill", true},
		{"update_draft_params", true},
		{"get_order", false},
		{"rest_staff", false},
	}
	for _, c := range cases {
		if got := isDraftCall(c.tool, draftTools); got != c.want {
			t.Errorf("isDraftCall(%q) = %v, want %v", c.tool, got, c.want)
		}
	}
}
