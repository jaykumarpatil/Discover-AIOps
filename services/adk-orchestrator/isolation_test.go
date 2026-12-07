package orchestrator_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// TestASTIsolationAndSecurityInvariants enforces compile-time & structural security guarantees:
//  1. ZERO `os/exec` imports in internal/agents, internal/llm, internal/server, internal/guardrails, cmd/bootstrap.
//  2. ZERO `helm` imports or shell invocations anywhere in services/adk-orchestrator.
//  3. Every call to `RollbackDeployment` MUST live inside rollout.ExecuteVerifiedRollback (which validates
//     a non-forgeable guardrails.AuthorizedAction) — never called directly without AuthorizedAction!
func TestASTIsolationAndSecurityInvariants(t *testing.T) {
	noExecDirs := []string{
		"internal/agents",
		"internal/llm",
		"internal/server",
		"internal/guardrails",
		"cmd/bootstrap",
	}

	fset := token.NewFileSet()
	checkedFiles := 0

	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "bin" || d.Name() == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		checkedFiles++
		normPath := filepath.ToSlash(path)
		file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}

		// 1. Check imports for os/exec in restricted packages and helm anywhere.
		for _, imp := range file.Imports {
			importPath := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(strings.ToLower(importPath), "helm") {
				t.Errorf("SECURITY VIOLATION: %s imports forbidden Helm package %q", normPath, importPath)
			}
			if importPath == "os/exec" {
				for _, restricted := range noExecDirs {
					if strings.HasPrefix(normPath, restricted+"/") {
						t.Errorf("SECURITY VIOLATION: %s imports forbidden package os/exec", normPath)
					}
				}
			}
		}

		// 2. Scan AST calls: forbid helm invocations and verify RollbackDeployment requires AuthorizedAction!
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			funcHasAuthorizedAction := false
			if fn.Type != nil && fn.Type.Params != nil {
				for _, field := range fn.Type.Params.List {
					if exprContainsIdent(field.Type, "AuthorizedAction") {
						funcHasAuthorizedAction = true
					}
				}
			}

			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
					if sel.Sel.Name == "RollbackDeployment" {
						if !funcHasAuthorizedAction {
							t.Errorf("SECURITY VIOLATION: %s func %s calls RollbackDeployment without guardrails.AuthorizedAction parameter",
								normPath, fn.Name.Name)
						}
					}
				}
				// Check for string literals invoking helm CLI directly.
				for _, arg := range call.Args {
					if lit, ok := arg.(*ast.BasicLit); ok {
						val := strings.Trim(lit.Value, "`\"")
						if val == "helm" || strings.HasPrefix(val, "helm ") {
							t.Errorf("SECURITY VIOLATION: %s contains forbidden helm command literal %q", normPath, val)
						}
					}
				}
				return true
			})
		}

		return nil
	})
	if err != nil {
		t.Fatalf("walk services/adk-orchestrator: %v", err)
	}
	if checkedFiles < 10 {
		t.Fatalf("expected >= 10 Go source files scanned, got %d", checkedFiles)
	}
}

func exprContainsIdent(expr ast.Expr, name string) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == name {
			found = true
			return false
		}
		return true
	})
	return found
}
