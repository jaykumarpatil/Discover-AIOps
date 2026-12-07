package a2asyncagent_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// forbiddenImportPrefixes enforces 01-research-and-blockers.md §4.1:
// services/a2a-sync-agent MUST hold ZERO Kubernetes API imports and ZERO os/exec
// imports across the entire service tree.
var forbiddenImportPrefixes = []string{
	"github.com/discover-aiops/aiops/pkg/k8s-deployer",
	"pkg/k8s-deployer",
	"k8s.io/client-go",
	"k8s.io/api",
	"sigs.k8s.io/gateway-api",
	"os/exec",
}

func TestASTIsolation_ZeroK8sAndZeroOSExecImports(t *testing.T) {
	root, err := filepath.Abs(".")
	if err != nil {
		t.Fatalf("resolve service root: %v", err)
	}

	fset := token.NewFileSet()
	checkedFiles := 0

	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" || name == "bin" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		// Do not flag the string literals inside this test file itself, though
		// we still parse its actual import statements cleanly.
		file, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			t.Errorf("parse imports in %s: %v", path, parseErr)
			return nil
		}
		checkedFiles++
		rel, _ := filepath.Rel(root, path)
		for _, imp := range file.Imports {
			unquoted, unqErr := strconv.Unquote(imp.Path.Value)
			if unqErr != nil {
				continue
			}
			for _, forbidden := range forbiddenImportPrefixes {
				if unquoted == forbidden || strings.HasPrefix(unquoted, forbidden+"/") || strings.Contains(unquoted, "/pkg/k8s-deployer") {
					t.Errorf("AST isolation violation in %s: forbidden import %q (matches %q)", rel, unquoted, forbidden)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if checkedFiles == 0 {
		t.Fatal("AST isolation check inspected 0 Go files")
	}
	t.Logf("AST isolation verified across %d Go files: zero K8s or os/exec imports", checkedFiles)
}
