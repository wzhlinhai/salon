package storeai_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/staff"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// memoryVersions 是 token 对应的人在 scope 范围里看到的一个文件的版本历史（新到旧）。
func memoryVersions(t *testing.T, shop *optest.Shop, token, scope, path string) []map[string]any {
	t.Helper()
	r := memoryAdmin(t, shop, token, "list_ai_memory_versions", map[string]any{"scope": scope, "path": path}, 200)
	var out []map[string]any
	for _, v := range r.Body["versions"].([]any) {
		out = append(out, v.(map[string]any))
	}
	return out
}

// memoryVersionContent 取一个版本记下的旧内容。
func memoryVersionContent(t *testing.T, shop *optest.Shop, token, scope string, version map[string]any) string {
	t.Helper()
	r := memoryAdmin(t, shop, token, "get_ai_memory_version", map[string]any{"scope": scope, "id": version["id"]}, 200)
	return r.Body["content"].(string)
}

// versionWith 在一个文件的版本历史里找动作为 action 的那一个（恰好一个）。
func versionWith(t *testing.T, versions []map[string]any, action string) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, v := range versions {
		if v["action"] == action {
			found = append(found, v)
		}
	}
	if len(found) != 1 {
		t.Fatalf("versions with action %s = %d in %v", action, len(found), versions)
	}
	return found[0]
}

func TestToolWritesAndDeletesLeaveVersionsWithTheRunEvent(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	runStoreWith(t, shop, now,
		toolTurn("memory_write", map[string]any{"path": "notes/a.md", "kind": "practice", "content": "旧做法"}),
		toolTurn("memory_write", map[string]any{"path": "notes/a.md", "kind": "practice", "content": "新做法"}),
		toolTurn("memory_delete", map[string]any{"path": "notes/a.md"}),
		finishTurn())

	versions := memoryVersions(t, shop, shop.Owner, "store", "notes/a.md")
	if len(versions) != 2 {
		t.Fatalf("versions = %v, want the overwrite and the delete (creating leaves none)", versions)
	}
	overwrite, deleted := versionWith(t, versions, "overwrite"), versionWith(t, versions, "delete")
	if got := memoryVersionContent(t, shop, shop.Owner, "store", overwrite); got != "旧做法" {
		t.Fatalf("overwrite version content = %q", got)
	}
	if got := memoryVersionContent(t, shop, shop.Owner, "store", deleted); got != "新做法" {
		t.Fatalf("delete version content = %q", got)
	}
	for _, v := range []map[string]any{overwrite, deleted} {
		if v["origin"] != "tool" || v["event_id"] == nil || v["actor_id"] != nil || v["kind"] != "practice" || v["file_source"] != "chat" {
			t.Fatalf("version = %v", v)
		}
	}
	if n := countRows(t, shop, `SELECT count(*) FROM ai_memory_versions v JOIN ai_inbox_events e ON e.id = v.event_id AND e.tenant_id = v.tenant_id`); n != 2 {
		t.Fatalf("versions pointing at a real event = %d", n)
	}
}

func TestIndexFileAndNewFilesLeaveNoVersion(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	store, _ := runStoreWith(t, shop, now,
		toolTurn("memory_write", map[string]any{"path": "notes/a.md", "kind": "practice", "content": "甲"}),
		toolTurn("memory_write", map[string]any{"path": "notes/b.md", "kind": "practice", "content": "乙"}),
		finishTurn())
	if got := readMemory(t, shop, store.ID, "index.md"); !strings.Contains(got, "notes/b.md") {
		t.Fatalf("index.md = %q", got)
	}
	if n := countRows(t, shop, `SELECT count(*) FROM ai_memory_versions`); n != 0 {
		t.Fatalf("versions = %d, want none: index.md is rewritten by the system and new files replace nothing", n)
	}
	if got := memoryVersions(t, shop, shop.Owner, "store", "index.md"); len(got) != 0 {
		t.Fatalf("index.md versions = %v", got)
	}
}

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

func TestAutoExtractionOverwriteLeavesAnAutoVersion(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, now, staffID, token := chatShop(t, model)
	inbox := staffInbox(t, shop, staffID)
	if err := writeMemoryMeta(shop, inbox.ID, "notes/cash.md", "收银旧做法", testMeta("notes/cash.md"), now); err != nil {
		t.Fatal(err)
	}
	mc := &memoryClassifier{extract: candidates(candidate("notes/cash.md", "practice", "收银新做法"))}
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "收银改成先扫码")

	if got := readMemory(t, shop, inbox.ID, "notes/cash.md"); got != "收银新做法" {
		t.Fatalf("cash.md = %q", got)
	}
	versions := memoryVersions(t, shop, token, "me", "notes/cash.md")
	if len(versions) != 1 || versions[0]["action"] != "overwrite" || versions[0]["origin"] != "auto" || versions[0]["event_id"] == nil || versions[0]["file_source"] != "chat" {
		t.Fatalf("versions = %v", versions)
	}
	if got := memoryVersionContent(t, shop, token, "me", versions[0]); got != "收银旧做法" {
		t.Fatalf("version content = %q", got)
	}
}

