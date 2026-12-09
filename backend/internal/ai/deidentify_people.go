package ai

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// 自由文本里的人名（工单 #618）：顾客姓名和别名靠账本换成代号，但记忆、备注、员工转述里还会出现没有档案的人，
// 店里的叫法有固定的样子：「张姐」「王哥」「老李」「小陈」「刘老师」，前面的字是常见姓氏。
// 这些叫法不是本店员工的，一律换成这次请求内稳定的占位（人物A、人物B …），回复里再换回原样；
// 本店员工的姓名和别名放行（模型要靠它们理解「找小李做」）。占位和顾客代号分开：它没有档案，也不落库。

// PersonPrefix 是自由文本人名占位的固定开头：人物A、人物B …
const PersonPrefix = "人物"

// StaffNameBook 是账本可以另外实现的接口：给出本店全部员工的姓名和别名，称呼模式命中它们的不打码。
type StaffNameBook interface {
	StaffNames(ctx context.Context) ([]string, error)
}

// 常见姓氏（单字）。自己也是常用词或词头的字（时、白、金、米、云、公、顾、常、方、石、万、武、向）不收，
// 否则「小时」「小白」「老公」「老顾客」「小常识」会被当成人名；漏掉的少数姓氏只是不打码，不影响别的。
const surnames = "王李张刘陈杨黄赵吴周徐孙马朱胡郭何林高罗郑梁谢宋唐许韩冯邓曹彭曾萧田董潘袁蔡蒋余于杜叶程魏苏吕丁任沈姚卢姜崔钟谭陆汪范廖贾夏韦付邹熊孟秦邱江尹薛闫段雷侯龙史陶黎贺毛郝龚邵钱严赖覃洪莫孔汤"

var surnameSet = func() map[rune]bool {
	out := map[rune]bool{}
	for _, r := range surnames {
		out[r] = true
	}
	return out
}()

// 称呼模式命中但其实是常用词的：碰到这些词整个跳过，不打码。
var notPeople = []string{"小于", "小段", "小龙虾", "小苏打", "小高潮", "老师", "小程序", "小范围", "小毛巾", "小毛病", "小毛衣", "小毛刷", "小毛球", "小毛毯", "小毛孔", "小毛线", "老毛病", "老毛巾", "小任务", "小任性", "小钱包", "小马尾", "小马甲", "小马达", "小马桶", "老马路", "老马识途", "小孙子", "小孙女", "小刘海", "小杨梅", "小黄瓜", "小黄鸭", "小黄人", "老黄历", "老黄瓜", "老陈醋", "老陈皮", "小周末", "小胡子", "小胡同", "老胡同", "小田园", "小余额", "小叶片", "小丁点", "小丁香", "小姜饼", "小钟表", "小夏天", "小熊猫", "老江湖", "小江湖", "老于世故", "老龙井", "小陶瓷", "小陶罐", "小贺卡", "小汤圆", "小汤匙", "小汤勺", "小罗盘", "小雷达", "老段子"}

// personSpan 是文字里一处称呼模式的命中：[start, end) 是字节位置。
type personSpan struct{ start, end int }

// findPeople 找出文字里全部「X姐 / X哥 / X老师 / 老X / 小X」（X 为常见姓氏）：最左优先、不重叠；UUID 整段跳过。
func findPeople(text string) []personSpan {
	if !strings.ContainsAny(text, "姐哥师老小") {
		return nil
	}
	spans := uuidSpans(text)
	var found []personSpan
	for i := 0; i < len(text); {
		if end, ok := spans[i]; ok {
			i = end
			continue
		}
		if n := personAt(text, i); n > 0 {
			found = append(found, personSpan{i, i + n})
			i += n
			continue
		}
		_, size := utf8.DecodeRuneInString(text[i:])
		i += size
	}
	return found
}

