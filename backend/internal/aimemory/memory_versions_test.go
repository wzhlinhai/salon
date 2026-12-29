package aimemory_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

func TestManualChangesLeaveVersionsWithTheActorNewestFirst(t *testing.T) {
	shop := open(t)
	shop.SetNow(at("2026-11-27", 10, 0))
	memoryAdmin(t, shop, shop.Owner, "set_ai_instructions", map[string]any{"scope": "store", "content": "规矩一"}, 200)
	shop.SetNow(at("2026-11-27", 11, 0))
	memoryAdmin(t, shop, shop.Owner, "set_ai_instructions", map[string]any{"scope": "store", "content": "规矩二"}, 200)
	shop.SetNow(at("2026-11-27", 12, 0))
	memoryAdmin(t, shop, shop.Owner, "set_ai_instructions", map[string]any{"scope": "store", "content": ""}, 200)

	versions := memoryVersions(t, shop, shop.Owner, "store", "instructions.md")
	if len(versions) != 2 || versions[0]["action"] != "delete" || versions[1]["action"] != "overwrite" {
		t.Fatalf("versions = %v, want delete then overwrite (newest first)", versions)
	}
	if memoryVersionContent(t, shop, shop.Owner, "store", versions[0]) != "规矩二" || memoryVersionContent(t, shop, shop.Owner, "store", versions[1]) != "规矩一" {
		t.Fatalf("versions = %v", versions)
	}
	for _, v := range versions {
		if v["origin"] != "manual" || v["actor_id"] != shop.Res.OwnerID.String() || v["actor_name"] == "" || v["event_id"] != nil || v["file_source"] != "manual" {
			t.Fatalf("version = %v", v)
		}
	}
	if got := versions[0]["created_at"].(string); !strings.HasPrefix(got, "2026-11-27T12:00:00") {
		t.Fatalf("created_at = %s", got)
	}

	note := map[string]any{"scope": "store", "path": "notes/x.md", "kind": "preference", "durable": true}
	note["content"] = "第一版"
	memoryAdmin(t, shop, shop.Owner, "write_ai_memory_note", note, 200)
	note["content"] = "第二版"
	memoryAdmin(t, shop, shop.Owner, "write_ai_memory_note", note, 200)
	memoryAdmin(t, shop, shop.Owner, "delete_ai_memory_file", map[string]any{"scope": "store", "path": "notes/x.md"}, 200)
	versions = memoryVersions(t, shop, shop.Owner, "store", "notes/x.md")
	if len(versions) != 2 {
		t.Fatalf("note versions = %v", versions)
	}
	if got := memoryVersionContent(t, shop, shop.Owner, "store", versionWith(t, versions, "overwrite")); got != "第一版" {
		t.Fatalf("overwrite content = %q", got)
	}
	if got := memoryVersionContent(t, shop, shop.Owner, "store", versionWith(t, versions, "delete")); got != "第二版" {
		t.Fatalf("delete content = %q", got)
	}
}

func TestRestoreBringsBackOldContentAndLeavesAVersion(t *testing.T) {
	shop := open(t)
	store := storeInbox(t, shop)
	shop.SetNow(at("2026-11-27", 10, 0))
	note := map[string]any{"scope": "store", "path": "notes/x.md", "kind": "correction", "durable": false}
	note["content"] = "旧内容"
	memoryAdmin(t, shop, shop.Owner, "write_ai_memory_note", note, 200)
	note["content"] = "新内容"
	memoryAdmin(t, shop, shop.Owner, "write_ai_memory_note", note, 200)
	old := memoryVersions(t, shop, shop.Owner, "store", "notes/x.md")[0]

	shop.SetNow(at("2026-11-27", 11, 0))
	r := memoryAdmin(t, shop, shop.Owner, "restore_ai_memory_version", map[string]any{"scope": "store", "id": old["id"]}, 200)
	if r.Body["content"] != "旧内容" || r.Body["kind"] != "correction" || r.Body["source"] != "manual" || r.Body["durable"] != false {
		t.Fatalf("restore result = %v", r.Body)
	}
	if got := readMemory(t, shop, store.ID, "notes/x.md"); got != "旧内容" {
		t.Fatalf("file = %q", got)
	}
	if got := readMemory(t, shop, store.ID, "index.md"); !strings.Contains(got, "notes/x.md [correction] — 旧内容") {
		t.Fatalf("index.md = %q", got)
	}
	versions := memoryVersions(t, shop, shop.Owner, "store", "notes/x.md")
	if len(versions) != 2 {
		t.Fatalf("versions = %v, want one more for the restore", versions)
	}
	restore := versions[0]
	if restore["action"] != "restore" || restore["origin"] != "manual" || restore["actor_id"] != shop.Res.OwnerID.String() || memoryVersionContent(t, shop, shop.Owner, "store", restore) != "新内容" {
		t.Fatalf("restore version = %v", restore)
	}
}

