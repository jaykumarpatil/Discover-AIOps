package giteaadapter_test

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestZeroOSExecImports enforces the architectural invariant that pkg/gitea-adapter
// NEVER imports os/exec (zero local git CLI calls — 100% Gitea HTTP REST API).
func TestZeroOSExecImports(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package directory: %v", err)
	}

	fset := token.NewFileSet()
	checked := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		filePath := filepath.Clean(entry.Name())
		parsed, err := parser.ParseFile(fset, filePath, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", filePath, err)
		}
		checked++
		for _, imp := range parsed.Imports {
			importPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("unquote import %s in %s: %v", imp.Path.Value, filePath, err)
			}
			if importPath == "os/exec" {
				t.Errorf("FORBIDDEN import %q found in %s — pkg/gitea-adapter must be 100%% HTTP REST API with zero os/exec calls", importPath, filePath)
			}
		}
	}
	if checked == 0 {
		t.Fatalf("expected to scan Go source files in pkg/gitea-adapter, scanned 0")
	}
}
