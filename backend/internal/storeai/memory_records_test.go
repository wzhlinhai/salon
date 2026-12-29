package storeai_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
)

// 夜间提炼（#604）经 storeai.Runner 外发去标识的集成测试；纯记录加载与整理测试已迁入 internal/aimemory。

// 一轮员工纠正了做法的对话。
func correctionTrace(words, answer string) []ai.Message {
	return []ai.Message{
		{Role: ai.RoleSystem, Content: "系统提示"},
		{Role: ai.RoleUser, Content: words},
		{Role: ai.RoleAssistant, Content: answer},
	}
}

// 一轮有一次工具报错的对话（员工的话和报错都在）。
func failedToolTrace(words string) []ai.Message {
	return []ai.Message{
		{Role: ai.RoleUser, Content: words},
		{Role: ai.RoleAssistant, ToolCalls: []ai.ToolCall{{ID: "c1", Name: "lookup_price", Arguments: `{"item":"洗剪吹"}`}}},
		{Role: ai.RoleTool, ToolCallID: "c1", Content: "查询失败：参数不对", Failed: true},
		{Role: ai.RoleAssistant, Content: "抱歉，没查到"},
	}
}

// 记录送模型前去标识：顾客姓名和手机号都不在输入里。
func TestNightlyRecordsAreDeidentified(t *testing.T) {
	env := newNightlyEnv(t)
	addFakeCustomer(t, env.shop, fakeName1, fakePhone1, "")
	env.addTrace(t, env.staffID, uuid.New(), correctionTrace("不对，"+fakeName1+"（"+fakePhone1+"）的单不用抹零", "好的"))
	env.runNight(t)
	if env.mc.count("nightly") != 1 {
		t.Fatalf("nightly model calls = %d, want 1", env.mc.count("nightly"))
	}
	sent := env.mc.lastUser("nightly")
	requireNoPersonalData(t, sent, fakeName1, fakePhone1)
	if !strings.Contains(sent, "不用抹零") {
		t.Fatalf("the record did not reach the model: %q", sent)
	}
}

// 没有单独的记忆模型时，夜间整理退回主模型，请求同样要去标识。
func TestNightlyFallsBackToTheMainModelDeidentified(t *testing.T) {
	env := newNightlyEnv(t)
	env.runner.Classifier = nil
	env.runner.Model = func() ai.Model { return env.mc }
	addFakeCustomer(t, env.shop, fakeName1, fakePhone1, "")
	env.addTrace(t, env.staffID, uuid.New(), correctionTrace("不对，"+fakeName1+"（"+fakePhone1+"）的单不用抹零", "好的"))
	env.runNight(t)
	if env.mc.count("nightly") != 1 {
		t.Fatalf("nightly model calls = %d, want 1 through the main model", env.mc.count("nightly"))
	}
	requireNoPersonalData(t, env.mc.lastUser("nightly"), fakeName1, fakePhone1)
}
