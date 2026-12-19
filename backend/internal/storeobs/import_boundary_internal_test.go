package storeobs

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// #716 验收：新包 storeobs 不 import storeai（生产代码；测试文件也是 storeobs_test，不 import storeai）。
// 只允许经 Observer 回调/运行数据反向通知；storeai 单向 import storeobs。
func TestStoreobsDoesNotImportStoreai(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	count := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(".", entry.Name()), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", entry.Name(), err)
		}
		count++
		for _, imp := range file.Imports {
			if strings.Trim(imp.Path.Value, "\"") == "github.com/wzhlinhai/salon/backend/internal/storeai" {
				t.Errorf("%s imports storeai; storeobs must not import storeai (#716)", entry.Name())
			}
		}
	}
	if count == 0 {
		t.Fatal("no go files found")
	}
}
