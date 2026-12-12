package storeai_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

type countingClassifier struct {
	mu    sync.Mutex
	calls int
	reply string
	err   error
	// truncated 让回复带上「被长度截断」标记；jsonMode 记下每次调用的 ctx 有没有开 JSON 模式。
	truncated bool
	jsonMode  []bool
	messages  [][]ai.Message
}

func (m *countingClassifier) Chat(ctx context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
	switch messages[0].Content {
	case storeai.MemoryRecallPromptForTest, storeai.MemoryNightlyPromptForTest, storeai.MemoryNightlyOrganizePromptForTest, storeai.MemoryNightlyPlanPromptForTest:
		return ai.Message{Role: ai.RoleAssistant, Content: `{"paths":[],"corrections":[]}`}, nil // 记忆的召回和夜间整理共用这个模型，不算分类调用
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	m.jsonMode = append(m.jsonMode, ai.JSONModeFrom(ctx))
	m.messages = append(m.messages, append([]ai.Message(nil), messages...))
	if m.err != nil {
		return ai.Message{}, m.err
	}
	reply := m.reply
	if reply == "" {
		reply = `{"decision":"allow"}`
	}
	return ai.Message{Role: ai.RoleAssistant, Content: reply, Truncated: m.truncated}, nil
}

func (m *countingClassifier) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func (m *countingClassifier) LastUserContent() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.messages) == 0 {
		return ""
	}
	messages := m.messages[len(m.messages)-1]
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == ai.RoleUser {
			return messages[i].Content
		}
	}
	return ""
}

type classifierCheckRow struct {
	Tool       string
	Decision   string
	Source     string
	Reason     *string
	ModelReply *string
}

func classifierChecks(t *testing.T, shop *optest.Shop) []classifierCheckRow {
	t.Helper()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	rows, err := tx.Query(context.Background(), `
		SELECT tool, decision, source, reason, model_reply
		FROM ai_classifier_checks WHERE store_id = $1 ORDER BY created_at, id`, shop.Res.StoreID)
	if err != nil {
		dbtest.Rollback(t, tx)
		t.Fatal(err)
	}
	var out []classifierCheckRow
	for rows.Next() {
		var row classifierCheckRow
		if err := rows.Scan(&row.Tool, &row.Decision, &row.Source, &row.Reason, &row.ModelReply); err != nil {
			rows.Close()
			dbtest.Rollback(t, tx)
			t.Fatal(err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		dbtest.Rollback(t, tx)
		t.Fatal(err)
	}
	rows.Close()
	dbtest.Rollback(t, tx)
	return out
}

func classifyOnce(t *testing.T, shop *optest.Shop, model ai.Model, in storeai.ClassifyInput) (storeai.ClassifyResult, error) {
	t.Helper()
	return storeai.Classify(context.Background(), func(ctx context.Context, fn func(*dbgen.Queries) error) error {
		return db.InTenant(ctx, shop.Pool, shop.Res.TenantID, fn)
	}, model, in)
}

func classifierInput(shop *optest.Shop, now time.Time, inbox dbgen.AiInbox) storeai.ClassifyInput {
	return storeai.ClassifyInput{
		TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, InboxID: inbox.ID, Now: now,
	}
}

func remindArgs(subject uuid.UUID, body string) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{
		"subject_kind": storeai.SubjectCouponRedemption, "subject_id": subject, "body": body,
	})
	return raw
}

func TestClassifierPhoneRule(t *testing.T) {
	tests := []struct {
		body  string
		block bool
	}{
		{"打 13800000000 问一下", true},
		{"电话 138 0000 0000", true},
		{"电话 138-0000-0000", true},
		{"+8613800000000", true},
		{"0086 138-0000-0000", true},
		{"+86 138 0000 0000", true},
		{"单号 13800000001 还没关联", true},
		{"单号 138000000001 还没关联", false},
	}
	for _, tc := range tests {
		t.Run(strings.ReplaceAll(tc.body, " ", "_"), func(t *testing.T) {
			shop := open(t)
			now := at("2026-11-27", 10, 0)
			subject := insertCouponRedemption(t, shop, now)
			inbox := storeInbox(t, shop)
			model := &countingClassifier{}
			in := classifierInput(shop, now, inbox)
			in.Tool = "remind_me"
			in.RecipientID = shop.Res.OwnerID
			in.Subject = storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}
			in.Args = remindArgs(subject, tc.body)
			result, err := classifyOnce(t, shop, model, in)
			if err != nil {
				t.Fatal(err)
			}
			if tc.block {
				if result.Decision != storeai.ClassifierBlock || result.Source != storeai.ClassifierRule || result.Reason != "提醒里不能写手机号" {
					t.Fatalf("result = %+v", result)
				}
				if model.Count() != 0 {
					t.Fatalf("model calls = %d", model.Count())
				}
			} else if result.Decision != storeai.ClassifierAllow || result.Source != storeai.ClassifierModel || model.Count() != 1 {
				t.Fatalf("result = %+v calls=%d", result, model.Count())
			}
		})
	}
}

