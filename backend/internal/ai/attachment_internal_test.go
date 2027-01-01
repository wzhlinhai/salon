package ai

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func photo(content string) Message {
	return Message{Role: RoleUser, Content: AttachmentPrefix + content, Images: []Image{{MediaType: "image/png", Data: []byte("图")}}}
}

func TestImagesGoOutAsDataURIs(t *testing.T) {
	raw, err := json.Marshal(toOpenAIMessages([]Message{photo("看"), {Role: RoleUser, Content: "字"}}))
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"content":[{"text":"【附件】看","type":"text"},{"image_url":{"url":"data:image/png;base64,5Zu+"},"type":"image_url"}],"role":"user"},{"content":"字","role":"user"}]`
	if string(raw) != want {
		t.Fatalf("request = %s", raw)
	}
	// 会话存档和调用过程里不带图片。
	if stored, _ := json.Marshal(photo("看")); strings.Contains(strings.ToLower(string(stored)), "image") {
		t.Fatalf("stored = %s", stored)
	}
}

// 看图回答的数字核对不了：不打回，在末尾请员工对照原图；没有图时照旧打回。
func TestNumbersReadFromAnImageAreMarkedNotBounced(t *testing.T) {
	model := &numberModel{replies: []Message{say("小票上是 128 元。")}}
	answer := askNumbers(t, numberChat(model, reportResult), Message{Role: RoleUser, Content: "多少钱"}, photo("小票"))
	if model.calls() != 1 || answer.Reply != "小票上是 128 元。\n\n"+ImageNumbersMarker+"128" {
		t.Fatalf("calls = %d, reply = %q", model.calls(), answer.Reply)
	}
	facts := NewNumberFacts()
	facts.AddHistory([]Message{{Role: RoleAssistant, Content: answer.Reply}}, true, nil)
	if got := facts.Check("一共 128 元").Numbers(); len(got) != 1 {
		t.Fatalf("an unchecked number became a fact: %v", got)
	}
}

// 压缩时附件和它的那句话总在同一边；请求落进摘要范围时，图片跟着请求原样留下。
func TestCompactionKeepsAttachmentsWithTheirWords(t *testing.T) {
	long := strings.Repeat("长", 3000)
	messages := []Message{
		{Role: RoleUser, Content: "早先"}, {Role: RoleAssistant, Content: "嗯"},
		{Role: RoleUser, Content: "照这张开单"}, photo("单子"), {Role: RoleAssistant, Content: "看到了"},
	}
	if cut := findCutMessages(messages, 0, 2); cut != 2 {
		t.Fatalf("cut = %d, want 2 (not between the words and the attachment)", cut)
	}
	if cut := findCut(messages, 0, imageTokens); cut != 2 {
		t.Fatalf("cut by tokens = %d, want 2", cut)
	}
	messages = append(messages, say(long), say(long), say(long), say(long), say(long))
	model := &numberModel{replies: []Message{say("摘要")}}
	out, compaction, err := (&Compactor{Model: model}).Force(context.Background(), messages)
	if err != nil || compaction == nil {
		t.Fatalf("compaction = %v, err = %v", compaction, err)
	}
	if out[1].Content != "照这张开单" || !IsAttachment(out[2]) || len(out[2].Images) != 1 {
		t.Fatalf("kept = %+v", out[:3])
	}
}
