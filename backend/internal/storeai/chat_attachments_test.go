package storeai_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/xuri/excelize/v2"
	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

func jpeg(tag string) []byte { return append([]byte("\xff\xd8\xff\xe0"), tag...) }

// upload 走真实的上传接口，返回状态码和结果。
func upload(t *testing.T, shop *optest.Shop, token, name string, data []byte) (int, map[string]any) {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, aiconversations.AttachmentsPath, &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	shop.Handler.ServeHTTP(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	return rec.Code, out
}

func mustUpload(t *testing.T, shop *optest.Shop, token, name string, data []byte) string {
	t.Helper()
	status, out := upload(t, shop, token, name, data)
	if status != http.StatusOK {
		t.Fatalf("upload %s: %d %v", name, status, out)
	}
	return out["id"].(string)
}

func readImage(t *testing.T, shop *optest.Shop, token, id string) (int, string, string) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, aiconversations.AttachmentsPath+"/"+id, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	shop.Handler.ServeHTTP(rec, req)
	raw, _ := io.ReadAll(rec.Body)
	return rec.Code, rec.Header().Get("Content-Type"), string(raw)
}

// attachmentNames 是会话里第 i 条消息带的附件名。
func attachmentNames(conversation map[string]any, i int) string {
	var names []string
	for _, a := range conversation["messages"].([]any)[i].(map[string]any)["attachments"].([]any) {
		names = append(names, a.(map[string]any)["name"].(string))
	}
	return strings.Join(names, ",")
}

func attachedMessage(t *testing.T, messages []ai.Message) ai.Message {
	t.Helper()
	for i := len(messages) - 1; i >= 0; i-- {
		if ai.IsAttachment(messages[i]) {
			return messages[i]
		}
	}
	t.Fatalf("no attachment message in %+v", messages)
	return ai.Message{}
}

func TestAttachmentsReachTheModelAfterTheStaffWords(t *testing.T) {
	model := aitest.Const("好")
	shop, now, _, token := chatShop(t, model)
	shop.Call(t, shop.Owner, "create_customer", map[string]any{"name": "王美丽"}, 200)
	first := mustUpload(t, shop, token, `C:\图\小票.png`, jpeg("一"))
	second := mustUpload(t, shop, token, "名单.csv", []byte("姓名,手机\n王美丽,13800138000\n"))
	conversationID, _ := mustSend(t, shop, token, "看看", map[string]any{"attachment_ids": []string{second, first}})
	runOnce(t, shop, now, newRunner(shop, model).Run)

	messages := model.Request(1).Messages
	at := len(messages) - 1
	attached := messages[at]
	if messages[at-1].Content != "看看" || !ai.IsAttachment(attached) {
		t.Fatalf("messages end with %q, %q", messages[at-1].Content, attached.Content)
	}
	// 类型按内容认（扩展名写的是 png），图片原字节照发；文件里的姓名和手机号照旧去标识。
	if len(attached.Images) != 1 || attached.Images[0].MediaType != "image/jpeg" || !bytes.Equal(attached.Images[0].Data, jpeg("一")) {
		t.Fatalf("images = %+v", attached.Images)
	}
	if strings.Contains(attached.Content, "王美丽") || strings.Contains(attached.Content, "13800138000") || !strings.Contains(attached.Content, "顾客A,138****8000") {
		t.Fatalf("content = %q", attached.Content)
	}
	conversation := assertSummary(t, shop, token, conversationID, "user:看看", "assistant:好")
	if got := attachmentNames(conversation, 0); got != "名单.csv,小票.png" {
		t.Fatalf("attachments = %q", got)
	}
	// 接着聊时图还在。
	mustSend(t, shop, token, "再看", map[string]any{"conversation_id": conversationID})
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if again := attachedMessage(t, model.Request(2).Messages); len(again.Images) != 1 {
		t.Fatalf("follow-up images = %d", len(again.Images))
	}
}

