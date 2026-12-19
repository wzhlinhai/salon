package ai_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
)

// staffBook 是带员工名单的账本：称呼模式命中本店员工姓名和别名的放行。
type staffBook struct {
	fakeBook
	staff []string
	asked int
}

func (b *staffBook) StaffNames(context.Context) ([]string, error) {
	b.asked++
	return b.staff, nil
}

func chatTool(t *testing.T, book ai.CodeBook, inner *recordingModel, content string) ai.Message {
	t.Helper()
	model := ai.Deidentify(inner, book)
	if _, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleTool, Content: content}}, nil); err != nil {
		t.Fatal(err)
	}
	return inner.got[len(inner.got)-1][0]
}

func TestDeidentifyCustomerAliasBecomesTheSameCode(t *testing.T) {
	id := uuid.New()
	book := &fakeBook{codes: []ai.CustomerCode{{ID: id, Code: "顾客A", Name: "测试顾客甲", Aliases: []string{"张姐", "大波浪"}}}}
	inner := &recordingModel{reply: ai.Message{Role: ai.RoleAssistant, Content: "好的，顾客A下周来"}}
	model := ai.Deidentify(inner, book)
	reply, err := model.Chat(context.Background(), []ai.Message{
		{Role: ai.RoleTool, Content: "备注：张姐说周五来；大波浪要染发；测试顾客甲没有迟到"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sent := inner.got[0][0].Content
	if strings.Contains(sent, "张姐") || strings.Contains(sent, "大波浪") || strings.Contains(sent, "测试顾客甲") {
		t.Errorf("alias or name reached the model: %q", sent)
	}
	if strings.Count(sent, "顾客A") != 3 || strings.Contains(sent, "人物") {
		t.Errorf("alias should become the customer's code, not a person placeholder: %q", sent)
	}
	if reply.Content != "好的，测试顾客甲下周来" {
		t.Errorf("reply = %q, want the code restored to the real name", reply.Content)
	}
}

func TestDeidentifyNamelessCustomerRestoresToFirstAlias(t *testing.T) {
	book := &fakeBook{codes: []ai.CustomerCode{{ID: uuid.New(), Code: "顾客A", Aliases: []string{"大波浪", "卷发妹"}}}}
	inner := &recordingModel{reply: ai.Message{Role: ai.RoleAssistant, Content: "顾客A到店了"}}
	model := ai.Deidentify(inner, book)
	reply, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleTool, Content: "卷发妹来过"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if inner.got[0][0].Content != "顾客A来过" {
		t.Errorf("sent = %q", inner.got[0][0].Content)
	}
	if reply.Content != "大波浪到店了" {
		t.Errorf("reply = %q", reply.Content)
	}
}

func TestDeidentifyMasksHonorificNamesAndRestoresThem(t *testing.T) {
	inner := &recordingModel{reply: ai.Message{
		Role: ai.RoleAssistant, Content: "人物A和人物B都记下了，人物C不认识",
		ToolCalls: []ai.ToolCall{{ID: "1", Name: "x", Arguments: `{"q":"人物A"}`}},
	}}
	book := &staffBook{}
	model := ai.Deidentify(inner, book)
	reply, err := model.Chat(context.Background(), []ai.Message{
		{Role: ai.RoleTool, Content: "李姐介绍了小王，王哥、老赵、刘老师也来过；李姐又来了"},
		{Role: ai.RoleAssistant, Content: "问过李姐", ToolCalls: []ai.ToolCall{{ID: "0", Name: "y", Arguments: `{"q":"老赵"}`}}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sent := inner.got[0]
	for _, real := range []string{"李姐", "小王", "王哥", "老赵", "刘老师"} {
		if strings.Contains(sent[0].Content, real) || strings.Contains(sent[1].Content, real) || strings.Contains(sent[1].ToolCalls[0].Arguments, real) {
			t.Errorf("%q reached the model: %+v", real, sent)
		}
	}
	if sent[0].Content != "人物A介绍了人物B，人物C、人物D、人物E也来过；人物A又来了" {
		t.Errorf("placeholders = %q", sent[0].Content)
	}
	if sent[1].Content != "问过人物A" || sent[1].ToolCalls[0].Arguments != `{"q":"人物D"}` {
		t.Errorf("same name must map to the same placeholder: %+v", sent[1])
	}
	if reply.Content != "李姐和小王都记下了，王哥不认识" {
		t.Errorf("reply = %q", reply.Content)
	}
	if reply.ToolCalls[0].Arguments != `{"q":"李姐"}` {
		t.Errorf("tool arguments = %q", reply.ToolCalls[0].Arguments)
	}
}

func TestDeidentifyLetsStoreStaffThrough(t *testing.T) {
	book := &staffBook{staff: []string{"小李", "王姐", "测试老师傅"}}
	inner := &recordingModel{}
	got := chatTool(t, book, inner, "小李给王姐的朋友李姐做了造型")
	if got.Content != "小李给王姐的朋友人物A做了造型" {
		t.Errorf("staff names must pass and others be masked: %q", got.Content)
	}
	if book.asked != 1 {
		t.Errorf("StaffNames asked %d times, want once", book.asked)
	}
}

func TestDeidentifyDoesNotAskStaffWithoutHonorifics(t *testing.T) {
	book := &staffBook{staff: []string{"小李"}}
	chatTool(t, book, &recordingModel{}, "今天做了染发，价格 188 元")
	if book.asked != 0 {
		t.Errorf("StaffNames asked %d times with nothing to match", book.asked)
	}
}

func TestDeidentifyLeavesCommonWordsAlone(t *testing.T) {
	text := "小票上写着：老板说两小时后取，老顾客和老公一起来，小时候的照片，老师傅，小于号，小段时间，小龙虾，小苏打，小高潮，小姐姐，大哥，老人，小程序，小范围，小毛巾，老毛病，小任务，小钱包，小马尾，小孙子，老马路，小刘海，小黄瓜，老陈醋，小熊猫，小汤圆，小胡同，小马甲，小贺卡，小毛病"
	got := chatTool(t, &staffBook{}, &recordingModel{}, text)
	if got.Content != text {
		t.Errorf("common words changed:\n got %q\nwant %q", got.Content, text)
	}
}

// #726：员工原话不再豁免；称呼式人名照常换成占位（回复里还原），顾客姓名和手机号同样处理。
func TestDeidentifyMasksEmployeeWordsHonorificsToo(t *testing.T) {
	inner := &recordingModel{reply: ai.Message{Role: ai.RoleAssistant, Content: "已记下人物A"}}
	model := ai.Deidentify(inner, &staffBook{})
	words := "李姐今天来"
	reply, err := model.Chat(context.Background(), []ai.Message{{Role: ai.RoleUser, Content: words}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if inner.got[0][0].Content != "人物A今天来" || strings.Contains(inner.got[0][0].Content, "李姐") {
		t.Errorf("employee words not de-identified: %q", inner.got[0][0].Content)
	}
	if reply.Content != "已记下李姐" {
		t.Errorf("reply not restored: %q", reply.Content)
	}
}

func TestDeidentifyRestoresPlaceholdersAcrossStreamChunks(t *testing.T) {
	inner := &recordingModel{
		reply: ai.Message{Role: ai.RoleAssistant, Content: "人物A好"},
		text:  []string{"请问人", "物", "A好，顾", "客B也"},
	}
	book := &staffBook{fakeBook: fakeBook{codes: []ai.CustomerCode{{ID: uuid.New(), Code: "顾客B", Name: "测试顾客乙"}}}}
	var shown strings.Builder
	ctx := ai.WithDelta(context.Background(), func(text string) { shown.WriteString(text) })
	if _, err := ai.Deidentify(inner, book).Chat(ctx, []ai.Message{{Role: ai.RoleTool, Content: "李姐来过"}}, nil); err != nil {
		t.Fatal(err)
	}
	if shown.String() != "请问李姐好，测试顾客乙也" {
		t.Errorf("streamed = %q", shown.String())
	}
}

// 追踪里放的工具参数和结果也走称呼占位（#618 合进 #619 的追踪）：「李姐」「老赵」不进追踪正文。
func TestHideForTraceMasksHonorificNames(t *testing.T) {
	model := ai.Deidentify(&recordingModel{}, &staffBook{})
	hider, ok := model.(interface {
		HideForTrace(context.Context, string, bool) (string, bool)
	})
	if !ok {
		t.Fatal("de-identified model does not hide for trace")
	}
	for _, args := range []bool{true, false} {
		got, ok := hider.HideForTrace(context.Background(), `{"q":"李姐"} 老赵也来过`, args)
		if !ok || strings.Contains(got, "李姐") || strings.Contains(got, "老赵") || !strings.Contains(got, "人物A") {
			t.Errorf("args=%v: HideForTrace = %q, %v", args, got, ok)
		}
	}
}
