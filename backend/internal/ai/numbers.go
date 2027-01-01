package ai

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// 这个文件是汇总（storeai/digest.go）和对话、员工提醒共用的数字核对：回答里的阿拉伯数字必须能在事实里找到。
// 事实是工具结果、员工的话、系统给的文字；日期、时间、序号不算金额，按 exemptPatterns 和 listMarkerPattern 豁免。
// 只核对阿拉伯数字，回答里的中文数字（「三百」「五位」）不核对：中文数字的写法太多，汇总已经用 chineseQuantityPattern 拒绝了带量词的，对话回答不拒绝。

// UnverifiedMarker 是回答里有核对不过的数字、又不再打回时，追加在回答末尾的说明，后面跟数字（AppendUnverified）。
const UnverifiedMarker = "以下数字未核对："

// ImageNumbersMarker 是看着图片回答时、核对不过的数字的说明：多半是从图里读出来的，请员工对着原图看一眼。
const ImageNumbersMarker = "以下数字是看图读的或没有核对，请对照原图："

// MaxNumberBounces 是一次提问里最多把有未核对数字的回答打回几次；再不过就在回答末尾标注。
const MaxNumberBounces = 2

var numberPattern = regexp.MustCompile(`[0-9][0-9,]*(?:\.[0-9]+)?|\.[0-9]+`)

// uuidPattern 认出标准 UUID：它的数字段是随机的，不能进事实白名单。
var uuidPattern = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

// exemptPatterns 是日期和时刻的写法：整段匹配里的数字不算金额，不核对。
// 2026-12-03、2026/12/3、2026年12月3日、2026年12月、12月3日、12月、3日、3号、10:30、10：30、3点、3点半、3点20分、周3、星期3。
var exemptPatterns = []*regexp.Regexp{
	regexp.MustCompile(`[0-9]{4}[-/年][0-9]{1,2}[-/月][0-9]{1,2}[日号]?`),
	regexp.MustCompile(`[0-9]{4}年(?:[0-9]{1,2}月)?`),
	regexp.MustCompile(`[0-9]{1,2}月(?:[0-9]{1,2}[日号])?`),
	regexp.MustCompile(`[0-9]{1,2}[日号]`),
	regexp.MustCompile(`[0-9]{1,2}[:：][0-9]{2}(?:[:：][0-9]{2})?`),
	regexp.MustCompile(`[0-9]{1,2}点(?:半|[0-9]{1,2}分)?`),
	regexp.MustCompile(`(?:周|星期)[0-9]`),
}

// listMarkerPattern 是一行开头的序号：「1.」「2、」「3)」「4）」「(5)」，前面可以有空格、「- 」「* 」或加粗的「**」。「1.5」这种小数不算：数字整体不在匹配范围内。
var listMarkerPattern = regexp.MustCompile(`(?m)^[ \t]*(?:[-*][ \t]+)?(?:\*\*)?(?:[(（][0-9]{1,3}[)）]|[0-9]{1,3}[、)）]|[0-9]{1,3}\.)`)

// TextNumbers 返回文本里全部阿拉伯数字（规范化后）；汇总用它，不做任何豁免。
func TextNumbers(text string) []string {
	out := []string{}
	for _, number := range extractNumbers(text) {
		out = append(out, normalizeNumber(number))
	}
	return out
}

// AddNumbers 把文本里的全部数字（规范化后）加进 out。
func AddNumbers(text string, out map[string]bool) {
	for _, number := range extractNumbers(text) {
		out[normalizeNumber(number)] = true
	}
}

// AddFactNumbers 把一段事实文字（工具结果、员工的话、事件、系统提示）里的数字加进 out；先去掉 UUID，免得随机编号的数字段混进白名单。
func AddFactNumbers(text string, out map[string]bool) {
	AddNumbers(uuidPattern.ReplaceAllString(text, " "), out)
}

