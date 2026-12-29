package storeai_test

import (
	"strings"
	"testing"
)

// 常驻规则 core.md（#605）与门店运行提示词/工具集成的测试；纯夜间整理与人工管理测试已迁入 internal/aimemory。

const quoteLine = "- 报价要抹零到十位（topics/quote.md）"

func TestCoreMemoryIsLoadedIntoTheRunPrompt(t *testing.T) {
	shop := open(t)
	writeMemory(t, shop, storeInbox(t, shop).ID, "core.md", quoteLine+"\n")
	_, model := runStoreWith(t, shop, at("2026-11-27", 10, 0), finishTurn())
	if prompt := model.systemPrompt(); !strings.Contains(prompt, "\n\ncore.md:\n"+quoteLine+"\n") || strings.Index(prompt, "instructions.md:") > strings.Index(prompt, "core.md:") || strings.Index(prompt, "core.md:") > strings.Index(prompt, "index.md:") {
		t.Fatalf("store run prompt lacks core.md after instructions.md: %s", prompt)
	}
}

func TestAIMemoryWriteAndDeleteRejectCore(t *testing.T) {
	shop := open(t)
	store := storeInbox(t, shop)
	writeMemory(t, shop, store.ID, "core.md", quoteLine+"\n")
	_, model := runStoreWith(t, shop, at("2026-11-27", 10, 0),
		toolTurn("memory_write", map[string]any{"path": "core.md", "content": "AI 想改常驻规则"}),
		toolTurn("memory_delete", map[string]any{"path": "core.md"}),
		toolTurn("memory_read", map[string]any{"path": "core.md"}),
		finishTurn())
	results := strings.Join(lastToolResults(model), "\n")
	if strings.Count(results, "core.md 只由夜间整理维护") != 2 || !strings.Contains(results, "报价要抹零到十位") {
		t.Fatalf("tool results = %s", results)
	}
	if got := readMemory(t, shop, store.ID, "core.md"); got != quoteLine+"\n" {
		t.Fatalf("core.md after rejected AI writes = %q", got)
	}
}
