package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/eval"
)

func testHeader() progressHeader {
	return progressHeader{
		CaseFileHash: "hash-1", Model: "fake-model", BaseURL: "https://api.example.com/v1", Compaction: ai.CompactConfig{Window: 200000, Reserve: 1000, KeepRecent: 2000}, Repeat: 2,
		ConstraintsOff: []string{"plan"}, GitCommit: "abc123", StartedAt: time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC),
	}
}

func progressResult(id string, run int, hash string) eval.CaseResult {
	return eval.CaseResult{ID: id, Run: run, Category: "read", Overall: true, PromptHash: hash}
}

// writeProgress 用 openProgress 新建一个进度文件并写入 results，返回路径。
func writeProgress(t *testing.T, results ...eval.CaseResult) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "progress.jsonl")
	w, _, _, err := openProgress(path, false, testHeader())
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range results {
		if err := w.Record(result); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestProgressRoundTripKeepsEveryResultAndTheStartTime(t *testing.T) {
	path := writeProgress(t, progressResult("a", 1, "p"), progressResult("a", 2, "p"))
	later := testHeader()
	later.StartedAt = later.StartedAt.Add(3 * time.Hour) // 开始时间不参与比对
	w, done, header, err := openProgress(path, true, later)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()
	if len(done) != 2 || done[1].ID != "a" || done[1].Run != 2 || !header.StartedAt.Equal(testHeader().StartedAt) {
		t.Fatalf("done = %+v header = %+v", done, header)
	}
	if err := w.Record(progressResult("b", 1, "q")); err != nil {
		t.Fatal(err)
	}
	if _, again, _, err := openProgress(path, true, testHeader()); err != nil || len(again) != 3 {
		t.Fatalf("after one more result: %d results, err = %v", len(again), err)
	}
}

func TestProgressResumeRejectsEveryHeaderMismatch(t *testing.T) {
	path := writeProgress(t, progressResult("a", 1, "p"))
	for _, tc := range []struct {
		name   string
		change func(*progressHeader)
		want   string
	}{
		{"case file", func(h *progressHeader) { h.CaseFileHash = "hash-2" }, "用例文件哈希"},
		{"model", func(h *progressHeader) { h.Model = "other-model" }, "模型名"},
		{"base url host", func(h *progressHeader) { h.BaseURL = "https://api.other.com/v1" }, "base URL"},
		{"base url path", func(h *progressHeader) { h.BaseURL = "https://api.example.com/v2" }, "base URL"},
		{"compaction", func(h *progressHeader) { h.Compaction.Window = 64000 }, "上下文压缩配置"},
		{"repeat", func(h *progressHeader) { h.Repeat = 3 }, "--repeat"},
		{"off", func(h *progressHeader) { h.ConstraintsOff = []string{"plan", "skills"} }, "关掉的约束"},
		{"off removed", func(h *progressHeader) { h.ConstraintsOff = nil }, "关掉的约束"},
		{"commit", func(h *progressHeader) { h.GitCommit = "def456" }, "git 提交号"},
	} {
		want := testHeader()
		tc.change(&want)
		_, _, _, err := openProgress(path, true, want)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "不一致") {
			t.Fatalf("%s: err = %v, want mention of %q", tc.name, err, tc.want)
		}
	}
	// 一次改多项：每一项都说明。
	many := testHeader()
	many.Repeat, many.Model = 5, "x"
	if _, _, _, err := openProgress(path, true, many); err == nil || !strings.Contains(err.Error(), "--repeat") || !strings.Contains(err.Error(), "模型名") {
		t.Fatalf("err = %v", err)
	}
}

func TestProgressRefusesAnExistingFileWithoutResume(t *testing.T) {
	path := writeProgress(t, progressResult("a", 1, "p"))
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = openProgress(path, false, testHeader())
	if err == nil || !strings.Contains(err.Error(), "已存在且非空") || !strings.Contains(err.Error(), "--resume") {
		t.Fatalf("err = %v", err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatal("the existing progress file must stay untouched")
	}
	// 空文件可以用。
	empty := filepath.Join(t.TempDir(), "empty.jsonl")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	w, _, _, err := openProgress(empty, false, testHeader())
	if err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
}

func TestProgressResumeNeedsAnExistingFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "none.jsonl")
	if _, _, _, err := openProgress(missing, true, testHeader()); err == nil || !strings.Contains(err.Error(), "找不到可续跑的进度文件") {
		t.Fatalf("err = %v", err)
	}
}

func TestProgressDropsAHalfWrittenLastLine(t *testing.T) {
	for name, tail := range map[string]string{
		"cut in the middle":    `{"id":"b","run":1,"categ`,
		"complete but no \\n":  `{"id":"b","run":1}`,
		"garbage with newline": "not json\n",
	} {
		path := writeProgress(t, progressResult("a", 1, "p"))
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(tail); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		w, done, _, err := openProgress(path, true, testHeader())
		if err != nil || len(done) != 1 || done[0].ID != "a" {
			t.Fatalf("%s: done = %+v err = %v", name, done, err)
		}
		// 坏行已截掉，新结果接在完整记录后面，下次能读出来。
		if err := w.Record(progressResult("b", 1, "p")); err != nil {
			t.Fatal(err)
		}
		_ = w.Close()
		_, again, _, err := openProgress(path, true, testHeader())
		if err != nil || len(again) != 2 || again[1].ID != "b" {
			t.Fatalf("%s: after rerun = %+v err = %v", name, again, err)
		}
	}
}