// AddHistoryNumbers 把一段消息历史里能当事实的数字加进 out：员工和系统的 user 消息（提醒和打回不算）、工具结果、压缩记录；
// replies 为真时再算上之前的回答，带「以下数字未核对」标注的回答不算。assistant 的工具调用参数是模型自己写的，不算。
func AddHistoryNumbers(history []Message, replies bool, out map[string]bool) {
	for _, message := range history {
		switch message.Role {
		case RoleUser:
			if !strings.HasPrefix(message.Content, NoticePrefix) {
				AddFactNumbers(message.Content, out)
			}
		case RoleTool:
			AddFactNumbers(message.Content, out)
		case RoleCompaction:
			AddFactNumbers(message.Summary, out)
			AddFactNumbers(message.Request, out)
		case RoleAssistant:
			if replies && !strings.Contains(message.Content, UnverifiedMarker) && !strings.Contains(message.Content, ImageNumbersMarker) {
				AddFactNumbers(message.Content, out)
			}
		}
	}
}

// FactNumbers 把一段 JSON 里的全部数字（字符串里的和数值）导出成白名单；不是合法 JSON 返回 false。
func FactNumbers(raw json.RawMessage) (map[string]bool, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, false
	}
	out := map[string]bool{}
	collectFactNumbers(value, out)
	return out, true
}

func collectFactNumbers(value any, out map[string]bool) {
	switch v := value.(type) {
	case map[string]any:
		for _, child := range v {
			collectFactNumbers(child, out)
		}
	case []any:
		for _, child := range v {
			collectFactNumbers(child, out)
		}
	case string:
		AddNumbers(v, out)
	case json.Number:
		AddNumbers(v.String(), out)
	case float64:
		AddNumbers(strconv.FormatFloat(v, 'f', -1, 64), out)
	}
}

// UncheckedNumbers 返回文本里不在 allowed 里、又不属于日期、时间、行首序号的数字，按出现顺序、同一个数只给一次；
// 给出的是文本里的写法（全角数字已转成半角）。
func UncheckedNumbers(text string, allowed map[string]bool) []string {
	normalized := normalizeDigits(text)
	var exempt [][]int
	for _, pattern := range exemptPatterns {
		exempt = append(exempt, pattern.FindAllStringIndex(normalized, -1)...)
	}
	exempt = append(exempt, listMarkerPattern.FindAllStringIndex(normalized, -1)...)
	out := []string{}
	seen := map[string]bool{}
	for _, span := range numberPattern.FindAllStringIndex(normalized, -1) {
		start, end := span[0], span[1]
		// 数字后面紧跟的逗号是句子里的标点（「2026-12-03, 共」），不属于数字。
		for end > start && normalized[end-1] == ',' {
			end--
		}
		if insideAny(exempt, start, end) {
			continue
		}
		token := normalized[start:end]
		key := normalizeNumber(token)
		if allowed[key] || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, token)
	}
	return out
}

func insideAny(spans [][]int, start, end int) bool {
	for _, span := range spans {
		if span[0] <= start && end <= span[1] {
			return true
		}
	}
	return false
}

// AppendUnverified 在回答末尾标注没核对的数字。
func AppendUnverified(text string, numbers []string) string {
	return text + "\n\n" + UnverifiedMarker + strings.Join(numbers, "、")
}

// AppendImageNumbers 在看图回答的末尾标注没核对的数字。
func AppendImageNumbers(text string, numbers []string) string {
	return text + "\n\n" + ImageNumbersMarker + strings.Join(numbers, "、")
}

// BounceAnswerDirectly 是打回提示的结尾：员工看不到被打回的那一版，所以要模型直接给出改正后的完整回答，不提上一版。
const BounceAnswerDirectly = "员工看不到之前的回答，请直接给出改正后的完整回答：不要提及之前的回答，不要道歉，不要说重新核对过。"

