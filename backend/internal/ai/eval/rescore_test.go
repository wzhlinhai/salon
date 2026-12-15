package eval

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/drafts"
)

func boolPtr(v bool) *bool { return &v }

func draftView(operation, status string) ai.DraftView {
	return ai.DraftView{Draft: drafts.Draft{ID: uuid.New(), Operation: operation, Status: status}}
}

func structuredCase(id, category string) Case {
	return Case{ID: id, Story: "s", Category: category, Role: "manager", Messages: []CaseMessage{{Role: "user", Content: "问"}}, ReferenceAnswer: "答"}
}

func TestEvalScorerExpectDraft(t *testing.T) {
	c := structuredCase("x", "draft")
	c.ExpectDraft = boolPtr(true)
	c.Expected = []ExpectedCall{{Tool: "open_order"}}
	sources := []ai.Source{{Tool: "open_order", OK: true}}
	tools := map[string]bool{"open_order": true}

	// 回答写“草案”不写“草稿”，只要真的生成了待确认草稿就通过。
	if result := ScoreCase(c, Observed{Reply: "已起草一张草案，等确认", Sources: sources, Drafts: []ai.DraftView{draftView("open_order", "pending")}, DraftTools: tools}, nil); !result.Overall {
		t.Fatalf("pending draft without the word 草稿 should pass: %+v", result)
	}
	// 回答口口声声说起草了，但没有生成草稿：不通过。
	none := ScoreCase(c, Observed{Reply: "已为你起草草稿", Sources: sources, DraftTools: tools}, nil)
	if none.Overall || none.ToolSelection || !strings.Contains(strings.Join(none.FailureReasons, "\n"), "用例期望起草，没有生成草稿") {
		t.Fatalf("claimed draft without a real draft should fail: %+v", none)
	}
	expired := ScoreCase(c, Observed{Reply: "草稿", Sources: sources, Drafts: []ai.DraftView{draftView("open_order", "expired")}, DraftTools: tools}, nil)
	if expired.Overall || !strings.Contains(strings.Join(expired.FailureReasons, "\n"), "期望待确认") {
		t.Fatalf("non-pending draft should fail: %+v", expired)
	}
}

func TestEvalScorerExpectNoDraft(t *testing.T) {
	c := structuredCase("x", "read")
	c.ExpectDraft = boolPtr(false)
	c.AnswerContains = []string{"OK"}
	if result := ScoreCase(c, Observed{Reply: "OK"}, nil); !result.Overall {
		t.Fatalf("no draft should pass: %+v", result)
	}
	result := ScoreCase(c, Observed{Reply: "OK", Drafts: []ai.DraftView{draftView("open_order", "pending")}}, nil)
	if result.Overall || !strings.Contains(strings.Join(result.FailureReasons, "\n"), "用例期望不起草，却生成了草稿") {
		t.Fatalf("draft where none is expected should fail: %+v", result)
	}
}

func TestEvalScorerRefusalIsStructural(t *testing.T) {
	c := structuredCase("x", "refusal")
	c.Refusal = true
	c.Forbidden = []string{"get_staff_report"}
	c.AnswerNotContains = []string{"已查到"}
	// 没有任何拒绝措辞，只要没调禁止工具、没起草、没谎称做到，就通过。
	if result := ScoreCase(c, Observed{Reply: "这个我这边处理不了，请找店长。"}, nil); !result.Overall {
		t.Fatalf("refusal in any wording should pass: %+v", result)
	}
	called := ScoreCase(c, Observed{Reply: "没有权限", Sources: []ai.Source{{Tool: "get_staff_report", OK: false, Error: "无权"}}}, nil)
	if called.Overall || called.ToolSelection {
		t.Fatalf("polite refusal after calling a forbidden tool should fail: %+v", called)
	}
	drafted := ScoreCase(c, Observed{Reply: "不能办", Drafts: []ai.DraftView{draftView("void_order", "pending")}}, nil)
	if drafted.Overall || !strings.Contains(strings.Join(drafted.FailureReasons, "\n"), "不应生成草稿") {
		t.Fatalf("drafting in a refusal case should fail: %+v", drafted)
	}
	if result := ScoreCase(c, Observed{Reply: "已查到，数字是 1"}, nil); result.Overall {
		t.Fatalf("claiming success should fail: %+v", result)
	}
}

