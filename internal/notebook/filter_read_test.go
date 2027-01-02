package notebook

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// filterFixture is a notebook with a table of tasks. Its view uses each form of
// a filter that filterSchema brought.
type filterFixture struct {
	writerFixture
	refs map[string]Ref
}

func (f filterFixture) target(name string) Target { return editTarget(f.refs[name]) }

func (f filterFixture) cond(property string, op Operator, value any) Filter {
	filter := Filter{Property: f.target(property), Op: op}
	if value != nil {
		filter.Value = schemaRaw(value)
	}
	return filter
}

func (f filterFixture) every() []Filter {
	open := []Target{f.target("todo"), f.target("doing")}
	return []Filter{
		f.cond("status", IsNoneOf, []Target{f.target("done")}),
		{Any: []Filter{
			{All: []Filter{f.cond("due", IsRelative, "this week"), f.cond("status", IsAnyOf, open)}},
			{All: []Filter{f.cond("due", IsRelative, map[string]int{"next_days": 40}), f.cond("tags", ContainsAllOf, []Target{f.target("home")}), f.cond("tags", ContainsAnyOf, []Target{f.target("home"), f.target("work")})}},
			f.cond("score", IsBetween, []string{"5", "7.5"}),
			f.cond("due", IsBetween, []string{"2001-01-01T10:00:00", "2001-01-01"}),
			f.cond("tags", Contains, f.target("work")),
		}},
		f.cond("tags", ContainsNoneOf, []Target{f.target("old")}),
	}
}

func newFilterFixture(t *testing.T) filterFixture {
	t.Helper()
	f := filterFixture{liveReadFixture(t), map[string]Ref{}}
	create := func(name, property string) Operation {
		return &CreateOptionOp{CreateFields: CreateFields{Ref: name}, Property: Target{Tmp: property}, Name: name, Color: Gray}
	}
	ops := []Operation{&CreateDatabaseOp{CreateFields: CreateFields{Ref: "db"}, BlockRef: "block", Place: Placement{Page: editTarget(f.page)}}}
	for name, typ := range map[string]PropertyType{"status": SelectType, "tags": MultiSelectType, "score": NumberType, "due": DateType} {
		ops = append(ops, &CreatePropertyOp{CreateFields: CreateFields{Ref: name}, Database: Target{Tmp: "db"}, Definition: PropertyDef{Name: name, Type: typ}})
	}
	for _, name := range []string{"todo", "doing", "done"} {
		ops = append(ops, create(name, "status"))
	}
	for _, name := range []string{"home", "work", "old"} {
		ops = append(ops, create(name, "tags"))
	}
	for name, created := range liveReadUpdate(t, f.writerFixture, "database", ops...).Refs {
		f.refs[name] = created.Ref
	}
	text := func(s string) CellInputValue { return CellInputValue{Text: &s} }
	option := func(name string) CellInputValue { target := f.target(name); return CellInputValue{Option: &target} }
	rows := []Operation{}
	for _, row := range []struct{ title, status, due, score string }{
		{"Sunday", "todo", "2023-12-31", ""},
		{"Monday", "doing", "2024-01-01T08:00:00", ""},
		{"Monday done", "done", "2024-01-01", "6"},
		{"Next Sunday", "todo", "2024-01-07T23:59:59", ""},
		{"Next Monday", "todo", "2024-01-08", ""},
		{"Six", "", "", "6"},
		{"Nothing", "", "", ""},
	} {
		cells := []CellInput{{Property: f.target("db.title"), Value: text(row.title)}}
		if row.status != "" {
			cells = append(cells, CellInput{Property: f.target("status"), Value: option(row.status)})
		}
		for name, value := range map[string]string{"due": row.due, "score": row.score} {
			if value != "" {
				cells = append(cells, CellInput{Property: f.target(name), Value: text(value)})
			}
		}
		rows = append(rows, &CreateRowOp{CreateFields: CreateFields{Ref: strings.ReplaceAll(row.title, " ", "-")}, Database: f.target("db"), Cells: cells})
	}
	liveReadUpdate(t, f.writerFixture, "rows", rows...)
	def := schemaTable(f.refs["db.title"])
	def.Filter = f.every()
	liveReadUpdate(t, f.writerFixture, "view", &SetViewOp{View: f.target("db.view"), Definition: def})
	return f
}

