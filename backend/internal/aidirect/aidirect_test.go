package aidirect_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/aidirect"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

type fixture struct {
	*optest.Shop
	wang  uuid.UUID
	queue uuid.UUID
	// conversation 是 execute 记录挂在的对话。
	conversation uuid.UUID
	// 店长有轮牌操作、预约管理和安全标签权限；助理只有看轮牌的权限，没有一项能执行反向操作。
	manager, assistant, stylist string
}

func open(t *testing.T) *fixture {
	t.Helper()
	s := optest.OpenShop(t)
	s.SetNow(time.Date(2026, 6, 12, 12, 0, 0, 0, settings.Location))
	f := &fixture{Shop: s, conversation: uuid.New()}
	f.wang, _ = s.Hire("小王", "301", "wang", s.Role("发型师"))
	_, f.manager = s.Hire("店长甲", "302", "manager-a", s.Role("店长"))
	_, f.assistant = s.Hire("助理甲", "303", "assistant-a", s.Role("助理"))
	_, f.stylist = s.Hire("发型师乙", "304", "stylist-b", s.Role("发型师"))
	f.queue = uuid.MustParse(s.Call(t, s.Owner, "create_rotation_queue", map[string]any{"name": "剪发牌"}, 200).Body["id"].(string))
	s.Call(t, s.Owner, "set_queue_members", map[string]any{"queue_id": f.queue, "staff_ids": []uuid.UUID{f.wang}}, 200)
	s.Call(t, s.Owner, "join_rotation", map[string]any{"queue_id": f.queue, "staff_id": f.wang}, 200)
	return f
}

