package incidentengine_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// forbiddenImports enforces 01-research-and-blockers.md §4.1:
// services/incident-engine MUST NEVER import os/exec.
var forbiddenImports = []string{
	"os/exec",
}

// forbiddenWriteSymbols enforces strict compile-time & AST read-only isolation
// across every Go file in services/incident-engine.
// Only k8sdeployer.ClusterReader and giteaadapter.RepoReader are permitted.
var forbiddenWriteSymbols = map[string]struct{}{
	"ClusterMutator":          {},
	"RepoPROpener":            {},
	"ApplyWorkload":           {},
	"SetCanaryWeights":        {},
	"AbortCanary":             {},
	"RollbackDeployment":      {},
	"ScaleDeployment":         {},
	"ReconcileDrift":          {},
	"UpsertAppSecrets":        {},
	"DeleteAppSecret":         {},
	"StagePendingProdSecret":  {},
	"CommitPendingProdSecret": {},
	"DeleteRepoWorkloads":     {},
	"OpenFixPR":               {},
	"MergePullRequest":        {},
	"OpenRevertPR":            {},
	"CreateBlankRepo":         {},
}

func TestASTIsolation_StrictlyReadOnlyAndZeroOSExec(t *testing.T) {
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

		rel, _ := filepath.Rel(root, path)
		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			t.Errorf("parse Go AST in %s: %v", rel, parseErr)
			return nil
		}
		checkedFiles++

		// 1. Check ALL Go files (including this file) for forbidden imports (os/exec).
		for _, imp := range file.Imports {
			unquoted, unqErr := strconv.Unquote(imp.Path.Value)
			if unqErr != nil {
				continue
			}
			for _, forbidden := range forbiddenImports {
				if unquoted == forbidden || strings.HasPrefix(unquoted, forbidden+"/") {
					pos := fset.Position(imp.Pos())
					t.Errorf("AST isolation violation at %s:%d: forbidden import %q", rel, pos.Line, unquoted)
				}
			}
		}

		// Skip inspecting the forbidden-symbol table itself inside isolation_test.go.
		if filepath.Base(path) == "isolation_test.go" {
			return nil
		}

		// 2. Inspect every AST identifier and selector expression for forbidden write interfaces/methods.
		ast.Inspect(file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.Ident:
				if _, bad := forbiddenWriteSymbols[node.Name]; bad {
					pos := fset.Position(node.Pos())
					t.Errorf("AST read-only violation at %s:%d: forbidden write identifier %q", rel, pos.Line, node.Name)
				}
			case *ast.SelectorExpr:
				if node.Sel != nil {
					if _, bad := forbiddenWriteSymbols[node.Sel.Name]; bad {
						pos := fset.Position(node.Sel.Pos())
						t.Errorf("AST read-only violation at %s:%d: forbidden write selector %q", rel, pos.Line, node.Sel.Name)
					}
				}
			}
			return true
		})

		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if checkedFiles < 5 {
		t.Fatalf("expected AST check across service Go files, only checked %d", checkedFiles)
	}
	t.Logf("AST read-only isolation verified across %d Go files: zero os/exec, zero ClusterMutator/RepoPROpener/write references", checkedFiles)
}

func TestK8sManifest_StrictlyReadOnlyServiceAccountAndHA(t *testing.T) {
	depBytes, err := os.ReadFile(filepath.Join("k8s", "deployment.yaml"))
	if err != nil {
		t.Fatalf("read k8s/deployment.yaml: %v", err)
	}
	dep := string(depBytes)
	if !strings.Contains(dep, "serviceAccountName: aiops-incident-engine-sa") {
		t.Fatal("k8s/deployment.yaml MUST use serviceAccountName: aiops-incident-engine-sa")
	}
	if !strings.Contains(dep, "topologySpreadConstraints:") {
		t.Fatal("k8s/deployment.yaml MUST declare topologySpreadConstraints")
	}

	hpaBytes, err := os.ReadFile(filepath.Join("k8s", "hpa.yaml"))
	if err != nil {
		t.Fatalf("read k8s/hpa.yaml: %v", err)
	}
	hpa := string(hpaBytes)
	if !strings.Contains(hpa, "minReplicas: 2") || !strings.Contains(hpa, "maxReplicas: 20") {
		t.Fatal("k8s/hpa.yaml MUST configure HPA minReplicas: 2 and maxReplicas: 20")
	}

	pdbBytes, err := os.ReadFile(filepath.Join("k8s", "pdb.yaml"))
	if err != nil {
		t.Fatalf("read k8s/pdb.yaml: %v", err)
	}
	if !strings.Contains(string(pdbBytes), "minAvailable: 1") {
		t.Fatal("k8s/pdb.yaml MUST configure minAvailable: 1")
	}
}
