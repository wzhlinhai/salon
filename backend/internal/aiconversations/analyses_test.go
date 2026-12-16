package aiconversations_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

// seedAnalysis 存一次分析（带 imageTitles 里的图），模拟运行中的 analyze_data；返回分析编号和各图编号。
func seedAnalysis(t *testing.T, s *optest.Shop, caller ops.Caller, conversation uuid.UUID, code string, at time.Time, imageTitles ...string) (uuid.UUID, []uuid.UUID) {
	t.Helper()
	return seedAnalysisIn(t, s, caller, conversation, testRun, code, at, imageTitles...)
}

// testRun 是多数测试里「这一轮」的编号（收件箱事件编号）；要区分轮次的测试自己另起。
var testRun = uuid.MustParse("00000000-0000-7000-8000-0000000000a1")

func seedAnalysisIn(t *testing.T, s *optest.Shop, caller ops.Caller, conversation, run uuid.UUID, code string, at time.Time, imageTitles ...string) (uuid.UUID, []uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	tx := dbtest.AppTx(t, s.Pool, caller.TenantID)
	q := dbgen.New(tx)
	id, err := q.InsertAIAnalysis(ctx, dbgen.InsertAIAnalysisParams{
		TenantID: caller.TenantID, StoreID: caller.StoreID, ConversationID: conversation, RunID: run,
		Datasets: []string{"orders", "customers"}, Code: code, Output: "输出：" + code, ExitCode: 0, CreatedAt: pgtypeStamp(at),
	})
	if err != nil {
		t.Fatal(err)
	}
	var images []uuid.UUID
	for i, title := range imageTitles {
		image, err := q.InsertAIAnalysisImage(ctx, dbgen.InsertAIAnalysisImageParams{
			TenantID: caller.TenantID, StoreID: caller.StoreID, ConversationID: conversation, AnalysisID: &id, Title: title, Png: fakePNG,
			CreatedAt: pgtypeStamp(at.Add(time.Duration(i) * time.Millisecond)),
		})
		if err != nil {
			t.Fatal(err)
		}
		images = append(images, image)
	}
	dbtest.Commit(t, tx)
	return id, images
}

// saveAnswer 走真实的存回答路径（和收件箱运行同一个函数），失败说明用 failed。
func saveAnswer(t *testing.T, s *optest.Shop, caller ops.Caller, conversation uuid.UUID, at time.Time, reply string, failed bool) uuid.UUID {
	t.Helper()
	return saveAnswerIn(t, s, caller, conversation, testRun, at, reply, failed)
}

func saveAnswerIn(t *testing.T, s *optest.Shop, caller ops.Caller, conversation, run uuid.UUID, at time.Time, reply string, failed bool) uuid.UUID {
	t.Helper()
	tx := dbtest.AppTx(t, s.Pool, caller.TenantID)
	q := dbgen.New(tx)
	var message dbgen.AiConversationMessage
	var err error
	if failed {
		message, err = aiconversations.AddFailureMessage(context.Background(), q, caller.TenantID, caller.StoreID, conversation, run, at, reply)
	} else {
		message, err = aiconversations.AddAssistantMessage(context.Background(), q, caller, conversation, run, at, ai.Answer{Reply: reply})
	}
	if err != nil {
		t.Fatal(err)
	}
	dbtest.Commit(t, tx)
	return message.ID
}