func TestRestoreBringsBackADeletedFile(t *testing.T) {
	shop := open(t)
	store := storeInbox(t, shop)
	memoryAdmin(t, shop, shop.Owner, "write_ai_memory_note", map[string]any{"scope": "store", "path": "notes/gone.md", "kind": "preference", "durable": true, "content": "会被删的做法"}, 200)
	memoryAdmin(t, shop, shop.Owner, "delete_ai_memory_file", map[string]any{"scope": "store", "path": "notes/gone.md"}, 200)

	deleted := memoryAdmin(t, shop, shop.Owner, "list_deleted_ai_memory_files", map[string]any{"scope": "store"}, 200).Body["files"].([]any)
	if len(deleted) != 1 || deleted[0].(map[string]any)["path"] != "notes/gone.md" || deleted[0].(map[string]any)["last_action"] != "delete" {
		t.Fatalf("deleted files = %v", deleted)
	}
	if got := deleted[0].(map[string]any)["title"]; got != "会被删的做法" {
		t.Fatalf("deleted title = %v", got)
	}
	version := memoryVersions(t, shop, shop.Owner, "store", "notes/gone.md")[0]
	memoryAdmin(t, shop, shop.Owner, "restore_ai_memory_version", map[string]any{"scope": "store", "id": version["id"]}, 200)

	if got := readMemory(t, shop, store.ID, "notes/gone.md"); got != "会被删的做法" {
		t.Fatalf("file = %q", got)
	}
	file, _ := memoryFile(t, shop, store.ID, "notes/gone.md")
	if file.Kind != aimemory.KindPreference || file.Source != aimemory.SourceManual || !file.Durable {
		t.Fatalf("restored file = %+v", file)
	}
	if again := memoryAdmin(t, shop, shop.Owner, "list_deleted_ai_memory_files", map[string]any{"scope": "store"}, 200).Body["files"].([]any); len(again) != 0 {
		t.Fatalf("a restored file is still listed as deleted: %v", again)
	}
	versions := memoryVersions(t, shop, shop.Owner, "store", "notes/gone.md")
	if len(versions) != 2 {
		t.Fatalf("versions = %v, want the delete and the restore", versions)
	}
	restore := versionWith(t, versions, "restore")
	if restore["existed"] != false || restore["origin"] != "manual" || restore["actor_id"] != shop.Res.OwnerID.String() || restore["bytes"] != float64(0) || restore["kind"] != "preference" {
		t.Fatalf("restore version = %v", restore)
	}
	if versionWith(t, versions, "delete")["existed"] != true {
		t.Fatalf("delete version = %v", versions)
	}
	// 这一版之前文件不存在，不能恢复成它。
	r := memoryAdmin(t, shop, shop.Owner, "restore_ai_memory_version", map[string]any{"scope": "store", "id": restore["id"]}, 409)
	if !strings.Contains(r.Detail(), "这一版之前文件还不存在，不能恢复成它；选更早的版本") {
		t.Fatalf("detail = %s", r.Detail())
	}
	if got := readMemory(t, shop, store.ID, "notes/gone.md"); got != "会被删的做法" {
		t.Fatalf("a rejected restore changed the file to %q", got)
	}
}

