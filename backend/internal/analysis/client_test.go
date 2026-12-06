package analysis

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeExecutor 在 unix socket 上起一个假执行器，handler 决定它怎么应答；返回客户端。
func fakeExecutor(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "an")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "a.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return NewClient(path)
}

func reply(t *testing.T, w http.ResponseWriter, r Result) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(r); err != nil {
		t.Error(err)
	}
}

func TestRunSendsFilesAndCodeAndReturnsTheResult(t *testing.T) {
	var got Request
	c := fakeExecutor(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/run" {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		reply(t, w, Result{ExitCode: 0, Output: "共 3 行\n", Images: []Image{{Name: "a.png", PNG: png(50)}}})
	})
	res, err := c.Run(context.Background(), map[string][]byte{"orders.csv": []byte("id\n1\n")}, "print(1)")
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Files["orders.csv"]) != "id\n1\n" || got.Code != "print(1)" {
		t.Errorf("executor received %+v", got)
	}
	if res.Output != "共 3 行\n" || len(res.Images) != 1 || res.Images[0].Name != "a.png" {
		t.Errorf("result = %+v", res)
	}
}

func TestRunClampsAnOverlongOrOverloadedAnswer(t *testing.T) {
	c := fakeExecutor(t, func(w http.ResponseWriter, _ *http.Request) {
		var images []Image
		for _, n := range []string{"a", "b", "c", "d", "e"} {
			images = append(images, Image{Name: n + ".png", PNG: png(10)})
		}
		images = append(images, Image{Name: "huge.png", PNG: png(MaxImageBytes + 1)})
		reply(t, w, Result{Output: strings.Repeat("y", 3*MaxOutputBytes), Images: images})
	})
	res, err := c.Run(context.Background(), nil, "x")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Output) > MaxOutputBytes || !res.Truncated {
		t.Errorf("output len=%d truncated=%v", len(res.Output), res.Truncated)
	}
	if len(res.Images) != MaxImages {
		t.Errorf("%d images, want %d", len(res.Images), MaxImages)
	}
	if !strings.Contains(res.Output, "图 e.png 超出最多 4 张") || !strings.Contains(res.Output, "图 huge.png 超过") {
		t.Errorf("notes missing: %q", res.Output[max(0, len(res.Output)-200):])
	}
}

func TestRunRejectsBadInputWithoutCallingTheExecutor(t *testing.T) {
	called := false
	c := fakeExecutor(t, func(http.ResponseWriter, *http.Request) { called = true })
	_, err := c.Run(context.Background(), map[string][]byte{"../etc/passwd": []byte("x")}, "print(1)")
	if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), "文件名") {
		t.Fatalf("err = %v", err)
	}
	if called {
		t.Error("the executor was called with invalid input")
	}
}

func TestRunReportsAnUnavailableExecutor(t *testing.T) {
	missing := NewClient(filepath.Join(t.TempDir(), "none.sock"))
	if _, err := missing.Run(context.Background(), nil, "print(1)"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("missing socket: err = %v, want ErrUnavailable", err)
	}
	for name, handler := range map[string]http.HandlerFunc{
		"busy": func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "排队的任务太多", http.StatusServiceUnavailable)
		},
		"internal": func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "执行器内部错误", http.StatusInternalServerError)
		},
		"not json": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) },
		"too large": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"output":"` + strings.Repeat("z", maxResponseBytes) + `"}`))
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := fakeExecutor(t, handler).Run(context.Background(), nil, "print(1)")
			if !errors.Is(err, ErrUnavailable) {
				t.Fatalf("err = %v, want ErrUnavailable", err)
			}
		})
	}
	_, err := fakeExecutor(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "排队的任务太多", http.StatusServiceUnavailable)
	}).
		Run(context.Background(), nil, "print(1)")
	if !strings.Contains(err.Error(), "503") || !strings.Contains(err.Error(), "排队的任务太多") {
		t.Errorf("error does not say why: %v", err)
	}
}

func TestRunStopsWaitingWhenTheCallerGivesUp(t *testing.T) {
	release := make(chan struct{})
	c := fakeExecutor(t, func(http.ResponseWriter, *http.Request) { <-release })
	t.Cleanup(func() { close(release) })
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := c.Run(ctx, nil, "print(1)"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the caller's deadline", err)
	}
}

func TestRunMapsTheExecutorsRejectionToInvalidInput(t *testing.T) {
	c := fakeExecutor(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "文件超过 20 个", http.StatusBadRequest)
	})
	_, err := c.Run(context.Background(), nil, "print(1)")
	if !errors.Is(err, ErrInvalidInput) || errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "文件超过 20 个") {
		t.Fatalf("err = %v, want ErrInvalidInput with the reason", err)
	}
}

func TestRunClampsAHugeImageNameInTheAnswer(t *testing.T) {
	c := fakeExecutor(t, func(w http.ResponseWriter, _ *http.Request) {
		reply(t, w, Result{Images: []Image{{Name: strings.Repeat("n", 1<<20), PNG: png(10)}}})
	})
	res, err := c.Run(context.Background(), nil, "print(1)")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Images) != 0 || len(res.Output) > MaxOutputBytes {
		t.Fatalf("images=%d output len=%d", len(res.Images), len(res.Output))
	}
}
