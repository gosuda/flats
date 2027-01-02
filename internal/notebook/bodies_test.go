package notebook

import (
	"database/sql"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// bodyText lists the blocks of a holder with their depth, as "kind: text".
func (f *checkedStore) bodyText(holder ID) (lines []string) {
	f.t.Helper()
	depth := map[ID]int{}
	for _, record := range f.body(holder) {
		block := record.Item.Data.(Block)
		if block.Parent != nil {
			depth[record.Item.ID()] = depth[*block.Parent] + 1
		}
		text := block.Content.Code
		for _, run := range block.Content.Text {
			text += run.Text
		}
		lines = append(lines, strings.Repeat("  ", depth[record.Item.ID()])+string(block.Content.Kind)+": "+text)
	}
	return lines
}

func (f *checkedStore) requireBody(holder ID, want ...string) {
	f.t.Helper()
	if got := f.bodyText(holder); !slices.Equal(got, want) {
		f.t.Fatalf("the blocks are %q, want %q", got, want)
	}
}

// refusedFor applies an action and requires that it is refused for the reason
// and changes nothing that a reader sees.
func (f *checkedStore) refusedFor(reason string, ops ...Operation) {
	f.t.Helper()
	var before, after string
	items := func(to *string) {
		f.within(func(tx *sql.Tx) (err error) {
			*to, err = notebookItems(f.t.Context(), tx)
			return err
		})
	}
	items(&before)
	result, err := f.apply("a", ops...)
	if err != nil {
		f.t.Fatalf("%v, want a refusal for %s", err, reason)
	}
	if last := result.Results[len(result.Results)-1]; last.Status != "refused" || last.Reason != reason {
		f.t.Fatalf("%+v, want a refusal for %s", last, reason)
	}
	if items(&after); before != after {
		f.t.Fatal("the refused action changed items: " + firstDifference(before, after))
	}
}

func fullUndo(s undoSummary) bool { return s.Applied > 0 && s.Skipped == 0 }

// notes puts blocks with children on a page without a database.
func (f *notebookExample) notes() (page Ref, moved []string) {
	f.t.Helper()
	page = f.child
	add := func(ref string, parent *Target, kind ContentKind, text string) Operation {
		return &CreateBlockOp{CreateFields: CreateFields{Ref: ref}, Place: Placement{Page: editTarget(page), Parent: parent}, Content: editText(kind, text)}
	}
	f.must("c",
		add("a", nil, Heading1, "head"), add("b", nil, Toggle, "more"), add("c", &Target{Tmp: "b"}, Bullet, "point"),
		add("d", &Target{Tmp: "c"}, Paragraph, "deep"), add("e", &Target{Tmp: "b"}, Paragraph, "beside"), add("f", nil, Paragraph, "last"))
	moved = []string{"heading1: head", "toggle: more", "  bullet: point", "    paragraph: deep", "  paragraph: beside", "paragraph: last"}
	f.requireBody(page.ID, moved...)
	return page, moved
}

func TestMovePageIntoRow(t *testing.T) {
	t.Parallel()
	for _, filled := range []bool{false, true} {
		t.Run(fmt.Sprintf("row with text %t", filled), func(t *testing.T) {
			t.Parallel()
			f := newNotebookExample(t)
			page, moved := f.notes()
			row, had := f.rows[2], []string(nil)
			if filled {
				f.must("c", f.paragraph("x", row, "already here"))
				had = []string{"paragraph: already here"}
			}
			ids := recordIDs(f.body(page.ID))
			f.must("a", &MovePageIntoRowOp{Page: editTarget(page), Row: editTarget(row)})
			f.requireBody(row.ID, append(slices.Clone(had), moved...)...)
			if got := recordIDs(f.body(row.ID)); !slices.Equal(got[len(had):], ids) {
				t.Fatalf("the blocks got other ids: %v, want %v", got, ids)
			}
			if f.record(page.ID).Alive {
				t.Fatal("the page is still there")
			}
			for range 2 {
				if s := f.undo("a", false); !fullUndo(s) {
					t.Fatalf("undo: %+v", s)
				}
				f.requireBody(row.ID, had...)
				f.requireBody(page.ID, moved...)
				if s := f.undo("a", true); !fullUndo(s) {
					t.Fatalf("redo: %+v", s)
				}
				f.requireBody(row.ID, append(slices.Clone(had), moved...)...)
				if f.record(page.ID).Alive {
					t.Fatal("the page is there after the redo")
				}
			}
		})
	}
	t.Run("an empty page", func(t *testing.T) {
		t.Parallel()
		f := newNotebookExample(t)
		f.must("a", &MovePageIntoRowOp{Page: editTarget(f.child), Row: editTarget(f.rows[0])})
		f.requireBody(f.rows[0].ID)
		if f.record(f.child.ID).Alive {
			t.Fatal("the page is still there")
		}
	})
}

// The undo takes back all of it or nothing, so no block is left without a page
// and no change of another person is lost.
func TestMovePageIntoRowUndoIsWhole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(f *notebookExample, blocks []itemRecord) Operation
		whole  bool
	}{
		{"another person wrote in a moved block", func(f *notebookExample, blocks []itemRecord) Operation {
			return &SetBlockOp{Block: f.current(blocks[3].Item.Ref), Content: editText(Paragraph, "changed")}
		}, true},
		{"another person moved a block away", func(f *notebookExample, blocks []itemRecord) Operation {
			return &MoveBlocksOp{Blocks: []Target{f.current(blocks[5].Item.Ref)}, Place: Placement{Page: editTarget(f.other)}}
		}, false},
		{"another person deleted a block", func(f *notebookExample, blocks []itemRecord) Operation {
			return &DeleteBlocksOp{Blocks: []Target{f.current(blocks[5].Item.Ref)}}
		}, false},
		{"another person added a block to the row", func(f *notebookExample, _ []itemRecord) Operation {
			return f.paragraph("new", f.rows[0], "new")
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newNotebookExample(t)
			page, moved := f.notes()
			blocks := f.body(page.ID)
			f.must("a", &MovePageIntoRowOp{Page: editTarget(page), Row: editTarget(f.rows[0])})
			f.must("b", tc.change(f, blocks))
			now := f.bodyText(f.rows[0].ID)
			s := f.undo("a", false)
			if !tc.whole {
				if s.Applied != 0 || s.Skipped == 0 || f.record(page.ID).Alive {
					t.Fatalf("undo: %+v", s)
				}
				f.requireBody(f.rows[0].ID, now...)
				return
			}
			if !fullUndo(s) || !f.record(page.ID).Alive {
				t.Fatalf("undo: %+v", s)
			}
			if len(f.bodyText(page.ID)) != len(moved) {
				t.Fatalf("the page has %q", f.bodyText(page.ID))
			}
		})
	}
}

