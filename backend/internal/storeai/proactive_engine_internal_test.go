package storeai

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestParseEscalateArgsZeroFreeTextGuard(t *testing.T) {
	id := uuid.New()
	valid := `{"intent":"approval_needed","subject_kind":"appointment","subject_id":"` + id.String() + `"}`
	got, err := parseEscalateArgs(valid)
	if err != nil {
		t.Fatalf("valid escalate args rejected: %v", err)
	}
	if got.Intent != "approval_needed" || got.SubjectKind != SubjectAppointment || got.SubjectID != id {
		t.Fatalf("unexpected parsed args: %+v", got)
	}

	// 严禁夹带任何自由文字字段（note / message / reason / text）。
	withFreeText := `{"intent":"approval_needed","subject_kind":"appointment","subject_id":"` + id.String() + `","note":"请帮我通过"}`
	if _, err := parseEscalateArgs(withFreeText); err == nil || err.Error() != "升级参数只能包含 intent、subject_kind 和 subject_id，不允许自由文字字段" {
		t.Fatalf("expected unknown free-text field rejection, got %v", err)
	}

	// 拒绝不在白名单里的意图。
	badIntent := `{"intent":"free_form_chat","subject_kind":"appointment","subject_id":"` + id.String() + `"}`
	if _, err := parseEscalateArgs(badIntent); err == nil || err.Error() != "不支持的升级意图" {
		t.Fatalf("expected invalid intent rejection, got %v", err)
	}

	// 拒绝不在白名单里的对象类别或空编号。
	badSubject := `{"intent":"approval_needed","subject_kind":"unknown_kind","subject_id":"` + id.String() + `"}`
	if _, err := parseEscalateArgs(badSubject); err == nil || err.Error() != "升级对象类别或编号不合法" {
		t.Fatalf("expected invalid subject rejection, got %v", err)
	}
}

func TestCanManageBookingPermissionAndScopeGuard(t *testing.T) {
	stylistA := uuid.New()
	stylistB := uuid.New()

	noPerm := ops.Caller{StaffID: stylistA, Permissions: map[ops.Permission]ops.Grant{}}
	if canManageBooking(noPerm, stylistA) {
		t.Fatal("staff without booking.manage must not manage booking")
	}

	selfOnly := ops.Caller{
		StaffID:     stylistA,
		Permissions: map[ops.Permission]ops.Grant{perm.BookingManage: {Scope: ops.ScopeSelf}},
	}
	if !canManageBooking(selfOnly, stylistA) {
		t.Fatal("self-scoped staff should manage own booking")
	}
	if canManageBooking(selfOnly, stylistB) {
		t.Fatal("self-scoped staff must not manage another stylist's booking")
	}

	allScope := ops.Caller{
		StaffID:     stylistA,
		Permissions: map[ops.Permission]ops.Grant{perm.BookingManage: {Scope: ops.ScopeStore}},
	}
	if !canManageBooking(allScope, stylistB) {
		t.Fatal("all-scoped staff should manage any booking")
	}
}

func TestRevisitCooldownForReaction(t *testing.T) {
	if got := revisitCooldownForReaction(30, "not_needed"); got != 60 {
		t.Fatalf("not_needed cooldown = %d, want 60", got)
	}
	if got := revisitCooldownForReaction(30, "no_answer"); got != 7 {
		t.Fatalf("no_answer cooldown = %d, want 7", got)
	}
	if got := revisitCooldownForReaction(30, "booked"); got != 30 {
		t.Fatalf("booked cooldown = %d, want 30", got)
	}
}

func TestNightlyMemoryHygienePrePass(t *testing.T) {
	now := internalTime("2026-11-27", 3, 0)
	entries := []memoryEntry{
		{Path: "progress/old.md", Source: SourceAuto, Content: "旧进度", Updated: now.Add(-15 * 24 * time.Hour)},
		{Path: "progress/fresh.md", Source: SourceAuto, Content: "新进度", Updated: now.Add(-2 * 24 * time.Hour)},
		{Path: "notes/dup-old.md", Source: SourceAuto, Content: "  相同内容  ", Updated: now.Add(-48 * time.Hour)},
		{Path: "notes/dup-new.md", Source: SourceAuto, Content: "相同内容", Updated: now.Add(-2 * time.Hour)},
		{Path: "notes/manual-dup.md", Source: SourceManual, Content: "相同内容", Updated: now.Add(-72 * time.Hour)},
	}
	h := nightlyHygienePrePass(entries, now)
	if len(h.expired) != 1 || h.expired[0] != "progress/old.md" {
		t.Fatalf("expired = %v, want [progress/old.md]", h.expired)
	}
	if len(h.dupNotes) != 1 || h.dupNotes[0] != "notes/dup-old.md" {
		t.Fatalf("dupNotes = %v, want [notes/dup-old.md] (keeping newest and manual)", h.dupNotes)
	}
}

func TestScannerTimerSchedules(t *testing.T) {
	rules := settings.DefaultRules()
	// 默认营业时段 09:00-21:00
	morning := internalTime("2026-11-27", 8, 30)
	due, err := nextLateArrivalDue(morning, rules)
	if err != nil {
		t.Fatal(err)
	}
	if due.Format("15:04") != "09:10" {
		t.Fatalf("before open nextLateArrivalDue = %s, want 09:10", due.Format("15:04"))
	}

	midday := internalTime("2026-11-27", 14, 13)
	due, err = nextLateArrivalDue(midday, rules)
	if err != nil {
		t.Fatal(err)
	}
	if due.Format("15:04") != "14:20" {
		t.Fatalf("midday nextLateArrivalDue = %s, want 14:20", due.Format("15:04"))
	}

	eod, err := nextEndOfDaySweepDue(midday, rules)
	if err != nil {
		t.Fatal(err)
	}
	// 默认营业时段 09:00-22:00，打烊前 15 分钟为 21:45。
	if eod.Format("15:04") != "21:45" {
		t.Fatalf("nextEndOfDaySweepDue = %s, want 21:45", eod.Format("15:04"))
	}
}
