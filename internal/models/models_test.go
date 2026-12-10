package models

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// Every figure about a model comes from the platform. A number written into
// models.go is a window or a budget typed by hand, which is how the old table
// drifted from what is served.
func TestModelsGoHoldsNoFigure(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "models.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(file, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && (lit.Kind == token.INT || lit.Kind == token.FLOAT) {
			t.Errorf("models.go has the number %s in it", lit.Value)
		}
		return true
	})
}
