package ai

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

func TestUncheckedNumbersFindsOnlyNumbersOutsideTheFacts(t *testing.T) {
	facts := map[string]bool{}
	AddFactNumbers(`{"received":"280.00","receivable":"300.00","count":3}`, facts)
	cases := []struct {
		name, text string
		want       []string
	}{
		{"all found", "实收 280 元，应收 300.0 元，3 单", []string{}},
		{"invented number", "实收 310 元", []string{"310"}},
		{"reports the written form once", "310.00 元，还有 310 元", []string{"310.00"}},
		{"full-width digits", "实收 ３１０ 元", []string{"310"}},
		{"thousands separator", "实收 1,280 元", []string{"1,280"}},
		{"plain small numbers are checked", "来了 7 位客人", []string{"7"}},
		{"trailing comma belongs to the sentence", "实收 280, 应收 300, 共 9 单", []string{"9"}},
	}
	for _, tc := range cases {
		if got := UncheckedNumbers(tc.text, facts); !slices.Equal(got, tc.want) {
			t.Errorf("%s: UncheckedNumbers(%q) = %v, want %v", tc.name, tc.text, got, tc.want)
		}
	}
}

func TestUncheckedNumbersExemptsDatesTimesAndListMarkers(t *testing.T) {
	exempt := []string{
		"2026-12-03", "2026/12/3", "2026年12月3日", "2026年12月", "2026年", "12月3日", "12月", "3日", "3号",
		"10:30", "10：30", "09:05:30", "3点", "3点半", "3点20分", "周3", "星期3",
		"1. 开单\n2、收银\n3) 对账\n(4) 结账\n（5）收工",
		"- 1. 开单\n* 2. 收银\n**3.** 对账\n4）结账\n  - (5) 收工\n- **6.** 收尾",
		"2026-12-03, 共", "今天是 12月3日 10:30，",
	}
	for _, text := range exempt {
		if got := UncheckedNumbers(text, nil); len(got) != 0 {
			t.Errorf("UncheckedNumbers(%q) = %v, want none", text, got)
		}
	}
	// 豁免只给日期、时间和行首序号：写在它们旁边的金额照样核对。
	for text, want := range map[string][]string{
		"3点20分，实收 300 元":   {"300"},
		"1. 实收 300 元":      {"300"},
		"1.5 万":            {"1.5"},
		"300日":             {"300"},
		"共 3 单，2026-12-03": {"3"},
		"20分钟":             {"20"},
		"实收 300 元（2.）":     {"300", "2"},
		"2026年 300 元":      {"300"},
		"先说 3、再说 4":        {"3", "4"},
	} {
		if got := UncheckedNumbers(text, nil); !slices.Equal(got, want) {
			t.Errorf("UncheckedNumbers(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestAddFactNumbersSkipsUUIDsAndHistoryRules(t *testing.T) {
	facts := map[string]bool{}
	AddFactNumbers(`{"id":"3f2b8c1a-1234-4abc-9def-0123456789ab","amount":"88.50"}`, facts)
	if !facts["88.5"] || facts["1234"] || facts["3"] {
		t.Fatalf("facts = %v, want only 88.5", facts)
	}
	history := []Message{
		{Role: RoleUser, Content: "目标 500 单"},
		{Role: RoleAssistant, Content: "上月 720 元"},
		{Role: RoleAssistant, Content: AppendUnverified("以前说 888 元", []string{"888"})},
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "c", Name: "t", Arguments: `{"limit":61}`}}},
		{Role: RoleTool, Content: `{"paid":"12.00"}`},
		{Role: RoleUser, Content: NumberBounceNotice([]string{"999"})},
		{Role: RoleCompaction, Summary: "摘要里有 41", Request: "请求里有 42"},
	}
	withReplies, withoutReplies := map[string]bool{}, map[string]bool{}
	AddHistoryNumbers(history, true, withReplies)
	AddHistoryNumbers(history, false, withoutReplies)
	for _, number := range []string{"500", "720", "12", "41", "42"} {
		if !withReplies[number] {
			t.Errorf("replies=true: %s missing", number)
		}
	}
	for _, number := range []string{"888", "61", "999"} {
		if withReplies[number] || withoutReplies[number] {
			t.Errorf("%s must not be a fact", number)
		}
	}
	if withoutReplies["720"] || !withoutReplies["500"] {
		t.Errorf("replies=false: facts = %v", withoutReplies)
	}
}

