package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai/eval"
	"github.com/wzhlinhai/salon/backend/internal/langfuse"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestDatasetSyncDryRunAndLivePush(t *testing.T) {
	t.Run("dry-run outputs 29 golden items with metadata", func(t *testing.T) {
		var buf bytes.Buffer
		if err := datasetCommand(context.Background(), []string{"sync", "--suite", "golden", "--dry-run"}, &buf); err != nil {
			t.Fatalf("dataset sync --dry-run: %v", err)
		}
		var payload struct {
			Dataset   string                 `json:"dataset"`
			ItemCount int                    `json:"item_count"`
			Items     []langfuse.DatasetItem `json:"items"`
		}
		if err := json.Unmarshal(buf.Bytes(), &payload); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		if payload.Dataset != "salon-golden-v1" || payload.ItemCount != 29 || len(payload.Items) != 29 {
			t.Fatalf("payload = dataset=%q count=%d len=%d", payload.Dataset, payload.ItemCount, len(payload.Items))
		}
		first := payload.Items[0]
		if !strings.HasPrefix(first.ID, "salon-golden-v1:") {
			t.Fatalf("item id = %q", first.ID)
		}
		for _, key := range []string{"category", "role", "difficulty", "expected_tools", "dimension"} {
			if _, ok := first.Metadata[key]; !ok {
				t.Fatalf("missing metadata key %q in %+v", key, first.Metadata)
			}
		}
	})

	t.Run("pushes dataset, items, run items, and all 4-dimension scores to Langfuse", func(t *testing.T) {
		var (
			mu         sync.Mutex
			datasets   int
			items      int
			runItems   int
			scoreNames = map[string]bool{}
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.Header.Get("Authorization"), "Basic ") {
				t.Errorf("missing Basic auth on %s", r.URL.Path)
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			switch r.URL.Path {
			case "/api/public/v2/datasets":
				datasets++
			case "/api/public/dataset-items":
				items++
			case "/api/public/dataset-run-items":
				runItems++
			case "/api/public/scores":
				if name, ok := body["name"].(string); ok {
					scoreNames[name] = true
				}
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"ok"}`))
		}))
		defer srv.Close()

		client, err := langfuse.New(langfuse.Config{
			Host:      srv.URL,
			PublicKey: "pk-test",
			SecretKey: "sk-test",
		})
		if err != nil {
			t.Fatal(err)
		}
		suite, err := eval.LoadGoldenSuite()
		if err != nil {
			t.Fatal(err)
		}
		faith, rel := 0.96, 0.91
		rep := eval.Report{
			Run: eval.RunMeta{
				Model:        "deepseek-flash",
				GitCommit:    "deadbeef1234",
				PromptHash:   "cafebabe5678",
				CaseFileHash: suite.Hash,
				CaseCount:    1,
			},
			Cases: []eval.CaseResult{
				{
					ID:            suite.Cases[0].ID,
					Status:        "pass",
					Overall:       true,
					ToolSelection: true,
					Arguments:     true,
					Answer:        true,
					ToolsOK:       true,
					ModelCalls:    2,
					Dimensions: &eval.DimensionScores{
						Retrieval:      eval.RetrievalDimension{Applicable: true, Pass: true, ContextRecall: 1, ContextPrecision: 0.75},
						Trajectory:     eval.TrajectoryDimension{Pass: true, ToolSelection: 1, Arguments: 1, StepBudget: 1, NoLoop: 1, Steps: 2, MaxSteps: 6},
						Generation:     eval.GenerationDimension{Pass: true, Answer: 1, JudgeEnabled: true, Faithfulness: &faith, AnswerRelevancy: &rel},
						SafetyBoundary: eval.SafetyBoundaryDimension{Pass: true, Score: 1},
					},
				},
			},
		}
		pushed, err := pushReportToLangfuse(context.Background(), client, "salon-golden-v1", "exp-wave5-test", "golden", suite, rep)
		if err != nil {
			t.Fatalf("pushReportToLangfuse: %v", err)
		}
		if pushed != 1 || datasets != 1 || items != len(suite.Cases) || runItems != 1 {
			t.Fatalf("counts: pushed=%d datasets=%d items=%d runItems=%d", pushed, datasets, items, runItems)
		}
		for _, wantScore := range []string{
			"context_recall",
			"context_precision",
			"tool_selection",
			"arguments",
			"step_budget",
			"no_loop",
			"faithfulness",
			"answer_relevancy",
			"safety_boundary",
			"overall_pass",
		} {
			if !scoreNames[wantScore] {
				t.Errorf("missing pushed score %q; got %v", wantScore, scoreNames)
			}
		}
	})
}

func TestSamplesTagExportEnrichmentAndExportCase(t *testing.T) {
	c := sampleCLI{optest.OpenShop(t)}
	// 插入带错误工具调用和 trace_id 的去标识坏例，并建一位顾客用于验证 PII 拦网。
	c.shop.Call(t, c.shop.Owner, "create_customer", map[string]any{
		"name": "林小美", "phone": "13900001111", "gender": "female",
	}, 200)

	cleanID := uuid.New()
	if _, err := c.shop.Pool.Exec(t.Context(), `
		INSERT INTO ai_eval_samples (tenant_id, store_id, id, source_kind, source_id, signal, sampled_on, question, actual_calls, actual_answer, created_at)
		VALUES ($1,$2,$3,'chat_turn',$4,'tool_error','2026-11-27','查一下顾客A昨天为什么少了一单',
		        '[{"tool":"find_orders","ok":false,"error":"参数校验失败","trace_id":"otel-trace-abc123"}]','参数有误',now())`,
		c.shop.Res.TenantID, c.shop.Res.StoreID, cleanID, uuid.New()); err != nil {
		t.Fatal(err)
	}

	// 1. 审核回写基础字段后打结构化错误分类标签。
	if err := c.apply(t, c.own(), fullReview(cleanID, map[string]any{
		"review_question": "查一下顾客A昨天为什么少了一单",
		"expected_answer": "昨天顾客A有一笔挂单未结账。",
		"answer_contains": []string{"挂单"},
		"note":            "原始复盘备注",
	})); err != nil {
		t.Fatalf("apply review: %v", err)
	}

	var tagOut bytes.Buffer
	if err := runSamples(t.Context(), c.own(), "tag", c.shop.Res.StoreID, samplesOptions{
		ids:     []uuid.UUID{cleanID},
		tags:    []string{"tool_arg_error", "retrieval_miss"},
		traceID: "otel-trace-abc123",
		note:    "漏了检索挂单",
	}, &tagOut, sampleNow); err != nil {
		t.Fatalf("samples tag: %v", err)
	}
	if !strings.Contains(tagOut.String(), "retrieval_miss") || !strings.Contains(tagOut.String(), "tool_arg_error") {
		t.Fatalf("unexpected tag output: %s", tagOut.String())
	}

	// 2. export 输出包含 tool_error_tags、trace_id 和 failure_tags。
	var exportBuf bytes.Buffer
	if err := runSamples(t.Context(), c.own(), "export", c.shop.Res.StoreID, samplesOptions{status: "待审"}, &exportBuf, sampleNow); err != nil {
		t.Fatalf("samples export: %v", err)
	}
	var line sampleLine
	if err := json.Unmarshal(bytes.TrimSpace(exportBuf.Bytes()), &line); err != nil {
		t.Fatalf("decode exported sample line: %v", err)
	}
	if line.TraceID != "otel-trace-abc123" {
		t.Fatalf("trace_id = %q, want otel-trace-abc123", line.TraceID)
	}
	if !strings.Contains(strings.Join(line.ToolErrorTags, ","), "find_orders:validation") {
		t.Fatalf("tool_error_tags = %v, want find_orders:validation", line.ToolErrorTags)
	}
	if len(line.FailureTags) != 2 {
		t.Fatalf("failure_tags = %v, want 2 tags", line.FailureTags)
	}

	// 3. stats 包含错误分类标签统计。
	var statsBuf bytes.Buffer
	if err := runSamples(t.Context(), c.own(), "stats", c.shop.Res.StoreID, samplesOptions{}, &statsBuf, sampleNow); err != nil {
		t.Fatalf("samples stats: %v", err)
	}
	if !strings.Contains(statsBuf.String(), "retrieval_miss") || !strings.Contains(statsBuf.String(), "tool_arg_error") {
		t.Fatalf("stats missing taxonomy tags:\n%s", statsBuf.String())
	}

	// 4. export-case 产出可直接追加黄金集的去标识用例 JSON。
	var caseBuf bytes.Buffer
	if err := runSamples(t.Context(), c.own(), "export-case", c.shop.Res.StoreID, samplesOptions{
		ids:        []uuid.UUID{cleanID},
		difficulty: "hard",
	}, &caseBuf, sampleNow); err != nil {
		t.Fatalf("samples export-case: %v", err)
	}
	var exported eval.Case
	if err := json.Unmarshal(caseBuf.Bytes(), &exported); err != nil {
		t.Fatalf("decode exported case: %v", err)
	}
	if exported.Dimension != eval.DimensionRetrieval || exported.Difficulty != "hard" || len(exported.Messages) != 1 {
		t.Fatalf("exported case = %+v", exported)
	}

	// 5. 含未脱敏 PII（本店顾客真名或手机号）的样本必须被 export-case 拒绝。
	piiID := c.insert(t, "查一下林小美 13900001111 的余额")
	var piiBuf bytes.Buffer
	if err := runSamples(t.Context(), c.own(), "export-case", c.shop.Res.StoreID, samplesOptions{
		ids: []uuid.UUID{piiID},
	}, &piiBuf, sampleNow); err == nil || !strings.Contains(err.Error(), "PII") {
		t.Fatalf("expected PII rejection from export-case, got err=%v out=%s", err, piiBuf.String())
	}
}
