package notebook

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gosuda/flats/internal/wsconn"
)

// groupedFixture is a notebook with a database that has a select property
// "Status" and a table that nobody has grouped.
type groupedFixture struct {
	writerFixture
	database, title, status, view Ref
}

func newGroupedFixture(t *testing.T) groupedFixture {
	t.Helper()
	f := newWriterFixture(t)
	setup, err := f.in.Update(t.Context(), Update{Slug: "notes", OpID: "setup", Ops: []Operation{
		&CreateDatabaseOp{CreateFields: CreateFields{Ref: "db"}, BlockRef: "block", Place: Placement{Page: editTarget(f.page)}},
		&CreatePropertyOp{CreateFields: CreateFields{Ref: "status"}, Database: Target{Tmp: "db"}, Definition: PropertyDef{Name: "Status", Type: SelectType}},
		&CreateOptionOp{CreateFields: CreateFields{Ref: "todo"}, Property: Target{Tmp: "status"}, Name: "Todo", Color: Gray},
	}}, 0)
	if err != nil {
		t.Fatalf("setup: %#v", err)
	}
	return groupedFixture{f, setup.Refs["db"].Ref, setup.Refs["db.title"].Ref, setup.Refs["status"].Ref, setup.Refs["db.view"].Ref}
}

func groupedTable(title, status Ref) ViewDef {
	def := schemaTable(title)
	def.Display.GroupBy, def.Display.ShowEmpty = &Target{Ref: &status}, true
	return def
}

func (f groupedFixture) group(t *testing.T, n uint64) {
	t.Helper()
	ack, err := f.in.SubmitAction(t.Context(), f.session.Token, n, f.set(n, groupedTable(f.title, f.status)))
	if err != nil || ack.Summary.Applied != 1 {
		t.Fatalf("group: %+v %v", ack, err)
	}
}

func (f groupedFixture) set(n uint64, def ViewDef) Action {
	return Action{N: Sequence(n), ActionID: fmt.Sprintf("view-%d", n), Ops: []Operation{&SetViewOp{View: editTarget(f.view), Definition: def}}}
}

func (f groupedFixture) isGrouped(t *testing.T, want bool) {
	t.Helper()
	display := historyItem(t, f.in, f.view.ID).Item.Data.(View).Definition.Display
	if got := display.GroupBy != nil && *display.GroupBy == f.status.ID; got != want {
		t.Fatalf("grouped=%t, want %t: %+v", got, want, display)
	}
}

func wantNumber(t *testing.T, in *Instance, want int) {
	t.Helper()
	if got, err := readSchema(t.Context(), in.readers); err != nil || got != want {
		t.Fatalf("notebook.db number %d %v, want %d", got, err, want)
	}
}

func TestGroupedTableForms(t *testing.T) {
	t.Parallel()
	title, status := Ref{ID: vocabID(PropertyKind, 0), Inc: 1}, Ref{ID: vocabID(PropertyKind, 1), Inc: 1}
	for _, showEmpty := range []bool{true, false} {
		def := groupedTable(title, status)
		def.Display.ShowEmpty = showEmpty
		def.Display.Widths = []Width{{Property: editTarget(title), PX: 300}}
		raw, err := json.Marshal(def)
		if err != nil {
			t.Fatal(err)
		}
		again, err := DecodeViewDef(raw)
		if err != nil || again.Display.GroupBy == nil || *again.Display.GroupBy.Ref != status || again.Display.ShowEmpty != showEmpty || len(again.Display.Widths) != 1 {
			t.Fatalf("wire %s: %+v %v", raw, again, err)
		}
		stored, err := StoreView(def)
		if err != nil {
			t.Fatal(err)
		}
		if raw, err = json.Marshal(stored); err != nil {
			t.Fatal(err)
		}
		if want := fmt.Sprintf(`"group_by":%q,"layout":"table","show_empty":%t`, status.ID, showEmpty); !strings.Contains(string(raw), want) {
			t.Fatalf("stored %s, want %s", raw, want)
		}
		var back StoredView
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		if wire, err := back.Wire(func(id ID) (Ref, error) { return Ref{ID: id, Inc: 1}, nil }); err != nil || *wire.Display.GroupBy.Ref != status || wire.Display.ShowEmpty != showEmpty {
			t.Fatalf("stored to wire: %+v %v", wire, err)
		}
	}

	plain, err := StoreView(schemaTable(title))
	if err != nil {
		t.Fatal(err)
	}
	for form, value := range map[string]any{"wire": schemaTable(title).Display, "stored": plain.Display} {
		raw, err := json.Marshal(value)
		if err != nil || strings.Contains(string(raw), "group_by") || strings.Contains(string(raw), "show_empty") {
			t.Fatalf("%s form of a table without groups: %s %v", form, raw, err)
		}
	}
}