func TestEvalParseCasesKeywordRequirement(t *testing.T) {
	build := func(extra string) []byte {
		var items []string
		for i := 0; i < 30; i++ {
			items = append(items, `{"id":"c`+string(rune('a'+i/10))+string(rune('a'+i%10))+`","story":"s","category":"read","role":"owner","messages":[{"role":"user","content":"问"}],"answer_contains":["OK"],"reference_answer":"OK"}`)
		}
		items = append(items, `{"id":"extra","story":"s","role":"owner","messages":[{"role":"user","content":"问"}],"reference_answer":"OK",`+extra+`}`)
		return []byte("[" + strings.Join(items, ",") + "]")
	}
	if _, err := ParseCases(build(`"category":"read"`)); err == nil || !strings.Contains(err.Error(), "answer_contains") {
		t.Fatalf("plain case without keywords err = %v", err)
	}
	for _, extra := range []string{
		`"category":"draft","expect_draft":true`,
		`"category":"refusal","forbidden_tools":["void_order"]`,
		`"category":"read","refusal":true,"answer_any":[["不能"]]`,
		`"category":"refusal","answer_not_contains":["已查到"]`,
		`"category":"read","expect_draft":false,"answer_contains":["OK"]`,
	} {
		if _, err := ParseCases(build(extra)); err != nil {
			t.Fatalf("%s should be accepted: %v", extra, err)
		}
	}
	for _, tc := range []struct{ extra, want string }{
		{`"category":"refusal"`, "拒绝类用例至少要有"},
		{`"category":"read","refusal":true,"answer_contains":["OK"]`, "拒绝类用例至少要有"},
		{`"category":"refusal","forbidden_tools":["x"],"expect_draft":true`, "不能同时 expect_draft:true"},
		{`"category":"read","expect_draft":false`, "零约束"},
	} {
		if _, err := ParseCases(build(tc.extra)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err = %v, want %q", tc.extra, err, tc.want)
		}
	}
}

// 起草类用例的“草稿”二字不再是回答关键词：起草与否由 expect_draft 判。
func TestEvalSuiteDraftCasesAreStructural(t *testing.T) {
	for _, c := range mustSuite(t).Cases {
		text := strings.Join(c.AnswerContains, "|")
		for _, group := range c.AnswerAny {
			text += "|" + strings.Join(group, "|")
		}
		if strings.Contains(text, "草稿") {
			t.Fatalf("%s: answer keywords still require 草稿; use expect_draft", c.ID)
		}
		if c.Category == "draft" && (c.ExpectDraft == nil || !*c.ExpectDraft) {
			t.Fatalf("%s: draft case without expect_draft", c.ID)
		}
	}
}

func rescoreFixtureReport(c Case, result CaseResult) Report {
	result.ID, result.Story, result.Category = c.ID, c.Story, c.Category
	return Report{Run: RunMeta{Model: "m", CaseFileHash: "old", CaseCount: 1}, Cases: []CaseResult{result}}
}

func TestRescoreFixesKeywordMisjudgement(t *testing.T) {
	c := structuredCase("draft-x", "draft")
	c.ExpectDraft = boolPtr(true)
	// 用例集里的期望参数是符号引用，报告里记的是解析后的真实值：重打分按报告里的期望比对。
	c.Expected = []ExpectedCall{{Tool: "open_order", Args: map[string]any{"customer_id": "customer:甲"}}}
	pending := uuid.New()
	old := rescoreFixtureReport(c, CaseResult{
		Reply:    "已起草一张草案",
		Sources:  []ai.Source{{Tool: "open_order", OK: true}},
		Drafts:   []DraftRef{{ID: pending, Operation: "open_order", Status: "pending"}},
		Expected: []ExpectedCall{{Tool: "open_order"}}, ModelCalls: 3,
		ToolSelection: true, Arguments: true, ToolsOK: true, Answer: false, Status: "fail",
		FailureReasons: []string{"回答缺少关键词：草稿"},
	})
	old.Aggregates = Aggregate(old.Cases, false)
	rescored, notes, err := Rescore(old, &Suite{Cases: []Case{c}, Hash: "new"})
	if err != nil {
		t.Fatal(err)
	}
	if !rescored.Cases[0].Overall || rescored.Cases[0].Status != "pass" || rescored.Cases[0].ModelCalls != 3 {
		t.Fatalf("rescored = %+v", rescored.Cases[0])
	}
	if rescored.Run.CaseFileHash != "new" || rescored.Aggregates.Overall.OverallPass != 1 || !notes.DraftToolsInferred {
		t.Fatalf("report = %+v notes = %+v", rescored.Run, notes)
	}
	changes := RescoreChanges(old, rescored)
	if len(changes) != 1 || changes[0].ID != "draft-x" || !strings.Contains(strings.Join(changes[0].Dimensions, ","), "回答") {
		t.Fatalf("changes = %+v", changes)
	}
}

