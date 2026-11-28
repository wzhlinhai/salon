package storeai_test

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func setAIOffDutySetting(t *testing.T, shop *optest.Shop, now time.Time, value string) {
	t.Helper()
	shop.SetNow(now)
	shop.Call(t, shop.Owner, "change_setting", map[string]any{
		"key": settings.KeyAIOffDutyNowRedirect, "value": value,
		"effective_from": settings.Date(now).Format(settings.DateLayout),
	}, 200)
}

func TestListQueuedNowOutboxFiltersTierAndDigest(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	recipient := shop.Res.OwnerID
	nowSubject := uniqueSubject(storeai.SubjectCouponRedemption)
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: recipient, Tier: "now", Subject: nowSubject, Body: "立即"})
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: recipient, Tier: "daily", Subject: uniqueSubject(storeai.SubjectCouponRedemption), Body: "当日"})
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: recipient, Tier: "weekly", Subject: uniqueSubject(storeai.SubjectCouponRedemption), Body: "每周"})
	insertOutbox(t, shop, recipient, "now", storeai.Subject{Kind: "digest", ID: uuid.New()}, "汇总", "queued", nil, nil, nil, nil)
	var rows []dbgen.AiOutbox
	if err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		rows, err = q.ListQueuedNowOutbox(context.Background(), shop.Res.StoreID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].SubjectID != nowSubject.ID || rows[0].Tier != "now" || rows[0].SubjectKind != storeai.SubjectCouponRedemption {
		t.Fatalf("queued now rows = %+v, want only the tier=now non-digest row", rows)
	}
}

func TestDispatcherKeepsOnDutyRecipientOnly(t *testing.T) {
	shop := open(t)
	position := createPosition(t, shop, "大工")
	a, aToken := hireStaff(t, shop, "小李", "002", "li01", shop.Role("发型师"), &position)
	b, bToken := hireStaff(t, shop, "小王", "003", "wang01", shop.Role("发型师"), &position)
	now := at("2026-11-27", 10, 0)
	clockAt(t, shop, aToken, now.Add(-2*time.Hour))
	clockAt(t, shop, bToken, now.Add(-time.Hour))
	subject := uniqueSubject(storeai.SubjectCouponRedemption)
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: a, Tier: "now", Subject: subject, Body: "给小李"})
	runOnce(t, shop, now, noRun)
	rows := outboxRows(t, shop, a)
	if len(rows) != 1 || rows[0].Status != "sent" || rows[0].Body != "给小李" {
		t.Fatalf("original rows = %+v, want one sent original", rows)
	}
	if rows := outboxRows(t, shop, b); len(rows) != 0 {
		t.Fatalf("on-duty colleague rows = %+v, want none", rows)
	}
}

func TestDispatcherRedirectsToOnDutySamePosition(t *testing.T) {
	shop := open(t)
	position := createPosition(t, shop, "大工")
	a, _ := hireStaff(t, shop, "小李", "002", "li01", shop.Role("发型师"), &position)
	b, bToken := hireStaff(t, shop, "小王", "003", "wang01", shop.Role("发型师"), &position)
	now := at("2026-11-27", 10, 0)
	clockAt(t, shop, bToken, now.Add(-time.Hour))
	subject := uniqueSubject(storeai.SubjectCouponRedemption)
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: a, Tier: "now", Subject: subject, Body: "券快到期了"})
	runOnce(t, shop, now, noRun)
	original := outboxRows(t, shop, a)
	if len(original) != 1 || original[0].Status != "sent" || original[0].Body != "券快到期了" {
		t.Fatalf("original rows = %+v, want one sent unchanged", original)
	}
	redirected := outboxRows(t, shop, b)
	if len(redirected) != 1 || redirected[0].Status != "sent" || redirected[0].Body != "替小李收：券快到期了" ||
		redirected[0].SubjectID != subject.ID || redirected[0].Tier != "now" || redirected[0].ParentID != nil {
		t.Fatalf("redirected rows = %+v, want one new now row", redirected)
	}
}

