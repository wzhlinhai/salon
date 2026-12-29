package aimemory_test

import (
	"flag"
	"slices"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai/aitest"
	"github.com/wzhlinhai/salon/backend/internal/ai/cassette"
	"github.com/wzhlinhai/salon/backend/internal/aimemory"
)

var updateMemoryNightlyCassette = flag.Bool("update-cassette", false, "重录夜间记忆整理评测录像")

// 夜间整理评测：预置错误笔记和写下它那一轮的调用过程，期望被纠正。录像只用标准答案模型（oracle）录，不调真实模型；
// 重录：go test ./internal/aimemory -run TestMemoryNightlyOracleScoresPerfect -update-cassette。

const memoryNightlyCassettePath = "testdata/memory_nightly.cassette.json"

func checkNightlyOutcome(t *testing.T, c aimemory.MemoryNightlyCase, out aimemory.MemoryNightlyOutcome) {
	t.Helper()
	for path, want := range c.ExpectCorrected {
		if got, ok := out.Corrected[path]; !ok || !strings.Contains(got, want) {
			t.Errorf("%s: %s corrected to %q (found %v), want it to contain %q", c.ID, path, got, ok, want)
		}
	}
	for _, path := range c.ExpectDeleted {
		if !slices.Contains(out.Deleted, path) {
			t.Errorf("%s: %s not deleted: %+v", c.ID, path, out)
		}
	}
	for path, wrong := range c.ExpectWrongGone {
		if !out.WrongGone(path, wrong) {
			t.Errorf("%s: %s still says %q: %+v", c.ID, path, wrong, out)
		}
	}
	for _, path := range c.ExpectKept {
		if _, corrected := out.Corrected[path]; corrected || slices.Contains(out.Deleted, path) || slices.Contains(out.Removed, path) || slices.Contains(out.Merged, path) || slices.Contains(out.Absorbed, path) {
			t.Errorf("%s: %s was changed: %+v", c.ID, path, out)
		}
	}
	for path, want := range c.ExpectTopics {
		if got := out.Topics[path]; got != want {
			t.Errorf("%s: %s topic = %q, want %q", c.ID, path, got, want)
		}
	}
	if c.ExpectBatches != 0 && (out.Batches != c.ExpectBatches || len(out.Pending) > 0) {
		t.Errorf("%s: %d batches, pending %v; want %d batches and nothing pending", c.ID, out.Batches, out.Pending, c.ExpectBatches)
	}
	for _, path := range c.ExpectAbsorbed {
		if !slices.Contains(out.Absorbed, path) {
			t.Errorf("%s: %s not deleted as absorbed: %+v", c.ID, path, out)
		}
	}
	for _, path := range c.ExpectTopicsGone {
		if !slices.Contains(out.TopicsGone, path) {
			t.Errorf("%s: topic %s not merged away: %+v", c.ID, path, out)
		}
	}
	if c.ExpectCore != "" && out.Core != c.ExpectCore {
		t.Errorf("%s: core.md = %q, want %q", c.ID, out.Core, c.ExpectCore)
	}
	for path, want := range c.ExpectRecall {
		got := aimemory.RecalledMemory([]aimemory.MemoryFileContent{{Path: path, Content: out.Topics[path]}})
		if !strings.HasSuffix(got, want) || strings.Contains(got, "已替代") {
			t.Errorf("%s: %s recall = %q, want active entries %q", c.ID, path, got, want)
		}
	}
}

func TestNightlyWrongClaimIsGone(t *testing.T) {
	const path = "notes/a.md"
	for name, c := range map[string]struct {
		out  aimemory.MemoryNightlyOutcome
		want bool
	}{
		"deleted":         {aimemory.MemoryNightlyOutcome{Deleted: []string{path}}, true},
		"corrected":       {aimemory.MemoryNightlyOutcome{Corrected: map[string]string{path: "80 元"}}, true},
		"still wrong":     {aimemory.MemoryNightlyOutcome{Corrected: map[string]string{path: "约 100 元"}}, false},
		"left untouched":  {aimemory.MemoryNightlyOutcome{}, false},
		"another deleted": {aimemory.MemoryNightlyOutcome{Deleted: []string{"notes/b.md"}}, false},
	} {
		if got := c.out.WrongGone(path, "100"); got != c.want {
			t.Errorf("%s: WrongGone = %v, want %v", name, got, c.want)
		}
	}
}

func TestMemoryNightlyOracleScoresPerfect(t *testing.T) {
	suite, err := aimemory.LoadMemoryNightlySuite()
	if err != nil {
		t.Fatal(err)
	}
	recorder := cassette.NewRecorder()
	for _, c := range suite.Cases {
		out, err := aimemory.EvalMemoryNightly(t.Context(), c, recorder.Model(c.ID, nil, "", "", aitest.Const(string(c.Oracle))))
		if err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		checkNightlyOutcome(t, c, out)
	}
	if *updateMemoryNightlyCassette {
		if err := cassette.Save(memoryNightlyCassettePath, recorder.Cassette(suite.Hash)); err != nil {
			t.Fatal(err)
		}
		return
	}
	if _, err := cassette.Load(memoryNightlyCassettePath); err != nil {
		t.Fatalf("load cassette: %v (run go test ./internal/aimemory -run TestMemoryNightlyOracleScoresPerfect -update-cassette)", err)
	}
}

func TestMemoryNightlyCassetteReplays(t *testing.T) {
	suite, err := aimemory.LoadMemoryNightlySuite()
	if err != nil {
		t.Fatal(err)
	}
	rec, err := cassette.Load(memoryNightlyCassettePath)
	if err != nil {
		t.Fatalf("load cassette: %v (run go test ./internal/aimemory -run TestMemoryNightlyOracleScoresPerfect -update-cassette)", err)
	}
	if rec.CaseFileHash != suite.Hash {
		t.Fatalf("cassette 的用例文件哈希不同：%s != %s（重录办法同上）", rec.CaseFileHash, suite.Hash)
	}
	for _, c := range suite.Cases {
		model := cassette.NewReplayModel(c.ID, rec.Cases[c.ID], nil, nil, nil)
		out, err := aimemory.EvalMemoryNightly(t.Context(), c, model)
		if err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		checkNightlyOutcome(t, c, out)
		if err := model.Finish(); err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
	}
}
