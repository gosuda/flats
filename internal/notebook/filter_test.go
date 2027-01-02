package notebook

import (
	"encoding/json"
	"strings"
	"testing"
)

const (
	filterProperty = `{"id":"pr_aaaaaaaaaaaaaaaaaaaaaaaaae","inc":"1"}`
	filterOption   = `{"id":"o_aaaaaaaaaaaaaaaaaaaaaaaaae","inc":"1"}`
)

func filterCondition(op, value string) string {
	if value != "" {
		value = `,"value":` + value
	}
	return `{"property":` + filterProperty + `,"op":"` + op + `"` + value + `}`
}

func TestFilterForms(t *testing.T) {
	t.Parallel()
	is, empty := filterCondition("is", `"a"`), filterCondition("is empty", "")
	for name, c := range map[string]struct {
		in   string
		want string // the canonical form, or empty for a refusal
	}{
		"any of conditions":     {`{"any":[` + is + `,` + empty + `]}`, `{"any":[` + is + `,` + empty + `]}`},
		"any with all":          {`{"any":[{"all":[` + is + `,` + empty + `]},` + is + `]}`, `{"any":[{"all":[` + is + `,` + empty + `]},` + is + `]}`},
		"any of one":            {`{"any":[` + is + `]}`, ""},
		"any of none":           {`{"any":[]}`, ""},
		"any of null":           {`{"any":null}`, ""},
		"all of one":            {`{"any":[{"all":[` + is + `]},` + is + `]}`, ""},
		"any in any":            {`{"any":[{"any":[` + is + `,` + is + `]},` + is + `]}`, ""},
		"any in all":            {`{"any":[{"all":[{"any":[` + is + `,` + is + `]},` + is + `]},` + is + `]}`, ""},
		"all in all":            {`{"any":[{"all":[{"all":[` + is + `,` + is + `]},` + is + `]},` + is + `]}`, ""},
		"any with an operator":  {`{"any":[` + is + `,` + is + `],"op":"is"}`, ""},
		"any and all":           {`{"any":[` + is + `,` + is + `],"all":[` + is + `,` + is + `]}`, ""},
		"any with another name": {`{"any":[` + is + `,` + is + `],"none":[]}`, ""},
		"not in a condition":    {`{"any":[{},` + is + `]}`, ""},

		"none of":             {filterCondition("is none of", `[`+filterOption+`]`), filterCondition("is none of", `[`+filterOption+`]`)},
		"none of nothing":     {filterCondition("is none of", `[]`), ""},
		"none of null":        {filterCondition("is none of", `null`), ""},
		"none of one":         {filterCondition("is none of", filterOption), ""},
		"none of texts":       {filterCondition("is none of", `["a"]`), ""},
		"any of nothing":      {filterCondition("is any of", `[]`), filterCondition("is any of", `[]`)},
		"contains any of":     {filterCondition("contains any of", `[`+filterOption+`]`), filterCondition("contains any of", `[`+filterOption+`]`)},
		"contains all of":     {filterCondition("contains all of", `[]`), ""},
		"contains none of":    {filterCondition("contains none of", ""), ""},
		"contains with a set": {filterCondition("contains", `[`+filterOption+`]`), ""},

		"numbers":             {filterCondition("is between", `["1.50","+2e1"]`), filterCondition("is between", `["1.5","20"]`)},
		"equal numbers":       {filterCondition("is between", `["1.0","1"]`), filterCondition("is between", `["1","1"]`)},
		"numbers of digits":   {filterCondition("is between", `["9","10"]`), filterCondition("is between", `["9","10"]`)},
		"numbers turned":      {filterCondition("is between", `["10","9"]`), ""},
		"JSON numbers":        {filterCondition("is between", `[1,2]`), ""},
		"one bound":           {filterCondition("is between", `["1"]`), ""},
		"three bounds":        {filterCondition("is between", `["1","2","3"]`), ""},
		"mixed bounds":        {filterCondition("is between", `["1","2024-01-01"]`), ""},
		"an open bound":       {filterCondition("is between", `["1",null]`), ""},
		"days":                {filterCondition("is between", `["2024-02-28","2024-02-29"]`), filterCondition("is between", `["2024-02-28","2024-02-29"]`)},
		"a time then its day": {filterCondition("is between", `["2024-02-28T10:00:00","2024-02-28"]`), filterCondition("is between", `["2024-02-28T10:00:00","2024-02-28"]`)},
		"days turned":         {filterCondition("is between", `["2024-02-29","2024-02-28"]`), ""},
		"times turned":        {filterCondition("is between", `["2024-02-28T10:00:00","2024-02-28T09:00:00"]`), ""},
		"no such day":         {filterCondition("is between", `["2023-02-29","2024-02-28"]`), ""},

		"this week":        {filterCondition("is relative to today", `"this week"`), filterCondition("is relative to today", `"this week"`)},
		"past days":        {filterCondition("is relative to today", `{ "past_days": 7 }`), filterCondition("is relative to today", `{"past_days":7}`)},
		"ten years":        {filterCondition("is relative to today", `{"next_days":3650}`), filterCondition("is relative to today", `{"next_days":3650}`)},
		"too many days":    {filterCondition("is relative to today", `{"next_days":3651}`), ""},
		"no days":          {filterCondition("is relative to today", `{"next_days":0}`), ""},
		"negative days":    {filterCondition("is relative to today", `{"past_days":-1}`), ""},
		"half a day":       {filterCondition("is relative to today", `{"past_days":1.5}`), ""},
		"days as text":     {filterCondition("is relative to today", `{"past_days":"7"}`), ""},
		"past and next":    {filterCondition("is relative to today", `{"past_days":1,"next_days":1}`), ""},
		"past and nothing": {filterCondition("is relative to today", `{"past_days":7,"next_days":0}`), ""},
		"other days":       {filterCondition("is relative to today", `{"days":7}`), ""},
		"this year":        {filterCondition("is relative to today", `"this year"`), ""},
		"no period":        {filterCondition("is relative to today", `""`), ""},
		"null":             {filterCondition("is relative to today", `null`), ""},
	} {
		t.Run(name, func(t *testing.T) {
			var f Filter
			err := json.Unmarshal([]byte(c.in), &f)
			if c.want == "" {
				if err == nil {
					t.Fatalf("accepted %s", c.in)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got, err := json.Marshal(f); err != nil || string(got) != c.want {
				t.Fatalf("got %s, want %s, err=%v", got, c.want, err)
			}
			// The stored form comes back as it was, with the ids of the same references.
			ids := map[ID]Target{}
			stored, err := f.stored(func(t Target) (ID, error) { ids[t.Ref.ID] = t; return t.Ref.ID, nil })
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(stored)
			if err != nil || strings.Contains(string(raw), `"inc"`) {
				t.Fatalf("stored %s, err=%v", raw, err)
			}
			var again StoredFilter
			if err := json.Unmarshal(raw, &again); err != nil {
				t.Fatal(err)
			}
			back, err := again.wire(func(id ID) (Target, error) { return ids[id], nil })
			if err != nil {
				t.Fatal(err)
			}
			if got, err := json.Marshal(back); err != nil || string(got) != c.want {
				t.Fatalf("back from the store: %s, want %s, err=%v", got, c.want, err)
			}
		})
	}
}

// JSON with the fields of two forms is refused before this check sees it.
func TestFilterIsOneForm(t *testing.T) {
	t.Parallel()
	var condition Filter
	if err := json.Unmarshal([]byte(filterCondition("is", `"a"`)), &condition); err != nil {
		t.Fatal(err)
	}
	two := []Filter{condition, condition}
	if err := (Filter{Any: two}).Validate(); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]Filter{
		"any and all":          {Any: two, All: two},
		"any with a property":  {Any: two, Property: condition.Property},
		"any with an operator": {Any: two, Op: condition.Op},
		"any with a value":     {Any: two, Value: condition.Value},
		"all with a value":     {All: two, Value: condition.Value},
	} {
		if raw, err := json.Marshal(f); err == nil {
			t.Errorf("%s: wrote %s", name, raw)
		}
	}
}

func TestFilterAllIsNoEntry(t *testing.T) {
	t.Parallel()
	all := `{"all":[` + filterCondition("is empty", "") + `,` + filterCondition("is not empty", "") + `]}`
	raw := `{"name":"V","display":{"layout":"table","visible":[],"widths":[]},"sort":[],"filter":[` + all + `]}`
	var view ViewDef
	err := json.Unmarshal([]byte(raw), &view)
	if err == nil {
		err = view.Validate()
	}
	if err == nil {
		t.Fatal("accepted an all as an entry of the list, which is one already")
	}
}
