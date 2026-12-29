package aimemory_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestMemoryStoreWriterPathMatrix(t *testing.T) {
	cases := []struct {
		writer    aimemory.MemoryWriter
		path      string
		wantAllow bool
	}{
		{aimemory.WriterAITool, "notes/a.md", true},
		{aimemory.WriterAITool, "instructions.md", false},
		{aimemory.WriterAITool, "index.md", false},
		{aimemory.WriterNightly, "notes/a.md", true},
		{aimemory.WriterNightly, "core.md", true},
		{aimemory.WriterNightly, "instructions.md", false},
		{aimemory.WriterHuman, "notes/a.md", true},
		{aimemory.WriterHuman, "instructions.md", false},
		{aimemory.WriterRestore, "notes/a.md", true},
		{aimemory.WriterRestore, "instructions.md", true},
		{aimemory.WriterRestore, "index.md", false},
		{aimemory.WriterInstructions, "instructions.md", true},
		{aimemory.WriterInstructions, "notes/a.md", false},
		{aimemory.WriterScrub, "notes/a.md", true},
		{aimemory.WriterScrub, "instructions.md", false},
	}
	for _, tc := range cases {
		err := aimemory.CheckMemoryWrite(tc.writer, tc.path, "正常内容")
		if tc.wantAllow && err != nil {
			t.Fatalf("CheckMemoryWrite(%s, %s) unexpected err: %v", tc.writer, tc.path, err)
		}
		if !tc.wantAllow && !errors.Is(err, aimemory.ErrMemoryPathDenied) {
			t.Fatalf("CheckMemoryWrite(%s, %s) = %v, want ErrMemoryPathDenied", tc.writer, tc.path, err)
		}
	}
}

func TestMemoryStoreWriterPoliciesDB(t *testing.T) {
	s := optest.OpenShop(t)
	now := settings.Date(time.Now()).Add(12 * time.Hour)
	s.SetNow(now)
	// 建一位顾客「王淑芬」用于验证去名策略。
	s.Call(t, s.Owner, "create_customer", map[string]any{"name": "王淑芬", "phone": "13800009999", "gender": "female"}, 200)

	cases := []struct {
		name            string
		writer          aimemory.MemoryWriter
		path            string
		origin          string
		wantScrub       bool
		wantRejectPhone bool
		wantIndexed     bool
	}{
		{"AI工具去名查手机号建索引", aimemory.WriterAITool, "notes/ai.md", aimemory.OriginTool, true, true, true},
		{"夜间整理去名查手机号不立即建索引", aimemory.WriterNightly, "notes/nightly.md", aimemory.OriginConsolidate, true, true, false},
		{"人工笔记不去名查手机号建索引", aimemory.WriterHuman, "notes/human.md", aimemory.OriginManual, false, true, true},
		{"版本恢复不去名查手机号建索引", aimemory.WriterRestore, "notes/restore.md", aimemory.OriginManual, false, true, true},
		{"系统指令不去名查手机号不建索引", aimemory.WriterInstructions, "instructions.md", aimemory.OriginManual, false, true, false},
		{"隐私清理去名不查手机号不建索引", aimemory.WriterScrub, "notes/scrub.md", aimemory.OriginConsolidate, true, false, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// 1. 手机号检查
			phoneErr := aimemory.CheckMemoryWrite(tc.writer, tc.path, "联系 13800001111")
			if tc.wantRejectPhone && phoneErr == nil {
				t.Fatalf("expected phone rejection for writer=%s", tc.writer)
			}
			if !tc.wantRejectPhone && phoneErr != nil {
				t.Fatalf("unexpected phone rejection for writer=%s: %v", tc.writer, phoneErr)
			}

			// 2. 实际写入（含顾客姓名）+ 索引 + 覆盖记版本
			if err := db.InTenant(context.Background(), s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
				inbox, err := inboxevent.EnsureInbox(context.Background(), q, s.Res.StoreID, nil)
				if err != nil {
					return err
				}
				// 清掉 index.md 以便准确验证本写入方是否触发重建。
				if err := aimemory.DeleteMemory(context.Background(), q, now, inbox.ID, "index.md", aimemory.MemoryChange{}); err != nil {
					return err
				}
				by := aimemory.MemoryChange{Origin: tc.origin}
				if tc.origin == aimemory.OriginManual {
					by.ActorID = &s.Res.OwnerID
				}
				meta := aimemory.MemoryMeta{Source: aimemory.SourceChat, Durable: true}
				if tc.path != "instructions.md" {
					meta.Kind = "preference"
				}
				// 2a. StoreWriteMemory 也必须执行手机号检查（不依赖 preflight）
				storePhoneErr := aimemory.StoreWriteMemory(context.Background(), q, now, s.Res.StoreID, inbox.ID, tc.writer, tc.path, "联系 13800001111", meta, by)
				if tc.wantRejectPhone && storePhoneErr == nil {
					t.Fatalf("StoreWriteMemory did not reject phone for writer=%s", tc.writer)
				}
				if !tc.wantRejectPhone && storePhoneErr != nil {
					t.Fatalf("StoreWriteMemory unexpectedly rejected phone for writer=%s: %v", tc.writer, storePhoneErr)
				}
				if err := aimemory.DeleteMemory(context.Background(), q, now, inbox.ID, tc.path, by); err != nil {
					return err
				}
				if err := aimemory.DeleteMemory(context.Background(), q, now, inbox.ID, "index.md", aimemory.MemoryChange{}); err != nil {
					return err
				}
				content := "顾客王淑芬偏好短发"
				if err := aimemory.StoreWriteMemory(context.Background(), q, now, s.Res.StoreID, inbox.ID, tc.writer, tc.path, content, meta, by); err != nil {
					return err
				}
				got, err := q.GetMemoryFile(context.Background(), dbgen.GetMemoryFileParams{InboxID: inbox.ID, Path: tc.path})
				if err != nil {
					return err
				}
				hasName := strings.Contains(got.Content, "王淑芬")
				if tc.wantScrub && hasName {
					t.Fatalf("writer %s leaked customer name: %q", tc.writer, got.Content)
				}
				if !tc.wantScrub && !hasName {
					t.Fatalf("writer %s unexpectedly scrubbed human text: %q", tc.writer, got.Content)
				}
				_, idxErr := q.GetMemoryFile(context.Background(), dbgen.GetMemoryFileParams{InboxID: inbox.ID, Path: "index.md"})
				if tc.wantIndexed && idxErr != nil {
					t.Fatalf("writer %s did not rebuild index.md: %v", tc.writer, idxErr)
				}
				if !tc.wantIndexed && idxErr == nil {
					t.Fatalf("writer %s unexpectedly rebuilt index.md", tc.writer)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
