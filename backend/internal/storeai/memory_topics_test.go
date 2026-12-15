package storeai_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func TestNightlyTopicsRetainOldEntriesAndRecallNewOnes(t *testing.T) {
	env := newNightlyEnv(t)
	const path = "topics/coupon.md"
	const note = "notes/coupon.md"
	const oldLine = "- 2026-11-27 临近撤销先找前台"
	const newLine = "- 2026-11-28 临近撤销先找店长"
	// 条目行尾带来源笔记（#646），召回时去掉。
	const source = " [notes/coupon.md]"
	env.writeAuto(t, env.inbox.ID, note, "临近撤销先找前台", uuid.New(), env.day)
	env.mc.nightly = `{"topics":[{"path":"topics/coupon.md","title":"券的交办","entries":[{"note":"notes/coupon.md","text":"临近撤销先找前台"}]}]}`
	env.runNight(t)

	first := env.file(t, env.inbox.ID, path)
	if !first.exists || first.source != storeai.SourceAuto || first.content != "# 券的交办\n"+oldLine+source+"\n" {
		t.Fatalf("first topic = %+v", first)
	}
	if index := env.file(t, env.inbox.ID, "index.md"); !strings.Contains(index.content, "topics/coupon.md [topic] — 券的交办") {
		t.Fatalf("index = %q", index.content)
	}
	secondEvent := uuid.New()
	env.addRunSession(t, env.inbox.ID, secondEvent, []ai.Message{{Role: ai.RoleUser, Content: "临近撤销先找店长"}})
	env.writeAuto(t, env.inbox.ID, note, "临近撤销先找店长", secondEvent, at("2026-11-28", 10, 0))
	env.mc.nightly = fmt.Sprintf(`{"topics":[{"path":"topics/coupon.md","entries":[{"note":"notes/coupon.md","text":"临近撤销先找店长","replaces":%q}]}]}`, oldLine)
	env.night = at("2026-11-29", 3, 30)
	env.runNight(t)

	want := "# 券的交办\n- 已替代（2026-11-28）2026-11-27 临近撤销先找前台" + source + "\n" + newLine + source + "\n"
	read := memoryAdmin(t, env.shop, env.token, "get_ai_memory_file", map[string]any{"scope": "me", "path": path}, 200)
	if got := read.Body["content"]; got != want {
		t.Fatalf("second topic = %q, want %q", got, want)
	}
	versions := memoryVersions(t, env.shop, env.token, "me", path)
	history := versionWith(t, versions, storeai.ActionConsolidate)
	if history["origin"] != storeai.OriginConsolidate || history["event_id"] == nil {
		t.Fatalf("topic version = %+v", history)
	}
	if old := memoryVersionContent(t, env.shop, env.token, "me", history); old != first.content {
		t.Fatalf("previous version = %q", old)
	}

	model := &scriptedModel{turns: []ai.Message{{Content: "好的"}}}
	env.shop.SetAIModel(model)
	runner := memoryRunner(env.shop, model, env.mc)
	askOnce(t, env.shop, env.night, env.token, runner.Run, "临近撤销先交给谁？")
	if prompt := allText(model, 0); !strings.Contains(prompt, `source="topics/coupon.md"`) ||
		!strings.Contains(prompt, newLine+"\n") || strings.Contains(prompt, "临近撤销先找前台") || strings.Contains(prompt, "[notes/") {
		t.Fatalf("recall = %s", prompt)
	}

	memoryAdmin(t, env.shop, env.token, "restore_ai_memory_version", map[string]any{"scope": "me", "id": history["id"]}, 200)
	if restored := env.file(t, env.inbox.ID, path); restored.content != first.content || restored.source != storeai.SourceAuto {
		t.Fatalf("restored topic = %+v", restored)
	}
}