func TestBounceNoticeIsARunNotice(t *testing.T) {
	notice := Message{Role: RoleUser, Content: NumberBounceNotice([]string{"300"})}
	if !strings.HasPrefix(notice.Content, NoticePrefix) || !strings.Contains(notice.Content, "300") {
		t.Fatalf("notice = %q", notice.Content)
	}
	for _, want := range []string{"员工看不到之前的回答", "直接给出改正后的完整回答", "不要提及之前的回答", "不要道歉", "不要说重新核对过"} {
		if !strings.Contains(notice.Content, want) {
			t.Errorf("notice lacks %q: %q", want, notice.Content)
		}
	}
	if !strings.HasSuffix(notice.Content, BounceAnswerDirectly) {
		t.Errorf("notice must end with the answer-directly request: %q", notice.Content)
	}
	chat := &Chat{}
	for name, request := range map[string]func(Message) bool{"nil": nil, "custom": func(Message) bool { return true }} {
		filter := chat.notNotice(request)
		if filter(notice) {
			t.Errorf("%s: a bounce notice counted as the current request", name)
		}
		if !filter(Message{Role: RoleUser, Content: "今天实收多少"}) {
			t.Errorf("%s: an employee message was not a request", name)
		}
	}
}

// numberModel 按脚本回复，并记下每次收到的消息。
type numberModel struct {
	mu      sync.Mutex
	replies []Message
	seen    [][]Message
	onCall  func(call int)
}

func (m *numberModel) Chat(_ context.Context, messages []Message, _ []ops.Tool) (Message, error) {
	m.mu.Lock()
	m.seen = append(m.seen, slices.Clone(messages))
	call := len(m.seen)
	reply := m.replies[min(call, len(m.replies))-1]
	hook := m.onCall
	m.mu.Unlock()
	if hook != nil {
		hook(call)
	}
	return reply, nil
}

func (m *numberModel) calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.seen)
}

func reportCall(id string) Message {
	return Message{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: id, Name: "get_report", Arguments: "{}"}}}
}

func say(text string) Message { return Message{Role: RoleAssistant, Content: text} }

// numberChat 组一个不连数据库的 Chat：get_report 是调用方附加的工具，结果里应收 300、实收 280。
func numberChat(model Model, result string) *Chat {
	chat := NewChat(ops.NewRegistry(nil, nil, time.Now), func() Model { return model }, time.Now, nil)
	return chat.WithExtension(Extension{
		Tools: []ops.Tool{{Name: "get_report", Description: "日报", Parameters: map[string]any{"type": "object"}}},
		Call: func(context.Context, string, string) (json.RawMessage, error) {
			return json.RawMessage(result), nil
		},
	})
}

const reportResult = `{"receivable":"300.00","received":"280.00"}`

