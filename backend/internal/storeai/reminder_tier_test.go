package storeai_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aibriefs"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func TestReminderTierFromDueAtAndSubject(t *testing.T) {
	now := at("2026-11-27", 10, 0)
	in := func(d time.Duration) *time.Time { v := now.Add(d); return &v }
	cases := []struct {
		name  string
		kind  string
		dueAt *time.Time
		want  string
	}{
		{"到期前 30 分钟", storeai.SubjectAftersale, in(30 * time.Minute), "now"},
		{"正好 1 小时", storeai.SubjectAftersale, in(time.Hour), "daily"},
		{"差 1 分钟到 1 小时", storeai.SubjectAftersale, in(59 * time.Minute), "now"},
		{"超过 1 小时", storeai.SubjectAftersale, in(3 * time.Hour), "daily"},
		{"已过时限", storeai.SubjectAftersale, in(-10 * time.Minute), "now"},
		{"没有时限的售后单", storeai.SubjectAftersale, nil, "daily"},
		{"没有时限的工资结算月", aibriefs.SubjectPayrollMonth, nil, "daily"},
		{"团购券会损失钱，时限再远也是 now", storeai.SubjectCouponRedemption, in(48 * time.Hour), "now"},
		{"团购券没有时限也是 now", storeai.SubjectCouponRedemption, nil, "now"},
	}
	for _, tc := range cases {
		if got := storeai.ReminderTier(now, tc.kind, tc.dueAt); got != tc.want {
			t.Fatalf("%s: tier = %s, want %s", tc.name, got, tc.want)
		}
	}
}

// 模型传来的 tier（旧调用、录像里）不起作用：档位按交办时限和对象类型算。
func TestRemindMeIgnoresModelTier(t *testing.T) {
	cases := []struct {
		name      string
		dueIn     *time.Duration
		modelTier string
		want      string
	}{
		{"时限内模型写 weekly", ptr(20 * time.Minute), "weekly", "now"},
		{"时限远模型写 now", ptr(5 * time.Hour), "now", "daily"},
		{"没有时限模型写 now", nil, "now", "daily"},
	}
	for _, tc := range cases {
		shop := open(t)
		now := at("2026-11-27", 10, 0)
		id := newAftersale(t, shop, "2026-11-26")
		staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
		runOnce(t, shop, now, newRunner(shop, &scriptedModel{turns: []ai.Message{finalTurn("安静")}}).Run)
		var due *time.Time
		if tc.dueIn != nil {
			v := now.Add(*tc.dueIn)
			due = &v
		}
		createRequest(t, shop, now, storeai.CreateRequestInput{
			StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", DueAt: due,
			Subject: storeai.Subject{Kind: storeai.SubjectAftersale, ID: id},
		})
		model := &scriptedModel{turns: []ai.Message{
			toolTurn("remind_me", map[string]any{"tier": tc.modelTier, "subject_kind": storeai.SubjectAftersale, "subject_id": id, "body": "回访顾客，约返工"}),
			finalTurn("已提醒"),
		}}
		runOnce(t, shop, now, newRunner(shop, model).Run)
		rows := outboxRows(t, shop, staff)
		if len(rows) != 1 || rows[0].Tier != tc.want {
			t.Fatalf("%s: outbox = %+v, want tier %s", tc.name, rows, tc.want)
		}
	}
}

// 模型带了 tier 调 remind_me：分类器收到的参数里没有它（档位由代码算，分类器不判档位）。
func TestClassifierDoesNotSeeModelTier(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	subject := insertCouponRedemption(t, shop, now)
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}})
	main := &scriptedModel{turns: []ai.Message{
		toolTurn("remind_me", map[string]any{"tier": "weekly", "subject_kind": storeai.SubjectCouponRedemption, "subject_id": subject, "body": "这张券还没关联单据"}),
		finalTurn("已提醒"),
	}}
	classifier := &countingClassifier{}
	runner := &storeai.Runner{Registry: shop.Registry, Model: func() ai.Model { return main }, Classifier: func() ai.Model { return classifier }, Logger: discardLogger()}
	runOnce(t, shop, now, runner.Run)
	if len(classifier.messages) != 1 {
		t.Fatalf("classifier calls = %d", len(classifier.messages))
	}
	messages := classifier.messages[0]
	var request struct {
		Args map[string]any `json:"args"`
	}
	if err := json.Unmarshal([]byte(messages[len(messages)-1].Content), &request); err != nil {
		t.Fatal(err)
	}
	if _, ok := request.Args["tier"]; ok || request.Args["body"] != "这张券还没关联单据" {
		t.Fatalf("classifier args = %v", request.Args)
	}
	if rows := outboxRows(t, shop, staff); len(rows) != 1 || rows[0].Tier != "now" {
		t.Fatalf("outbox = %+v", rows)
	}
}