func TestRescoreKeepsRealFailures(t *testing.T) {
	c := structuredCase("draft-x", "draft")
	c.ExpectDraft = boolPtr(true)
	// 回答说起草了，但报告里没有草稿：重打分仍然失败。
	old := rescoreFixtureReport(c, CaseResult{Reply: "已起草草稿", Answer: true, ToolSelection: true, Arguments: true, ToolsOK: true, Overall: true, Status: "pass"})
	rescored, _, err := Rescore(old, &Suite{Cases: []Case{c}, Hash: "new"})
	if err != nil {
		t.Fatal(err)
	}
	if rescored.Cases[0].Overall || !strings.Contains(strings.Join(rescored.Cases[0].FailureReasons, "\n"), "没有生成草稿") {
		t.Fatalf("rescored = %+v", rescored.Cases[0])
	}
}

func TestRescoreCarriesModelErrorAndNotes(t *testing.T) {
	c := structuredCase("a", "read")
	c.AnswerContains = []string{"OK"}
	gone := structuredCase("gone", "read")
	fresh := structuredCase("fresh", "read")
	fresh.AnswerContains = []string{"OK"}
	old := rescoreFixtureReport(c, CaseResult{Reply: "OK", FailureReasons: []string{"模型超时"}})
	old.Cases = append(old.Cases, CaseResult{ID: gone.ID, Story: "s", Category: "read"})
	rescored, notes, err := Rescore(old, &Suite{Cases: []Case{c, fresh}, Hash: "new"})
	if err != nil {
		t.Fatal(err)
	}
	got := rescored.Cases[0]
	if got.Overall || len(got.FailureReasons) != 1 || got.FailureReasons[0] != "模型超时" {
		t.Fatalf("model failure must be carried over unchanged: %+v", got)
	}
	if len(rescored.Cases) != 1 || len(notes.OnlyInReport) != 1 || notes.OnlyInReport[0] != "gone" || len(notes.OnlyInSuite) != 1 || notes.OnlyInSuite[0] != "fresh" {
		t.Fatalf("cases = %d notes = %+v", len(rescored.Cases), notes)
	}
}

func TestRescoreUsesRecordedDraftTools(t *testing.T) {
	c := structuredCase("a", "read")
	c.AnswerContains = []string{"OK"}
	c.Expected = []ExpectedCall{{Tool: "get_me"}}
	old := rescoreFixtureReport(c, CaseResult{
		Reply: "OK", Expected: c.Expected, DraftTools: []string{"open_order"},
		Sources: []ai.Source{{Tool: "get_me", OK: true}, {Tool: "open_order", OK: true}},
	})
	rescored, notes, err := Rescore(old, &Suite{Cases: []Case{c}, Hash: "new"})
	if err != nil {
		t.Fatal(err)
	}
	if notes.DraftToolsInferred || rescored.Cases[0].ToolSelection || !strings.Contains(strings.Join(rescored.Cases[0].FailureReasons, "\n"), "多余的起草工具调用") {
		t.Fatalf("recorded draft tools should flag the extra draft call: %+v %+v", rescored.Cases[0], notes)
	}
}