// personAt 返回从 i 起的称呼模式命中的字节数；没有命中返回 0。命中常用词时返回 0，由调用方一个字一个字往后走，
// 所以「老顾客」里的「老」不会和后面的字拼成别的模式（见 notPeople 的前缀检查）。
func personAt(text string, i int) int {
	rest := text[i:]
	for _, word := range notPeople {
		if strings.HasPrefix(rest, word) {
			return 0
		}
	}
	first, size := utf8.DecodeRuneInString(rest)
	if first == utf8.RuneError {
		return 0
	}
	after := rest[size:]
	if first == '老' || first == '小' {
		if next, n := utf8.DecodeRuneInString(after); surnameSet[next] {
			return size + n
		}
		return 0
	}
	if !surnameSet[first] {
		return 0
	}
	for _, suffix := range []string{"老师", "姐", "哥"} {
		if strings.HasPrefix(after, suffix) {
			return size + len(suffix)
		}
	}
	return 0
}

// peopleMask 是一次请求里「称呼 → 占位」的稳定映射；staff 是放行的本店员工姓名和别名。
type peopleMask struct {
	staff []string
	code  map[string]string // 称呼 → 占位
	back  map[string]string // 占位 → 称呼
}

func newPeopleMask(staff []string) *peopleMask {
	return &peopleMask{staff: staff, code: map[string]string{}, back: map[string]string{}}
}

// hide 把文字里不是本店员工的称呼换成占位；占位按第一次出现的先后分配，同一称呼始终是同一个占位。
func (p *peopleMask) hide(text string) string {
	if p == nil {
		return text
	}
	spans := findPeople(text)
	if len(spans) == 0 {
		return text
	}
	allowed := staffSpans(text, p.staff)
	var out strings.Builder
	last := 0
	for _, sp := range spans {
		if overlaps(sp, allowed) {
			continue
		}
		name := text[sp.start:sp.end]
		placeholder, ok := p.code[name]
		if !ok {
			placeholder = PersonPrefix + letterCode(len(p.code)+1)
			p.code[name] = placeholder
			p.back[placeholder] = name
		}
		out.WriteString(text[last:sp.start])
		out.WriteString(placeholder)
		last = sp.end
	}
	out.WriteString(text[last:])
	return out.String()
}

// staffSpans 找出文字里本店员工姓名和别名出现的位置。
func staffSpans(text string, staff []string) []personSpan {
	var found []personSpan
	for _, name := range staff {
		if name == "" {
			continue
		}
		for from := 0; from < len(text); {
			at := strings.Index(text[from:], name)
			if at < 0 {
				break
			}
			found = append(found, personSpan{from + at, from + at + len(name)})
			from += at + len(name)
		}
	}
	return found
}

func overlaps(sp personSpan, others []personSpan) bool {
	for _, o := range others {
		if sp.start < o.end && o.start < sp.end {
			return true
		}
	}
	return false
}

// personToken 匹配整段占位：「人物」加连续的大写字母；还原只认已分配的。
var personToken = regexp.MustCompile(`人物[A-Z]+`)

// show 把文字里已分配的占位换回原来的称呼。
func (p *peopleMask) show(text string) string {
	if p == nil || len(p.back) == 0 {
		return text
	}
	return personToken.ReplaceAllStringFunc(text, func(token string) string {
		if name, ok := p.back[token]; ok {
			return name
		}
		return token
	})
}

// staffNamesFor 在请求里确有称呼模式命中时才问账本要员工名单（没有命中不多查一次库）。
func staffNamesFor(ctx context.Context, book CodeBook, texts []string) ([]string, error) {
	named, ok := book.(StaffNameBook)
	if !ok {
		return nil, nil
	}
	for _, text := range texts {
		if len(findPeople(text)) > 0 {
			names, err := named.StaffNames(ctx)
			if err != nil {
				return nil, fmt.Errorf("staff names: %w", err)
			}
			kept := names[:0:0]
			for _, name := range names {
				if name = strings.TrimSpace(name); utf8.RuneCountInString(name) >= minDeidentifiedNameRunes {
					kept = append(kept, name)
				}
			}
			return kept, nil
		}
	}
	return nil, nil
}
