package app

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	gostdruntime "runtime"
	"slices"
	"testing"
)

func TestRunAcquiresSingleInstanceBeforeBackendBoot(t *testing.T) {
	t.Parallel()
	_, file, _, ok := gostdruntime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller")
	}
	source, err := parser.ParseFile(token.NewFileSet(), filepath.Join(filepath.Dir(file), "app.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	for _, decl := range source.Decls {
		run, ok := decl.(*ast.FuncDecl)
		if !ok || run.Recv != nil || run.Name.Name != "Run" {
			continue
		}
		for _, stmt := range run.Body.List {
			var expr ast.Expr
			switch stmt := stmt.(type) {
			case *ast.ExprStmt:
				expr = stmt.X
			case *ast.AssignStmt:
				if len(stmt.Rhs) == 1 {
					expr = stmt.Rhs[0]
				}
			}
			call, ok := ast.Unparen(expr).(*ast.CallExpr)
			if !ok {
				continue
			}
			switch fun := ast.Unparen(call.Fun).(type) {
			case *ast.Ident:
				if fun.Name == "waitPendingRelaunch" || fun.Name == "bootRuntime" {
					calls = append(calls, fun.Name)
				}
			case *ast.SelectorExpr:
				if pkg, ok := fun.X.(*ast.Ident); ok && pkg.Name == "fairy" && fun.Sel.Name == "SingleInstance" {
					calls = append(calls, "fairy.SingleInstance")
				}
			}
		}
		break
	}

	want := []string{"waitPendingRelaunch", "fairy.SingleInstance", "bootRuntime"}
	if !slices.Equal(calls, want) {
		t.Fatalf("startup calls = %v, want %v", calls, want)
	}
}
