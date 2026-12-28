package storeai_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/aimemory"
)

// 记忆工具写进去的内容：顾客姓名换成编号，同名的换成「某位顾客」，和员工同名的不动，打了码的手机号和尾号删掉；目录里也没有姓名。
func TestAIMemoryWriteReplacesCustomerNamesWithTheirIDs(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.Hire("测试员工丙", "009", "staff09", shop.Role("发型师"))
	id1 := addFakeCustomer(t, shop, fakeName1, fakePhone1, "")
	addFakeCustomer(t, shop, fakeName2, fakePhone2, "")
	addFakeCustomer(t, shop, fakeName2, "13800000003", "")
	addFakeCustomer(t, shop, "测试员工丙", "13800000004", "")
	content := fakeName1 + "改约周六，手机 138****0001，尾号 0001；" + fakeName2 + "等回电；测试员工丙跟进"
	store, model := runStoreWith(t, shop, now,
		toolTurn("memory_write", map[string]any{"path": "progress/p.md", "content": content}),
		finishTurn())
	want := "顾客（" + id1.String() + "）改约周六，手机 （手机号不记），（手机号不记）；某位顾客等回电；测试员工丙跟进"
	if got := readMemory(t, shop, store.ID, "progress/p.md"); got != want {
		t.Fatalf("progress/p.md = %q, want %q", got, want)
	}
	if index := readMemory(t, shop, store.ID, "index.md"); strings.Contains(index, fakeName1) || strings.Contains(index, fakeName2) {
		t.Fatalf("index.md keeps a customer name: %q", index)
	}
	if results := strings.Join(lastToolResults(model), "\n"); !strings.Contains(results, "顾客姓名已换成顾客编号") {
		t.Fatalf("tool results = %s", results)
	}
}

// 夜间整理写的主题页：模型回复里换回的真名和打码手机号不进主题页，也不进版本。
func TestNightlyTopicsKeepNoCustomerNamesOrPhones(t *testing.T) {
	env := newNightlyEnv(t)
	id1 := addFakeCustomer(t, env.shop, fakeName1, fakePhone1, "")
	env.addTrace(t, env.staffID, uuid.New(), correctionTrace("不对，给这位顾客别推卡", "好的"))
	env.mc.nightly = nightlyTopics(topicUpdate("topics/customers.md", "顾客忌讳", topicEntry("R1", fakeName1+" 不要推卡，手机 138****0001")))
	env.runNight(t)
	got := env.file(t, env.inbox.ID, "topics/customers.md")
	want := "# 顾客忌讳\n- 2026-11-27 顾客（" + id1.String() + "） 不要推卡，手机 （手机号不记）\n"
	if !got.exists || got.content != want {
		t.Fatalf("topic = %+v, want %q", got, want)
	}
	for _, v := range env.versions(t, env.inbox.ID, "topics/customers.md") {
		requireNoPersonalData(t, v.content, fakeName1, "138****0001")
	}
}

// 修复之前留在记忆里的姓名和手机尾号，夜间整理清掉（来源记整理）；人在后台写的不动。
func TestNightlyRemovesCustomerNamesLeftInMemory(t *testing.T) {
	env := newNightlyEnv(t)
	id1 := addFakeCustomer(t, env.shop, fakeName1, fakePhone1, "")
	meta := aimemory.MemoryMeta{Kind: aimemory.KindProgress, Source: aimemory.SourceChat}
	if err := writeMemoryMeta(env.shop, env.inbox.ID, "progress/old.md", fakeName1+"的备注，尾号0001", meta, env.day); err != nil {
		t.Fatal(err)
	}
	manual := aimemory.MemoryMeta{Kind: aimemory.KindPractice, Source: aimemory.SourceManual, Durable: true}
	if err := writeMemoryMeta(env.shop, env.inbox.ID, "notes/manual.md", fakeName1+"是老顾客", manual, env.day); err != nil {
		t.Fatal(err)
	}
	if err := writeMemoryMeta(env.shop, env.inbox.ID, "reported.md", "已告诉前台"+fakeName1+"到了", aimemory.MemoryMeta{Source: aimemory.SourceChat, Durable: true}, env.day); err != nil {
		t.Fatal(err)
	}
	env.runNight(t)
	ref := "顾客（" + id1.String() + "）"
	if got := env.file(t, env.inbox.ID, "progress/old.md"); got.content != ref+"的备注，（手机号不记）" {
		t.Fatalf("progress/old.md = %q", got.content)
	}
	if got := env.file(t, env.inbox.ID, "reported.md"); got.content != "已告诉前台"+ref+"到了" {
		t.Fatalf("reported.md = %q", got.content)
	}
	if got := env.file(t, env.inbox.ID, "notes/manual.md"); got.content != fakeName1+"是老顾客" {
		t.Fatalf("a note a person wrote was changed: %q", got.content)
	}
	if index := env.file(t, env.inbox.ID, "index.md").content; !strings.Contains(index, "progress/old.md") || strings.Contains(index, "尾号") {
		t.Fatalf("index.md = %q", index)
	}
	versions := env.versions(t, env.inbox.ID, "progress/old.md")
	if len(versions) == 0 || versions[len(versions)-1].origin != aimemory.OriginConsolidate {
		t.Fatalf("versions = %+v, want the cleanup recorded as consolidate", versions)
	}
}