func askNumbers(t *testing.T, chat *Chat, history ...Message) Answer {
	t.Helper()
	answer, err := chat.Ask(context.Background(), ops.Caller{}, nil, history)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

func TestAskBouncesAnAnswerWithANumberTheToolsDidNotReturn(t *testing.T) {
	model := &numberModel{replies: []Message{reportCall("c1"), say("今天实收 310 元。"), say("今天实收 280 元。")}}
	var events []StreamEvent
	chat := numberChat(model, reportResult).WithStream(func(event StreamEvent) { events = append(events, event) })
	answer := askNumbers(t, chat, Message{Role: RoleUser, Content: "今天实收多少？"})
	if answer.Reply != "今天实收 280 元。" || strings.Contains(answer.Reply, UnverifiedMarker) {
		t.Fatalf("reply = %q, want the corrected answer without a marker", answer.Reply)
	}
	if model.calls() != 3 {
		t.Fatalf("model calls = %d, want 3", model.calls())
	}
	last := model.seen[2][len(model.seen[2])-1]
	if last.Role != RoleUser || last.Content != NumberBounceNotice([]string{"310"}) || !strings.HasPrefix(last.Content, NoticePrefix) {
		t.Fatalf("the request after the bounce ends with %+v", last)
	}
	resets := 0
	for _, event := range events {
		if event.Kind == StreamReset {
			resets++
		}
	}
	if resets != 1 {
		t.Fatalf("stream resets = %d, want 1 (the bounced turn is dropped from the page)", resets)
	}
}

func TestAskMarksNumbersStillUncheckedAfterTwoBounces(t *testing.T) {
	model := &numberModel{replies: []Message{say("实收 300 元。")}}
	answer := askNumbers(t, numberChat(model, reportResult), Message{Role: RoleUser, Content: "今天营业了吗"})
	if want := "实收 300 元。\n\n以下数字未核对：300"; answer.Reply != want {
		t.Fatalf("reply = %q, want %q", answer.Reply, want)
	}
	if model.calls() != 1+MaxNumberBounces {
		t.Fatalf("model calls = %d, want %d", model.calls(), 1+MaxNumberBounces)
	}
}

func TestAskDoesNotBounceDatesTimesAndListMarkers(t *testing.T) {
	reply := "2026年12月3日 10:30 的情况：\n1. 先开单\n2、再收银\n(3) 周5 3点20分对账，12月3日收工"
	model := &numberModel{replies: []Message{say(reply)}}
	answer := askNumbers(t, numberChat(model, reportResult), Message{Role: RoleUser, Content: "说说"})
	if answer.Reply != reply || model.calls() != 1 {
		t.Fatalf("reply = %q after %d calls, want it untouched after 1", answer.Reply, model.calls())
	}
}

func TestAskAcceptsNumbersFromTheEmployeeAndEarlierReplies(t *testing.T) {
	history := []Message{
		{Role: RoleUser, Content: "这个月目标是 500 单"},
		{Role: RoleAssistant, Content: "上个月做了 720 单。"},
		{Role: RoleUser, Content: "两个数都再说一遍"},
	}
	model := &numberModel{replies: []Message{say("目标 500 单，上个月 720 单。")}}
	answer := askNumbers(t, numberChat(model, reportResult), history...)
	if answer.Reply != "目标 500 单，上个月 720 单。" || model.calls() != 1 {
		t.Fatalf("reply = %q after %d calls", answer.Reply, model.calls())
	}
}

func TestAskDoesNotTrustAnEarlierReplyThatCarriesTheMarker(t *testing.T) {
	history := []Message{
		{Role: RoleUser, Content: "说一个数"},
		{Role: RoleAssistant, Content: AppendUnverified("今天来了 888 位。", []string{"888"})},
		{Role: RoleUser, Content: "再说一遍"},
	}
	model := &numberModel{replies: []Message{say("今天来了 888 位。"), say("我没有查到这个数。")}}
	answer := askNumbers(t, numberChat(model, reportResult), history...)
	if answer.Reply != "我没有查到这个数。" || model.calls() != 2 {
		t.Fatalf("reply = %q after %d calls, want the 888 bounced once", answer.Reply, model.calls())
	}
	// 标注里的数字自己也不是事实：被打回消息列出的就是 888，不是别的。
	if last := model.seen[1][len(model.seen[1])-1]; last.Content != NumberBounceNotice([]string{"888"}) {
		t.Fatalf("bounce = %q", last.Content)
	}
}

func TestAskCountsALongToolResultInFull(t *testing.T) {
	// 工具结果超过 MaxToolResultRunes 时进上下文的只有前面一部分，但回答里的数字仍可以引用全文。
	result := `{"note":"` + strings.Repeat("字", MaxToolResultRunes+500) + `","received":"4321.00"}`
	model := &numberModel{replies: []Message{reportCall("c1"), say("实收 4321 元。")}}
	answer := askNumbers(t, numberChat(model, result), Message{Role: RoleUser, Content: "实收多少"})
	if answer.Reply != "实收 4321 元。" || model.calls() != 2 {
		t.Fatalf("reply = %q after %d calls", answer.Reply, model.calls())
	}
}

func TestAskDoesNotBounceDuringWrapUp(t *testing.T) {
	var offset atomic.Int64
	model := &numberModel{replies: []Message{reportCall("c1"), say("实收 310 元。")}}
	model.onCall = func(call int) {
		if call == 1 {
			offset.Store(int64(100 * time.Second)) // 对话期限 120 秒，余量 30 秒：第二次调模型前进软收尾
		}
	}
	chat := numberChat(model, reportResult).WithGuard(GuardConfig{
		Margin: 30 * time.Second,
		Clock:  func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }, //nolint:forbidigo // 假时钟加偏移，不是业务时刻。
	}, GuardConfig{})
	answer := askNumbers(t, chat, Message{Role: RoleUser, Content: "今天实收多少"})
	if model.calls() != 2 {
		t.Fatalf("model calls = %d, want 2 (no bounce while wrapping up)", model.calls())
	}
	if want := ConversationIncompletePrefix + "实收 310 元。\n\n以下数字未核对：310"; answer.Reply != want {
		t.Fatalf("reply = %q, want %q", answer.Reply, want)
	}
}

