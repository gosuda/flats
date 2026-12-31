package notebook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/gosuda/flats/internal/wsconn"
)

func layoutAction(n uint64, ops ...Operation) Action {
	return Action{N: Sequence(n), ActionID: fmt.Sprintf("layout-%d", n), Ops: ops}
}

func (f writerFixture) isWide(t *testing.T, page Ref, want bool) {
	t.Helper()
	if got := historyItem(t, f.in, page.ID).Item.Data.(Page).FullWidth; got != want {
		t.Fatalf("full_width=%t, want %t", got, want)
	}
}

// unwrapped is the definition of a table whose cells show one line.
func unwrapped(title Ref) ViewDef {
	def := schemaTable(title)
	def.Display.Wrap = new(bool)
	return def
}

func TestPageLayoutForms(t *testing.T) {
	t.Parallel()
	for _, wide := range []bool{false, true} {
		raw, err := json.Marshal(Page{Title: "Page", Position: "A", FullWidth: wide})
		if err != nil || strings.Contains(string(raw), `"full_width":true`) != wide || strings.Contains(string(raw), "full_width") != wide {
			t.Errorf("stored %s %v", raw, err)
		}
		op := fmt.Sprintf(`{"op":"set_page_layout","page":{"id":%q,"inc":"1"},"full_width":%t}`, vocabID(PageKind, 0), wide)
		for _, browser := range []bool{false, true} {
			got, err := DecodeOperation([]byte(op), browser)
			if err != nil || got.(*SetPageLayoutOp).FullWidth != wide {
				t.Errorf("%s: %+v %v", op, got, err)
			}
		}
		group := fmt.Sprintf(`{"full_width":%t}`, wide)
		value, err := DecodeGroup(PageKind, LayoutGroup, []byte(group))
		if err != nil || value != (PageLayout{wide}) {
			t.Fatalf("group %s: %+v %v", group, value, err)
		}
		if raw, err = EncodeGroup(PageKind, LayoutGroup, value); err != nil || string(raw) != group {
			t.Errorf("group %s: %s %v", group, raw, err)
		}
	}
	page := fmt.Sprintf(`{"op":"set_page_layout","page":{"id":%q,"inc":"1"}`, vocabID(PageKind, 0))
	for _, raw := range []string{page + `}`, page + `,"full_width":null}`, page + `,"full_width":"yes"}`, page + `,"full_width":true,"title":"x"}`} {
		if _, err := DecodeOperation([]byte(raw), false); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	if ValidateGroup(BlockKind, LayoutGroup) == nil {
		t.Error("a block has a layout")
	}
}

func TestWrapForms(t *testing.T) {
	t.Parallel()
	for name, decode := range map[string]func(string) (*bool, any, error){
		"wire": func(raw string) (*bool, any, error) {
			var d Display
			err := json.Unmarshal([]byte(raw), &d)
			return d.Wrap, d, err
		},
		"stored": func(raw string) (*bool, any, error) {
			var d StoredDisplay
			err := json.Unmarshal([]byte(raw), &d)
			return d.Wrap, d, err
		},
	} {
		for raw, off := range map[string]bool{
			`{"layout":"table","visible":[],"widths":[]}`:              false,
			`{"layout":"table","visible":[],"widths":[],"wrap":true}`:  false,
			`{"layout":"table","visible":[],"widths":[],"wrap":false}`: true,
		} {
			wrap, display, err := decode(raw)
			if err != nil || (wrap != nil) != off || off && *wrap {
				t.Errorf("%s %s: %v %v", name, raw, wrap, err)
			}
			if again, err := json.Marshal(display); err != nil || strings.Contains(string(again), "wrap") != off {
				t.Errorf("%s %s became %s %v", name, raw, again, err)
			}
		}
		for _, raw := range []string{
			`{"layout":"table","visible":[],"widths":[],"wrap":null}`,
			`{"layout":"table","visible":[],"widths":[],"wrap":"no"}`,
			fmt.Sprintf(`{"layout":"kanban","visible":[],"group_by":%s,"show_empty":true,"wrap":false}`, map[string]string{"wire": `{"tmp":"g"}`, "stored": fmt.Sprintf("%q", vocabID(PropertyKind, 0))}[name]),
		} {
			if _, _, err := decode(raw); err == nil {
				t.Errorf("%s: accepted %s", name, raw)
			}
		}
	}
	yes, no := true, false
	for _, d := range []Display{
		{Layout: "table", Visible: []Target{}, Widths: []Width{}, Wrap: &yes},
		{Layout: "kanban", Visible: []Target{}, GroupBy: &Target{Tmp: "g"}, Wrap: &no},
	} {
		if d.Validate() == nil {
			t.Errorf("accepted %+v", d)
		}
	}
	title := Ref{ID: vocabID(PropertyKind, 0), Inc: 1}
	stored, err := StoreView(unwrapped(title))
	if err != nil || stored.Display.Wrap == nil {
		t.Fatalf("wire to stored: %+v %v", stored, err)
	}
	if wire, err := stored.Wire(func(id ID) (Ref, error) { return Ref{ID: id, Inc: 1}, nil }); err != nil || wire.Display.Wrap == nil {
		t.Fatalf("stored to wire: %+v %v", wire, err)
	}
}

// Every first write of one of the two forms, and nothing else, asks for the
// number that knows them.
func TestLayoutRaisesTheNumber(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		op   func(groupedFixture) Operation
		want int
	}{
		"full width":   {func(f groupedFixture) Operation { return &SetPageLayoutOp{Page: editTarget(f.page), FullWidth: true} }, layoutSchema},
		"normal width": {func(f groupedFixture) Operation { return &SetPageLayoutOp{Page: editTarget(f.page)} }, layoutSchema},
		"wrapping off": {func(f groupedFixture) Operation {
			return &SetViewOp{View: editTarget(f.view), Definition: unwrapped(f.title)}
		}, layoutSchema},
		"grouped and wrapping off": {func(f groupedFixture) Operation {
			def := groupedTable(f.title, f.status)
			def.Display.Wrap = new(bool)
			return &CreateViewOp{CreateFields: CreateFields{Ref: "view"}, Database: editTarget(f.database), Definition: def}
		}, layoutSchema},
		"grouped": {func(f groupedFixture) Operation {
			return &SetViewOp{View: editTarget(f.view), Definition: groupedTable(f.title, f.status)}
		}, groupedTableSchema},
		"title":    {func(f groupedFixture) Operation { return &SetPageTitleOp{Page: editTarget(f.page), Title: "Later"} }, baseSchema},
		"new page": {func(groupedFixture) Operation { return &CreatePageOp{CreateFields: CreateFields{Ref: "page"}} }, baseSchema},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newGroupedFixture(t)
			wantNumber(t, f.in, baseSchema)
			liveReadUpdate(t, f.writerFixture, "op", c.op(f))
			wantNumber(t, f.in, c.want)
			liveReadUpdate(t, f.writerFixture, "back", &SetPageTitleOp{Page: editTarget(f.page), Title: "Back"}, &SetViewOp{View: editTarget(f.view), Definition: schemaTable(f.title)})
			wantNumber(t, f.in, c.want)
		})
	}
}