func TestOverwriteWithIdenticalContentLeavesNoVersion(t *testing.T) {
	shop := open(t)
	note := map[string]any{"scope": "store", "path": "notes/same.md", "kind": "practice", "durable": true, "content": "不变的做法"}
	memoryAdmin(t, shop, shop.Owner, "write_ai_memory_note", note, 200)
	memoryAdmin(t, shop, shop.Owner, "write_ai_memory_note", note, 200)
	if got := memoryVersions(t, shop, shop.Owner, "store", "notes/same.md"); len(got) != 0 {
		t.Fatalf("versions = %v, an unchanged save must not add one", got)
	}
	note["durable"] = false
	memoryAdmin(t, shop, shop.Owner, "write_ai_memory_note", note, 200)
	if got := memoryVersions(t, shop, shop.Owner, "store", "notes/same.md"); len(got) != 1 {
		t.Fatalf("versions = %v, changing durable is a change", got)
	}
}

func TestRestoreRejectsOldContentWithAPhoneNumber(t *testing.T) {
	shop := open(t)
	store := storeInbox(t, shop)
	// 规则收紧之前写进去的内容：直接用 WriteMemory 绕过手机号检查。
	writeMemory(t, shop, store.ID, "notes/old.md", "老板电话 "+testPhone)
	writeMemory(t, shop, store.ID, "notes/old.md", "干净的内容")
	version := memoryVersions(t, shop, shop.Owner, "store", "notes/old.md")[0]
	r := memoryAdmin(t, shop, shop.Owner, "restore_ai_memory_version", map[string]any{"scope": "store", "id": version["id"]}, 409)
	if !strings.Contains(r.Detail(), "记忆里不写手机号，存顾客编号") {
		t.Fatalf("detail = %s", r.Detail())
	}
	if got := readMemory(t, shop, store.ID, "notes/old.md"); got != "干净的内容" {
		t.Fatalf("a rejected restore changed the file to %q", got)
	}
}

func TestClearingInstructionsWaitsForTheInboxLock(t *testing.T) {
	shop := open(t)
	memoryAdmin(t, shop, shop.Owner, "set_ai_instructions", map[string]any{"scope": "store", "content": "规矩"}, 200)
	store := storeInbox(t, shop)
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	dbtest.Exec(t, tx, `SELECT id FROM ai_inboxes WHERE id = $1 FOR NO KEY UPDATE`, store.ID)
	done := make(chan int, 1)
	go func() {
		done <- shop.Call(t, shop.Owner, "set_ai_instructions", map[string]any{"scope": "store", "content": ""}, 0).Status
	}()
	dbtest.WaitForLockWait(t, shop.Pool)
	select {
	case status := <-done:
		t.Fatalf("clearing finished (%d) while another transaction held the inbox lock", status)
	default:
	}
	dbtest.Commit(t, tx)
	if status := <-done; status != 200 {
		t.Fatalf("clearing status = %d", status)
	}
	got := memoryVersions(t, shop, shop.Owner, "store", "instructions.md")
	if len(got) != 1 || got[0]["action"] != "delete" || got[0]["origin"] != "manual" || got[0]["actor_id"] != shop.Res.OwnerID.String() {
		t.Fatalf("versions = %v, clearing must leave a manual delete version with the actor", got)
	}
}

