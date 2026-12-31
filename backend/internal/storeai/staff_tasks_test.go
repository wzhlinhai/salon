package storeai_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

const myTasks = "my_tasks"

func myTaskList(t *testing.T, shop *optest.Shop, token string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, item := range shop.Call(t, token, "list_my_ai_tasks", map[string]any{}, 200).Body["tasks"].([]any) {
		out = append(out, item.(map[string]any))
	}
	return out
}

// createTask 让假模型在对话里建一个任务，返回任务。
func createTask(t *testing.T, shop *optest.Shop, token string, now time.Time, args map[string]any) map[string]any {
	t.Helper()
	full := map[string]any{"action": "create", "title": "报营业额", "prompt": "报昨天的营业额"}
	for k, v := range args {
		full[k] = v
	}
	shop.SetNow(now)
	model := &scriptedModel{turns: []ai.Message{toolTurn(myTasks, full), finalTurn("定好了")}}
	mustSend(t, shop, token, "帮我定个时", nil)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	tasks := myTaskList(t, shop, token)
	if len(tasks) == 0 {
		t.Fatalf("no task was created: %+v", model.messages[len(model.messages)-1])
	}
	return tasks[len(tasks)-1]
}

func remindersOf(t *testing.T, shop *optest.Shop, token string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, item := range shop.Call(t, token, "list_my_reminders", map[string]any{}, 200).Body["items"].([]any) {
		out = append(out, item.(map[string]any))
	}
	return out
}

func TestDailyTaskRunsInItsOwnConversationAndReminds(t *testing.T) {
	shop, now, _, token := chatShop(t, aitest.Const("好"))
	task := createTask(t, shop, token, now, map[string]any{"repeat": "daily", "time": "09:30"})
	if task["status"] != "active" || task["conversation_id"] != nil || !strings.HasPrefix(task["due_at"].(string), "2026-11-28T") {
		t.Fatalf("task = %v", task)
	}

	due := at("2026-11-28", 9, 30)
	model := aitest.Const("昨天的营业额已查好")
	run := chatOnly(newRunner(shop, model).Run)
	shop.SetNow(due.Add(-time.Minute))
	runOnce(t, shop, due.Add(-time.Minute), run)
	if model.Calls() != 0 {
		t.Fatal("the task ran early")
	}
	// 停了三天才起来：只补一次，下一次从现在往后算。
	late := at("2026-12-01", 10, 0)
	shop.SetNow(late)
	runOnce(t, shop, late, run)
	runOnce(t, shop, late, run)
	if model.Calls() != 1 {
		t.Fatalf("model calls = %d, want 1: %+v", model.Calls(), lastMessages(model))
	}
	messages := model.Request(1).Messages
	if m := messages[len(messages)-1]; !strings.HasPrefix(m.Content, aiconversations.TaskPrefix) || !strings.HasSuffix(m.Content, "报昨天的营业额") {
		t.Fatalf("task message = %+v", m)
	}
	for _, tool := range model.Request(1).Tools {
		if tool.Name == myTasks {
			t.Fatal("a scheduled run must not be able to create tasks")
		}
	}
	task = myTaskList(t, shop, token)[0]
	if !strings.HasPrefix(task["due_at"].(string), "2026-12-02T") || task["last_run_at"] == nil {
		t.Fatalf("task after the run = %v", task)
	}
	conversationID := task["conversation_id"].(string)
	conversation := assertSummary(t, shop, token, conversationID, "user:报昨天的营业额", "assistant:昨天的营业额已查好")
	if conversation["title"] != "报营业额" || conversation["messages"].([]any)[0].(map[string]any)["scheduled"] != true {
		t.Fatalf("conversation = %v", conversation)
	}
	reminders := remindersOf(t, shop, token)
	if len(reminders) != 1 || reminders[0]["body"] != "定时任务「报营业额」办好了，点开对话看结果。" || reminders[0]["subject_id"] != conversationID {
		t.Fatalf("reminders = %v", reminders)
	}

	// 第二次办在同一个对话里。
	next := at("2026-12-02", 9, 30)
	shop.SetNow(next)
	runOnce(t, shop, next, run)
	assertSummary(t, shop, token, conversationID, "user:报昨天的营业额", "assistant:昨天的营业额已查好", "user:报昨天的营业额", "assistant:昨天的营业额已查好")
}

