package ai_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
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
	model := ai.Deidentify(inner, book)
	reply, err := model.Chat(context.Background(), []ai.Message{
		{Role: ai.RoleUser, Content: "员工说测试顾客甲 13800000000"},
		{Role: ai.RoleTool, Content: `{"id":"` + id.String() + `","name":"测试顾客甲","note":"改约 13812345678"}`},
		{Role: ai.RoleAssistant, Content: "好的测试顾客甲", ToolCalls: []ai.ToolCall{{ID: "0", Name: "y", Arguments: `{"q":"测试顾客甲"}`}}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sent := inner.got[0]
	// #726：员工原话不再豁免，顾客姓名换代号、手机号打码后发给模型。
	if sent[0].Content != "员工说顾客A 138****0000" {
		t.Errorf("employee words not de-identified: %q", sent[0].Content)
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
	_, err := ai.Deidentify(inner, book).Chat(context.Background(), []ai.Message{{Role: ai.RoleTool, Content: "李某来了"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if inner.got[0][0].Content != "李某来了" {
		t.Errorf("single-character name replaced: %q", inner.got[0][0].Content)
	}
}

func TestDeidentifyReplacesLongerNameFirst(t *testing.T) {
	book := &fakeBook{codes: []ai.CustomerCode{
		{ID: uuid.New(), Code: "顾客A", Name: "王小"},
		{ID: uuid.New(), Code: "顾客B", Name: "王小红"},
	}}
	inner := &recordingModel{reply: ai.Message{Role: ai.RoleAssistant, Content: "ok"}}
	_, err := ai.Deidentify(inner, book).Chat(context.Background(), []ai.Message{{Role: ai.RoleTool, Content: "王小红和王小"}}, nil)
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
	model := ai.Deidentify(inner, book)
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
	if _, err := ai.Deidentify(inner, book).Chat(context.Background(), []ai.Message{{Role: ai.RoleTool, Content: "测试顾客甲"}}, nil); err == nil {
		t.Fatal("want an error")
	}
	if len(inner.got) != 0 {
		t.Errorf("a request was sent: %v", inner.got)
	}
}

func TestDeidentifyCompactionRecordsAreDeidentified(t *testing.T) {
	book := &fakeBook{codes: []ai.CustomerCode{{ID: uuid.New(), Code: "顾客A", Name: "测试顾客甲"}}}
	inner := &recordingModel{reply: ai.Message{Role: ai.RoleAssistant, Content: "ok"}}
	_, err := ai.Deidentify(inner, book).Chat(context.Background(), []ai.Message{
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
	_, err = ai.Deidentify(inner, book).Chat(context.Background(), []ai.Message{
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

func TestDeidentifyMasksPhonesInAssistantMessagesAndToolArguments(t *testing.T) {
	book := &fakeBook{codes: []ai.CustomerCode{{ID: uuid.New(), Code: "顾客A", Name: "测试顾客甲"}}}
	inner := &recordingModel{reply: ai.Message{Role: ai.RoleAssistant, Content: "ok"}}
	_, err := ai.Deidentify(inner, book).Chat(context.Background(), []ai.Message{
		{Role: ai.RoleUser, Content: "号码 13812345678"},
		{Role: ai.RoleAssistant, Content: "测试顾客甲 的号码 13812345678", ToolCalls: []ai.ToolCall{{ID: "1", Name: "x", Arguments: `{"phone":"13812345678"}`}}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sent := inner.got[0]
	if sent[0].Content != "号码 138****5678" {
		t.Errorf("user phone = %q", sent[0].Content)
	}
	if sent[1].Content != "顾客A 的号码 138****5678" {
		t.Errorf("assistant message = %q", sent[1].Content)
	}
	if sent[1].ToolCalls[0].Arguments != `{"phone":"138****5678"}` {
		t.Errorf("assistant tool arguments = %q", sent[1].ToolCalls[0].Arguments)
	}
}

func TestDeidentifyRestoresOnlyWholeCodes(t *testing.T) {
	book := &fakeBook{codes: []ai.CustomerCode{{ID: uuid.New(), Code: "顾客AA", Name: "测试顾客甲"}}}
	inner := &recordingModel{reply: ai.Message{Role: ai.RoleAssistant, Content: "顾客AAPI 和顾客AA、顾客AAA", ToolCalls: []ai.ToolCall{{ID: "1", Name: "x", Arguments: `{"note":"顾客AAPI 顾客AA"}`}}}, text: []string{"顾客AA", "PI 和顾客A", "A，顾客AA"}}
	var shown []string
	ctx := ai.WithDelta(context.Background(), func(s string) { shown = append(shown, s) })
	reply, err := ai.Deidentify(inner, book).Chat(ctx, []ai.Message{{Role: ai.RoleUser, Content: "hi"}}, nil)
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
	if _, err := ai.Deidentify(inner, book).Chat(ctx, []ai.Message{{Role: ai.RoleUser, Content: "hi"}}, nil); err != nil {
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

func chatWith(t *testing.T, name string, messages []ai.Message) (sent []ai.Message, reply ai.Message) {
	t.Helper()
	book := &fakeBook{codes: []ai.CustomerCode{{ID: uuid.New(), Code: "顾客A", Name: name}}}
	inner := &recordingModel{reply: ai.Message{Role: ai.RoleAssistant, Content: "好的顾客A"}}
	reply, err := ai.Deidentify(inner, book).Chat(context.Background(), messages, nil)
	if err != nil {
		t.Fatal(err)
	}
	return inner.got[0], reply
}

func TestDeidentifyLeavesIDsAlone(t *testing.T) {
	const uuidText = "1998e469-2db2-4b1d-9354-dd9a7e3d1c7f"
	const order = "X260919073978dd"
	const coupon = "mgj-replay-X260919074003-1"
	text := "get_order " + uuidText + " 单 " + order + " 券 " + coupon + " a1b2c3 1212"
	for _, name := range []string{"dd", "12", "a1b2", "2db2", "9354", "X26"} {
		sent, _ := chatWith(t, name, []ai.Message{{
			Role: ai.RoleUser, Content: text,
			ToolCalls: []ai.ToolCall{{ID: "1", Name: "get_order", Arguments: `{"id":"` + uuidText + `","no":"` + order + `","code":"` + coupon + `"}`}},
		}})
		if sent[0].Content != text {
			t.Errorf("name %q changed the text: %q", name, sent[0].Content)
		}
		if want := `{"id":"` + uuidText + `","no":"` + order + `","code":"` + coupon + `"}`; sent[0].ToolCalls[0].Arguments != want {
			t.Errorf("name %q changed the arguments: %s", name, sent[0].ToolCalls[0].Arguments)
		}
	}
}

func TestDeidentifyMasksAsciiNamesOnlyAsWholeWords(t *testing.T) {
	const uuidText = "1998e469-2db2-4b1d-9354-dd9a7e3d1c7f"
	for in, want := range map[string]string{
		"dd 今天来了":                               "顾客A 今天来了",
		"顾客dd":                                  "顾客顾客A",
		"来了dd。":                                 "来了顾客A。",
		"(dd)和dd,dd":                            "(顾客A)和顾客A,顾客A",
		`{"name":"dd","id":"` + uuidText + `"}`: `{"name":"顾客A","id":"` + uuidText + `"}`,
		`{"note":"改约\ndd 来了\tdd"}`:              `{"note":"改约\n顾客A 来了\t顾客A"}`,
		"ddd 与 add 与 dd1":                       "ddd 与 add 与 dd1",
		uuidText + " dd":                        uuidText + " 顾客A",
	} {
		sent, reply := chatWith(t, "dd", []ai.Message{{Role: ai.RoleUser, Content: in, ToolCalls: []ai.ToolCall{{ID: "1", Name: "x", Arguments: in}}}})
		if sent[0].Content != want || sent[0].ToolCalls[0].Arguments != want {
			t.Errorf("%q -> content %q, arguments %q, want %q", in, sent[0].Content, sent[0].ToolCalls[0].Arguments, want)
		}
		if reply.Content != "好的dd" {
			t.Errorf("reply = %q", reply.Content)
		}
	}
	// 含空格、点的 ASCII 名字同样整词匹配；以标点开头的一侧不检查。
	sent, _ := chatWith(t, "Dd Wu", []ai.Message{{Role: ai.RoleUser, Content: "Dd Wu来了，xDd Wu 和 Dd Wux"}})
	if want := "顾客A来了，xDd Wu 和 Dd Wux"; sent[0].Content != want {
		t.Errorf("spaced name: %q, want %q", sent[0].Content, want)
	}
}

func TestDeidentifyChineseNamesStaySubstrings(t *testing.T) {
	sent, _ := chatWith(t, "测试dd", []ai.Message{{Role: ai.RoleUser, Content: "你好测试ddx"}})
	if want := "你好顾客Ax"; sent[0].Content != want {
		t.Errorf("mixed name: got %q, want %q", sent[0].Content, want)
	}
	sent, _ = chatWith(t, "测试顾客甲", []ai.Message{{Role: ai.RoleUser, Content: "你好测试顾客甲们和abc测试顾客甲def"}})
	if want := "你好顾客A们和abc顾客Adef"; sent[0].Content != want {
		t.Errorf("got %q, want %q", sent[0].Content, want)
	}
}

func TestDeidentifyDoesNotMaskPhoneLikeDigitsInsideUUIDs(t *testing.T) {
	const uuidText = "1998e469-2db2-4b1d-9354-13812345678a"
	sent, _ := chatWith(t, "测试顾客甲", []ai.Message{{Role: ai.RoleTool, Content: "单 " + uuidText + " 电话 13812345678"}})
	if want := "单 " + uuidText + " 电话 138****5678"; sent[0].Content != want {
		t.Errorf("got %q, want %q", sent[0].Content, want)
	}
}

func TestNameInTextFollowsTheSameRules(t *testing.T) {
	for _, c := range []struct {
		text, name string
		want       bool
	}{
		{"1998e469-2db2-4b1d-9354-dd9a7e3d1c7f", "dd", false},
		{"1998e469-2db2-4b1d-9354-dd9a7e3d1c7f", "2db2", false},
		{"dd 来了", "dd", true},
		{"单号X260919073978dd", "dd", false},
		{"你好测试顾客甲们", "测试顾客甲", true},
		{"d 来了", "d", false},
		{"你好测试ddx", "测试dd", true},
		{`{"note":"a\ndd"}`, "dd", true},
		{"and", "nd", false},
	} {
		if got := ai.NameInText(c.text, c.name); got != c.want {
			t.Errorf("NameInText(%q, %q) = %v, want %v", c.text, c.name, got, c.want)
		}
	}
}

// ReplaceNames：长的先换，标准 UUID 文本里的片段不换，ASCII 姓名只按整词换，单字不换，换进去的文字不再参与匹配。
func TestReplaceNames(t *testing.T) {
	id := "0193aaaa-bbbb-7ccc-8ddd-0123456789ab"
	text := "张小明和张小、" + id + "、Tom、Tommy、李"
	got := ai.ReplaceNames(text, map[string]string{"张小明": "甲（张小）", "张小": "乙", "7ccc": "丙", "Tom": "丁", "李": "戊"})
	want := "甲（张小）和乙、" + id + "、丁、Tommy、李"
	if got != want {
		t.Fatalf("ReplaceNames = %q, want %q", got, want)
	}
}

func TestDeidentifyPureDigitNamesSkipNumericContexts(t *testing.T) {
	book := &fakeBook{codes: []ai.CustomerCode{
		{ID: uuid.New(), Code: "顾客A", Name: "6596"},
		{ID: uuid.New(), Code: "顾客B", Name: "55"},
		{ID: uuid.New(), Code: "顾客C", Name: "16"},
		{ID: uuid.New(), Code: "顾客D", Name: "12"},
		{ID: uuid.New(), Code: "顾客E", Name: "14"},
		{ID: uuid.New(), Code: "顾客F", Name: "11"},
		{ID: uuid.New(), Code: "顾客G", Name: "2026"},
		{ID: uuid.New(), Code: "顾客H", Name: "13"},
		{ID: uuid.New(), Code: "顾客I", Name: "00"},
	}}
	numericTexts := []string{
		"-6596.55",
		"6596.55",
		"14.55",
		"-6596",
		"2026-12-13",
		"11-14",
		"11/14",
		"14:55:00",
		"16%",
		`{"visits":16,"orders":55}`,
		`{"visits": 16, "delta": -6596}`,
		`[16, 55]`,
		`{"amount":"-6596.55","date":"2026-12-13","slash":"11/14","time":"14:55:00","rate":"16%","visits":16,"delta":-6596}`,
	}
	names := []string{"6596", "55", "16", "12", "14", "11", "2026", "13", "00"}
	for _, text := range numericTexts {
		inner := &recordingModel{reply: ai.Message{Role: ai.RoleAssistant, Content: "ok"}}
		_, err := ai.Deidentify(inner, book).Chat(context.Background(), []ai.Message{{
			Role:      ai.RoleTool,
			Content:   text,
			ToolCalls: []ai.ToolCall{{ID: "1", Name: "x", Arguments: text}},
		}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := inner.got[0][0].Content; got != text {
			t.Errorf("numeric text corrupted: %q -> %q", text, got)
		}
		if got := inner.got[0][0].ToolCalls[0].Arguments; got != text {
			t.Errorf("numeric args corrupted: %q -> %q", text, got)
		}
		for _, name := range names {
			if ai.NameInText(text, name) {
				t.Errorf("NameInText(%q, %q) = true, want false", text, name)
			}
		}
		if got := ai.ReplaceNames(text, map[string]string{"6596": "X", "55": "Y", "16": "Z", "12": "W"}); got != text {
			t.Errorf("ReplaceNames(%q) = %q, want unchanged", text, got)
		}
	}
}

func TestDeidentifyPureDigitNamesStillMaskInStringsAndProse(t *testing.T) {
	book := &fakeBook{codes: []ai.CustomerCode{
		{ID: uuid.New(), Code: "顾客A", Name: "6596"},
		{ID: uuid.New(), Code: "顾客B", Name: "55"},
		{ID: uuid.New(), Code: "顾客C", Name: "16"},
	}}
	cases := []struct {
		in   string
		want string
		name string
	}{
		{`{"name":"6596"}`, `{"name":"顾客A"}`, "6596"},
		{`{\"name\":\"6596\"}`, `{\"name\":\"顾客A\"}`, "6596"},
		{`{"name":"6596","delta":-6596.55,"visits":16,"orders":55}`, `{"name":"顾客A","delta":-6596.55,"visits":16,"orders":55}`, "6596"},
		{"顾客6596来了", "顾客顾客A来了", "6596"},
		{"帮 6596 开单", "帮 顾客A 开单", "6596"},
		{"查一下6596的卡", "查一下顾客A的卡", "6596"},
		{"顾客:6596", "顾客:顾客A", "6596"},
		{"6596", "顾客A", "6596"},
		{`{"note":"a\n6596"}`, `{"note":"a\n顾客A"}`, "6596"},
	}
	for _, c := range cases {
		if !ai.NameInText(c.in, c.name) {
			t.Errorf("NameInText(%q, %q) = false, want true", c.in, c.name)
		}
		inner := &recordingModel{reply: ai.Message{
			Role:      ai.RoleAssistant,
			Content:   "顾客A 的余额变动 -6596.55，共 16 次",
			ToolCalls: []ai.ToolCall{{ID: "1", Name: "x", Arguments: `{"name":"顾客A","delta":-6596.55}`}},
		}}
		reply, err := ai.Deidentify(inner, book).Chat(context.Background(), []ai.Message{{
			Role:      ai.RoleTool,
			Content:   c.in,
			ToolCalls: []ai.ToolCall{{ID: "1", Name: "x", Arguments: c.in}},
		}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := inner.got[0][0].Content; got != c.want {
			t.Errorf("content %q -> %q, want %q", c.in, got, c.want)
		}
		if got := inner.got[0][0].ToolCalls[0].Arguments; got != c.want {
			t.Errorf("args %q -> %q, want %q", c.in, got, c.want)
		}
		if wantReply := "6596 的余额变动 -6596.55，共 16 次"; reply.Content != wantReply {
			t.Errorf("reply = %q, want %q", reply.Content, wantReply)
		}
		if wantArgs := `{"delta":-6596.55,"name":"6596"}`; reply.ToolCalls[0].Arguments != wantArgs {
			t.Errorf("reply args = %q, want %q", reply.ToolCalls[0].Arguments, wantArgs)
		}
	}
	// 非纯数字的 ASCII 姓名不受数值上下文限制，仍按整词去标识。
	for in, want := range map[string]string{
		"-dd":  "-顾客A",
		"dd%":  "顾客A%",
		"1.dd": "1.顾客A",
	} {
		sent, _ := chatWith(t, "dd", []ai.Message{{Role: ai.RoleUser, Content: in}})
		if sent[0].Content != want {
			t.Errorf("non-digit ASCII %q -> %q, want %q", in, sent[0].Content, want)
		}
	}
}

func TestDeidentifyMasksAlternatePhoneFormats(t *testing.T) {
	book := &fakeBook{}
	for _, phone := range []string{"１３８００１３８０００", "138.0013.8000", "138 00138000", "138_0013_8000"} {
		inner := &recordingModel{reply: ai.Message{Role: ai.RoleAssistant, Content: "ok"}}
		_, err := ai.Deidentify(inner, book).Chat(context.Background(), []ai.Message{{Role: ai.RoleTool, Content: "备注 电话 " + phone + " 到店"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		got := inner.got[0][0].Content
		if strings.Contains(got, phone) || !strings.Contains(got, "****") {
			t.Errorf("phone %q reached the model unmasked: %q", phone, got)
		}
	}
}

// 流式调用中途失败时，去标识流还原器滞留的半截代号前缀（如「顾客」）不能刷给前端；成功时正常还原并刷出。
func TestDeidentifyStreamDoesNotFlushPartialCodeOnError(t *testing.T) {
	book := &fakeBook{codes: []ai.CustomerCode{{ID: uuid.New(), Code: "顾客A", Name: "张三"}}}
	wantErr := &ai.ModelError{Status: 500}
	inner := aitest.Func(func(ctx context.Context, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if delta := ai.DeltaFrom(ctx); delta != nil {
			delta("你好，顾客")
		}
		return ai.Message{}, wantErr
	})
	var got strings.Builder
	ctx := ai.WithDelta(context.Background(), func(s string) { got.WriteString(s) })
	_, err := ai.Deidentify(inner, book).Chat(ctx, []ai.Message{{Role: ai.RoleUser, Content: "张三"}}, nil)
	if err != wantErr {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
	if got.String() != "你好，" {
		t.Fatalf("streamed deltas on error = %q, want %q (must not flush held code prefix)", got.String(), "你好，")
	}

	// 成功结束时末尾滞留的代号会正常还原并刷出。
	okInner := aitest.Func(func(ctx context.Context, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if delta := ai.DeltaFrom(ctx); delta != nil {
			delta("你好，顾客")
			delta("A")
		}
		return ai.Message{Role: ai.RoleAssistant, Content: "你好，顾客A"}, nil
	})
	got.Reset()
	reply, err := ai.Deidentify(okInner, book).Chat(ctx, []ai.Message{{Role: ai.RoleUser, Content: "张三"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != "你好，张三" || reply.Content != "你好，张三" {
		t.Fatalf("streamed=%q reply=%q, want 你好，张三", got.String(), reply.Content)
	}
}
