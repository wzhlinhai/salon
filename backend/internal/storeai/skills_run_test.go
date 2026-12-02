package storeai_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// 门店运行：提示里有门店运行适用的技能目录，load_skill 返回正文，不适用的技能得到规则错误并列出可用名，工具列表里 load_skill 在 LoopTools 之前。
func TestStoreRunLoadsSkills(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	_, model := runStoreWith(t, shop, now,
		toolTurn(ai.LoadSkillName, map[string]any{"name": "revisit"}),
		toolTurn(ai.LoadSkillName, map[string]any{"name": "order_checkout"}),
		finishTurn())
	prompt := model.systemPrompt()
	if !strings.Contains(prompt, ai.SkillCatalog(ai.RunKindStore)) || strings.Contains(prompt, "order_checkout：") {
		t.Fatalf("store run prompt has the wrong skill catalog: %s", prompt)
	}
	if strings.Index(prompt, "技能目录") > strings.Index(prompt, "今天营业日：") {
		t.Fatalf("the catalog must come before the daily part: %s", prompt)
	}
	names := model.toolNames(0)
	loop := len(ai.LoopTools)
	if names[len(names)-loop-1] != ai.LoadSkillName || names[len(names)-loop] != ai.ReadToolResultName {
		t.Fatalf("load_skill must sit right before the loop tools: %v", names)
	}
	if names[len(names)-loop-2] != ai.DelegateName {
		t.Fatalf("delegate must sit right before load_skill: %v", names)
	}
	var body string
	for _, skill := range ai.SkillsFor(ai.RunKindStore) {
		if skill.Name == "revisit" {
			body = skill.Body
		}
	}
	if got := model.messages[1][len(model.messages[1])-1].Content; got != body || body == "" {
		t.Fatalf("load_skill result = %q", got)
	}
	if got, want := model.messages[2][len(model.messages[2])-1].Content, "没有名为 order_checkout 的技能；可用的技能：revisit"; got != want {
		t.Fatalf("inapplicable skill result = %q, want %q", got, want)
	}
}

// 员工运行：提示里有员工运行适用的技能目录，工具列表里有 load_skill 且紧挨 LoopTools，不适用的技能得到规则错误并列出员工运行的可用名。
func TestEmployeeRunOffersSkills(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	id := insertCouponRedemption(t, shop, now)
	staff, _ := shop.Hire("小李", "002", "li01", shop.Role("发型师"))
	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: id}})
	model := &scriptedModel{turns: []ai.Message{toolTurn(ai.LoadSkillName, map[string]any{"name": "revisit"}), finalTurn("安静")}}
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if prompt := model.systemPrompt(); !strings.Contains(prompt, ai.SkillCatalog(ai.RunKindStaff)) || strings.Contains(prompt, "revisit：") {
		t.Fatalf("employee run prompt has the wrong skill catalog: %s", prompt)
	}
	names := model.toolNames(0)
	loop := len(ai.LoopTools)
	if names[len(names)-loop-1] != ai.LoadSkillName {
		t.Fatalf("load_skill must sit right before the loop tools: %v", names)
	}
	if names[len(names)-loop-2] != ai.DelegateName {
		t.Fatalf("delegate must sit right before load_skill: %v", names)
	}
	if got, want := model.messages[1][len(model.messages[1])-1].Content, "没有名为 revisit 的技能；可用的技能：groupbuy、payroll_explain"; got != want {
		t.Fatalf("inapplicable skill result = %q, want %q", got, want)
	}
}

// 技能正文里提到的工具，在它适用的门店运行和员工运行（全权限员工）的实际工具列表里都拿得到。
func TestSkillToolsAvailableInEveryRun(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	_, storeModel := runStoreWith(t, shop, now, finishTurn())
	id := insertCouponRedemption(t, shop, now)
	staff, _ := shop.Hire("小王", "003", "wang01", shop.Role("老板"))
	createRequest(t, shop, now, storeai.CreateRequestInput{StoreID: shop.Res.StoreID, ToStaffID: staff, Kind: "inform", Subject: storeai.Subject{Kind: storeai.SubjectCouponRedemption, ID: id}})
	staffModel := &scriptedModel{turns: []ai.Message{finalTurn("安静")}}
	runOnce(t, shop, now, newRunner(shop, staffModel).Run)
	offered := map[string]map[string]bool{ai.RunKindStore: {}, ai.RunKindStaff: {}}
	for kind, model := range map[string]*scriptedModel{ai.RunKindStore: storeModel, ai.RunKindStaff: staffModel} {
		for _, name := range model.toolNames(0) {
			offered[kind][name] = true
		}
	}
	quoted := regexp.MustCompile("`([a-z_]+)`")
	for _, kind := range []string{ai.RunKindStore, ai.RunKindStaff} {
		skills := ai.SkillsFor(kind)
		if len(skills) == 0 {
			t.Fatalf("run %s has no skills", kind)
		}
		for _, skill := range skills {
			for _, match := range quoted.FindAllStringSubmatch(skill.Body, -1) {
				if !offered[kind][match[1]] {
					t.Fatalf("skill %s names %q, which the %s run cannot call", skill.Name, match[1], kind)
				}
			}
		}
	}
}