func (f *fixture) rules(t *testing.T) settings.Rules {
	t.Helper()
	var rules settings.Rules
	err := db.InTenantReadOnly(t.Context(), f.Pool, f.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		_, rules, err = settings.CurrentRules(t.Context(), q, f.Res.StoreID, f.Now())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return rules
}

type recorder struct {
	calls   []aidirect.ClassifyRequest
	verdict aidirect.Verdict
	err     error
}

func allow() *recorder {
	return &recorder{verdict: aidirect.Verdict{Allowed: true, Quote: "小王先休息二十分钟", Source: "model"}}
}

func (r *recorder) classify(_ context.Context, req aidirect.ClassifyRequest) (aidirect.Verdict, error) {
	r.calls = append(r.calls, req)
	return r.verdict, r.err
}

func (f *fixture) execute(t *testing.T, token string, c *recorder, name string, args any, words ...string) aidirect.Result {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	executor := &aidirect.Executor{Registry: f.Registry, Rules: f.rules(t), Classify: c.classify, ConversationID: f.conversation}
	res, err := executor.Execute(t.Context(), f.MustCaller(token), aidirect.Call{Name: name, Arguments: raw, StaffWords: words})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (f *fixture) rest(minutes int) map[string]any {
	return map[string]any{"queue_id": f.queue, "staff_id": f.wang, "minutes": minutes}
}

func (f *fixture) status(t *testing.T) string {
	t.Helper()
	view := f.Call(t, f.Owner, "get_rotation", map[string]any{"queue_id": f.queue, "date": settings.Date(f.Now()).Format(settings.DateLayout)}, 200).Body
	for _, entry := range view["entries"].([]any) {
		e := entry.(map[string]any)
		if e["staff"].(map[string]any)["name"] == "小王" {
			return e["status"].(string)
		}
	}
	t.Fatal("小王不在轮牌里")
	return ""
}

func (f *fixture) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	n := dbtest.QueryScalar[int](t, f.Pool, f.Res.TenantID, sql, args...)
	return n
}

// views 按 token 对应的人算出这个对话全部记录的视图（对话页给人看的那份）。
func (f *fixture) views(t *testing.T, token string) []aidirect.ActionView {
	t.Helper()
	caller := f.MustCaller(token)
	var out []aidirect.ActionView
	err := db.InTenantReadOnly(t.Context(), f.Pool, f.Res.TenantID, func(q *dbgen.Queries) error {
		rows, err := q.ListAIDirectActionsByConversation(t.Context(), dbgen.ListAIDirectActionsByConversationParams{StoreID: f.Res.StoreID, ConversationID: &f.conversation})
		if err != nil {
			return err
		}
		out, err = aidirect.Views(t.Context(), q, f.Registry, caller, f.Now(), rows)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *fixture) actions(t *testing.T) int {
	return f.count(t, "SELECT count(*) FROM ai_direct_actions")
}

func TestLowRiskDeclarations(t *testing.T) {
	s := optest.OpenShop(t)
	declared := map[string]string{}
	for _, info := range s.Registry.LowRiskOperations() {
		declared[info.Name] = info.Inverse
	}
	operations := map[string]ops.OperationInfo{}
	for _, info := range s.Registry.Operations() {
		operations[info.Name] = info
	}
	if len(declared) == 0 {
		t.Fatal("no low risk operation is declared")
	}
	for name, inverse := range declared {
		op := operations[name]
		if op.Kind != ops.Write || op.AI != ops.AIDraft {
			t.Errorf("%s: low risk must be an AIDraft write operation, got kind %v ai %v", name, op.Kind, op.AI)
		}
		if op.HighRisk {
			t.Errorf("%s: low risk and high risk are exclusive", name)
		}
		if name == ops.ComposeDraft {
			t.Errorf("%s: a draft group is never low risk", name)
		}
		back, ok := operations[inverse]
		if !ok || back.Kind != ops.Write {
			t.Errorf("%s: inverse %q must be a registered write operation", name, inverse)
		}
		if _, ok := s.Registry.InversePermission(inverse); !ok {
			t.Errorf("%s: inverse %q has no permission", name, inverse)
		}
	}
	var listed []string
	for _, o := range settings.AIDirectOperations {
		listed = append(listed, o.Operation)
	}
	slices.Sort(listed)
	var names []string
	for name := range declared {
		names = append(names, name)
	}
	slices.Sort(names)
	if !slices.Equal(listed, names) {
		t.Fatalf("settings switches %v must match the low risk operations %v", listed, names)
	}
	if declared["confirm_appointment"] != "" {
		t.Fatal("confirm_appointment has no inverse and must not be low risk")
	}
}

func TestExecutesInTheStaffMembersConversationAndUndoesThroughTheInverse(t *testing.T) {
	f := open(t)
	c := allow()
	res := f.execute(t, f.manager, c, "rest_staff", f.rest(20), "小王先休息二十分钟")
	if !res.Executed || res.Action == nil {
		t.Fatalf("not executed: %+v", res)
	}
	if got := f.status(t); got != "resting" {
		t.Fatalf("status = %s, want resting", got)
	}
	if !strings.HasPrefix(res.Action.Summary, "已改：小王休息 20 分钟") || !res.Action.Undoable || res.Action.Undone {
		t.Fatalf("action = %+v", res.Action)
	}
	if len(c.calls) != 1 || !strings.Contains(c.calls[0].Target, "小王") || c.calls[0].StaffWords[0] != "小王先休息二十分钟" {
		t.Fatalf("classifier request = %+v", c.calls)
	}
	if f.actions(t) != 1 || f.count(t, "SELECT count(*) FROM audit_log WHERE action = $1 AND target_kind = 'ai_direct_action' AND target_id = $2", aidirect.AuditExecute, res.Action.ID) != 1 {
		t.Fatal("execution must leave one record and one audit row")
	}
	// 撤回：用撤回人自己的权限走反向操作。
	undone := f.Call(t, f.manager, "undo_ai_action", map[string]any{"id": res.Action.ID}, 200).Body
	if undone["undone"] != true || undone["undoable"] != false {
		t.Fatalf("undone view = %v", undone)
	}
	if got := f.status(t); got != "waiting" {
		t.Fatalf("status after undo = %s, want waiting", got)
	}
	if f.count(t, "SELECT count(*) FROM audit_log WHERE action = $1 AND target_id = $2", aidirect.AuditUndo, res.Action.ID) != 1 {
		t.Fatal("undo must leave an audit row")
	}
	// 只能撤一次。
	r := f.Call(t, f.manager, "undo_ai_action", map[string]any{"id": res.Action.ID}, 409)
	if r.Detail() != "这一项已经撤回过了，不能再撤" {
		t.Fatalf("second undo detail = %q", r.Detail())
	}
}

func TestUndoIsRejectedAfterTheBusinessDay(t *testing.T) {
	f := open(t)
	res := f.execute(t, f.manager, allow(), "rest_staff", f.rest(20), "小王先休息二十分钟")
	if views := f.views(t, f.manager); len(views) != 1 || !views[0].Undoable {
		t.Fatalf("same day views = %+v, want one undoable", views)
	}
	f.SetNow(f.Now().Add(24 * time.Hour))
	if views := f.views(t, f.manager); len(views) != 1 || views[0].Undoable || views[0].Undone {
		t.Fatalf("next day views = %+v, want one that can no longer be undone", views)
	}
	r := f.Call(t, f.manager, "undo_ai_action", map[string]any{"id": res.Action.ID}, 409)
	if r.Detail() != "已经过了当天营业日，不能再撤回，请手动改" {
		t.Fatalf("detail = %q", r.Detail())
	}
}

func TestSwitchOffAndClassifierRefusalDraftWithTheReason(t *testing.T) {
	f := open(t)
	words := []string{"小王先休息二十分钟"}
	cases := []struct {
		name  string
		c     *recorder
		words []string
		want  string
	}{
		{"classifier refuses", &recorder{verdict: aidirect.Verdict{Reason: "员工只是在问，没有要求改"}}, words, "不能直接办，已改为起草：员工只是在问，没有要求改"},
		{"classifier fails", &recorder{err: errors.New("boom")}, words, "分类器暂时不可用，已改为起草"},
		{"no staff words", allow(), nil, "没有员工本轮的话可以当作授权，已改为起草"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := f.execute(t, f.manager, tc.c, "rest_staff", f.rest(20), tc.words...)
			if res.Executed || res.Note != tc.want {
				t.Fatalf("result = %+v, want a draft with %q", res, tc.want)
			}
			if f.actions(t) != 0 || f.status(t) != "waiting" {
				t.Fatal("a refused execution must change nothing")
			}
		})
	}
	// 门店把这一项关掉：不问分类器，直接起草；别的项不受影响。
	f.Call(t, f.Owner, "change_setting", map[string]any{"key": "ai_direct_rest_staff", "value": "off", "effective_from": settings.Date(f.Now()).Format(settings.DateLayout)}, 200)
	c := allow()
	res := f.execute(t, f.manager, c, "rest_staff", f.rest(20), words...)
	if res.Executed || !strings.Contains(res.Note, "店里把这项操作设成了需要人确认") || len(c.calls) != 0 || f.actions(t) != 0 {
		t.Fatalf("switch off: result %+v classifier calls %d", res, len(c.calls))
	}
	if other := f.execute(t, f.manager, allow(), "leave_rotation", map[string]any{"queue_id": f.queue, "staff_id": f.wang}, "小王下班了"); !other.Executed {
		t.Fatalf("the switch is per operation, got %+v", other)
	}
}

func TestExecutionUsesTheStaffMembersOwnPermissions(t *testing.T) {
	f := open(t)
	c := allow()
	// 发型师没有轮牌操作权限：不执行、不问分类器、不留记录。
	res := f.execute(t, f.stylist, c, "rest_staff", f.rest(20), "小王先休息二十分钟")
	if res.Executed || len(c.calls) != 0 || f.actions(t) != 0 || f.status(t) != "waiting" {
		t.Fatalf("a stylist must not rest someone through the AI: %+v", res)
	}
	// 名单外的操作不由这里办。
	executor := &aidirect.Executor{Registry: f.Registry}
	if executor.Handles("drag_turn") || !executor.Handles("rest_staff") {
		t.Fatal("only the listed operations are handled")
	}
}

func TestUndoNeedsTheInversePermission(t *testing.T) {
	f := open(t)
	res := f.execute(t, f.manager, allow(), "rest_staff", f.rest(20), "小王先休息二十分钟")
	// 助理没有轮牌操作权限，撤不了，对话里也不给撤回按钮；店长的视图里能撤。
	if views := f.views(t, f.assistant); len(views) != 1 || views[0].Undoable {
		t.Fatalf("assistant views = %+v, want one that is not undoable", views)
	}
	if views := f.views(t, f.manager); len(views) != 1 || !views[0].Undoable {
		t.Fatalf("manager views = %+v, want one undoable", views)
	}
	if r := f.Call(t, f.assistant, "undo_ai_action", map[string]any{"id": res.Action.ID}, 0); r.Status != 403 || r.Detail() != "permission denied" {
		t.Fatalf("assistant undo status = %d %s", r.Status, r.Detail())
	}
	if f.status(t) != "resting" {
		t.Fatal("a refused undo must change nothing")
	}
	// 有权限的另一个人可以撤；记录由撤回的人署名。
	f.Call(t, f.Owner, "undo_ai_action", map[string]any{"id": res.Action.ID}, 200)
	if f.count(t, "SELECT count(*) FROM ai_direct_actions WHERE undone_by = $1", f.Res.OwnerID) != 1 {
		t.Fatal("the undoer must be recorded")
	}
}

func TestUndoIsRejectedWhenLaterEventsUsedTheObject(t *testing.T) {
	f := open(t)
	start := time.Date(2026, 6, 12, 15, 0, 0, 0, settings.Location)
	end := start.Add(time.Hour)
	block := f.Call(t, f.Owner, "create_block", map[string]any{"staff_id": f.wang, "starts_at": start, "ends_at": end}, 200).Body
	res := f.execute(t, f.manager, allow(), "cancel_block", map[string]any{"id": block["id"]}, "取消小王三点的占位")
	if !res.Executed {
		t.Fatalf("not executed: %+v", res)
	}
	// 占位取消之后，这段时间被约走了：撤回（重新占位）会撞上。
	item := f.Call(t, f.Owner, "create_position", map[string]any{"name": "大工"}, 200).Body["id"]
	itemBody := f.Call(t, f.Owner, "create_item", map[string]any{
		"name": "剪发", "price": "100", "discountable": true, "duration_minutes": 45, "bookable": true,
		"labor_fee_amount": nil, "labor_fee_percent": nil, "positions": []any{map[string]any{"position_id": item, "required": true}}, "level_prices": []any{}, "member_prices": []any{},
	}, 200).Body
	customer := f.Call(t, f.Owner, "create_customer", map[string]any{"name": "顾客甲", "phone": "13800000001"}, 200).Body["customer"].(map[string]any)["id"]
	f.Call(t, f.Owner, "create_appointment", map[string]any{"customer_id": customer, "staff_id": f.wang, "starts_at": start, "items": []any{map[string]any{"item_id": itemBody["id"]}}}, 200)
	r := f.Call(t, f.manager, "undo_ai_action", map[string]any{"id": res.Action.ID}, 409)
	if !strings.HasPrefix(r.Detail(), "撤回不了：") || !strings.HasSuffix(r.Detail(), "（执行之后又有变化用到了它，请手动改）") {
		t.Fatalf("detail = %q", r.Detail())
	}
	if f.count(t, "SELECT count(*) FROM ai_direct_actions WHERE undone_at IS NOT NULL") != 0 {
		t.Fatal("a rejected undo must not be recorded as done")
	}
}

func TestRecordsAreIsolatedByStore(t *testing.T) {
	f := open(t)
	res := f.execute(t, f.manager, allow(), "rest_staff", f.rest(20), "小王先休息二十分钟")
	// 同一租户的另一家门店看不到、也撤不了这条记录。
	otherStore := uuid.New()
	if _, err := f.Pool.Exec(t.Context(), "INSERT INTO stores (id,tenant_id,name) VALUES ($1,$2,'另一门店')", otherStore, f.Res.TenantID); err != nil {
		t.Fatal(err)
	}
	var visible int
	err := db.InTenantReadOnly(t.Context(), f.Pool, f.Res.TenantID, func(q *dbgen.Queries) error {
		rows, err := q.ListAIDirectActionsByConversation(t.Context(), dbgen.ListAIDirectActionsByConversationParams{StoreID: otherStore, ConversationID: &f.conversation})
		visible = len(rows)
		return err
	})
	if err != nil || visible != 0 {
		t.Fatalf("other store sees %d rows (err %v)", visible, err)
	}
	other := f.MustCaller(f.manager)
	other.StoreID = otherStore
	if r := f.HTTP(t, &other, "undo_ai_action", map[string]any{"id": res.Action.ID}); r.Status != 409 || r.Detail() != "没找到这条记录" {
		t.Fatalf("another store undo: %d %s", r.Status, r.Detail())
	}
	// 别的租户在行级安全下一行也看不到。
	otherTenant, _ := dbtest.NewTenant(t, f.Pool, "别家")
	tx := dbtest.AppTx(t, f.Pool, otherTenant)
	var n int
	if err := tx.QueryRow(t.Context(), "SELECT count(*) FROM ai_direct_actions").Scan(&n); err != nil || n != 0 {
		t.Fatalf("other tenant sees %d rows (err %v)", n, err)
	}
	if f.status(t) != "resting" {
		t.Fatal("the refused undo must change nothing")
	}
}

// #727：同一轮运行（RunID）重放同一操作、同样参数时，直接返回已有结果，不再次执行业务写入、不再叫分类器、不新增记录；
// 不同运行编号或不同参数仍然正常执行。模拟「工具提交之后、回答提交之前崩溃」后的重放。
func TestExecuteDirectReplayIsIdempotentPerRunAndInput(t *testing.T) {
	f := open(t)
	c := allow()
	runID := uuid.New()
	executor := func(now time.Time) *aidirect.Executor {
		return &aidirect.Executor{Registry: f.Registry, Rules: f.rules(t), Classify: c.classify, ConversationID: f.conversation, RunID: &runID, Now: func() time.Time { return now }}
	}
	call := func(e *aidirect.Executor, minutes int) (aidirect.Result, error) {
		raw, _ := json.Marshal(f.rest(minutes))
		return e.Execute(t.Context(), f.MustCaller(f.manager), aidirect.Call{Name: "rest_staff", Arguments: raw, StaffWords: []string{"小王先休息"}})
	}
	// 第一次：真正执行，1 条记录，分类器 1 次。
	first, err := call(executor(f.Now()), 20)
	if err != nil || !first.Executed || first.Action == nil {
		t.Fatalf("first exec: %+v %v", first, err)
	}
	if f.status(t) != "resting" || f.actions(t) != 1 || len(c.calls) != 1 {
		t.Fatalf("after first: status=%s actions=%d classifier=%d", f.status(t), f.actions(t), len(c.calls))
	}
	// 重放（同 run、同操作、同参数、同一时刻的现在）：返回同一 action id、同样结果，不重复写；分类器不再问。
	replay, err := call(executor(f.Now()), 20)
	var firstJSON, replayJSON any
	if err := json.Unmarshal(first.Result, &firstJSON); err != nil {
		t.Fatal(err)
	}
	if len(replay.Result) == 0 {
		t.Fatalf("replay result empty: replay=%+v err=%v first=%+v firstResult=%s", replay, err, first, first.Result)
	}
	if err := json.Unmarshal(replay.Result, &replayJSON); err != nil {
		t.Fatal(err)
	}
	if err != nil || !replay.Executed || replay.Action == nil || replay.Action.ID != first.Action.ID || !reflect.DeepEqual(firstJSON, replayJSON) || replay.Action.Summary != first.Action.Summary || replay.Action.Undoable != first.Action.Undoable {
		t.Fatalf("replay mismatch: first=%+v %s replay=%+v %s err=%v", first.Action, first.Result, replay.Action, replay.Result, err)
	}
	if f.status(t) != "resting" || f.actions(t) != 1 || len(c.calls) != 1 {
		t.Fatalf("after replay: status=%s actions=%d classifier=%d (replay must not re-execute/classify)", f.status(t), f.actions(t), len(c.calls))
	}
	// 同 run、不同参数（30 分钟）：不是重放，正常再执行一次（小王休息延长到 30 分钟），记录 2 条。
	// 先把状态恢复 waiting 便于第二次执行：撤回上一条。
	f.Call(t, f.manager, "undo_ai_action", map[string]any{"id": first.Action.ID}, 200)
	c.calls = nil
	second, err := call(executor(f.Now()), 30)
	if err != nil || !second.Executed || second.Action == nil || second.Action.ID == first.Action.ID || f.actions(t) != 2 || len(c.calls) != 1 {
		t.Fatalf("different args same run must execute: %+v actions=%d classifier=%d err=%v", second, f.actions(t), len(c.calls), err)
	}
	// 不同运行编号、同操作同参数：不是重放，会再次执行（新的工单/轮次里的同一个要求）。
	f.Call(t, f.manager, "undo_ai_action", map[string]any{"id": second.Action.ID}, 200)
	c.calls = nil
	otherRun := aidirect.Executor{Registry: f.Registry, Rules: f.rules(t), Classify: c.classify, ConversationID: f.conversation, RunID: new(uuid.New()), Now: f.Now}
	third, err := call(&otherRun, 20)
	if err != nil || !third.Executed || third.Action == nil || third.Action.ID == first.Action.ID || f.actions(t) != 3 || len(c.calls) != 1 {
		t.Fatalf("different run must execute: %+v actions=%d classifier=%d err=%v", third, f.actions(t), len(c.calls), err)
	}
}