const orderResult = `{"receivable":"300.00","paid":"280.00"}`

func TestAskBouncesReceivableSaidAsReceived(t *testing.T) {
	model := &numberModel{replies: []Message{reportCall("c1"), say("今天实收 300 元。"), say("今天实收 280 元。")}}
	answer := askNumbers(t, numberChat(model, orderResult), Message{Role: RoleUser, Content: "今天实收多少？"})
	if answer.Reply != "今天实收 280 元。" || model.calls() != 3 {
		t.Fatalf("reply = %q after %d calls, want the corrected answer without a marker after 3 calls", answer.Reply, model.calls())
	}
	last := model.seen[2][len(model.seen[2])-1]
	if !strings.HasPrefix(last.Content, NoticePrefix) || !strings.Contains(last.Content, "300 在工具结果里是应收，不是实收") {
		t.Fatalf("bounce = %q", last.Content)
	}
	// 一直说错就走同一条标注：打回两次后列出这个数字。
	model = &numberModel{replies: []Message{reportCall("c1"), say("实收 300 元。")}}
	answer = askNumbers(t, numberChat(model, orderResult), Message{Role: RoleUser, Content: "今天实收多少？"})
	if want := "实收 300 元。\n\n以下数字未核对：300"; answer.Reply != want || model.calls() != 1+1+MaxNumberBounces {
		t.Fatalf("reply = %q after %d calls", answer.Reply, model.calls())
	}
}

func TestAskDoesNotBounceNumbersThatAreBothOrLabeledElsewhere(t *testing.T) {
	for name, result := range map[string]string{
		"fully paid":        `{"receivable":"300.00","paid":"300.00"}`,
		"correct term":      `{"receivable":"300.00","paid":"280.00"}`,
		"key suffix actual": `{"receivable":"300.00","cash_actual":"300.00"}`,
	} {
		model := &numberModel{replies: []Message{reportCall("c1"), say("实收 300 元。")}}
		if name == "correct term" {
			model.replies[1] = say("应收 300 元，实收 280 元。")
		}
		answer := askNumbers(t, numberChat(model, result), Message{Role: RoleUser, Content: "多少"})
		if model.calls() != 2 || strings.Contains(answer.Reply, UnverifiedMarker) {
			t.Errorf("%s: reply = %q after %d calls, want no bounce", name, answer.Reply, model.calls())
		}
	}
}

