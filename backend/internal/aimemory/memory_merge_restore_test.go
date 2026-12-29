package aimemory_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// 端到端测试：夜间整理拒绝反义/金额冲突合并；合法合并保留原文留痕与版本快照，合错后经 RestoreMergedNotes 完整恢复双方原文。
func TestNightlySafeMergeRejectsConflictsAndRestoresOriginals(t *testing.T) {
	env := newNightlyEnv(t)
	meta := aimemory.MemoryMeta{Kind: aimemory.KindPractice, Source: aimemory.SourceChat}
	env.mustWriteMeta(t, "notes/disc-yes.md", "会员卡可以打折", meta, env.day)
	env.mustWriteMeta(t, "notes/disc-no.md", "会员卡不可以打折", meta, env.day.Add(time.Minute))
	env.mustWriteMeta(t, "notes/allergy-a.md", "染发前先问过敏", meta, env.day)
	env.mustWriteMeta(t, "notes/allergy-b.md", "染发前先问过敏史", meta, env.day.Add(time.Minute))

	run := uuid.New()
	env.writeAuto(t, env.inbox.ID, "notes/trigger.md", "今日复盘", run, env.day)
	env.addTrace(t, env.staffID, run, toolTrace("问", "答"))

	reply, _ := json.Marshal(map[string]any{
		"corrections": []any{},
		"remove":      []string{},
		"merge": []any{
			// 反义对：必须被 planMerge 拦截丢弃。
			map[string]any{
				"from": []string{"notes/disc-yes.md", "notes/disc-no.md"},
				"into": map[string]any{"path": "notes/disc-merged.md", "kind": "practice", "durable": false, "content": "会员卡打折说明"},
			},
			// 语义一致对：放行并追加原文与来源留痕。
			map[string]any{
				"from": []string{"notes/allergy-a.md", "notes/allergy-b.md"},
				"into": map[string]any{"path": "notes/allergy-merged.md", "kind": "practice", "durable": false, "content": "染发前统一询问过敏史"},
			},
		},
	})
	env.mc.nightly = string(reply)
	env.runNight(t)

	// 1. 反义对未被合并，原文件都在。
	if !env.file(t, env.inbox.ID, "notes/disc-yes.md").exists || !env.file(t, env.inbox.ID, "notes/disc-no.md").exists {
		t.Fatal("antonym notes should not have been merged")
	}
	if env.file(t, env.inbox.ID, "notes/disc-merged.md").exists {
		t.Fatal("antonym merge target should not have been created")
	}

	// 2. 合法合并生效且保留原文与来源留痕，同时原文件在版本历史中留下 consolidate 快照。
	merged := env.file(t, env.inbox.ID, "notes/allergy-merged.md")
	if !merged.exists {
		t.Fatal("compatible merge target notes/allergy-merged.md was not created")
	}
	for _, want := range []string{"合并来源（原文留痕）", "notes/allergy-a.md", "notes/allergy-b.md", "染发前先问过敏", "染发前先问过敏史"} {
		if !strings.Contains(merged.content, want) {
			t.Fatalf("merged note missing provenance %q:\n%s", want, merged.content)
		}
	}
	if env.file(t, env.inbox.ID, "notes/allergy-a.md").exists || env.file(t, env.inbox.ID, "notes/allergy-b.md").exists {
		t.Fatal("merged-away source notes should have been deleted")
	}

	// 3. 合错回滚：调用 RestoreMergedNotes 完整恢复原始两份笔记并移除误合并目标。
	ctx := context.Background()
	restoreAt := env.night.Add(time.Hour)
	if err := db.InTenant(ctx, env.shop.Pool, env.shop.Res.TenantID, func(q *dbgen.Queries) error {
		return aimemory.RestoreMergedNotes(ctx, q, restoreAt, env.shop.Res.StoreID, env.inbox.ID, &env.staffID, "notes/allergy-merged.md", []string{"notes/allergy-a.md", "notes/allergy-b.md"})
	}); err != nil {
		t.Fatalf("RestoreMergedNotes failed: %v", err)
	}

	restoredA := env.file(t, env.inbox.ID, "notes/allergy-a.md")
	restoredB := env.file(t, env.inbox.ID, "notes/allergy-b.md")
	if !restoredA.exists || restoredA.content != "染发前先问过敏" {
		t.Fatalf("restored notes/allergy-a.md = %+v, want exact original", restoredA)
	}
	if !restoredB.exists || restoredB.content != "染发前先问过敏史" {
		t.Fatalf("restored notes/allergy-b.md = %+v, want exact original", restoredB)
	}
	if env.file(t, env.inbox.ID, "notes/allergy-merged.md").exists {
		t.Fatal("merged file should be removed after RestoreMergedNotes")
	}
}