func TestProgressRejectsACorruptMiddleLineAndABadHeader(t *testing.T) {
	path := writeProgress(t, progressResult("a", 1, "p"), progressResult("a", 2, "p"))
	raw, _ := os.ReadFile(path)
	lines := strings.Split(string(raw), "\n")
	lines[1] = "broken"
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := openProgress(path, true, testHeader()); err == nil || !strings.Contains(err.Error(), "文件被改过") {
		t.Fatalf("err = %v", err)
	}
	for name, content := range map[string]string{"no header": "{\"id\":\"a\"}\n", "half header": `{"kind":"aieval-progress"`} {
		bad := filepath.Join(t.TempDir(), "bad.jsonl")
		if err := os.WriteFile(bad, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := openProgress(bad, true, testHeader()); err == nil {
			t.Fatalf("%s: should be rejected", name)
		}
	}
}

func TestProgressRecordRejectsAChangedPromptFingerprint(t *testing.T) {
	path := writeProgress(t, progressResult("a", 1, "prompt-old"))
	w, _, _, err := openProgress(path, true, testHeader())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()
	if err := w.Record(progressResult("a", 2, "prompt-new")); err == nil || !strings.Contains(err.Error(), "提示词指纹") {
		t.Fatalf("err = %v", err)
	}
	if _, done, _, _ := openProgress(path, true, testHeader()); len(done) != 1 {
		t.Fatalf("the rejected result must not be written, got %d", len(done))
	}
}

func TestCheckProgressFlags(t *testing.T) {
	existing := writeProgress(t, progressResult("a", 1, "p"))
	fresh := filepath.Join(t.TempDir(), "new.jsonl")
	for _, tc := range []struct {
		name           string
		progress       string
		resume         bool
		record, replay string
		want           string
	}{
		{"no progress", "", false, "", "", ""},
		{"fresh file", fresh, false, "", "", ""},
		{"resume existing", existing, true, "", "", ""},
		{"resume alone", "", true, "", "", "--resume 必须和 --progress 一起用"},
		{"with record", fresh, false, "c.json", "", "不能和 --record、--replay 同用"},
		{"with replay", fresh, false, "", "c.json", "不能和 --record、--replay 同用"},
		{"resume with record", existing, true, "c.json", "", "不能和 --record、--replay 同用"},
		{"existing without resume", existing, false, "", "", "已存在且非空"},
		{"resume missing", fresh, true, "", "", "找不到可续跑的进度文件"},
	} {
		err := checkProgressFlags(tc.progress, tc.resume, tc.record, tc.replay)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Fatalf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestRunRejectsProgressMisuseBeforeTouchingTheModel(t *testing.T) {
	t.Setenv("AI_API_KEY", "")
	existing := writeProgress(t, progressResult("a", 1, "p"))
	fresh := filepath.Join(t.TempDir(), "new.jsonl")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"run", "--resume"}, "--resume 必须和 --progress 一起用"},
		{[]string{"run", "--progress", fresh, "--record", "c.json"}, "不能和 --record、--replay 同用"},
		{[]string{"run", "--progress", fresh, "--replay", "c.json"}, "不能和 --record、--replay 同用"},
		{[]string{"run", "--progress", existing}, "已存在且非空"},
		{[]string{"run", "--progress", fresh, "--resume"}, "找不到可续跑的进度文件"},
	} {
		if err := run(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%v: err = %v, want %q", tc.args, err, tc.want)
		}
	}
	if _, err := os.Stat(fresh); err == nil {
		t.Fatal("a rejected run must not create the progress file")
	}
	// 没有密钥时报密钥缺失，且不留下只有头的进度文件。
	if err := run([]string{"run", "--progress", fresh}); err == nil || !strings.Contains(err.Error(), "AI_API_KEY 未设置") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(fresh); err == nil {
		t.Fatal("a run that fails before the model must not leave a header-only progress file")
	}
}

func TestSanitizeBaseURLKeepsOnlySchemeHostAndPath(t *testing.T) {
	for in, want := range map[string]string{
		"https://api.example.com/v1":                          "https://api.example.com/v1",
		"https://api.example.com/v1/":                         "https://api.example.com/v1",
		"api.example.com/v1":                                  "https://api.example.com/v1",
		"https://user:secret@api.example.com/v1?key=abc#frag": "https://api.example.com/v1",
		"http://127.0.0.1:8080":                               "http://127.0.0.1:8080",
	} {
		if got := sanitizeBaseURL(in); got != want {
			t.Fatalf("sanitizeBaseURL(%q) = %q, want %q", in, got, want)
		}
	}
}
