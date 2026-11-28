package ops_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// AfterCommit 的回调在事务提交之后按登记顺序各调用一次；回滚时不调用。
func TestAfterCommitRunsAfterCommitOnly(t *testing.T) {
	s := optest.OpenShop(t)
	mux, api := humatest.New(t)
	r := ops.NewRegistry(s.Pool, api, time.Now)
	c := s.MustCaller(s.Owner)
	for _, commit := range []bool{true, false} {
		name := "after_commit_rolled_back"
		if commit {
			name = "after_commit_committed"
		}
		var created uuid.UUID
		var calls []string
		visible := map[string]bool{}
		ops.Register(r, ops.Operation[in, out]{Name: name, Kind: ops.Write, Permission: ops.LoggedIn, AI: ops.AIDraft, Handle: func(ctx context.Context, env ops.Env, _ *in) (*out, error) {
			st, err := env.Q.CreateStore(ctx, dbgen.CreateStoreParams{TenantID: env.Caller.TenantID, Name: name})
			if err != nil {
				return nil, err
			}
			created = st.ID
			for _, label := range []string{"first", "second"} {
				env.AfterCommit(func() {
					calls = append(calls, label)
					tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
					var exists bool
					err := tx.QueryRow(context.Background(), "SELECT EXISTS(SELECT 1 FROM stores WHERE id=$1)", created).Scan(&exists)
					dbtest.Rollback(t, tx)
					if err != nil {
						t.Error(err)
					}
					visible[label] = exists
				})
			}
			if commit {
				return &out{}, nil
			}
			return nil, ops.Rule("回滚")
		}})
		req := httptest.NewRequest(http.MethodPost, ops.PathPrefix+name, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(ops.WithCaller(req.Context(), c))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if commit {
			if rec.Code != http.StatusOK || len(calls) != 2 || calls[0] != "first" || calls[1] != "second" || !visible["first"] || !visible["second"] {
				t.Fatalf("committed: status %d calls %v visible %v", rec.Code, calls, visible)
			}
			continue
		}
		// rejection-detail: 回滚用例只借 409 触发回滚，提示文字由 TestCommitRuleKeepsWrites 断言。
		if rec.Code != http.StatusConflict || len(calls) != 0 {
			t.Fatalf("rolled back: status %d calls %v", rec.Code, calls)
		}
	}
}