func TestDispatcherTreatsClockedOutRecipientAsOffDuty(t *testing.T) {
	shop := open(t)
	position := createPosition(t, shop, "大工")
	a, aToken := hireStaff(t, shop, "小李", "002", "li01", shop.Role("发型师"), &position)
	b, bToken := hireStaff(t, shop, "小王", "003", "wang01", shop.Role("发型师"), &position)
	now := at("2026-11-27", 10, 0)
	clockAt(t, shop, aToken, now.Add(-2*time.Hour))
	clockAt(t, shop, aToken, now.Add(-time.Hour))
	clockAt(t, shop, bToken, now.Add(-30*time.Minute))
	subject := uniqueSubject(storeai.SubjectCouponRedemption)
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: a, Tier: "now", Subject: subject, Body: "下班了也要收"})
	runOnce(t, shop, now, noRun)
	original := outboxRows(t, shop, a)
	if len(original) != 1 || original[0].Status != "sent" || original[0].Body != "下班了也要收" {
		t.Fatalf("original rows = %+v, want one sent unchanged", original)
	}
	redirected := outboxRows(t, shop, b)
	if len(redirected) != 1 || redirected[0].Status != "sent" || redirected[0].Body != "替小李收：下班了也要收" {
		t.Fatalf("redirected rows = %+v, want one copy for the clocked-out recipient", redirected)
	}
}

func TestDispatcherRedirectsToOnDutyManagerWithoutSamePosition(t *testing.T) {
	shop := open(t)
	position := createPosition(t, shop, "大工")
	a, _ := hireStaff(t, shop, "小李", "002", "li01", shop.Role("发型师"), &position)
	manager, managerToken := hireStaff(t, shop, "张店长", "003", "manager", shop.Role("店长"), nil)
	now := at("2026-11-27", 10, 0)
	clockAt(t, shop, managerToken, now.Add(-time.Hour))
	subject := uniqueSubject(storeai.SubjectCouponRedemption)
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: a, Tier: "now", Subject: subject, Body: "没人同岗位"})
	runOnce(t, shop, now, noRun)
	if rows := outboxRows(t, shop, a); len(rows) != 1 || rows[0].Status != "sent" {
		t.Fatalf("original rows = %+v, want one sent", rows)
	}
	redirected := outboxRows(t, shop, manager)
	if len(redirected) != 1 || redirected[0].Status != "sent" || redirected[0].Body != "替小李收：没人同岗位" {
		t.Fatalf("manager rows = %+v, want one copy", redirected)
	}
}

func TestDispatcherManagerSettingSkipsSamePosition(t *testing.T) {
	shop := open(t)
	position := createPosition(t, shop, "大工")
	a, _ := hireStaff(t, shop, "小李", "002", "li01", shop.Role("发型师"), &position)
	b, bToken := hireStaff(t, shop, "小王", "003", "wang01", shop.Role("发型师"), &position)
	manager, managerToken := hireStaff(t, shop, "张店长", "004", "manager", shop.Role("店长"), nil)
	now := at("2026-11-27", 10, 0)
	clockAt(t, shop, bToken, now.Add(-time.Hour))
	clockAt(t, shop, managerToken, now.Add(-time.Hour))
	setAIOffDutySetting(t, shop, now, "manager")
	subject := uniqueSubject(storeai.SubjectCouponRedemption)
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: a, Tier: "now", Subject: subject, Body: "只交店长"})
	runOnce(t, shop, now, noRun)
	if rows := outboxRows(t, shop, a); len(rows) != 1 || rows[0].Status != "sent" {
		t.Fatalf("original rows = %+v, want one sent", rows)
	}
	if rows := outboxRows(t, shop, b); len(rows) != 0 {
		t.Fatalf("same-position rows = %+v, want none under manager setting", rows)
	}
	redirected := outboxRows(t, shop, manager)
	if len(redirected) != 1 || redirected[0].Status != "sent" || redirected[0].Body != "替小李收：只交店长" {
		t.Fatalf("manager rows = %+v, want one copy", redirected)
	}
}