func TestGroupedTableNeedsBothFields(t *testing.T) {
	t.Parallel()
	for name, group := range map[string]string{"wire": `{"tmp":"g"}`, "stored": fmt.Sprintf("%q", vocabID(PropertyKind, 0))} {
		decode := func(raw string) error {
			if name == "wire" {
				return json.Unmarshal([]byte(raw), new(Display))
			}
			return json.Unmarshal([]byte(raw), new(StoredDisplay))
		}
		for _, layout := range []string{`"layout":"table","visible":[],"widths":[]`, `"layout":"kanban","visible":[]`} {
			if err := decode(`{` + layout + `,"group_by":` + group + `,"show_empty":true}`); err != nil {
				t.Errorf("%s %s with both: %v", name, layout, err)
			}
			for _, part := range []string{`"group_by":` + group, `"show_empty":true`, `"show_empty":false`, `"group_by":null,"show_empty":true`, `"group_by":` + group + `,"show_empty":null`} {
				if err := decode(`{` + layout + `,` + part + `}`); err == nil {
					t.Errorf("%s: accepted %s with %s", name, layout, part)
				}
			}
		}
	}
	if _, err := json.Marshal(Display{Layout: "table", Visible: []Target{}, Widths: []Width{}, ShowEmpty: true}); err == nil {
		t.Error("wrote a table that has only show_empty")
	}
	if _, err := json.Marshal(StoredDisplay{Layout: "table", Visible: []ID{}, ShowEmpty: true}); err == nil {
		t.Error("stored a table that has only show_empty")
	}
}

func TestGroupedTableRepair(t *testing.T) {
	t.Parallel()
	for name, op := range map[string]func(*schemaTestStore) Operation{
		"delete": func(f *schemaTestStore) Operation { return &DeletePropertyOp{Property: editTarget(f.property)} },
		"convert": func(f *schemaTestStore) Operation {
			return &SetPropertyOp{Property: editTarget(f.property), Definition: PropertyDef{Name: "Value", Type: NumberType}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSchemaTestStore(t, SelectType)
			grouped := groupedTable(f.title, f.property)
			grouped.Display.Widths = []Width{{Property: editTarget(f.title), PX: 300}}
			grouped.Sort = []Sort{{Property: editTarget(f.title), Direction: "desc"}}
			grouped.Filter = []Filter{{Property: editTarget(f.title), Op: Contains, Value: schemaRaw("x")}}
			board := grouped
			board.Name, board.Display = "Board", Display{Layout: "kanban", Visible: []Target{}, GroupBy: grouped.Display.GroupBy}
			f.must(&SetViewOp{View: editTarget(f.view), Definition: grouped})
			kanban := f.must(&CreateViewOp{CreateFields: CreateFields{Ref: "board"}, Database: editTarget(f.database), Definition: board}).Refs["board"]

			f.must(op(f))

			got := f.definition()
			if got.Display.GroupBy != nil || got.Display.ShowEmpty || !slices.Equal(got.Display.Widths, []StoredWidth{{Property: f.title.ID, PX: 300}}) || len(got.Sort) != 1 || len(got.Filter) != 1 {
				t.Fatalf("repaired table %+v", got)
			}
			target := targetKey(editTarget(f.property))
			for view, want := range map[ID]string{f.view.ID: "row_group:" + target, kanban.ID: "group_by:" + target} {
				var raw string
				if err := f.s.db.QueryRowContext(t.Context(), `SELECT removed FROM view_notices WHERE view_id=? ORDER BY seq DESC LIMIT 1`, view).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var removed []string
				if err := json.Unmarshal([]byte(raw), &removed); err != nil || removed[0] != want || view == f.view.ID && len(removed) != 1 {
					t.Errorf("notice %v %v, want %s", removed, err, want)
				}
			}

			if _, err := f.apply(false, &SetViewOp{View: editTarget(f.view), Definition: grouped}); err == nil {
				t.Error("an agent grouped by a property that cannot group")
			}
			if _, err := f.apply(true, &SetViewOp{View: editTarget(f.view), Definition: grouped}); err != nil || f.definition().Display.GroupBy != nil {
				t.Errorf("the view of a person was not adjusted: %+v %v", f.definition(), err)
			}
		})
	}
}