func TestOnceTaskIsDoneAfterRunningAndFailureIsReported(t *testing.T) {
	shop, now, _, token := chatShop(t, aitest.Const("好"))
	task := createTask(t, shop, token, now, map[string]any{"repeat": "once", "in_minutes": 30})
	if task["at_time"] != "10:30" {
		t.Fatalf("task = %v", task)
	}
	due := now.Add(30 * time.Minute)
	shop.SetNow(due)
	model := aitest.Err(errors.New("boom"))
	runOnce(t, shop, due, newRunner(shop, model).Run)
	runOnce(t, shop, due, newRunner(shop, model).Run)
	task = myTaskList(t, shop, token)[0]
	if task["status"] != "done" {
		t.Fatalf("task = %v", task)
	}
	assertSummary(t, shop, token, task["conversation_id"].(string), "user:报昨天的营业额", "assistant!:AI 暂时不可用，请稍后再试")
	if reminders := remindersOf(t, shop, token); len(reminders) != 1 || reminders[0]["body"] != "定时任务「报营业额」这次没有办成，点开对话看原因。" {
		t.Fatalf("reminders = %v", reminders)
	}
	if r := shop.Call(t, token, "set_my_ai_task_paused", map[string]any{"id": task["id"], "paused": true}, 409); r.Detail() != "这个任务已经办完了，要再办请重新定一个" {
		t.Fatalf("detail = %q", r.Detail())
	}
}

func TestScheduledRunOnlyDrafts(t *testing.T) {
	shop, queue, _ := rotationShop(t)
	_, token := shop.Hire("店长己", "306", "manager-f", shop.Role("店长"))
	now := at("2026-11-27", 10, 0)
	shop.SetAIModel(aitest.Const("好"))
	createTask(t, shop, token, now, map[string]any{"repeat": "once", "in_minutes": 5, "prompt": "让小王休息二十分钟"})
	due := now.Add(5 * time.Minute)
	shop.SetNow(due)
	model := &scriptedModel{turns: []ai.Message{
		toolTurn(ai.ToolSearchName, map[string]any{"names": []string{"fill_rotation"}}),
		toolTurn("fill_rotation", map[string]any{"action": "rest", "staff": map[string]any{"text": "小王"}, "minutes": 20}),
		finalTurn("起草好了"),
	}}
	runner := newRunner(shop, model)
	runner.Classifier = func() ai.Model { return directClassifierModel("让小王休息二十分钟") }
	runOnce(t, shop, due, runner.Run)
	if got := rotationStatus(t, shop, queue); got != "waiting" {
		t.Fatalf("status = %s: a scheduled run changed data without confirmation", got)
	}
	messages := getConversation(t, shop, token, myTaskList(t, shop, token)[0]["conversation_id"].(string))["messages"].([]any)
	if drafts := messages[len(messages)-1].(map[string]any)["drafts"].([]any); len(drafts) != 1 {
		t.Fatalf("drafts = %v, messages = %v, last tool result %q", drafts, messages, model.messages[len(model.messages)-1][5].Content)
	}
}

func TestPausedTaskAndLeaversTaskDoNotRun(t *testing.T) {
	shop, now, staffID, token := chatShop(t, aitest.Const("好"))
	id := createTask(t, shop, token, now, map[string]any{"repeat": "daily", "time": "12:00"})["id"]
	model := aitest.Const("办了")
	run := chatOnly(newRunner(shop, model).Run)
	pause := func(paused bool) map[string]any {
		return shop.Call(t, token, "set_my_ai_task_paused", map[string]any{"id": id, "paused": paused}, 200).Body
	}
	if got := pause(true)["status"]; got != "paused" {
		t.Fatalf("status = %v", got)
	}
	later := at("2026-11-28", 13, 0)
	shop.SetNow(later)
	runOnce(t, shop, later, run)
	if model.Calls() != 0 {
		t.Fatal("a paused task ran")
	}
	// 恢复时不补暂停期间错过的。
	if got := pause(false); got["status"] != "active" || !strings.HasPrefix(got["due_at"].(string), "2026-11-29T") {
		t.Fatalf("resumed = %v", got)
	}
	dbtest.ExecTenant(t, shop.Pool, shop.Res.TenantID, "UPDATE staff SET active = false, deactivated_at = now() WHERE id = $1", staffID)
	runOnce(t, shop, at("2026-11-29", 13, 0), run)
	if n := countRows(t, shop, "SELECT count(*)::int FROM ai_staff_tasks WHERE last_run_at IS NOT NULL"); n != 0 || model.Calls() != 0 {
		t.Fatal("the task of an inactive employee ran")
	}
}