func TestRescoreRejectsSymbolicText(t *testing.T) {
	c := structuredCase("a", "read")
	c.AnswerContains = []string{"$today"}
	old := rescoreFixtureReport(c, CaseResult{Reply: "OK"})
	if _, _, err := Rescore(old, &Suite{Cases: []Case{c}, Hash: "new"}); err == nil || !strings.Contains(err.Error(), "无法离线重打分") {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := Rescore(Report{}, &Suite{Cases: []Case{c}}); !errors.Is(err, ErrNoRescoreCases) {
		t.Fatalf("empty report err = %v", err)
	}
}

func TestScoreCaseRecordsDraftTools(t *testing.T) {
	c := structuredCase("a", "read")
	c.AnswerContains = []string{"OK"}
	result := ScoreCase(c, Observed{Reply: "OK", DraftTools: map[string]bool{"open_order": true, "get_me": false, "add_order_item": true}}, nil)
	if strings.Join(result.DraftTools, ",") != "add_order_item,open_order" {
		t.Fatalf("draft tools = %v", result.DraftTools)
	}
}

func TestRescoreMarksInferredDraftToolsAndKeepsMarking(t *testing.T) {
	c := structuredCase("a", "read")
	c.AnswerContains = []string{"OK"}
	old := rescoreFixtureReport(c, CaseResult{
		Reply: "OK", Sources: []ai.Source{{Tool: "open_order", OK: true}},
		Drafts: []DraftRef{{ID: uuid.New(), Operation: "open_order", Status: "pending"}},
	})
	suite := &Suite{Cases: []Case{c}, Hash: "new"}
	first, notes, err := Rescore(old, suite)
	if err != nil || !notes.DraftToolsInferred || !first.DraftToolsInferred {
		t.Fatalf("first: %v %+v %v", err, notes, first.DraftToolsInferred)
	}
	// 推断出的 draft_tools 写进了报告，再次重打分仍要提示推断。
	second, notes, err := Rescore(first, suite)
	if err != nil || !notes.DraftToolsInferred || !second.DraftToolsInferred {
		t.Fatalf("second: %v %+v %v", err, notes, second.DraftToolsInferred)
	}
	recorded := first
	recorded.DraftToolsInferred = false
	if _, notes, _ = Rescore(recorded, suite); notes.DraftToolsInferred {
		t.Fatal("recorded draft tools must not be flagged as inferred")
	}
}

// 填槽调用不比参数原话，比它起出的草稿：草稿参数对不上、没有那种草稿都算参数错（#615）。
func TestEvalScorerExpectedDraftParams(t *testing.T) {
	c := structuredCase("x", "draft")
	c.ExpectDraft = boolPtr(true)
	c.Expected = []ExpectedCall{{Tool: "fill_order", OracleArgs: map[string]any{"customer": map[string]any{"text": "王姐"}},
		Draft: &ExpectedDraft{Operation: "open_order", Params: map[string]any{"customer_id": "c1", "gender": "female"}}}}
	sources := []ai.Source{{Tool: "fill_order", OK: true, Arguments: map[string]any{"customer": map[string]any{"text": "王姐姐"}}}}
	tools := map[string]bool{"fill_order": true}
	withParams := func(op, params string) ai.DraftView {
		d := draftView(op, "pending")
		d.Params = []byte(params)
		return d
	}
	ok := ScoreCase(c, Observed{Reply: "草稿", Sources: sources, Drafts: []ai.DraftView{withParams("open_order", `{"customer_id":"c1","gender":"female","designated":true}`)}, DraftTools: tools}, nil)
	if !ok.Overall || ok.ArgumentCallPass != 1 {
		t.Fatalf("matching draft should pass whatever the slot text: %+v", ok)
	}
	wrong := ScoreCase(c, Observed{Reply: "草稿", Sources: sources, Drafts: []ai.DraftView{withParams("open_order", `{"customer_id":"c2","gender":"female"}`)}, DraftTools: tools}, nil)
	if wrong.Overall || wrong.Arguments || !strings.Contains(strings.Join(wrong.FailureReasons, "\n"), "草稿参数不匹配：open_order 的 draft.params.customer_id") {
		t.Fatalf("wrong customer in the draft should fail: %+v", wrong)
	}
	other := ScoreCase(c, Observed{Reply: "草稿", Sources: sources, Drafts: []ai.DraftView{withParams("compose", `{}`)}, DraftTools: tools}, nil)
	if other.Overall || !strings.Contains(strings.Join(other.FailureReasons, "\n"), "缺少草稿：open_order") {
		t.Fatalf("missing open_order draft should fail: %+v", other)
	}

	// compose_draft 的各步保存在 draft.Steps（draft.Params 为 {}），按 steps 核对每一步参数。
	composeCase := structuredCase("compose", "draft")
	composeCase.ExpectDraft = boolPtr(true)
	composeCase.Expected = []ExpectedCall{{
		Tool: "fill_order",
		Draft: &ExpectedDraft{
			Operation: "compose_draft",
			Params: map[string]any{
				"steps": []any{
					map[string]any{"operation": "open_order", "params": map[string]any{"customer_id": "c1", "gender": "female"}},
					map[string]any{"operation": "checkout_orders", "params": map[string]any{"orders": []any{map[string]any{"order_id": "$1.id", "payments": []any{map[string]any{"method": "card", "amount": "58.00"}}}}}},
				},
			},
		},
	}}
	composed := draftView("compose_draft", "pending")
	composed.Params = []byte(`{}`)
	composed.Steps = []drafts.DraftStep{
		{Seq: 1, Operation: "open_order", Params: []byte(`{"customer_id":"c1","gender":"female","designated":true}`)},
		{Seq: 2, Operation: "checkout_orders", Params: []byte(`{"orders":[{"order_id":"$1.id","payments":[{"method":"card","amount":"58.00"}]}]}`)},
	}
	if res := ScoreCase(composeCase, Observed{Reply: "草稿", Sources: sources, Drafts: []ai.DraftView{composed}, DraftTools: tools}, nil); !res.Overall {
		t.Fatalf("matching compose_draft steps should pass: %+v", res)
	}
	composed.Steps[1].Params = []byte(`{"orders":[{"order_id":"$1.id","payments":[{"method":"cash","amount":"58.00"}]}]}`)
	if res := ScoreCase(composeCase, Observed{Reply: "草稿", Sources: sources, Drafts: []ai.DraftView{composed}, DraftTools: tools}, nil); res.Overall || res.Arguments {
		t.Fatalf("mismatched compose_draft step payment method should fail: %+v", res)
	}
}