func TestNumberFactsCheckAttribution(t *testing.T) {
	facts := NewNumberFacts()
	facts.AddText("店长说过 77")
	facts.AddTool(`{"receivable":"300.00","paid":"280.00","due":"41.00","paid_amount":"77.00","note":"x"}`)
	facts.AddTool(`not json 19`)
	cases := []struct {
		text string
		want []string
	}{
		{"实收 300", []string{"300"}},
		{"实收：¥300.00", []string{"300.00"}},
		{"实收金额是 300 元", []string{"300"}},
		{"应收 280", []string{"280"}},
		{"应收为 280，实收 41", []string{"280", "41"}},
		{"实收 280，应收 300", []string{}},
		{"应收 77", []string{}},         // 77 在工具结果里是实收，但员工的话里也有，不判
		{"实收 19", []string{}},         // 非 JSON 的工具结果算无标签
		{"实收了不少，大约有 300", []string{}}, // 窗口外不判
		{"实收\n300", []string{}},       // 换行隔开不判
	}
	for _, tc := range cases {
		problems := facts.Check(tc.text)
		if len(problems.Missing) != 0 || !slices.Equal(problems.Misattributed, tc.want) {
			t.Errorf("Check(%q) = %+v, want misattributed %v", tc.text, problems, tc.want)
		}
	}
	if got := facts.Check("应收 280").Notes; !slices.Equal(got, []string{"280 在工具结果里是实收，不是应收"}) {
		t.Errorf("notes = %v", got)
	}
	if got := facts.Check("实收 300 和 999"); !slices.Equal(got.Numbers(), []string{"999", "300"}) {
		t.Errorf("numbers = %v, want the missing one first", got.Numbers())
	}
}

func TestNumberFactsCheckActualSuffixKeys(t *testing.T) {
	facts := NewNumberFacts()
	facts.AddTool(`{"receivable":"300.00","cash_actual":"280.00"}`)
	if got := facts.Check("应收 280").Misattributed; !slices.Equal(got, []string{"280"}) {
		t.Fatalf("misattributed = %v, want 280 (a *_actual key is received)", got)
	}
}

func TestNumberFactsUnlabeledOccurrencesDoNotClearAnAttribution(t *testing.T) {
	order := `{"receivable":"128.00","paid":"90.00","items":[{"price":"128.00"}],"payments":[{"method":"cash","amount":"90.00"}]}`
	facts := NewNumberFacts()
	facts.AddTool(order)
	if got := facts.Check("实收 128").Misattributed; !slices.Equal(got, []string{"128"}) {
		t.Fatalf("misattributed = %v, want 128 (the line price must not clear it)", got)
	}
	if got := facts.Check("实收 90，应收 128").Misattributed; len(got) != 0 {
		t.Fatalf("misattributed = %v, want none", got)
	}
	// 全款结清的单：应收等于实收，两种说法都对。
	paid := NewNumberFacts()
	paid.AddTool(`{"receivable":"128.00","paid":"128.00","items":[{"price":"128.00"}]}`)
	if got := paid.Check("实收 128，应收 128").Misattributed; len(got) != 0 {
		t.Fatalf("fully paid order flagged: %v", got)
	}
	// 员工自己说过的数不判。
	said := NewNumberFacts()
	said.AddText("我记得是 128")
	said.AddTool(order)
	if got := said.Check("实收 128").Misattributed; len(got) != 0 {
		t.Fatalf("a number the employee said was flagged: %v", got)
	}
}