func TestResumeOnceTaskPastItsTime(t *testing.T) {
	shop, now, _, token := chatShop(t, aitest.Const("好"))
	id := createTask(t, shop, token, now, map[string]any{"repeat": "once", "in_minutes": 5})["id"]
	shop.Call(t, token, "set_my_ai_task_paused", map[string]any{"id": id, "paused": true}, 200)
	shop.SetNow(now.Add(time.Hour))
	if r := shop.Call(t, token, "set_my_ai_task_paused", map[string]any{"id": id, "paused": false}, 409); r.Detail() != "原定的时间已经过了，请重新定一个" {
		t.Fatalf("detail = %q", r.Detail())
	}
}

func TestTasksBelongToTheirOwner(t *testing.T) {
	shop, now, _, token := chatShop(t, aitest.Const("好"))
	id := createTask(t, shop, token, now, map[string]any{"repeat": "daily", "time": "12:00"})["id"]
	_, other := shop.Hire("小张", "003", "zhang01", shop.Role("发型师"))
	if tasks := myTaskList(t, shop, other); len(tasks) != 0 {
		t.Fatalf("another employee sees %v", tasks)
	}
	shop.Call(t, other, "set_my_ai_task_paused", map[string]any{"id": id, "paused": true}, 404)
	shop.Call(t, other, "delete_my_ai_task", map[string]any{"id": id}, 404)
	shop.Call(t, token, "delete_my_ai_task", map[string]any{"id": id}, 200)
	if tasks := myTaskList(t, shop, token); len(tasks) != 0 {
		t.Fatalf("deleted task is still listed: %v", tasks)
	}
}

func TestTaskReminderIsNotCopiedToColleagues(t *testing.T) {
	pair := newRedirectPair(t, true)
	insertOutbox(t, pair.shop, pair.a, "now", storeai.Subject{Kind: storeai.SubjectAIConversation, ID: uuid.New()}, "定时任务「私事」办好了", "queued", nil, nil, nil, nil)
	runOnce(t, pair.shop, pair.now, noRun)
	if n := countRows(t, pair.shop, "SELECT count(*)::int FROM ai_outbox WHERE body LIKE '%私事%'"); n != 1 {
		t.Fatalf("copies = %d, want only the owner's own", n)
	}
}

// 工具的每条拒绝：模型看到的文字，以及什么都没写进去。
func TestMyTasksToolRejections(t *testing.T) {
	shop, now, staffID, token := chatShop(t, aitest.Const("好"))
	base := func(extra map[string]any) map[string]any {
		out := map[string]any{"action": "create", "title": "报数", "prompt": "报营业额", "repeat": "daily", "time": "09:00"}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	missing := uuid.NewString()
	cases := []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"action": "create", "title": 1}, "定时任务的参数格式不正确"},
		{map[string]any{"action": "run"}, "action 只能是 create、list、pause、resume、delete"},
		{base(map[string]any{"title": " "}), "标题要有，最多 30 字"},
		{base(map[string]any{"prompt": strings.Repeat("长", 501)}), "要办的事要写清楚，最多 500 字"},
		{base(map[string]any{"repeat": "yearly"}), "重复方式只能是 once、daily、weekly、monthly"},
		{base(map[string]any{"time": "9点"}), "时间要写成 24 小时制的 HH:MM"},
		{base(map[string]any{"repeat": "weekly"}), "每周的任务要说明周几，1 是周一、7 是周日"},
		{base(map[string]any{"repeat": "weekly", "weekdays": []int{0, 3}}), "每周的任务要说明周几，1 是周一、7 是周日"},
		{base(map[string]any{"repeat": "monthly", "month_day": 32}), "每月的任务要说明几号"},
		{base(map[string]any{"repeat": "once", "in_minutes": -5}), "一次性任务只能定在一年以内"},
		{base(map[string]any{"repeat": "once", "date": "2028-01-01"}), "一次性任务只能定在一年以内"},
		{base(map[string]any{"repeat": "once", "date": "明天"}), "日期要写成 YYYY-MM-DD"},
		{base(map[string]any{"repeat": "once", "date": "2026-11-27"}), "这个时间已经过了，现在是 2026-11-27 10:00"},
		{map[string]any{"action": "pause", "task_id": missing}, "没有这个定时任务，先用 list 查编号"},
		{map[string]any{"action": "delete", "task_id": missing}, "没有这个定时任务，先用 list 查编号"},
	}
	for _, tc := range cases {
		if got := toolReply(t, shop, token, now, tc.args); !strings.Contains(got, tc.want) {
			t.Errorf("%v: %q, want %q", tc.args, got, tc.want)
		}
	}
	if tasks := myTaskList(t, shop, token); len(tasks) != 0 {
		t.Fatalf("rejected calls wrote %v", tasks)
	}

	dbtest.ExecTenant(t, shop.Pool, shop.Res.TenantID, `INSERT INTO ai_staff_tasks (tenant_id, store_id, staff_id, title, prompt, repeat, at_time, due_at, created_at)
		SELECT tenant_id, store_id, id, 't', 'p', 'daily', '09:00', $1, $1 FROM staff, generate_series(1, 20) WHERE id = $2`, now.Add(24*time.Hour), staffID)
	if got := toolReply(t, shop, token, now, base(nil)); !strings.Contains(got, "每人最多 20 个定时任务，先删掉不用的") {
		t.Fatalf("over the limit: %q", got)
	}
}

