package aimemory_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestRunMemoryHygieneDetectsStaleConflictsBrokenTablesAndOversizedBlobs(t *testing.T) {
	now := time.Date(2026, 11, 27, 3, 0, 0, 0, time.UTC)
	docs := []aimemory.KnowledgeDoc{
		// 过期 progress/（超过 14 天）
		{Path: "progress/old-task.md", Source: aimemory.SourceChat, Content: "# 跟进\n等待回复", UpdatedAt: now.AddDate(0, 0, -20)},
		// 人手写 progress/ 不标过期
		{Path: "progress/manual.md", Source: aimemory.SourceManual, Content: "# 手动任务", UpdatedAt: now.AddDate(0, 0, -40)},
		// 过期非永久 note 且无主题页引用
		{Path: "notes/stale-temp.md", Source: aimemory.SourceChat, Durable: false, Content: "# 临时笔记\n过时信息", UpdatedAt: now.AddDate(0, 0, -90)},
		// 过期但被主题页引用的 note 不应误判为陈旧
		{Path: "notes/cited.md", Source: aimemory.SourceChat, Durable: false, Content: "# 被引用笔记\n已吸收", UpdatedAt: now.AddDate(0, 0, -90)},
		// 过期且未被 core.md 引用的 topic
		{Path: "topics/stale-topic.md", Source: aimemory.SourceAuto, Durable: true, Content: "# 旧主题\n- 2026-01-01 旧条目 [notes/cited.md]", UpdatedAt: now.AddDate(0, 0, -200)},
		// 同正文重复的 notes/（保留较新 dup-new，删掉较旧 dup-old）
		{Path: "notes/dup-new.md", Source: aimemory.SourceChat, Content: "# 抹零\n剪发抹零到十位", UpdatedAt: now.AddDate(0, 0, -1)},
		{Path: "notes/dup-old.md", Source: aimemory.SourceChat, Content: "  # 抹零\n剪发抹零到十位  ", UpdatedAt: now.AddDate(0, 0, -5)},
		// 跨 topics/ 和 notes/ 的同名标题冲突定义
		{Path: "topics/vip-rules.md", Source: aimemory.SourceAuto, Durable: true, Content: "# 会员规则\n\n## 储值卡折扣\n- 2026-11-20 金卡打8.5折", UpdatedAt: now.AddDate(0, 0, -5)},
		{Path: "notes/vip-override.md", Source: aimemory.SourceChat, Durable: true, Content: "## 储值卡折扣\n- 金卡打8折", UpdatedAt: now.AddDate(0, 0, -2)},
		// 损坏的 Markdown 表格（列数不匹配）
		{Path: "notes/bad-table.md", Source: aimemory.SourceChat, Content: "# 价目表\n| 项目 | 价格 |\n| --- | --- |\n| 剪发 | 100 | 多出一列 |", UpdatedAt: now.AddDate(0, 0, -1)},
		// 超大未索引无标题文本块
		{Path: "notes/giant-blob.md", Source: aimemory.SourceChat, Content: strings.Repeat("无结构大块正文", 600), UpdatedAt: now.AddDate(0, 0, -1)},
	}
	indexContent := "notes/dup-new.md [practice] — 抹零\ntopics/vip-rules.md [topic] — 会员规则\n"
	report := aimemory.RunMemoryHygiene(docs, indexContent, "", now, aimemory.HygieneConfig{})

	if !slices.Equal(report.ExpiredProgress, []string{"progress/old-task.md"}) {
		t.Fatalf("ExpiredProgress = %v, want [progress/old-task.md]", report.ExpiredProgress)
	}
	if !slices.Equal(report.DuplicateNotes, []string{"notes/dup-old.md"}) {
		t.Fatalf("DuplicateNotes = %v, want [notes/dup-old.md]", report.DuplicateNotes)
	}
	if !slices.Contains(report.StaleFiles, "notes/stale-temp.md") || !slices.Contains(report.StaleFiles, "topics/stale-topic.md") {
		t.Fatalf("StaleFiles = %v, want stale-temp and stale-topic", report.StaleFiles)
	}
	if slices.Contains(report.StaleFiles, "notes/cited.md") {
		t.Fatalf("cited note falsely flagged stale: %v", report.StaleFiles)
	}
	if len(report.ConflictingDefs) != 1 || report.ConflictingDefs[0].Heading != "储值卡折扣" {
		t.Fatalf("ConflictingDefs = %+v, want 1 conflict on 储值卡折扣", report.ConflictingDefs)
	}
	if len(report.BrokenTables) != 1 || report.BrokenTables[0].Paths[0] != "notes/bad-table.md" {
		t.Fatalf("BrokenTables = %+v, want bad-table.md", report.BrokenTables)
	}
	if len(report.OversizedBlobs) != 1 || report.OversizedBlobs[0].Paths[0] != "notes/giant-blob.md" {
		t.Fatalf("OversizedBlobs = %+v, want giant-blob.md", report.OversizedBlobs)
	}
	summary := report.FormatSummary()
	for _, want := range []string{"[冲突]", "储值卡折扣", "[陈旧]", "[格式异常]", "[过大未索引]"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary missing %q:\n%s", want, summary)
		}
	}
}