func TestMovePageIntoRowRefusals(t *testing.T) {
	t.Parallel()
	f := newNotebookExample(t)
	page, _ := f.notes()
	move := func(page, row Ref) Operation {
		return &MovePageIntoRowOp{Page: editTarget(page), Row: editTarget(row)}
	}
	// The page has a subpage and the database of the row.
	f.refusedFor("has_subpages", move(f.page, f.rows[0]))
	f.must("c", &MovePageOp{Page: editTarget(page)})
	f.refusedFor("database_in_row", move(f.page, f.rows[0]))
	// A database deep in the page, of another page than the one of the row.
	inner := f.body(page.ID)[1].Item.Ref
	f.must("c", &CreateDatabaseOp{CreateFields: CreateFields{Ref: "inner"}, BlockRef: "table", Place: Placement{Page: editTarget(page), Parent: new(editTarget(inner))}, Title: "Inner"})
	f.refusedFor("database_in_row", move(page, f.rows[0]))
	f.must("c", &DeletePageOp{Page: editTarget(page)})
	for name, op := range map[string]Operation{
		"deleted page": move(page, f.rows[0]),
		"deleted row":  move(f.other, f.rows[1]),
	} {
		if name == "deleted row" {
			f.must("c", &DeleteRowsOp{Rows: []Target{editTarget(f.rows[1])}})
		}
		if result, err := f.apply("a", op); err != nil || result.Results[0].Status != "ignored" || result.Results[0].Reason != "gone" {
			t.Fatalf("%s: %+v %v", name, result.Results, err)
		}
	}
}