func TestDispatcherOffSettingDoesNotRedirect(t *testing.T) {
	shop := open(t)
	position := createPosition(t, shop, "大工")
	a, _ := hireStaff(t, shop, "小李", "002", "li01", shop.Role("发型师"), &position)
	b, bToken := hireStaff(t, shop, "小王", "003", "wang01", shop.Role("发型师"), &position)
	manager, managerToken := hireStaff(t, shop, "张店长", "004", "manager", shop.Role("店长"), nil)
	now := at("2026-11-27", 10, 0)
	clockAt(t, shop, bToken, now.Add(-time.Hour))
	clockAt(t, shop, managerToken, now.Add(-time.Hour))
	setAIOffDutySetting(t, shop, now, "off")
	subject := uniqueSubject(storeai.SubjectCouponRedemption)
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: a, Tier: "now", Subject: subject, Body: "不改送"})
	runOnce(t, shop, now, noRun)
	if rows := outboxRows(t, shop, a); len(rows) != 1 || rows[0].Status != "sent" || rows[0].Body != "不改送" {
		t.Fatalf("original rows = %+v, want one sent unchanged", rows)
	}
	if rows := outboxRows(t, shop, b); len(rows) != 0 {
		t.Fatalf("same-position rows = %+v, want none under off", rows)
	}
	if rows := outboxRows(t, shop, manager); len(rows) != 0 {
		t.Fatalf("manager rows = %+v, want none under off", rows)
	}
}

func TestDispatcherDoesNotFallBackToOffDutyOwner(t *testing.T) {
	shop := open(t)
	position := createPosition(t, shop, "大工")
	a, _ := hireStaff(t, shop, "小李", "002", "li01", shop.Role("发型师"), &position)
	now := at("2026-11-27", 10, 0)
	subject := uniqueSubject(storeai.SubjectCouponRedemption)
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: a, Tier: "now", Subject: subject, Body: "不要打扰老板"})
	runOnce(t, shop, now, noRun)
	if rows := outboxRows(t, shop, a); len(rows) != 1 || rows[0].Status != "sent" {
		t.Fatalf("original rows = %+v, want one sent", rows)
	}
	if rows := outboxRows(t, shop, shop.Res.OwnerID); len(rows) != 0 {
		t.Fatalf("owner rows = %+v, want none; an off-duty owner is not a fallback", rows)
	}
}

func TestDispatcherSkipsTargetThatAlreadyHasQueuedNow(t *testing.T) {
	shop := open(t)
	position := createPosition(t, shop, "大工")
	a, _ := hireStaff(t, shop, "小李", "002", "li01", shop.Role("发型师"), &position)
	b, bToken := hireStaff(t, shop, "小王", "003", "wang01", shop.Role("发型师"), &position)
	now := at("2026-11-27", 10, 0)
	clockAt(t, shop, bToken, now.Add(-time.Hour))
	subject := uniqueSubject(storeai.SubjectCouponRedemption)
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: a, Tier: "now", Subject: subject, Body: "给小李"})
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: b, Tier: "now", Subject: subject, Body: "给小王自己"})
	runOnce(t, shop, now, noRun)
	rows := outboxRows(t, shop, b)
	if len(rows) != 1 || rows[0].Status != "sent" || rows[0].Body != "给小王自己" {
		t.Fatalf("target rows = %+v, want only its own queued reminder", rows)
	}
}

func TestDispatcherRedirectCopyThreadsUnderTargetParent(t *testing.T) {
	shop := open(t)
	position := createPosition(t, shop, "大工")
	a, _ := hireStaff(t, shop, "小李", "002", "li01", shop.Role("发型师"), &position)
	b, bToken := hireStaff(t, shop, "小王", "003", "wang01", shop.Role("发型师"), &position)
	now := at("2026-11-27", 10, 0)
	clockAt(t, shop, bToken, now.Add(-time.Hour))
	subject := uniqueSubject(storeai.SubjectCouponRedemption)
	parentID := insertOutbox(t, shop, b, "now", subject, "之前那条", "sent", nil, &now, nil, nil)
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: a, Tier: "now", Subject: subject, Body: "接话题"})
	runOnce(t, shop, now, noRun)
	rows := outboxRows(t, shop, b)
	if len(rows) != 2 || rows[0].ID != parentID || rows[0].Status != "sent" {
		t.Fatalf("target rows = %+v, want the sent parent and one copy", rows)
	}
	if copy := rows[1]; copy.Status != "sent" || copy.ParentID == nil || *copy.ParentID != parentID || copy.Body != "替小李收：接话题" {
		t.Fatalf("copy = %+v, want it threaded under parent %s", copy, parentID)
	}
}

