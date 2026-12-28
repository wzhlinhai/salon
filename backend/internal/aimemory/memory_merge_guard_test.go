package aimemory

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 红线 1：相似度只用来找候选，绝不能直接自动合并（更不能进入 DuplicateNotes）；只有正文完全相同的才允许直接去重。
func TestSimilarityOnlyFindsCandidatesNeverAutoMerges(t *testing.T) {
	now := time.Date(2026, 12, 28, 3, 0, 0, 0, settings.Location)
	docs := []KnowledgeDoc{
		{Path: "notes/disc-yes.md", Kind: KindPractice, Source: SourceAuto, Content: "会员卡周末可以打折", UpdatedAt: now.Add(-2 * time.Hour)},
		{Path: "notes/disc-no.md", Kind: KindPractice, Source: SourceAuto, Content: "会员卡周末不可以打折", UpdatedAt: now.Add(-1 * time.Hour)},
		{Path: "notes/allergy-1.md", Kind: KindPractice, Source: SourceAuto, Content: "染发前先问过敏", UpdatedAt: now.Add(-2 * time.Hour)},
		{Path: "notes/allergy-2.md", Kind: KindPractice, Source: SourceAuto, Content: "染发前先问过敏史", UpdatedAt: now.Add(-1 * time.Hour)},
		{Path: "notes/exact-1.md", Kind: KindPractice, Source: SourceAuto, Content: "每周三检查库存", UpdatedAt: now.Add(-2 * time.Hour)},
		{Path: "notes/exact-2.md", Kind: KindPractice, Source: SourceAuto, Content: "每周三检查库存", UpdatedAt: now.Add(-1 * time.Hour)},
	}

	report := RunMemoryHygiene(docs, "", "", now, HygieneConfig{})

	// 完全相同的正文直接归入 DuplicateNotes。
	if !slices.Equal(report.DuplicateNotes, []string{"notes/exact-1.md"}) {
		t.Fatalf("DuplicateNotes = %v, want [notes/exact-1.md]", report.DuplicateNotes)
	}
	// 非完全相同的相似对绝不能进入 DuplicateNotes，只能作为候选且 SafeToAutoMerge 恒为 false。
	for _, dup := range report.DuplicateNotes {
		if dup == "notes/disc-yes.md" || dup == "notes/disc-no.md" || dup == "notes/allergy-1.md" || dup == "notes/allergy-2.md" {
			t.Fatalf("similar-but-not-exact note %q must never enter DuplicateNotes", dup)
		}
	}
	if len(report.SimilarCandidates) < 2 {
		t.Fatalf("expected at least 2 similar candidates, got %+v", report.SimilarCandidates)
	}
	foundDiscountPair := false
	for _, cand := range report.SimilarCandidates {
		if cand.SafeToAutoMerge {
			t.Fatalf("candidate %+v must have SafeToAutoMerge=false", cand)
		}
		if cand.Paths == [2]string{"notes/disc-no.md", "notes/disc-yes.md"} {
			foundDiscountPair = true
			if cand.BlockReason == "" {
				t.Fatalf("antonym candidate should carry BlockReason, got %+v", cand)
			}
		}
	}
	if !foundDiscountPair {
		t.Fatalf("expected discount pair in SimilarCandidates, got %+v", report.SimilarCandidates)
	}
}