// The row counts for the limits of its page and its database.
func TestMovePageIntoRowLimits(t *testing.T) {
	t.Parallel()
	f := newNotebookExample(t)
	var ops []Operation
	for i := range 20 {
		ops = append(ops, f.paragraph(fmt.Sprint(i), f.other, strings.Repeat("x", 1000)))
	}
	f.must("c", ops...)
	limits := defaultEditLimits()
	limits.DatabaseBytes = f.usage(f.database.ID, "database_bytes") + 10000
	f.limits = &limits
	f.refuse("a", &MovePageIntoRowOp{Page: editTarget(f.other), Row: editTarget(f.rows[0])})
	limits.DatabaseBytes += 30000
	f.must("a", &MovePageIntoRowOp{Page: editTarget(f.other), Row: editTarget(f.rows[0])})
}

// No database gets into the body of a row, whatever brings it.
func TestNoDatabaseInRow(t *testing.T) {
	t.Parallel()
	f := newNotebookExample(t)
	row := Placement{Page: editTarget(f.rows[0])}
	toggle := f.must("c", &CreateBlockOp{CreateFields: CreateFields{Ref: "toggle"}, Place: Placement{Page: editTarget(f.rows[0])}, Content: editText(Toggle, "")}).Refs["toggle"]
	inside := Placement{Page: editTarget(f.rows[0]), Parent: new(editTarget(toggle))}
	within := f.must("c", &CreateBlockOp{CreateFields: CreateFields{Ref: "within"}, Place: inside, Content: editText(Paragraph, "")}).Refs["within"]
	// A toggle on a page that holds a table.
	shell := f.must("c", &CreateBlockOp{CreateFields: CreateFields{Ref: "shell"}, Place: Placement{Page: editTarget(f.other)}, Content: editText(Toggle, "")}).Refs["shell"]
	table := f.must("c", &CreateDatabaseOp{CreateFields: CreateFields{Ref: "d"}, BlockRef: "table", Place: Placement{Page: editTarget(f.other), Parent: new(editTarget(shell))}, Title: "T"}).Refs["table"]
	for i, place := range []Placement{row, inside} {
		f.refusedFor("database_in_row", &CreateDatabaseOp{CreateFields: CreateFields{Ref: "new"}, BlockRef: "block", Place: place, Title: "New"})
		f.refusedFor("database_in_row", &MoveBlocksOp{Blocks: []Target{editTarget(table)}, Place: place})
		f.refusedFor("database_in_row", &MoveBlocksOp{Blocks: []Target{editTarget(shell)}, Place: place})
		for _, source := range []Ref{table, shell, f.table} {
			f.refusedFor("database_in_row", &DuplicateBlocksOp{Blocks: []Target{editTarget(source)}, After: [2]Target{editTarget(toggle), editTarget(within)}[i]})
		}
		// The table of the row itself.
		f.refusedFor("database_in_row", &MoveBlocksOp{Blocks: []Target{editTarget(f.table)}, Place: place})
		if t.Failed() {
			t.Fatalf("place %d", i)
		}
	}
	// In one unit with something that is possible, all of it is refused.
	f.refusedFor("database_in_row", together(f.paragraph("text", f.rows[0], "text"), &MoveBlocksOp{Blocks: []Target{editTarget(table)}, Place: row})...)

	// A toggle moves into the row, and gets a table in the same action.
	empty := f.must("a", &CreateBlockOp{CreateFields: CreateFields{Ref: "empty"}, Place: Placement{Page: editTarget(f.other)}, Content: editText(Toggle, "")}).Refs["empty"]
	f.refusedFor("database_in_row", together(
		&MoveBlocksOp{Blocks: []Target{editTarget(table)}, Place: Placement{Page: editTarget(f.other), Parent: new(editTarget(empty))}},
		&MoveBlocksOp{Blocks: []Target{editTarget(empty)}, Place: row})...)

	// An undo and a redo that would bring one.
	f.must("a", &MoveBlocksOp{Blocks: []Target{editTarget(table)}, Place: Placement{Page: editTarget(f.other), Parent: new(editTarget(empty))}})
	f.must("a", &MoveBlocksOp{Blocks: []Target{editTarget(table)}, Place: Placement{Page: editTarget(f.other)}})
	f.must("b", &MoveBlocksOp{Blocks: []Target{editTarget(empty)}, Place: row})
	if s := f.undo("a", false); s.Applied != 0 || s.Skipped == 0 {
		t.Fatalf("an undo put a table into the row: %+v", s)
	}
	for _, record := range f.body(f.rows[0].ID) {
		if record.Item.Data.(Block).Content.Kind == InlineDatabase {
			t.Fatal("the row has a table")
		}
	}
}