func TestDispatcherDeduplicatesSameTargetAndSubjectInOneRound(t *testing.T) {
	shop := open(t)
	position := createPosition(t, shop, "大工")
	a, _ := hireStaff(t, shop, "小李", "002", "li01", shop.Role("发型师"), &position)
	c, _ := hireStaff(t, shop, "小赵", "003", "zhao01", shop.Role("发型师"), &position)
	b, bToken := hireStaff(t, shop, "小王", "004", "wang01", shop.Role("发型师"), &position)
	now := at("2026-11-27", 10, 0)
	clockAt(t, shop, bToken, now.Add(-time.Hour))
	subject := uniqueSubject(storeai.SubjectCouponRedemption)
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: a, Tier: "now", Subject: subject, Body: "给小李"})
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: c, Tier: "now", Subject: subject, Body: "给小赵"})
	runOnce(t, shop, now, noRun)
	rows := outboxRows(t, shop, b)
	if len(rows) != 1 || rows[0].Status != "sent" || !strings.HasPrefix(rows[0].Body, "替") {
		t.Fatalf("target rows = %+v, want one copy for two off-duty originals", rows)
	}
}

func TestDispatcherDoesNotRedirectDailyWeeklyOrDigest(t *testing.T) {
	shop := open(t)
	position := createPosition(t, shop, "大工")
	a, _ := hireStaff(t, shop, "小李", "002", "li01", shop.Role("发型师"), &position)
	b, bToken := hireStaff(t, shop, "小王", "003", "wang01", shop.Role("发型师"), &position)
	now := at("2026-11-27", 10, 0)
	clockAt(t, shop, bToken, now.Add(-time.Hour))
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: a, Tier: "daily", Subject: uniqueSubject(storeai.SubjectCouponRedemption), Body: "当日"})
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: a, Tier: "weekly", Subject: uniqueSubject(storeai.SubjectCouponRedemption), Body: "每周"})
	insertOutbox(t, shop, a, "now", storeai.Subject{Kind: "digest", ID: uuid.New()}, "汇总", "queued", nil, nil, nil, nil)
	runOnce(t, shop, now, noRun)
	rows := outboxRows(t, shop, a)
	if len(rows) != 3 {
		t.Fatalf("original rows = %+v, want daily, weekly and digest untouched", rows)
	}
	for _, row := range rows {
		if row.SubjectKind != "digest" && row.Status != "queued" {
			t.Fatalf("row = %+v, want daily/weekly queued; redirect only applies to tier=now", row)
		}
	}
	if rows := outboxRows(t, shop, b); len(rows) != 0 {
		t.Fatalf("target rows = %+v, want none", rows)
	}
}

func TestDispatcherTruncatesRedirectBodyTo200Runes(t *testing.T) {
	shop := open(t)
	position := createPosition(t, shop, "大工")
	a, _ := hireStaff(t, shop, "小李", "002", "li01", shop.Role("发型师"), &position)
	b, bToken := hireStaff(t, shop, "小王", "003", "wang01", shop.Role("发型师"), &position)
	now := at("2026-11-27", 10, 0)
	clockAt(t, shop, bToken, now.Add(-time.Hour))
	subject := uniqueSubject(storeai.SubjectCouponRedemption)
	body := strings.Repeat("字", 200)
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: a, Tier: "now", Subject: subject, Body: body})
	runOnce(t, shop, now, noRun)
	if rows := outboxRows(t, shop, a); len(rows) != 1 || rows[0].Body != body {
		t.Fatalf("original rows = %+v, want the full 200-rune body unchanged", rows)
	}
	rows := outboxRows(t, shop, b)
	if len(rows) != 1 || !strings.HasPrefix(rows[0].Body, "替小李收：") {
		t.Fatalf("redirected rows = %+v, want the prefixed copy", rows)
	}
	if got := utf8.RuneCountInString(rows[0].Body); got != 200 {
		t.Fatalf("redirected body has %d runes, want 200: %q", got, rows[0].Body)
	}
}