func TestClassifierRecipientRule(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	subject := insertCouponRedemption(t, shop, now)
	inbox := storeInbox(t, shop)
	inactive, _ := shop.Hire("停用员工", "099", "inactive", shop.Role("发型师"))
	shop.Call(t, shop.Owner, "deactivate_staff", map[string]any{"staff_id": inactive}, 200)
	for _, recipient := range []uuid.UUID{uuid.New(), inactive} {
		model := &countingClassifier{}
		in := classifierInput(shop, now, inbox)
		in.Tool = "remind_me"
		in.RecipientID = recipient
		in.Subject = storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}
		in.Args = remindArgs(subject, "这张券还没关联单据")
		result, err := classifyOnce(t, shop, model, in)
		if err != nil {
			t.Fatal(err)
		}
		if result.Decision != storeai.ClassifierBlock || result.Source != storeai.ClassifierRule || result.Reason != "收件人不是本店在职员工" {
			t.Fatalf("recipient %s: %+v", recipient, result)
		}
		if model.Count() != 0 {
			t.Fatalf("model calls = %d", model.Count())
		}
	}
}

func TestClassifierDuplicateRule(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	subject := insertCouponRedemption(t, shop, now)
	inbox := storeInbox(t, shop)
	staff := shop.Res.OwnerID
	insertOutbox(t, shop, staff, "now", storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}, "这张券还没关联单据", "sent", nil, &now, nil, nil)
	model := &countingClassifier{}
	in := classifierInput(shop, now, inbox)
	in.Tool = "remind_me"
	in.RecipientID = staff
	in.Subject = storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}
	in.Args = remindArgs(subject, "这张券还没关联单据")
	result, err := classifyOnce(t, shop, model, in)
	if err != nil {
		t.Fatal(err)
	}
	if result.Decision != storeai.ClassifierBlock || result.Source != storeai.ClassifierRule || result.Reason != "已经提醒过同样的内容" || model.Count() != 0 {
		t.Fatalf("result = %+v calls=%d", result, model.Count())
	}
}

func TestClassifierDuplicateWithdrawnAllowed(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	subject := insertCouponRedemption(t, shop, now)
	inbox := storeInbox(t, shop)
	staff := shop.Res.OwnerID
	insertOutbox(t, shop, staff, "now", storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}, "这张券还没关联单据", "withdrawn", nil, nil, nil, &now)
	model := &countingClassifier{}
	in := classifierInput(shop, now, inbox)
	in.Tool = "remind_me"
	in.RecipientID = staff
	in.Subject = storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}
	in.Args = remindArgs(subject, "这张券还没关联单据")
	result, err := classifyOnce(t, shop, model, in)
	if err != nil {
		t.Fatal(err)
	}
	if result.Decision != storeai.ClassifierAllow || result.Source != storeai.ClassifierModel || model.Count() != 1 {
		t.Fatalf("result = %+v calls=%d", result, model.Count())
	}
}

func TestClassifierFollowUpRule(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	subject := insertCouponRedemption(t, shop, now)
	inbox := storeInbox(t, shop)
	until := now.Add(30 * time.Minute)
	facts := &storeai.ClassifyFacts{Platform: "douyin", RedeemedAt: &now, RevocableUntil: &until}
	for _, tc := range []struct {
		minutes int
		block   bool
	}{
		{45, true},
		{30, false},
		{20, false},
	} {
		due := now.Add(time.Duration(tc.minutes) * time.Minute)
		args, _ := json.Marshal(map[string]any{
			"subject_kind": storeai.SubjectCouponRedemption, "subject_id": subject, "minutes": tc.minutes,
		})
		model := &countingClassifier{}
		in := classifierInput(shop, now, inbox)
		in.Tool = "schedule_follow_up"
		in.Subject = storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}
		in.Args = args
		in.DueAt = &due
		in.Facts = facts
		result, err := classifyOnce(t, shop, model, in)
		if err != nil {
			t.Fatal(err)
		}
		if tc.block {
			if result.Decision != storeai.ClassifierBlock || result.Source != storeai.ClassifierRule || result.Reason != "跟进时间晚于撤销时限" {
				t.Fatalf("minutes %d: %+v", tc.minutes, result)
			}
		} else if result.Decision != storeai.ClassifierAllow || result.Source != storeai.ClassifierRule {
			t.Fatalf("minutes %d: %+v", tc.minutes, result)
		}
		if model.Count() != 0 {
			t.Fatalf("minutes %d model calls = %d", tc.minutes, model.Count())
		}
	}
}