// 业务反馈闭环：夜间整理自动聚合窗口内的回访反应（booked/not_needed/no_answer）和草稿采纳/修改/拒绝原因类别，
// 严格零隐私（草稿 reject_reason 里的顾客姓名和手机号绝不进入夜间整理提示词）。
func TestMemoryNightlyFeedsZeroPIIRevisitAndDraftFeedback(t *testing.T) {
	env := newNightlyEnv(t)
	shop := env.shop
	day := env.day

	custID := uuid.MustParse(shop.Call(t, shop.Owner, "create_customer", map[string]any{
		"name": "林秘密", "phone": "13988887777", "gender": "female",
	}, 200).Body["customer"].(map[string]any)["id"].(string))
	custID2 := uuid.MustParse(shop.Call(t, shop.Owner, "create_customer", map[string]any{
		"name": "周隐藏", "phone": "13966665555", "gender": "female",
	}, 200).Body["customer"].(map[string]any)["id"].(string))

	// 1) 插入 2 条窗口内已处理的回访：1 条 not_needed、1 条 no_answer。
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	q := dbgen.New(tx)
	pgDay := pgtype.Date{Time: settings.Date(day), Valid: true}
	pgAt := func(ts time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: ts, Valid: true} }

	rev1, err := q.InsertRevisit(context.Background(), dbgen.InsertRevisitParams{
		TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, BusinessDate: pgDay,
		StaffID: env.staffID, CustomerID: custID, Reason: "lapsed", Script: "林秘密好久没来了", CreatedAt: pgAt(day),
	})
	if err != nil {
		t.Fatal(err)
	}
	notNeeded := "not_needed"
	if err := q.HandleRevisit(context.Background(), dbgen.HandleRevisitParams{
		StoreID: shop.Res.StoreID, ID: rev1, Status: "done", HandledAt: pgAt(day.Add(10 * time.Minute)), Reaction: &notNeeded,
	}); err != nil {
		t.Fatal(err)
	}
	rev2, err := q.InsertRevisit(context.Background(), dbgen.InsertRevisitParams{
		TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, BusinessDate: pgDay,
		StaffID: env.staffID, CustomerID: custID2, Reason: "card_balance", Script: "卡里还有余额", CreatedAt: pgAt(day),
	})
	if err != nil {
		t.Fatal(err)
	}
	noAnswer := "no_answer"
	if err := q.HandleRevisit(context.Background(), dbgen.HandleRevisitParams{
		StoreID: shop.Res.StoreID, ID: rev2, Status: "done", HandledAt: pgAt(day.Add(20 * time.Minute)), Reaction: &noAnswer,
	}); err != nil {
		t.Fatal(err)
	}

	// 2) 插入 2 张窗口内已决定的草稿：1 张改后确认，1 张被拒绝且拒绝原因带顾客姓名+手机号。
	origParams := json.RawMessage(`{"price":"100"}`)
	editedParams := json.RawMessage(`{"price":"90"}`)
	d1, err := q.CreateDraft(context.Background(), dbgen.CreateDraftParams{
		TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, Initiator: env.staffID,
		Operation: "open_order", Utterance: "开单", Params: origParams, Summary: "开单",
		BusinessDate: pgDay, ExpiresAt: pgAt(day.Add(time.Hour)), CreatedAt: pgAt(day),
	})
	if err != nil {
		t.Fatal(err)
	}
	decidedAt := pgAt(day.Add(15 * time.Minute))
	if _, err := q.SaveDraft(context.Background(), dbgen.SaveDraftParams{
		StoreID: shop.Res.StoreID, ID: d1.ID, Params: editedParams, Summary: "开单", Status: "confirmed",
		DecidedAt: decidedAt, DecidedBy: &env.staffID,
	}); err != nil {
		t.Fatal(err)
	}
	d2, err := q.CreateDraft(context.Background(), dbgen.CreateDraftParams{
		TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, Initiator: env.staffID,
		Operation: "open_order", Utterance: "开单", Params: origParams, Summary: "开单",
		BusinessDate: pgDay, ExpiresAt: pgAt(day.Add(time.Hour)), CreatedAt: pgAt(day),
	})
	if err != nil {
		t.Fatal(err)
	}
	piiReason := "顾客林秘密 13988887777 说价格算错了"
	if _, err := q.SaveDraft(context.Background(), dbgen.SaveDraftParams{
		StoreID: shop.Res.StoreID, ID: d2.ID, Params: origParams, Summary: "开单", Status: "rejected",
		DecidedAt: decidedAt, DecidedBy: &env.staffID, RejectReason: &piiReason,
	}); err != nil {
		t.Fatal(err)
	}
	dbtest.Commit(t, tx)

	// 同时给一份同名标题冲突文件，验证 HygieneReport 也注入到整理输入里。
	writeMemory(t, shop, env.inbox.ID, "topics/discount.md", "# 折扣\n\n## 储值卡折扣\n- 2026-11-20 8.5折")
	writeMemory(t, shop, env.inbox.ID, "notes/discount-note.md", "## 储值卡折扣\n- 8折")

	env.mc.nightly = `{"corrections":[],"topics":[]}`
	env.mc.organize = `{"remove":[],"merge":[]}`
	env.runNight(t)

	if env.mc.count("nightly") == 0 {
		t.Fatalf("expected nightly analyzer to run with business feedback, calls = %+v", env.mc.calls)
	}
	analyzeUser := env.mc.lastUser("nightly")
	for _, want := range []string{
		"业务反馈汇总",
		"回访原因=lapsed 状态=done 反馈=not_needed 次数=1",
		"回访原因=card_balance 状态=done 反馈=no_answer 次数=1",
		"操作=open_order 改后确认 次数=1",
		"操作=open_order 被拒绝 原因类别=price_or_amount 次数=1",
	} {
		if !strings.Contains(analyzeUser, want) {
			t.Fatalf("nightly analyzer input missing %q:\n%s", want, analyzeUser)
		}
	}
	for _, forbidden := range []string{"林秘密", "13988887777", "说价格算错了"} {
		if strings.Contains(analyzeUser, forbidden) {
			t.Fatalf("nightly analyzer leaked PII %q:\n%s", forbidden, analyzeUser)
		}
	}
	if allOrganize := strings.Join(env.mc.users["organize"], "\n"); !strings.Contains(allOrganize, "记忆卫生预检") || !strings.Contains(allOrganize, "储值卡折扣") {
		t.Fatalf("organize input missing hygiene conflict report:\n%s", allOrganize)
	}
}
