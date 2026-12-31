package storeai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 定时任务的重复方式和状态，和表上的 CHECK 一致。
const (
	taskOnce    = "once"
	taskDaily   = "daily"
	taskWeekly  = "weekly"
	taskMonthly = "monthly"

	taskActive = "active"
	taskPaused = "paused"
	taskDone   = "done"
)

const (
	myTasksName = "my_tasks"
	// maxStaffTasks 是一名员工同时能有几个没办完的定时任务（含暂停的）。
	maxStaffTasks      = 20
	maxTaskTitleRunes  = 30
	maxTaskPromptRunes = 500
	// maxTaskAhead 是一次性任务最远能定到多久以后。
	maxTaskAhead = 366 * 24 * time.Hour
	taskClock    = "15:04"
	taskMinute   = "2006-01-02 15:04"

	taskIntro = "员工定的时间到了，按下面的要求办，直接给结果，不用问要不要开始；要改数据的先起草，等员工确认。要求："
)

// StaffTask 是员工自己定的一个定时任务。
type StaffTask struct {
	ID       uuid.UUID `json:"id"`
	Title    string    `json:"title"`
	Prompt   string    `json:"prompt" doc:"到点时交给 AI 办的话"`
	Repeat   string    `json:"repeat" enum:"once,daily,weekly,monthly"`
	AtTime   string    `json:"at_time" doc:"几点办，HH:MM"`
	Weekdays []int32   `json:"weekdays" doc:"每周重复时是周几，1 是周一、7 是周日；其余为空"`
	MonthDay *int32    `json:"month_day" nullable:"true" doc:"每月重复时是几号；当月没有这一天就在月底办"`
	Status   string    `json:"status" enum:"active,paused,done"`
	// DueAt 是下一次办的时刻；暂停和办完的任务这个时刻不再有意义。
	DueAt          time.Time  `json:"due_at"`
	LastRunAt      *time.Time `json:"last_run_at" nullable:"true"`
	ConversationID *uuid.UUID `json:"conversation_id" nullable:"true" doc:"每次的结果都在这个对话里；还没办过时为空"`
}

// StaffTaskList 是本人的定时任务，没办完的按下次时间在前。
type StaffTaskList struct {
	Tasks []StaffTask `json:"tasks"`
}

// StaffTaskIDInput 指明一个本人的定时任务。
type StaffTaskIDInput struct {
	ID uuid.UUID `json:"id" format:"uuid"`
}

// SetStaffTaskPausedInput 暂停或恢复一个本人的定时任务。
type SetStaffTaskPausedInput struct {
	ID     uuid.UUID `json:"id" format:"uuid"`
	Paused bool      `json:"paused"`
}

// DeleteStaffTaskResult 是删掉的定时任务。
type DeleteStaffTaskResult struct {
	ID uuid.UUID `json:"id"`
}

// registerStaffTasks 声明员工管理自己定时任务的操作；新建只在对话里做（my_tasks 工具）。
// 和对话的归档一样是本人的界面整理，不改业务数据，不写操作日志。
func registerStaffTasks(r *ops.Registry) {
	ops.Register(r, ops.Operation[struct{}, StaffTaskList]{
		Name: "list_my_ai_tasks", Summary: "列出本人交给 AI 的定时任务", Kind: ops.Read, Permission: ops.LoggedIn, AI: ops.AINone,
		Handle: func(ctx context.Context, env ops.Env, _ *struct{}) (*StaffTaskList, error) {
			return listStaffTasks(ctx, env.Q, env.Caller.StoreID, env.Caller.StaffID)
		},
	})
	ops.Register(r, ops.Operation[SetStaffTaskPausedInput, StaffTask]{
		Name: "set_my_ai_task_paused", Summary: "暂停或恢复本人的一个定时任务", Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AINone,
		Handle: func(ctx context.Context, env ops.Env, in *SetStaffTaskPausedInput) (*StaffTask, error) {
			return setStaffTaskPaused(ctx, env.Q, env.Now, env.Caller.StoreID, env.Caller.StaffID, in.ID, in.Paused)
		},
	})
	ops.Register(r, ops.Operation[StaffTaskIDInput, DeleteStaffTaskResult]{
		Name: "delete_my_ai_task", Summary: "删掉本人的一个定时任务，之前的结果留在对话里", Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AINone,
		Handle: func(ctx context.Context, env ops.Env, in *StaffTaskIDInput) (*DeleteStaffTaskResult, error) {
			if err := deleteStaffTask(ctx, env.Q, env.Caller.StoreID, env.Caller.StaffID, in.ID); err != nil {
				return nil, err
			}
			return &DeleteStaffTaskResult{ID: in.ID}, nil
		},
	})
}

