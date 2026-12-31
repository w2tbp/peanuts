package internal_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// TestArchitectureHardRules enforces the three hard rules declared in AGENTS.md.
func TestArchitectureHardRules(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve test file location")
	}
	root := filepath.Dir(filepath.Dir(file))

	var sqlViolations, qqViolations, httpViolations []string
	fset := token.NewFileSet()

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "dist", "build", "data", "vendor":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)

		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(fset, path, src, parser.ImportsOnly)
		if err != nil {
			return err
		}
		inStorage := strings.HasPrefix(rel, "internal/storage/")
		inServer := strings.HasPrefix(rel, "internal/server/")
		inApp := strings.HasPrefix(rel, "internal/app/")
		inQQ := strings.HasPrefix(rel, "internal/channel/qqofficial/")

		for _, imp := range f.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if p == "database/sql" && !inStorage {
				sqlViolations = append(sqlViolations, rel)
			}
			if strings.HasPrefix(p, "peanuts/internal/channel/qqofficial") && !inApp && !inQQ {
				qqViolations = append(qqViolations, rel)
			}
		}

		if inServer {
			return nil
		}
		af, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			return err
		}
		ast.Inspect(af, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			ident, ok := sel.X.(*ast.Ident)
			if !ok || ident.Name != "http" {
				return true
			}
			switch sel.Sel.Name {
			case "Handler", "Serve", "ListenAndServe", "ResponseWriter":
				httpViolations = append(httpViolations, rel+": http."+sel.Sel.Name)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk repo: %v", err)
	}

	if len(sqlViolations) > 0 {
		t.Errorf("database/sql imported outside internal/storage: %v", sqlViolations)
	}
	if len(qqViolations) > 0 {
		t.Errorf("channel/qqofficial imported outside internal/app and itself: %v", qqViolations)
	}
	if len(httpViolations) > 0 {
		t.Errorf("net/http server symbols outside internal/server: %v", httpViolations)
	}
}
