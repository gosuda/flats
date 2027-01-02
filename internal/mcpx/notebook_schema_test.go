package mcpx

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/gosuda/flats/internal/notebook"
)

func notebookResolveSchema(t *testing.T, schema map[string]any) *jsonschema.Resolved {
	t.Helper()
	raw, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	resolved, err := s.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func notebookSchemaSample(s map[string]any, defs map[string]any) any {
	if ref, ok := s["$ref"].(string); ok {
		return notebookSchemaSample(defs[strings.TrimPrefix(ref, "#/$defs/")].(map[string]any), defs)
	}
	if alternatives, ok := s["oneOf"].([]map[string]any); ok {
		return notebookSchemaSample(alternatives[0], defs)
	}
	if values, ok := s["enum"].([]string); ok {
		return values[0]
	}
	switch s["type"] {
	case "object":
		v := map[string]any{}
		for _, key := range s["required"].([]string) {
			v[key] = notebookSchemaSample(s["properties"].(map[string]any)[key].(map[string]any), defs)
		}
		return v
	case "array":
		v := make([]any, 0)
		if n, ok := s["minItems"].(int); ok {
			for range n {
				v = append(v, notebookSchemaSample(s["items"].(map[string]any), defs))
			}
		}
		return v
	case "boolean":
		return false
	case "integer":
		if n, ok := s["minimum"].(int); ok {
			return n
		}
		return 1
	case "null":
		return nil
	case "string":
		pattern, _ := s["pattern"].(string)
		if strings.Contains(pattern, "{25}") {
			prefix := strings.SplitN(strings.TrimPrefix(pattern, "^"), "_", 2)[0]
			if strings.HasPrefix(prefix, "(") {
				prefix = "p"
			}
			return prefix + "_" + strings.Repeat("a", 26)
		}
		switch pattern {
		case "^[0-9a-f]{64}$":
			return strings.Repeat("0", 64)
		case "^[1-9][0-9]*$", "^(0|[1-9][0-9]*)$":
			return "1"
		case `^[+-]?([0-9]+(\.[0-9]*)?|\.[0-9]+)([eE][+-]?[0-9]+)?$`:
			return "1.25"
		case `^[0-9]{4}-[0-9]{2}-[0-9]{2}(T[0-9]{2}:[0-9]{2}:[0-9]{2})?$`:
			return "2026-10-30"
		}
		return "x"
	}
	panic("unknown schema")
}

func TestNotebookSchemaOperations(t *testing.T) {
	schema := notebookUpdateSchema()
	resolved := notebookResolveSchema(t, schema)
	defs := schema["$defs"].(map[string]any)
	variants := schema["properties"].(map[string]any)["ops"].(map[string]any)["items"].(map[string]any)["oneOf"].([]map[string]any)
	if len(variants) != 32 {
		t.Fatalf("got %d operations", len(variants))
	}
	for _, variant := range variants {
		op := notebookSchemaSample(variant, defs).(map[string]any)
		t.Run(op["op"].(string), func(t *testing.T) {
			request := map[string]any{"slug": "notes", "op_id": "test-1", "ops": []any{op}}
			if err := resolved.Validate(request); err != nil {
				t.Fatal(err)
			}
			for _, key := range variant["required"].([]string) {
				value := op[key]
				delete(op, key)
				if resolved.Validate(request) == nil {
					t.Errorf("accepted missing %s", key)
				}
				op[key] = value
			}
			for _, key := range []string{"unknown", "unit_id", "structure", "proposed_id", "block_proposed_id", "title_property_proposed_id", "view_proposed_id", "proposed_ids"} {
				op[key] = "x"
				if resolved.Validate(request) == nil {
					t.Errorf("accepted %s", key)
				}
				delete(op, key)
			}
		})
	}
}

// A block stands on a page or in a row.
func TestNotebookSchemaPlace(t *testing.T) {
	resolved := notebookResolveSchema(t, notebookUpdateSchema())
	for holder, valid := range map[string]bool{
		`{"id":"p_` + strings.Repeat("a", 26) + `","inc":"1"}`: true,
		`{"id":"r_` + strings.Repeat("a", 26) + `","inc":"1"}`: true,
		`{"tmp":"new"}`: true,
		`{"id":"b_` + strings.Repeat("a", 26) + `","inc":"1"}`: false,
		`{"id":"d_` + strings.Repeat("a", 26) + `","inc":"1"}`: false,
		`"r_` + strings.Repeat("a", 26) + `"`:                  false,
	} {
		for _, op := range []string{
			`{"op":"create_block","ref":"b","place":{"page":` + holder + `,"parent":null,"before":null},"content":{"kind":"divider"}}`,
			`{"op":"move_blocks","blocks":[{"id":"b_` + strings.Repeat("a", 26) + `","inc":"1"}],"place":{"page":` + holder + `,"parent":null,"after":{"tmp":"x"}}}`,
			`{"op":"markdown_to_blocks","place":{"page":` + holder + `,"parent":null,"before":null},"markdown":"x","asset_refs":[]}`,
		} {
			var request any
			if err := json.Unmarshal([]byte(`{"slug":"notes","op_id":"x","ops":[`+op+`]}`), &request); err != nil {
				t.Fatal(err)
			}
			if err := resolved.Validate(request); (err == nil) != valid {
				t.Errorf("valid=%t %s: %v", valid, op, err)
			}
		}
	}
}

func TestNotebookSchemaRead(t *testing.T) {
	resolved := notebookResolveSchema(t, notebookReadSchema())
	id := "p_" + strings.Repeat("a", 26)
	database := "d_" + strings.Repeat("a", 26)
	view := "v_" + strings.Repeat("a", 26)
	row := "r_" + strings.Repeat("a", 26)
	cases := []struct {
		raw   string
		valid bool
	}{
		{`{"slug":"notes"}`, true},
		{`{"slug":"notes","revision":1}`, true},
		{`{"slug":"notes","cursor":"next"}`, true},
		{`{"slug":"notes","op_id":"write-1","cursor":"next"}`, true},
		{`{"slug":"notes","cursor":"next","revision":1}`, false},
		{`{"slug":"notes","cursor":"next","limit":10}`, false},
		{`{"slug":"notes","op_id":"write-1"}`, false},
		{`{"slug":"notes","limit":2001}`, false},
		{`{"slug":"notes","revision":0}`, false},
		{`{"slug":"notes","page":"` + id + `","format":"markdown"}`, true},
		{`{"slug":"notes","page":{"id":"` + id + `","inc":"1"}}`, true},
		{`{"slug":"notes","page":{"id":"` + id + `","inc":"0"}}`, false},
		{`{"slug":"notes","page":"` + database + `"}`, false},
		{`{"slug":"notes","row":"` + row + `"}`, true},
		{`{"slug":"notes","row":{"id":"` + row + `","inc":"1"},"format":"markdown","limit":10}`, true},
		{`{"slug":"notes","revision":3,"row":"` + row + `","format":"markdown"}`, true},
		{`{"slug":"notes","row":"` + id + `"}`, false},
		{`{"slug":"notes","row":"` + row + `","page":"` + id + `"}`, false},
		{`{"slug":"notes","row":"` + row + `","database":"` + database + `"}`, false},
		{`{"slug":"notes","row":"` + row + `","view":"` + view + `"}`, false},
		{`{"slug":"notes","row":"` + row + `","sort":[]}`, false},
		{`{"slug":"notes","row":"` + row + `","today":"2024-02-29"}`, false},
		{`{"slug":"notes","database":"` + database + `","sort":[],"filter":[]}`, true},
		{`{"slug":"notes","database":"` + database + `","view":"` + view + `"}`, true},
		{`{"slug":"notes","database":"` + database + `","view":"` + view + `","sort":[]}`, false},
		{`{"slug":"notes","database":"` + database + `","page":"` + id + `"}`, false},
		{`{"slug":"notes","sort":[]}`, false},
		{`{"slug":"notes","database":"` + database + `","today":"2024-02-29"}`, true},
		{`{"slug":"notes","database":"` + database + `","filter":[],"time_zone":"Asia/Seoul"}`, true},
		{`{"slug":"notes","database":"` + database + `","view":"` + view + `","time_zone":"UTC"}`, true},
		{`{"slug":"notes","revision":3,"database":"` + database + `","view":"` + view + `","today":"2024-02-29"}`, true},
		{`{"slug":"notes","database":"` + database + `","today":"2024-02-29","time_zone":"UTC"}`, false},
		{`{"slug":"notes","database":"` + database + `","view":"` + view + `","today":"2024-02-29","time_zone":"UTC"}`, false},
		{`{"slug":"notes","database":"` + database + `","today":"1024-02-29"}`, false},
		{`{"slug":"notes","database":"` + database + `","today":"today"}`, false},
		{`{"slug":"notes","database":"` + database + `","time_zone":""}`, false},
		{`{"slug":"notes","page":"` + id + `","today":"2024-02-29"}`, false},
		{`{"slug":"notes","today":"2024-02-29"}`, false},
		{`{"slug":"notes","page":{"tmp":"new"}}`, false},
		{`{"slug":"notes","extra":true}`, false},
	}
	for _, c := range cases {
		var value any
		if err := json.Unmarshal([]byte(c.raw), &value); err != nil {
			t.Fatal(err)
		}
		err := resolved.Validate(value)
		if (err == nil) != c.valid {
			t.Errorf("valid=%v request=%s err=%v", c.valid, c.raw, err)
		}
	}
}

// The schema or the host refuses each filter that is not valid, and neither
// refuses one that is.
func TestNotebookSchemaFilter(t *testing.T) {
	property := `{"id":"pr_` + strings.Repeat("a", 26) + `","inc":"1"}`
	option := `{"id":"o_` + strings.Repeat("a", 26) + `","inc":"1"}`
	condition := func(op, value string) string {
		if value != "" {
			value = `,"value":` + value
		}
		return `{"property":` + property + `,"op":"` + op + `"` + value + `}`
	}
	a, b := condition("is empty", ""), condition("contains", `"x"`)
	all := `{"all":[` + a + `,` + b + `]}`
	valid := []string{
		a, b, condition("is", option), condition("is any of", `[`+option+`]`), condition("is any of", `[]`),
		condition("=", `"1e3"`), condition("before", `"2024-02-29"`),
		`{"any":[` + a + `,` + b + `]}`, `{"any":[` + all + `,` + b + `,` + all + `]}`,
		condition("is between", `["-1.5","2"]`), condition("is between", `["2024-02-28T10:00:00","2024-02-28"]`),
		condition("is relative to today", `{"past_days":1}`), condition("is relative to today", `{"next_days":3650}`),
	}
	for _, op := range []string{"is none of", "contains any of", "contains all of", "contains none of"} {
		valid = append(valid, condition(op, `[`+option+`,`+option+`]`))
	}
	for _, period := range []string{"today", "yesterday", "tomorrow", "this week", "last week", "next week", "this month", "last month", "next month"} {
		valid = append(valid, condition("is relative to today", `"`+period+`"`))
	}
	invalid := []string{
		all, `{"any":[` + a + `]}`, `{"any":[]}`, `{"any":[{"all":[` + a + `]},` + b + `]}`, `{"any":[` + a + `,{"any":[` + a + `,` + b + `]}]}`,
		`{"any":[` + a + `,{"all":[` + all + `,` + b + `]}]}`, `{"any":[` + a + `,` + b + `],"op":"is empty"}`,
		condition("is none of", `[]`), condition("is none of", option), condition("contains all of", `["x"]`), condition("contains none of", ""),
		condition("is between", `["1"]`), condition("is between", `["1","2","3"]`), condition("is between", `["2","1"]`), condition("is between", `["1","2024-02-28"]`),
		condition("is between", `["2024-02-29","2024-02-28"]`), condition("is between", `["2023-02-29","2024-02-28"]`), condition("is between", `"1"`),
		condition("is relative to today", `"this year"`), condition("is relative to today", `{"past_days":0}`), condition("is relative to today", `{"next_days":3651}`),
		condition("is relative to today", `{"past_days":1,"next_days":1}`), condition("is relative to today", `{}`), condition("is relative to today", ""), condition("is relative to now", `"today"`),
	}
	read, update := notebookResolveSchema(t, notebookReadSchema()), notebookResolveSchema(t, notebookUpdateSchema())
	accepted := func(filter string) (published, host bool) {
		view := `{"name":"V","display":{"layout":"table","visible":[` + property + `],"widths":[]},"sort":[],"filter":[` + filter + `]}`
		results := []bool{}
		for schema, request := range map[*jsonschema.Resolved]string{
			read:   `{"slug":"notes","database":"d_` + strings.Repeat("a", 26) + `","filter":[` + filter + `]}`,
			update: `{"slug":"notes","op_id":"1","ops":[{"op":"set_view","view":{"id":"v_` + strings.Repeat("a", 26) + `","inc":"1"},"definition":` + view + `}]}`,
		} {
			var value any
			if err := json.Unmarshal([]byte(request), &value); err != nil {
				t.Fatal(err)
			}
			results = append(results, schema.Validate(value) == nil)
		}
		if results[0] != results[1] {
			t.Errorf("only one of the tools accepts %s", filter)
		}
		_, err := notebook.DecodeViewDef([]byte(view))
		return results[0], err == nil
	}
	for _, filter := range valid {
		if published, host := accepted(filter); !published || !host {
			t.Errorf("schema %t, host %t: %s", published, host, filter)
		}
	}
	for _, filter := range invalid {
		if published, host := accepted(filter); published && host {
			t.Errorf("accepted %s", filter)
		} else if host {
			t.Errorf("only the schema refuses %s", filter)
		}
	}
}

func TestNotebookSchemaClosedObjects(t *testing.T) {
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			if value["type"] == "object" && value["additionalProperties"] != false {
				t.Fatal("open object")
			}
			for _, child := range value {
				walk(child)
			}
		case []map[string]any:
			for _, child := range value {
				walk(child)
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	walk(notebookReadSchema())
	walk(notebookUpdateSchema())
}
