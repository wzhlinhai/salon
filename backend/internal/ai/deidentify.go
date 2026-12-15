package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/aitrace"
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
func CustomerCodeFor(n int) string { return CodePrefix + letterCode(n) }

// letterCode 把第 n 个（从 1 起）编号写成 A 到 Z、AA、AB … 的字母串。
func letterCode(n int) string {
	var letters []byte
	for n > 0 {
		n--
		letters = append([]byte{byte('A' + n%26)}, letters...)
		n /= 26
	}
	return string(letters)
}

// minDeidentifiedNameRunes 是会被换成代号的姓名的最短长度：单字的名字（「李」）会误伤正文，不换。
const minDeidentifiedNameRunes = 2

// CustomerCode 是一位顾客在一个归属（后台会话或员工对话）里的代号和当前真名。只有 ID 和 Code 会落库，Name 每次从顾客档案读。
type CustomerCode struct {
	ID      uuid.UUID
	Code    string
	Name    string
	Aliases []string // 顾客的别名（工单 #618）：和姓名一样换成同一个代号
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
	people, err := m.peopleFor(ctx, table, messages)
	if err != nil {
		return Message{}, fmt.Errorf("ai: de-identify request: %w", err)
	}
	table.people = people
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
	// 追踪的正文开关打开时，发给模型的 out 仍按 exempt 保留员工原话，
	// 但放进 span 的 traced 对每条消息都去标识（不豁免），避免员工输入的顾客姓名和手机号写进追踪存储（#619）。
	var traceTable codeTable
	if aitrace.CaptureContent() {
		traceTable = table.forTrace()
		traced := make([]Message, len(messages))
		for i, message := range messages {
			// 追踪正文不沿用发送时的豁免：员工原话里的姓名、手机号和工具参数也要去标识。
			traced[i] = traceTable.hide(message)
		}
		traceRequest(ctx, traced)
	}
	reply, err := m.inner.Chat(ctx, out, tools)
	if err != nil {
		return reply, err
	}
	if aitrace.CaptureContent() {
		// 模型可能复述员工原话里的姓名和手机号，输出正文及工具参数同样按去标识后的副本入 span。
		traceReply(ctx, traceTable.hide(reply))
	}
	return table.show(reply), nil
}

// forTrace 复制一份代号映射供追踪使用，避免追踪写入新占位后改变真正外发/还原时的映射。
func (t codeTable) forTrace() codeTable {
	if t.people != nil {
		t.people = &peopleMask{
			staff: t.people.staff,
			code:  maps.Clone(t.people.code),
			back:  maps.Clone(t.people.back),
		}
	}
	return t
}

// HideForTrace 把一段工具参数或工具结果去标识（姓名换代号、手机号打码），给追踪放正文用；
// 和发给模型时用同一套替换（含 #618 的称呼占位；占位字母只在这一段里有效，和发给模型的那次不一定相同）。取代号表失败时 ok 为 false：不放。
func (m *deidentifiedModel) HideForTrace(ctx context.Context, text string, _ bool) (string, bool) {
	codes, err := m.resolve(ctx, []Message{{Role: RoleTool, Content: text}})
	if err != nil {
		return "", false
	}
	table := newCodeTable(codes)
	people, err := m.peopleFor(ctx, table, []Message{{Role: RoleTool, Content: text}})
	if err != nil {
		return "", false
	}
	table.people = people
	return table.hideText(text, true), true
}

// peopleFor 建这次请求的自由文本人名占位表：只看要去标识的消息（员工自己的话原样发，不看），
// 且只在换掉顾客姓名和别名之后的文字里确有称呼模式命中时才向账本要员工名单。
func (m *deidentifiedModel) peopleFor(ctx context.Context, table codeTable, messages []Message) (*peopleMask, error) {
	var texts []string
	for _, message := range messages {
		if m.exempt != nil && m.exempt(message) {
			continue
		}
		for _, text := range messageTexts(message) {
			texts = append(texts, replaceNames(text, table.hideNames))
		}
	}
	staff, err := staffNamesFor(ctx, m.book, texts)
	if err != nil {
		return nil, err
	}
	return newPeopleMask(staff), nil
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
	hideNames []namePair        // 已按长度从长到短排好：先换长的
	names     map[string]string // 代号 → 真名（只含有姓名的）
	people    *peopleMask       // 自由文本人名占位（工单 #618）；没有时为 nil
}

// namePair 是一条「姓名写法 → 代号」的替换。
type namePair struct{ from, to string }

