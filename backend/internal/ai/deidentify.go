package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/privacy"
)

// 去标识（工单 #491）：店主定的口径是顾客数据去掉姓名和手机号后才能发外部模型。
// 所有发往模型的请求都经过 Deidentify 包的模型：顾客姓名换成会话内稳定的代号（「顾客A」），文字里的手机号一律打码；
// 模型的回复（文字和工具参数）在同一处把代号换回真名。所以会话、草稿、给人看的回答里存的和看到的都是真名，
// 只有离开本机的那一份是代号；工具、视图、存档、会话原文都不用知道这件事。

// CodePrefix 是顾客代号的固定开头；代号是它加大写字母：顾客A … 顾客Z、顾客AA、顾客AB …
const CodePrefix = "顾客"

// CustomerCodeFor 返回第 n 个（从 1 起）顾客的代号：A 到 Z，之后 AA、AB …（二十六进制，无零）。
func CustomerCodeFor(n int) string {
	var letters []byte
	for n > 0 {
		n--
		letters = append([]byte{byte('A' + n%26)}, letters...)
		n /= 26
	}
	return CodePrefix + string(letters)
}

// minDeidentifiedNameRunes 是会被换成代号的姓名的最短长度：单字的名字（「李」）会误伤正文，不换。
const minDeidentifiedNameRunes = 2

// CustomerCode 是一位顾客在一个归属（后台会话或员工对话）里的代号和当前真名。只有 ID 和 Code 会落库，Name 每次从顾客档案读。
type CustomerCode struct {
	ID   uuid.UUID
	Code string
	Name string
}

// CodeBook 是一个归属里「顾客编号 → 代号」的账本；实现自己绑定归属和门店。
type CodeBook interface {
	// Resolve 给本门店、还没有代号的顾客各分配一个代号（已有的不变）：ids 是请求里出现的顾客编号（不是顾客的编号忽略），
	// text 是请求里的全部文字，姓名（至少两个字）出现在里面的顾客也分配，这样没有编号的人名也换得掉。
	// 返回本归属下已分配的全部代号，带顾客当前的姓名。
	Resolve(ctx context.Context, ids []uuid.UUID, text string) ([]CustomerCode, error)
}

// Deidentify 把 inner 包成发往外部模型前去标识的模型。exempt 判断哪些消息原样发（员工自己说的话）；nil 表示没有。
// 这是唯一的去标识点：调用方给的消息（历史、事件、记忆、工具结果、草稿说明、摘要）都在这里一并处理。
func Deidentify(inner Model, book CodeBook, exempt func(Message) bool) Model {
	if inner == nil || book == nil {
		return inner
	}
	return &deidentifiedModel{inner: inner, book: book, exempt: exempt}
}

type deidentifiedModel struct {
	inner  Model
	book   CodeBook
	exempt func(Message) bool
}

// ModelName 透传内部模型的名字。
func (m *deidentifiedModel) ModelName() string {
	if named, ok := m.inner.(NamedModel); ok {
		return named.ModelName()
	}
	return ""
}

var uuidInText = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// Chat 先把请求去标识再交给内部模型，回复里的代号换回真名。去标识失败就不发请求（宁可这次提问失败，也不把真名发出去）。
func (m *deidentifiedModel) Chat(ctx context.Context, messages []Message, tools []ops.Tool) (Message, error) {
	codes, err := m.resolve(ctx, messages)
	if err != nil {
		return Message{}, fmt.Errorf("ai: de-identify request: %w", err)
	}
	table := newCodeTable(codes)
	out := make([]Message, len(messages))
	for i, message := range messages {
		out[i] = message
		if m.exempt != nil && m.exempt(message) {
			continue
		}
		out[i] = table.hide(message)
	}
	if delta := DeltaFrom(ctx); delta != nil {
		stream := table.restorer()
		ctx = WithDelta(ctx, func(text string) {
			if shown := stream.write(text); shown != "" {
				delta(shown)
			}
		})
		defer func() {
			if rest := stream.flush(); rest != "" {
				delta(rest)
			}
		}()
	}
	reply, err := m.inner.Chat(ctx, out, tools)
	if err != nil {
		return reply, err
	}
	return table.show(reply), nil
}

// resolve 取得发这次请求要用的代号表：每次请求都问一遍账本（请求里的编号和文字里的姓名），
// 所以一轮运行中途改了名、记忆里召回的旧名字，都按这一刻的档案换。已有的代号账本不会改。
func (m *deidentifiedModel) resolve(ctx context.Context, messages []Message) ([]CustomerCode, error) {
	var ids []uuid.UUID
	seen := map[uuid.UUID]bool{}
	var body strings.Builder
	for _, message := range messages {
		for _, text := range messageTexts(message) {
			body.WriteString(text)
			body.WriteByte('\n')
			for _, found := range uuidInText.FindAllString(text, -1) {
				if id, err := uuid.Parse(found); err == nil && !seen[id] {
					seen[id] = true
					ids = append(ids, id)
				}
			}
		}
	}
	text := body.String()
	// 工具参数是 JSON，姓名里的引号和反斜杠带着转义；再附一份去掉转义的，名字带引号的顾客也找得到。
	text += jsonUnescape.Replace(text)
	return m.book.Resolve(ctx, ids, text)
}