func sayUser(t *testing.T, s *optest.Shop, caller ops.Caller, conversation uuid.UUID, at time.Time, content string) {
	t.Helper()
	tx := dbtest.AppTx(t, s.Pool, caller.TenantID)
	if _, err := aiconversations.AddUserMessage(context.Background(), dbgen.New(tx), caller, conversation, at, content, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	dbtest.Commit(t, tx)
}

func messagesOf(t *testing.T, s *optest.Shop, conversation uuid.UUID) []map[string]any {
	t.Helper()
	detail := call(t, s, s.Owner, "get_ai_conversation", map[string]any{"id": conversation}).Body
	var out []map[string]any
	for _, m := range detail["messages"].([]any) {
		out = append(out, m.(map[string]any))
	}
	return out
}

func analysesOf(m map[string]any) []map[string]any {
	var out []map[string]any
	for _, a := range m["analyses"].([]any) {
		out = append(out, a.(map[string]any))
	}
	return out
}

func newConversation(t *testing.T, s *optest.Shop, caller ops.Caller, at time.Time) uuid.UUID {
	t.Helper()
	return seedConversation(t, s, caller, "分析", at, []seedMessage{{role: "user", content: "分析一下", at: at}})
}

// 回答存进对话时，本轮已跑的分析挂到这条回答；下一轮的分析挂到下一条回答，不会回头挂到上一条；别的会话的不动。
func TestAnalysesAttachToTheAnswerThatFollowsThem(t *testing.T) {
	s := optest.OpenShop(t)
	owner := s.MustCaller(s.Owner)
	t0 := time.Now()
	conversation := newConversation(t, s, owner, t0)
	other := newConversation(t, s, owner, t0)

	seedAnalysis(t, s, owner, conversation, "round1-a", t0.Add(time.Second), "图一")
	seedAnalysis(t, s, owner, conversation, "round1-b", t0.Add(2*time.Second))
	seedAnalysis(t, s, owner, other, "other-conversation", t0.Add(3*time.Second))
	first := saveAnswer(t, s, owner, conversation, t0.Add(4*time.Second), "第一轮回答", false)

	sayUser(t, s, owner, conversation, t0.Add(5*time.Second), "再来一轮")
	seedAnalysis(t, s, owner, conversation, "round2", t0.Add(6*time.Second))
	second := saveAnswer(t, s, owner, conversation, t0.Add(7*time.Second), "第二轮回答", false)

	messages := messagesOf(t, s, conversation)
	if len(messages) != 4 {
		t.Fatalf("messages = %d, want 4", len(messages))
	}
	if messages[0]["analyses"] == nil || len(analysesOf(messages[0])) != 0 || len(analysesOf(messages[2])) != 0 {
		t.Errorf("user messages carry analyses: %v / %v", messages[0]["analyses"], messages[2]["analyses"])
	}
	if messages[1]["id"] != first.String() || messages[3]["id"] != second.String() {
		t.Fatalf("answers are %v and %v, want %s and %s", messages[1]["id"], messages[3]["id"], first, second)
	}
	one, two := analysesOf(messages[1]), analysesOf(messages[3])
	if len(one) != 2 || one[0]["code"] != "round1-a" || one[1]["code"] != "round1-b" {
		t.Errorf("first answer analyses = %v", one)
	}
	if len(two) != 1 || two[0]["code"] != "round2" {
		t.Errorf("second answer analyses = %v", two)
	}
	// 别的会话里的分析仍没挂上，也不出现在任何一条回答里。
	for _, m := range messages {
		for _, a := range analysesOf(m) {
			if a["code"] == "other-conversation" {
				t.Errorf("an analysis of another conversation shows up in %v", m["id"])
			}
		}
	}
	otherMessages := messagesOf(t, s, other)
	if len(analysesOf(otherMessages[0])) != 0 {
		t.Errorf("other conversation's user message has analyses")
	}
	if got := unattached(t, s, other); got != 1 {
		t.Errorf("other conversation unattached analyses = %d, want 1", got)
	}
}

func unattached(t *testing.T, s *optest.Shop, conversation uuid.UUID) int {
	t.Helper()
	n := dbtest.QueryScalar[int](t, s.Pool, s.Res.TenantID, `SELECT count(*) FROM ai_analyses WHERE conversation_id = $1 AND message_id IS NULL`, conversation)
	return n
}

// 失败说明同样接住本轮已跑的分析（失败前跑出来的代码和图照样给员工看）。
func TestAnalysesAttachToTheFailureNote(t *testing.T) {
	s := optest.OpenShop(t)
	owner := s.MustCaller(s.Owner)
	t0 := time.Now()
	conversation := newConversation(t, s, owner, t0)
	seedAnalysis(t, s, owner, conversation, "before-failure", t0.Add(time.Second), "图")
	failure := saveAnswer(t, s, owner, conversation, t0.Add(2*time.Second), "这次没答成", true)

	messages := messagesOf(t, s, conversation)
	last := messages[len(messages)-1]
	if last["id"] != failure.String() || last["failed"] != true {
		t.Fatalf("last message = %v", last)
	}
	got := analysesOf(last)
	if len(got) != 1 || got[0]["code"] != "before-failure" || len(got[0]["images"].([]any)) != 1 {
		t.Errorf("failure note analyses = %v", got)
	}
	if unattached(t, s, conversation) != 0 {
		t.Errorf("analysis left unattached after the failure note")
	}
}

// get_ai_conversation 的形状：没有分析是空数组；多个分析按运行顺序，每个带数据集、代码、输出、退出码和自己的图（按生成顺序，旧图不混进来）。
func TestConversationDetailAnalysesShape(t *testing.T) {
	s := optest.OpenShop(t)
	owner := s.MustCaller(s.Owner)
	t0 := time.Now()
	conversation := newConversation(t, s, owner, t0)
	seedImage(t, s, owner, conversation, "旧图")
	first, firstImages := seedAnalysis(t, s, owner, conversation, "a", t0.Add(time.Second), "甲", "乙", "丙")
	second, _ := seedAnalysis(t, s, owner, conversation, "b", t0.Add(2*time.Second))
	saveAnswer(t, s, owner, conversation, t0.Add(3*time.Second), "答", false)

	messages := messagesOf(t, s, conversation)
	if got, ok := messages[0]["analyses"].([]any); !ok || len(got) != 0 {
		t.Errorf("message without analyses: analyses = %#v, want []", messages[0]["analyses"])
	}
	got := analysesOf(messages[1])
	if len(got) != 2 || got[0]["id"] != first.String() || got[1]["id"] != second.String() {
		t.Fatalf("analyses = %v", got)
	}
	head := got[0]
	for _, key := range []string{"id", "datasets", "code", "output", "exit_code", "timed_out", "truncated", "created_at", "images"} {
		if _, ok := head[key]; !ok {
			t.Errorf("analysis lacks %q: %v", key, head)
		}
	}
	if len(head) != 9 {
		t.Errorf("analysis has %d fields, want 9: %v", len(head), head)
	}
	datasets := head["datasets"].([]any)
	if len(datasets) != 2 || datasets[0] != "orders" || datasets[1] != "customers" || head["code"] != "a" || head["output"] != "输出：a" || head["exit_code"] != float64(0) {
		t.Errorf("analysis = %v", head)
	}
	images := head["images"].([]any)
	if len(images) != 3 {
		t.Fatalf("images = %v", images)
	}
	for i, title := range []string{"甲", "乙", "丙"} {
		image := images[i].(map[string]any)
		if image["id"] != firstImages[i].String() || image["title"] != title || len(image) != 3 {
			t.Errorf("image %d = %v", i, image)
		}
	}
	if empty, ok := got[1]["images"].([]any); !ok || len(empty) != 0 {
		t.Errorf("analysis without images: images = %#v, want []", got[1]["images"])
	}
}

// 重试裁剪：被撤回的回答连同它的分析和图一起没了（读图 404），更早的回答保留。
func TestRewindDeletesAnalysesAndImagesOfTrimmedAnswers(t *testing.T) {
	s := optest.OpenShop(t)
	server := httptest.NewServer(s.Handler)
	t.Cleanup(server.Close)
	owner := s.MustCaller(s.Owner)
	t0 := time.Now()
	conversation := newConversation(t, s, owner, t0)
	_, keptImages := seedAnalysis(t, s, owner, conversation, "kept", t0.Add(time.Second), "留下")
	saveAnswer(t, s, owner, conversation, t0.Add(2*time.Second), "答一", false)
	sayUser(t, s, owner, conversation, t0.Add(3*time.Second), "第二问")
	_, goneImages := seedAnalysis(t, s, owner, conversation, "gone", t0.Add(4*time.Second), "没了")
	saveAnswer(t, s, owner, conversation, t0.Add(5*time.Second), "答二", false)

	messages := messagesOf(t, s, conversation)
	call(t, s, s.Owner, "rewind_ai_conversation", map[string]any{"id": conversation, "message_id": messages[2]["id"]})

	if status, _, _ := getImage(t, server, s.Owner, conversation.String(), goneImages[0].String()); status != http.StatusNotFound {
		t.Errorf("trimmed image: status = %d, want 404", status)
	}
	if status, _, _ := getImage(t, server, s.Owner, conversation.String(), keptImages[0].String()); status != http.StatusOK {
		t.Errorf("kept image: status = %d, want 200", status)
	}
	if dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_analyses", "") != 1 || dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_analysis_images", "") != 1 {
		t.Errorf("analyses = %d, images = %d, want 1 and 1", dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_analyses", ""), dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_analysis_images", ""))
	}
	// 撤回到第一句：会话连同全部分析和图一起删。
	call(t, s, s.Owner, "rewind_ai_conversation", map[string]any{"id": conversation, "message_id": messages[0]["id"]})
	if dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_analyses", "") != 0 || dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_analysis_images", "") != 0 {
		t.Errorf("after deleting the conversation: analyses = %d, images = %d", dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_analyses", ""), dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_analysis_images", ""))
	}
}

