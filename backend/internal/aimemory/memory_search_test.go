package aimemory

import (
	"strings"
	"testing"
	"time"
)

func TestSplitMarkdownParentChildKeepsTablesAtomic(t *testing.T) {
	doc := KnowledgeDoc{
		Path: "topics/vip-rules.md",
		Content: strings.Join([]string{
			"# 储值卡与会员规则",
			"",
			"本页记录储值卡折扣与升级标准。",
			"",
			"## 储值卡折扣规则",
			"不同档位对应不同折扣，如下表所示：",
			"| 卡种 | 充值门槛 | 折扣 | 赠送金 |",
			"| --- | --- | --- | --- |",
			"| 银卡 | 1000元 | 9折 | 100元 |",
			"| 金卡 | 3000元 | 8.5折 | 400元 |",
			"| 钻石卡 | 5000元 | 8折 | 800元 |",
			"| 至尊卡 | 10000元 | 7.5折 | 2000元 |",
			"",
			"备注：特价套餐不再叠加折扣。",
			"",
			"### 退卡说明",
			"- 2026-06-10 退卡按本金与剩余购买次数核算，赠送金作废 [notes/refund.md]",
			"- 已替代（2026-06-12）2026-05-01 旧版退卡扣20%手续费",
		}, "\n"),
		UpdatedAt: time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC),
	}

	sections := SplitMarkdownParentChild(doc)
	if len(sections) != 3 {
		t.Fatalf("sections = %d, want 3: %+v", len(sections), sections)
	}
	if sections[1].Section != "储值卡折扣规则" {
		t.Fatalf("section[1].Section = %q, want 储值卡折扣规则", sections[1].Section)
	}
	tableChunks := 0
	for _, ch := range sections[1].Children {
		if ch.IsTable {
			tableChunks++
			for _, wantRow := range []string{"| 卡种 |", "| 银卡 |", "| 金卡 |", "| 钻石卡 |", "| 至尊卡 |"} {
				if !strings.Contains(ch.Text, wantRow) {
					t.Fatalf("table chunk was split mid-row, missing %q:\n%s", wantRow, ch.Text)
				}
			}
		}
	}
	if tableChunks != 1 {
		t.Fatalf("tableChunks = %d, want 1 atomic table chunk", tableChunks)
	}
	// 主题页自动过滤已替代行和来源后缀。
	if strings.Contains(sections[2].Content, "旧版退卡") || strings.Contains(sections[2].Content, "[notes/refund.md]") {
		t.Fatalf("topic section leaked replaced line or source suffix: %s", sections[2].Content)
	}
}

