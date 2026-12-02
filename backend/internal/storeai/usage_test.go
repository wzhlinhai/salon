package storeai_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

type usageRow struct {
	RunKind   string
	OK        bool
	Error     *string
	Input     *int64
	Cached    *int64
	Output    *int64
	InboxID   *uuid.UUID
	SessionID *uuid.UUID
}

// usageRows 返回除记忆调用以外的模型调用；记忆调用的记账由 memory_auto_test.go 守着。
func usageRows(t *testing.T, shop *optest.Shop) []usageRow {
	t.Helper()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	rows, err := tx.Query(context.Background(), `
		SELECT run_kind, ok, error, input_tokens, cached_input_tokens, output_tokens, inbox_id, session_id
		FROM ai_model_calls WHERE run_kind <> 'memory' ORDER BY called_at, id`)
	if err != nil {
		t.Fatal(err)
	}
	var out []usageRow
	for rows.Next() {
		var r usageRow
		if err := rows.Scan(&r.RunKind, &r.OK, &r.Error, &r.Input, &r.Cached, &r.Output, &r.InboxID, &r.SessionID); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	rows.Close()
	dbtest.Rollback(t, tx)
	return out
}

func withUsage(message ai.Message, input, cached, output int64) ai.Message {
	message.Usage = &ai.Usage{InputTokens: &input, CachedInputTokens: &cached, OutputTokens: &output}
	return message
}

func TestStoreRunWritesModelCallRows(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventCouponRedeemed, "coupon_redeemed:"+id.String(), id, "{}")
	model := &scriptedModel{turns: []ai.Message{
		withUsage(toolTurn("schedule_follow_up", map[string]any{"subject_kind": storeai.SubjectCouponRedemption, "subject_id": id, "minutes": 30}), 100, 60, 10),
		finalTurn("好"),
	}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	rows := usageRows(t, shop)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	inbox := storeInbox(t, shop)
	first := rows[0]
	if first.RunKind != "store" || !first.OK || first.Error != nil || first.InboxID == nil || *first.InboxID != inbox.ID || first.SessionID == nil ||
		first.Input == nil || *first.Input != 100 || *first.Cached != 60 || *first.Output != 10 {
		t.Fatalf("first = %+v", first)
	}
	if rows[1].Input != nil || rows[1].Cached != nil || rows[1].Output != nil || !rows[1].OK {
		t.Fatalf("a reply without usage must leave tokens unknown: %+v", rows[1])
	}
}

func TestStoreRunModelErrorWritesFailedRow(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventCouponRedeemed, "coupon_redeemed:"+id.String(), id, "{}")
	model := &scriptedModel{errAlways: true, err: &ai.ModelError{Status: 503}}
	runner := newRunner(shop, model)
	runner.Sleep = func(context.Context, time.Duration) error { return nil }
	runOnce(t, shop, now, runner.Run)
	rows := usageRows(t, shop)
	// 503 重试 3 次，一共 4 次调用，每次都记一行失败。
	if len(rows) != 1+ai.MaxModelRetries {
		t.Fatalf("rows = %+v", rows)
	}
	for _, row := range rows {
		if row.OK || row.Error == nil || *row.Error != "model_http_503" || row.Input != nil || row.RunKind != "store" {
			t.Fatalf("row = %+v", row)
		}
	}
}

func TestEmployeeRunRecordsStaffKind(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := insertCouponRedemption(t, shop, now)
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: id}})
	model := &scriptedModel{turns: []ai.Message{finalTurn("知道了")}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	var staffRows int
	for _, row := range usageRows(t, shop) {
		if row.RunKind == "staff" {
			staffRows++
			if row.InboxID == nil || row.SessionID == nil {
				t.Fatalf("staff row = %+v", row)
			}
		}
	}
	if staffRows != 1 {
		t.Fatalf("rows = %+v", usageRows(t, shop))
	}
}

func TestDigestRunRecordsDigestKind(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.SetNow(now)
	digestQueue(t, shop, now.Add(-1), shop.Res.OwnerID, "daily", 1)
	inbox := staffInbox(t, shop, shop.Res.OwnerID)
	digestEvent(t, shop, inbox, now, storeai.DigestDaily)
	model := &scriptedModel{turns: []ai.Message{toolTurn("send_digest", map[string]any{"body": "今天有通知。"})}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	rows := usageRows(t, shop)
	if len(rows) != 1 || rows[0].RunKind != "digest" || !rows[0].OK {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestRunSurvivesRecordingFailure(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := insertCouponRedemption(t, shop, now)
	emitCouponEventForTest(t, shop, now, storeai.EventCouponRedeemed, "coupon_redeemed:"+id.String(), id, "{}")
	if _, err := shop.Pool.Exec(context.Background(), `DROP TABLE ai_model_calls`); err != nil {
		t.Fatal(err)
	}
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if statuses := eventStatus(t, shop, storeInbox(t, shop).ID); len(statuses) != 1 || statuses[0] != "done" {
		t.Fatalf("a failed usage write must not fail the run, events = %v", statuses)
	}
}

func TestClassifierWritesModelCallRows(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	subject := insertCouponRedemption(t, shop, now)
	inbox := storeInbox(t, shop)
	in := classifierInput(shop, now, inbox)
	in.Tool = "remind_me"
	in.RecipientID = shop.Res.OwnerID
	in.Subject = storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}
	in.Args = remindArgs(subject, "这张券还没关联单据")
	if _, err := classifyOnce(t, shop, &usageClassifier{input: 80, output: 5}, in); err != nil {
		t.Fatal(err)
	}
	rows := usageRows(t, shop)
	if len(rows) != 1 || rows[0].RunKind != "classifier" || !rows[0].OK || rows[0].InboxID == nil || *rows[0].InboxID != inbox.ID ||
		rows[0].Input == nil || *rows[0].Input != 80 || *rows[0].Output != 5 {
		t.Fatalf("rows = %+v", rows)
	}

	failing := &countingClassifier{err: errors.New("down")}
	if _, err := classifyOnce(t, shop, failing, in); err == nil {
		t.Fatal("a failing classifier model must still fail the classification")
	}
	rows = usageRows(t, shop)
	if len(rows) != 2 || rows[1].OK || rows[1].Error == nil || *rows[1].Error != "error" || rows[1].RunKind != "classifier" {
		t.Fatalf("failed classifier call must be recorded: %+v", rows)
	}
}

func TestClassifierRuleBlockWritesNoRow(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	subject := insertCouponRedemption(t, shop, now)
	in := classifierInput(shop, now, storeInbox(t, shop))
	in.Tool = "remind_me"
	in.RecipientID = shop.Res.OwnerID
	in.Subject = storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: subject}
	in.Args = remindArgs(subject, "打 13800000000 问一下")
	if _, err := classifyOnce(t, shop, &countingClassifier{}, in); err != nil {
		t.Fatal(err)
	}
	if rows := usageRows(t, shop); len(rows) != 0 {
		t.Fatalf("no model call, no row: %+v", rows)
	}
}

type usageClassifier struct{ input, output int64 }

func (m *usageClassifier) Chat(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
	return withUsage(ai.Message{Role: ai.RoleAssistant, Content: `{"decision":"allow"}`}, m.input, 0, m.output), nil
}