// The width is a group of its own: other changes of the page neither undo it
// nor stop its undo.
func TestPageWidthIsUndoneAlone(t *testing.T) {
	t.Parallel()
	width := func(f writerFixture) Operation { return &SetPageLayoutOp{Page: editTarget(f.page), FullWidth: true} }
	title := func(f writerFixture) Operation { return &SetPageTitleOp{Page: editTarget(f.page), Title: "New"} }
	move := func(f writerFixture) Operation { return &MovePageOp{Page: editTarget(f.page)} }
	for name, c := range map[string]struct {
		mine, theirs   func(writerFixture) Operation
		applied, later int
		wide           bool
		title          string
	}{
		"width, then a title":   {width, title, 1, 0, false, "New"},
		"width, then a move":    {width, move, 1, 0, false, "First"},
		"title, then a width":   {title, width, 1, 0, true, "First"},
		"move, then a width":    {move, width, 1, 0, true, "First"},
		"width, then the width": {width, width, 0, 1, true, "First"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newWriterFixture(t)
			liveReadUpdate(t, f, "second", &CreatePageOp{CreateFields: CreateFields{Ref: "second"}, Title: "Second"})
			undoBrowserSubmit(t, f, layoutAction(1, c.mine(f)))
			liveReadUpdate(t, f, "theirs", c.theirs(f))
			undoBrowserSummary(t, undoBrowserSubmit(t, f, undoBrowserAction(t, 2, "undo")), c.applied, c.later, 0, 0)
			f.isWide(t, f.page, c.wide)
			if got := writerTitle(t, f.in, f.page); got != c.title {
				t.Errorf("title %q, want %q", got, c.title)
			}
			undoBrowserSubmit(t, f, undoBrowserAction(t, 3, "redo"))
			f.isWide(t, f.page, true)
		})
	}
}