func TestClassifierMasksExistingReminderPhones(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	subject := insertCouponRedemption(t, shop, now)
	inbox := storeInbox(t, shop)
	staff := shop.Res.OwnerID
	insertOutbox(t, shop, staff, "now", storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}, "打 +8613800000000 问一下", "sent", nil, &now, nil, nil)
	insertOutbox(t, shop, staff, "now", storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}, "撤回的 13800000001", "withdrawn", nil, nil, nil, &now)
	model := &countingClassifier{}
	in := classifierInput(shop, now, inbox)
	in.Tool = "remind_me"
	in.RecipientID = staff
	in.Subject = storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}
	in.Args = remindArgs(subject, "这张券还没关联单据")
	result, err := classifyOnce(t, shop, model, in)
	if err != nil {
		t.Fatal(err)
	}
	if result.Decision != storeai.ClassifierAllow || model.Count() != 1 {
		t.Fatalf("result = %+v calls=%d", result, model.Count())
	}
	user := model.LastUserContent()
	if strings.Contains(user, "13800000000") || strings.Contains(user, "13800000001") {
		t.Fatalf("模型 user 消息含手机号：%s", user)
	}
	if !strings.Contains(user, "[手机号]") {
		t.Fatalf("模型 user 消息没有脱敏占位符：%s", user)
	}
	if strings.Contains(user, "撤回的") {
		t.Fatalf("模型 user 消息含已撤回提醒：%s", user)
	}
}

func TestClassifierModelAllowRecordsCheck(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	subject := insertCouponRedemption(t, shop, now)
	inbox := storeInbox(t, shop)
	model := &countingClassifier{}
	in := classifierInput(shop, now, inbox)
	in.Tool = "remind_me"
	in.RecipientID = shop.Res.OwnerID
	in.Subject = storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}
	in.Args = remindArgs(subject, "这张券还没关联单据")
	result, err := classifyOnce(t, shop, model, in)
	if err != nil {
		t.Fatal(err)
	}
	if result.Decision != storeai.ClassifierAllow || result.Source != storeai.ClassifierModel {
		t.Fatalf("result = %+v", result)
	}
	checks := classifierChecks(t, shop)
	if len(checks) != 1 || checks[0].Decision != "allow" || checks[0].Source != "model" || checks[0].ModelReply == nil {
		t.Fatalf("checks = %+v", checks)
	}
}

func TestClassifierParseFailureBlocks(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	subject := insertCouponRedemption(t, shop, now)
	inbox := storeInbox(t, shop)
	model := &countingClassifier{reply: "我不知道"}
	in := classifierInput(shop, now, inbox)
	in.Tool = "remind_me"
	in.RecipientID = shop.Res.OwnerID
	in.Subject = storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}
	in.Args = remindArgs(subject, "这张券还没关联单据")
	result, err := classifyOnce(t, shop, model, in)
	if err != nil {
		t.Fatal(err)
	}
	if result.Decision != storeai.ClassifierBlock || result.Source != storeai.ClassifierModel || result.Reason != "分类器没有给出可用结论" {
		t.Fatalf("result = %+v", result)
	}
	if result.ModelReply == nil || *result.ModelReply != "我不知道" {
		t.Fatalf("model reply = %v", result.ModelReply)
	}
	checks := classifierChecks(t, shop)
	if len(checks) != 1 || checks[0].Decision != "block" || checks[0].Source != "model" || checks[0].ModelReply == nil || *checks[0].ModelReply != "我不知道" {
		t.Fatalf("checks = %+v", checks)
	}
}

func TestClassifierModelErrorDoesNotRecord(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	subject := insertCouponRedemption(t, shop, now)
	inbox := storeInbox(t, shop)
	model := &countingClassifier{err: errors.New("classifier down")}
	in := classifierInput(shop, now, inbox)
	in.Tool = "remind_me"
	in.RecipientID = shop.Res.OwnerID
	in.Subject = storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}
	in.Args = remindArgs(subject, "这张券还没关联单据")
	if _, err := classifyOnce(t, shop, model, in); err == nil || ops.StatusOf(err) < 500 {
		t.Fatalf("err = %v", err)
	}
	if checks := classifierChecks(t, shop); len(checks) != 0 {
		t.Fatalf("checks = %+v", checks)
	}
}

func TestClassifierPrecheckSkipsClassifier(t *testing.T) {
	t.Run("schedule_follow_up subject missing", func(t *testing.T) {
		shop := open(t)
		now := at("2026-11-27", 10, 0)
		missing := uuid.New()
		emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_redeemed:"+missing.String(), missing, "{}")
		main := &scriptedModel{turns: []ai.Message{
			toolTurn("schedule_follow_up", map[string]any{"subject_kind": storeai.SubjectCouponRedemption, "subject_id": missing, "minutes": 30}),
			finalTurn("结束"),
		}}
		classifier := &countingClassifier{}
		runner := &storeai.Runner{Registry: shop.Registry, Model: func() ai.Model { return main }, Classifier: func() ai.Model { return classifier }, Logger: discardLogger()}
		runOnce(t, shop, now, runner.Run)
		if classifier.Count() != 0 {
			t.Fatalf("classifier calls = %d", classifier.Count())
		}
		if checks := classifierChecks(t, shop); len(checks) != 0 {
			t.Fatalf("checks = %+v", checks)
		}
		if timers := allTimers(t, shop, storeInbox(t, shop).ID); len(timers) != 0 {
			t.Fatalf("timers = %+v", timers)
		}
		final := main.messages[len(main.messages)-1]
		if !strings.Contains(final[len(final)-1].Content, "对象不在本店") {
			t.Fatalf("tool result = %+v", final)
		}
	})
}