// 红线 2 & 4：正文完全相同可直接合并；非完全相同时，否定词/反义（可以打折 vs 不可以打折）、金额、日期、人员不同一律拒合并。
func TestCheckSafeNoteMergeRejectsAntonymAmountDatePersonConflicts(t *testing.T) {
	staffNames := []string{"林海", "张丽", "阿峰", "小王"}

	rejectCases := []struct {
		name    string
		a, b    string
		wantErr error
	}{
		// 反义 / 否定词冲突
		{"可以打折 vs 不可以打折", "会员卡可以打折", "会员卡不可以打折", ErrMergePolarityConflict},
		{"剪发打折 vs 剪发不打折", "周末剪发可以打折", "周末剪发不打折", ErrMergePolarityConflict},
		{"允许挂账 vs 禁止挂账", "老顾客允许挂账", "老顾客禁止挂账", ErrMergePolarityConflict},
		{"需要预约 vs 不需要预约", "染发需要提前预约", "染发不需要提前预约", ErrMergePolarityConflict},
		{"收手续费 vs 免收手续费", "退卡收取手续费", "退卡免收手续费", ErrMergePolarityConflict},
		{"开启 vs 关闭", "门店开启自动提醒", "门店关闭自动提醒", ErrMergePolarityConflict},
		{"打开 vs 关掉", "前台打开蓝牙音箱", "前台关掉蓝牙音箱", ErrMergePolarityConflict},

		// 金额 / 折扣 / 数值差异
		{"金额 100元 vs 200元", "充值满1000送100元", "充值满1000送200元", ErrMergeAmountConflict},
		{"折扣 8折 vs 9折", "储值卡染发打8折", "储值卡染发打9折", ErrMergeAmountConflict},
		{"比例 5% vs 10%", "退卡扣5%手续费", "退卡扣10%手续费", ErrMergeAmountConflict},
		{"时长 30分钟 vs 60分钟", "预约需提前30分钟通知", "预约需提前60分钟通知", ErrMergeAmountConflict},

		// 日期 / 星期 / 时刻差异
		{"日期 2026-12-01 vs 2026-12-15", "2026-12-01起执行新价目", "2026-12-15起执行新价目", ErrMergeDateConflict},
		{"星期 周一 vs 周二", "每周一上午盘点库存", "每周二上午盘点库存", ErrMergeDateConflict},
		{"时刻 09:30 vs 10:00", "每天09:30开早会", "每天10:00开早会", ErrMergeDateConflict},

		// 人员 / 角色差异
		{"昵称 阿峰 vs 小王", "阿峰负责烫发回访", "小王负责烫发回访", ErrMergePersonConflict},
		{"门店员工名 林海 vs 张丽", "林海负责大额退卡复核", "张丽负责大额退卡复核", ErrMergePersonConflict},
		{"角色 店长 vs 老板", "大额退卡由店长审批", "大额退卡由老板审批", ErrMergePersonConflict},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			sources := []memoryEntry{
				{Path: "notes/a.md", Content: tc.a},
				{Path: "notes/b.md", Content: tc.b},
			}
			err := CheckSafeNoteMerge(sources, staffNames)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("CheckSafeNoteMerge(%q, %q) = %v, want %v", tc.a, tc.b, err, tc.wantErr)
			}
		})
	}

	// 允许合并的正向用例：正文完全相同，或意思一致且否定词/金额/日期/人员均无差异。
	allowCases := []struct {
		name string
		a, b string
	}{
		{"正文完全相同（仅空白差异）", "周末不接临时加急", "  周末不接临时加急 \n"},
		{"语义一致无实体差异", "染发前先问过敏", "染发前先问过敏史"},
		{"等价金额日期与同人同极性", "每周一09:30由阿峰主持早会，迟到扣20元", "星期一09:30阿峰主持早会，迟到扣20.00元"},
		{"双否定语义一致", "周末染发不打折", "周末染发均不打折"},
		{"含开单与相关不误伤极性", "开单前先核对相关套餐权益", "核对相关套餐权益后再开单"},
		{"含非常特别不错等非否定复合词可合并", "顾客非常喜欢清爽造型，特别在意发际线效果不错", "顾客喜欢清爽造型，在意发际线效果很好"},
		{"含没问题与无论不误伤极性", "常规染发提前预约没问题，无论长发短发都可安排", "常规染发提前预约，长发短发都可安排"},
	}
	for _, tc := range allowCases {
		t.Run(tc.name, func(t *testing.T) {
			sources := []memoryEntry{
				{Path: "notes/a.md", Content: tc.a},
				{Path: "notes/b.md", Content: tc.b},
			}
			if err := CheckSafeNoteMerge(sources, staffNames); err != nil {
				t.Fatalf("CheckSafeNoteMerge(%q, %q) unexpected error: %v", tc.a, tc.b, err)
			}
		})
	}
}

// 时间锚点与「承诺 ≠ 完成」约束：记录和笔记都带明确营业日与时刻锚点，未落地的口头承诺不能作为长期事实写入主题页。
func TestTemporalAnchorAndPromiseNotCompletionGuard(t *testing.T) {
	ts := time.Date(2026, 12, 28, 14, 35, 0, 0, settings.Location)
	if got := FormatTemporalAnchor("2026-12-28", ts); got != "2026-12-28 14:35" {
		t.Fatalf("FormatTemporalAnchor = %q, want 2026-12-28 14:35", got)
	}
	rec := nightlyRecord{id: "R1", date: "2026-12-28", kind: recordKindChat, at: ts, text: "员工：周末不打折"}
	if sec := rec.section(); !strings.Contains(sec, "2026-12-28 14:35") {
		t.Fatalf("record section missing HH:MM temporal anchor: %q", sec)
	}
	pieces := nightlyPieces(nightlyLoad{
		notes: []nightlyNote{{
			memoryEntry: memoryEntry{Path: "notes/n1.md", Kind: KindPractice, Content: "测试", Updated: ts},
			date:        "2026-12-28",
		}},
	})
	if len(pieces) != 1 || !strings.Contains(pieces[0].text, "notes/n1.md 2026-12-28 14:35 ") {
		t.Fatalf("note piece missing temporal anchor: %+v", pieces)
	}

	// 承诺 ≠ 完成：未落地的口头承诺被 planTopicUpdate 拒绝。
	candidates := map[string]string{"R1": "2026-12-28"}
	for _, promise := range []string{"待会儿去把染发价改成280", "稍后处理预约冲突", "回头再把折扣改掉"} {
		_, err := planTopicUpdate(nightlyTopicUpdate{
			Path:    "topics/pricing.md",
			Title:   "定价规则",
			Entries: []nightlyTopicEntry{{Note: "R1", Text: promise}},
		}, memoryEntry{}, candidates)
		if err == nil {
			t.Fatalf("unconfirmed promise %q should be rejected by planTopicUpdate", promise)
		}
	}
	// 已确认落地或长期规矩正常通过。
	for _, valid := range []string{"已完成染发调价，标准价为 280 元", "以后每周五不排休"} {
		content, err := planTopicUpdate(nightlyTopicUpdate{
			Path:    "topics/pricing.md",
			Title:   "定价规则",
			Entries: []nightlyTopicEntry{{Note: "R1", Text: valid}},
		}, memoryEntry{}, candidates)
		if err != nil || !strings.Contains(content, "2026-12-28 "+valid) {
			t.Fatalf("valid entry %q failed: err=%v content=%q", valid, err, content)
		}
	}
}