func TestAttachmentImageIsOnlyReadableByItsUploader(t *testing.T) {
	shop, _, _, token := chatShop(t, aitest.Const("好"))
	id := mustUpload(t, shop, token, "a.jpg", jpeg("我的"))
	file := mustUpload(t, shop, token, "a.txt", []byte("文字"))
	if status, contentType, body := readImage(t, shop, token, id); status != 200 || contentType != "image/jpeg" || body != string(jpeg("我的")) {
		t.Fatalf("own image = %d %s %q", status, contentType, body)
	}
	if _, err := staff.Bootstrap(context.Background(), shop.Pool, staff.BootstrapInput{TenantName: "别店", StoreName: "别店", OwnerName: "别老板", OwnerNumber: "001", OwnerAccount: "other", OwnerPassword: "other-password"}); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		token, id string
		want      int
	}{
		"老板":    {shop.Owner, id, 404},
		"别的租户":  {shop.MustLogin("other", "other-password"), id, 404},
		"没登录":   {"", id, 401},
		"文件没有图": {token, file, 404},
		"不存在":   {token, uuid.NewString(), 404},
		"编号不合法": {token, "abc", 404},
	} {
		if status, _, _ := readImage(t, shop, tc.token, tc.id); status != tc.want {
			t.Errorf("%s: status = %d, want %d", name, status, tc.want)
		}
	}
	if status, _ := upload(t, shop, "", "a.jpg", jpeg("x")); status != 401 {
		t.Errorf("anonymous upload = %d", status)
	}
}

func TestSendRejectsAttachmentsThatAreNotReady(t *testing.T) {
	shop, _, _, token := chatShop(t, aitest.Const("好"))
	id := mustUpload(t, shop, token, "a.jpg", jpeg("a"))
	others := mustUpload(t, shop, shop.Owner, "b.jpg", jpeg("b"))
	reject := func(name, want string, ids ...string) {
		t.Helper()
		if r := sendChat(t, shop, token, "看", map[string]any{"attachment_ids": ids}); r.Status != 409 || r.Detail() != want {
			t.Errorf("%s: %d %q", name, r.Status, r.Detail())
		}
	}
	reject("别人的", "附件已失效，请重新添加", id, others)
	reject("太多", "一句话最多带 4 个附件", id, id, id, id, id)
	if n := countRows(t, shop, `SELECT count(*) FROM ai_conversation_messages`); n != 0 {
		t.Fatalf("a rejected message was stored: %d", n)
	}
	mustSend(t, shop, token, "看", map[string]any{"attachment_ids": []string{id}})
	reject("已经发过", "附件已失效，请重新添加", id)
}

// 修改一句话时附件跟着新的那句；撤回时退回来，可以再发一次；之后几句的附件随消息删掉。
func TestReplaceAndRewindKeepTheAttachments(t *testing.T) {
	model := aitest.Const("好")
	shop, now, _, token := chatShop(t, model)
	runner := newRunner(shop, model)
	a, b := mustUpload(t, shop, token, "a.jpg", jpeg("a")), mustUpload(t, shop, token, "b.jpg", jpeg("b"))
	conversationID, first := mustSend(t, shop, token, "看", map[string]any{"attachment_ids": []string{b, a}})
	runOnce(t, shop, now, runner.Run)
	later := mustUpload(t, shop, token, "later.jpg", jpeg("later"))
	mustSend(t, shop, token, "还有", map[string]any{"conversation_id": conversationID, "attachment_ids": []string{later}})
	runOnce(t, shop, now, runner.Run)

	_, changed := mustSend(t, shop, token, "仔细看", map[string]any{"conversation_id": conversationID, "replace_message_id": first})
	runOnce(t, shop, now, runner.Run)
	if got := attachmentNames(getConversation(t, shop, token, conversationID), 0); got != "b.jpg,a.jpg" {
		t.Fatalf("after replace = %q", got)
	}
	if images := attachedMessage(t, model.Request(3).Messages).Images; len(images) != 2 {
		t.Fatalf("images after replace = %d", len(images))
	}
	if status, _, _ := readImage(t, shop, token, later); status != 404 {
		t.Fatalf("the attachment of a deleted later message is still there: %d", status)
	}

	shop.Call(t, token, "rewind_ai_conversation", map[string]any{"id": conversationID, "message_id": changed}, 200)
	mustSend(t, shop, token, "重发", map[string]any{"attachment_ids": []string{b, a}})
}

