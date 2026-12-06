package platformconn_test

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/platformconn"
)

func TestCipherRoundTrip(t *testing.T) {
	c := cipher(t)
	plain := []byte(`{"cookies":[{"name":"sid","value":"abc"}]}`)
	a, err := c.Seal(plain, "store/meituan")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := c.Seal(plain, "store/meituan")
	if a == b {
		t.Fatal("two seals of the same plaintext are equal: nonce is reused")
	}
	if !strings.HasPrefix(a, "v1:") || strings.Contains(a, "sid") {
		t.Fatalf("sealed = %q", a)
	}
	got, err := c.Open(a, "store/meituan")
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("open = %q, %v", got, err)
	}
}

func TestCipherRejectsBadInput(t *testing.T) {
	c := cipher(t)
	sealed, _ := c.Seal([]byte("secret"), "aad")
	body, _ := strings.CutPrefix(sealed, "v1:")
	raw, _ := base64.StdEncoding.DecodeString(body)
	raw[len(raw)-1] ^= 1
	tampered := "v1:" + base64.StdEncoding.EncodeToString(raw)
	for name, in := range map[string]struct{ sealed, aad string }{
		"wrong aad":       {sealed, "other"},
		"tampered":        {tampered, "aad"},
		"unknown version": {"v2:" + body, "aad"},
		"no version":      {body, "aad"},
		"bad base64":      {"v1:***", "aad"},
		"too short":       {"v1:AAAA", "aad"},
	} {
		if _, err := c.Open(in.sealed, in.aad); err == nil {
			t.Errorf("%s: opened", name)
		}
	}
	other, err := platformconn.NewCipher(bytes.Repeat([]byte("k"), 32))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Open(sealed, "aad"); err == nil {
		t.Error("opened with another key")
	}
}

func TestCipherFromEnv(t *testing.T) {
	env := func(v string) func(string) string { return func(string) string { return v } }
	if c, err := platformconn.CipherFromEnv(env("")); c != nil || err != nil {
		t.Fatalf("unset: %v %v", c, err)
	}
	if c, err := platformconn.CipherFromEnv(env("  ")); c != nil || err != nil {
		t.Fatalf("blank: %v %v", c, err)
	}
	for name, v := range map[string]string{"not base64": "***", "short": base64.StdEncoding.EncodeToString([]byte("short"))} {
		if c, err := platformconn.CipherFromEnv(env(v)); c != nil || err == nil || strings.Contains(err.Error(), v) {
			t.Fatalf("%s: %v %v", name, c, err)
		}
	}
	if c, err := platformconn.CipherFromEnv(env(testKey)); c == nil || err != nil {
		t.Fatalf("valid: %v %v", c, err)
	}
}

func TestFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for name, m := range map[string]map[string]string{
		"bad key":        {"PLATFORM_CONN_KEY": "***"},
		"not a url":      {"PLATFORM_LOGIN_URL_MEITUAN": "merchant.test/login"},
		"wrong scheme":   {"PLATFORM_LOGIN_URL_DIANPING": "ftp://merchant.test/login"},
		"scheme no host": {"PLATFORM_LOGIN_URL_DIANPING": "http:///login"},
	} {
		if _, err := platformconn.FromEnv(env(m), nil); err == nil {
			t.Errorf("%s: no error", name)
		}
	}

	// 什么都没配：能造，功能关闭。
	s := optest.OpenShop(t)
	empty, err := platformconn.FromEnv(env(nil), s.Pool)
	if err != nil {
		t.Fatal(err)
	}
	s.SetPlatformConn(empty)
	if got := s.Call(t, s.Owner, "list_platform_connections", map[string]any{}, 200).Body; got["enabled"] != false {
		t.Fatalf("empty config: %v", got)
	}
	// 配齐：功能开启。
	full, err := platformconn.FromEnv(env(map[string]string{
		"BROWSER_SOCKET": "/nonexistent/browser.sock", "PLATFORM_CONN_KEY": testKey,
		"PLATFORM_LOGIN_URL_MEITUAN": "http://merchant.test:8080/login",
	}), s.Pool)
	if err != nil {
		t.Fatal(err)
	}
	s.SetPlatformConn(full)
	if got := s.Call(t, s.Owner, "list_platform_connections", map[string]any{}, 200).Body; got["enabled"] != true {
		t.Fatalf("full config: %v", got)
	}
	// 没配登录页网址的平台不能开始连接。
	r := s.Call(t, s.Owner, "start_platform_login", map[string]any{"platform": "dianping"}, 0)
	reject(t, r, 409, "未配置该平台的登录页网址")
}
