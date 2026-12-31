package notebook

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// filterRepair is a case of testdata/filter_repairs.json, which the page's
// viewToWire shares. It names properties and options instead of their ids.
type filterRepair struct {
	Name         string
	Filter, Want []json.RawMessage
	Gone         string
	Told         []string
}

type filterRepairStore struct {
	*schemaTestStore
	refs map[string]Ref
}

func newFilterRepairStore(t *testing.T) filterRepairStore {
	t.Helper()
	f := filterRepairStore{newSchemaTestStore(t, SelectType), map[string]Ref{}}
	f.refs["Name"], f.refs["Status"], f.refs["A"], f.refs["B"] = f.title, f.property, f.optionA, f.optionB
	for name, typ := range map[string]PropertyType{"Score": NumberType, "Tags": MultiSelectType} {
		f.refs[name] = f.must(&CreatePropertyOp{CreateFields: CreateFields{Ref: "new"}, Database: editTarget(f.database), Definition: PropertyDef{Name: name, Type: typ}}).Refs["new"]
	}
	for _, name := range []string{"X", "Y"} {
		f.refs[name] = f.must(&CreateOptionOp{CreateFields: CreateFields{Ref: "new"}, Property: editTarget(f.refs["Tags"]), Name: name, Color: Gray}).Refs["new"]
	}
	return f
}

// filters reads filters that name properties and options.
func (f filterRepairStore) filters(raw []json.RawMessage) []Filter {
	f.t.Helper()
	var refer func(any) any
	refer = func(value any) any {
		switch value := value.(type) {
		case map[string]any:
			if op, ok := value["op"].(string); ok {
				value["property"] = f.refs[value["property"].(string)]
				switch operand := value["value"].(type) {
				case []any:
					if Operator(op).operand() == optionsOperand {
						for i := range operand {
							operand[i] = f.refs[operand[i].(string)]
						}
					}
				case string:
					if ref, ok := f.refs[operand]; ok {
						value["value"] = ref
					}
				}
				return value
			}
			for key := range value {
				value[key] = refer(value[key])
			}
		case []any:
			for i := range value {
				value[i] = refer(value[i])
			}
		}
		return value
	}
	filters := make([]Filter, len(raw))
	for i := range raw {
		var value any
		if err := json.Unmarshal(raw[i], &value); err != nil {
			f.t.Fatal(err)
		}
		if err := json.Unmarshal(schemaRaw(refer(value)), &filters[i]); err != nil {
			f.t.Fatalf("%s: %v", raw[i], err)
		}
	}
	return filters
}

func (f filterRepairStore) set(filter []Filter) *SetViewOp {
	def := schemaTable(f.title)
	def.Filter = filter
	return &SetViewOp{View: editTarget(f.view), Definition: def}
}

// is checks the stored filter and the notice of the last change.
func (f filterRepairStore) is(want []Filter, told []string) {
	f.t.Helper()
	stored, err := StoreView(f.set(want).Definition)
	if err != nil {
		f.t.Fatal(err)
	}
	if got, want := string(schemaRaw(f.definition().Filter)), string(schemaRaw(stored.Filter)); got != want {
		f.t.Errorf("filter %s, want %s", got, want)
	}
	var raw string
	if err := f.s.db.QueryRowContext(f.t.Context(), `SELECT coalesce((SELECT removed FROM view_notices WHERE view_id=? AND seq=?),'[]')`, f.view.ID, sequenceString(f.seq)).Scan(&raw); err != nil {
		f.t.Fatal(err)
	}
	var got []string
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		f.t.Fatal(err)
	}
	for i, one := range told {
		kind, name, _ := strings.Cut(one, ":")
		told[i] = kind + ":" + targetKey(editTarget(f.refs[name]))
	}
	if !slices.Equal(got, told) {
		f.t.Errorf("notice %q, want %q", got, told)
	}
}

func TestFilterRepair(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/filter_repairs.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []filterRepair
	if err := json.Unmarshal(data, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("%d cases, err=%v", len(cases), err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			f := newFilterRepairStore(t)
			gone := Operation(&DeletePropertyOp{Property: editTarget(f.refs[c.Gone])})
			if f.refs[c.Gone].ID.Kind() == OptionKind {
				gone = &DeleteOptionOp{Option: editTarget(f.refs[c.Gone])}
			}
			f.must(f.set(f.filters(c.Filter)))
			f.must(gone)
			f.is(f.filters(c.Want), slices.Clone(c.Told))

			// The same filter that a page sends only now, and an agent.
			if len(c.Told) > 0 {
				if _, err := f.apply(false, f.set(f.filters(c.Filter))); err == nil {
					t.Error("an agent wrote a filter with something that is gone")
				}
			}
			f.must(f.set([]Filter{}))
			if _, err := f.apply(true, f.set(f.filters(c.Filter))); err != nil {
				t.Fatal(err)
			}
			f.is(f.filters(c.Want), slices.Clone(c.Told))
		})
	}
}