func TestNumberFactsPaymentsAmountIsReceivedAndUnstatedTermIsNotJudged(t *testing.T) {
	flagged := func(tool, text string) []string {
		facts := NewNumberFacts()
		facts.AddTool(tool)
		return facts.Check(text).Misattributed
	}
	// 订单只有 receivable，实收在 payments[].amount 里：全款结清，两种说法都对。
	if got := flagged(`{"receivable":"88.00","items":[{"price":"88.00"}],"payments":[{"method":"cash","amount":"88.00"}]}`, "应收 ¥88.00；实收 ¥88.00"); len(got) != 0 {
		t.Errorf("paid in full flagged: %v", got)
	}
	// 工具结果里一个实收的数字都没有：无从比较，不判。
	if got := flagged(`{"receivable":"88.00","payments":[]}`, "实收 88"); len(got) != 0 {
		t.Errorf("unstated term flagged: %v", got)
	}
	// 同样，没有任何应收的数字时「应收」不判。
	if got := flagged(`{"paid":"88.00"}`, "应收 88"); len(got) != 0 {
		t.Errorf("unstated receivable flagged: %v", got)
	}
	// 评审的例子：行项目价格 128 不能抵消，payments 里有实收 90，所以实收 128 仍然张冠李戴。
	if got := flagged(`{"receivable":"128.00","items":[{"price":"128.00"}],"payments":[{"amount":"90.00"}]}`, "实收 128"); !slices.Equal(got, []string{"128"}) {
		t.Errorf("misattributed = %v, want 128", got)
	}
	// 只有 payments 下的 amount 算实收，别处的 amount 不算。
	if got := flagged(`{"receivable":"128.00","groupbuy":[{"amount":"40.00"}]}`, "应收 128，实收 128"); len(got) != 0 {
		t.Errorf("amount outside payments counted as received: %v", got)
	}
}

func TestNumberFactsEveryTermKeyCounts(t *testing.T) {
	for _, key := range []string{"paid", "paid_amount", "actual", "cash_actual", "wechat_actual"} {
		facts := NewNumberFacts()
		facts.AddTool(`{"` + key + `":"55.00","receivable":"1.00"}`)
		if got := facts.Check("应收 55").Misattributed; !slices.Equal(got, []string{"55"}) {
			t.Errorf("key %s: 应收 55 misattributed = %v, want [55]", key, got)
		}
		if got := facts.Check("实收 55").Misattributed; len(got) != 0 {
			t.Errorf("key %s: 实收 55 flagged: %v", key, got)
		}
	}
	for _, key := range []string{"receivable", "due"} {
		facts := NewNumberFacts()
		facts.AddTool(`{"` + key + `":"66.00","paid":"2.00"}`)
		if got := facts.Check("实收 66").Misattributed; !slices.Equal(got, []string{"66"}) {
			t.Errorf("key %s: 实收 66 misattributed = %v, want [66]", key, got)
		}
		if got := facts.Check("应收 66").Misattributed; len(got) != 0 {
			t.Errorf("key %s: 应收 66 flagged: %v", key, got)
		}
	}
}

func TestAddHistorySkipsEchoToolResults(t *testing.T) {
	history := []Message{
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "r1", Name: "remind_me", Arguments: `{"body":"约 777 元"}`}, {ID: "g1", Name: "get_x", Arguments: "{}"}}},
		{Role: RoleTool, ToolCallID: "r1", Content: "提醒里的数字 777 没有找到"},
		{Role: RoleTool, ToolCallID: "g1", Content: `{"paid":"88.00","receivable":"99.00"}`},
	}
	facts := NewNumberFacts()
	facts.AddHistory(history, false, map[string]bool{"remind_me": true})
	if got := facts.Check("共 777 和 88").Missing; !slices.Equal(got, []string{"777"}) {
		t.Fatalf("missing = %v, want only 777", got)
	}
	if got := facts.Check("应收 88").Misattributed; !slices.Equal(got, []string{"88"}) {
		t.Fatalf("an earlier tool result lost its labels: %v", got)
	}
}
