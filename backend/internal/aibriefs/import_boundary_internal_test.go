package aibriefs

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAibriefsDoesNotImportStoreai 确保 aibriefs 包与测试永远不反向依赖 storeai，维持单向依赖切面。
func TestAibriefsDoesNotImportStoreai(t *testing.T) {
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
				t.Errorf("%s imports storeai; aibriefs must never import storeai", entry.Name())
			}
		}
	}
	if count == 0 {
		t.Fatal("no go files found")
	}
}
