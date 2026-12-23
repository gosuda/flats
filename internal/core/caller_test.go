package core

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/store"
)

// A request that a token authenticates names the token as its audit actor, as the requester of an approval and in the
// surface of a flat event; WithRequester names the requester of another request (rules 45, 52 and 59).
func TestCallerRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tok := Token{ID: "tok-1", Name: "ci", Scope: store.TokenScopeAgent}
	withToken := WithToken(WithRequester(WithAuditActor(ctx, HostCLIActor), "cli"), tok)
	if got := AuditActorOf(withToken); got != `token "ci"` {
		t.Errorf("audit actor = %q", got)
	}
	if got, ok := TokenOf(withToken); !ok || got != tok {
		t.Errorf("TokenOf = %+v %v", got, ok)
	}
	for _, c := range []struct {
		ctx      context.Context
		id, by   string
		surfaced string
	}{
		{withToken, "tok-1", "token:ci", `mcp with token "ci"`},
		{WithRequester(ctx, "cli"), "", "cli", "mcp"},
		{WithRequester(ctx, "ann@example.com"), "", "ann@example.com", "mcp"},
		{ctx, "", "", "mcp"},
	} {
		id, by := requester(c.ctx)
		if id != c.id || by != c.by || surface(c.ctx, ViaMCP) != c.surfaced {
			t.Errorf("requester = %q %q, surface = %q; want %q %q %q", id, by, surface(c.ctx, ViaMCP), c.id, c.by, c.surfaced)
		}
	}
}

// The arrival of a token request is computed only for a write of its last use: at the first use, not again within the
// minute, and once more when the minute has passed (rule 44).
func TestTokenUseArrivalOnlyForAWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := newTestService(t)
	start := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	var at atomic.Int64
	s.now = func() time.Time { return start.Add(time.Duration(at.Load())) }
	created, err := s.CreateClientToken(ctx, TokenRequest{Name: "ci", Scope: "agent"}, ViaCLI)
	if err != nil {
		t.Fatal(err)
	}
	arrivals := 0
	for _, step := range []struct {
		at   time.Duration
		want int
	}{{0, 1}, {59 * time.Second, 1}, {time.Minute, 2}} {
		at.Store(int64(step.at))
		tok, ok, err := s.AuthenticateToken(ctx, created.Value)
		if err != nil || !ok {
			t.Fatalf("at %s: %v %v", step.at, ok, err)
		}
		s.RecordTokenUse(ctx, tok, func() string { arrivals++; return "local" })
		if arrivals != step.want {
			t.Errorf("at %s: %d arrival tests, want %d", step.at, arrivals, step.want)
		}
	}
}

// Every text of package core that names the surface of a request names it through surface, which adds the client
// token (rule 45): no fmt call and no string concatenation formats a parameter of type Via itself, except in surface.
// The test reads the source, as TestErrorCategoriesMatchSource does, so it checks a new event text too.
func TestEventTextsNameTheToken(t *testing.T) {
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Name.Name == "surface" {
				continue
			}
			vias := viaParams(fn.Type)
			if len(vias) == 0 {
				continue
			}
			checked++
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				var operands []ast.Expr
				switch n := n.(type) {
				case *ast.CallExpr:
					if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
						if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "fmt" {
							operands = n.Args
						}
					}
				case *ast.BinaryExpr:
					if n.Op == token.ADD {
						operands = []ast.Expr{n.X, n.Y}
					}
				}
				for _, e := range operands {
					if c, ok := e.(*ast.CallExpr); ok && len(c.Args) == 1 {
						if conv, ok := c.Fun.(*ast.Ident); ok && conv.Name == "string" {
							e = c.Args[0]
						}
					}
					if id, ok := e.(*ast.Ident); ok && vias[id.Name] {
						t.Errorf("%s formats %s without surface (%s)", fn.Name.Name, id.Name, fset.Position(id.Pos()))
					}
				}
				return true
			})
		}
	}
	if checked == 0 {
		t.Fatal("no function of package core has a parameter of type Via")
	}
}

// viaParams returns the names of the parameters of type Via in ft.
func viaParams(ft *ast.FuncType) map[string]bool {
	names := map[string]bool{}
	for _, p := range ft.Params.List {
		if id, ok := p.Type.(*ast.Ident); ok && id.Name == "Via" {
			for _, n := range p.Names {
				names[n.Name] = true
			}
		}
	}
	return names
}