// 姓名在文字里怎样才算「出现」（替换和按姓名找顾客共用这一套，别处不要另写）：
//   - 标准 UUID 文本整段跳过，里面的片段不算：编号被换坏，操作层收到的就是错编号；
//   - 含汉字等非 ASCII 字符的姓名按子串匹配（中文没有词边界）；
//   - 全由 ASCII 字符组成的姓名（字母、数字、空格、点、下划线、短横线等）只在整词出现时才算：
//     姓名两端是字母或数字时，紧挨着的前一个和后一个字符都不能是 ASCII 字母或数字，
//     否则「dd」会命中单号、券码里的片段；两端是标点、空格的，那一侧不检查；
//   - 工具参数是原始 JSON：前一个字母前面紧跟反斜杠的（\n、\t、\r 这类转义）算作边界，宁可多换不可漏换；
//   - 全由 ASCII 数字组成的姓名（例如登记手机尾号「6596」「16」当姓名）不命中数值上下文：
//     小数（6596.55、14.55）、负数与连字符日期（-6596、2026-12-13、11-14）、
//     斜杠日期/时间/百分比（11/14、14:55:00、16%）、以及未加引号的 JSON 数值（{"visits":16}、[16, 55]），
//     避免把工具结果里的金额、日期、时间和计数换坏；JSON 字符串值（"6596"）和自然语言里的仍正常去标识。
func nameAt(text string, i int, name string) bool {
	if !strings.HasPrefix(text[i:], name) {
		return false
	}
	if !isASCII(name) {
		return true
	}
	if isASCIIAlnum(name[0]) && i > 0 && isASCIIAlnum(text[i-1]) && !afterJSONEscape(text, i) {
		return false
	}
	end := i + len(name)
	if isASCIIAlnum(name[len(name)-1]) && end < len(text) && isASCIIAlnum(text[end]) {
		return false
	}
	if isASCIIDigits(name) && inNumericContext(text, i, end) {
		return false
	}
	return true
}

// afterJSONEscape 判断 text[i] 前面是不是 JSON 转义（\n、\t、\r 这类）：反斜杠加一个字母，那个字母不是姓名的一部分，算作边界。
func afterJSONEscape(text string, i int) bool {
	return i > 1 && text[i-2] == '\\'
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isASCIIDigit(s[i]) {
			return false
		}
	}
	return true
}

func isASCIIAlnum(b byte) bool {
	return isASCIIDigit(b) || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// inNumericContext 判断 text[start:end] 这段纯数字是不是处在金额、日期、时间、百分比或 JSON 数值里。
func inNumericContext(text string, start, end int) bool {
	// 负数或连字符日期（-6596、-6596.55、2026-12-13、11-14）：前紧跟 '-'，或后紧跟 '-' 加数字。
	if start > 0 && text[start-1] == '-' {
		return true
	}
	if end+1 < len(text) && text[end] == '-' && isASCIIDigit(text[end+1]) {
		return true
	}
	// 小数、斜杠日期、时间（6596.55、14.55、11/14、14:55:00）：前紧跟「数字+分隔符」，或后紧跟「分隔符+数字」。
	if start >= 2 && isNumericSep(text[start-1]) && isASCIIDigit(text[start-2]) {
		return true
	}
	if end+1 < len(text) && isNumericSep(text[end]) && isASCIIDigit(text[end+1]) {
		return true
	}
	// 百分比（16%）。
	if end < len(text) && text[end] == '%' {
		return true
	}
	// 未加引号的 JSON 数值（{"visits":16,"orders":55}、[16, 55]）：
	// 左侧（跳过空白）是 ':' / ',' / '['，且右侧（跳过空白）是 ',' / '}' / ']'。
	return isJSONNumberContext(text, start, end)
}

func isNumericSep(b byte) bool {
	return b == '.' || b == '/' || b == ':'
}

func isJSONSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func isJSONNumberContext(text string, start, end int) bool {
	l := start - 1
	for l >= 0 && isJSONSpace(text[l]) {
		l--
	}
	if l < 0 || (text[l] != ':' && text[l] != ',' && text[l] != '[') {
		return false
	}
	r := end
	for r < len(text) && isJSONSpace(text[r]) {
		r++
	}
	return r < len(text) && (text[r] == ',' || text[r] == '}' || text[r] == ']')
}

// uuidSpans 返回文字里每个 UUID 的起点到终点。
func uuidSpans(text string) map[int]int {
	spans := map[int]int{}
	for _, at := range uuidInText.FindAllStringIndex(text, -1) {
		spans[at[0]] = at[1]
	}
	return spans
}

// NameInText 判断姓名（去掉首尾空白后至少两个字）是否按上面的规则出现在文字里；按姓名找顾客分配代号用它复核。
func NameInText(text, name string) bool {
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) < minDeidentifiedNameRunes {
		return false
	}
	spans := uuidSpans(text)
	for i := 0; i < len(text); {
		if end, ok := spans[i]; ok {
			i = end
		} else if nameAt(text, i, name) {
			return true
		} else {
			i++
		}
	}
	return false
}