func TestClassifiedToolsNeedClassifier(t *testing.T) {
	t.Run("remind_me", func(t *testing.T) {
		shop := open(t)
		now := at("2026-11-27", 10, 0)
		subject := insertCouponRedemption(t, shop, now)
		staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
		createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}})
		main := &scriptedModel{turns: []ai.Message{
			toolTurn("remind_me", map[string]any{"subject_kind": storeai.SubjectCouponRedemption, "subject_id": subject, "body": "这张券还没关联单据"}),
			finalTurn("已提醒"),
		}}
		classifier := &countingClassifier{}
		runner := &storeai.Runner{Registry: shop.Registry, Model: func() ai.Model { return main }, Classifier: func() ai.Model { return classifier }, Logger: discardLogger()}
		runOnce(t, shop, now, runner.Run)
		if rows := outboxRows(t, shop, staff); len(rows) != 1 {
			t.Fatalf("outbox = %+v", rows)
		}
		if classifier.Count() != 1 {
			t.Fatalf("classifier calls = %d", classifier.Count())
		}
		checks := classifierChecks(t, shop)
		if len(checks) != 1 || checks[0].Tool != "remind_me" || checks[0].Decision != "allow" || checks[0].Source != "model" {
			t.Fatalf("checks = %+v", checks)
		}
	})
	t.Run("schedule_follow_up", func(t *testing.T) {
		shop := open(t)
		now := at("2026-11-27", 10, 0)
		subject := insertCouponRedemption(t, shop, now)
		emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "follow_up_due:"+subject.String(), subject, "{}")
		main := &scriptedModel{turns: []ai.Message{
			toolTurn("schedule_follow_up", map[string]any{"subject_kind": storeai.SubjectCouponRedemption, "subject_id": subject, "minutes": 30}),
			finalTurn("定好跟进"),
		}}
		classifier := &countingClassifier{}
		runner := &storeai.Runner{Registry: shop.Registry, Model: func() ai.Model { return main }, Classifier: func() ai.Model { return classifier }, Logger: discardLogger()}
		runOnce(t, shop, now, runner.Run)
		if timers := allTimers(t, shop, storeInbox(t, shop).ID); len(timers) != 1 {
			t.Fatalf("timers = %+v", timers)
		}
		if classifier.Count() != 0 {
			t.Fatalf("schedule_follow_up should not call the classifier model: %d", classifier.Count())
		}
		checks := classifierChecks(t, shop)
		if len(checks) != 1 || checks[0].Tool != "schedule_follow_up" || checks[0].Decision != "allow" || checks[0].Source != "rule" {
			t.Fatalf("checks = %+v", checks)
		}
	})
}

func TestUnclassifiedToolsSkipClassifier(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	subject := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "coupon_linked:"+subject.String(), subject, "{}")
	main := &scriptedModel{turns: []ai.Message{toolTurn("finish", map[string]any{"status": "waiting", "waiting_for": "等员工"}), finalTurn("结束")}}
	classifier := &countingClassifier{}
	runner := &storeai.Runner{Registry: shop.Registry, Model: func() ai.Model { return main }, Classifier: func() ai.Model { return classifier }, Logger: discardLogger()}
	runOnce(t, shop, now, runner.Run)
	if classifier.Count() != 0 {
		t.Fatalf("classifier calls = %d", classifier.Count())
	}
	if checks := classifierChecks(t, shop); len(checks) != 0 {
		t.Fatalf("checks = %+v", checks)
	}
}