// 红线 3：planMerge 保留来源与原文留痕，夜间合并拒绝反义对；合错后可通过 RestoreMergedNotes / 版本历史完整恢复双方原文。
func TestPlanMergeGuardProvenanceAndFullRestore(t *testing.T) {
	t0 := time.Date(2026, 12, 27, 15, 20, 0, 0, settings.Location)
	byPath := map[string]memoryEntry{
		"notes/yes.md": {Path: "notes/yes.md", Kind: KindPractice, Source: SourceAuto, Content: "会员卡可以打折", Updated: t0},
		"notes/no.md":  {Path: "notes/no.md", Kind: KindPractice, Source: SourceAuto, Content: "会员卡不可以打折", Updated: t0.Add(time.Hour)},
		"notes/a.md":   {Path: "notes/a.md", Kind: KindPractice, Source: SourceAuto, Content: "染发前先问过敏", Updated: t0},
		"notes/b.md":   {Path: "notes/b.md", Kind: KindPractice, Source: SourceAuto, Content: "染发前先问过敏史", Updated: t0.Add(time.Hour)},
	}

	// 反义合并被 planMerge 硬拦下。
	if _, err := planMerge(
		[]string{"notes/yes.md", "notes/no.md"},
		consolidatedFile{Path: "notes/disc.md", Kind: KindPractice, Content: "会员卡打折规则"},
		byPath, map[string]memoryEntry{}, nil, nil,
	); !errors.Is(err, ErrMergePolarityConflict) {
		t.Fatalf("expected ErrMergePolarityConflict, got %v", err)
	}

	// 合法合并自动追加来源路径、时间锚点与原文留痕。
	merged, err := planMerge(
		[]string{"notes/a.md", "notes/b.md"},
		consolidatedFile{Path: "notes/allergy.md", Kind: KindPractice, Content: "染发前一律询问顾客过敏史"},
		byPath, map[string]memoryEntry{}, nil, nil,
	)
	if err != nil {
		t.Fatalf("compatible merge failed: %v", err)
	}
	for _, want := range []string{mergeProvenanceHeading, "notes/a.md", "notes/b.md", "2026-12-27 15:20", "染发前先问过敏", "染发前先问过敏史"} {
		if !strings.Contains(merged.into.Content, want) {
			t.Fatalf("merged content missing provenance %q:\n%s", want, merged.into.Content)
		}
	}
}

// 确认 organize 提示词与分析提示词里包含新的时间锚点、承诺不等同完成、相似仅作候选红线，同时完整保留原有契约字段。
func TestMemoryPromptsIncludeTemporalAndSafeMergeRules(t *testing.T) {
	if !strings.Contains(memoryNightlyPrompt, "时间与承诺硬规则") || !strings.Contains(memoryNightlyPrompt, "不等于已完成") {
		t.Fatalf("memoryNightlyPrompt missing temporal/promise rules")
	}
	if !strings.Contains(memoryNightlyOrganizePrompt, "安全合并红线") || !strings.Contains(memoryNightlyOrganizePrompt, "否定词、金额、日期或人员") {
		t.Fatalf("memoryNightlyOrganizePrompt missing safe merge rules")
	}
	// JSON 序列化确认 SimilarNoteCandidate 结构字段完整。
	raw, err := json.Marshal(SimilarNoteCandidate{Paths: [2]string{"notes/a.md", "notes/b.md"}, Similarity: 0.75})
	if err != nil || !strings.Contains(string(raw), `"safe_to_auto_merge":false`) {
		t.Fatalf("marshaled candidate = %s, err = %v", raw, err)
	}
}
