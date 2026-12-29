package aimemory

import (
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestNightlyMemoryHygienePrePass(t *testing.T) {
	now := time.Date(2026, 11, 27, 3, 0, 0, 0, settings.Location)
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

func TestMemoryRuleErrorPathDenied(t *testing.T) {
	if err := memoryRuleError(ErrMemoryPathDenied); err == nil || err.Error() != "当前写入方式不允许修改这个记忆路径" {
		t.Fatalf("path denied = %v", err)
	}
}