// What a row holds is found by the same kinds of edits as on a page.
func TestBodyEdits(t *testing.T) {
	t.Parallel()
	f := newNotebookExample(t)
	f.fillBodies()
	f.requireBody(f.rows[0].ID, "paragraph: first", "toggle: more", "  paragraph: inside")
	f.requireBody(f.rows[1].ID, "paragraph: second")
	blocks := f.body(f.rows[0].ID)

	// To a page and to another row, and back by undo.
	f.must("a", &MoveBlocksOp{Blocks: []Target{editTarget(blocks[1].Item.Ref)}, Place: Placement{Page: editTarget(f.other)}})
	f.requireBody(f.rows[0].ID, "paragraph: first")
	f.must("a", &MoveBlocksOp{Blocks: []Target{editTarget(blocks[1].Item.Ref)}, Place: Placement{Page: editTarget(f.rows[1])}})
	f.requireBody(f.rows[1].ID, "paragraph: second", "toggle: more", "  paragraph: inside")
	for range 2 {
		if s := f.undo("a", false); !fullUndo(s) {
			t.Fatalf("%+v", s)
		}
	}
	f.requireBody(f.rows[0].ID, "paragraph: first", "toggle: more", "  paragraph: inside")

	// Blocks of two rows and a page together, in the order of the page.
	f.must("a", &MoveBlocksOp{Blocks: []Target{editTarget(f.body(f.rows[1].ID)[0].Item.Ref), editTarget(blocks[2].Item.Ref), editTarget(blocks[0].Item.Ref), editTarget(f.item)}, Place: Placement{Page: editTarget(f.rows[2])}})
	f.requireBody(f.rows[2].ID, "bullet: inner", "paragraph: first", "paragraph: inside", "paragraph: second")
	f.must("a", &DeleteBlocksOp{Blocks: []Target{editTarget(blocks[2].Item.Ref), editTarget(f.item)}})
	f.requireBody(f.rows[2].ID, "paragraph: first", "paragraph: second")
	if s := f.undo("a", false); !fullUndo(s) {
		t.Fatalf("%+v", s)
	}
	f.requireBody(f.rows[2].ID, "bullet: inner", "paragraph: first", "paragraph: inside", "paragraph: second")
}

// Selected blocks of several rows keep the order in which the table has the
// rows, whatever their ids are and however deep the blocks stand.
func TestSelectedBlocksFollowTheRows(t *testing.T) {
	t.Parallel()
	for _, swapped := range []bool{false, true} {
		f := newNotebookExample(t)
		f.fillBodies()
		want := []string{"toggle: more", "  paragraph: inside", "paragraph: second"}
		if swapped {
			f.must("a", &MoveRowsOp{Rows: []Target{editTarget(f.rows[1])}, Before: new(editTarget(f.rows[0]))})
			want = []string{"paragraph: second", "toggle: more", "  paragraph: inside"}
		}
		toggle, second := f.body(f.rows[0].ID)[1].Item.Ref, f.body(f.rows[1].ID)[0].Item.Ref
		f.must("a", &MoveBlocksOp{Blocks: []Target{editTarget(toggle), editTarget(second)}, Place: Placement{Page: editTarget(f.rows[2])}})
		f.requireBody(f.rows[2].ID, want...)
	}
}

// Only a page or a row holds blocks.
func TestHoldersOfBlocks(t *testing.T) {
	t.Parallel()
	for kind := range kindPrefixes {
		err := Block{Page: vocabID(kind, 1), Position: "80", Content: editText(Paragraph, "x")}.Validate()
		if (err == nil) != (kind == PageKind || kind == RowKind) {
			t.Errorf("a block in a %s: %v", kind, err)
		}
	}
}