// 记忆的每一份历史版本里都不能有顾客姓名：整理写的内容当场去掉姓名再落库，不能靠事后清理（事后清理会把带姓名的先写版本留在历史里）。
func requireVersionsWithoutName(t *testing.T, env *nightlyEnv, path string) {
	t.Helper()
	for _, v := range env.versions(t, env.inbox.ID, path) {
		requireNoPersonalData(t, v.content, fakeName1)
	}
}

// 核对改正的笔记正文里的顾客姓名换成编号，版本里也没有姓名。
func TestNightlyCorrectedNoteKeepsNoCustomerNames(t *testing.T) {
	env := newNightlyEnv(t)
	id1 := addFakeCustomer(t, env.shop, fakeName1, fakePhone1, "")
	run := uuid.New()
	env.writeAuto(t, env.inbox.ID, "notes/price.md", "洗剪吹 100 元", run, env.day)
	env.addTrace(t, env.staffID, run, toolTrace("洗剪吹多少钱", "洗剪吹 80 元"))
	env.mc.nightly = nightlyCorrections(map[string]any{"path": "notes/price.md", "action": "correct", "content": fakeName1 + " 洗剪吹 80 元"})
	env.runNight(t)
	if got := env.file(t, env.inbox.ID, "notes/price.md"); got.content != "顾客（"+id1.String()+"） 洗剪吹 80 元" {
		t.Fatalf("corrected note = %q", got.content)
	}
	requireVersionsWithoutName(t, env, "notes/price.md")
}

// 合并出来的新笔记正文里的顾客姓名换成编号，版本里也没有姓名。
func TestNightlyMergedNoteKeepsNoCustomerNames(t *testing.T) {
	env := newNightlyEnv(t)
	id1 := addFakeCustomer(t, env.shop, fakeName1, fakePhone1, "")
	seedNightlyNotes(t, env, true)
	env.mc.nightly = mergeReply(mergeOf([]string{"notes/a.md", "notes/b.md"}, "notes/m.md", "内容 notes/a.md\n内容 notes/b.md\n"+fakeName1+" 不要推卡", true))
	env.runNight(t)
	got := env.file(t, env.inbox.ID, "notes/m.md")
	if !got.exists || !strings.Contains(got.content, "顾客（"+id1.String()+"） 不要推卡") || env.file(t, env.inbox.ID, "notes/a.md").exists {
		t.Fatalf("merged note = %+v, want the merge applied with the name replaced", got)
	}
	requireVersionsWithoutName(t, env, "notes/m.md")
}

// 提升进 core.md 的规则里的顾客姓名换成编号，版本里也没有姓名。
func TestNightlyPromotedRuleKeepsNoCustomerNames(t *testing.T) {
	env := newNightlyEnv(t)
	id1 := addFakeCustomer(t, env.shop, fakeName1, fakePhone1, "")
	env.seedAuto(t, quoteTopic, quoteThreeDays)
	env.triggerModel(t)
	env.mc.nightly = promoteReply(promotion(fakeName1+" 报价要抹零到十位", quoteTopic, quoteDay1, quoteDay2, quoteDay3))
	env.runNight(t)
	if got := env.file(t, env.inbox.ID, "core.md"); got.content != "- 顾客（"+id1.String()+"） 报价要抹零到十位（"+quoteTopic+"）\n" {
		t.Fatalf("core.md = %q", got.content)
	}
	requireVersionsWithoutName(t, env, "core.md")
}

// 整理合并主题页（#646）时给的新标题里的顾客姓名换成编号，版本里也没有姓名。
func TestNightlyMergedTopicPageKeepsNoCustomerNames(t *testing.T) {
	env := newNightlyEnv(t)
	id1 := addFakeCustomer(t, env.shop, fakeName1, fakePhone1, "")
	env.seedTopics(t, 2)
	env.addDayRecords(t, 1, 100)
	env.mc.organize = `{"topic_merges":[{"from":["topics/t1.md","topics/t2.md"],"into":"topics/t1.md","title":"` + fakeName1 + `的做法"}]}`
	env.runNight(t)
	got := env.file(t, env.inbox.ID, "topics/t1.md")
	if !strings.HasPrefix(got.content, "# 顾客（"+id1.String()+"）的做法\n") || env.file(t, env.inbox.ID, "topics/t2.md").exists {
		t.Fatalf("merged topic = %+v, want the merge applied with the name replaced", got)
	}
	requireVersionsWithoutName(t, env, "topics/t1.md")
}