func TestConsolidationLeavesVersionsForRewrittenAndRemovedFiles(t *testing.T) {
	mc := &memoryClassifier{consolidate: consolidation(
		cfile("notes/merged.md", "practice", true, "记忆 00\n记忆 01\n记忆 02\n合并说明"),
		cfile("notes/n05.md", "practice", false, "记忆 05 精简"),
	)}
	shop, inboxID, token, model, now := consolidationShop(t, 41, mc)
	askOnce(t, shop, now, token, memoryRunner(shop, model, mc).Run, "问")

	removed := memoryVersions(t, shop, token, "me", "notes/n00.md")
	if len(removed) != 1 || removed[0]["action"] != "consolidate" || removed[0]["origin"] != "consolidate" || removed[0]["event_id"] == nil {
		t.Fatalf("removed file versions = %v", removed)
	}
	if got := memoryVersionContent(t, shop, token, "me", removed[0]); got != "记忆 00" {
		t.Fatalf("removed content = %q", got)
	}
	rewritten := memoryVersions(t, shop, token, "me", "notes/n05.md")
	if len(rewritten) != 1 || rewritten[0]["action"] != "consolidate" || rewritten[0]["origin"] != "consolidate" {
		t.Fatalf("rewritten file versions = %v", rewritten)
	}
	if got := memoryVersionContent(t, shop, token, "me", rewritten[0]); got != "记忆 05" {
		t.Fatalf("rewritten content = %q", got)
	}
	if got := memoryVersions(t, shop, token, "me", "notes/merged.md"); len(got) != 0 {
		t.Fatalf("a newly created merged file has versions %v", got)
	}

	deleted := memoryAdmin(t, shop, token, "list_deleted_ai_memory_files", map[string]any{"scope": "me"}, 200)
	paths := map[string]string{}
	for _, f := range deleted.Body["files"].([]any) {
		paths[f.(map[string]any)["path"].(string)] = f.(map[string]any)["last_action"].(string)
	}
	if paths["notes/n00.md"] != "consolidate" || paths["notes/n05.md"] != "" {
		t.Fatalf("deleted files = %v: n00 was consolidated away, n05 still exists", paths)
	}
	if got := memoryPaths(t, shop, inboxID); !sameStrings(got, []string{"index.md", "notes/merged.md", "notes/n05.md"}) {
		t.Fatalf("files = %v", got)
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
	if file.Kind != storeai.KindPreference || file.Source != storeai.SourceManual || !file.Durable {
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

// 超长的旧版本到不了恢复：版本表和记忆表的 CHECK 都限制了 16384 字节，所以大小检查只由 WriteMemory 兜底。

func TestConversationMemoryToolWritesLeaveVersionsWithTheRunEvent(t *testing.T) {
	model := &scriptedModel{turns: []ai.Message{
		toolTurn("memory_write", map[string]any{"path": "notes/pref.md", "kind": "practice", "content": "先看报表"}),
		toolTurn("memory_write", map[string]any{"path": "notes/pref.md", "kind": "practice", "content": "先看日报"}),
		finalTurn("记下了"),
	}}
	shop, now, _, token := chatShop(t, model)
	mustSend(t, shop, token, "以后先给我看日报", nil)
	runOnce(t, shop, now, newRunner(shop, model).Run)
	versions := memoryVersions(t, shop, token, "me", "notes/pref.md")
	if len(versions) != 1 || versions[0]["origin"] != "tool" || versions[0]["event_id"] == nil {
		t.Fatalf("versions = %v", versions)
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
	for i := range storeai.MaxMemoryFiles {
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
	model := &scriptedModel{turns: []ai.Message{finalTurn("好")}}
	shop, _, staffID, stylist := chatShop(t, model)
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
	own := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	var mine int
	if err := own.QueryRow(context.Background(), `SELECT count(*) FROM ai_memory_versions`).Scan(&mine); err != nil || mine == 0 {
		t.Fatalf("tenant A sees %d of its own version rows (err %v)", mine, err)
	}
	dbtest.Rollback(t, own)
	tx := dbtest.AppTx(t, shop.Pool, res.TenantID)
	var visible int
	if err := tx.QueryRow(context.Background(), `SELECT count(*) FROM ai_memory_versions`).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("tenant B sees %d version rows directly (err %v)", visible, err)
	}
	dbtest.Rollback(t, tx)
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
	if !strings.Contains(r.Detail(), "路径只能是 instructions.md、index.md、reported.md") {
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
		tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
		_, err := tx.Exec(context.Background(), sql)
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("%s: err = %v, want permission denied", sql, err)
		}
		dbtest.Rollback(t, tx)
	}
	if got := memoryVersions(t, shop, shop.Owner, "store", "instructions.md"); len(got) != 1 {
		t.Fatalf("versions = %v", got)
	}
}
