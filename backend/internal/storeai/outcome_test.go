package storeai_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// 工单 #421：回访记顾客反应，交办记处理说明。

func revisitReaction(t *testing.T, s *revisitShop, id uuid.UUID) *string {
	t.Helper()
	var reaction *string
	if err := s.Pool.QueryRow(context.Background(), `SELECT reaction FROM ai_revisits WHERE id=$1`, id).Scan(&reaction); err != nil {
		t.Fatal(err)
	}
	return reaction
}

func TestMarkRevisitDoneNeedsReaction(t *testing.T) {
	s := openRevisit(t)
	id := s.insertRevisit(0, s.a, s.customer("张三", "13800000001"), "open")
	r := s.Call(t, s.aToken, "mark_revisit", map[string]any{"id": id, "status": "done"}, 409)
	if r.Detail() != "标已回访要选顾客的反应" {
		t.Fatalf("detail = %q", r.Detail())
	}
	var status string
	if err := s.Pool.QueryRow(context.Background(), `SELECT status FROM ai_revisits WHERE id=$1`, id).Scan(&status); err != nil || status != "open" {
		t.Fatalf("rejected mark changed the row: %s %v", status, err)
	}
	s.Call(t, s.aToken, "mark_revisit", map[string]any{"id": id, "status": "done", "reaction": "maybe"}, 422)
}

func TestMarkRevisitDoneStoresReaction(t *testing.T) {
	s := openRevisit(t)
	id := s.insertRevisit(0, s.a, s.customer("张三", "13800000001"), "open")
	r := s.Call(t, s.aToken, "mark_revisit", map[string]any{"id": id, "status": "done", "reaction": "already_booked"}, 200)
	if r.Body["reaction"] != "already_booked" || r.Body["status"] != "done" {
		t.Fatalf("result = %v", r.Body)
	}
	if got := revisitReaction(t, s, id); got == nil || *got != "already_booked" {
		t.Fatalf("stored reaction = %v", got)
	}
	items := s.Call(t, s.aToken, "list_my_revisits", map[string]any{}, 200).Body["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["reaction"] != "already_booked" {
		t.Fatalf("items = %v", items)
	}
}

func TestMarkRevisitSkippedTakesNoReaction(t *testing.T) {
	s := openRevisit(t)
	rejected := s.insertRevisit(0, s.a, s.customer("张三", "13800000001"), "open")
	r := s.Call(t, s.aToken, "mark_revisit", map[string]any{"id": rejected, "status": "skipped", "reaction": "booked"}, 409)
	if r.Detail() != "跳过不用选反应" {
		t.Fatalf("detail = %q", r.Detail())
	}
	var status string
	if err := s.Pool.QueryRow(context.Background(), `SELECT status FROM ai_revisits WHERE id=$1`, rejected).Scan(&status); err != nil || status != "open" {
		t.Fatalf("rejected skip changed the row: %s %v", status, err)
	}
	r = s.Call(t, s.aToken, "mark_revisit", map[string]any{"id": rejected, "status": "skipped"}, 200)
	if r.Body["reaction"] != nil || revisitReaction(t, s, rejected) != nil {
		t.Fatalf("skipped result = %v", r.Body)
	}
	items := s.Call(t, s.aToken, "list_my_revisits", map[string]any{}, 200).Body["items"].([]any)
	if v, ok := items[0].(map[string]any)["reaction"]; !ok || v != nil {
		t.Fatalf("skipped item reaction = %v present=%v", v, ok)
	}
}