func TestSearchKnowledgeRankingAuthorityRecencyAndXML(t *testing.T) {
	now := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	docs := []KnowledgeDoc{
		{
			Path:      "instructions.md",
			Content:   "# 门店总规矩\n\n## 储值卡折扣规则\n储值卡折扣必须核对本店系统会员价，禁止口头承诺额外打折。",
			UpdatedAt: now.AddDate(0, 0, -30),
			Durable:   true,
		},
		{
			Path:      "topics/vip-rules.md",
			Content:   "# 会员档案\n\n## 储值卡折扣规则\n- 2026-06-15 储值卡折扣：银卡9折，金卡8.5折。\n\n## 预约改期\n- 2026-06-14 预约改期提前两小时通知。",
			UpdatedAt: now.AddDate(0, 0, -5),
			Durable:   true,
		},
		{
			Path:      "notes/old-discount.md",
			Content:   "# 储值卡折扣规则\n储值卡折扣记录。",
			UpdatedAt: now.AddDate(0, 0, -50),
		},
		{
			Path:      "progress/vip-followup.md",
			Content:   "# 储值卡折扣规则跟进\n储值卡折扣临时沟通中。",
			UpdatedAt: now.AddDate(0, 0, -10),
		},
	}

	res := SearchKnowledge(docs, "储值卡折扣规则 13812345678", KnowledgeSearchOptions{
		Category: KnowledgeCategoryAll,
		Limit:    3,
		MaxBytes: 4000,
		Now:      now,
	})
	if res.TotalHits != 4 || res.Returned != 3 || !res.Truncated {
		t.Fatalf("res = %+v, want total=4 returned=3 truncated=true", res)
	}
	// instructions.md（policy）权威权重最高，应排在首位，其次 topics/vip-rules.md。
	if res.Chunks[0].Source != "instructions.md" || res.Chunks[0].Category != KnowledgeCategoryPolicy {
		t.Fatalf("top hit = %+v, want instructions.md (policy)", res.Chunks[0])
	}
	if res.Chunks[1].Source != "topics/vip-rules.md" {
		t.Fatalf("second hit = %+v, want topics/vip-rules.md", res.Chunks[1])
	}

	xml := FormatKnowledgeXML(res)
	if strings.Contains(xml, "13812345678") {
		t.Fatalf("XML leaked raw phone number: %s", xml)
	}
	for _, want := range []string{
		`<knowledge_results query="储值卡折扣规则 [手机号]" category="all" total_hits="4" returned="3" truncated="true">`,
		`source="instructions.md" category="policy"`,
		`source="topics/vip-rules.md" category="topic"`,
		`section="储值卡折扣规则"`,
		`</knowledge_results>`,
	} {
		if !strings.Contains(xml, want) {
			t.Fatalf("XML missing %q:\n%s", want, xml)
		}
	}
}

func TestSearchKnowledgeFiltersCategoryAndSinceDays(t *testing.T) {
	now := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	docs := []KnowledgeDoc{
		{Path: "topics/vip.md", Content: "# 储值卡\n新规则储值卡充值送护理", UpdatedAt: now.AddDate(0, 0, -2)},
		{Path: "notes/vip-old.md", Content: "# 储值卡\n旧笔记储值卡充值送护理", UpdatedAt: now.AddDate(0, 0, -40)},
		{Path: "notes/vip-new.md", Content: "# 储值卡\n新笔记储值卡充值送护理", UpdatedAt: now.AddDate(0, 0, -3)},
	}

	byCat := SearchKnowledge(docs, "储值卡充值", KnowledgeSearchOptions{Category: KnowledgeCategoryTopic, Now: now})
	if len(byCat.Chunks) != 1 || byCat.Chunks[0].Source != "topics/vip.md" {
		t.Fatalf("category filter failed: %+v", byCat.Chunks)
	}

	byDays := SearchKnowledge(docs, "储值卡充值", KnowledgeSearchOptions{Category: KnowledgeCategoryNote, SinceDays: 7, Now: now})
	if len(byDays.Chunks) != 1 || byDays.Chunks[0].Source != "notes/vip-new.md" {
		t.Fatalf("since_days filter failed: %+v", byDays.Chunks)
	}
}

func TestEvaluateRetrievalMetrics(t *testing.T) {
	now := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	docs := []KnowledgeDoc{
		{Path: "topics/quote.md", Content: "# 报价规则\n剪发报价抹零到十位，染发按长短发分档。", UpdatedAt: now},
		{Path: "notes/cash.md", Content: "# 收银习惯\n报价抹零由前台核对确认。", UpdatedAt: now},
		{Path: "notes/shift.md", Content: "# 排班\n换休需提前三天报备店长。", UpdatedAt: now},
	}

	eval := EvaluateRetrieval(docs, "剪发报价抹零怎么算", KnowledgeSearchOptions{Limit: 2, Now: now},
		[]string{"topics/quote.md", "notes/cash.md"},
		[]string{"notes/shift.md"},
	)
	if eval.ContextRecall != 1.0 || eval.ContextPrecision != 1.0 || eval.ForbiddenHits != 0 {
		t.Fatalf("eval = %+v, want recall=1 precision=1 forbidden=0", eval)
	}
}
