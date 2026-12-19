package storeai_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// 同一个迟到预约连续扫描 3 次：待处理爽约草稿始终只有 1 张，同一收件人同一对象的同一种提醒不重复推送；
// 预约状态改为取消后，旧提醒撤回，草稿不能再执行（#725）。
func TestLateArrivalScanDedupesDraftAndReminder(t *testing.T) {
	shop := open(t)
	ctx := context.Background()
	start := at("2026-06-12", 10, 0)
	now := start.Add(35 * time.Minute)
	shop.SetNow(now)
	custID := seedProactiveCustomer(t, shop, "迟到去重客", "13800001004")
	apptID := seedProactiveAppointment(t, shop, shop.Res.OwnerID, custID, start, "confirmed", false)
	runner := &storeai.Runner{Registry: shop.Registry}
	// 连续扫描三次（每次模拟下一轮扫描请求，source_key 不同）。
	for i := 0; i < 3; i++ {
		emitStorePeriodic(t, shop, now.Add(time.Duration(i)*10*time.Minute), storeai.LateArrivalScan, "late_scan_dedupe:"+uuid.NewString(), storeai.Subject{Kind: storeai.LateArrivalScan, ID: shop.Res.StoreID})
		storeai.RunOnce(ctx, shop.Pool, func() time.Time { return now.Add(time.Duration(i) * 10 * time.Minute) }, runner.Run, nil)
	}
	// 提醒：该收件人、该预约只有一条未撤回的迟到提醒（不是 3 条）。
	outbox := inTenant(t, shop, func(q *dbgen.Queries) ([]dbgen.AiOutbox, error) {
		return q.ListOutboxForRecipient(ctx, dbgen.ListOutboxForRecipientParams{StoreID: shop.Res.StoreID, RecipientID: shop.Res.OwnerID})
	})
	active := 0
	var parentID uuid.UUID
	for _, row := range outbox {
		if row.SubjectKind == storeai.SubjectAppointment && row.SubjectID == apptID && row.Status != "withdrawn" {
			active++
			if row.ParentID == nil {
				parentID = row.ID
			}
		}
	}
	if active != 1 || parentID == uuid.Nil {
		t.Fatalf("active late reminders for appointment = %d (want 1): %+v", active, outbox)
	}
	// 待处理草稿按对象+操作只有一张（不是 3 张）；挂在那条提醒上。
	drafts := inTenant(t, shop, func(q *dbgen.Queries) ([]dbgen.AiDraft, error) {
		return q.ListPendingDrafts(ctx, dbgen.ListPendingDraftsParams{StoreID: shop.Res.StoreID, Now: testTS(now.Add(time.Hour))})
	})
	count := 0
	for _, d := range drafts {
		if d.Operation == "mark_no_show" && d.Status == "pending" {
			count++
			if d.ReminderID == nil || *d.ReminderID != parentID {
				t.Fatalf("draft reminder = %v, want parent %s", d.ReminderID, parentID)
			}
		}
	}
	if count != 1 {
		t.Fatalf("pending mark_no_show drafts for appointment = %d, want 1: %+v", count, drafts)
	}
	// 旧提醒被撤回（例如人工清理/重送）后下一轮用新提醒再扫：提醒可重发一条，但对象+操作的待处理草稿仍在，不能再起草第二张（#725：去重不只看 reminder_id）。
	// 直接把原话题提醒标撤回，再扫一轮。
	inTenant(t, shop, func(q *dbgen.Queries) (any, error) {
		return nil, q.WithdrawOutboxForRecipient(ctx, dbgen.WithdrawOutboxForRecipientParams{
			Now: testTS(now.Add(40 * time.Minute)), StoreID: shop.Res.StoreID, RecipientID: shop.Res.OwnerID,
			SubjectKind: storeai.SubjectAppointment, SubjectID: apptID,
		})
	})
	emitStorePeriodic(t, shop, now.Add(40*time.Minute), storeai.LateArrivalScan, "late_scan_dedupe_again:"+uuid.NewString(), storeai.Subject{Kind: storeai.LateArrivalScan, ID: shop.Res.StoreID})
	storeai.RunOnce(ctx, shop.Pool, func() time.Time { return now.Add(40 * time.Minute) }, runner.Run, nil)
	draftsAfter := inTenant(t, shop, func(q *dbgen.Queries) ([]dbgen.AiDraft, error) {
		return q.ListPendingDrafts(ctx, dbgen.ListPendingDraftsParams{StoreID: shop.Res.StoreID, Now: testTS(now.Add(time.Hour))})
	})
	draftCount := 0
	for _, d := range draftsAfter {
		if d.Operation == "mark_no_show" && d.Status == "pending" {
			draftCount++
		}
	}
	if draftCount != 1 {
		t.Fatalf("pending mark_no_show drafts after reminder withdrawal and rescan = %d, want still 1 (object+operation dedupe): %+v", draftCount, draftsAfter)
	}
	// 预约状态变化（取消）：迟到提醒不再发新、旧话题提醒被对象处理路径撤回，原草稿不再是可执行的待确认状态（由预约校验拒绝）。
	// 直接改状态并走结账/取消路径（这里调用已有预约取消 ops，验证提醒已撤回）。
	shop.Call(t, shop.Owner, "cancel_appointment", map[string]any{"id": apptID, "reason": "顾客取消"}, 200)
	outbox = inTenant(t, shop, func(q *dbgen.Queries) ([]dbgen.AiOutbox, error) {
		return q.ListOutboxForRecipient(ctx, dbgen.ListOutboxForRecipientParams{StoreID: shop.Res.StoreID, RecipientID: shop.Res.OwnerID})
	})
	for _, row := range outbox {
		if row.SubjectKind == storeai.SubjectAppointment && row.SubjectID == apptID && row.Status != "withdrawn" {
			t.Fatalf("after cancel reminder still active: %+v", row)
		}
	}
	// 取消后原草稿被标记过期，不再出现在待确认列表（#725：状态变化后草稿失效）。
	pendingAfterCancel := inTenant(t, shop, func(q *dbgen.Queries) ([]dbgen.AiDraft, error) {
		return q.ListPendingDrafts(ctx, dbgen.ListPendingDraftsParams{StoreID: shop.Res.StoreID, Now: testTS(now.Add(2 * time.Hour))})
	})
	for _, d := range pendingAfterCancel {
		if d.Operation == "mark_no_show" {
			t.Fatalf("cancelled appointment still has pending mark_no_show draft: %+v", d)
		}
	}
	// 再扫一次也不产生新提醒或新草稿。
	emitStorePeriodic(t, shop, now.Add(time.Hour), storeai.LateArrivalScan, "late_scan_after_cancel:"+uuid.NewString(), storeai.Subject{Kind: storeai.LateArrivalScan, ID: shop.Res.StoreID})
	storeai.RunOnce(ctx, shop.Pool, func() time.Time { return now.Add(time.Hour) }, runner.Run, nil)
	outbox = inTenant(t, shop, func(q *dbgen.Queries) ([]dbgen.AiOutbox, error) {
		return q.ListOutboxForRecipient(ctx, dbgen.ListOutboxForRecipientParams{StoreID: shop.Res.StoreID, RecipientID: shop.Res.OwnerID})
	})
	for _, row := range outbox {
		if row.SubjectKind == storeai.SubjectAppointment && row.SubjectID == apptID && row.Status != "withdrawn" {
			t.Fatalf("after cancel scan produced active reminder: %+v", row)
		}
	}
}
