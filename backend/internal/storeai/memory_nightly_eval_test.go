package storeai_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// 夜间整理评测：预置错误笔记和写下它那一轮的调用过程，期望被纠正。录像只用标准答案模型（oracle）录，不调真实模型；
// 重录：go test ./internal/storeai -run TestMemoryNightlyOracleScoresPerfect -update-cassette。

const memoryNightlyCassettePath = "testdata/memory_nightly.cassette.json"

// nightlyOracle 照用例里写的标准答案回复。
type nightlyOracle struct{ reply json.RawMessage }

func (o nightlyOracle) Chat(context.Context, []ai.Message, []ops.Tool) (ai.Message, error) {
	return ai.Message{Role: ai.RoleAssistant, Content: string(o.reply)}, nil
}

func checkNightlyOutcome(t *testing.T, c storeai.MemoryNightlyCase, out storeai.MemoryNightlyOutcome) {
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
		got := storeai.RecalledMemory([]storeai.MemoryFileContent{{Path: path, Content: out.Topics[path]}})
		if !strings.HasSuffix(got, want) || strings.Contains(got, "已替代") {
			t.Errorf("%s: %s recall = %q, want active entries %q", c.ID, path, got, want)
		}
	}
}

func TestMemoryNightlyOracleScoresPerfect(t *testing.T) {
	suite, err := storeai.LoadMemoryNightlySuite()
	if err != nil {
		t.Fatal(err)
	}
	recorder := storeai.NewEvalRecorder()
	for _, c := range suite.Cases {
		out, err := storeai.EvalMemoryNightly(t.Context(), c, recorder.Model(c.ID, nil, nightlyOracle{c.Oracle}))
		if err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		checkNightlyOutcome(t, c, out)
	}
	if *updateClassifierCassette {
		if err := storeai.SaveEvalCassette(memoryNightlyCassettePath, recorder.Cassette(suite.Hash)); err != nil {
			t.Fatal(err)
		}
		return
	}
	if _, err := storeai.LoadEvalCassette(memoryNightlyCassettePath); err != nil {
		t.Fatalf("load cassette: %v (run go test ./internal/storeai -run TestMemoryNightlyOracleScoresPerfect -update-cassette)", err)
	}
}

func TestMemoryNightlyCassetteReplays(t *testing.T) {
	suite, err := storeai.LoadMemoryNightlySuite()
	if err != nil {
		t.Fatal(err)
	}
	cassette, err := storeai.LoadEvalCassette(memoryNightlyCassettePath)
	if err != nil {
		t.Fatalf("load cassette: %v (run go test ./internal/storeai -run TestMemoryNightlyOracleScoresPerfect -update-cassette)", err)
	}
	if cassette.CaseFileHash != suite.Hash {
		t.Fatalf("cassette 的用例文件哈希不同：%s != %s（重录办法同上）", cassette.CaseFileHash, suite.Hash)
	}
	replay := storeai.NewEvalReplay(cassette)
	for _, c := range suite.Cases {
		model := replay.Model(c.ID, nil)
		out, err := storeai.EvalMemoryNightly(t.Context(), c, model)
		if err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		checkNightlyOutcome(t, c, out)
		if err := model.(interface{ Finish() error }).Finish(); err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
	}
}
