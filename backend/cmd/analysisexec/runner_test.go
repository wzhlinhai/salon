package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestMustExit(t *testing.T) {
	intact, replaced := func() bool { return true }, func() bool { return false }
	for name, tc := range map[string]struct {
		err    error
		intact func() bool
		want   bool
	}{
		"clean":                 {nil, intact, false},
		"ordinary error":        {errors.New("boom"), intact, false},
		"dirty":                 {errDirty, intact, true},
		"dirty and wrapped":     {fmt.Errorf("%w：x", errDirty), intact, true},
		"socket replaced":       {nil, replaced, true},
		"no socket check wired": {nil, nil, false},
	} {
		if got := (&server{socketIntact: tc.intact}).mustExit(tc.err); got != tc.want {
			t.Errorf("%s: mustExit = %v, want %v", name, got, tc.want)
		}
	}
}

func TestCleanUpEmptiesTheDirectoriesAndReportsWhatItCannotRemove(t *testing.T) {
	work, shm := t.TempDir(), t.TempDir()
	for _, p := range []string{filepath.Join(work, "task-1", "a.txt"), filepath.Join(shm, "leak.txt")} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := &runner{work: work, clean: []string{shm}}
	if err := r.cleanUp(); err != nil {
		t.Fatalf("cleanUp: %v", err)
	}
	for _, dir := range []string{work, shm} {
		if left, _ := os.ReadDir(dir); len(left) != 0 {
			t.Errorf("%s still has %d entries", dir, len(left))
		}
	}

	// 目录不可写（root 以外）：删不掉，必须报错，不能吞掉。
	if os.Getuid() == 0 {
		t.Skip("root can remove anything")
	}
	if err := os.WriteFile(filepath.Join(shm, "stuck.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shm, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(shm, 0o700) })
	if err := r.cleanUp(); err == nil {
		t.Error("cleanUp reported success though stuck.txt could not be removed")
	}
}