// NumberBounceNotice 是员工对话的回答里有核对不过的数字时打回给模型的 user 消息；它以 NoticePrefix 开头，
// 和其他运行提醒一样：不是员工的话，压缩时也不当作当前请求。unchecked 是找不到的数字，notes 是张冠李戴的说明（见 NumberFacts.Check）。
func NumberBounceNotice(unchecked []string, notes ...string) string {
	text := NoticePrefix
	if len(unchecked) > 0 {
		text += "回答里的数字 " + strings.Join(unchecked, "、") + " 没有在工具结果、员工的话或之前的回答里找到。"
	}
	if len(notes) > 0 {
		text += strings.Join(notes, "；") + "。"
	}
	return text + "请改用工具返回的数字；需要时再查一次；查不到的数字就去掉，不要自己估算或推算。" + BounceAnswerDirectly
}

func extractNumbers(text string) []string {
	return numberPattern.FindAllString(normalizeDigits(text), -1)
}

func normalizeDigits(text string) string {
	var b strings.Builder
	for _, r := range text {
		switch {
		case r >= '０' && r <= '９':
			b.WriteRune('0' + r - '０')
		case r == '．':
			b.WriteRune('.')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func normalizeNumber(number string) string {
	number = strings.ReplaceAll(number, ",", "")
	integer, fraction, hasFraction := strings.Cut(number, ".")
	integer = strings.TrimLeft(integer, "0")
	if integer == "" {
		integer = "0"
	}
	if !hasFraction {
		return integer
	}
	fraction = strings.TrimRight(fraction, "0")
	if fraction == "" {
		return integer
	}
	return integer + "." + fraction
}

// 实收和应收的张冠李戴：模型常把应收说成实收。这里只认这两个词，其余字段和说法不管。
// termKeys 是唯一的对照表：工具结果 JSON 里哪些字段名是实收、哪些是应收（订单的 receivable，
// 业绩的 paid_amount，订单 payments[].amount，日结的 actual 和 *_actual，售后和订单的 paid）；表外的字段名都算「无标签」。
var termKeys = map[string]termBit{
	"paid": bitPaid, "paid_amount": bitPaid, "actual": bitPaid,
	"receivable": bitReceivable, "due": bitReceivable,
}

const (
	termPaid       = "实收"
	termReceivable = "应收"
)

type termBit uint8

const (
	bitPaid termBit = 1 << iota
	bitReceivable
	bitOther
)

func keyBit(key, parent string) termBit {
	if key == "amount" && parent == "payments" {
		return bitPaid
	}
	if bit, ok := termKeys[key]; ok {
		return bit
	}
	if strings.HasSuffix(key, "_actual") {
		return bitPaid
	}
	return bitOther
}

func (b termBit) name() string {
	if b == bitPaid {
		return termPaid
	}
	return termReceivable
}

// termClaimPattern 认出「实收 300」「应收：¥300」「实收金额是 300」：词后面最多 5 个非数字、非句读的字符（「是」「为」「：」、空格、¥ 等）再接数字。
// 窗口很小：再远的数字不判，宁可漏判也不误判。
var termClaimPattern = regexp.MustCompile(`(实收|应收)[^0-9.\n。；;，,！？!?]{0,5}?([0-9][0-9,]*(?:\.[0-9]+)?)`)

// NumberFacts 是一次对话或运行里回答可以引用的数字：all 是全部事实，plain 是工具结果以外的来源（员工的话、事件、系统提示、之前的回答），
// terms 记工具结果里每个数字出现过的字段属于实收、应收还是别的。
type NumberFacts struct {
	all, plain map[string]bool
	terms      map[string]termBit
	stated     termBit // 工具结果里写明过的词：有字段标成实收、应收就记上，没写明的词不判
}

// NewNumberFacts 返回空的事实表。
func NewNumberFacts() *NumberFacts {
	return &NumberFacts{all: map[string]bool{}, plain: map[string]bool{}, terms: map[string]termBit{}}
}

// AddText 加入一段非工具来源的文字（员工的话、事件、系统提示）。
func (f *NumberFacts) AddText(text string) {
	AddFactNumbers(text, f.all)
	AddFactNumbers(text, f.plain)
}

// AddHistory 加入一段消息历史：员工和系统的 user 消息（提醒和打回不算）、压缩记录当作非工具来源；
// 工具结果按 AddTool 记；replies 为真时再算上之前的回答（带「以下数字未核对」标注的不算）。
// skipTools 里的工具（回显模型自己写的内容的工具）的结果不算：按 assistant 消息里的调用编号找到工具名。
func (f *NumberFacts) AddHistory(history []Message, replies bool, skipTools map[string]bool) {
	names := map[string]string{}
	for _, message := range history {
		for _, call := range message.ToolCalls {
			names[call.ID] = call.Name
		}
	}
	for _, message := range history {
		switch message.Role {
		case RoleTool:
			if !skipTools[names[message.ToolCallID]] {
				f.AddTool(message.Content)
			}
		default:
			AddHistoryNumbers([]Message{message}, replies, f.all)
			AddHistoryNumbers([]Message{message}, replies, f.plain)
		}
	}
}

// AddTool 加入一条工具结果：数字进事实，同时按它所在的 JSON 字段记下属于实收、应收还是别的；不是 JSON 的文字都算别的。
func (f *NumberFacts) AddTool(text string) {
	AddFactNumbers(text, f.all)
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		f.addTerms(text, bitOther)
		return
	}
	f.walk(value, "", "")
}

func (f *NumberFacts) walk(value any, key, parent string) {
	switch v := value.(type) {
	case map[string]any:
		for name, child := range v {
			f.walk(child, name, key)
		}
	case []any:
		for _, child := range v {
			f.walk(child, key, parent)
		}
	case string:
		f.addTerms(v, keyBit(key, parent))
	case json.Number:
		f.addTerms(v.String(), keyBit(key, parent))
	}
}

func (f *NumberFacts) addTerms(text string, bit termBit) {
	for _, number := range extractNumbers(uuidPattern.ReplaceAllString(text, " ")) {
		f.terms[normalizeNumber(number)] |= bit
		f.stated |= bit
	}
}

// NumberProblems 是一段回答里核对不过的数字：Missing 是不在事实里的，Misattributed 是张冠李戴的，Notes 是对后者的说明。
type NumberProblems struct {
	Missing, Misattributed, Notes []string
}

// Numbers 返回全部核对不过的数字（打回、标注都按它）。
func (p NumberProblems) Numbers() []string {
	return append(append([]string{}, p.Missing...), p.Misattributed...)
}

// BounceNotice 是对话里打回这段回答的消息。
func (p NumberProblems) BounceNotice() string { return NumberBounceNotice(p.Missing, p.Notes...) }

// Check 核对一段回答：Missing 是不在事实里的数字（UncheckedNumbers 的规则）；
// Misattributed 是张冠李戴的数字——紧跟在「实收」或「应收」后面、而它在工具结果里出现过的位置全是相反那个词的字段，
// 同一个数在同词字段或工具结果以外的来源（员工的话、系统提示）里出现过就不算；无标签字段（行项目价格等）里的出现不算数，payments[].amount 算实收；工具结果里一个该词的数字都没有时不判（无从比较）；Notes 如「300 在工具结果里是应收，不是实收」。
func (f *NumberFacts) Check(text string) NumberProblems {
	problems := NumberProblems{Missing: UncheckedNumbers(text, f.all)}
	seen := map[string]bool{}
	for _, number := range problems.Missing {
		seen[normalizeNumber(number)] = true
	}
	for _, match := range termClaimPattern.FindAllStringSubmatch(normalizeDigits(text), -1) {
		token := strings.TrimRight(match[2], ",")
		key := normalizeNumber(token)
		claimed := bitPaid
		if match[1] == termReceivable {
			claimed = bitReceivable
		}
		opposite := bitReceivable
		if claimed == bitReceivable {
			opposite = bitPaid
		}
		actual := f.terms[key]
		if seen[key] || f.plain[key] || actual&claimed != 0 || actual&opposite == 0 || f.stated&claimed == 0 {
			continue
		}
		seen[key] = true
		problems.Misattributed = append(problems.Misattributed, token)
		problems.Notes = append(problems.Notes, token+" 在工具结果里是"+opposite.name()+"，不是"+claimed.name())
	}
	return problems
}
