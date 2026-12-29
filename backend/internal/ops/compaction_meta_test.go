package ops_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humaecho"
	"github.com/labstack/echo/v5"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

func TestCompactionMetaValidationAndExport(t *testing.T) {
	api := humaecho.New(echo.New(), huma.DefaultConfig("test", "1"))
	reg := ops.NewRegistry(nil, api, time.Now)
	ops.Register(reg, ops.Operation[struct{}, struct{}]{
		Name: "plain_read", Summary: "普通读", Kind: ops.Read,
		Permission: ops.LoggedIn, AI: ops.AIDirect,
		Handle: func(context.Context, ops.Env, *struct{}) (*struct{}, error) { return &struct{}{}, nil },
	})
	ops.Register(reg, ops.Operation[struct{}, struct{}]{
		Name: "void_thing", Summary: "作废单据", Kind: ops.Write,
		Permission: ops.LoggedIn, AI: ops.AINone,
		Compaction: ops.CompactionMeta{Entity: "order", Invalidates: []string{"order_id", "id"}},
		Handle:     func(context.Context, ops.Env, *struct{}) (*struct{}, error) { return &struct{}{}, nil },
	})

	rules := reg.CompactionRules()
	if _, exists := rules["plain_read"]; exists {
		t.Fatal("operation without CompactionMeta should not appear in CompactionRules")
	}
	got, ok := rules["void_thing"]
	if !ok || got.Entity != "order" || len(got.Invalidates) != 2 || got.Invalidates[0] != "order_id" {
		t.Fatalf("CompactionRules[void_thing] = %+v, want order invalidates=[order_id id]", got)
	}
	// 修改返回切片副本不得污染注册表内部元数据。
	got.Invalidates[0] = "tampered"
	if reg.CompactionRules()["void_thing"].Invalidates[0] != "order_id" {
		t.Fatal("CompactionRules must return cloned slices")
	}

	invalidCases := []struct {
		name string
		meta ops.CompactionMeta
	}{
		{name: "unknown entity", meta: ops.CompactionMeta{Entity: "invoice"}},
		{name: "invalidates without entity", meta: ops.CompactionMeta{Invalidates: []string{"id"}}},
		{name: "mutates amount without entity", meta: ops.CompactionMeta{MutatesAmount: []string{"order_id"}}},
		{name: "merge keys without entity", meta: ops.CompactionMeta{MergeDropKeys: []string{"merged_id"}}},
	}
	for i, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				r := recover()
				if r == nil {
					t.Fatal("expected panic on invalid CompactionMeta")
				}
				if !strings.Contains(r.(string), "compaction entity") {
					t.Fatalf("unexpected panic: %v", r)
				}
			}()
			ops.Register(reg, ops.Operation[struct{}, struct{}]{
				Name: "bad_compaction_" + string(rune('a'+i)), Summary: "非法元数据", Kind: ops.Write,
				Permission: ops.LoggedIn, AI: ops.AINone, Compaction: tc.meta,
				Handle: func(context.Context, ops.Env, *struct{}) (*struct{}, error) { return &struct{}{}, nil },
			})
		})
	}
}