// The number of a notebook goes up when a grouped table is stored first, by
// whatever way that comes, and never down.
func TestGroupedTableRaisesTheNumber(t *testing.T) {
	t.Parallel()
	t.Run("person", func(t *testing.T) {
		f := newGroupedFixture(t)
		wantNumber(t, f.in, baseSchema)
		if ack, err := f.in.SubmitAction(t.Context(), f.session.Token, 1, f.set(1, groupedTable(f.title, f.title))); err != nil || ack.Summary.Applied != 1 {
			t.Fatalf("group by the title: %+v %v", ack, err)
		}
		f.isGrouped(t, false)
		wantNumber(t, f.in, baseSchema)
		f.group(t, 2)
		wantNumber(t, f.in, groupedTableSchema)
		if ack := undoBrowserSubmit(t, f.writerFixture, undoBrowserAction(t, 3, "undo")); ack.Undo == nil || ack.Undo.Applied != 1 {
			t.Fatalf("undo %+v", ack)
		}
		f.isGrouped(t, false)
		wantNumber(t, f.in, groupedTableSchema)
		undoBrowserSubmit(t, f.writerFixture, undoBrowserAction(t, 4, "redo"))
		f.isGrouped(t, true)
	})
	t.Run("agent", func(t *testing.T) {
		f := newGroupedFixture(t)
		create := &CreateViewOp{CreateFields: CreateFields{Ref: "view"}, Database: editTarget(f.database), Definition: groupedTable(f.title, f.status)}
		refused := Update{Slug: "notes", OpID: "refused", Ops: []Operation{create, &DeleteViewOp{View: editTarget(Ref{ID: vocabID(ViewKind, 99), Inc: 1})}}}
		if _, err := f.in.Update(t.Context(), refused, 0); err == nil {
			t.Fatal("deleted a view that is not there")
		}
		wantNumber(t, f.in, baseSchema)
		if _, err := f.in.Update(t.Context(), Update{Slug: "notes", OpID: "view", Ops: []Operation{create}}, 0); err != nil {
			t.Fatal(err)
		}
		wantNumber(t, f.in, groupedTableSchema)
	})
	t.Run("failed commit", func(t *testing.T) {
		f := newGroupedFixture(t)
		f.in.hook = func(stage string, tx *sql.Tx) {
			if stage == "commit" {
				if err := tx.Rollback(); err != nil {
					t.Error(err)
				}
			}
		}
		if _, err := f.in.SubmitAction(t.Context(), f.session.Token, 1, f.set(1, groupedTable(f.title, f.status))); err == nil {
			t.Fatal("saved without a commit")
		}
		wantNumber(t, f.in, baseSchema)
	})
	t.Run("rollback and recovery", func(t *testing.T) {
		grouped := newGroupedFixture(t)
		grouped.group(t, 1)
		target := historySource(t, grouped.in, 9)
		for name, restore := range map[string]func(*Instance, string) (WriteResult, error){
			"rollback": func(in *Instance, _ string) (WriteResult, error) {
				return in.Rollback(t.Context(), target, "Person")
			},
			"recovery": func(in *Instance, session string) (WriteResult, error) {
				return in.Recover(t.Context(), target, grouped.page.ID, Placement{}, session)
			},
		} {
			f := newWriterFixture(t)
			wantNumber(t, f.in, baseSchema)
			if _, err := restore(f.in, f.session.Token); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			wantNumber(t, f.in, groupedTableSchema)
			var views int
			if err := f.in.readers.QueryRowContext(t.Context(), `SELECT count(*) FROM items WHERE kind='view' AND alive=1 AND json_extract(data,'$.definition.display.group_by') IS NOT NULL`).Scan(&views); err != nil || views != 1 {
				t.Fatalf("%s: %d grouped tables, %v", name, views, err)
			}
		}
	})
}

func TestGroupedTableIsCopiedWithItsPage(t *testing.T) {
	t.Parallel()
	f := newGroupedFixture(t)
	f.group(t, 1)
	if _, err := f.in.Update(t.Context(), Update{Slug: "notes", OpID: "copy", Ops: []Operation{&DuplicatePageOp{Page: editTarget(f.page)}}}, 0); err != nil {
		t.Fatal(err)
	}
	// Each view is grouped by the property of its own database.
	var own int
	if err := f.in.readers.QueryRowContext(t.Context(), `SELECT count(*) FROM items v JOIN properties p ON p.id=json_extract(v.data,'$.definition.display.group_by')
		WHERE v.kind='view' AND v.alive=1 AND p.database_id=json_extract(v.data,'$.database')`).Scan(&own); err != nil || own != 2 {
		t.Fatalf("%d of 2 grouped tables, %v", own, err)
	}
}

func TestStoreOpensAGroupedNotebook(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), dbName)
	for want := baseSchema; want <= schemaVersion; want++ {
		s, _, err := openStore(path)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := readSchema(t.Context(), s.db); err != nil || got != want {
			t.Errorf("number %d %v, want %d", got, err, want)
		}
		if err := s.transaction(t.Context(), func(tx *sql.Tx) error { return raiseSchema(t.Context(), tx, want+1) }); err != nil {
			t.Error(err)
		}
		if err := s.close(); err != nil {
			t.Fatal(err)
		}
	}
	if s, _, err := openStore(path); err == nil {
		t.Errorf("opened a newer notebook: %v", s.close())
	}
}

