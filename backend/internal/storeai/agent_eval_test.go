package storeai_test

import (
	"context"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/eval"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
	storeaieval "github.com/wzhlinhai/salon/backend/internal/storeai/eval"
	"github.com/wzhlinhai/salon/backend/internal/storeobs"
)

var agentCassettePath = "testdata/agent.cassette.json"

func TestAgentOracleScoresPerfect(t *testing.T) {
	suite, err := storeobs.LoadAgentSuite()
	if err != nil {
		t.Fatal(err)
	}
	recorder := storeai.NewEvalRecorder()
	factory := func(c storeobs.AgentCase, f *eval.Fixture) ai.Model {
		return recorder.Model(c.ID, f.Refs, &storeaieval.OracleAgent{Case: c, Fixture: f})
	}
	report, err := storeaieval.RunAgentSuite(context.Background(), t, suite, "oracle", "offline", ai.CompactConfig{}, factory)
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range report.Cases {
		if result.Error != "" || !result.Hit {
			t.Errorf("%s: %+v", result.ID, result)
		}
	}
	if report.Pass != report.Total || report.Accuracy != 1 {
		t.Fatalf("report = %+v", report)
	}
	cassette := recorder.Cassette(suite.Hash)
	for _, id := range []string{
		"aftersale-created-requests-approver", "aftersale-resolved-redo-informs-staff", "aftersale-resolved-refund-finishes",
		"payroll-precheck-hands-over", "payroll-precheck-nothing",
		"followup-due-unlinked-requests-redeemer", "handover-followup-due",
	} {
		if n := len(cassette.Cases[id].Calls); n != 0 {
			t.Errorf("%s model calls = %d, want 0", id, n)
		}
	}
	// 回访清单由代码排，模型只被叫一次写话术。
	if n := len(cassette.Cases["revisit-list-assigns"].Calls); n != 1 {
		t.Errorf("revisit-list-assigns model calls = %d, want 1", n)
	}
	if *updateClassifierCassette {
		if err := storeai.SaveEvalCassette(agentCassettePath, cassette); err != nil {
			t.Fatal(err)
		}
		return
	}
	if _, err := storeai.LoadEvalCassette(agentCassettePath); err != nil {
		t.Fatalf("load agent cassette: %v (run go test ./internal/storeai -run TestAgentOracleScoresPerfect -update-cassette)", err)
	}
}

func TestAgentCassetteReplays(t *testing.T) {
	suite, err := storeobs.LoadAgentSuite()
	if err != nil {
		t.Fatal(err)
	}
	cassette, err := storeai.LoadEvalCassette(agentCassettePath)
	if err != nil {
		t.Fatalf("load agent cassette: %v (run go test ./internal/storeai -run TestAgentOracleScoresPerfect -update-cassette)", err)
	}
	if cassette.CaseFileHash != suite.Hash {
		t.Fatalf("cassette 的用例文件哈希不同：%s != %s（run go test ./internal/storeai -run TestAgentOracleScoresPerfect -update-cassette）", cassette.CaseFileHash, suite.Hash)
	}
	replay := storeai.NewEvalReplay(cassette)
	models := map[string]ai.Model{}
	factory := func(c storeobs.AgentCase, f *eval.Fixture) ai.Model {
		model := replay.Model(c.ID, f.Refs)
		models[c.ID] = model
		return model
	}
	report, err := storeaieval.RunAgentSuite(context.Background(), t, suite, "replay", "offline", ai.CompactConfig{}, factory)
	if err != nil {
		t.Fatal(err)
	}
	for id, model := range models {
		if finisher, ok := model.(interface{ Finish() error }); ok {
			if err := finisher.Finish(); err != nil {
				t.Fatalf("%s: %v", id, err)
			}
		}
	}
	for _, result := range report.Cases {
		if result.Error != "" || !result.Hit {
			t.Errorf("%s: %+v", result.ID, result)
		}
	}
	if report.Pass != report.Total {
		t.Fatalf("report = %+v", report)
	}
}
