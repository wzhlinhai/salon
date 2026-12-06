package platformconn_test

import (
	"context"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/platformconn"
)

func TestConnectedPlatformsAndLoginURL(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	got, err := f.svc.ConnectedPlatforms(ctx, f.Res.TenantID, f.Res.StoreID)
	if err != nil || len(got) != 0 {
		t.Fatalf("没连接时 = %v, %v", got, err)
	}
	f.connect(t, "dianping", "111")
	f.connect(t, "meituan", "222")
	got, err = f.svc.ConnectedPlatforms(ctx, f.Res.TenantID, f.Res.StoreID)
	if err != nil || len(got) != 2 || got[0] != platformconn.Meituan || got[1] != platformconn.Dianping {
		t.Fatalf("两个都连接 = %v, %v，应按 Platforms 的顺序", got, err)
	}
	f.ok(t, f.Owner, "disconnect_platform", map[string]any{"platform": "meituan"})
	got, _ = f.svc.ConnectedPlatforms(ctx, f.Res.TenantID, f.Res.StoreID)
	if len(got) != 1 || got[0] != platformconn.Dianping {
		t.Fatalf("断开美团后 = %v", got)
	}
	// 登录失效（要重新连接）的平台不算已连接。
	rs, err := f.svc.OpenReadOnly(ctx, f.Res.TenantID, f.Res.StoreID, platformconn.Dianping)
	if err != nil {
		t.Fatal(err)
	}
	if err := rs.End(ctx, f.Now(), true); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.svc.ConnectedPlatforms(ctx, f.Res.TenantID, f.Res.StoreID); len(got) != 0 {
		t.Fatalf("点评要重新连接后 = %v，应为空", got)
	}
	if f.svc.LoginURL(platformconn.Meituan) != loginURL || f.svc.LoginURL("other") != "" {
		t.Fatalf("LoginURL = %q / %q", f.svc.LoginURL(platformconn.Meituan), f.svc.LoginURL("other"))
	}
	var none *platformconn.Service
	if none.LoginURL(platformconn.Meituan) != "" {
		t.Fatal("nil Service 的 LoginURL 应为空")
	}
	disabled := platformconn.New(f.Pool, platformconn.Config{})
	if got, err := disabled.ConnectedPlatforms(ctx, f.Res.TenantID, f.Res.StoreID); err != nil || len(got) != 0 {
		t.Fatalf("功能没开 = %v, %v", got, err)
	}
}
