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

type redirectPair struct {
	shop           *optest.Shop
	pos            uuid.UUID
	a, b           uuid.UUID
	aToken, bToken string
	now            time.Time
	subject        storeai.Subject
}

func newRedirectPair(t *testing.T, clockB bool) redirectPair {
	t.Helper()
	shop := open(t)
	pos := createPosition(t, shop, "大工")
	a, aToken := hireStaff(t, shop, "小李", "002", "li01", shop.Role("发型师"), &pos)
	b, bToken := hireStaff(t, shop, "小王", "003", "wang01", shop.Role("发型师"), &pos)
	now := at("2026-11-27", 10, 0)
	if clockB {
		clockAt(t, shop, bToken, now.Add(-time.Hour))
	}
	return redirectPair{shop: shop, pos: pos, a: a, b: b, aToken: aToken, bToken: bToken, now: now, subject: uniqueSubject(storeai.SubjectCouponRedemption)}
}

func (p redirectPair) putNow(t *testing.T, recipient uuid.UUID, body string) {
	t.Helper()
	putReminder(t, p.shop, p.now, storeai.PutReminderInput{StoreID: p.shop.Res.StoreID, RecipientID: recipient, Tier: "now", Subject: p.subject, Body: body})
}

func TestDispatcherKeepsOnDutyRecipientOnly(t *testing.T) {
	p := newRedirectPair(t, true)
	clockAt(t, p.shop, p.aToken, p.now.Add(-2*time.Hour))
	p.putNow(t, p.a, "给小李")
	runOnce(t, p.shop, p.now, noRun)
	if rows := outboxRows(t, p.shop, p.a); len(rows) != 1 || rows[0].Status != "sent" || rows[0].Body != "给小李" {
		t.Fatalf("original rows = %+v, want one sent original", rows)
	}
	if rows := outboxRows(t, p.shop, p.b); len(rows) != 0 {
		t.Fatalf("on-duty colleague rows = %+v, want none", rows)
	}
}

func TestDispatcherRedirectsToOnDutySamePosition(t *testing.T) {
	p := newRedirectPair(t, true)
	p.putNow(t, p.a, "券快到期了")
	runOnce(t, p.shop, p.now, noRun)
	if original := outboxRows(t, p.shop, p.a); len(original) != 1 || original[0].Status != "sent" || original[0].Body != "券快到期了" {
		t.Fatalf("original rows = %+v, want one sent unchanged", original)
	}
	redirected := outboxRows(t, p.shop, p.b)
	if len(redirected) != 1 || redirected[0].Status != "sent" || redirected[0].Body != "替小李收：券快到期了" ||
		redirected[0].SubjectID != p.subject.ID || redirected[0].Tier != "now" || redirected[0].ParentID != nil {
		t.Fatalf("redirected rows = %+v, want one new now row", redirected)
	}
}

