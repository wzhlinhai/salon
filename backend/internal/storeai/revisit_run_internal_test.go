package storeai

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// 话术检查：字数、手机号、称呼、中文数量、数字都要拦住；只有这位顾客自己的数字能写。
func TestRevisitScriptProblem(t *testing.T) {
	facts := map[string]bool{"70": true, "3": true}
	for _, tc := range []struct{ name, script, want string }{
		{"good without numbers", "{称呼}，好久没见，这周有空来坐坐吗？", ""},
		{"good with own numbers", "{称呼}，您 70 天没来了，卡里还有 3 次。", ""},
		{"empty", "", "话术须在 1 到 120 字之间"},
		{"too long", "{称呼}" + strings.Repeat("字", 117), "话术须在 1 到 120 字之间"},
		{"mobile phone", "{称呼}，打 138-0013-8000 约一下", "话术里不能写手机号"},
		{"eleven digits", "{称呼}，号码12345678901", "话术里不能写手机号"},
		{"no placeholder", "好久没见，来坐坐吧", "话术里要用「{称呼}」代替顾客称呼"},
		{"chinese quantity", "{称呼}，卡里还有五次没用", "话术里的数量请用阿拉伯数字"},
		{"another customer's number", "{称呼}，您 99 天没来了", "话术里的数字 99 不是这位顾客的"},
	} {
		if got := revisitScriptProblem(tc.script, facts); got != tc.want {
			t.Errorf("%s: problem = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// 固定话术没有模型兜底，三种原因的每一句都必须自己就合格，而且各说各的原因。
func TestFixedRevisitScriptsPassTheCheck(t *testing.T) {
	seen := map[string]bool{}
	for _, reason := range []string{RevisitReasonCardExpiring, RevisitReasonCardBalance, RevisitReasonLapsed} {
		script := fixedRevisitScript(reason)
		if problem := revisitScriptProblem(script, nil); problem != "" {
			t.Errorf("%s: %s", reason, problem)
		}
		if seen[script] {
			t.Errorf("%s repeats another reason's script", reason)
		}
		seen[script] = true
	}
}

// 回访清单事件单独成组，也不接运行期间的新事件；同一批别的无对象事件不和它混跑。
func TestRevisitEventsRunAlone(t *testing.T) {
	revisit := periodicEvent(t, RevisitList)
	revisit.ID = uuid.New()
	other := dbgen.AiInboxEvent{ID: uuid.New(), Kind: EventRequest}
	groups := groupEvents([]dbgen.AiInboxEvent{revisit, other})
	if len(groups) != 2 || len(groups[0].events) != 1 || groups[0].events[0].ID != revisit.ID {
		t.Fatalf("groups = %+v", groups)
	}
	if followUpGroup(groups[0]) {
		t.Fatal("a revisit list run must not take follow-up events")
	}
	if !followUpGroup(groups[1]) {
		t.Fatal("other store events still take follow-up events")
	}
}