func TestClassifierBlockDoesNotWrite(t *testing.T) {
	t.Run("remind_me phone", func(t *testing.T) {
		shop := open(t)
		now := at("2026-11-27", 10, 0)
		subject := insertCouponRedemption(t, shop, now)
		staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
		createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}})
		// 手机号也是事实里没有的数字：前两次先被数字核对拒绝（不进分类器），第三次带标注放行，再由分类器拦下。
		phoneCall := func(body string) ai.Message {
			return toolTurn("remind_me", map[string]any{"subject_kind": storeai.SubjectCouponRedemption, "subject_id": subject, "body": body})
		}
		main := &scriptedModel{turns: []ai.Message{phoneCall("打 13800000000"), phoneCall("请打 13800000000"), phoneCall("现在打 13800000000"), finalTurn("结束")}}
		classifier := &countingClassifier{}
		runner := &storeai.Runner{Registry: shop.Registry, Model: func() ai.Model { return main }, Classifier: func() ai.Model { return classifier }, Logger: discardLogger()}
		runOnce(t, shop, now, runner.Run)
		if rows := outboxRows(t, shop, staff); len(rows) != 0 {
			t.Fatalf("outbox = %+v", rows)
		}
		if classifier.Count() != 0 {
			t.Fatalf("classifier model calls = %d", classifier.Count())
		}
		final := main.messages[len(main.messages)-1]
		if !strings.Contains(final[len(final)-1].Content, "分类器没放行：提醒里不能写手机号。换一种做法，或者不发。") {
			t.Fatalf("tool result = %+v", final)
		}
		if checks := classifierChecks(t, shop); len(checks) != 1 || checks[0].Decision != "block" {
			t.Fatalf("checks = %+v", checks)
		}
	})
	t.Run("schedule_follow_up past revocable", func(t *testing.T) {
		shop := open(t)
		now := at("2026-11-27", 10, 0)
		subject := insertCouponRedemption(t, shop, now)
		emitCouponEventForTest(t, shop, now, storeai.EventFollowUpDue, "follow_up_due:"+subject.String(), subject, "{}")
		main := &scriptedModel{turns: []ai.Message{
			toolTurn("schedule_follow_up", map[string]any{"subject_kind": storeai.SubjectCouponRedemption, "subject_id": subject, "minutes": 90}),
			finalTurn("结束"),
		}}
		runner := &storeai.Runner{Registry: shop.Registry, Model: func() ai.Model { return main }, Logger: discardLogger()}
		runOnce(t, shop, now, runner.Run)
		if timers := allTimers(t, shop, storeInbox(t, shop).ID); len(timers) != 0 {
			t.Fatalf("timers = %+v", timers)
		}
		checks := classifierChecks(t, shop)
		if len(checks) != 1 || checks[0].Decision != "block" || checks[0].Source != "rule" || checks[0].Reason == nil || *checks[0].Reason != "跟进时间晚于撤销时限" {
			t.Fatalf("checks = %+v", checks)
		}
	})
}

func TestClassifierModelErrorGoesToMainModel(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	subject := insertCouponRedemption(t, shop, now)
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}})
	main := &scriptedModel{turns: []ai.Message{
		toolTurn("remind_me", map[string]any{"subject_kind": storeai.SubjectCouponRedemption, "subject_id": subject, "body": "这张券还没关联单据"}),
		finalTurn("先不发了"),
	}}
	classifier := &countingClassifier{err: ai.ErrNotConfigured}
	runner := &storeai.Runner{Registry: shop.Registry, Model: func() ai.Model { return main }, Classifier: func() ai.Model { return classifier }, Logger: discardLogger()}
	runOnce(t, shop, now, runner.Run)
	events := allEvents(t, shop, staffInbox(t, shop, staff).ID)
	if len(events) != 1 || events[0].Status != "done" || main.calls != 2 {
		t.Fatalf("events = %+v, main calls = %d", events, main.calls)
	}
	// 分类器自己出错（5xx）不结束运行：主模型只看到固定文字，原错误不外露。
	second := main.messages[1]
	if got := second[len(second)-1]; got.Role != ai.RoleTool || got.Content != ai.InternalToolError {
		t.Fatalf("main model saw %+v, want %q", got, ai.InternalToolError)
	}
	if rows := outboxRows(t, shop, staff); len(rows) != 0 {
		t.Fatalf("outbox = %+v", rows)
	}
	if checks := classifierChecks(t, shop); len(checks) != 0 {
		t.Fatalf("checks = %+v", checks)
	}
}

func TestClassifierRuleDoesNotCallModel(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	subject := insertCouponRedemption(t, shop, now)
	inbox := storeInbox(t, shop)
	staff := shop.Res.OwnerID
	insertOutbox(t, shop, staff, "now", storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}, "这张券还没关联单据", "sent", nil, &now, nil, nil)
	model := &countingClassifier{}
	in := classifierInput(shop, now, inbox)
	in.Tool = "remind_me"
	in.RecipientID = staff
	in.Subject = storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}
	in.Args = remindArgs(subject, "这张券还没关联单据")
	result, err := classifyOnce(t, shop, model, in)
	if err != nil {
		t.Fatal(err)
	}
	if result.Decision != storeai.ClassifierBlock || result.Source != storeai.ClassifierRule || model.Count() != 0 {
		t.Fatalf("result = %+v calls=%d", result, model.Count())
	}
}

