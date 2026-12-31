package mcpx

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/cli"
	"github.com/gosuda/flats/internal/core"
	"github.com/gosuda/flats/internal/notebook"
)

// notebookFilterText is value as a query or a command line has it.
func notebookFilterText(t *testing.T, value any) string {
	t.Helper()
	switch value := value.(type) {
	case string:
		return value
	case notebook.ID:
		return string(value)
	}
	return string(integratedNotebookJSON(t, value))
}

// TestNotebookFilterAdapters reads rows through a filter by every way in: a
// filter, a day or a time zone that one of them drops or refuses shows here.
func TestNotebookFilterAdapters(t *testing.T) {
	e := newEnv(t)
	const slug, friday = "filtered-notes", "2026-10-30"
	if _, err := e.svc.CreateNotebook(t.Context(), slug, "Filtered notes", core.ViaMCP); err != nil {
		t.Fatal(err)
	}
	page := integratedNotebookGet(t, e, slug, map[string]any{}).Tree[0].Ref
	tmp := func(name string) map[string]string { return map[string]string{"tmp": name} }
	property := func(ref, kind string) map[string]any {
		return map[string]any{"op": "create_property", "ref": ref, "database": tmp("db"), "definition": map[string]any{"name": ref, "type": kind}}
	}
	option := func(ref, property string) map[string]any {
		return map[string]any{"op": "create_option", "ref": ref, "property": tmp(property), "name": ref, "color": "gray"}
	}
	ops := []any{
		map[string]any{"op": "create_database", "ref": "db", "block_ref": "owner", "place": map[string]any{"page": page, "parent": nil, "before": nil}, "title": "Tasks", "title_property_name": "Task"},
		property("points", "number"), property("stage", "select"), property("tags", "multi_select"), property("due", "date"), property("day", "date"),
		option("open", "stage"), option("doing", "stage"), option("done", "stage"),
		option("red", "tags"), option("blue", "tags"),
	}
	row := func(title string, cells map[string]any) {
		values := []any{map[string]any{"property": tmp("db.title"), "value": title}}
		for _, name := range []string{"points", "stage", "tags", "due", "day"} {
			if value, ok := cells[name]; ok {
				values = append(values, map[string]any{"property": tmp(name), "value": value})
			}
		}
		ops = append(ops, map[string]any{"op": "create_row", "ref": "row-" + title, "database": tmp("db"), "before": nil, "cells": values})
	}
	row("a", map[string]any{"points": "1", "stage": tmp("open"), "tags": []any{tmp("red")}, "due": friday})
	row("b", map[string]any{"points": "2.5", "stage": tmp("doing"), "tags": []any{tmp("red"), tmp("blue")}, "due": "2026-10-29"})
	row("c", map[string]any{"points": "5", "stage": tmp("done"), "tags": []any{tmp("blue")}, "due": "2026-10-31"})
	row("d", map[string]any{"points": "8", "due": "2026-10-25"})
	row("e", map[string]any{"due": "2026-11-02"})
	row("f", map[string]any{"due": "2026-09-30"})
	// The rows of the time zones are named by their day, which has a property of
	// its own, so the date of this machine changes nothing for the others.
	now := time.Now().UTC()
	for n := -2; n <= 2; n++ {
		day := now.AddDate(0, 0, n).Format(time.DateOnly)
		row(day, map[string]any{"day": day})
	}
	written, err := e.svc.UpdateNotebook(t.Context(), slug, integratedNotebookJSON(t, map[string]any{"op_id": "filtered", "ops": ops}), core.ViaMCP)
	if err != nil {
		t.Fatal(err)
	}
	var result notebook.WriteResult
	if err := json.Unmarshal(written.Result, &result); err != nil || !result.Mapping.Complete {
		t.Fatalf("fixture write: %+v %v", written, err)
	}
	database, title := result.Refs["db"].Ref.ID, result.Refs["db.title"].Ref.ID

	// Each way in returns the read as it came. A read of the revision uses the
	// references of that revision.
	adapters := []struct {
		name string
		past bool
		read func(t *testing.T, query map[string]any) []byte
	}{
		{"get_notebook", false, func(t *testing.T, query map[string]any) []byte {
			t.Helper()
			args := map[string]any{"slug": slug}
			maps.Copy(args, query)
			var out json.RawMessage
			if text, bad := call(t, e.local, "get_notebook", args, &out); bad {
				t.Fatalf("get_notebook: %s", text)
			}
			return out
		}},
		{"get_revision", true, func(t *testing.T, query map[string]any) []byte {
			t.Helper()
			args := map[string]any{"slug": slug, "revision": written.Revision}
			maps.Copy(args, query)
			var out struct {
				Notebook json.RawMessage `json:"notebook"`
			}
			if text, bad := call(t, e.local, "get_revision", args, &out); bad {
				t.Fatalf("get_revision: %s", text)
			}
			return out.Notebook
		}},
		{"API", false, func(t *testing.T, query map[string]any) []byte {
			t.Helper()
			values := url.Values{}
			for key, value := range query {
				values.Set(key, notebookFilterText(t, value))
			}
			status, _, raw := integratedNotebookHTTP(t, e.management.URL, "GET", "/api/flats/"+slug+"/notebook?"+values.Encode(), nil)
			if status != http.StatusOK {
				t.Fatalf("GET = %d %s", status, raw)
			}
			return raw
		}},
		{"CLI", true, func(t *testing.T, query map[string]any) []byte {
			t.Helper()
			args := []string{"--url", e.management.URL, "--json", "notebook", "get", slug, "--revision", strconv.Itoa(written.Revision)}
			for key, value := range query {
				args = append(args, "--"+strings.ReplaceAll(key, "_", "-"), notebookFilterText(t, value))
			}
			var out, errw bytes.Buffer
			if code := cli.Run(t.Context(), args, cli.Env{Stdout: &out, Stderr: &errw, ConfigDir: t.TempDir(), HTTP: e.management.Client()}); code != 0 {
				t.Fatalf("CLI exit %d: %s%s", code, out.String(), errw.String())
			}
			var pages []json.RawMessage
			if err := json.Unmarshal(out.Bytes(), &pages); err != nil || len(pages) != 1 {
				t.Fatalf("CLI pages: %d %v", len(pages), err)
			}
			return pages[0]
		}},
	}

	for _, adapter := range adapters {
		t.Run(adapter.name, func(t *testing.T) {
			// read returns the titles of the rows and the day that they count from.
			read := func(t *testing.T, filter []any, day map[string]any) ([]string, string) {
				t.Helper()
				query := map[string]any{"database": database, "filter": filter}
				maps.Copy(query, day)
				raw := adapter.read(t, query)
				var out struct {
					notebookHistoryRead
					Today string `json:"today"`
				}
				if err := json.Unmarshal(raw, &out); err != nil || !out.Complete {
					t.Fatalf("read %s: %v", raw, err)
				}
				var rows []string
				for _, row := range out.Rows {
					rows = append(rows, row.Cells[title].Value.(string))
				}
				return rows, out.Today
			}
			refs := map[notebook.ID]notebook.Ref{}
			for _, made := range result.Refs {
				refs[made.Ref.ID] = made.Ref
			}
			if adapter.past {
				var out notebookHistoryRead
				if err := json.Unmarshal(adapter.read(t, map[string]any{"database": database}), &out); err != nil {
					t.Fatal(err)
				}
				for _, item := range out.Schema {
					refs[item.Ref.ID] = item.Ref
				}
			}
			ref := func(name string) notebook.Ref { return refs[result.Refs[name].Ref.ID] }
			condition := func(property, op string, value any) map[string]any {
				return map[string]any{"property": ref(property), "op": op, "value": value}
			}
			options := func(names ...string) []any {
				refs := []any{}
				for _, name := range names {
					refs = append(refs, ref(name))
				}
				return refs
			}
			relative := func(value any) []any { return []any{condition("due", "is relative to today", value)} }
			// The rows of the time zones have no due day.
			dated := condition("due", "after", "2000-01-01")
			cases := []struct {
				name   string
				filter []any
				want   []string
				today  string // only a filter relative to today has a day
			}{
				{"number is between", []any{condition("points", "is between", []string{"2.5", "5"})}, []string{"b", "c"}, ""},
				{"date is between", []any{condition("due", "is between", []string{"2026-10-29", "2026-10-30"})}, []string{"a", "b"}, ""},
				{"is none of", []any{dated, condition("stage", "is none of", options("open", "doing"))}, []string{"c", "d", "e", "f"}, ""},
				{"contains any of", []any{condition("tags", "contains any of", options("red", "blue"))}, []string{"a", "b", "c"}, ""},
				{"contains all of", []any{condition("tags", "contains all of", options("red", "blue"))}, []string{"b"}, ""},
				{"contains none of", []any{dated, condition("tags", "contains none of", options("red"))}, []string{"c", "d", "e", "f"}, ""},
				{"any", []any{map[string]any{"any": []any{condition("stage", "is", ref("open")), condition("points", "=", "8")}}}, []string{"a", "d"}, ""},
				{"any with all", []any{map[string]any{"any": []any{
					condition("points", "=", "8"),
					map[string]any{"all": []any{condition("tags", "contains", ref("red")), condition("points", ">", "2")}},
				}}}, []string{"b", "d"}, ""},
				{"today", relative("today"), []string{"a"}, friday},
				{"yesterday", relative("yesterday"), []string{"b"}, friday},
				{"tomorrow", relative("tomorrow"), []string{"c"}, friday},
				{"this week", relative("this week"), []string{"a", "b", "c"}, friday},
				{"last week", relative("last week"), []string{"d"}, friday},
				{"next week", relative("next week"), []string{"e"}, friday},
				{"this month", relative("this month"), []string{"a", "b", "c", "d"}, friday},
				{"last month", relative("last month"), []string{"f"}, friday},
				{"next month", relative("next month"), []string{"e"}, friday},
				{"past days", relative(map[string]int{"past_days": 6}), []string{"a", "b", "d"}, friday},
				{"next days", relative(map[string]int{"next_days": 4}), []string{"a", "c", "e"}, friday},
			}
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					rows, today := read(t, c.filter, map[string]any{"today": friday})
					if today != c.today || !slices.Equal(rows, c.want) {
						t.Fatalf("read = %v on %q, want %v on %q", rows, today, c.want, c.today)
					}
				})
			}
			// These two zones never have the same day: they are 26 hours apart.
			for _, name := range []string{"Pacific/Kiritimati", "Etc/GMT+12", ""} {
				t.Run("time zone "+name, func(t *testing.T) {
					at, err := time.LoadLocation(name) // "" is UTC, the day without a zone
					if err != nil {
						t.Fatal(err)
					}
					day := map[string]any{}
					if name != "" {
						day["time_zone"] = name
					}
					earliest := time.Now().In(at).Format(time.DateOnly)
					rows, today := read(t, []any{condition("day", "is relative to today", "today")}, day)
					latest := time.Now().In(at).Format(time.DateOnly)
					if today != earliest && today != latest || !slices.Equal(rows, []string{today}) {
						t.Fatalf("read = %v on %q, want the row of %s", rows, today, latest)
					}
				})
			}
		})
	}
}