var jsonUnescape = strings.NewReplacer(`\"`, `"`, `\\`, `\`)

func messageTexts(message Message) []string {
	texts := []string{message.Content, message.Summary, message.Request}
	for _, call := range message.ToolCalls {
		texts = append(texts, call.Arguments)
	}
	return texts
}

// codeTable 是一次请求用的替换表：姓名换代号（去标识，最长的先换）、整段代号换姓名（还原）。
type codeTable struct {
	hideNames *strings.Replacer
	names     map[string]string // 代号 → 真名（只含有姓名的）
}

// codeToken 匹配整段代号：「顾客」加连续的大写字母。还原只认整段正好是已分配代号的，所以「顾客AAPI」不会被读成「顾客AA」加「PI」。
var codeToken = regexp.MustCompile(`顾客[A-Z]+`)

// showCodes 把文字里的整段代号换回真名。
func (t codeTable) showCodes(text string) string {
	if len(t.names) == 0 {
		return text
	}
	return codeToken.ReplaceAllStringFunc(text, func(token string) string {
		if name, ok := t.names[token]; ok {
			return name
		}
		return token
	})
}

func newCodeTable(codes []CustomerCode) codeTable {
	type pair struct{ from, to string }
	var hide []pair
	names := map[string]string{}
	taken := map[string]bool{}
	for _, c := range codes {
		name := strings.TrimSpace(c.Name)
		if utf8.RuneCountInString(name) >= minDeidentifiedNameRunes && !taken[name] {
			taken[name] = true
			hide = append(hide, pair{name, c.Code})
			// JSON 文本里的姓名可能带转义（引号、反斜杠）；换掉转义写法的，免得漏。
			if quoted, err := json.Marshal(name); err == nil {
				if escaped := string(quoted[1 : len(quoted)-1]); escaped != name {
					hide = append(hide, pair{escaped, c.Code})
				}
			}
		}
		if name != "" {
			names[c.Code] = name
		}
	}
	sort.SliceStable(hide, func(i, j int) bool {
		return utf8.RuneCountInString(hide[i].from) > utf8.RuneCountInString(hide[j].from)
	})
	args := make([]string, 0, len(hide)*2)
	for _, p := range hide {
		args = append(args, p.from, p.to)
	}
	return codeTable{hideNames: strings.NewReplacer(args...), names: names}
}

// hide 是一条发出去的消息的去标识：姓名换代号；不是模型自己说的话（assistant 以外）再把文字里的手机号打码。
func (t codeTable) hide(message Message) Message {
	message.Content = t.hideText(message.Content, message.Role != RoleAssistant)
	message.Summary = t.hideText(message.Summary, true)
	message.Request = t.hideText(message.Request, true)
	if len(message.ToolCalls) > 0 {
		calls := make([]ToolCall, len(message.ToolCalls))
		copy(calls, message.ToolCalls)
		for i := range calls {
			calls[i].Arguments = t.hideNames.Replace(calls[i].Arguments)
		}
		message.ToolCalls = calls
	}
	return message
}

func (t codeTable) hideText(text string, maskPhones bool) string {
	text = t.hideNames.Replace(text)
	if maskPhones {
		text = privacy.MaskPhonesInText(text)
	}
	return text
}

// show 是模型回复的还原：文字里的代号换回真名，工具参数里的字符串字段也是（编号字段和非字符串原样不动）。
func (t codeTable) show(message Message) Message {
	message.Content = t.showCodes(message.Content)
	if len(message.ToolCalls) > 0 {
		calls := make([]ToolCall, len(message.ToolCalls))
		copy(calls, message.ToolCalls)
		for i := range calls {
			calls[i].Arguments = RestoreCodes(calls[i].Arguments, t.showCodes)
		}
		message.ToolCalls = calls
	}
	return message
}

// RestoreCodes 把 JSON 参数里字符串字段中的代号换回真名（restore 是文字替换函数）。
// 键名是 id、以 _id 结尾或以 ids 结尾的字段（编号）、数字、布尔、空值都原样不动，换回之后参数的含义不变；不是合法 JSON 的原样返回。
func RestoreCodes(arguments string, restore func(string) string) string {
	decoder := json.NewDecoder(strings.NewReader(arguments))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil || decoder.More() {
		return arguments
	}
	changed := false
	value = restoreValue(value, false, restore, &changed)
	if !changed {
		return arguments
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return arguments
	}
	return strings.TrimSuffix(out.String(), "\n")
}

func restoreValue(value any, idField bool, restore func(string) string, changed *bool) any {
	switch v := value.(type) {
	case string:
		if idField {
			return v
		}
		if restored := restore(v); restored != v {
			*changed = true
			return restored
		}
		return v
	case []any:
		for i := range v {
			v[i] = restoreValue(v[i], idField, restore, changed)
		}
		return v
	case map[string]any:
		for key, item := range v {
			v[key] = restoreValue(item, idField || isIDKey(key), restore, changed)
		}
		return v
	}
	return value
}

func isIDKey(key string) bool {
	return key == "id" || strings.HasSuffix(key, "_id") || strings.HasSuffix(key, "ids")
}

// codeStream 是流式文字的还原：代号可能被切在两段之间，末尾可能是代号开头的那一截先扣下，等下一段再换。
type codeStream struct {
	table codeTable
	held  string
}

func (t codeTable) restorer() *codeStream { return &codeStream{table: t} }

// partialCode 匹配文字末尾可能是代号开头的一截：「顾」「顾客」「顾客」后跟若干大写字母。
var partialCode = regexp.MustCompile(`顾(客[A-Z]*)?$`)

func (s *codeStream) write(text string) string {
	buffer := s.held + text
	cut := len(buffer)
	if loc := partialCode.FindStringIndex(buffer); loc != nil {
		cut = loc[0]
	}
	s.held = buffer[cut:]
	return s.table.showCodes(buffer[:cut])
}

func (s *codeStream) flush() string {
	rest := s.held
	s.held = ""
	return s.table.showCodes(rest)
}
