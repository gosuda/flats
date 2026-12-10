package cli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strings"
	"testing"
)

// Every exported package-level variable of a function type is a hook that a
// binary must wire, so hooks names each of them once and nothing else.
func TestHooksNameEveryHook(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var declared []string
	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, e.Name(), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.VAR {
				continue
			}
			for _, s := range g.Specs {
				v := s.(*ast.ValueSpec)
				if _, ok := v.Type.(*ast.FuncType); !ok {
					continue
				}
				for _, n := range v.Names {
					if n.IsExported() {
						declared = append(declared, n.Name)
					}
				}
			}
		}
	}
	var listed []string
	for _, h := range hooks {
		listed = append(listed, h.name)
	}
	slices.Sort(declared)
	slices.Sort(listed)
	if !slices.Equal(declared, listed) {
		t.Errorf("hooks names %v, the package declares %v", listed, declared)
	}
	if len(declared) == 0 {
		t.Error("found no hook declaration")
	}
}