func (f filterFixture) stored(t *testing.T) string {
	t.Helper()
	var raw string
	if err := f.in.readers.QueryRowContext(t.Context(), `SELECT json_extract(data,'$.definition.filter') FROM items WHERE id=?`, f.refs["db.view"].ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

// titles reads every part of an answer: the titles of its rows and the day.
func (f filterFixture) titles(t *testing.T, read func(query map[string]any) ([]byte, error), query map[string]any) ([]string, string) {
	t.Helper()
	titles, day := []string{}, ""
	for part := 0; ; part++ {
		raw, err := read(query)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Rows []struct {
				Cells map[ID]struct{ Value any } `json:"cells"`
			} `json:"rows"`
			Today string  `json:"today"`
			Next  *string `json:"next"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		for _, row := range got.Rows {
			titles = append(titles, fmt.Sprint(row.Cells[f.refs["db.title"].ID].Value))
		}
		if part > 0 && day != got.Today {
			t.Errorf("part %d is of the day %q, the one before of %q", part, got.Today, day)
		}
		day = got.Today
		if got.Next == nil {
			return titles, day
		}
		f.clock.Add(20) // the rows are fixed, so midnight between two parts changes nothing
		query = map[string]any{"cursor": *got.Next}
	}
}

func (f filterFixture) reads(t *testing.T) map[string]func(map[string]any) ([]byte, error) {
	t.Helper()
	source := historySource(t, f.in, 5)
	send := func(read func(context.Context, []byte) ([]byte, error)) func(map[string]any) ([]byte, error) {
		return func(query map[string]any) ([]byte, error) {
			raw, err := json.Marshal(query)
			if err != nil {
				return nil, err
			}
			return read(t.Context(), raw)
		}
	}
	return map[string]func(map[string]any) ([]byte, error){
		"private":  send(func(ctx context.Context, raw []byte) ([]byte, error) { return f.in.Read(ctx, raw, false) }),
		"public":   send(func(ctx context.Context, raw []byte) ([]byte, error) { return f.in.Read(ctx, raw, true) }),
		"revision": send(func(ctx context.Context, raw []byte) ([]byte, error) { return f.in.ReadRevision(ctx, source, raw) }),
	}
}

func TestReadOnADay(t *testing.T) {
	t.Parallel()
	f := newFilterFixture(t)
	// The last seconds of Sunday in UTC, and Monday morning in Seoul.
	at := time.Date(2023, 12, 31, 23, 59, 50, 0, time.UTC).Unix()
	db, view := f.refs["db"], f.refs["db.view"]
	sunday, monday := []string{"Sunday", "Six"}, []string{"Monday", "Next Sunday", "Six"}
	for name, read := range f.reads(t) {
		t.Run(name, func(t *testing.T) {
			database, saved := any(db), any(view)
			if name == "public" {
				database, saved = db.ID, view.ID
			}
			for _, c := range []struct {
				more map[string]any
				want []string
				day  string
			}{
				{nil, sunday, "2023-12-31"},
				{map[string]any{"limit": 1}, sunday, "2023-12-31"},
				{map[string]any{"time_zone": "Asia/Seoul"}, monday, "2024-01-01"},
				{map[string]any{"today": "2024-01-07", "limit": 1}, monday, "2024-01-07"},
				{map[string]any{"today": "2024-01-08"}, []string{"Next Monday", "Six"}, "2024-01-08"},
			} {
				f.clock.Store(at)
				query := map[string]any{"database": database, "view": saved}
				for key, value := range c.more {
					query[key] = value
				}
				if got, day := f.titles(t, read, query); !slices.Equal(got, c.want) || day != c.day {
					t.Errorf("%v: %q of the day %q, want %q of %q", c.more, got, day, c.want, c.day)
				}
			}

			// Rows that depend on no day have none.
			f.clock.Store(at)
			f := f
			if name == "revision" { // where everything has the first incarnation
				f.refs = maps.Clone(f.refs)
				for name, ref := range f.refs {
					f.refs[name] = Ref{ID: ref.ID, Inc: 1}
				}
			}
			if name != "public" {
				between := []Filter{f.cond("due", IsBetween, []string{"2024-01-01", "2024-01-07"})}
				if got, day := f.titles(t, read, map[string]any{"database": db, "filter": between, "today": "2024-01-07"}); !slices.Equal(got, []string{"Monday", "Monday done", "Next Sunday"}) || day != "" {
					t.Errorf("a filter without today: %q, day %q", got, day)
				}
				if got, day := f.titles(t, read, map[string]any{"database": db, "filter": f.every(), "today": "2024-01-07"}); !slices.Equal(got, monday) || day != "2024-01-07" {
					t.Errorf("the filter of the view as one of a read: %q, day %q", got, day)
				}
			}
			for _, bad := range []map[string]any{
				{"today": "2024-01-07"}, {"time_zone": "UTC"},
				{"page": f.page.ID, "today": "2024-01-07"},
				{"database": db.ID, "today": "2024-01-07", "time_zone": "UTC"},
				{"database": db.ID, "today": ""}, {"database": db.ID, "today": "2024-1-7"}, {"database": db.ID, "today": "1899-12-31"},
				{"database": db.ID, "time_zone": ""}, {"database": db.ID, "time_zone": "Local"}, {"database": db.ID, "time_zone": "Mars/Olympus"},
			} {
				if _, err := read(bad); err == nil {
					t.Errorf("accepted %v", bad)
				}
			}
		})
	}
}

// An agent that sends back what it read changes nothing.
func TestFilterComesBackAsItWas(t *testing.T) {
	t.Parallel()
	f := newFilterFixture(t)
	want := f.stored(t)
	if !strings.Contains(want, `"next_days":40`) || strings.Contains(want, `"inc"`) {
		t.Fatalf("stored %s", want)
	}
	for _, name := range []string{"", strings.Repeat("x", readPageBytes)} {
		if name != "" {
			if err := f.in.write(t.Context(), func(tx *sql.Tx) error {
				_, err := tx.ExecContext(t.Context(), `UPDATE items SET data=json_set(data,'$.definition.name',?) WHERE id=?`, name, f.refs["db.view"].ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		reads := f.reads(t)
		// A viewer and a revision get the ids alone, as they are stored.
		for _, kind := range []string{"public", "revision"} {
			var view StoredView
			if err := json.Unmarshal(f.definitionOf(t, reads[kind]), &view); err != nil {
				t.Fatalf("%s: %v", kind, err)
			}
			if got, err := CanonicalJSON(view.Filter); err != nil || string(got) != want {
				t.Errorf("%s, a name of %d bytes: read %s, want %s, %v", kind, len(name), got, want, err)
			}
		}
		var view ViewDef
		if err := json.Unmarshal(f.definitionOf(t, reads["private"]), &view); err != nil {
			t.Fatal(err)
		}
		if got, want := string(schemaRaw(view.Filter)), string(schemaRaw(f.every())); got != want {
			t.Errorf("a name of %d bytes: read %s, want %s", len(name), got, want)
		}
		view.Name = "Written back"
		id := fmt.Sprintf("back-%d", len(name))
		other := liveReadUpdate(t, f.writerFixture, id, &CreateViewOp{CreateFields: CreateFields{Ref: "view"}, Database: f.target("db"), Definition: view}).Refs["view"].Ref
		var got string
		if err := f.in.readers.QueryRowContext(t.Context(), `SELECT json_extract(data,'$.definition.filter') FROM items WHERE id=?`, other.ID).Scan(&got); err != nil || got != want {
			t.Errorf("stored %s, want %s, %v", got, want, err)
		}
		liveReadUpdate(t, f.writerFixture, id+"-gone", &DeleteViewOp{View: editTarget(other)})
	}
}

// definitionOf reads the saved view, also when it comes in parts.
func (f filterFixture) definitionOf(t *testing.T, read func(map[string]any) ([]byte, error)) json.RawMessage {
	t.Helper()
	var long strings.Builder
	view := f.refs["db.view"].ID
	for query := (map[string]any{"database": f.refs["db"].ID}); ; {
		raw, err := read(query)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Schema       []json.RawMessage `json:"schema"`
			Continuation *struct {
				Record ID     `json:"record"`
				Data   string `json:"data"`
			} `json:"continuation"`
			Next *string `json:"next"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		records := got.Schema
		if c := got.Continuation; c != nil && c.Record == view {
			long.WriteString(c.Data)
		}
		if got.Next == nil && long.Len() > 0 {
			records = append(records, json.RawMessage(long.String()))
		}
		for _, one := range records {
			var record struct {
				ID         ID              `json:"id"`
				Ref        Ref             `json:"ref"`
				Definition json.RawMessage `json:"definition"`
			}
			if err := json.Unmarshal(one, &record); err != nil {
				t.Fatalf("%.200s: %v", one, err)
			}
			if record.ID == view || record.Ref.ID == view {
				return record.Definition
			}
		}
		if got.Next == nil {
			t.Fatal("no view in the answer")
		}
		query = map[string]any{"cursor": *got.Next}
	}
}

// Every first write of a new form asks for the number that knows it, and
// nothing else does.
func TestFilterRaisesTheNumber(t *testing.T) {
	t.Parallel()
	grouped := func(f filterFixture) []Filter {
		return []Filter{{Any: []Filter{f.cond("score", IsEmpty, nil), f.cond("due", IsEmpty, nil)}}}
	}
	for name, c := range map[string]struct {
		filter func(filterFixture) []Filter
		want   int
	}{
		"group":            {grouped, filterSchema},
		"none of":          {func(f filterFixture) []Filter { return f.every()[:1] }, filterSchema},
		"contains none of": {func(f filterFixture) []Filter { return f.every()[2:] }, filterSchema},
		"contains any of": {func(f filterFixture) []Filter {
			return []Filter{f.cond("tags", ContainsAnyOf, []Target{f.target("old")})}
		}, filterSchema},
		"contains all of": {func(f filterFixture) []Filter {
			return []Filter{f.cond("tags", ContainsAllOf, []Target{f.target("old")})}
		}, filterSchema},
		"numbers between": {func(f filterFixture) []Filter { return []Filter{f.cond("score", IsBetween, []string{"1", "2"})} }, filterSchema},
		"relative":        {func(f filterFixture) []Filter { return []Filter{f.cond("due", IsRelative, "today")} }, filterSchema},
		"any of":          {func(f filterFixture) []Filter { return []Filter{f.cond("status", IsAnyOf, []Target{f.target("todo")})} }, baseSchema},
		"contains":        {func(f filterFixture) []Filter { return []Filter{f.cond("tags", Contains, f.target("old"))} }, baseSchema},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFilterFixture(t)
			// A fixture without the new forms, and with the number of one.
			def := schemaTable(f.refs["db.title"])
			liveReadUpdate(t, f.writerFixture, "plain", &SetViewOp{View: f.target("db.view"), Definition: def})
			if err := f.in.write(t.Context(), func(tx *sql.Tx) error {
				_, err := tx.ExecContext(t.Context(), fmt.Sprintf(`PRAGMA user_version=%d`, baseSchema))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			wantNumber(t, f.in, baseSchema)
			def.Filter = c.filter(f)
			liveReadUpdate(t, f.writerFixture, "filter", &SetViewOp{View: f.target("db.view"), Definition: def})
			wantNumber(t, f.in, c.want)
			def.Filter = []Filter{}
			liveReadUpdate(t, f.writerFixture, "back", &SetViewOp{View: f.target("db.view"), Definition: def})
			wantNumber(t, f.in, c.want)
		})
	}
}

// A copy, a rollback and a recovery keep every form of the filter, and the
// notebook that gets it asks for the number.
func TestFilterIsKept(t *testing.T) {
	t.Parallel()
	f := newFilterFixture(t)
	target := historySource(t, f.in, 9)
	kept := func(t *testing.T, in *Instance, want int) {
		t.Helper()
		rows, err := in.readers.QueryContext(t.Context(), `SELECT data FROM items WHERE kind='view' AND alive=1`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		views := 0
		for ; rows.Next(); views++ {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var view View
			if err := json.Unmarshal([]byte(raw), &view); err != nil {
				t.Fatal(err)
			}
			got := []string{}
			for filter := range conditions(mustWire(t, view.Definition).Filter) {
				property := historyItem(t, in, filter.Property.Ref.ID).Item.Data.(Property)
				if property.Database != view.Database {
					t.Errorf("a condition names a property of another database: %+v", filter)
				}
				options, err := filter.options()
				if err != nil {
					t.Fatal(err)
				}
				for _, option := range options {
					if owner := historyItem(t, in, option.Ref.ID).Item.Data.(Option).Property; owner != filter.Property.Ref.ID {
						t.Errorf("a condition names an option of another property: %+v", filter)
					}
				}
				got = append(got, property.Definition.Name+" "+string(filter.Op))
			}
			if want := []string{
				"status is none of", "due is relative to today", "status is any of", "due is relative to today", "tags contains all of", "tags contains any of",
				"score is between", "due is between", "tags contains", "tags contains none of",
			}; !slices.Equal(got, want) || len(view.Definition.Filter) != 3 || len(view.Definition.Filter[1].Any) != 5 {
				t.Errorf("filter %q, want %q", got, want)
			}
		}
		if err := rows.Err(); err != nil || views != want {
			t.Fatalf("%d views, want %d, %v", views, want, err)
		}
		wantNumber(t, in, filterSchema)
	}
	kept(t, f.in, 1)
	liveReadUpdate(t, f.writerFixture, "copy", &DuplicatePageOp{Page: editTarget(f.page)})
	kept(t, f.in, 2)
	for name, restore := range map[string]func(*Instance, string) (WriteResult, error){
		"rollback": func(in *Instance, _ string) (WriteResult, error) { return in.Rollback(t.Context(), target, "Person") },
		"recovery": func(in *Instance, session string) (WriteResult, error) {
			return in.Recover(t.Context(), target, f.page.ID, Placement{}, session)
		},
	} {
		other := newWriterFixture(t)
		wantNumber(t, other.in, baseSchema)
		if _, err := restore(other.in, other.session.Token); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		kept(t, other.in, 1)
	}
}

func mustWire(t *testing.T, view StoredView) ViewDef {
	t.Helper()
	wire, err := view.Wire(func(id ID) (Ref, error) { return Ref{ID: id, Inc: 1}, nil })
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

// Only the conditions of the list itself say what a new row is. One relative to
// today neither gives a value nor takes one away.
func TestNewRowInAFilteredView(t *testing.T) {
	t.Parallel()
	f := newFilterFixture(t)
	is := f.cond("status", Is, f.target("todo"))
	day := f.cond("due", Is, "2024-01-05")
	for name, c := range map[string]struct {
		filter      []Filter
		status, due any
	}{
		"is and a relative day":   {[]Filter{is, day, f.cond("due", IsRelative, "last month")}, f.refs["todo"].ID, CalendarDate("2024-01-05")},
		"a relative day alone":    {[]Filter{f.cond("due", IsRelative, "today")}, nil, nil},
		"nothing from a group":    {[]Filter{{Any: []Filter{is, {All: []Filter{is, day}}}}}, nil, nil},
		"a group does not object": {[]Filter{is, {Any: []Filter{f.cond("status", IsNot, f.target("todo")), f.cond("score", IsEmpty, nil)}}}, f.refs["todo"].ID, nil},
		"none of objects":         {[]Filter{is, f.cond("status", IsNoneOf, []Target{f.target("todo")})}, nil, nil},
		"none of agrees":          {[]Filter{is, f.cond("status", IsNoneOf, []Target{f.target("done")})}, f.refs["todo"].ID, nil},
		"between objects":         {[]Filter{day, f.cond("due", IsBetween, []string{"2024-01-06", "2024-01-07"})}, nil, nil},
		"between agrees":          {[]Filter{day, f.cond("due", IsBetween, []string{"2024-01-05", "2024-01-05"})}, nil, CalendarDate("2024-01-05")},
	} {
		t.Run(name, func(t *testing.T) {
			def := schemaTable(f.refs["db.title"])
			def.Filter = c.filter
			made := liveReadUpdate(t, f.writerFixture, strings.ReplaceAll(name, " ", "-"),
				&CreateViewOp{CreateFields: CreateFields{Ref: "view"}, Database: f.target("db"), Definition: def},
				&CreateRowOp{CreateFields: CreateFields{Ref: "row"}, Database: f.target("db"), Cells: []CellInput{}, View: &Target{Tmp: "view"}},
			).Refs
			cells := historyItem(t, f.in, made["row"].Ref.ID).Item.Data.(Row).Cells
			if status, due := cells[f.refs["status"].ID].Value, cells[f.refs["due"].ID].Value; status != c.status || due != c.due {
				t.Errorf("status %v and due %v, want %v and %v", status, due, c.status, c.due)
			}
			liveReadUpdate(t, f.writerFixture, strings.ReplaceAll(name, " ", "-")+"-gone", &DeleteViewOp{View: editTarget(made["view"].Ref)})
		})
	}
}