func TestDispatcherTreatsClockedOutRecipientAsOffDuty(t *testing.T) {
	p := newRedirectPair(t, false)
	clockAt(t, p.shop, p.aToken, p.now.Add(-2*time.Hour))
	clockAt(t, p.shop, p.aToken, p.now.Add(-time.Hour))
	clockAt(t, p.shop, p.bToken, p.now.Add(-30*time.Minute))
	p.putNow(t, p.a, "下班了也要收")
	runOnce(t, p.shop, p.now, noRun)
	if original := outboxRows(t, p.shop, p.a); len(original) != 1 || original[0].Status != "sent" || original[0].Body != "下班了也要收" {
		t.Fatalf("original rows = %+v, want one sent unchanged", original)
	}
	if redirected := outboxRows(t, p.shop, p.b); len(redirected) != 1 || redirected[0].Status != "sent" || redirected[0].Body != "替小李收：下班了也要收" {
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
	if redirected := outboxRows(t, shop, manager); len(redirected) != 1 || redirected[0].Status != "sent" || redirected[0].Body != "替小李收：没人同岗位" {
		t.Fatalf("manager rows = %+v, want one copy", redirected)
	}
}

func runRedirectWithSetting(t *testing.T, setting, body string) (redirectPair, uuid.UUID) {
	t.Helper()
	p := newRedirectPair(t, true)
	manager, managerToken := hireStaff(t, p.shop, "张店长", "004", "manager", p.shop.Role("店长"), nil)
	clockAt(t, p.shop, managerToken, p.now.Add(-time.Hour))
	setAIOffDutySetting(t, p.shop, p.now, setting)
	p.putNow(t, p.a, body)
	runOnce(t, p.shop, p.now, noRun)
	return p, manager
}

func TestDispatcherManagerSettingSkipsSamePosition(t *testing.T) {
	p, manager := runRedirectWithSetting(t, "manager", "只交店长")
	if rows := outboxRows(t, p.shop, p.a); len(rows) != 1 || rows[0].Status != "sent" {
		t.Fatalf("original rows = %+v, want one sent", rows)
	}
	if rows := outboxRows(t, p.shop, p.b); len(rows) != 0 {
		t.Fatalf("same-position rows = %+v, want none under manager setting", rows)
	}
	if redirected := outboxRows(t, p.shop, manager); len(redirected) != 1 || redirected[0].Status != "sent" || redirected[0].Body != "替小李收：只交店长" {
		t.Fatalf("manager rows = %+v, want one copy", redirected)
	}
}

func TestDispatcherOffSettingDoesNotRedirect(t *testing.T) {
	p, manager := runRedirectWithSetting(t, "off", "不改送")
	if rows := outboxRows(t, p.shop, p.a); len(rows) != 1 || rows[0].Status != "sent" || rows[0].Body != "不改送" {
		t.Fatalf("original rows = %+v, want one sent unchanged", rows)
	}
	if rows := outboxRows(t, p.shop, p.b); len(rows) != 0 {
		t.Fatalf("same-position rows = %+v, want none under off", rows)
	}
	if rows := outboxRows(t, p.shop, manager); len(rows) != 0 {
		t.Fatalf("manager rows = %+v, want none under off", rows)
	}
}

func TestDispatcherDoesNotFallBackToOffDutyOwner(t *testing.T) {
	shop := open(t)
	position := createPosition(t, shop, "大工")
	a, _ := hireStaff(t, shop, "小李", "002", "li01", shop.Role("发型师"), &position)
	now := at("2026-11-27", 10, 0)
	putReminder(t, shop, now, storeai.PutReminderInput{StoreID: shop.Res.StoreID, RecipientID: a, Tier: "now", Subject: uniqueSubject(storeai.SubjectCouponRedemption), Body: "不要打扰老板"})
	runOnce(t, shop, now, noRun)
	if rows := outboxRows(t, shop, a); len(rows) != 1 || rows[0].Status != "sent" {
		t.Fatalf("original rows = %+v, want one sent", rows)
	}
	if rows := outboxRows(t, shop, shop.Res.OwnerID); len(rows) != 0 {
		t.Fatalf("owner rows = %+v, want none; an off-duty owner is not a fallback", rows)
	}
}

func TestDispatcherSkipsTargetThatAlreadyHasQueuedNow(t *testing.T) {
	p := newRedirectPair(t, true)
	p.putNow(t, p.a, "给小李")
	p.putNow(t, p.b, "给小王自己")
	runOnce(t, p.shop, p.now, noRun)
	if rows := outboxRows(t, p.shop, p.b); len(rows) != 1 || rows[0].Status != "sent" || rows[0].Body != "给小王自己" {
		t.Fatalf("target rows = %+v, want only its own queued reminder", rows)
	}
}

func TestDispatcherRedirectCopyThreadsUnderTargetParent(t *testing.T) {
	p := newRedirectPair(t, true)
	parentID := insertOutbox(t, p.shop, p.b, "now", p.subject, "之前那条", "sent", nil, &p.now, nil, nil)
	p.putNow(t, p.a, "接话题")
	runOnce(t, p.shop, p.now, noRun)
	rows := outboxRows(t, p.shop, p.b)
	if len(rows) != 2 || rows[0].ID != parentID || rows[0].Status != "sent" {
		t.Fatalf("target rows = %+v, want the sent parent and one copy", rows)
	}
	if copy := rows[1]; copy.Status != "sent" || copy.ParentID == nil || *copy.ParentID != parentID || copy.Body != "替小李收：接话题" {
		t.Fatalf("copy = %+v, want it threaded under parent %s", copy, parentID)
	}
}

func TestDispatcherDeduplicatesSameTargetAndSubjectInOneRound(t *testing.T) {
	p := newRedirectPair(t, true)
	c, _ := hireStaff(t, p.shop, "小赵", "004", "zhao01", p.shop.Role("发型师"), &p.pos)
	p.putNow(t, p.a, "给小李")
	p.putNow(t, c, "给小赵")
	runOnce(t, p.shop, p.now, noRun)
	if rows := outboxRows(t, p.shop, p.b); len(rows) != 1 || rows[0].Status != "sent" || !strings.HasPrefix(rows[0].Body, "替") {
		t.Fatalf("target rows = %+v, want one copy for two off-duty originals", rows)
	}
}

func TestDispatcherDoesNotRedirectDailyWeeklyOrDigest(t *testing.T) {
	p := newRedirectPair(t, true)
	putReminder(t, p.shop, p.now, storeai.PutReminderInput{StoreID: p.shop.Res.StoreID, RecipientID: p.a, Tier: "daily", Subject: uniqueSubject(storeai.SubjectCouponRedemption), Body: "当日"})
	putReminder(t, p.shop, p.now, storeai.PutReminderInput{StoreID: p.shop.Res.StoreID, RecipientID: p.a, Tier: "weekly", Subject: uniqueSubject(storeai.SubjectCouponRedemption), Body: "每周"})
	insertOutbox(t, p.shop, p.a, "now", storeai.Subject{Kind: "digest", ID: uuid.New()}, "汇总", "queued", nil, nil, nil, nil)
	runOnce(t, p.shop, p.now, noRun)
	rows := outboxRows(t, p.shop, p.a)
	if len(rows) != 3 {
		t.Fatalf("original rows = %+v, want daily, weekly and digest untouched", rows)
	}
	for _, row := range rows {
		if row.SubjectKind != "digest" && row.Status != "queued" {
			t.Fatalf("row = %+v, want daily/weekly queued; redirect only applies to tier=now", row)
		}
	}
	if rows := outboxRows(t, p.shop, p.b); len(rows) != 0 {
		t.Fatalf("target rows = %+v, want none", rows)
	}
}

func TestDispatcherTruncatesRedirectBodyTo200Runes(t *testing.T) {
	p := newRedirectPair(t, true)
	body := strings.Repeat("字", 200)
	p.putNow(t, p.a, body)
	runOnce(t, p.shop, p.now, noRun)
	if rows := outboxRows(t, p.shop, p.a); len(rows) != 1 || rows[0].Body != body {
		t.Fatalf("original rows = %+v, want the full 200-rune body unchanged", rows)
	}
	rows := outboxRows(t, p.shop, p.b)
	if len(rows) != 1 || !strings.HasPrefix(rows[0].Body, "替小李收：") {
		t.Fatalf("redirected rows = %+v, want the prefixed copy", rows)
	}
	if got := utf8.RuneCountInString(rows[0].Body); got != 200 {
		t.Fatalf("redirected body has %d runes, want 200: %q", got, rows[0].Body)
	}
}

func TestDispatcherSecondRoundDoesNotRedirectTheCopy(t *testing.T) {
	p := newRedirectPair(t, true)
	p.putNow(t, p.a, "第一轮")
	runOnce(t, p.shop, p.now, noRun)
	if len(outboxRows(t, p.shop, p.a)) != 1 || len(outboxRows(t, p.shop, p.b)) != 1 {
		t.Fatalf("rows after first round = a:%+v b:%+v", outboxRows(t, p.shop, p.a), outboxRows(t, p.shop, p.b))
	}
	runOnce(t, p.shop, p.now.Add(time.Minute), noRun)
	if len(outboxRows(t, p.shop, p.a)) != 1 || len(outboxRows(t, p.shop, p.b)) != 1 {
		t.Fatalf("rows after second round = a:%+v b:%+v, want no copy of the copy", outboxRows(t, p.shop, p.a), outboxRows(t, p.shop, p.b))
	}
}

func TestDispatcherUsesPreviousBusinessDayPunchesAfterMidnight(t *testing.T) {
	p := newRedirectPair(t, false)
	p.shop.SetNow(at("2026-11-20", 12, 0))
	p.shop.Call(t, p.shop.Owner, "change_setting", map[string]any{
		"key": "business_day_end", "value": "02:00", "effective_from": "2026-11-21",
	}, 200)
	clockAt(t, p.shop, p.aToken, at("2026-11-26", 21, 0))
	clockAt(t, p.shop, p.aToken, at("2026-11-26", 23, 0))
	clockAt(t, p.shop, p.bToken, at("2026-11-26", 22, 0))
	p.now = at("2026-11-27", 1, 0)
	p.putNow(t, p.a, "凌晨的事")
	runOnce(t, p.shop, p.now, noRun)
	if rows := outboxRows(t, p.shop, p.a); len(rows) != 1 || rows[0].Status != "sent" {
		t.Fatalf("original rows = %+v, want one sent", rows)
	}
	if rows := outboxRows(t, p.shop, p.b); len(rows) != 1 || rows[0].Status != "sent" || rows[0].Body != "替小李收：凌晨的事" {
		t.Fatalf("copy rows = %+v, want one copy: at 01:00 the business day is 11-26 and 小王 is on duty by its punch", rows)
	}
}

func TestDispatcherWaitsForSubjectLockAndSkipsWithdrawnReminder(t *testing.T) {
	p := newRedirectPair(t, true)
	p.putNow(t, p.a, "马上撤回")
	tx := dbtest.AppTx(t, p.shop.Pool, p.shop.Res.TenantID)
	if err := storeai.WithdrawReminders(context.Background(), dbgen.New(tx), p.now, p.shop.Res.StoreID, p.subject); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runOnce(t, p.shop, p.now, noRun)
	}()
	dbtest.WaitForLockWait(t, p.shop.Pool)
	dbtest.Commit(t, tx)
	<-done
	if rows := outboxRows(t, p.shop, p.b); len(rows) != 0 {
		t.Fatalf("target rows = %+v, want no copy of a reminder withdrawn while the dispatcher waited", rows)
	}
	if rows := outboxRows(t, p.shop, p.a); len(rows) != 1 || rows[0].Status != "withdrawn" {
		t.Fatalf("original rows = %+v, want one withdrawn", rows)
	}
}