// 图片越攒越多时最早的成批换成说明，最新一句的图一定在。
func TestOldImagesLeaveTheContextInBatches(t *testing.T) {
	model := aitest.Const("好")
	shop, now, _, token := chatShop(t, model)
	runner := newRunner(shop, model)
	var conversationID string
	for round := 1; round <= 3; round++ {
		var ids []string
		for i := range 4 {
			ids = append(ids, mustUpload(t, shop, token, fmt.Sprintf("%d-%d.jpg", round, i), jpeg(fmt.Sprint(round, i))))
		}
		extra := map[string]any{"attachment_ids": ids}
		if conversationID != "" {
			extra["conversation_id"] = conversationID
		}
		conversationID, _ = mustSend(t, shop, token, fmt.Sprint("第", round, "批"), extra)
		runOnce(t, shop, now, runner.Run)
	}
	var live []int
	var notes int
	for _, m := range model.Request(3).Messages {
		if ai.IsAttachment(m) {
			live = append(live, len(m.Images))
			notes += strings.Count(m.Content, "这次没有再附上")
		}
	}
	if fmt.Sprint(live) != "[0 0 4]" || notes != 8 {
		t.Fatalf("live images = %v, notes = %d", live, notes)
	}
}

// 带了附件的话不算直接执行的授权：同样一句话，没有附件就直接办，有附件就起草。
func TestAttachmentsAlwaysDraft(t *testing.T) {
	for _, attached := range []bool{false, true} {
		t.Run(fmt.Sprint("attached=", attached), func(t *testing.T) {
			shop, queue, _ := rotationShop(t)
			_, token := shop.Hire("店长丁", "304", "manager-d", shop.Role("店长"))
			model := &scriptedModel{turns: []ai.Message{
				toolTurn(ai.ToolSearchName, map[string]any{"names": []string{"fill_rotation"}}),
				toolTurn("fill_rotation", map[string]any{"action": "rest", "staff": map[string]any{"text": "小王"}, "minutes": 20}),
				finalTurn("好了"),
			}}
			shop.SetAIModel(model)
			extra := map[string]any{}
			want := "resting"
			if attached {
				extra["attachment_ids"] = []string{mustUpload(t, shop, token, "a.jpg", jpeg("a"))}
				want = "waiting"
			}
			conversationID, _ := mustSend(t, shop, token, "小王先休息二十分钟", extra)
			runner := newRunner(shop, model)
			runner.Classifier = func() ai.Model {
				return aitest.Const(`{"decision":"allow","quote":"小王先休息二十分钟"}`)
			}
			runOnce(t, shop, at("2026-11-27", 10, 0), runner.Run)
			if got := rotationStatus(t, shop, queue); got != want {
				t.Fatalf("status = %s, want %s", got, want)
			}
			messages := getConversation(t, shop, token, conversationID)["messages"].([]any)
			if drafts := messages[len(messages)-1].(map[string]any)["drafts"].([]any); (len(drafts) == 1) != attached {
				t.Fatalf("drafts = %v", drafts)
			}
		})
	}
}

// 补充的话和先前的话算同一轮：哪一句带了附件，都只起草。
func TestAttachmentsAlwaysDraftWithSteeredWords(t *testing.T) {
	for name, tc := range map[string]struct {
		first, steered string
		attachFirst    bool
	}{
		"补的话带附件":  {"小王先休息二十分钟", "照这张办", false},
		"先前的话带附件": {"看看这张", "小王先休息二十分钟", true},
	} {
		t.Run(name, func(t *testing.T) {
			shop, queue, _ := rotationShop(t)
			_, token := shop.Hire("店长丁", "304", "manager-d", shop.Role("店长"))
			attach := func(conversationID string, on bool) map[string]any {
				extra := map[string]any{}
				if conversationID != "" {
					extra["conversation_id"] = conversationID
				}
				if on {
					extra["attachment_ids"] = []string{mustUpload(t, shop, token, "a.jpg", jpeg("a"))}
				}
				return extra
			}
			var conversationID string
			model := aitest.NewModel(func(_ context.Context, call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
				switch call {
				case 1:
					mustSend(t, shop, token, tc.steered, attach(conversationID, !tc.attachFirst))
					return toolTurn(ai.ToolSearchName, map[string]any{"names": []string{"fill_rotation"}}), nil
				case 2:
					return toolTurn("fill_rotation", map[string]any{"action": "rest", "staff": map[string]any{"text": "小王"}, "minutes": 20}), nil
				}
				return finalTurn("好了"), nil
			})
			shop.SetAIModel(model)
			conversationID, _ = mustSend(t, shop, token, tc.first, attach("", tc.attachFirst))
			runner := newRunner(shop, model)
			runner.Classifier = func() ai.Model { return directClassifierModel("小王先休息二十分钟") }
			runOnce(t, shop, at("2026-11-27", 10, 0), runner.Run)
			if got := rotationStatus(t, shop, queue); got != "waiting" {
				t.Fatalf("status = %s, want waiting", got)
			}
			messages := getConversation(t, shop, token, conversationID)["messages"].([]any)
			if drafts := messages[len(messages)-1].(map[string]any)["drafts"].([]any); len(drafts) != 1 {
				t.Fatalf("drafts = %v", drafts)
			}
		})
	}
}

