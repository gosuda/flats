package mcpx

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gosuda/flats/internal/cli"
	"github.com/gosuda/flats/internal/core"
	"github.com/gosuda/flats/internal/notebook"
)

// A row with text is written and read in the same way through the tools, the
// HTTP API and the CLI.
func TestNotebookRowIsTheSameEverywhere(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	const slug = "rows"
	if _, err := e.svc.CreateNotebook(t.Context(), slug, "Rows", core.ViaMCP); err != nil {
		t.Fatal(err)
	}
	home := integratedNotebookGet(t, e, slug, map[string]any{}).Tree[0].Ref
	tmp := func(name string) map[string]any { return map[string]any{"tmp": name} }
	place := func(holder any) map[string]any { return map[string]any{"page": holder, "parent": nil, "before": nil} }
	paragraph := func(ref string, holder any, text string) map[string]any {
		return map[string]any{"op": "create_block", "ref": ref, "place": place(holder), "content": map[string]any{"kind": "paragraph", "text": []any{map[string]any{"text": text, "marks": []any{}}}}}
	}
	command := func(args ...string) []byte {
		t.Helper()
		var out, errw bytes.Buffer
		code := cli.Run(t.Context(), append([]string{"--url", e.management.URL, "--json"}, args...), cli.Env{Stdout: &out, Stderr: &errw, ConfigDir: t.TempDir(), HTTP: e.management.Client()})
		if code != 0 {
			t.Fatalf("%v: exit %d: %s%s", args, code, out.Bytes(), errw.Bytes())
		}
		return out.Bytes()
	}
	request := func(method string, query url.Values, body any) []byte {
		t.Helper()
		var in io.Reader
		if body != nil {
			in = bytes.NewReader(integratedNotebookJSON(t, body))
		}
		r, err := http.NewRequestWithContext(t.Context(), method, e.management.URL+"/api/flats/"+slug+"/notebook?"+query.Encode(), in)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", "application/json")
		resp, err := e.management.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %v: %d %s %v", method, query, resp.StatusCode, raw, err)
		}
		return raw
	}

	var created notebook.WriteResult
	if text, bad := call(t, e.local, "update_notebook", map[string]any{"slug": slug, "op_id": "setup", "ops": []any{
		map[string]any{"op": "create_database", "ref": "db", "block_ref": "table", "place": place(home), "title": "Things"},
		map[string]any{"op": "create_row", "ref": "row", "database": tmp("db"), "before": nil, "cells": []any{map[string]any{"property": tmp("db.title"), "value": "First"}}},
		map[string]any{"op": "create_page", "ref": "notes", "parent": nil, "before": nil, "title": "Notes"},
		paragraph("moved", tmp("notes"), "from a page"),
		paragraph("one", tmp("row"), "through the tool"),
	}}, &created); bad {
		t.Fatal(text)
	}
	row, notes := created.Refs["row"].Ref, created.Refs["notes"].Ref
	if text, bad := call(t, e.local, "update_notebook", map[string]any{"slug": slug, "op_id": "move", "ops": []any{
		map[string]any{"op": "move_page_into_row", "page": notes, "row": row},
	}}, nil); bad {
		t.Fatal(text)
	}
	request("POST", nil, map[string]any{"op_id": "http", "ops": []any{paragraph("two", row, "through HTTP")}})
	file := filepath.Join(t.TempDir(), "ops.json")
	if err := os.WriteFile(file, integratedNotebookJSON(t, map[string]any{"op_id": "cli", "ops": []any{
		map[string]any{"op": "markdown_to_blocks", "place": place(row), "markdown": "## Head\n\n| A |\n| --- |\n| 1 |", "asset_refs": []any{}},
	}}), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := command("notebook", "apply", slug, file); !bytes.Contains(out, []byte(`"table_in_row"`)) {
		t.Fatalf("the CLI does not say that the table became code: %s", out)
	}

	decode := func(raw []byte) (fields map[string]any) {
		t.Helper()
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatalf("%v: %s", err, raw)
		}
		return fields
	}
	revision := strconv.Itoa(*integratedNotebookGet(t, e, slug, map[string]any{}).Revision)
	const want = "from a page|through HTTP|Head|| A |\n| --- |\n| 1 |"
	for _, query := range []map[string]string{
		{"row": string(row.ID)},
		{"row": string(row.ID), "format": "markdown"},
		{"row": string(row.ID), "revision": revision},
		{"row": string(row.ID), "revision": revision, "format": "markdown"},
		{"row": string(row.ID), "revision": revision, "limit": "50"},
		{"database": string(created.Refs["db"].Ref.ID)},
		{"database": string(created.Refs["db"].Ref.ID), "revision": revision},
		{"page": string(home.ID), "format": "markdown"},
	} {
		t.Run(fmt.Sprint(query), func(t *testing.T) {
			values, args, flags := url.Values{}, map[string]any{"slug": slug}, []string{"notebook", "get", slug}
			for _, name := range slices.Sorted(maps.Keys(query)) {
				values.Set(name, query[name])
				flags = append(flags, "--"+name, query[name])
				if args[name] = query[name]; name == "revision" || name == "limit" {
					args[name] = json.Number(query[name])
				}
			}
			answers := map[string]map[string]any{"HTTP": decode(request("GET", values, nil))}
			var tool map[string]any
			if text, bad := call(t, e.local, "get_notebook", args, &tool); bad {
				t.Fatal(text)
			}
			answers["get_notebook"] = tool
			if query["revision"] != "" {
				var past map[string]any
				if text, bad := call(t, e.local, "get_revision", args, &past); bad {
					t.Fatal(text)
				}
				if read, ok := past["notebook"].(map[string]any); ok {
					past = read
				}
				answers["get_revision"] = past
			}
			var pages []map[string]any
			if err := json.Unmarshal(command(flags...), &pages); err != nil || len(pages) != 1 {
				t.Fatalf("%d answers of the CLI: %v", len(pages), err)
			}
			answers["CLI"] = pages[0]
			for name, answer := range answers {
				for _, other := range []map[string]any{answer, answers["HTTP"]} {
					maps.DeleteFunc(other, func(_ string, value any) bool { return value == nil })
				}
				if !reflect.DeepEqual(answer, answers["HTTP"]) {
					t.Errorf("%s answers\n%v\nHTTP\n%v", name, answer, answers["HTTP"])
				}
			}
			raw := string(integratedNotebookJSON(t, answers["HTTP"]))
			if query["row"] != "" {
				for _, part := range strings.Split("through the tool|"+want, "|") {
					if part = strings.TrimSpace(strings.Split(part, "\n")[0]); part != "" && !strings.Contains(raw, part) {
						t.Errorf("%q is missing in %s", part, raw)
					}
				}
			} else if query["database"] != "" && !strings.Contains(raw, `"body":true`) || query["page"] != "" && !strings.Contains(raw, `"row_bodies"`) {
				t.Errorf("nothing says that the row has text: %s", raw)
			}
		})
	}
}