func TestClassifierRuleRecordsBlock(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	subject := insertCouponRedemption(t, shop, now)
	inbox := storeInbox(t, shop)
	staff := shop.Res.OwnerID
	insertOutbox(t, shop, staff, "now", storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}, "这张券还没关联单据", "sent", nil, &now, nil, nil)
	model := &countingClassifier{}
	in := classifierInput(shop, now, inbox)
	in.Tool = "remind_me"
	in.RecipientID = staff
	in.Subject = storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}
	in.Args = remindArgs(subject, "这张券还没关联单据")
	if _, err := classifyOnce(t, shop, model, in); err != nil {
		t.Fatal(err)
	}
	checks := classifierChecks(t, shop)
	if len(checks) != 1 || checks[0].Decision != "block" || checks[0].Source != "rule" || checks[0].Reason == nil || *checks[0].Reason != "已经提醒过同样的内容" {
		t.Fatalf("checks = %+v", checks)
	}
}

type cancelOnClassify struct {
	shop      *optest.Shop
	requestID uuid.UUID
}

func (m cancelOnClassify) Chat(ctx context.Context, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
	if err := db.InTenant(ctx, m.shop.Pool, m.shop.Res.TenantID, func(q *dbgen.Queries) error {
		_, err := storeai.CancelRequest(ctx, q, m.requestID)
		return err
	}); err != nil {
		return ai.Message{}, err
	}
	return ai.Message{Role: ai.RoleAssistant, Content: `{"decision":"allow"}`}, nil
}

// TestRemindMeRechecksOpenRequestInWriteTx 让分类器在放行前取消交办；
// 写事务必须再查一次，否则会写出一条没有待办的提醒。
func TestRemindMeRechecksOpenRequestInWriteTx(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	subject := insertCouponRedemption(t, shop, now)
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	request := createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}})
	main := &scriptedModel{turns: []ai.Message{
		toolTurn("remind_me", map[string]any{"subject_kind": storeai.SubjectCouponRedemption, "subject_id": subject, "body": "这张券还没关联单据"}),
		finalTurn("结束"),
	}}
	runner := &storeai.Runner{Registry: shop.Registry, Model: func() ai.Model { return main }, Classifier: func() ai.Model { return cancelOnClassify{shop: shop, requestID: request.ID} }, Logger: discardLogger()}
	runOnce(t, shop, now, runner.Run)
	if rows := outboxRows(t, shop, staff); len(rows) != 0 {
		t.Fatalf("outbox = %+v", rows)
	}
	final := main.messages[len(main.messages)-1]
	if !strings.Contains(final[len(final)-1].Content, "这个对象没有交给本人的待办") {
		t.Fatalf("tool result = %+v", final)
	}
}

func TestClassifierFallsBackToRunnerModel(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	subject := insertCouponRedemption(t, shop, now)
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}})
	model := &fallbackModel{agent: &scriptedModel{turns: []ai.Message{
		toolTurn("remind_me", map[string]any{"subject_kind": storeai.SubjectCouponRedemption, "subject_id": subject, "body": "这张券还没关联单据"}),
		finalTurn("已提醒"),
	}}}
	runner := &storeai.Runner{Registry: shop.Registry, Model: func() ai.Model { return model }, Logger: discardLogger()}
	runOnce(t, shop, now, runner.Run)
	if rows := outboxRows(t, shop, staff); len(rows) != 1 {
		t.Fatalf("outbox = %+v", rows)
	}
}

type fallbackModel struct {
	agent *scriptedModel
}

func (m *fallbackModel) Chat(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
	if len(tools) == 0 {
		return ai.Message{Role: ai.RoleAssistant, Content: `{"decision":"allow"}`}, nil
	}
	return m.agent.Chat(ctx, messages, tools)
}

// directInput 是员工开口后要直接执行的一次分类请求；员工的话由用例给。
func directInput(t *testing.T, shop *optest.Shop, words ...string) storeai.ClassifyInput {
	t.Helper()
	now := at("2026-11-27", 10, 0)
	subject := insertCouponRedemption(t, shop, now)
	in := classifierInput(shop, now, storeInbox(t, shop))
	in.Tool = "remind_me"
	in.RecipientID = shop.Res.OwnerID
	in.Subject = storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}
	in.Args = remindArgs(subject, "这张券还没关联单据")
	in.DirectExecution = true
	in.StaffWords = words
	return in
}

