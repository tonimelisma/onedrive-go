package syncdecide

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.17.1
//
// A side that an item has is emptied by Item.empty alone, which keeps a folder's place: no
// other code makes a Held that says neither that the side has the item nor that it is gone.
func TestSources_NothingElseEmptiesASide(t *testing.T) {
	t.Parallel()

	for _, source := range synctest.ProductSources(t, ".", "../../syncstore") {
		for _, empty := range sidesEmptiedByHand(source.File) {
			assert.Fail(t, "a side is emptied by hand", "%s", source.Fset.Position(empty.Pos()))
		}
	}
}

// Validates: R-2.17.1
func TestSidesEmptiedByHand_WhatTheRuleRefuses(t *testing.T) {
	t.Parallel()

	for body, refused := range map[string]bool{
		"func f() { x.Sides[Here] = Held{} }":                             true,
		"func f() { x.Sides[Here] = syncdecide.Held{Wrote: 1} }":          true,
		"func f() { x.Sides = [sides]Held{} }":                            true,
		"func f() { none := Held{}; x.Sides[Here] = none }":               true,
		"func f() { none := [sides]Held{}; x.Sides = none }":              true,
		"func f() { x.Sides[Here] = Held{Presence: None} }":               true,
		"func f() { x.Sides[Here] = s.Held{Presence: s.None, Wrote: 1} }": true,
		"func f() { var left Held; x.Sides[Here] = left }":                true,
		"func f() { var left [sides]Held; x.Sides = left }":               true,
		"func f() { var left Held = i.Sides[Here] }":                      false,
		"func empty() { left := Held{} }":                                 true,
		"func (i *Item) empty() { left := Held{} }":                       false,
		"func f() { x.Sides[Here] = Held{Presence: Gone} }":               false,
		"func f() { held := Held{Presence: is} }":                         false,
	} {
		file, err := parser.ParseFile(token.NewFileSet(), "", "package p\n"+body, parser.SkipObjectResolution)
		require.NoError(t, err)
		assert.Equal(t, refused, len(sidesEmptiedByHand(file)) > 0, body)
	}
}

// sidesEmptiedByHand are the empty sides that code of the file assigns, or declares and leaves
// without a value, but for Item.empty.
func sidesEmptiedByHand(file *ast.File) (found []ast.Node) {
	ast.Inspect(file, func(node ast.Node) bool {
		if f, ok := node.(*ast.FuncDecl); ok && f.Recv != nil && f.Name.Name == "empty" {
			return false
		}
		if spec, ok := node.(*ast.ValueSpec); ok && len(spec.Values) == 0 && isHeld(spec.Type) {
			found = append(found, spec)
		}
		if assign, ok := node.(*ast.AssignStmt); ok {
			for _, value := range assign.Rhs {
				if lit, ok := value.(*ast.CompositeLit); ok && emptiesASide(lit) {
					found = append(found, lit)
				}
			}
		}

		return true
	})

	return found
}

// emptiesASide reports whether the literal is a Held whose Presence is none, said or not, or
// one for each side.
func emptiesASide(lit *ast.CompositeLit) bool {
	return isHeld(lit.Type) && !slices.ContainsFunc(lit.Elts, func(field ast.Expr) bool {
		pair, ok := field.(*ast.KeyValueExpr)

		return ok && lastName(pair.Key) == "Presence" && lastName(pair.Value) != "None"
	})
}

// isHeld reports whether the type is Held, or one for each side.
func isHeld(of ast.Expr) bool {
	if array, ok := of.(*ast.ArrayType); ok {
		of = array.Elt
	}

	return lastName(of) == "Held"
}

// lastName is the name an expression ends with: Held of both Held and syncdecide.Held.
func lastName(expr ast.Expr) string {
	if qualified, ok := expr.(*ast.SelectorExpr); ok {
		expr = qualified.Sel
	}
	if name, ok := expr.(*ast.Ident); ok {
		return name.Name
	}

	return ""
}