func TestWidthOfSomeoneElseKeepsANewPage(t *testing.T) {
	t.Parallel()
	for _, wide := range []bool{true, false} {
		f := newWriterFixture(t)
		id := vocabID(PageKind, 40)
		undoBrowserSubmit(t, f, layoutAction(1, &CreatePageOp{CreateFields: CreateFields{Ref: "new", ProposedID: &id}, Title: "New"}))
		page := historyItem(t, f.in, id).Item.Ref
		liveReadUpdate(t, f, "theirs", &SetPageLayoutOp{Page: editTarget(page), FullWidth: wide})
		undoBrowserSummary(t, undoBrowserSubmit(t, f, undoBrowserAction(t, 2, "undo")), 0, 1, 0, 0)
		if !historyItem(t, f.in, page.ID).Alive {
			t.Errorf("the page is gone after a width of %t", wide)
		}
	}
}

// widthIn looks in a JSON answer for the page with this ID and tells whether it
// has the full width.
func widthIn(t *testing.T, raw []byte, id ID) bool {
	t.Helper()
	var root any
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	var page map[string]any
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			ref, _ := value["ref"].(map[string]any)
			if _, titled := value["title"]; titled && value["kind"] != "database" && (value["id"] == string(id) || ref["id"] == string(id)) {
				page = value
			}
			for _, child := range value {
				walk(child)
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	walk(root)
	if page == nil {
		t.Fatalf("no page %s in %s", id, raw)
	}
	wide, has := page["full_width"]
	if has && wide != true {
		t.Errorf("full_width is %v in %v", wide, page)
	}
	return has
}

// Each reader has a list of the fields that it knows. The notebook has a page
// with the field and one without it.
func TestEveryReaderTellsTheWidth(t *testing.T) {
	t.Parallel()
	f := liveReadFixture(t)
	made := liveReadUpdate(t, f, "pages",
		&CreatePageOp{CreateFields: CreateFields{Ref: "wide"}, Title: "Wide"},
		&SetPageLayoutOp{Page: Target{Tmp: "wide"}, FullWidth: true},
		&CreateBlockOp{CreateFields: CreateFields{Ref: "text"}, Place: Placement{Page: Target{Tmp: "wide"}}, Content: Content{Kind: Paragraph, Text: RichText{{Text: "Text"}}}},
	)
	wide := made.Refs["wide"].Ref
	check := func(t *testing.T, raw []byte) {
		t.Helper()
		if !widthIn(t, raw, wide.ID) {
			t.Errorf("the wide page has no width: %s", raw)
		}
		if widthIn(t, raw, f.page.ID) {
			t.Errorf("the other page is wide: %s", raw)
		}
	}
	page := func(t *testing.T, raw []byte) {
		t.Helper()
		if !widthIn(t, raw, wide.ID) {
			t.Errorf("the wide page has no width: %s", raw)
		}
	}

	for name, public := range map[string]bool{"private": false, "public": true} {
		t.Run(name, func(t *testing.T) {
			tree, _ := liveReadQuery(t, f.in, map[string]any{}, public)
			check(t, tree)
			one, _ := liveReadQuery(t, f.in, map[string]any{"page": wide.ID}, public)
			page(t, one)

			ws, _ := liveDial(t, f.in, name, nil)
			liveSend(t, ws, map[string]any{"type": "hello", "version": schemaVersion, "pending": map[string]any{"count": 0}, "page": wide.ID})
			check(t, treeSnapshot(t, ws))
		})
	}
	t.Run("revision", func(t *testing.T) {
		source := historySource(t, f.in, 5)
		tree, err := f.in.ReadRevision(t.Context(), source, []byte(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		check(t, tree)
		one, err := f.in.ReadRevision(t.Context(), source, []byte(fmt.Sprintf(`{"page":%q}`, wide.ID)))
		if err != nil {
			t.Fatal(err)
		}
		page(t, one)
		for _, file := range source.Files {
			raw, err := source.Read(t.Context(), file.Hash)
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.Contains(file.Path, string(wide.ID)) && bytes.Contains(raw, []byte(`"title":"Wide"`)); bytes.Contains(raw, []byte("full_width")) != want {
				t.Errorf("%s: %s", file.Path, raw)
			}
		}
	})
	t.Run("changed pages", func(t *testing.T) {
		before := historySource(t, f.in, 5)
		historyEdit(t, f.in, &SetPageLayoutOp{Page: editTarget(f.page), FullWidth: true}, &SetPageLayoutOp{Page: editTarget(wide)})
		after := historySource(t, f.in, 6)
		changes, err := PageChanges(OutboxEntry{Files: after.Files}, before.Files, after.Read)
		if err != nil || len(changes) != 2 || changes[0].Change != "changed" || changes[1].Change != "changed" {
			t.Fatalf("changes %+v %v", changes, err)
		}
	})
}

// treeSnapshot returns what the first snapshot of the page list holds.
func treeSnapshot(t *testing.T, ws *wsconn.Conn) []byte {
	t.Helper()
	for {
		var frame struct {
			Scope liveScope `json:"scope"`
			Data  string    `json:"data"`
			Parts int       `json:"parts"`
		}
		if err := json.Unmarshal(mustLiveEnvelope("snapshot", liveUntil(t, ws, "snapshot")), &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Scope.Kind == "tree" {
			if frame.Parts != 1 {
				t.Fatalf("the page list has %d parts", frame.Parts)
			}
			return []byte(frame.Data)
		}
	}
}

// Whatever brings a page or a view back or makes another one of it keeps the
// width and the wrapping.
func TestLayoutIsKept(t *testing.T) {
	t.Parallel()
	f := newGroupedFixture(t)
	liveReadUpdate(t, f.writerFixture, "layout", &SetPageLayoutOp{Page: editTarget(f.page), FullWidth: true}, &SetViewOp{View: editTarget(f.view), Definition: unwrapped(f.title)})
	target := historySource(t, f.in, 9)
	kept := func(t *testing.T, in *Instance, pages, views int) {
		t.Helper()
		var wide, plain int
		if err := in.readers.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM items WHERE kind='page' AND alive=1 AND json_extract(data,'$.full_width')=1),
			(SELECT count(*) FROM items WHERE kind='view' AND alive=1 AND json_extract(data,'$.definition.display.wrap')=0)`).Scan(&wide, &plain); err != nil || wide != pages || plain != views {
			t.Fatalf("%d wide pages and %d tables without wrapping, want %d and %d: %v", wide, plain, pages, views, err)
		}
		wantNumber(t, in, layoutSchema)
	}
	kept(t, f.in, 1, 1)
	for name, restore := range map[string]func(*Instance, string) (WriteResult, error){
		"rollback": func(in *Instance, _ string) (WriteResult, error) { return in.Rollback(t.Context(), target, "Person") },
		"recovery": func(in *Instance, session string) (WriteResult, error) {
			return in.Recover(t.Context(), target, f.page.ID, Placement{}, session)
		},
	} {
		other := newWriterFixture(t)
		if _, err := restore(other.in, other.session.Token); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		kept(t, other.in, 1, 1)
	}

	undoBrowserSubmit(t, f.writerFixture, layoutAction(1, &DuplicatePageOp{Page: editTarget(f.page)}))
	kept(t, f.in, 2, 2)
	undoBrowserSubmit(t, f.writerFixture, layoutAction(2, &DeletePageOp{Page: editTarget(f.page)}))
	kept(t, f.in, 1, 1)
	undoBrowserSubmit(t, f.writerFixture, undoBrowserAction(t, 3, "undo"))
	kept(t, f.in, 2, 2)

	// A rollback to the time before both takes them back, for one version each.
	now := func(ref Ref) Target { return editTarget(historyItem(t, f.in, ref.ID).Item.Ref) } // they came back as others
	liveReadUpdate(t, f.writerFixture, "off", &SetPageLayoutOp{Page: now(f.page)}, &SetViewOp{View: now(f.view), Definition: schemaTable(historyItem(t, f.in, f.title.ID).Item.Ref)})
	kept(t, f.in, 1, 1)
	if _, err := f.in.Rollback(t.Context(), target, "Person"); err != nil {
		t.Fatal(err)
	}
	kept(t, f.in, 1, 1)
	page := historyItem(t, f.in, f.page.ID).Item
	if page.V[LayoutGroup] != page.Ver || page.V[TitleGroup] == page.Ver {
		t.Errorf("versions after a rollback of the width: %+v", page.V)
	}
}

// The repair of a view changes what the change of the schema needs, and nothing
// else. A board that becomes a table wraps.
func TestRepairKeepsWrapping(t *testing.T) {
	t.Parallel()
	for name, op := range map[string]func(*schemaTestStore) Operation{
		"delete the property": func(f *schemaTestStore) Operation { return &DeletePropertyOp{Property: editTarget(f.property)} },
		"delete the option":   func(f *schemaTestStore) Operation { return &DeleteOptionOp{Option: editTarget(f.optionA)} },
		"change the type": func(f *schemaTestStore) Operation {
			return &SetPropertyOp{Property: editTarget(f.property), Definition: PropertyDef{Name: "Value", Type: NumberType}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSchemaTestStore(t, SelectType)
			table := groupedTable(f.title, f.property)
			table.Display.Wrap = new(bool)
			table.Filter = []Filter{{Property: editTarget(f.property), Op: Is, Value: schemaRaw(editTarget(f.optionA))}}
			board := table
			board.Name, board.Display = "Board", Display{Layout: "kanban", Visible: []Target{}, GroupBy: table.Display.GroupBy, ShowEmpty: true}
			f.must(&SetViewOp{View: editTarget(f.view), Definition: table})
			kanban := f.must(&CreateViewOp{CreateFields: CreateFields{Ref: "board"}, Database: editTarget(f.database), Definition: board}).Refs["board"]

			f.must(op(f))

			got := f.definition()
			if len(got.Filter) != 0 || got.Display.Wrap == nil {
				t.Errorf("repaired table %+v", got)
			}
			var raw string
			if err := f.s.db.QueryRowContext(t.Context(), `SELECT data FROM items WHERE id=?`, kanban.ID).Scan(&raw); err != nil || strings.Contains(raw, "wrap") {
				t.Errorf("board %s %v", raw, err)
			}
			if repaired := strings.Contains(raw, `"layout":"table"`); repaired == strings.Contains(name, "option") {
				t.Errorf("board %s after %s", raw, name)
			}
		})
	}
}

// What an agent and Markdown create wraps, unless the agent says otherwise.
func TestNewTablesOfAgentsWrap(t *testing.T) {
	t.Parallel()
	f := newGroupedFixture(t)
	narrow := unwrapped(f.title)
	narrow.Display.Visible = []Target{{Tmp: "db.title"}}
	made := liveReadUpdate(t, f.writerFixture, "tables",
		&CreateDatabaseOp{CreateFields: CreateFields{Ref: "db"}, BlockRef: "block", Place: Placement{Page: editTarget(f.page)}},
		&MarkdownToBlocksOp{Place: Placement{Page: editTarget(f.page)}, Markdown: "| A | B |\n|---|---|\n| 1 | 2 |\n"},
		&CreateViewOp{CreateFields: CreateFields{Ref: "narrow"}, Database: Target{Tmp: "db"}, Definition: narrow},
	)
	var views []string
	rows, err := f.in.readers.QueryContext(t.Context(), `SELECT id FROM items WHERE kind='view' AND json_extract(data,'$.definition.display.wrap') IS NOT NULL`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		views = append(views, id)
	}
	if err := rows.Err(); err != nil || !slices.Equal(views, []string{string(made.Refs["narrow"].Ref.ID)}) {
		t.Fatalf("tables without wrapping: %v %v", views, err)
	}
}