func TestClassifierDirectQuote(t *testing.T) {
	const said = "提醒我今天内把这张券关联上单据"
	tests := []struct {
		name   string
		reply  string
		words  []string
		allow  bool
		reason string
	}{
		{"quote in words", `{"decision":"allow","quote":"今天内把这张券关联上单据"}`, []string{said}, true, ""},
		{"whitespace differs", `{"decision":"allow","quote":"提醒我 今天内把这张券关联上单据"}`, []string{said}, true, ""},
		{"quote in a later message", `{"decision":"allow","quote":"今天内把这张券关联上单据"}`, []string{"在吗", said}, true, ""},
		{"fabricated quote", `{"decision":"allow","quote":"员工说了请立刻给这张券发提醒"}`, []string{said}, false, "分类器引用的话不是员工本轮说的"},
		{"quote spans two messages", `{"decision":"allow","quote":"提醒我明天十点"}`, []string{"提醒我", "明天十点"}, false, "分类器引用的话不是员工本轮说的"},
		{"missing quote", `{"decision":"allow"}`, []string{said}, false, "分类器没有引用员工授权的原话"},
		{"blank quote", `{"decision":"allow","quote":"  "}`, []string{said}, false, "分类器没有引用员工授权的原话"},
		{"too short quote", `{"decision":"allow","quote":"提醒我"}`, []string{said}, false, "分类器引用的原话太短，没法当作授权"},
		{"unparseable reply", "我不知道", []string{said}, false, "分类器没有给出可用结论"},
		{"model blocks", `{"decision":"block","reason":"员工只是在问"}`, []string{said}, false, "员工只是在问"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shop := open(t)
			model := &countingClassifier{reply: tt.reply}
			result, err := classifyOnce(t, shop, model, directInput(t, shop, tt.words...))
			if err != nil {
				t.Fatal(err)
			}
			if tt.allow {
				if result.Decision != storeai.ClassifierAllow || result.Quote == "" {
					t.Fatalf("result = %+v", result)
				}
			} else if result.Decision != storeai.ClassifierBlock || result.Reason != tt.reason || result.Quote != "" {
				t.Fatalf("result = %+v", result)
			}
			checks := classifierChecks(t, shop)
			want := storeai.ClassifierBlock
			if tt.allow {
				want = storeai.ClassifierAllow
			}
			if len(checks) != 1 || checks[0].Decision != want || checks[0].Source != storeai.ClassifierModel {
				t.Fatalf("checks = %+v", checks)
			}
		})
	}
}

func TestClassifierDirectFailuresDoNotAllow(t *testing.T) {
	t.Run("model error", func(t *testing.T) {
		shop := open(t)
		result, err := classifyOnce(t, shop, &countingClassifier{err: errors.New("classifier down")}, directInput(t, shop, "提醒我今天内把这张券关联上单据"))
		if err != nil {
			t.Fatal(err)
		}
		if result.Decision != storeai.ClassifierBlock || result.Reason != "分类器暂时不可用" {
			t.Fatalf("result = %+v", result)
		}
		if checks := classifierChecks(t, shop); len(checks) != 1 || checks[0].Decision != "block" {
			t.Fatalf("checks = %+v", checks)
		}
	})
	t.Run("model not configured", func(t *testing.T) {
		shop := open(t)
		result, err := classifyOnce(t, shop, nil, directInput(t, shop, "提醒我今天内把这张券关联上单据"))
		if err != nil {
			t.Fatal(err)
		}
		if result.Decision != storeai.ClassifierBlock || result.Reason != "分类器暂时不可用" || result.ModelCalls != 0 {
			t.Fatalf("result = %+v", result)
		}
	})
	t.Run("no staff words", func(t *testing.T) {
		shop := open(t)
		model := &countingClassifier{reply: `{"decision":"allow","quote":"提醒我今天内把这张券关联上单据"}`}
		result, err := classifyOnce(t, shop, model, directInput(t, shop, "  ", ""))
		if err != nil {
			t.Fatal(err)
		}
		if result.Decision != storeai.ClassifierBlock || result.Source != storeai.ClassifierRule || result.Reason != "没有员工本轮说的话，没法确认员工要做这件事" || model.Count() != 0 {
			t.Fatalf("result = %+v calls = %d", result, model.Count())
		}
	})
	t.Run("schedule_follow_up also asks the model", func(t *testing.T) {
		shop := open(t)
		model := &countingClassifier{reply: `{"decision":"allow"}`}
		in := directInput(t, shop, "半小时后跟进这张券")
		in.Tool = "schedule_follow_up"
		in.Args = json.RawMessage(`{}`)
		result, err := classifyOnce(t, shop, model, in)
		if err != nil {
			t.Fatal(err)
		}
		if result.Decision != storeai.ClassifierBlock || result.Reason != "分类器没有引用员工授权的原话" || model.Count() != 1 {
			t.Fatalf("result = %+v calls = %d", result, model.Count())
		}
	})
}

func TestClassifierDirectInputIsStaffWordsOnly(t *testing.T) {
	shop := open(t)
	model := &countingClassifier{reply: `{"decision":"allow","quote":"今天内把这张券关联上单据"}`}
	in := directInput(t, shop, "提醒我今天内把这张券关联上单据，我的电话 13800000000")
	if _, err := classifyOnce(t, shop, model, in); err != nil {
		t.Fatal(err)
	}
	var request map[string]json.RawMessage
	if err := json.Unmarshal([]byte(model.LastUserContent()), &request); err != nil {
		t.Fatal(err)
	}
	var words []string
	if err := json.Unmarshal(request["staff_words"], &words); err != nil || len(words) != 1 || !strings.Contains(words[0], "今天内把这张券关联上单据") {
		t.Fatalf("staff_words = %v, %v", words, err)
	}
	if strings.Contains(words[0], "13800000000") {
		t.Fatalf("手机号没有脱敏：%v", words)
	}
	for key := range request {
		switch key {
		case "tool", "args", "now", "subject", "existing_reminders", "staff_words":
		default:
			t.Fatalf("分类器输入多了字段 %q", key)
		}
	}
}