func TestRevisitReactionDatabaseChecks(t *testing.T) {
	s := openRevisit(t)
	skipped := s.insertRevisit(0, s.a, s.customer("张三", "13800000001"), "skipped")
	open := s.insertRevisit(0, s.a, s.customer("李四", "13800000002"), "open")
	done := s.insertRevisit(0, s.a, s.customer("王五", "13800000003"), "done")
	for _, tc := range []struct {
		name, sql string
		id        uuid.UUID
	}{
		{"skipped with reaction", `UPDATE ai_revisits SET reaction='booked' WHERE id=$1`, skipped},
		{"open with reaction", `UPDATE ai_revisits SET reaction='booked' WHERE id=$1`, open},
		{"done with unknown reaction", `UPDATE ai_revisits SET reaction='maybe' WHERE id=$1`, done},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
			expectSQLError(t, tx, "23514", tc.sql, tc.id)
			dbtest.Rollback(t, tx)
		})
	}
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	dbtest.Exec(t, tx, `UPDATE ai_revisits SET reaction='no_answer' WHERE id=$1`, done)
	dbtest.Commit(t, tx)
}

// answerSetup 建一位员工和一条发给他的交办。
func answerSetup(t *testing.T, kind string, options []string) (*optest.Shop, uuid.UUID, string, uuid.UUID, storeai.Subject) {
	t.Helper()
	shop := open(t)
	staff, token := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	subject := uniqueSubject("coupon_redemption")
	request := createRequest(t, shop, at("2026-11-27", 10, 0), storeai.CreateRequestInput{
		StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: kind, Subject: subject, Options: options,
	})
	shop.SetNow(at("2026-11-27", 10, 30))
	return shop, staff, token, request.ID, subject
}

func answerArgs(id uuid.UUID, choice, note string) map[string]any {
	args := map[string]any{"id": id}
	if choice != "" {
		args["choice"] = choice
	}
	if note != "" {
		args["note"] = note
	}
	return args
}

func TestAnswerMyRequestAskChoice(t *testing.T) {
	shop, _, token, id, _ := answerSetup(t, "ask", []string{"yes", "no"})
	r := shop.Call(t, token, "answer_my_request", answerArgs(id, "maybe", ""), 409)
	if r.Detail() != "请选择交办给出的选项" {
		t.Fatalf("detail = %q", r.Detail())
	}
	if r := shop.Call(t, token, "answer_my_request", answerArgs(id, "", ""), 409); r.Detail() != "请选择交办给出的选项" {
		t.Fatalf("detail = %q", r.Detail())
	}
	if got := requestByID(t, shop, id); got.Status != "open" {
		t.Fatalf("rejected answer changed the request: %+v", got)
	}
	r = shop.Call(t, token, "answer_my_request", answerArgs(id, "yes", "补送一次护理，顾客接受"), 200)
	if r.Body["status"] != "answered" {
		t.Fatalf("result = %v", r.Body)
	}
	got := requestByID(t, shop, id)
	if got.Status != "answered" || got.Answer == nil || *got.Answer != "yes" || got.Note == nil || *got.Note != "补送一次护理，顾客接受" {
		t.Fatalf("stored = %+v", got)
	}
}

func TestAnswerMyRequestReviewNeedsChoiceToo(t *testing.T) {
	shop, _, token, id, _ := answerSetup(t, "review", []string{"approve", "reject"})
	if r := shop.Call(t, token, "answer_my_request", answerArgs(id, "other", ""), 409); r.Detail() != "请选择交办给出的选项" {
		t.Fatalf("detail = %q", r.Detail())
	}
	shop.Call(t, token, "answer_my_request", answerArgs(id, "approve", ""), 200)
}

func TestAnswerMyRequestInform(t *testing.T) {
	shop, _, token, id, _ := answerSetup(t, "inform", nil)
	r := shop.Call(t, token, "answer_my_request", answerArgs(id, "yes", ""), 409)
	if r.Detail() != "这条交办只是通知，不用选答案" {
		t.Fatalf("detail = %q", r.Detail())
	}
	if got := requestByID(t, shop, id); got.Status != "open" {
		t.Fatalf("rejected answer changed the request: %+v", got)
	}
	shop.Call(t, token, "answer_my_request", answerArgs(id, "", "已转告顾客"), 200)
	got := requestByID(t, shop, id)
	if got.Status != "answered" || got.Answer != nil || got.Note == nil || *got.Note != "已转告顾客" {
		t.Fatalf("stored = %+v", got)
	}
	events := allEvents(t, shop, storeInbox(t, shop).ID)
	if len(events) != 1 || events[0].Kind != storeai.EventRequestAnswered {
		t.Fatalf("store events = %+v", events)
	}
	if strings.Contains(string(events[0].Payload), "choice") {
		t.Fatalf("inform payload carries a choice: %s", events[0].Payload)
	}
}