// toolReply 让假模型调一次 my_tasks，返回工具给模型的结果。
func toolReply(t *testing.T, shop *optest.Shop, token string, now time.Time, args map[string]any) string {
	t.Helper()
	var reply string
	model := aitest.NewModel(func(_ context.Context, call int, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if call == 1 {
			return toolTurn(myTasks, args), nil
		}
		reply = messages[len(messages)-1].Content
		return finalTurn("好"), nil
	})
	mustSend(t, shop, token, "定时", nil)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	return reply
}

func TestTaskSchedules(t *testing.T) {
	shop, now, _, token := chatShop(t, aitest.Const("好")) // 2026-11-27 周五 10:00
	cases := []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"repeat": "daily", "time": "10:00"}, "2026-11-28 10:00"},
		{map[string]any{"repeat": "daily", "time": "10:01"}, "2026-11-27 10:01"},
		{map[string]any{"repeat": "weekly", "time": "09:00", "weekdays": []int{5, 7, 5}}, "2026-11-29 09:00"},
		{map[string]any{"repeat": "weekly", "time": "09:00", "weekdays": []int{5}}, "2026-12-04 09:00"},
		{map[string]any{"repeat": "monthly", "time": "09:00", "month_day": 31}, "2026-11-30 09:00"},
		{map[string]any{"repeat": "monthly", "time": "09:00", "month_day": 1}, "2026-12-01 09:00"},
		{map[string]any{"repeat": "once", "time": "09:00"}, "2026-11-28 09:00"},
		{map[string]any{"repeat": "once", "time": "09:00", "date": "2026-12-25"}, "2026-12-25 09:00"},
	}
	for _, tc := range cases {
		args := map[string]any{"action": "create", "title": "t", "prompt": "p"}
		for k, v := range tc.args {
			args[k] = v
		}
		var out struct {
			Task struct {
				NextRun string `json:"next_run"`
			} `json:"task"`
		}
		if err := json.Unmarshal([]byte(toolReply(t, shop, token, now, args)), &out); err != nil || out.Task.NextRun != tc.want {
			t.Errorf("%v: next run = %q (%v), want %q", tc.args, out.Task.NextRun, err, tc.want)
		}
	}
	got := toolReply(t, shop, token, now, map[string]any{"action": "list"})
	if n := strings.Count(got, "task_id"); n != len(cases) {
		t.Fatalf("list shows %d tasks: %s", n, got)
	}
	names := []string{}
	for _, task := range myTaskList(t, shop, token) {
		names = append(names, task["due_at"].(string))
	}
	if !slices.IsSorted(names) {
		t.Fatalf("tasks are not in due order: %v", names)
	}
}

// chatOnly 只放员工对话的事件给运行：跨天的测试里夜间整理、汇总也会到点，不算进模型调用次数。
func chatOnly(run storeai.RunFunc) storeai.RunFunc {
	return func(ctx context.Context, in storeai.RunInput) (storeai.RunResult, error) {
		if in.Events[0].Kind != storeai.EventChatMessage {
			return storeai.RunResult{}, nil
		}
		return run(ctx, in)
	}
}

func lastMessages(model *aitest.Model) []string {
	var out []string
	for _, messages := range model.Messages() {
		out = append(out, messages[len(messages)-1].Content)
	}
	return out
}
