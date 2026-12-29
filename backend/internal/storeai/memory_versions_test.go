package storeai_test

import (
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/optest"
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