func staffTaskView(t dbgen.AiStaffTask) StaffTask {
	weekdays := t.Weekdays
	if weekdays == nil {
		weekdays = []int32{}
	}
	return StaffTask{
		ID: t.ID, Title: t.Title, Prompt: t.Prompt, Repeat: t.Repeat, AtTime: t.AtTime, Weekdays: weekdays, MonthDay: t.MonthDay,
		Status: t.Status, DueAt: t.DueAt.Time, LastRunAt: timePointer(t.LastRunAt), ConversationID: t.ConversationID,
	}
}

func listStaffTasks(ctx context.Context, q *dbgen.Queries, storeID, staffID uuid.UUID) (*StaffTaskList, error) {
	rows, err := q.ListStaffTasks(ctx, dbgen.ListStaffTasksParams{StoreID: storeID, StaffID: staffID})
	if err != nil {
		return nil, err
	}
	out := &StaffTaskList{Tasks: make([]StaffTask, len(rows))}
	for i, row := range rows {
		out.Tasks[i] = staffTaskView(row)
	}
	return out, nil
}

func setStaffTaskPaused(ctx context.Context, q *dbgen.Queries, now time.Time, storeID, staffID, id uuid.UUID, paused bool) (*StaffTask, error) {
	task, err := q.LockStaffTask(ctx, dbgen.LockStaffTaskParams{StoreID: storeID, StaffID: staffID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ops.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if task.Status == taskDone {
		return nil, ops.Rule("这个任务已经办完了，要再办请重新定一个")
	}
	status, due := taskPaused, task.DueAt.Time
	if !paused {
		status = taskActive
		switch {
		case task.Repeat != taskOnce:
			// 暂停期间错过的不补，从现在往后算下一次。
			due = nextStaffTaskRun(task, now)
		case !due.After(now):
			return nil, ops.Rule("原定的时间已经过了，请重新定一个")
		}
	}
	saved, err := q.SetStaffTaskStatus(ctx, dbgen.SetStaffTaskStatusParams{Status: status, DueAt: timestamp(due), StoreID: storeID, ID: task.ID})
	if err != nil {
		return nil, err
	}
	view := staffTaskView(saved)
	return &view, nil
}

func deleteStaffTask(ctx context.Context, q *dbgen.Queries, storeID, staffID, id uuid.UUID) error {
	deleted, err := q.DeleteStaffTask(ctx, dbgen.DeleteStaffTaskParams{StoreID: storeID, StaffID: staffID, ID: id})
	if err == nil && deleted == 0 {
		return ops.ErrNotFound
	}
	return err
}

// nextStaffTaskRun 是重复任务严格晚于 after 的下一次时刻，按门店时区；每月的日期超过当月天数时取月底。
func nextStaffTaskRun(task dbgen.AiStaffTask, after time.Time) time.Time {
	clock, err := time.Parse(taskClock, task.AtTime)
	if err != nil {
		panic(fmt.Sprintf("storeai: staff task %s has invalid time %q", task.ID, task.AtTime))
	}
	local := after.In(settings.Location)
	at := func(year int, month time.Month, day int) time.Time {
		return time.Date(year, month, day, clock.Hour(), clock.Minute(), 0, 0, settings.Location)
	}
	if task.Repeat == taskMonthly {
		for months := 0; ; months++ {
			first := time.Date(local.Year(), local.Month()+time.Month(months), 1, 0, 0, 0, 0, settings.Location)
			last := first.AddDate(0, 1, -1).Day()
			if due := at(first.Year(), first.Month(), min(int(*task.MonthDay), last)); due.After(after) {
				return due
			}
		}
	}
	for days := 0; ; days++ {
		due := at(local.Year(), local.Month(), local.Day()+days)
		if due.After(after) && (task.Repeat != taskWeekly || slices.Contains(task.Weekdays, isoWeekday(due))) {
			return due
		}
	}
}

func isoWeekday(t time.Time) int32 {
	if t.Weekday() == time.Sunday {
		return 7
	}
	return int32(t.Weekday())
}

// fireStaffTasks 把到点的定时任务当成本人的一句话发进任务自己的对话，由收件箱照常处理。
// 错过了几次（停机、AI 没开）只补一次；一次性任务发出后就算办完。
func fireStaffTasks(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time) error {
	tasks, err := q.DueStaffTasks(ctx, dbgen.DueStaffTasksParams{StoreID: storeID, Now: timestamp(now)})
	if err != nil {
		return err
	}
	for _, task := range tasks {
		caller := ops.Caller{TenantID: task.TenantID, StoreID: task.StoreID, StaffID: task.StaffID}
		conversation, err := aiconversations.OpenConversation(ctx, q, caller, now, task.ConversationID, task.Title)
		if err != nil {
			return err
		}
		sent := aiconversations.TaskPrefix + taskIntro + task.Prompt
		message, err := aiconversations.AddUserMessage(ctx, q, caller, conversation.ID, now, task.Prompt, &sent, nil, nil)
		if err != nil {
			return err
		}
		if err := emitChatMessage(ctx, q, now, caller, conversation.ID, inboxevent.ChatMessagePayload{MessageID: message.ID, TaskTitle: task.Title}); err != nil {
			return err
		}
		status, due := taskActive, task.DueAt.Time
		if task.Repeat == taskOnce {
			status = taskDone
		} else {
			due = nextStaffTaskRun(task, now)
		}
		if err := q.FinishStaffTaskRun(ctx, dbgen.FinishStaffTaskRunParams{
			Status: status, DueAt: timestamp(due), LastRunAt: timestamp(now), ConversationID: &conversation.ID, StoreID: storeID, ID: task.ID,
		}); err != nil {
			return err
		}
	}
	return nil
}

// notifyStaffTask 在定时任务办完或没办成时给本人发一条提醒，点开就是那个对话；不是定时任务的事件什么都不做。
func notifyStaffTask(ctx context.Context, q *dbgen.Queries, now time.Time, event dbgen.AiInboxEvent, ok bool) error {
	if event.Kind != EventChatMessage || event.SubjectID == nil {
		return nil
	}
	payload, err := inboxevent.DecodePayload[inboxevent.ChatMessagePayload](event.Payload)
	if err != nil || payload.TaskTitle == "" {
		return err
	}
	conversation, err := q.GetAIConversationByID(ctx, dbgen.GetAIConversationByIDParams{StoreID: event.StoreID, ID: *event.SubjectID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	body := fmt.Sprintf("定时任务「%s」办好了，点开对话看结果。", payload.TaskTitle)
	if !ok {
		body = fmt.Sprintf("定时任务「%s」这次没有办成，点开对话看原因。", payload.TaskTitle)
	}
	_, err = PutReminder(ctx, q, now, PutReminderInput{
		StoreID: event.StoreID, RecipientID: conversation.StaffID, Tier: "now",
		Subject: Subject{Kind: SubjectAIConversation, ID: conversation.ID}, Body: body,
	})
	if errors.Is(err, ErrRecipientNotFound) {
		// 员工刚离职：没有人要提醒。
		return nil
	}
	return err
}

var myTasksTool = ops.Tool{
	Name: myTasksName,
	Description: "员工自己的定时任务：到点由你自动办，结果发回给他。只在员工明确要求「定时」「每天/每周/每月」「到时候再办」时新建，要求不清楚先问；" +
		"到点只能查询和起草，不会直接改数据。新建后按返回的 next_run 告诉员工下次什么时候办。" +
		"改时间或内容：先 list 拿到 task_id，delete 后重新 create。",
	Parameters: map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"action"},
		"properties": map[string]any{
			"action":     map[string]any{"type": "string", "enum": []string{"create", "list", "pause", "resume", "delete"}},
			"task_id":    map[string]any{"type": "string", "format": "uuid", "description": "pause、resume、delete 时必填，从 list 取"},
			"title":      map[string]any{"type": "string", "description": "create 必填：简短标题，最多 30 字"},
			"prompt":     map[string]any{"type": "string", "description": "create 必填：到点要办的事，用员工看得懂的话写完整（到时看不到现在的对话），不写时间，不写工具名和字段名，最多 500 字"},
			"repeat":     map[string]any{"type": "string", "enum": []string{taskOnce, taskDaily, taskWeekly, taskMonthly}, "description": "create 必填"},
			"time":       map[string]any{"type": "string", "description": "几点办，24 小时制 HH:MM；除了用 in_minutes 的都必填"},
			"in_minutes": map[string]any{"type": "integer", "description": "只用于 once：多少分钟以后办，和 time、date 二选一"},
			"date":       map[string]any{"type": "string", "description": "只用于 once：哪一天 YYYY-MM-DD；不填就是下一个到这个钟点的时候"},
			"weekdays":   map[string]any{"type": "array", "items": map[string]any{"type": "integer", "minimum": 1, "maximum": 7}, "description": "weekly 必填：1 是周一，7 是周日"},
			"month_day":  map[string]any{"type": "integer", "minimum": 1, "maximum": 31, "description": "monthly 必填：几号"},
		},
	},
}

type staffTaskArgs struct {
	Action    string    `json:"action"`
	TaskID    uuid.UUID `json:"task_id"`
	Title     string    `json:"title"`
	Prompt    string    `json:"prompt"`
	Repeat    string    `json:"repeat"`
	Time      string    `json:"time"`
	InMinutes int       `json:"in_minutes"`
	Date      string    `json:"date"`
	Weekdays  []int32   `json:"weekdays"`
	MonthDay  *int32    `json:"month_day"`
}

type staffTaskTool struct {
	tx                         func(ctx context.Context, fn func(q *dbgen.Queries) error) error
	tenantID, storeID, staffID uuid.UUID
	now                        time.Time
}

// staffTaskFact 是给模型看的一个任务：时刻写成门店当地时间。
type staffTaskFact struct {
	ID       uuid.UUID `json:"task_id"`
	Title    string    `json:"title"`
	Prompt   string    `json:"prompt"`
	Repeat   string    `json:"repeat"`
	Time     string    `json:"time"`
	Weekdays []int32   `json:"weekdays,omitempty"`
	MonthDay *int32    `json:"month_day,omitempty"`
	Status   string    `json:"status"`
	NextRun  string    `json:"next_run,omitempty"`
}

func newStaffTaskFact(t StaffTask) staffTaskFact {
	fact := staffTaskFact{ID: t.ID, Title: t.Title, Prompt: t.Prompt, Repeat: t.Repeat, Time: t.AtTime, Weekdays: t.Weekdays, MonthDay: t.MonthDay, Status: t.Status}
	if t.Status == taskActive {
		fact.NextRun = t.DueAt.In(settings.Location).Format(taskMinute)
	}
	return fact
}

func (t staffTaskTool) call(ctx context.Context, raw string) (json.RawMessage, error) {
	var in staffTaskArgs
	if err := json.Unmarshal(ops.RepairJSONSyntax([]byte(raw)), &in); err != nil {
		return nil, ops.Rule("定时任务的参数格式不正确")
	}
	out := map[string]any{"now": t.now.In(settings.Location).Format(taskMinute)}
	err := t.tx(ctx, func(q *dbgen.Queries) error {
		switch in.Action {
		case "list":
			list, err := listStaffTasks(ctx, q, t.storeID, t.staffID)
			if err != nil {
				return err
			}
			facts := make([]staffTaskFact, len(list.Tasks))
			for i, task := range list.Tasks {
				facts[i] = newStaffTaskFact(task)
			}
			out["tasks"] = facts
			return nil
		case "create":
			task, err := t.create(ctx, q, in)
			if err != nil {
				return err
			}
			out["task"] = newStaffTaskFact(task)
			return nil
		case "pause", "resume":
			task, err := setStaffTaskPaused(ctx, q, t.now, t.storeID, t.staffID, in.TaskID, in.Action == "pause")
			if err != nil {
				return staffTaskMissing(err)
			}
			out["task"] = newStaffTaskFact(*task)
			return nil
		case "delete":
			out["deleted"] = in.TaskID
			return staffTaskMissing(deleteStaffTask(ctx, q, t.storeID, t.staffID, in.TaskID))
		}
		return ops.Rule("action 只能是 create、list、pause、resume、delete")
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

func staffTaskMissing(err error) error {
	if errors.Is(err, ops.ErrNotFound) {
		return ops.Rule("没有这个定时任务，先用 list 查编号")
	}
	return err
}

func (t staffTaskTool) create(ctx context.Context, q *dbgen.Queries, in staffTaskArgs) (StaffTask, error) {
	task, err := planStaffTask(in, t.now)
	if err != nil {
		return StaffTask{}, err
	}
	if err := q.LockStaffTasks(ctx, t.staffID); err != nil {
		return StaffTask{}, err
	}
	open, err := q.CountOpenStaffTasks(ctx, dbgen.CountOpenStaffTasksParams{StoreID: t.storeID, StaffID: t.staffID})
	if err != nil {
		return StaffTask{}, err
	}
	if open >= maxStaffTasks {
		return StaffTask{}, ops.Rule(fmt.Sprintf("每人最多 %d 个定时任务，先删掉不用的", maxStaffTasks))
	}
	saved, err := q.InsertStaffTask(ctx, dbgen.InsertStaffTaskParams{
		TenantID: t.tenantID, StoreID: t.storeID, StaffID: t.staffID, Title: task.Title, Prompt: task.Prompt, Repeat: task.Repeat,
		AtTime: task.AtTime, Weekdays: task.Weekdays, MonthDay: task.MonthDay, DueAt: task.DueAt, CreatedAt: timestamp(t.now),
	})
	if err != nil {
		return StaffTask{}, err
	}
	return staffTaskView(saved), nil
}

// planStaffTask 校验新任务的参数并算好第一次的时刻。
func planStaffTask(in staffTaskArgs, now time.Time) (dbgen.AiStaffTask, error) {
	task := dbgen.AiStaffTask{Title: strings.TrimSpace(in.Title), Prompt: strings.TrimSpace(in.Prompt), Repeat: in.Repeat, Weekdays: []int32{}}
	if n := utf8.RuneCountInString(task.Title); n < 1 || n > maxTaskTitleRunes {
		return task, ops.Rule(fmt.Sprintf("标题要有，最多 %d 字", maxTaskTitleRunes))
	}
	if n := utf8.RuneCountInString(task.Prompt); n < 1 || n > maxTaskPromptRunes {
		return task, ops.Rule(fmt.Sprintf("要办的事要写清楚，最多 %d 字", maxTaskPromptRunes))
	}
	if in.Repeat == taskOnce && in.InMinutes != 0 {
		if in.InMinutes < 1 || time.Duration(in.InMinutes) > maxTaskAhead/time.Minute {
			return task, ops.Rule("一次性任务只能定在一年以内")
		}
		due := now.Add(time.Duration(in.InMinutes) * time.Minute)
		task.AtTime, task.DueAt = due.In(settings.Location).Format(taskClock), timestamp(due)
		return task, nil
	}
	clock, err := time.Parse(taskClock, in.Time)
	if err != nil {
		return task, ops.Rule("时间要写成 24 小时制的 HH:MM")
	}
	task.AtTime = clock.Format(taskClock)
	switch in.Repeat {
	case taskOnce:
		if in.Date == "" {
			task.DueAt = timestamp(nextStaffTaskRun(dbgen.AiStaffTask{Repeat: taskDaily, AtTime: task.AtTime}, now))
			return task, nil
		}
		due, err := time.ParseInLocation(taskMinute, in.Date+" "+task.AtTime, settings.Location)
		if err != nil {
			return task, ops.Rule("日期要写成 YYYY-MM-DD")
		}
		if !due.After(now) {
			return task, ops.Rule("这个时间已经过了，现在是 " + now.In(settings.Location).Format(taskMinute))
		}
		if due.Sub(now) > maxTaskAhead {
			return task, ops.Rule("一次性任务只能定在一年以内")
		}
		task.DueAt = timestamp(due)
		return task, nil
	case taskDaily:
	case taskWeekly:
		task.Weekdays = slices.Clone(in.Weekdays)
		slices.Sort(task.Weekdays)
		task.Weekdays = slices.Compact(task.Weekdays)
		if len(task.Weekdays) == 0 || task.Weekdays[0] < 1 || task.Weekdays[len(task.Weekdays)-1] > 7 {
			return task, ops.Rule("每周的任务要说明周几，1 是周一、7 是周日")
		}
	case taskMonthly:
		if in.MonthDay == nil || *in.MonthDay < 1 || *in.MonthDay > 31 {
			return task, ops.Rule("每月的任务要说明几号")
		}
		task.MonthDay = in.MonthDay
	default:
		return task, ops.Rule("重复方式只能是 once、daily、weekly、monthly")
	}
	task.DueAt = timestamp(nextStaffTaskRun(task, now))
	return task, nil
}