func TestSteeredAttachmentsJoinTheRunningAnswer(t *testing.T) {
	var shop *optest.Shop
	var token, conversationID string
	var now time.Time
	model := aitest.NewModel(func(_ context.Context, call int, _ []ai.Message, _ []ops.Tool) (ai.Message, error) {
		if call == 1 {
			shop.SetNow(now.Add(time.Second))
			mustSend(t, shop, token, "还有这张", map[string]any{"conversation_id": conversationID, "attachment_ids": []string{mustUpload(t, shop, token, "a.jpg", jpeg("a"))}})
			return toolTurn("get_store", map[string]any{}), nil
		}
		return finalTurn("看到了"), nil
	})
	shop, now, _, token = chatShop(t, model)
	conversationID, _ = mustSend(t, shop, token, "查一下", nil)
	runOnceClock(t, shop, func() time.Time { return now.Add(time.Second) }, newRunner(shop, model).Run)
	if images := attachedMessage(t, model.Request(2).Messages).Images; len(images) != 1 {
		t.Fatalf("images = %d", len(images))
	}
}

func excelFile(t *testing.T, fill func(f *excelize.File)) []byte {
	t.Helper()
	f := excelize.NewFile()
	fill(f)
	var out bytes.Buffer
	if err := f.Write(&out); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestFilesBecomeText(t *testing.T) {
	model := aitest.Const("好")
	shop, now, _, token := chatShop(t, model)
	gbk, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("项目,价格\n剪发,68\n"))
	if err != nil {
		t.Fatal(err)
	}
	sheets := excelFile(t, func(f *excelize.File) {
		_ = f.SetSheetName("Sheet1", "价目")
		_ = f.SetSheetRow("价目", "A1", &[]any{"项目", "价格"})
		_ = f.SetSheetRow("价目", "A3", &[]any{"染发\n全头", 388})
		_, _ = f.NewSheet("空表")
	})
	for name, tc := range map[string]struct {
		data []byte
		want string
	}{
		"国标.csv":  {gbk, "剪发,68"},
		"带头.TXT":  {[]byte("\xef\xbb\xbf第一行"), "：\n第一行"},
		"价目.xlsx": {sheets, "工作表「价目」：\n项目\t价格\n染发 全头\t388"},
	} {
		mustSend(t, shop, token, "看", map[string]any{"attachment_ids": []string{mustUpload(t, shop, token, name, tc.data)}})
		runOnce(t, shop, now, newRunner(shop, model).Run)
		content := attachedMessage(t, model.Request(model.Calls()).Messages).Content
		if !strings.Contains(content, tc.want) || strings.Contains(content, "空表") || strings.Contains(content, "只有前面一部分") {
			t.Errorf("%s: %q", name, content)
		}
	}
	// 太长的只读前面一部分，员工和模型都知道。
	status, out := upload(t, shop, token, "长.txt", []byte(strings.Repeat("字", 16001)))
	if status != 200 || out["truncated"] != true {
		t.Fatalf("long file = %d %v", status, out)
	}
	mustSend(t, shop, token, "看", map[string]any{"attachment_ids": []string{out["id"].(string)}})
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if content := attachedMessage(t, model.Request(model.Calls()).Messages).Content; !strings.Contains(content, "只有前面一部分") || strings.Count(content, "字") > 16010 {
		t.Fatalf("long content not marked: %d", len(content))
	}
}