// 门店隔离：同租户换一个门店编号查，看不到本店的分析；别的租户的事务读不到也插不进；应用角色只能补 message_id，不能改别的列、不能删。
func TestAnalysesAreIsolatedAndAppendOnly(t *testing.T) {
	s := optest.OpenShop(t)
	ctx := context.Background()
	owner := s.MustCaller(s.Owner)
	t0 := time.Now()
	conversation := newConversation(t, s, owner, t0)
	seedAnalysis(t, s, owner, conversation, "mine", t0, "图")
	answer := saveAnswer(t, s, owner, conversation, t0.Add(time.Second), "答", false)
	seedAnalysis(t, s, owner, conversation, "not yet attached", t0.Add(2*time.Second))

	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	q := dbgen.New(tx)
	if rows, err := q.ListAIAnalyses(ctx, dbgen.ListAIAnalysesParams{StoreID: uuid.New(), ConversationID: conversation}); err != nil || len(rows) != 0 {
		t.Fatalf("analyses under another store id = %v, %v", rows, err)
	}
	if rows, err := q.ListAIAnalyses(ctx, dbgen.ListAIAnalysesParams{StoreID: s.Res.StoreID, ConversationID: conversation}); err != nil || len(rows) != 1 {
		t.Fatalf("analyses under own store id = %v, %v", rows, err)
	}
	if n, err := q.AttachAIAnalyses(ctx, dbgen.AttachAIAnalysesParams{StoreID: uuid.New(), ConversationID: conversation, RunID: testRun, MessageID: &answer}); err != nil || n != 0 {
		t.Fatalf("attach under another store id touched %d rows, err = %v", n, err)
	}
	dbtest.Rollback(t, tx)

	for name, stmt := range map[string]string{
		"改代码":     `UPDATE ai_analyses SET code = 'x'`,
		"改输出":     `UPDATE ai_analyses SET output = 'x'`,
		"改会话":     `UPDATE ai_analyses SET conversation_id = gen_random_uuid()`,
		"改数据集":    `UPDATE ai_analyses SET datasets = '{x}'`,
		"删除":      `DELETE FROM ai_analyses`,
		"改图的分析编号": `UPDATE ai_analysis_images SET analysis_id = NULL`,
		"改图标题":    `UPDATE ai_analysis_images SET title = 'x'`,
		"删图":      `DELETE FROM ai_analysis_images`,
	} {
		tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
		_, err := tx.Exec(ctx, stmt)
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("%s: err = %v, want permission denied", name, err)
		}
		dbtest.Rollback(t, tx)
	}
	tx = dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	if _, err := tx.Exec(ctx, `UPDATE ai_analyses SET message_id = message_id`); err != nil {
		t.Errorf("updating message_id: %v", err)
	}
	dbtest.Rollback(t, tx)

	other, err := staff.Bootstrap(ctx, s.Pool, staff.BootstrapInput{TenantName: "别店", StoreName: "别店", OwnerName: "别老板", OwnerNumber: "001", OwnerAccount: "other", OwnerPassword: "other-password"})
	if err != nil {
		t.Fatal(err)
	}
	tx = dbtest.AppTx(t, s.Pool, other.TenantID)
	defer dbtest.Rollback(t, tx)
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM ai_analyses`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("another tenant sees %d analyses, err = %v", n, err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO ai_analyses (tenant_id, store_id, conversation_id, datasets, code, output, exit_code, timed_out, truncated, created_at) VALUES ($1, $2, $3, '{orders}', 'x', '', 0, false, false, now())`, s.Res.TenantID, s.Res.StoreID, conversation)
	if err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("inserting for another tenant: err = %v", err)
	}
}