func (f groupedFixture) connect(t *testing.T, access string, version int) *wsconn.Conn {
	t.Helper()
	ws, _ := liveDial(t, f.in, access, nil)
	liveSend(t, ws, map[string]any{"type": "hello", "version": version, "pending": map[string]any{"count": 0}, "page": f.page.ID})
	return ws
}

// wantFatal waits for the fatal frame of a page that must not see a change or
// a grouped table before it.
func wantFatal(t *testing.T, ws *wsconn.Conn, code string) {
	t.Helper()
	for {
		frame := liveFrame(t, ws, "fatal "+code)
		text := string(mustLiveEnvelope("frame", frame))
		switch kind := liveType(frame); {
		case kind == "fatal":
			if string(frame["code"]) != fmt.Sprintf("%q", code) {
				t.Fatalf("%s, want fatal %s", text, code)
			}
			return
		case strings.HasPrefix(kind, "delta"), strings.Contains(text, "show_empty"), kind == "reject":
			t.Fatalf("%s before fatal %s", text, code)
		}
	}
}

// A page of an earlier release says 1. It would draw a grouped table without
// its groups, and take the grouping away with its next change of the view.
func TestLiveOutdatedPage(t *testing.T) {
	t.Parallel()
	for _, access := range []string{"private", "public"} {
		t.Run(access, func(t *testing.T) {
			f := newGroupedFixture(t)
			for _, version := range []int{0, schemaVersion + 1} {
				wantFatal(t, f.connect(t, access, version), "protocol")
			}
			current, older := f.connect(t, access, schemaVersion), f.connect(t, access, baseSchema)
			liveUntil(t, current, "snapshot")
			liveUntil(t, older, "snapshot")
			f.group(t, 1)
			wantFatal(t, older, "outdated_page")
			liveUntil(t, current, "delta")
			wantFatal(t, f.connect(t, access, baseSchema), "outdated_page")
			liveUntil(t, f.connect(t, access, schemaVersion), "welcome")
		})
	}
}

func TestLiveOutdatedPageCannotUngroup(t *testing.T) {
	t.Parallel()
	f := newGroupedFixture(t)
	other, err := f.in.NewSession(t.Context(), "other", "Other", true)
	if err != nil {
		t.Fatal(err)
	}
	rename := schemaTable(f.title)
	rename.Name = "Renamed by an older page"
	// The older page sent its change before it could know of the grouping.
	if err := f.in.write(t.Context(), func(tx *sql.Tx) error {
		requests := []*actionRequest{
			{page: schemaVersion, session: contentHash([]byte(f.session.Token)), n: 1, action: f.set(1, groupedTable(f.title, f.status)), hash: "group"},
			{page: baseSchema, session: contentHash([]byte(other.Token)), n: 1, action: f.set(1, rename), hash: "rename"},
		}
		if ack, err := f.in.applyAction(t.Context(), tx, requests[0]); err != nil || ack.Summary.Applied != 1 {
			t.Errorf("group: %+v %v", ack, err)
		}
		_, err := f.in.applyAction(t.Context(), tx, requests[1])
		writerReason(t, err, "outdated_page", false)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.isGrouped(t, true)

	// Nothing of it was kept, so the reloaded page starts with the same number.
	if ack, err := f.in.SubmitAction(t.Context(), other.Token, 1, writerAction(f.page, "Reloaded")); err != nil || ack.Summary.Applied != 1 {
		t.Fatalf("reloaded page: %+v %v", ack, err)
	}
}

func TestLiveActionOfAnOutdatedPageStopsIt(t *testing.T) {
	t.Parallel()
	f := newGroupedFixture(t)
	ws := f.connect(t, "private", baseSchema)
	liveUntil(t, ws, "snapshot")
	held, release := make(chan struct{}), make(chan struct{})
	f.in.hook = func(stage string, _ *sql.Tx) {
		if stage == "commit" {
			select {
			case held <- struct{}{}:
				<-release
			default:
			}
		}
	}
	grouped := make(chan error, 1)
	go func() {
		_, err := f.in.SubmitAction(t.Context(), f.session.Token, 1, f.set(1, groupedTable(f.title, f.status)))
		grouped <- err
	}()
	<-held
	sendLiveAction(t, ws, f.set(1, schemaTable(f.title)))
	close(release)
	if err := <-grouped; err != nil {
		t.Fatal(err)
	}
	wantFatal(t, ws, "outdated_page")
	f.isGrouped(t, true)
}