func TestMemoryTopicsAreReadOnlyForDaytimeToolsAndManualEditing(t *testing.T) {
	shop := open(t)
	const path = "topics/coupon.md"
	const original = "# 券的交办\n- 2026-11-27 先找核销的人\n"
	inbox := storeInbox(t, shop)
	writeMemory(t, shop, inbox.ID, path, original)
	store, model := runStoreWith(t, shop, at("2026-11-27", 10, 0),
		toolTurn("memory_list", map[string]any{}),
		toolTurn("memory_read", map[string]any{"path": path}),
		toolTurn("memory_write", map[string]any{"path": path, "content": "直接改"}),
		toolTurn("memory_delete", map[string]any{"path": path}),
		finishTurn())
	results := strings.Join(lastToolResults(model), "\n")
	if strings.Count(results, "主题页只由夜间整理维护") != 2 ||
		!strings.Contains(results, `"path":"topics/coupon.md"`) || !strings.Contains(results, "先找核销的人") {
		t.Fatalf("tool results = %s", results)
	}
	edit := memoryAdmin(t, shop, shop.Owner, "write_ai_memory_note", map[string]any{
		"scope": "store", "path": path, "kind": "practice", "durable": true, "content": "直接改",
	}, 409)
	if !strings.Contains(edit.Detail(), "人只能写 notes/ 下的记忆文件") {
		t.Fatalf("manual write error = %s", edit.Detail())
	}
	deleted := memoryAdmin(t, shop, shop.Owner, "delete_ai_memory_file", map[string]any{"scope": "store", "path": path}, 409)
	if !strings.Contains(deleted.Detail(), "主题页只由夜间整理维护") {
		t.Fatalf("manual delete error = %s", deleted.Detail())
	}
	if got := readMemory(t, shop, store.ID, path); got != original {
		t.Fatalf("topic after rejected writes = %q", got)
	}
}

func TestNightlyTopicRejectsEntriesWithoutValidSourcesOrReplacement(t *testing.T) {
	env := newNightlyEnv(t)
	env.writeAuto(t, env.inbox.ID, "notes/today.md", "新规矩", uuid.New(), env.day)
	writeMemory(t, env.shop, env.inbox.ID, "notes/old.md", "此前的规矩")
	env.mc.nightly = `{"topics":[
		{"path":"topics/outside.md","title":"无关","entries":[{"note":"notes/old.md","text":"用窗口之外的笔记新建主题"}]},
		{"path":"topics/typo.md","title":"错误","entries":[{"note":"notes/today.md","text":"新规矩","replaces":"- 2026-11-26 找不到的旧规矩"}]},
		{"path":"topics/private.md","title":"隐私","entries":[{"note":"notes/today.md","text":"联系 13812345678"}]}
	]}`
	env.runNight(t)
	for _, path := range []string{"topics/outside.md", "topics/typo.md", "topics/private.md"} {
		if got := env.file(t, env.inbox.ID, path); got.exists {
			t.Fatalf("unexpected topic %s = %+v", path, got)
		}
	}
}

func TestNightlyTopicSkipsWhenItsSourceChangesDuringTheModelCall(t *testing.T) {
	env := newNightlyEnv(t)
	const topic = "topics/coupon.md"
	env.writeAuto(t, env.inbox.ID, "notes/coupon.md", "先找前台", uuid.New(), env.day)
	env.mc.nightly = `{"topics":[{"path":"topics/coupon.md","title":"券的交办","entries":[{"note":"notes/coupon.md","text":"先找前台"}]}]}`
	env.runner.Classifier = func() ai.Model {
		return hookedClassifier{mc: env.mc, hook: func() {
			if _, err := env.shop.Pool.Exec(t.Context(), `UPDATE ai_memory_files SET content = '先找店长', source = 'manual' WHERE inbox_id = $1 AND path = 'notes/coupon.md'`, env.inbox.ID); err != nil {
				t.Error(err)
			}
		}}
	}
	env.runNight(t)
	if env.file(t, env.inbox.ID, topic).exists || env.watermark(t, env.inbox.ID) != nil {
		t.Fatal("changed source should leave the topic and watermark untouched")
	}
}
