package buildinfo

import (
	"runtime/debug"
	"strings"
	"testing"
)

func TestResolveUsesInjectedValuesFirst(t *testing.T) {
	bi := &debug.BuildInfo{
		GoVersion: "go1.27.0",
		Main:      debug.Module{Version: "v0.0.1-fallback"},
		Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "aaaaaaaaaaaaaaaa"},
			{Key: "vcs.time", Value: "2026-01-01T00:00:00Z"},
		},
	}
	got := resolve("v1.2.3", "abc1234", "2026-12-14T08:00:00Z", "go1.27.1", bi)
	if got.Version != "v1.2.3" || got.Commit != "abc1234" || got.BuildTime != "2026-12-14T08:00:00Z" || got.GoVersion != "go1.27.1" {
		t.Fatalf("resolve = %+v, want injected values", got)
	}
	if s := got.String(); !strings.Contains(s, "v1.2.3") || !strings.Contains(s, "abc1234") {
		t.Fatalf("String() = %q", s)
	}
}

func TestResolveFallsBackToDebugBuildInfo(t *testing.T) {
	bi := &debug.BuildInfo{
		GoVersion: "go1.27.0",
		Main:      debug.Module{Version: "v1.0.0"},
		Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "deadbeef12345678"},
			{Key: "vcs.time", Value: "2026-12-14T09:30:00Z"},
		},
	}
	got := resolve("dev", "unknown", "unknown", "", bi)
	if got.Version != "v1.0.0" {
		t.Fatalf("Version = %q, want v1.0.0", got.Version)
	}
	if got.Commit != "deadbeef12345678" {
		t.Fatalf("Commit = %q, want deadbeef12345678", got.Commit)
	}
	if got.BuildTime != "2026-12-14T09:30:00Z" {
		t.Fatalf("BuildTime = %q, want 2026-12-14T09:30:00Z", got.BuildTime)
	}
	if got.GoVersion != "go1.27.0" {
		t.Fatalf("GoVersion = %q, want go1.27.0", got.GoVersion)
	}
}

func TestResolveDefaultsWhenEmptyAndNoBuildInfo(t *testing.T) {
	got := resolve("", "", "", "go1.27.0", nil)
	if got.Version != "dev" || got.Commit != "unknown" || got.BuildTime != "unknown" {
		t.Fatalf("resolve = %+v, want dev/unknown/unknown", got)
	}
	live := Info()
	if live.Version == "" || live.Commit == "" || live.BuildTime == "" || live.GoVersion == "" {
		t.Fatalf("Info() returned empty field: %+v", live)
	}
}