func TestAnswerMyRequestNoteRules(t *testing.T) {
	shop, _, token, id, _ := answerSetup(t, "ask", []string{"yes"})
	r := shop.Call(t, token, "answer_my_request", answerArgs(id, "yes", strings.Repeat("好", 201)), 409)
	if r.Detail() != "说明最多 200 字" {
		t.Fatalf("detail = %q", r.Detail())
	}
	if got := requestByID(t, shop, id); got.Status != "open" || got.Note != nil {
		t.Fatalf("rejected note changed the request: %+v", got)
	}
	// 去首尾空白后恰好 200 字可以；全是空白当作没写。
	shop.Call(t, token, "answer_my_request", answerArgs(id, "yes", "  "+strings.Repeat("好", 200)+"\n"), 200)
	if got := requestByID(t, shop, id); got.Note == nil || len([]rune(*got.Note)) != 200 {
		t.Fatalf("200-rune note = %+v", got.Note)
	}
	shop2, _, token2, id2, _ := answerSetup(t, "ask", []string{"yes"})
	shop2.Call(t, token2, "answer_my_request", answerArgs(id2, "yes", " \t\n "), 200)
	if got := requestByID(t, shop2, id2); got.Status != "answered" || got.Note != nil {
		t.Fatalf("blank note stored = %+v", got)
	}
}

func TestAnswerMyRequestNoteLengthDatabaseCheck(t *testing.T) {
	shop, _, _, id, _ := answerSetup(t, "ask", []string{"yes"})
	for name, note := range map[string]string{"empty": "", "too long": strings.Repeat("好", 201)} {
		t.Run(name, func(t *testing.T) {
			tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
			expectSQLError(t, tx, "23514", `UPDATE ai_requests SET note=$2 WHERE id=$1`, id, note)
			dbtest.Rollback(t, tx)
		})
	}
}

func TestAnswerMyRequestOnlyOwn(t *testing.T) {
	shop, _, _, id, _ := answerSetup(t, "ask", []string{"yes"})
	_, otherToken := shop.Hire("小王", "003", "wang01", shop.Role("发型师"))
	for _, target := range []uuid.UUID{id, uuid.New()} {
		r := shop.Call(t, otherToken, "answer_my_request", answerArgs(target, "yes", "代答"), 409)
		if r.Detail() != "没有这条交办" {
			t.Fatalf("detail = %q", r.Detail())
		}
	}
	if got := requestByID(t, shop, id); got.Status != "open" || got.Note != nil {
		t.Fatalf("another staff changed the request: %+v", got)
	}
	if events := allEvents(t, shop, storeInbox(t, shop).ID); len(events) != 0 {
		t.Fatalf("another staff emitted: %+v", events)
	}
}