func TestUploadRejectsWhatItCannotRead(t *testing.T) {
	shop, _, _, token := chatShop(t, aitest.Const("好"))
	const unsupported = "只能发图片（JPG、PNG、WebP）、Excel（.xlsx）、CSV 和文本文件"
	for name, tc := range map[string]struct {
		file string
		data []byte
		want string
	}{
		"改了扩展名的程序": {"a.jpg", []byte("MZ\x00\x01"), unsupported},
		"PDF":      {"a.pdf", []byte("%PDF-1.4"), unsupported},
		"旧 Excel":  {"a.xls", []byte("\xd0\xcf\x11\xe0"), "旧格式的 Excel（.xls）读不了，请另存为 .xlsx 再发"},
		"坏 Excel":  {"a.xlsx", []byte("PK\x03\x04坏的"), "读不出这份 Excel，请确认文件没有损坏、没有加密码"},
		"二进制文本":    {"a.txt", []byte("a\x00b"), "读不出文件里的文字"},
		"空文件":      {"a.txt", []byte(" \n"), "文件是空的"},
		"空 Excel":  {"a.xlsx", excelFile(t, func(*excelize.File) {}), "文件是空的"},
		"图太大":      {"a.jpg", jpeg(strings.Repeat("x", aiconversations.MaxImageBytes)), "图片超过 2 MB，请缩小后再发"},
		"文件太大":     {"a.txt", bytes.Repeat([]byte("x"), aiconversations.MaxFileBytes+1), "文件超过 5 MB"},
		"远超上限":     {"a.txt", bytes.Repeat([]byte("x"), aiconversations.MaxFileBytes+2<<20), "文件超过 5 MB"},
	} {
		status, out := upload(t, shop, token, tc.file, tc.data)
		if status != 422 || out["detail"] != tc.want {
			t.Errorf("%s: %d %v", name, status, out)
		}
	}
	if n := countRows(t, shop, `SELECT count(*) FROM ai_message_attachments`); n != 0 {
		t.Fatalf("stored %d rejected attachments", n)
	}
}

func TestPickedSkillIsReadFirst(t *testing.T) {
	model := aitest.Const("好")
	shop, now, _, token := chatShop(t, model)
	proposal := shop.Call(t, shop.Owner, "propose_store_skill", map[string]any{"title": "晚班（周末）收尾", "summary": "周末晚班怎么收尾", "runs": []string{"chat"}, "body": "先扫地再关灯。"}, 200).Body
	shop.Call(t, shop.Owner, "approve_store_skill", map[string]any{"id": proposal["id"]}, 200)
	list := shop.Call(t, token, "list_ai_skills", map[string]any{}, 200).Body["skills"].([]any)
	last := list[len(list)-1].(map[string]any)
	builtin := list[0].(map[string]any)
	if len(list) != len(ai.SkillsFor(ai.RunKindChat))+1 || last["title"] != "晚班（周末）收尾" || last["store"] != true || builtin["title"] != "售后处理" || builtin["store"] != false {
		t.Fatalf("skills = %v", list)
	}

	conversationID, messageID := mustSend(t, shop, token, "帮我看看", map[string]any{"skill": last["name"]})
	runOnce(t, shop, now, newRunner(shop, model).Run)
	intro := "user:【用技能】晚班（周末）收尾（" + last["name"].(string) + "）：先用 load_skill 读它，再按它办。\n"
	if asked := userAssistantLines(model.Request(1).Messages); !sameStrings(asked, []string{intro + "帮我看看"}) {
		t.Fatalf("asked = %q", asked)
	}
	conversation := assertSummary(t, shop, token, conversationID, "user:帮我看看", "assistant:好")
	if got := conversation["messages"].([]any)[0].(map[string]any)["skill"]; got != "晚班（周末）收尾" {
		t.Fatalf("skill = %v", got)
	}
	// 修改这句话时技能还在。
	mustSend(t, shop, token, "再细一点", map[string]any{"conversation_id": conversationID, "replace_message_id": messageID})
	runOnce(t, shop, now, newRunner(shop, model).Run)
	if asked := userAssistantLines(model.Request(2).Messages); !sameStrings(asked, []string{intro + "再细一点"}) {
		t.Fatalf("asked after replace = %q", asked)
	}
	if r := sendChat(t, shop, token, "看", map[string]any{"skill": "没有的"}); r.Status != 409 || r.Detail() != "这个技能已经停用，请重新选" {
		t.Fatalf("unknown skill: %d %q", r.Status, r.Detail())
	}
	if r := sendChat(t, shop, token, strings.Repeat("长", 4000), map[string]any{"skill": "schedule"}); r.Status != 422 || !strings.Contains(r.Detail(), "单条消息最多 4000 字") {
		t.Fatalf("too long with a skill: %d %q", r.Status, r.Detail())
	}
}