func TestFilterRepairAfterATypeChange(t *testing.T) {
	t.Parallel()
	raw := func(texts ...string) (out []json.RawMessage) {
		for _, text := range texts {
			out = append(out, json.RawMessage(text))
		}
		return out
	}
	const empty, score = `{"property":"Status","op":"is empty"}`, `{"property":"Score","op":"is empty"}`
	const none, is = `{"property":"Status","op":"is none of","value":["A"]}`, `{"property":"Status","op":"is","value":"A"}`
	for name, c := range map[string]struct {
		typ          PropertyType
		filter, want []json.RawMessage
		told         []string
	}{
		"what fits stays":            {NumberType, raw(empty, none), raw(empty), []string{"filter:Status"}},
		"what fits stays in a group": {NumberType, raw(`{"any":[` + empty + `,` + none + `]}`), raw(empty), []string{"filter-part:Status"}},
		"a group of another type":    {TextType, raw(`{"any":[{"all":[` + is + `,` + none + `]},` + score + `]}`), raw(score), []string{"filter-part:Status"}},
		"select to multi-select":     {MultiSelectType, raw(none, is), raw(), []string{"filter:Status", "filter:Status"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFilterRepairStore(t)
			f.must(f.set(f.filters(c.filter)))
			f.must(&SetPropertyOp{Property: editTarget(f.property), Definition: PropertyDef{Name: "Status", Type: c.typ}})
			f.is(f.filters(c.want), c.told)
		})
	}
}

// A group tells each property that it lost once.
func TestFilterRepairOfTwoProperties(t *testing.T) {
	t.Parallel()
	f := newFilterRepairStore(t)
	const score = `{"property":"Score","op":"is empty"}`
	parts := []string{`{"property":"Status","op":"is empty"}`, `{"property":"Tags","op":"is empty"}`, `{"property":"Status","op":"is not empty"}`, score}
	filter := f.filters([]json.RawMessage{json.RawMessage(`{"any":[` + strings.Join(parts, ",") + `]}`)})
	f.must(&DeletePropertyOp{Property: editTarget(f.refs["Status"])})
	f.must(&DeletePropertyOp{Property: editTarget(f.refs["Tags"])})
	if _, err := f.apply(true, f.set(filter)); err != nil {
		t.Fatal(err)
	}
	told := []string{"filter-part:Status", "filter-part:Tags"}
	if f.refs["Tags"].ID < f.refs["Status"].ID {
		slices.Reverse(told)
	}
	f.is(f.filters([]json.RawMessage{json.RawMessage(score)}), told)
}

// Two deletions of one call can take a list apart in two steps.
func TestFilterRepairInOneCall(t *testing.T) {
	t.Parallel()
	f := newGroupedFixture(t)
	made := liveReadUpdate(t, f.writerFixture, "options",
		&CreateOptionOp{CreateFields: CreateFields{Ref: "one"}, Property: editTarget(f.status), Name: "One", Color: Gray},
		&CreateOptionOp{CreateFields: CreateFields{Ref: "two"}, Property: editTarget(f.status), Name: "Two", Color: Gray},
		&CreateOptionOp{CreateFields: CreateFields{Ref: "three"}, Property: editTarget(f.status), Name: "Three", Color: Gray},
	).Refs
	target := func(name string) Target { return editTarget(made[name].Ref) }
	def := schemaTable(f.title)
	def.Filter = []Filter{
		{Property: editTarget(f.status), Op: IsNoneOf, Value: schemaRaw([]Target{target("one"), target("two"), target("three")})},
		{Property: editTarget(f.status), Op: IsAnyOf, Value: schemaRaw([]Target{target("one"), target("two")})},
	}
	liveReadUpdate(t, f.writerFixture, "view", &SetViewOp{View: editTarget(f.view), Definition: def})
	liveReadUpdate(t, f.writerFixture, "gone", &DeleteOptionOp{Option: target("one")}, &DeleteOptionOp{Option: target("two")})
	got := string(schemaRaw(historyItem(t, f.in, f.view.ID).Item.Data.(View).Definition.Filter))
	if want := `[{"property":"` + string(f.status.ID) + `","op":"is none of","value":[{"option":"` + string(made["three"].Ref.ID) + `"}]}]`; got != want {
		t.Fatalf("filter %s, want %s", got, want)
	}
}
