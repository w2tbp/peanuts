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

// serverSymbols are net/http symbols that may only appear in internal/server.
var serverSymbols = map[string]bool{
	"Handler":           true,
	"HandlerFunc":       true,
	"ServeMux":          true,
	"Serve":             true,
	"ServeTLS":          true,
	"ListenAndServe":    true,
	"ListenAndServeTLS": true,
	"ResponseWriter":    true,
}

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

		inStorage := strings.HasPrefix(rel, "internal/storage/")
		inServer := strings.HasPrefix(rel, "internal/server/")
		inApp := strings.HasPrefix(rel, "internal/app/")
		inQQ := strings.HasPrefix(rel, "internal/channel/qqofficial/")

		// Files in internal/server need only their imports; all other files are
		// parsed once with the full AST for the net/http symbol check.
		mode := parser.Mode(0)
		if inServer {
			mode = parser.ImportsOnly
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(fset, path, src, mode)
		if err != nil {
			return err
		}
		// Resolve the actual local name of "net/http" so aliased imports are
		// covered by the selector check below.
		httpNames := map[string]bool{}
		dotHTTP := false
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
			if p != "net/http" || inServer {
				continue
			}
			name := "http"
			if imp.Name != nil {
				name = imp.Name.Name
			}
			switch name {
			case ".":
				dotHTTP = true
			case "_":
			default:
				httpNames[name] = true
			}
		}

		if inServer {
			return nil
		}
		// A dot import hides the package qualifier entirely; reject it outright
		// rather than guessing which unqualified identifiers are server symbols.
		if dotHTTP {
			httpViolations = append(httpViolations, rel+": dot-import net/http")
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			ident, ok := sel.X.(*ast.Ident)
			if !ok || !httpNames[ident.Name] || !serverSymbols[sel.Sel.Name] {
				return true
			}
			httpViolations = append(httpViolations, rel+": "+ident.Name+"."+sel.Sel.Name)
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
