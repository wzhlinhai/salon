package analysis

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func png(size int) []byte {
	return append(append([]byte{}, pngMagic...), make([]byte, size-len(pngMagic))...)
}

func TestClampTruncatesOutputOnACharacterBoundary(t *testing.T) {
	// 开头多一个字节，让截断的位置落在一个 3 字节字符的中间
	long := "x" + strings.Repeat("染发", MaxOutputBytes)
	got := Clamp(Result{Output: long}, nil)
	if len(got.Output) > MaxOutputBytes || !got.Truncated || !utf8.ValidString(got.Output) || !strings.HasSuffix(got.Output, truncatedMarker) {
		t.Fatalf("len=%d truncated=%v valid=%v tail=%q", len(got.Output), got.Truncated, utf8.ValidString(got.Output), got.Output[len(got.Output)-30:])
	}
	if !strings.HasPrefix(got.Output, "x染发染发") {
		t.Errorf("output starts with %q", got.Output[:13])
	}
}

func TestClampLeavesShortOutputAlone(t *testing.T) {
	got := Clamp(Result{ExitCode: 3, Output: "你好\n"}, nil)
	if got.Output != "你好\n" || got.Truncated || got.ExitCode != 3 {
		t.Fatalf("got %+v", got)
	}
}

func TestClampKeepsNotesInsideTheOutputBudget(t *testing.T) {
	got := Clamp(Result{Output: strings.Repeat("x", MaxOutputBytes)}, []string{"图 big.png 超过 1048576 字节，已丢弃"})
	if len(got.Output) > MaxOutputBytes || !got.Truncated || !strings.HasSuffix(got.Output, "[图 big.png 超过 1048576 字节，已丢弃]") {
		t.Fatalf("len=%d tail=%q", len(got.Output), got.Output[len(got.Output)-80:])
	}
}

func TestClampIsIdempotent(t *testing.T) {
	r := Result{Output: strings.Repeat("染", MaxOutputBytes), Images: []Image{{Name: "a.png", PNG: png(2 << 20)}, {Name: "b.png", PNG: png(10)}}}
	once := Clamp(r, nil)
	twice := Clamp(once, nil)
	if once.Output != twice.Output || once.Truncated != twice.Truncated || len(once.Images) != len(twice.Images) {
		t.Fatalf("second pass changed the result: %q vs %q", once.Output, twice.Output)
	}
}

func TestClampImageLimits(t *testing.T) {
	var images []Image
	for _, name := range []string{"f.png", "e.png", "d.png", "c.png", "b.png", "a.png"} {
		images = append(images, Image{Name: name, PNG: png(100)})
	}
	images = append(images, Image{Name: "0big.png", PNG: png(MaxImageBytes + 1)}, Image{Name: "0exact.png", PNG: png(MaxImageBytes)}, Image{Name: "1fake.png", PNG: []byte("not a png")})
	got := Clamp(Result{Images: images}, nil)
	var names []string
	for _, img := range got.Images {
		names = append(names, img.Name)
	}
	if strings.Join(names, ",") != "0exact.png,a.png,b.png,c.png" {
		t.Errorf("kept %v, want the first four valid images by name (a 1 MB image is allowed)", names)
	}
	for _, want := range []string{"图 0big.png 超过 1048576 字节，已丢弃", "图 1fake.png 不是 PNG，已丢弃", "图 d.png 超出最多 4 张，已丢弃", "图 f.png 超出最多 4 张，已丢弃"} {
		if !strings.Contains(got.Output, want) {
			t.Errorf("output lacks %q: %q", want, got.Output)
		}
	}
}

func TestClampCapsTheNumberOfNotes(t *testing.T) {
	var notes []string
	for i := range 50 {
		notes = append(notes, fmt.Sprintf("n%d", i))
	}
	got := Clamp(Result{}, notes)
	if strings.Count(got.Output, "\n[") != maxNotes+1 || !strings.Contains(got.Output, "另有 44 条说明省略") {
		t.Fatalf("output = %q", got.Output)
	}
}

func TestValidateInput(t *testing.T) {
	ok := map[string][]byte{"orders.csv": []byte("a")}
	tests := []struct {
		name  string
		files map[string][]byte
		code  string
		want  string
	}{
		{"fine", ok, "print(1)", ""},
		{"no files is fine", nil, "print(1)", ""},
		{"empty code", ok, "  \n", "代码为空"},
		{"code too long", ok, strings.Repeat("a", MaxCodeBytes+1), "代码超过"},
		{"too many files", manyFiles(MaxFiles + 1), "x", "文件超过"},
		{"max files", manyFiles(MaxFiles), "x", ""},
		{"path in name", map[string][]byte{"../x.csv": nil}, "x", "不合规"},
		{"slash in name", map[string][]byte{"a/b.csv": nil}, "x", "不合规"},
		{"hidden name", map[string][]byte{".task.py": nil}, "x", "不合规"},
		{"empty name", map[string][]byte{"": nil}, "x", "不合规"},
		{"long name", map[string][]byte{strings.Repeat("a", 65): nil}, "x", "不合规"},
		{"file too big", map[string][]byte{"a.csv": make([]byte, MaxFileBytes+1)}, "x", "超过"},
		{"total too big", map[string][]byte{"a.csv": make([]byte, MaxFileBytes), "b.csv": make([]byte, MaxFileBytes), "c.csv": make([]byte, MaxFileBytes)}, "x", "合计超过"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateInput(tc.files, tc.code)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want ErrInvalidInput containing %q", err, tc.want)
			}
		})
	}
}

func manyFiles(n int) map[string][]byte {
	files := map[string][]byte{}
	for i := range n {
		files[fmt.Sprintf("f%d.csv", i)] = []byte("a")
	}
	return files
}

func TestValidImageName(t *testing.T) {
	for name, want := range map[string]bool{
		"chart.png": true, "各项目人数.png": true, strings.Repeat("a", 60) + ".png": true,
		"": false, strings.Repeat("a", 61) + ".png": false, "a/b.png": false, `a\b.png`: false,
		"a\nb.png": false, "a\x00.png": false, "a\u202eb.png": false, "a\u200bb.png": false, "a\x7f.png": false, "\xff.png": false,
	} {
		if got := ValidImageName(name); got != want {
			t.Errorf("ValidImageName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestClampDropsImagesWithBadNamesAndKeepsTheOutputInBounds(t *testing.T) {
	huge := strings.Repeat("n", 1<<20) + ".png"
	got := Clamp(Result{Output: "ok", Images: []Image{
		{Name: huge, PNG: png(10)}, {Name: "../x.png", PNG: png(10)}, {Name: "a\nb.png", PNG: png(10)}, {Name: "good.png", PNG: png(10)},
	}}, nil)
	if len(got.Images) != 1 || got.Images[0].Name != "good.png" {
		t.Fatalf("images = %v, want only good.png", got.Images)
	}
	if len(got.Output) > MaxOutputBytes || strings.Contains(got.Output, "nnnn") || strings.Contains(got.Output, "../") || strings.Count(got.Output, "名字不合规") != 3 {
		t.Fatalf("output = %q", got.Output)
	}
}