func TestAnswerMyRequestAlreadyHandled(t *testing.T) {
	shop, _, token, id, _ := answerSetup(t, "ask", []string{"yes"})
	shop.Call(t, token, "answer_my_request", answerArgs(id, "yes", "第一次"), 200)
	r := shop.Call(t, token, "answer_my_request", answerArgs(id, "yes", "第二次"), 409)
	if r.Detail() != "这条交办已经处理过了" {
		t.Fatalf("detail = %q", r.Detail())
	}
	if got := requestByID(t, shop, id); got.Note == nil || *got.Note != "第一次" {
		t.Fatalf("second answer overwrote the note: %+v", got.Note)
	}
	cancelled := createRequest(t, shop, at("2026-11-27", 10, 0), storeai.CreateRequestInput{
		StoreID: shop.Res.StoreID, ToStaffID: shop.MustCaller(token).StaffID, Kind: "ask", Subject: uniqueSubject("coupon_redemption"), Options: []string{"yes"},
	})
	if err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		_, err := storeai.CancelRequest(context.Background(), q, cancelled.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r = shop.Call(t, token, "answer_my_request", answerArgs(cancelled.ID, "yes", ""), 409)
	if r.Detail() != "这条交办已经处理过了" {
		t.Fatalf("cancelled detail = %q", r.Detail())
	}
}

func TestAnswerMyRequestLateAnswerKeepsStatusAndStoresNote(t *testing.T) {
	shop := open(t)
	staffA, tokenA := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	staffB, _ := shop.Hire("小王", "003", "wang01", shop.Role("发型师"))
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	original := createRequest(t, shop, now, storeai.CreateRequestInput{
		StoreID: shop.Res.StoreID, ToStaffID: staffA, Kind: "ask", Subject: uniqueSubject("coupon_redemption"), Options: []string{"yes", "no"},
	})
	next := reassignRequest(t, shop, now, original.ID, staffB)
	r := shop.Call(t, tokenA, "answer_my_request", answerArgs(original.ID, "yes", "我其实已经处理了"), 200)
	if r.Body["status"] != "reassigned" {
		t.Fatalf("result = %v", r.Body)
	}
	got := requestByID(t, shop, original.ID)
	if got.Status != "reassigned" || got.Note == nil || *got.Note != "我其实已经处理了" || got.Answer != nil {
		t.Fatalf("original = %+v", got)
	}
	if after := requestByID(t, shop, next.ID); after.Status != "open" {
		t.Fatalf("successor = %+v", after)
	}
	events := allEvents(t, shop, storeInbox(t, shop).ID)
	if len(events) != 1 || events[0].Kind != storeai.EventLateAnswer {
		t.Fatalf("store events = %+v", events)
	}
	if strings.Contains(string(events[0].Payload), "已经处理") {
		t.Fatalf("late_answer payload carries the note: %s", events[0].Payload)
	}
}

func TestAnswerMyRequestNoteNeverInEventPayload(t *testing.T) {
	shop, _, token, id, _ := answerSetup(t, "ask", []string{"yes"})
	shop.Call(t, token, "answer_my_request", answerArgs(id, "yes", "独一无二的说明原文"), 200)
	events := allEvents(t, shop, storeInbox(t, shop).ID)
	if len(events) != 1 || events[0].Kind != storeai.EventRequestAnswered {
		t.Fatalf("store events = %+v", events)
	}
	if strings.Contains(string(events[0].Payload), "独一无二") || strings.Contains(string(events[0].Payload), "note") {
		t.Fatalf("request_answered payload carries the note: %s", events[0].Payload)
	}
}

func TestAnswerMyRequestMarksOwnRemindersRead(t *testing.T) {
	shop, staff, token, id, subject := answerSetup(t, "ask", []string{"yes"})
	other, _ := shop.Hire("小王", "003", "wang01", shop.Role("发型师"))
	t1, t2 := at("2026-11-27", 10, 0), at("2026-11-27", 10, 5)
	parent := insertOutbox(t, shop, staff, "now", subject, "父", "sent", nil, &t1, nil, nil)
	child := insertOutbox(t, shop, staff, "now", subject, "子", "sent", &parent, &t2, nil, nil)
	withdrawn := insertOutbox(t, shop, staff, "now", subject, "撤回", "withdrawn", nil, &t1, nil, &t2)
	otherSubject := insertOutbox(t, shop, staff, "now", uniqueSubject("coupon_redemption"), "别的事", "sent", nil, &t1, nil, nil)
	othersParent := insertOutbox(t, shop, other, "now", subject, "别人的", "sent", nil, &t1, nil, nil)
	shop.Call(t, token, "answer_my_request", answerArgs(id, "yes", ""), 200)
	read := map[uuid.UUID]bool{}
	for _, recipient := range []uuid.UUID{staff, other} {
		for _, row := range outboxRows(t, shop, recipient) {
			read[row.ID] = row.ReadAt.Valid
		}
	}
	if !read[parent] || !read[child] {
		t.Fatalf("own reminders on the subject not read: %v", read)
	}
	if read[withdrawn] || read[otherSubject] || read[othersParent] {
		t.Fatalf("unrelated reminders were marked read: %v", read)
	}
}

func TestAnswerMyRequestRejectedLeavesRemindersUnread(t *testing.T) {
	shop, staff, token, id, subject := answerSetup(t, "ask", []string{"yes"})
	t1 := at("2026-11-27", 10, 0)
	parent := insertOutbox(t, shop, staff, "now", subject, "父", "sent", nil, &t1, nil, nil)
	if r := shop.Call(t, token, "answer_my_request", answerArgs(id, "bad", ""), 409); r.Detail() != "请选择交办给出的选项" {
		t.Fatalf("detail = %q", r.Detail())
	}
	for _, row := range outboxRows(t, shop, staff) {
		if row.ID == parent && row.ReadAt.Valid {
			t.Fatal("rejected answer marked the reminder read")
		}
	}
}

func TestAnswerMyRequestRejectsAI(t *testing.T) {
	shop, _, token, id, _ := answerSetup(t, "ask", []string{"yes"})
	r := shop.AI(t, shop.MustCaller(token), "answer_my_request", answerArgs(id, "yes", ""))
	if r.Status != http.StatusNotFound {
		t.Fatalf("ai answer = %d %v", r.Status, r.Body)
	}
}

func TestMyReminderRequestField(t *testing.T) {
	shop := open(t)
	staff, token := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	other, _ := shop.Hire("小王", "003", "wang01", shop.Role("发型师"))
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	mk := func(to uuid.UUID, kind string, subject storeai.Subject, options []string) uuid.UUID {
		return createRequest(t, shop, now, storeai.CreateRequestInput{
			StoreID: shop.Res.StoreID, ToStaffID: to, Kind: kind, Subject: subject, Options: options,
		}).ID
	}
	mine, answered, onlyOthers, noRequest, digestSubject := uniqueSubject("coupon_redemption"), uniqueSubject("coupon_redemption"), uniqueSubject("coupon_redemption"), uniqueSubject("coupon_redemption"), uniqueSubject("coupon_redemption")
	mk(staff, "ask", mine, []string{"old"})
	latest := mk(staff, "ask", mine, []string{"yes", "no"})
	mk(other, "ask", mine, []string{"x"})
	answeredID := mk(staff, "ask", answered, []string{"yes"})
	shop.Call(t, token, "answer_my_request", answerArgs(answeredID, "yes", ""), 200)
	mk(other, "ask", onlyOthers, []string{"yes"})
	mk(staff, "inform", uniqueSubject("coupon_redemption"), nil) // 没有对应提醒
	// 同一编号但对象种类不同的交办不算同一对象。
	mk(staff, "ask", storeai.Subject{Kind: storeai.SubjectAftersale, ID: noRequest.ID}, []string{"yes"})
	t1, t2, t3, t4, t5 := at("2026-11-27", 9, 0), at("2026-11-27", 9, 1), at("2026-11-27", 9, 2), at("2026-11-27", 9, 3), at("2026-11-27", 9, 4)
	pMine := insertOutbox(t, shop, staff, "now", mine, "我的", "sent", nil, &t1, nil, nil)
	pAnswered := insertOutbox(t, shop, staff, "now", answered, "已处理", "sent", nil, &t2, nil, nil)
	pOnlyOthers := insertOutbox(t, shop, staff, "now", onlyOthers, "别人的交办", "sent", nil, &t3, nil, nil)
	pNone := insertOutbox(t, shop, staff, "now", noRequest, "无交办", "sent", nil, &t4, nil, nil)
	pDigest := insertOutbox(t, shop, staff, "daily", storeai.Subject{Kind: storeai.SubjectDigest, ID: digestSubject.ID}, "汇总", "sent", nil, &t5, nil, nil)
	// 汇总的对象编号碰上本人 open 的交办，也不带。
	mk(staff, "ask", storeai.Subject{Kind: storeai.SubjectDigest, ID: digestSubject.ID}, []string{"yes"})
	reply := insertOutbox(t, shop, staff, "now", mine, "后续", "sent", &pMine, &t5, nil, nil)
	_ = reply

	items := shop.Call(t, token, "list_my_reminders", map[string]any{}, 200).Body["items"].([]any)
	byID := map[string]map[string]any{}
	for _, raw := range items {
		item := raw.(map[string]any)
		byID[item["id"].(string)] = item
	}
	req, _ := byID[pMine.String()]["request"].(map[string]any)
	if req == nil || req["id"] != latest.String() || req["kind"] != "ask" {
		t.Fatalf("own request = %v", byID[pMine.String()]["request"])
	}
	options := req["options"].([]any)
	if len(options) != 2 || options[0] != "yes" || options[1] != "no" {
		t.Fatalf("options = %v", options)
	}
	for name, id := range map[string]uuid.UUID{"answered": pAnswered, "other's": pOnlyOthers, "no request": pNone, "digest": pDigest} {
		item, ok := byID[id.String()]
		if !ok {
			t.Fatalf("%s reminder missing", name)
		}
		if value, present := item["request"]; present {
			t.Fatalf("%s reminder carries request %v, want the field omitted", name, value)
		}
	}
	for _, rep := range byID[pMine.String()]["replies"].([]any) {
		if _, present := rep.(map[string]any)["request"]; present {
			t.Fatalf("reply carries a request: %v", rep)
		}
	}
}

func TestMyReminderRequestQueryCount(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	owner := shop.Res.OwnerID
	counter := &queryCounter{}
	config := shop.Pool.Config().Copy()
	config.ConnConfig.Tracer = counter
	pool, err := db.NewPoolWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	app := optest.New(t, pool)
	app.SetNow(now)
	caller := shop.MustCaller(shop.Owner)
	add := func() {
		subject := uniqueSubject("coupon_redemption")
		createRequest(t, shop, now, storeai.CreateRequestInput{
			StoreID: shop.Res.StoreID, ToStaffID: owner, Kind: "ask", Subject: subject, Options: []string{"yes"},
		})
		sent := now
		insertOutbox(t, shop, owner, "now", subject, "父", "sent", nil, &sent, nil, nil)
	}
	counts := []int64{}
	for _, total := range []int{1, 5} {
		for counter.reminders < total {
			add()
			counter.reminders++
		}
		counter.all.Store(0)
		r := app.HTTP(t, &caller, "list_my_reminders", map[string]any{})
		if r.Status != http.StatusOK || len(r.Body["items"].([]any)) != total {
			t.Fatalf("list = %d %v", r.Status, r.Body)
		}
		for _, raw := range r.Body["items"].([]any) {
			if raw.(map[string]any)["request"] == nil {
				t.Fatalf("request missing: %v", raw)
			}
		}
		counts = append(counts, counter.all.Load())
	}
	if counts[0] != counts[1] {
		t.Fatalf("query count grew with reminders: %v", counts)
	}
}

func TestAnswerMyRequestRejectsControlCharactersInNote(t *testing.T) {
	shop, _, token, id, _ := answerSetup(t, "ask", []string{"yes"})
	for name, note := range map[string]string{"NUL": "好\x00好", "bell": "好\a", "newline": "第一行\n第二行"} {
		t.Run(name, func(t *testing.T) {
			r := shop.Call(t, token, "answer_my_request", answerArgs(id, "yes", note), 409)
			if r.Detail() != "说明里不能有特殊控制字符" {
				t.Fatalf("detail = %q", r.Detail())
			}
		})
	}
	if got := requestByID(t, shop, id); got.Status != "open" || got.Note != nil {
		t.Fatalf("rejected note changed the request: %+v", got)
	}
}
