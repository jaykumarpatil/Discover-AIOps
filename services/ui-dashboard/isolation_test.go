package uidashboard_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	uidashboard "github.com/discover-aiops/aiops/services/ui-dashboard"
)

// TestZeroRBACAndASTIsolation enforces 01-research-and-blockers.md §4.1:
// services/ui-dashboard MUST hold zero Kubernetes RBAC, zero direct Gitea SDK access,
// and zero os/exec shell execution across every Go file in the module.
func TestZeroRBACAndASTIsolation(t *testing.T) {
	forbiddenExact := []string{
		"os/exec",
	}
	forbiddenSubstrings := []string{
		"pkg/k8s-deployer",
		"pkg/gitea-adapter",
		"k8s.io/client-go",
		"k8s.io/api",
		"sigs.k8s.io/gateway-api",
		"code.gitea.io/sdk/gitea",
	}

	root, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}

	fset := token.NewFileSet()
	checkedFiles := 0

	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == "node_modules" || name == ".git" || name == "dist" || name == "bin" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}

		fileAST, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			t.Errorf("parse imports in %s: %v", path, parseErr)
			return nil
		}
		checkedFiles++

		rel, _ := filepath.Rel(root, path)
		for _, imp := range fileAST.Imports {
			importPath, unqErr := strconv.Unquote(imp.Path.Value)
			if unqErr != nil {
				continue
			}
			for _, bad := range forbiddenExact {
				if importPath == bad {
					t.Errorf("ISOLATION VIOLATION: %s imports forbidden package %q", rel, importPath)
				}
			}
			for _, sub := range forbiddenSubstrings {
				if strings.Contains(importPath, sub) {
					t.Errorf("ISOLATION VIOLATION: %s imports forbidden package %q (matches %q)", rel, importPath, sub)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk services/ui-dashboard: %v", err)
	}
	if checkedFiles < 5 {
		t.Fatalf("expected to inspect at least 5 Go source files, inspected %d", checkedFiles)
	}
}

// TestEmbeddedDistContainsFrontendAssets ensures web/dist is cleanly embedded via //go:embed.
func TestEmbeddedDistContainsFrontendAssets(t *testing.T) {
	dist, err := uidashboard.DistFS()
	if err != nil {
		t.Fatalf("DistFS: %v", err)
	}
	for _, name := range []string{"index.html", "app.js", "styles.css"} {
		info, err := fs.Stat(dist, name)
		if err != nil {
			t.Fatalf("embedded asset %q missing: %v", name, err)
		}
		if info.Size() == 0 {
			t.Fatalf("embedded asset %q is empty", name)
		}
	}
}
