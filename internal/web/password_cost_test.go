package web

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// TestPasswordCostOnlyLoweredByTests: passwordCost is lowered by TestMain alone, so no non-test
// file may write to it or take its address (a build of the package without its tests keeps
// bcrypt.DefaultCost). The check is on the syntax tree, so one-line forms are caught too.
func TestPasswordCostOnlyLoweredByTests(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	isCost := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return ok && id.Name == "passwordCost"
	}
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		bad := func(n ast.Node, what string) {
			t.Errorf("%s changes passwordCost outside tests (%s)", fset.Position(n.Pos()), what)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				for _, l := range n.Lhs {
					if isCost(l) {
						bad(n, "assignment")
					}
				}
			case *ast.IncDecStmt:
				if isCost(n.X) {
					bad(n, "increment/decrement")
				}
			case *ast.UnaryExpr:
				if n.Op == token.AND && isCost(n.X) {
					bad(n, "address taken")
				}
			case *ast.RangeStmt:
				if isCost(n.Key) || isCost(n.Value) {
					bad(n, "range target")
				}
			case *ast.ValueSpec:
				for i, name := range n.Names {
					if name.Name != "passwordCost" {
						continue
					}
					if len(n.Values) != len(n.Names) || !isSelector(n.Values[i], "bcrypt", "DefaultCost") {
						bad(n, "declaration not initialised to bcrypt.DefaultCost")
					}
				}
			}
			return true
		})
	}
}

func isSelector(e ast.Expr, pkg, name string) bool {
	s, ok := e.(*ast.SelectorExpr)
	if !ok || s.Sel.Name != name {
		return false
	}
	id, ok := s.X.(*ast.Ident)
	return ok && id.Name == pkg
}