// 按轮次挂接：一轮跑出分析后回答没存下来（撤回、空回答早退），下一轮的回答不会认领它；
// 同一轮重试的几次尝试共用一个轮次编号，前次尝试的分析挂到最终回答。
func TestAnalysesAttachOnlyToTheSameRun(t *testing.T) {
	s := optest.OpenShop(t)
	owner := s.MustCaller(s.Owner)
	t0 := time.Now()
	conversation := newConversation(t, s, owner, t0)
	abandoned := uuid.MustParse("00000000-0000-7000-8000-0000000000b1")
	next := uuid.MustParse("00000000-0000-7000-8000-0000000000b2")

	// 第一轮跑出分析后回答没存下来（没有 saveAnswer）；第二轮先后两次尝试共用同一个轮次编号，最后一次存下回答。
	seedAnalysisIn(t, s, owner, conversation, abandoned, "abandoned-round", t0.Add(time.Second), "旧图")
	seedAnalysisIn(t, s, owner, conversation, next, "attempt-1", t0.Add(2*time.Second))
	seedAnalysisIn(t, s, owner, conversation, next, "attempt-2", t0.Add(3*time.Second))
	answer := saveAnswerIn(t, s, owner, conversation, next, t0.Add(4*time.Second), "回答", false)

	messages := messagesOf(t, s, conversation)
	last := messages[len(messages)-1]
	if last["id"] != answer.String() {
		t.Fatalf("last message = %v", last)
	}
	got := analysesOf(last)
	if len(got) != 2 || got[0]["code"] != "attempt-1" || got[1]["code"] != "attempt-2" {
		t.Fatalf("answer analyses = %v, want the two attempts of its own run only", got)
	}
	if unattached(t, s, conversation) != 1 {
		t.Errorf("the abandoned round's analysis was claimed")
	}
	// 失败说明同样只认本轮。
	seedAnalysisIn(t, s, owner, conversation, abandoned, "abandoned-again", t0.Add(5*time.Second))
	failure := saveAnswerIn(t, s, owner, conversation, uuid.MustParse("00000000-0000-7000-8000-0000000000b3"), t0.Add(6*time.Second), "没答成", true)
	messages = messagesOf(t, s, conversation)
	if last := messages[len(messages)-1]; last["id"] != failure.String() || len(analysesOf(last)) != 0 {
		t.Errorf("failure note = %v, want no analyses of other runs", last)
	}
}
