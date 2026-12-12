package cli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// notHooks are the exported package-level variables that are not hooks: usage
// texts whose defaults still print a usable line.
var notHooks = []string{"ConfigUsage", "KeyUsage"}

// Every exported package-level variable, whatever its type or form of
// declaration, is a hook in the hooks table or is listed in notHooks. Each
// entry of the table is written {"Name", &Name}, so its name is the variable it
// checks.
func TestHooksNameEveryHook(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var declared, listed []string
	var table *ast.CompositeLit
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
				for i, n := range v.Names {
					if n.IsExported() {
						declared = append(declared, n.Name)
					}
					if n.Name == "hooks" && i < len(v.Values) {
						table, _ = v.Values[i].(*ast.CompositeLit)
					}
				}
			}
		}
	}
	if table == nil {
		t.Fatal("found no hooks table")
	}
	for _, elt := range table.Elts {
		name, ok := tableEntry(elt)
		if !ok {
			t.Errorf("the hooks entry at %s is not written {\"Name\", &Name}", fset.Position(elt.Pos()))
			continue
		}
		listed = append(listed, name)
	}
	if len(listed) != len(hooks) {
		t.Errorf("the hooks table has %d entries in its source and %d at run time", len(listed), len(hooks))
	}
	want := append(slices.Clone(listed), notHooks...)
	slices.Sort(declared)
	slices.Sort(want)
	if !slices.Equal(declared, want) {
		t.Errorf("hooks and notHooks name %v, the package declares %v", want, declared)
	}
	if len(listed) == 0 {
		t.Error("found no hook in the table")
	}
}

// tableEntry returns Name for an entry written {"Name", &Name}.
func tableEntry(elt ast.Expr) (string, bool) {
	lit, ok := elt.(*ast.CompositeLit)
	if !ok || len(lit.Elts) != 2 {
		return "", false
	}
	s, ok := lit.Elts[0].(*ast.BasicLit)
	if !ok || s.Kind != token.STRING {
		return "", false
	}
	name, err := strconv.Unquote(s.Value)
	if err != nil {
		return "", false
	}
	addr, ok := lit.Elts[1].(*ast.UnaryExpr)
	if !ok || addr.Op != token.AND {
		return "", false
	}
	id, ok := addr.X.(*ast.Ident)
	return name, ok && id.Name == name
}

// Unwired names a hook exactly when it is nil.
func TestUnwiredNamesNilHooks(t *testing.T) {
	for _, h := range hooks {
		v := reflect.ValueOf(h.ptr).Elem()
		saved := reflect.New(v.Type()).Elem()
		saved.Set(v)
		v.SetZero()
		if !slices.Contains(Unwired(), h.name) {
			t.Errorf("Unwired leaves out %s while it is nil", h.name)
		}
		if v.Kind() == reflect.Func {
			v.Set(reflect.MakeFunc(v.Type(), func([]reflect.Value) []reflect.Value {
				panic("not called")
			}))
			if slices.Contains(Unwired(), h.name) {
				t.Errorf("Unwired names %s while it is set", h.name)
			}
		}
		v.Set(saved)
	}
}