func TestClassifierNonDirectIgnoresQuote(t *testing.T) {
	shop := open(t)
	model := &countingClassifier{reply: `{"decision":"allow"}`}
	in := directInput(t, shop)
	in.DirectExecution = false
	result, err := classifyOnce(t, shop, model, in)
	if err != nil {
		t.Fatal(err)
	}
	if result.Decision != storeai.ClassifierAllow || strings.Contains(model.LastUserContent(), "staff_words") {
		t.Fatalf("result = %+v", result)
	}
}

func TestClassifierDirectQuoteMaskedPhone(t *testing.T) {
	shop := open(t)
	model := &countingClassifier{reply: `{"decision":"allow","quote":"我的电话 [手机号]"}`}
	in := directInput(t, shop, "提醒我今天内把这张券关联上单据，我的电话 13800000000")
	result, err := classifyOnce(t, shop, model, in)
	if err != nil {
		t.Fatal(err)
	}
	if result.Decision != storeai.ClassifierAllow || result.Quote != "我的电话 [手机号]" {
		t.Fatalf("result = %+v", result)
	}
}

// cancelThenFail 在分类调用里取消上下文再报错，模拟运行被取消时模型出错。
type cancelThenFail struct{ cancel context.CancelFunc }

func (m cancelThenFail) Chat(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
	m.cancel()
	return ai.Message{}, errors.New("classifier down")
}

func TestClassifierDirectCancelledContextReturnsError(t *testing.T) {
	shop := open(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	in := directInput(t, shop, "提醒我今天内把这张券关联上单据")
	// 数据库事务不跟着取消，这样去掉取消判断时，拦下记录照样写得进去，测试才分得出两种结果。
	_, err := storeai.Classify(ctx, func(_ context.Context, fn func(*dbgen.Queries) error) error {
		return db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, fn)
	}, cancelThenFail{cancel: cancel}, in)
	// 返回的必须是模型自己的错误：去掉取消判断时，拦下记录会用已取消的上下文写库，换成另一个错误。
	if err == nil || !strings.Contains(err.Error(), "classifier down") {
		t.Fatalf("上下文已取消时模型出错，应原样返回模型的错误而不是拦下；err = %v", err)
	}
}

// 分类器开 JSON 模式；回复只要不是严格的 JSON（带前置解释、带代码围栏、被截断），就当没有结论，不放行。
func TestClassifierJSONModeAndStrictParsing(t *testing.T) {
	const allow = `{"decision":"allow"}`
	cases := []struct {
		name      string
		reply     string
		truncated bool
		allowed   bool
	}{
		{"strict JSON allows", allow, false, true},
		{"explanation before JSON blocks", "我看了一下，可以放行。\n" + allow, false, false},
		{"code fence blocks", "```json\n" + allow + "\n```", false, false},
		{"truncated blocks even when the prefix is valid", allow, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			shop := open(t)
			now := at("2026-11-27", 10, 0)
			subject := insertCouponRedemption(t, shop, now)
			model := &countingClassifier{reply: c.reply, truncated: c.truncated}
			in := classifierInput(shop, now, storeInbox(t, shop))
			in.Tool = "remind_me"
			in.RecipientID = shop.Res.OwnerID
			in.Subject = storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}
			in.Args = remindArgs(subject, "这张券还没关联单据")
			result, err := classifyOnce(t, shop, model, in)
			if err != nil {
				t.Fatal(err)
			}
			if got := result.Decision == storeai.ClassifierAllow; got != c.allowed {
				t.Fatalf("result = %+v", result)
			}
			if !c.allowed && result.Reason != "分类器没有给出可用结论" {
				t.Fatalf("reason = %q", result.Reason)
			}
			if len(model.jsonMode) != 1 || !model.jsonMode[0] {
				t.Fatalf("json mode per call = %v", model.jsonMode)
			}
		})
	}
}

func TestClassifierDirectFencedReplyDoesNotAllow(t *testing.T) {
	shop := open(t)
	model := &countingClassifier{reply: "```json\n{\"decision\":\"allow\",\"quote\":\"提醒我今天内把这张券关联上单据\"}\n```"}
	result, err := classifyOnce(t, shop, model, directInput(t, shop, "提醒我今天内把这张券关联上单据"))
	if err != nil {
		t.Fatal(err)
	}
	if result.Decision != storeai.ClassifierBlock || len(model.jsonMode) != 1 || !model.jsonMode[0] {
		t.Fatalf("result = %+v json mode = %v", result, model.jsonMode)
	}
}