// An edit that says where a block is passes only if it is there.
func TestStructureChecksSeeBodies(t *testing.T) {
	t.Parallel()
	f := newNotebookExample(t)
	f.fillBodies()
	blocks := f.body(f.rows[0].ID)
	write := func(holder Ref, text string) *SetBlockOp {
		unit, item := "unit", blocks[2].Item
		check := StructureCheck{Block: editTarget(item.Ref), Page: editTarget(holder), Parent: new(editTarget(blocks[1].Item.Ref))}
		return &SetBlockOp{OperationMeta: OperationMeta{UnitID: &unit, Structure: []StructureCheck{check}}, Block: editTarget(item.Ref), Content: editText(Paragraph, text)}
	}
	f.must("a", write(f.rows[0], "written"))
	f.requireBody(f.rows[0].ID, "paragraph: first", "toggle: more", "  paragraph: written")
	f.refusedFor("structure", write(f.rows[1], "no"))
	f.refusedFor("structure", write(f.page, "no"))
}

// A copy has its own blocks with the same content and the same order. A link to
// the copied page leads to the copy.
func TestBodiesAreCopied(t *testing.T) {
	t.Parallel()
	f := newNotebookExample(t)
	f.fillBodies()
	link := f.paragraph("link", f.rows[0], "to the page")
	link.Content.Text[0].Link = &Link{Page: f.page.ID}
	f.must("c", link)
	outline := func(table Ref) (lines []string) {
		f.within(func(tx *sql.Tx) error {
			e := &edit{ctx: t.Context(), tx: tx}
			record, err := loadRecord(t.Context(), tx, table.ID)
			if err != nil {
				return err
			}
			page := record.Item.Data.(Block).Page
			rows, err := e.dbRows(record.Item.Data.(Block).Content.Database)
			for _, row := range rows {
				lines = append(lines, "row")
				var bodies []string
				records, err := e.records(`SELECT b.id FROM blocks b JOIN items i ON i.id=b.id WHERE b.page=? AND i.alive=1 ORDER BY b.position`, row.Item.ID())
				if err != nil {
					return err
				}
				for _, record := range records {
					data := record.Item.Data.(Block)
					bodies = append(bodies, fmt.Sprintf("%s %t %s", data.Content.Kind, data.Parent != nil, data.Position))
					for _, run := range data.Content.Text {
						if run.Link != nil && run.Link.Page != page {
							return fmt.Errorf("a link on %s leads to %s", page, run.Link.Page)
						}
					}
				}
				lines = append(lines, bodies...)
			}
			return err
		})
		return lines
	}
	want := outline(f.table)
	if len(want) != 3+5 {
		t.Fatalf("the rows have %q", want)
	}
	before := f.record(f.page.ID)
	f.must("a", &DuplicateBlocksOp{Blocks: []Target{editTarget(f.table)}, After: editTarget(f.table)})
	tables := f.tables(f.page.ID)
	if len(tables) != 2 || !reflect.DeepEqual(outline(tables[1]), want) || !reflect.DeepEqual(outline(tables[0]), want) {
		t.Fatalf("the copy has %q, want %q", outline(tables[1]), want)
	}
	f.must("a", &DuplicatePageOp{Page: editTarget(before.Item.Ref)})
	var copies []ID
	f.within(func(tx *sql.Tx) (err error) {
		copies, err = queryIDs(t.Context(), tx, `SELECT p.id FROM pages p JOIN items i ON i.id=p.id JOIN blocks b ON b.page=p.id JOIN databases d ON d.block=b.id WHERE i.alive=1 AND p.id<>? GROUP BY p.id`, f.page.ID)
		return err
	})
	if len(copies) != 1 {
		t.Fatalf("pages with a table: %v", copies)
	}
	if tables := f.tables(copies[0]); len(tables) != 2 || !reflect.DeepEqual(outline(tables[0]), want) || !reflect.DeepEqual(outline(tables[1]), want) {
		t.Fatalf("the copied page has other rows")
	}
}

// tables returns the table blocks of a page.
func (f *checkedStore) tables(page ID) (refs []Ref) {
	f.t.Helper()
	for _, record := range f.body(page) {
		if record.Item.Data.(Block).Content.Kind == InlineDatabase {
			refs = append(refs, record.Item.Ref)
		}
	}
	return refs
}