// ReplaceNames 把文字里按 NameInText 规则出现的写法（键，至少两个字）换成对应的值：同一位置长的先换，标准 UUID 文本整段跳过，
// 换进去的文字不再参与匹配。记忆落库前去掉顾客姓名（工单 #602）用它，和去标识共用一套「出现」规则。
func ReplaceNames(text string, to map[string]string) string {
	pairs := make([]namePair, 0, len(to))
	for from, replacement := range to {
		if utf8.RuneCountInString(strings.TrimSpace(from)) >= minDeidentifiedNameRunes {
			pairs = append(pairs, namePair{from, replacement})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		li, lj := utf8.RuneCountInString(pairs[i].from), utf8.RuneCountInString(pairs[j].from)
		if li != lj {
			return li > lj
		}
		return pairs[i].from < pairs[j].from
	})
	return replaceNames(text, pairs)
}

// replaceNames 把文字里按 nameAt 规则出现的姓名换成代号；同一位置先试排在前面的（最长优先）。
func replaceNames(text string, pairs []namePair) string {
	if len(pairs) == 0 {
		return text
	}
	spans := uuidSpans(text)
	var out strings.Builder
	for i := 0; i < len(text); {
		if end, ok := spans[i]; ok {
			out.WriteString(text[i:end])
			i = end
			continue
		}
		replaced := false
		for _, p := range pairs {
			if nameAt(text, i, p.from) {
				out.WriteString(p.to)
				i += len(p.from)
				replaced = true
				break
			}
		}
		if !replaced {
			out.WriteByte(text[i])
			i++
		}
	}
	return out.String()
}

// codeToken 匹配整段代号：「顾客」加连续的大写字母。还原只认整段正好是已分配代号的，所以「顾客AAPI」不会被读成「顾客AA」加「PI」。
var codeToken = regexp.MustCompile(`顾客[A-Z]+`)

// showCodes 把文字里的整段代号换回真名。
func (t codeTable) showCodes(text string) string {
	text = t.people.show(text)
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
	var hide []namePair
	names := map[string]string{}
	taken := map[string]bool{}
	for _, c := range codes {
		name := strings.TrimSpace(c.Name)
		// 姓名和别名都换成同一个代号（别名也按同样的整词规则出现）；还原时代号换回姓名，没有姓名的换回第一个别名。
		spellings := append([]string{name}, c.Aliases...)
		for _, spelling := range spellings {
			spelling = strings.TrimSpace(spelling)
			if utf8.RuneCountInString(spelling) < minDeidentifiedNameRunes || taken[spelling] {
				continue
			}
			taken[spelling] = true
			hide = append(hide, namePair{spelling, c.Code})
			// JSON 文本里的姓名可能带转义（引号、反斜杠）；换掉转义写法的，免得漏。
			if quoted, err := json.Marshal(spelling); err == nil {
				if escaped := string(quoted[1 : len(quoted)-1]); escaped != spelling {
					hide = append(hide, namePair{escaped, c.Code})
				}
			}
		}
		switch {
		case name != "":
			names[c.Code] = name
		case len(c.Aliases) > 0:
			names[c.Code] = c.Aliases[0]
		}
	}
	sort.SliceStable(hide, func(i, j int) bool {
		return utf8.RuneCountInString(hide[i].from) > utf8.RuneCountInString(hide[j].from)
	})
	return codeTable{hideNames: hide, names: names}
}

// hide 是一条发出去的消息的去标识：姓名换代号，文字和工具参数里的手机号一律打码。
// 模型回复可能复述员工原话里的完整手机号，assistant 历史再次发给模型或写进追踪前同样不能漏。
func (t codeTable) hide(message Message) Message {
	// 先换顾客姓名和别名，再换自由文本人名：顾客的叫法已经是代号，轮不到称呼模式。
	message.Content = t.hideText(message.Content, true)
	message.Summary = t.hideText(message.Summary, true)
	message.Request = t.hideText(message.Request, true)
	if len(message.ToolCalls) > 0 {
		calls := make([]ToolCall, len(message.ToolCalls))
		copy(calls, message.ToolCalls)
		for i := range calls {
			calls[i].Arguments = t.hideText(calls[i].Arguments, true)
		}
		message.ToolCalls = calls
	}
	return message
}

func (t codeTable) hideText(text string, maskPhones bool) string {
	text = t.people.hide(replaceNames(text, t.hideNames))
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

// partialCode 匹配文字末尾可能是代号或占位开头的一截：「顾」「顾客」「顾客」后跟若干大写字母，「人」「人物」「人物」后跟若干大写字母。
var partialCode = regexp.MustCompile(`(顾(客[A-Z]*)?|人(物[A-Z]*)?)$`)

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
