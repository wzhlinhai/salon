package aiconversations_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

var fakePNG = []byte("\x89PNG\r\n\x1a\nfake-image-bytes")

func seedImage(t *testing.T, s *optest.Shop, caller ops.Caller, conversation uuid.UUID, title string) uuid.UUID {
	t.Helper()
	tx := dbtest.AppTx(t, s.Pool, caller.TenantID)
	id, err := dbgen.New(tx).InsertAIAnalysisImage(context.Background(), dbgen.InsertAIAnalysisImageParams{
		TenantID: caller.TenantID, StoreID: caller.StoreID, ConversationID: conversation, Title: title, Png: fakePNG, CreatedAt: pgtypeStamp(time.Now()),
	})
	if err != nil {
		t.Fatal(err)
	}
	dbtest.Commit(t, tx)
	return id
}

func getImage(t *testing.T, server *httptest.Server, token string, conversation, image string) (int, string, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/ai/conversations/"+conversation+"/images/"+image, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), string(body)
}

// 读图：只有会话本人读得到；别人的会话、别的会话里的图、别的租户和没登录都读不到。
func TestAnalysisImageReadPermissions(t *testing.T) {
	s := optest.OpenShop(t)
	server := httptest.NewServer(s.Handler)
	t.Cleanup(server.Close)
	owner := s.MustCaller(s.Owner)
	_, otherToken := s.Hire("小王", "003", "wang01", s.Role("店长"))
	mine := seedConversation(t, s, owner, "分析", time.Now(), []seedMessage{{role: "user", content: "画个图", at: time.Now()}})
	another := seedConversation(t, s, owner, "另一个", time.Now(), []seedMessage{{role: "user", content: "别的", at: time.Now()}})
	image := seedImage(t, s, owner, mine, "染发复购率")

	status, contentType, body := getImage(t, server, s.Owner, mine.String(), image.String())
	if status != http.StatusOK || contentType != "image/png" || body != string(fakePNG) {
		t.Fatalf("owner read = %d %q %q", status, contentType, body)
	}
	for name, tc := range map[string]struct {
		token, conversation, image string
		want                       int
	}{
		"别的员工":    {otherToken, mine.String(), image.String(), http.StatusNotFound},
		"图属于别的会话": {s.Owner, another.String(), image.String(), http.StatusNotFound},
		"图不存在":    {s.Owner, mine.String(), uuid.NewString(), http.StatusNotFound},
		"会话编号不合法": {s.Owner, "abc", image.String(), http.StatusNotFound},
		"图编号不合法":  {s.Owner, mine.String(), "abc", http.StatusNotFound},
		"没登录":     {"", mine.String(), image.String(), http.StatusUnauthorized},
		"会话不存在":   {s.Owner, uuid.NewString(), image.String(), http.StatusNotFound},
	} {
		if status, _, _ := getImage(t, server, tc.token, tc.conversation, tc.image); status != tc.want {
			t.Errorf("%s: status = %d, want %d", name, status, tc.want)
		}
	}
	// 另一个租户的老板拿着编号也读不到。
	if _, err := staff.Bootstrap(context.Background(), s.Pool, staff.BootstrapInput{TenantName: "别店", StoreName: "别店", OwnerName: "别老板", OwnerNumber: "001", OwnerAccount: "other", OwnerPassword: "other-password"}); err != nil {
		t.Fatal(err)
	}
	foreignToken := s.MustLogin("other", "other-password")
	if status, _, _ := getImage(t, server, foreignToken, mine.String(), image.String()); status != http.StatusNotFound {
		t.Errorf("other tenant: status = %d, want 404", status)
	}
}

// 旧图（#556 存的、没有分析记录）仍能读，也随会话一起删；会话详情不再有会话级的图列表。
func TestLegacyAnalysisImagesStillReadableAndDeletedWithTheConversation(t *testing.T) {
	s := optest.OpenShop(t)
	server := httptest.NewServer(s.Handler)
	t.Cleanup(server.Close)
	owner := s.MustCaller(s.Owner)
	conversation := seedConversation(t, s, owner, "分析", time.Now(), []seedMessage{{role: "user", content: "画个图", at: time.Now()}})
	image := seedImage(t, s, owner, conversation, "染发复购率")

	if status, _, body := getImage(t, server, s.Owner, conversation.String(), image.String()); status != http.StatusOK || body != string(fakePNG) {
		t.Fatalf("legacy image read = %d %q", status, body)
	}
	detail := call(t, s, s.Owner, "get_ai_conversation", map[string]any{"id": conversation}).Body
	if _, has := detail["images"]; has {
		t.Errorf("conversation detail still has a conversation-level images list: %v", detail["images"])
	}
	messages := detail["messages"].([]any)
	call(t, s, s.Owner, "rewind_ai_conversation", map[string]any{"id": conversation, "message_id": messages[0].(map[string]any)["id"]})
	if dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_conversations", "") != 0 || dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_analysis_images", "") != 0 {
		t.Fatalf("conversations = %d, images = %d, want both deleted", dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_conversations", ""), dbtest.Count(t, s.Pool, s.Res.TenantID, "ai_analysis_images", ""))
	}
}