func TestRestoreStopsAtTheFileLimit(t *testing.T) {
	shop := open(t)
	store := storeInbox(t, shop)
	memoryAdmin(t, shop, shop.Owner, "write_ai_memory_note", map[string]any{"scope": "store", "path": "notes/gone.md", "kind": "preference", "durable": true, "content": "旧"}, 200)
	memoryAdmin(t, shop, shop.Owner, "delete_ai_memory_file", map[string]any{"scope": "store", "path": "notes/gone.md"}, 200)
	for i := range aimemory.MaxMemoryFiles {
		if err := writeMemoryMeta(shop, store.ID, fmt.Sprintf("notes/n%03d.md", i), "x", testMeta("notes/x.md"), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	version := memoryVersions(t, shop, shop.Owner, "store", "notes/gone.md")[0]
	r := memoryAdmin(t, shop, shop.Owner, "restore_ai_memory_version", map[string]any{"scope": "store", "id": version["id"]}, 409)
	if !strings.Contains(r.Detail(), "记忆文件已有 200 个") {
		t.Fatalf("detail = %s", r.Detail())
	}
}

func TestMemoryVersionsFollowTheMemoryScopeRules(t *testing.T) {
	shop := open(t)
	staffID, stylist := shop.Hire("测试发型师", "002", "stylist01", shop.Role("发型师"))
	note := map[string]any{"scope": "me", "path": "notes/mine.md", "kind": "preference", "durable": true}
	note["content"] = "员工的旧偏好"
	memoryAdmin(t, shop, stylist, "write_ai_memory_note", note, 200)
	note["content"] = "员工的新偏好"
	memoryAdmin(t, shop, stylist, "write_ai_memory_note", note, 200)
	mine := memoryVersions(t, shop, stylist, "me", "notes/mine.md")
	if len(mine) != 1 {
		t.Fatalf("own versions = %v", mine)
	}
	id := mine[0]["id"]
	memoryAdmin(t, shop, shop.Owner, "write_ai_memory_note", map[string]any{"scope": "store", "path": "notes/shop.md", "kind": "practice", "durable": true, "content": "门店旧"}, 200)
	memoryAdmin(t, shop, shop.Owner, "delete_ai_memory_file", map[string]any{"scope": "store", "path": "notes/shop.md"}, 200)
	shopVersion := memoryVersions(t, shop, shop.Owner, "store", "notes/shop.md")[0]

	// 老板在任何范围都看不到员工的版本，也恢复不了：编号一律 404。
	for _, scope := range []string{"store", "me"} {
		if got := memoryVersions(t, shop, shop.Owner, scope, "notes/mine.md"); len(got) != 0 {
			t.Fatalf("owner lists %s versions of the employee's file: %v", scope, got)
		}
		for _, op := range []string{"get_ai_memory_version", "restore_ai_memory_version"} {
			r := memoryAdmin(t, shop, shop.Owner, op, map[string]any{"scope": scope, "id": id}, 404)
			if !strings.Contains(r.Detail(), ops.ErrNotFound.Error()) {
				t.Fatalf("%s %s detail = %s", op, scope, r.Detail())
			}
		}
	}
	if got := memoryAdmin(t, shop, shop.Owner, "list_deleted_ai_memory_files", map[string]any{"scope": "me"}, 200).Body["files"].([]any); len(got) != 0 {
		t.Fatalf("owner's own deleted files = %v", got)
	}
	// 员工要门店范围被拒绝，也读不到门店的版本。
	for op, args := range map[string]map[string]any{
		"list_ai_memory_versions":      {"scope": "store", "path": "notes/shop.md"},
		"get_ai_memory_version":        {"scope": "store", "id": shopVersion["id"]},
		"list_deleted_ai_memory_files": {"scope": "store"},
		"restore_ai_memory_version":    {"scope": "store", "id": shopVersion["id"]},
	} {
		r := memoryAdmin(t, shop, stylist, op, args, 403)
		if !strings.Contains(r.Detail(), ops.ErrForbidden.Error()) {
			t.Fatalf("%s as a stylist: %s", op, r.Detail())
		}
	}
	// 员工拿门店版本的编号到自己的范围里也是 404。
	if r := memoryAdmin(t, shop, stylist, "get_ai_memory_version", map[string]any{"scope": "me", "id": shopVersion["id"]}, 404); !strings.Contains(r.Detail(), ops.ErrNotFound.Error()) {
		t.Fatalf("detail = %s", r.Detail())
	}
	if got := readMemory(t, shop, staffInbox(t, shop, staffID).ID, "notes/mine.md"); got != "员工的新偏好" {
		t.Fatalf("the employee's file = %q", got)
	}
	if got := readMemory(t, shop, storeInbox(t, shop).ID, "notes/shop.md"); got != "" {
		t.Fatalf("a rejected restore brought the store file back: %q", got)
	}
}

func TestMemoryVersionsStayInTheirOwnTenant(t *testing.T) {
	shop := open(t)
	memoryAdmin(t, shop, shop.Owner, "set_ai_instructions", map[string]any{"scope": "store", "content": "A 店规矩一"}, 200)
	memoryAdmin(t, shop, shop.Owner, "set_ai_instructions", map[string]any{"scope": "store", "content": "A 店规矩二"}, 200)
	version := memoryVersions(t, shop, shop.Owner, "store", "instructions.md")[0]
	res, err := staff.Bootstrap(context.Background(), shop.Pool, staff.BootstrapInput{
		TenantName: "第二家", StoreName: "第二家", OwnerName: "李老板", OwnerNumber: "001", OwnerAccount: "other", OwnerPassword: "other-password",
	})
	if err != nil {
		t.Fatal(err)
	}
	// 行级安全：第二家的租户上下文直接查版本表，一行也看不到 A 店的。
	if mine := dbtest.Count(t, shop.Pool, shop.Res.TenantID, "ai_memory_versions", ""); mine == 0 {
		t.Fatalf("tenant A sees %d of its own version rows", mine)
	}
	if visible := dbtest.Count(t, shop.Pool, res.TenantID, "ai_memory_versions", ""); visible != 0 {
		t.Fatalf("tenant B sees %d version rows directly", visible)
	}
	_, other := shop.Login(t, "other", "other-password")
	memoryAdmin(t, shop, other, "set_ai_instructions", map[string]any{"scope": "store", "content": "B 店规矩一"}, 200)
	if got := memoryVersions(t, shop, other, "store", "instructions.md"); len(got) != 0 {
		t.Fatalf("tenant B sees tenant A's versions: %v", got)
	}
	memoryAdmin(t, shop, other, "set_ai_instructions", map[string]any{"scope": "store", "content": "B 店规矩二"}, 200)
	if got := memoryVersions(t, shop, other, "store", "instructions.md"); len(got) != 1 {
		t.Fatalf("tenant B versions = %v", got)
	}
	for _, op := range []string{"get_ai_memory_version", "restore_ai_memory_version"} {
		memoryAdmin(t, shop, other, op, map[string]any{"scope": "store", "id": version["id"]}, 404)
	}
	if got := readMemory(t, shop, storeInbox(t, shop).ID, "instructions.md"); got != "A 店规矩二" {
		t.Fatalf("tenant A instructions = %q", got)
	}
}

func TestMemoryVersionOperationsRejectBadPathsCustomersAndAI(t *testing.T) {
	shop := open(t)
	r := memoryAdmin(t, shop, shop.Owner, "list_ai_memory_versions", map[string]any{"scope": "store", "path": "../x.md"}, 409)
	if !strings.Contains(r.Detail(), "路径只能是 instructions.md、core.md、index.md、reported.md") {
		t.Fatalf("detail = %s", r.Detail())
	}
	// 没有收件箱时：列表为空，取和恢复是 404，不建收件箱。
	if got := memoryVersions(t, shop, shop.Owner, "me", "notes/x.md"); len(got) != 0 {
		t.Fatalf("versions = %v", got)
	}
	memoryAdmin(t, shop, shop.Owner, "restore_ai_memory_version", map[string]any{"scope": "me", "id": "00000000-0000-4000-8000-000000000001"}, 404)

	caller := shop.MustCaller(shop.Owner)
	for op, args := range map[string]map[string]any{
		"list_ai_memory_versions":      {"scope": "store", "path": "notes/a.md"},
		"get_ai_memory_version":        {"scope": "store", "id": "00000000-0000-4000-8000-000000000001"},
		"list_deleted_ai_memory_files": {"scope": "store"},
		"restore_ai_memory_version":    {"scope": "store", "id": "00000000-0000-4000-8000-000000000001"},
	} {
		if r := shop.AI(t, caller, op, args); r.Status != 404 || !strings.Contains(r.Detail(), ops.ErrUnknownOperation.Error()) {
			t.Fatalf("%s through AI: %d %s", op, r.Status, r.Detail())
		}
	}
}

func TestMemoryVersionsCannotBeChangedByTheApp(t *testing.T) {
	shop := open(t)
	memoryAdmin(t, shop, shop.Owner, "set_ai_instructions", map[string]any{"scope": "store", "content": "规矩一"}, 200)
	memoryAdmin(t, shop, shop.Owner, "set_ai_instructions", map[string]any{"scope": "store", "content": "规矩二"}, 200)
	for _, sql := range []string{
		`UPDATE ai_memory_versions SET content = '改过'`,
		`DELETE FROM ai_memory_versions`,
		`TRUNCATE ai_memory_versions`,
	} {
		expectTenantSQLError(t, shop, "42501", sql)
	}
	if got := memoryVersions(t, shop, shop.Owner, "store", "instructions.md"); len(got) != 1 {
		t.Fatalf("versions = %v", got)
	}
}