func TestDispatcherSecondRoundDoesNotRedirectTheCopy(t *testing.T) {
	shop := open(t)
	position := createPosition(t, shop, "大工")
	a, _ := hireStaff(t, shop, "小李", "002", "li01", shop.Role("发型师"), &position)
	b, bToken := hireStaff(t, shop, "小王", "003", "wang01", shop.Role("发型师"), &position)
	now := at("2026-11-27", 10, 0)
	clockAt(t, shop, bToken, now.Add(-time.Hour))
	subject := uniqueSubject(storeai.SubjectCouponRedemption)
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: a, Tier: "now", Subject: subject, Body: "第一轮"})
	runOnce(t, shop, now, noRun)
	if rows := outboxRows(t, shop, a); len(rows) != 1 {
		t.Fatalf("original rows after first round = %+v", rows)
	}
	if rows := outboxRows(t, shop, b); len(rows) != 1 {
		t.Fatalf("copy rows after first round = %+v", rows)
	}
	runOnce(t, shop, now.Add(time.Minute), noRun)
	if rows := outboxRows(t, shop, a); len(rows) != 1 {
		t.Fatalf("original rows after second round = %+v", rows)
	}
	if rows := outboxRows(t, shop, b); len(rows) != 1 {
		t.Fatalf("copy rows after second round = %+v, want no copy of the copy", rows)
	}
}

func TestDispatcherUsesPreviousBusinessDayPunchesAfterMidnight(t *testing.T) {
	shop := open(t)
	position := createPosition(t, shop, "大工")
	a, aToken := hireStaff(t, shop, "小李", "002", "li01", shop.Role("发型师"), &position)
	b, bToken := hireStaff(t, shop, "小王", "003", "wang01", shop.Role("发型师"), &position)
	shop.SetNow(at("2026-11-20", 12, 0))
	shop.Call(t, shop.Owner, "change_setting", map[string]any{
		"key": "business_day_end", "value": "02:00", "effective_from": "2026-11-21",
	}, 200)
	clockAt(t, shop, aToken, at("2026-11-26", 21, 0))
	clockAt(t, shop, aToken, at("2026-11-26", 23, 0))
	clockAt(t, shop, bToken, at("2026-11-26", 22, 0))
	now := at("2026-11-27", 1, 0)
	subject := uniqueSubject(storeai.SubjectCouponRedemption)
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: a, Tier: "now", Subject: subject, Body: "凌晨的事"})
	runOnce(t, shop, now, noRun)
	if rows := outboxRows(t, shop, a); len(rows) != 1 || rows[0].Status != "sent" {
		t.Fatalf("original rows = %+v, want one sent", rows)
	}
	rows := outboxRows(t, shop, b)
	if len(rows) != 1 || rows[0].Status != "sent" || rows[0].Body != "替小李收：凌晨的事" {
		t.Fatalf("copy rows = %+v, want one copy: at 01:00 the business day is 11-26 and 小王 is on duty by its punch", rows)
	}
}

func TestDispatcherWaitsForSubjectLockAndSkipsWithdrawnReminder(t *testing.T) {
	shop := open(t)
	position := createPosition(t, shop, "大工")
	a, _ := hireStaff(t, shop, "小李", "002", "li01", shop.Role("发型师"), &position)
	b, bToken := hireStaff(t, shop, "小王", "003", "wang01", shop.Role("发型师"), &position)
	now := at("2026-11-27", 10, 0)
	clockAt(t, shop, bToken, now.Add(-time.Hour))
	subject := uniqueSubject(storeai.SubjectCouponRedemption)
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: a, Tier: "now", Subject: subject, Body: "马上撤回"})
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	if err := storeai.WithdrawReminders(context.Background(), dbgen.New(tx), now, shop.Res.StoreID, subject); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runOnce(t, shop, now, noRun)
	}()
	dbtest.WaitForLockWait(t, shop.Pool)
	dbtest.Commit(t, tx)
	<-done
	if rows := outboxRows(t, shop, b); len(rows) != 0 {
		t.Fatalf("target rows = %+v, want no copy of a reminder withdrawn while the dispatcher waited", rows)
	}
	if rows := outboxRows(t, shop, a); len(rows) != 1 || rows[0].Status != "withdrawn" {
		t.Fatalf("original rows = %+v, want one withdrawn", rows)
	}
}
