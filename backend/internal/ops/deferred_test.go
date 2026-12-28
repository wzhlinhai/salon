package ops_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humaecho"
	"github.com/google/uuid"
	"github.com/labstack/echo/v5"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

func TestDeferredOperationValidationAndChatToolsPropagation(t *testing.T) {
	api := humaecho.New(echo.New(), huma.DefaultConfig("test", "1"))
	reg := ops.NewRegistry(nil, api, time.Now)
	ops.Register(reg, ops.Operation[struct{}, struct{}]{
		Name: "read_default", Summary: "默认读", Kind: ops.Read,
		Permission: ops.LoggedIn, AI: ops.AIDirect,
		Handle: func(context.Context, ops.Env, *struct{}) (*struct{}, error) { return &struct{}{}, nil },
	})
	ops.Register(reg, ops.Operation[struct{}, struct{}]{
		Name: "read_deferred", Summary: "按需读", Kind: ops.Read,
		Permission: ops.LoggedIn, AI: ops.AIDirect, Deferred: true,
		Handle: func(context.Context, ops.Env, *struct{}) (*struct{}, error) { return &struct{}{}, nil },
	})

	caller := ops.Caller{TenantID: uuid.New(), StoreID: uuid.New(), StaffID: uuid.New(), Owner: true, Channel: ops.ChannelAI}
	byName := map[string]ops.Tool{}
	for _, tool := range reg.ChatTools(caller) {
		byName[tool.Name] = tool
	}
	if byName["read_default"].Deferred {
		t.Fatal("read_default should not be deferred")
	}
	if !byName["read_deferred"].Deferred {
		t.Fatal("read_deferred should propagate Deferred=true to ChatTools")
	}

	invalidCases := []struct {
		name string
		op   ops.Operation[struct{}, struct{}]
	}{
		{
			name: "write operation cannot be Deferred",
			op: ops.Operation[struct{}, struct{}]{
				Name: "bad_write_deferred", Summary: "写操作", Kind: ops.Write,
				Permission: ops.LoggedIn, AI: ops.AIDraft, RiskTier: ops.TierStandard, Deferred: true,
				Handle: func(context.Context, ops.Env, *struct{}) (*struct{}, error) { return &struct{}{}, nil },
			},
		},
		{
			name: "AINone read cannot be Deferred",
			op: ops.Operation[struct{}, struct{}]{
				Name: "bad_hidden_deferred", Summary: "隐藏读", Kind: ops.Read,
				Permission: ops.LoggedIn, AI: ops.AINone, Deferred: true,
				Handle: func(context.Context, ops.Env, *struct{}) (*struct{}, error) { return &struct{}{}, nil },
			},
		},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				r := recover()
				if r == nil {
					t.Fatal("expected panic on invalid Deferred declaration")
				}
				if !strings.Contains(r.(string), "Deferred") {
					t.Fatalf("unexpected panic: %v", r)
				}
			}()
			ops.Register(reg, tc.op)
		})
	}
}
