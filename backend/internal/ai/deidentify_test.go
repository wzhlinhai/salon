package ai_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

type fakeBook struct {
	codes []ai.CustomerCode
	asked [][]uuid.UUID
	texts []string
	err   error
}

func (b *fakeBook) Resolve(_ context.Context, ids []uuid.UUID, text string) ([]ai.CustomerCode, error) {
	b.asked = append(b.asked, ids)
	b.texts = append(b.texts, text)
	return b.codes, b.err
}

type recordingModel struct {
	got   [][]ai.Message
	reply ai.Message
	text  []string
}

func (m *recordingModel) Chat(ctx context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
	m.got = append(m.got, messages)
	if delta := ai.DeltaFrom(ctx); delta != nil {
		for _, piece := range m.text {
			delta(piece)
		}
	}
	return m.reply, nil
}

func TestCustomerCodeFor(t *testing.T) {
	for n, want := range map[int]string{1: "顾客A", 2: "顾客B", 26: "顾客Z", 27: "顾客AA", 28: "顾客AB", 52: "顾客AZ", 53: "顾客BA"} {
		if got := ai.CustomerCodeFor(n); got != want {
			t.Errorf("CustomerCodeFor(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestDeidentifySendsCodesAndMasksPhonesThenShowsNames(t *testing.T) {
	id := uuid.New()
	book := &fakeBook{codes: []ai.CustomerCode{{ID: id, Code: "顾客A", Name: "测试顾客甲"}}}
	inner := &recordingModel{reply: ai.Message{Role: ai.RoleAssistant, Content: "已记下顾客A，电话已隐藏", ToolCalls: []ai.ToolCall{{ID: "1", Name: "x", Arguments: `{"name":"顾客A","customer_id":"` + id.String() + `"}`}}}}
	model := ai.Deidentify(inner, book, func(m ai.Message) bool { return m.Content == "员工说测试顾客甲 13800000000" })
	reply, err := model.Chat(context.Background(), []ai.Message{
		{Role: ai.RoleUser, Content: "员工说测试顾客甲 13800000000"},
		{Role: ai.RoleTool, Content: `{"id":"` + id.String() + `","name":"测试顾客甲","note":"改约 13812345678"}`},
		{Role: ai.RoleAssistant, Content: "好的测试顾客甲", ToolCalls: []ai.ToolCall{{ID: "0", Name: "y", Arguments: `{"q":"测试顾客甲"}`}}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sent := inner.got[0]
	if sent[0].Content != "员工说测试顾客甲 13800000000" {
		t.Errorf("employee words changed: %q", sent[0].Content)
	}
	if strings.Contains(sent[1].Content, "测试顾客甲") || strings.Contains(sent[1].Content, "13812345678") || !strings.Contains(sent[1].Content, "顾客A") || !strings.Contains(sent[1].Content, "138****5678") {
		t.Errorf("tool result not de-identified: %q", sent[1].Content)
	}
	if strings.Contains(sent[1].Content, id.String()) == false {
		t.Errorf("id was touched: %q", sent[1].Content)
	}
	if strings.Contains(sent[2].Content, "测试顾客甲") || strings.Contains(sent[2].ToolCalls[0].Arguments, "测试顾客甲") {
		t.Errorf("assistant history keeps the name: %+v", sent[2])
	}
	if reply.Content != "已记下测试顾客甲，电话已隐藏" {
		t.Errorf("reply = %q", reply.Content)
	}
	if want := `{"customer_id":"` + id.String() + `","name":"测试顾客甲"}`; reply.ToolCalls[0].Arguments != want {
		t.Errorf("args = %s, want %s", reply.ToolCalls[0].Arguments, want)
	}
	if len(book.asked) != 1 || len(book.asked[0]) != 1 || book.asked[0][0] != id {
		t.Errorf("book asked %v", book.asked)
	}
}

func TestDeidentifySkipsSingleCharacterNames(t *testing.T) {
	book := &fakeBook{codes: []ai.CustomerCode{{ID: uuid.New(), Code: "顾客A", Name: "李"}}}
	inner := &recordingModel{reply: ai.Message{Role: ai.RoleAssistant, Content: "ok"}}
	_, err := ai.Deidentify(inner, book, nil).Chat(context.Background(), []ai.Message{{Role: ai.RoleTool, Content: "李老师来了"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if inner.got[0][0].Content != "李老师来了" {
		t.Errorf("single-character name replaced: %q", inner.got[0][0].Content)
	}
}

func TestDeidentifyReplacesLongerNameFirst(t *testing.T) {
	book := &fakeBook{codes: []ai.CustomerCode{
		{ID: uuid.New(), Code: "顾客A", Name: "王小"},
		{ID: uuid.New(), Code: "顾客B", Name: "王小红"},
	}}
	inner := &recordingModel{reply: ai.Message{Role: ai.RoleAssistant, Content: "ok"}}
	_, err := ai.Deidentify(inner, book, nil).Chat(context.Background(), []ai.Message{{Role: ai.RoleTool, Content: "王小红和王小"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := inner.got[0][0].Content; got != "顾客B和顾客A" {
		t.Errorf("content = %q", got)
	}
}

func TestDeidentifyAsksTheBookEveryRequestWithIDsAndText(t *testing.T) {
	first, second := uuid.New(), uuid.New()
	book := &fakeBook{}
	inner := &recordingModel{reply: ai.Message{Role: ai.RoleAssistant, Content: "ok"}}
	model := ai.Deidentify(inner, book, nil)
	for _, text := range []string{first.String(), first.String() + " 只有名字的测试顾客丙 " + second.String()} {
		if _, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleTool, Content: text}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(book.asked) != 2 || len(book.asked[0]) != 1 || len(book.asked[1]) != 2 || book.asked[1][1] != second {
		t.Errorf("book asked %v", book.asked)
	}
	if !strings.Contains(book.texts[1], "只有名字的测试顾客丙") {
		t.Errorf("book was not given the request text: %q", book.texts[1])
	}
}

func TestDeidentifySendsNothingWhenTheBookFails(t *testing.T) {
	book := &fakeBook{err: errors.New("db down")}
	inner := &recordingModel{reply: ai.Message{Role: ai.RoleAssistant, Content: "ok"}}
	if _, err := ai.Deidentify(inner, book, nil).Chat(context.Background(), []ai.Message{{Role: ai.RoleTool, Content: "测试顾客甲"}}, nil); err == nil {
		t.Fatal("want an error")
	}
	if len(inner.got) != 0 {
		t.Errorf("a request was sent: %v", inner.got)
	}
}

func TestDeidentifyCompactionRecordsAreDeidentified(t *testing.T) {
	book := &fakeBook{codes: []ai.CustomerCode{{ID: uuid.New(), Code: "顾客A", Name: "测试顾客甲"}}}
	inner := &recordingModel{reply: ai.Message{Role: ai.RoleAssistant, Content: "ok"}}
	_, err := ai.Deidentify(inner, book, nil).Chat(context.Background(), []ai.Message{
		{Role: ai.RoleUser, Summary: "测试顾客甲 13812345678 的摘要", Request: "测试顾客甲 要改约 13812345678"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := inner.got[0][0]
	for _, text := range []string{got.Summary, got.Request} {
		if strings.Contains(text, "测试顾客甲") || strings.Contains(text, "13812345678") || !strings.Contains(text, "顾客A") || !strings.Contains(text, "138****5678") {
			t.Errorf("compaction record not de-identified: %q", text)
		}
	}
}

func TestDeidentifyReplacesJSONEscapedNames(t *testing.T) {
	book := &fakeBook{codes: []ai.CustomerCode{{ID: uuid.New(), Code: "顾客A", Name: `王"小\红`}}}
	inner := &recordingModel{reply: ai.Message{Role: ai.RoleAssistant, Content: "ok"}}
	args, err := json.Marshal(map[string]string{"note": `约了王"小\红`})
	if err != nil {
		t.Fatal(err)
	}
	_, err = ai.Deidentify(inner, book, nil).Chat(context.Background(), []ai.Message{
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "1", Name: "x", Arguments: string(args)}}},
		{Role: ai.RoleTool, Content: `{"name":` + string(mustJSON(t, `王"小\红`)) + `}`},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{inner.got[0][0].ToolCalls[0].Arguments, inner.got[0][1].Content} {
		if strings.Contains(text, "小") || !strings.Contains(text, "顾客A") {
			t.Errorf("escaped name left: %q", text)
		}
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDeidentifyMasksPhonesOnlyOutsideAssistantMessages(t *testing.T) {
	book := &fakeBook{codes: []ai.CustomerCode{{ID: uuid.New(), Code: "顾客A", Name: "测试顾客甲"}}}
	inner := &recordingModel{reply: ai.Message{Role: ai.RoleAssistant, Content: "ok"}}
	_, err := ai.Deidentify(inner, book, nil).Chat(context.Background(), []ai.Message{
		{Role: ai.RoleUser, Content: "号码 13812345678"},
		{Role: ai.RoleAssistant, Content: "测试顾客甲 的号码 13812345678"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sent := inner.got[0]
	if sent[0].Content != "号码 138****5678" {
		t.Errorf("user phone = %q", sent[0].Content)
	}
	if sent[1].Content != "顾客A 的号码 13812345678" {
		t.Errorf("assistant message = %q", sent[1].Content)
	}
}

func TestDeidentifyRestoresOnlyWholeCodes(t *testing.T) {
	book := &fakeBook{codes: []ai.CustomerCode{{ID: uuid.New(), Code: "顾客AA", Name: "测试顾客甲"}}}
	inner := &recordingModel{reply: ai.Message{Role: ai.RoleAssistant, Content: "顾客AAPI 和顾客AA、顾客AAA", ToolCalls: []ai.ToolCall{{ID: "1", Name: "x", Arguments: `{"note":"顾客AAPI 顾客AA"}`}}}, text: []string{"顾客AA", "PI 和顾客A", "A，顾客AA"}}
	var shown []string
	ctx := ai.WithDelta(context.Background(), func(s string) { shown = append(shown, s) })
	reply, err := ai.Deidentify(inner, book, nil).Chat(ctx, []ai.Message{{Role: ai.RoleUser, Content: "hi"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Content != "顾客AAPI 和测试顾客甲、顾客AAA" {
		t.Errorf("reply = %q", reply.Content)
	}
	if want := `{"note":"顾客AAPI 测试顾客甲"}`; reply.ToolCalls[0].Arguments != want {
		t.Errorf("args = %s", reply.ToolCalls[0].Arguments)
	}
	if got := strings.Join(shown, ""); got != "顾客AAPI 和测试顾客甲，测试顾客甲" {
		t.Errorf("streamed = %q", got)
	}
}

func TestDeidentifyStreamRestoresCodesSplitAcrossPieces(t *testing.T) {
	book := &fakeBook{codes: []ai.CustomerCode{{ID: uuid.New(), Code: "顾客AB", Name: "测试顾客乙"}}}
	inner := &recordingModel{reply: ai.Message{Role: ai.RoleAssistant, Content: "x"}, text: []string{"你好顾", "客", "A", "B，", "顾客"}}
	var shown []string
	ctx := ai.WithDelta(context.Background(), func(s string) { shown = append(shown, s) })
	if _, err := ai.Deidentify(inner, book, nil).Chat(ctx, []ai.Message{{Role: ai.RoleUser, Content: "hi"}}, nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(shown, ""); got != "你好测试顾客乙，顾客" {
		t.Errorf("streamed = %q", got)
	}
}

func TestRestoreCodesLeavesIDFieldsAndNonStringsAlone(t *testing.T) {
	restore := strings.NewReplacer("顾客A", "测试顾客甲").Replace
	in := `{"name":"顾客A","customer_id":"顾客A","customer_ids":["顾客A"],"id":"顾客A","count":12345678901234567890,"ok":true,"none":null,"nested":{"note":"见顾客A","ref_id":"顾客A"},"list":["顾客A",3]}`
	got := ai.RestoreCodes(in, restore)
	for _, want := range []string{`"name":"测试顾客甲"`, `"customer_id":"顾客A"`, `"customer_ids":["顾客A"]`, `"id":"顾客A"`, `"count":12345678901234567890`, `"ok":true`, `"none":null`, `"note":"见测试顾客甲"`, `"ref_id":"顾客A"`, `["测试顾客甲",3]`} {
		if !strings.Contains(got, want) {
			t.Errorf("result %s lacks %s", got, want)
		}
	}
	if same := `{"a":"没有代号"}`; ai.RestoreCodes(same, restore) != same {
		t.Error("unchanged arguments were rewritten")
	}
	if bad := `not json 顾客A`; ai.RestoreCodes(bad, restore) != bad {
		t.Error("invalid JSON was rewritten")
	}
}
