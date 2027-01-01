package notebook

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// shown lists each table of the notebook with its rows and their bodies, and
// the blocks of the other page.
func (f *notebookExample) shown() string {
	f.t.Helper()
	var lines []string
	for _, page := range []Ref{f.page, f.other} {
		lines = append(lines, "page")
		for _, table := range f.tables(page.ID) {
			lines = append(lines, "  table "+f.record(f.record(table.ID).Item.Data.(Block).Content.Database).Item.Data.(Database).Title)
			for _, row := range f.rowsOf(table) {
				lines = append(lines, "    row")
				for _, line := range f.bodyText(row.ID) {
					lines = append(lines, "      "+line)
				}
			}
		}
		lines = append(lines, f.bodyText(page.ID)...)
	}
	return strings.Join(lines, "\n")
}

// rowsOf returns the rows of the table in a block, in their order.
func (f *checkedStore) rowsOf(table Ref) (refs []Ref) {
	f.t.Helper()
	f.within(func(tx *sql.Tx) error {
		record, err := loadRecord(f.t.Context(), tx, table.ID)
		if err != nil {
			return err
		}
		e := &edit{ctx: f.t.Context(), tx: tx}
		rows, err := e.dbRows(record.Item.Data.(Block).Content.Database)
		for _, row := range rows {
			refs = append(refs, row.Item.Ref)
		}
		return err
	})
	return refs
}

// walk does the steps of a person one after the other, takes all of them back
// and does them again, twice. Each time the notebook must be as it was there.
func (f *notebookExample) walk(steps ...func()) {
	f.t.Helper()
	states := []string{f.shown()}
	for _, step := range steps {
		step()
		states = append(states, f.shown())
	}
	control := func(redo bool, want string) {
		f.t.Helper()
		if s := f.undo("a", redo); !fullUndo(s) {
			f.t.Fatalf("redo %t: %+v, want\n%s\nfrom\n%s", redo, s, want, f.shown())
		}
		if got := f.shown(); got != want {
			f.t.Fatalf("redo %t gives\n%s\nwant\n%s", redo, got, want)
		}
	}
	for range 2 {
		for i := len(steps) - 1; i >= 0; i-- {
			control(false, states[i])
		}
		for i := range steps {
			control(true, states[i+1])
		}
	}
}

// Everything that a person does with a row and its text can be taken back step
// by step, whatever came and went in between.
func TestUndoStepsWithBodies(t *testing.T) {
	t.Parallel()
	type step = func()
	text := func(f *notebookExample, block int, to string) step {
		return func() {
			f.must("a", &SetBlockOp{Block: editTarget(f.body(f.rows[0].ID)[block].Item.Ref), Content: editText(Paragraph, to)})
		}
	}
	deleteRow := func(f *notebookExample) step {
		return func() { f.must("a", &DeleteRowsOp{Rows: []Target{f.current(f.rows[0])}}) }
	}
	deleteTable := func(f *notebookExample) step {
		return func() { f.must("a", &DeleteBlocksOp{Blocks: []Target{f.current(f.table)}}) }
	}
	for name, steps := range map[string]func(f *notebookExample) []step{
		"delete a row":     func(f *notebookExample) []step { return []step{deleteRow(f)} },
		"delete the table": func(f *notebookExample) []step { return []step{deleteTable(f)} },
		"delete the page": func(f *notebookExample) []step {
			return []step{func() { f.must("a", &DeletePageOp{Page: editTarget(f.page)}) }}
		},
		"delete a row and its table": func(f *notebookExample) []step { return []step{deleteRow(f), deleteTable(f)} },
		"write and delete the row":   func(f *notebookExample) []step { return []step{text(f, 0, "x"), deleteRow(f)} },
		"write, move, delete a block and the table": func(f *notebookExample) []step {
			return []step{
				text(f, 2, "x"),
				func() {
					blocks := f.body(f.rows[0].ID)
					f.must("a", &MoveBlocksOp{Blocks: []Target{editTarget(blocks[0].Item.Ref)}, Place: Placement{Page: editTarget(f.rows[0]), Parent: new(editTarget(blocks[1].Item.Ref))}})
				},
				func() {
					f.must("a", &DeleteBlocksOp{Blocks: []Target{editTarget(f.body(f.rows[0].ID)[1].Item.Ref)}})
				},
				deleteTable(f),
			}
		},
		// The neighbour of the moved block goes and comes back with the row.
		"move between rows and delete one": func(f *notebookExample) []step {
			return []step{
				func() {
					first, second := f.body(f.rows[0].ID), f.body(f.rows[1].ID)
					f.must("a", &MoveBlocksOp{Blocks: []Target{editTarget(second[0].Item.Ref)}, Place: Placement{Page: editTarget(f.rows[0]), After: new(editTarget(first[0].Item.Ref))}})
				},
				deleteRow(f),
			}
		},
		"move to a page and delete the row": func(f *notebookExample) []step {
			return []step{
				func() {
					f.must("a", &MoveBlocksOp{Blocks: []Target{editTarget(f.body(f.rows[0].ID)[1].Item.Ref)}, Place: Placement{Page: editTarget(f.other)}})
				},
				deleteRow(f),
			}
		},
		// The same action changes a block and deletes the row. The block has
		// children, which come back before it.
		"change a toggle and delete its row": func(f *notebookExample) []step {
			return []step{func() {
				blocks := f.body(f.rows[0].ID)
				f.must("a", together(&SetBlockOp{Block: editTarget(blocks[1].Item.Ref), Content: editText(Bullet, "changed")}, &DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}})...)
			}}
		},
		"move a child out and delete its row": func(f *notebookExample) []step {
			return []step{func() {
				blocks := f.body(f.rows[0].ID)
				f.must("a", together(
					&MoveBlocksOp{Blocks: []Target{editTarget(blocks[2].Item.Ref)}, Place: Placement{Page: editTarget(f.rows[0]), Before: new(editTarget(blocks[0].Item.Ref))}},
					&DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}})...)
			}}
		},
		// The neighbours of the block went with the row.
		"change the first block and delete its row": func(f *notebookExample) []step {
			return []step{func() {
				f.must("a", together(&SetBlockOp{Block: editTarget(f.body(f.rows[0].ID)[0].Item.Ref), Content: editText(Paragraph, "changed")}, &DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}})...)
			}}
		},
		// The first step still finds the version that it wrote.
		"write, and then write again and delete the row": func(f *notebookExample) []step {
			return []step{text(f, 0, "x"), func() {
				f.must("a", together(&SetBlockOp{Block: editTarget(f.body(f.rows[0].ID)[0].Item.Ref), Content: editText(Paragraph, "y")}, &DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}})...)
			}}
		},
		"move a block into a row and delete the row": func(f *notebookExample) []step {
			return []step{func() {
				f.must("a", together(&MoveBlocksOp{Blocks: []Target{editTarget(f.item)}, Place: Placement{Page: editTarget(f.rows[0])}}, &DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}})...)
			}}
		},
		"delete a toggle and then its row in one unit": func(f *notebookExample) []step {
			return []step{func() {
				blocks := f.body(f.rows[0].ID)
				f.must("a", together(&DeleteBlocksOp{Blocks: []Target{editTarget(blocks[1].Item.Ref)}}, &DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}})...)
			}}
		},
		// A new database, a row in it and text in the row.
		"add a table, a row and text": func(f *notebookExample) []step {
			var made map[string]Ref
			var row Ref
			return []step{
				func() {
					made = f.must("a", &CreateDatabaseOp{CreateFields: CreateFields{Ref: "db"}, BlockRef: "block", Place: Placement{Page: editTarget(f.other)}, Title: "Mine"}).Refs
				},
				func() {
					row = f.must("a", &CreateRowOp{CreateFields: CreateFields{Ref: "row"}, Database: editTarget(made["db"]), Cells: []CellInput{}}).Refs["row"]
				},
				func() { f.must("a", f.paragraph("text", row, "text")) },
			}
		},
		// The toggle gets a part of its own when its change is undone. Its
		// children are still in the list of the row, or move away with the undo.
		"add a row with a toggle, move a block into it and write on it": func(f *notebookExample) []step {
			var toggle Ref
			return []step{
				func() {
					page := Target{Tmp: "row"}
					toggle = f.must("a", together(
						&CreateRowOp{CreateFields: CreateFields{Ref: "row"}, Database: editTarget(f.database), Cells: []CellInput{}},
						&CreateBlockOp{CreateFields: CreateFields{Ref: "toggle"}, Place: Placement{Page: page}, Content: editText(Toggle, "new")},
						&CreateBlockOp{CreateFields: CreateFields{Ref: "child"}, Place: Placement{Page: page, Parent: &Target{Tmp: "toggle"}}, Content: editText(Paragraph, "child")},
						&MoveBlocksOp{Blocks: []Target{editTarget(f.item)}, Place: Placement{Page: page, Parent: &Target{Tmp: "toggle"}}})...).Refs["toggle"]
				},
				func() {
					f.must("a", &SetBlockOp{Block: editTarget(toggle), Content: editText(Toggle, "changed")})
				},
			}
		},
		"add a block and delete it": func(f *notebookExample) []step {
			var block Ref
			return []step{
				func() { block = f.must("a", f.paragraph("text", f.rows[0], "text")).Refs["text"] },
				func() { f.must("a", &DeleteBlocksOp{Blocks: []Target{editTarget(block)}}) },
			}
		},
		// A row comes and goes in one edit, and nothing of its text comes back.
		"add a row with text and delete it at once": func(f *notebookExample) []step {
			return []step{func() {
				row := &CreateRowOp{CreateFields: CreateFields{Ref: "row"}, Database: editTarget(f.database), Cells: []CellInput{}}
				text := f.paragraph("text", Ref{}, "text")
				text.Place.Page = Target{Tmp: "row"}
				f.must("a", together(row, text, &DeleteRowsOp{Rows: []Target{{Tmp: "row"}}}, setCellText(f.rows[0], f.title, "renamed"))...)
			}}
		},
		// What was typed without a pause is one step, and the steps before it
		// still know the versions of the table and the page.
		"type in a new table": func(f *notebookExample) []step {
			var made map[string]Ref
			var row, block Ref
			return []step{
				func() {
					made = f.must("a", &CreateDatabaseOp{CreateFields: CreateFields{Ref: "db"}, BlockRef: "block", Place: Placement{Page: editTarget(f.other)}, Title: "Mine"}).Refs
				},
				func() {
					row = f.must("a", &CreateRowOp{CreateFields: CreateFields{Ref: "row"}, Database: editTarget(made["db"]), Cells: []CellInput{}}).Refs["row"]
				},
				func() { block = f.must("a", f.paragraph("text", row, "text")).Refs["text"] },
				func() {
					f.typing = &block
					for _, text := range []string{"a", "ab", "abc"} {
						f.must("a", &SetBlockOp{Block: editTarget(block), Content: editText(Paragraph, text)})
					}
					f.typing = nil
				},
			}
		},
		"add a row with text at once": func(f *notebookExample) []step {
			return []step{func() {
				row := &CreateRowOp{CreateFields: CreateFields{Ref: "row"}, Database: editTarget(f.database), Cells: []CellInput{}}
				text := f.paragraph("text", Ref{}, "text")
				text.Place.Page = Target{Tmp: "row"}
				f.must("a", together(row, text)...)
			}}
		},
		"copy the table and the page": func(f *notebookExample) []step {
			return []step{
				func() {
					f.must("a", &DuplicateBlocksOp{Blocks: []Target{editTarget(f.table)}, After: editTarget(f.table)})
				},
				func() { f.must("a", &DuplicatePageOp{Page: editTarget(f.page)}) },
				deleteRow(f),
			}
		},
		"delete a copy": func(f *notebookExample) []step {
			return []step{
				func() {
					f.must("a", &DuplicateBlocksOp{Blocks: []Target{editTarget(f.table)}, After: editTarget(f.table)})
				},
				func() { f.must("a", &DeleteBlocksOp{Blocks: []Target{editTarget(f.tables(f.page.ID)[1])}}) },
			}
		},
		"delete the copy of the page": func(f *notebookExample) []step {
			return []step{
				func() { f.must("a", &DuplicatePageOp{Page: editTarget(f.page)}) },
				func() {
					var copied Ref
					f.within(func(tx *sql.Tx) error {
						ids, err := queryIDs(f.t.Context(), tx, `SELECT b.page FROM databases d JOIN items i ON i.id=d.id JOIN blocks b ON b.id=d.block WHERE i.alive=1 AND b.page<>?`, f.page.ID)
						if err == nil {
							var record itemRecord
							record, err = loadRecord(f.t.Context(), tx, ids[0])
							copied = record.Item.Ref
						}
						return err
					})
					f.must("a", &DeletePageOp{Page: editTarget(copied)})
				},
			}
		},
		"delete a new page with a table": func(f *notebookExample) []step {
			var made Ref
			return []step{
				func() {
					made = f.must("a", together(&CreatePageOp{CreateFields: CreateFields{Ref: "new"}, Title: "New"},
						&CreateDatabaseOp{CreateFields: CreateFields{Ref: "db"}, BlockRef: "block", Place: Placement{Page: Target{Tmp: "new"}}, Title: "Mine"})...).Refs["new"]
				},
				func() { f.must("a", &DeletePageOp{Page: editTarget(made)}) },
			}
		},
		"move a page into the row and delete it": func(f *notebookExample) []step {
			return []step{
				func() { f.must("a", &MovePageIntoRowOp{Page: f.current(f.child), Row: editTarget(f.rows[0])}) },
				deleteRow(f),
				deleteTable(f),
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newNotebookExample(t)
			f.fillBodies()
			f.must("c", f.paragraph("note", f.child, "note"))
			f.walk(steps(f)...)
		})
	}
}

// A person copies a table and changes one block of a copied row. They can take
// back all of it, in any order of the changes and also if the row was deleted
// and came back in between. If someone else changed the block meanwhile, the
// copy stays.
func TestUndoCopyAfterChangesInIt(t *testing.T) {
	t.Parallel()
	type change struct {
		name string
		do   func(f *notebookExample, session string, row, block Ref)
	}
	target := func(f *notebookExample, block Ref) Target { return f.current(block) }
	changes := []change{
		{"write", func(f *notebookExample, session string, _, block Ref) {
			f.must(session, &SetBlockOp{Block: target(f, block), Content: editText(Paragraph, "written by "+session)})
		}},
		{"indent", func(f *notebookExample, session string, row, block Ref) {
			toggle := f.body(row.ID)[1].Item.Ref
			f.must(session, &MoveBlocksOp{Blocks: []Target{target(f, block)}, Place: Placement{Page: f.current(row), Parent: new(editTarget(toggle))}})
		}},
		{"delete", func(f *notebookExample, session string, _, block Ref) {
			f.must(session, &DeleteBlocksOp{Blocks: []Target{target(f, block)}})
		}},
	}
	orders := [][]int{{0}, {1}, {2}, {0, 1}, {1, 0}, {0, 2}, {1, 2}}
	for _, order := range orders {
		for leave := -1; leave <= len(order); leave++ {
			for other := -1; other < 2; other++ {
				if other >= 0 && (slices.Contains(order, 2) || slices.Contains(order, other)) {
					continue // the block is gone, or both changed the same
				}
				name := ""
				for _, i := range order {
					name += changes[i].name + " "
				}
				if leave >= 0 {
					name += fmt.Sprintf("with a deletion of the row after %d ", leave)
				}
				if other >= 0 {
					name += "and another person who does " + changes[other].name
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					f := newNotebookExample(t)
					f.fillBodies()
					start := f.shown()
					f.must("a", &DuplicateBlocksOp{Blocks: []Target{editTarget(f.table)}, After: editTarget(f.table)})
					row := f.rowsOf(f.tables(f.page.ID)[1])[0]
					block := f.body(row.ID)[0].Item.Ref
					states := []string{f.shown()}
					away := func(after int) {
						if leave != after {
							return
						}
						before := f.shown()
						f.must("a", &DeleteRowsOp{Rows: []Target{f.current(row)}})
						if s := f.undo("a", false); !fullUndo(s) || f.shown() != before {
							t.Fatalf("the row: %+v\n%s\nwant\n%s", s, f.shown(), before)
						}
					}
					away(0)
					for i, c := range order {
						changes[c].do(f, "a", row, block)
						states = append(states, f.shown())
						away(i + 1)
					}
					if other >= 0 {
						changes[other].do(f, "b", row, block)
					}
					for i := len(order) - 1; i >= 0; i-- {
						if s := f.undo("a", false); !fullUndo(s) {
							t.Fatalf("change %d: %+v", i, s)
						}
						if got := f.shown(); other < 0 && got != states[i] {
							t.Fatalf("change %d gives\n%s\nwant\n%s", i, got, states[i])
						}
					}
					before := f.shown()
					s := f.undo("a", false)
					if other >= 0 {
						if s.Applied != 0 || s.LaterEdits == 0 || f.shown() != before {
							t.Fatalf("the copy went with a change of another person: %+v", s)
						}
						return
					}
					if !fullUndo(s) || f.shown() != start {
						t.Fatalf("the copy: %+v\n%s\nwant\n%s", s, f.shown(), start)
					}
					// All of it again.
					for i := range len(order) + 1 {
						if s := f.undo("a", true); !fullUndo(s) || f.shown() != states[i] {
							t.Fatalf("redo %d: %+v\n%s\nwant\n%s", i, s, f.shown(), states[i])
						}
					}
				})
			}
		}
	}
}

// What another person did in a body is never lost by an undo.
func TestUndoKeepsBodiesOfOthers(t *testing.T) {
	t.Parallel()
	mine := func(f *notebookExample) Ref {
		refs := f.must("a", together(&CreateRowOp{CreateFields: CreateFields{Ref: "row"}, Database: editTarget(f.database), Cells: []CellInput{}},
			&CreateBlockOp{CreateFields: CreateFields{Ref: "text"}, Place: Placement{Page: Target{Tmp: "row"}}, Content: editText(Paragraph, "mine")},
			&CreateBlockOp{CreateFields: CreateFields{Ref: "more"}, Place: Placement{Page: Target{Tmp: "row"}}, Content: editText(Paragraph, "more")})...).Refs
		return refs["row"]
	}
	for name, change := range map[string]func(f *notebookExample, row Ref){
		"wrote": func(f *notebookExample, row Ref) {
			f.must("b", &SetBlockOp{Block: editTarget(f.body(row.ID)[0].Item.Ref), Content: editText(Paragraph, "theirs")})
		},
		"added": func(f *notebookExample, row Ref) { f.must("b", f.paragraph("new", row, "theirs")) },
		"ordered": func(f *notebookExample, row Ref) {
			blocks := f.body(row.ID)
			f.must("b", &MoveBlocksOp{Blocks: []Target{editTarget(blocks[1].Item.Ref)}, Place: Placement{Page: editTarget(row), Before: new(editTarget(blocks[0].Item.Ref))}})
		},
		"took one away": func(f *notebookExample, row Ref) {
			f.must("b", &MoveBlocksOp{Blocks: []Target{editTarget(f.body(row.ID)[1].Item.Ref)}, Place: Placement{Page: editTarget(f.other)}})
		},
		"deleted one": func(f *notebookExample, row Ref) {
			f.must("b", &DeleteBlocksOp{Blocks: []Target{editTarget(f.body(row.ID)[1].Item.Ref)}})
		},
		"filled a cell": func(f *notebookExample, row Ref) { f.must("b", setCellText(row, f.title, "theirs")) },
		"wrote before the row went and came back": func(f *notebookExample, row Ref) {
			f.must("b", &SetBlockOp{Block: editTarget(f.body(row.ID)[0].Item.Ref), Content: editText(Paragraph, "theirs")})
			f.must("a", &DeleteRowsOp{Rows: []Target{editTarget(row)}})
			if s := f.undo("a", false); !fullUndo(s) {
				f.t.Fatalf("%+v", s)
			}
		},
		"wrote and took it back": func(f *notebookExample, row Ref) {
			f.must("b", &SetBlockOp{Block: editTarget(f.body(row.ID)[0].Item.Ref), Content: editText(Paragraph, "theirs")})
			if s := f.undo("b", false); !fullUndo(s) {
				f.t.Fatalf("%+v", s)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newNotebookExample(t)
			row := mine(f)
			change(f, row)
			before := f.shown()
			s := f.undo("a", false)
			if s.Applied != 0 || s.Skipped == 0 || f.shown() != before {
				t.Fatalf("%+v\n%s\nwant\n%s", s, f.shown(), before)
			}
		})
	}
	// A change beside the own row does not stand in the way.
	f := newNotebookExample(t)
	f.fillBodies()
	before := f.shown()
	mine(f)
	f.must("b", &SetBlockOp{Block: editTarget(f.body(f.rows[0].ID)[0].Item.Ref), Content: editText(Paragraph, "first")})
	if s := f.undo("a", false); !fullUndo(s) || f.shown() != before {
		t.Fatalf("%+v\n%s\nwant\n%s", s, f.shown(), before)
	}
}

// One edit adds a block to a page, and then a row that takes the block. Undo
// takes the row back and leaves the block where it was before.
func TestUndoRowThatTookANewBlock(t *testing.T) {
	t.Parallel()
	f := newNotebookExample(t)
	rows, before := len(f.rowsOf(f.table)), f.bodyText(f.other.ID)
	refs := f.must("a", append([]Operation{f.paragraph("text", f.other, "new")}, together(
		&CreateRowOp{CreateFields: CreateFields{Ref: "row"}, Database: editTarget(f.database), Cells: []CellInput{}},
		&MoveBlocksOp{Blocks: []Target{{Tmp: "text"}}, Place: Placement{Page: Target{Tmp: "row"}}})...)...).Refs
	f.requireBody(refs["row"].ID, "paragraph: new")
	for range 2 {
		for i, step := range []struct {
			redo bool
			rows int
			page []string
		}{{false, rows, append(slices.Clone(before), "paragraph: new")}, {false, rows, before}, {true, rows, append(slices.Clone(before), "paragraph: new")}, {true, rows + 1, before}} {
			if s := f.undo("a", step.redo); !fullUndo(s) {
				t.Fatalf("step %d: %+v", i, s)
			}
			if got := len(f.rowsOf(f.table)); got != step.rows {
				t.Errorf("step %d: %d rows, want %d", i, got, step.rows)
			}
			f.requireBody(f.other.ID, step.page...)
		}
		f.requireBody(refs["row"].ID, "paragraph: new")
	}
}

// Somebody else wrote in all of a row that a person had made. When the row goes
// and comes back, the undo entry of the person only says so, and does not grow
// with the text. The row stays, also when that text is gone again.
func TestUndoEntryOfAnOvertakenRow(t *testing.T) {
	t.Parallel()
	const blocks = 30
	f := newNotebookExample(t)
	ops := []Operation{&CreateRowOp{CreateFields: CreateFields{Ref: "row"}, Database: editTarget(f.database), Cells: []CellInput{}}}
	for i := range blocks {
		ops = append(ops, &CreateBlockOp{CreateFields: CreateFields{Ref: fmt.Sprint("text", i)}, Place: Placement{Page: Target{Tmp: "row"}}, Content: editText(Paragraph, "mine")})
	}
	row := f.must("a", together(ops...)...).Refs["row"]
	for _, block := range f.body(row.ID) {
		f.must("b", &SetBlockOp{Block: editTarget(block.Item.Ref), Content: editText(Paragraph, "theirs")})
	}
	f.must("a", &DeleteRowsOp{Rows: []Target{editTarget(row)}})
	if s := f.undo("a", false); !fullUndo(s) {
		t.Fatalf("%+v", s)
	}
	f.within(func(tx *sql.Tx) error {
		var raw string
		err := tx.QueryRowContext(t.Context(), `SELECT components FROM undo WHERE session='a' AND stack='undo'`).Scan(&raw)
		if n := strings.Count(raw, `"b_`); err == nil && n > 0 {
			t.Errorf("the entry names %d blocks: %.300s", n, raw)
		}
		return err
	})
	var all []Target
	for _, block := range f.body(row.ID) {
		all = append(all, editTarget(block.Item.Ref))
	}
	f.must("b", &DeleteBlocksOp{Blocks: all})
	before := f.shown()
	if s := f.undo("a", false); s.Applied != 0 || s.LaterEdits != 1 || f.shown() != before {
		t.Errorf("the row that somebody else wrote in goes: %+v", s)
	}
}

// Undo of a change does not hide that somebody else was there before it. So the
// undo of a new page with a table is still refused, as it was without the change.
func TestUndoStillSeesWhoWasThere(t *testing.T) {
	t.Parallel()
	for _, others := range []bool{false, true} {
		f := newNotebookExample(t)
		page := f.must("a", together(&CreatePageOp{CreateFields: CreateFields{Ref: "page"}, Title: "Mine"},
			&CreateDatabaseOp{CreateFields: CreateFields{Ref: "db"}, BlockRef: "table", Place: Placement{Page: Target{Tmp: "page"}}, Title: "Table"})...).Refs["page"]
		f.must("a", &SetPageTitleOp{Page: editTarget(page), Title: "Changed"})
		if others {
			block := f.must("b", f.paragraph("text", page, "theirs")).Refs["text"]
			f.must("b", &DeleteBlocksOp{Blocks: []Target{editTarget(block)}})
		}
		if s := f.undo("a", false); !fullUndo(s) {
			t.Fatalf("others %t: %+v", others, s)
		}
		if s := f.undo("a", false); fullUndo(s) == others || f.record(page.ID).Alive != others {
			t.Errorf("others %t: the undo of the page is %+v", others, s)
		}
	}
}

// Somebody else works in the table of a person who types. That ends nothing for
// the text, but the person cannot take back the whole table any more.
func TestUndoOfTypingBesideOthers(t *testing.T) {
	t.Parallel()
	for _, others := range []bool{false, true} {
		f := newNotebookExample(t)
		made := f.must("a", &CreateDatabaseOp{CreateFields: CreateFields{Ref: "db"}, BlockRef: "block", Place: Placement{Page: editTarget(f.other)}, Title: "Mine"}).Refs
		row := f.must("a", &CreateRowOp{CreateFields: CreateFields{Ref: "row"}, Database: editTarget(made["db"]), Cells: []CellInput{}}).Refs["row"]
		block := f.must("a", f.paragraph("text", row, "text")).Refs["text"]
		f.typing = &block
		f.must("a", &SetBlockOp{Block: editTarget(block), Content: editText(Paragraph, "a")})
		if others {
			theirs := f.must("b", &CreateRowOp{CreateFields: CreateFields{Ref: "row"}, Database: editTarget(made["db"]), Cells: []CellInput{}}).Refs["row"]
			f.must("b", &DeleteRowsOp{Rows: []Target{editTarget(theirs)}})
		}
		f.must("a", &SetBlockOp{Block: editTarget(block), Content: editText(Paragraph, "ab")})
		f.typing = nil
		for i := range 3 {
			if s := f.undo("a", false); !fullUndo(s) {
				t.Fatalf("others %t, step %d: %+v", others, i, s)
			}
			if i == 0 {
				f.requireBody(row.ID, "paragraph: text")
			}
		}
		if s := f.undo("a", false); fullUndo(s) == others || len(f.tables(f.other.ID)) == 0 == others {
			t.Errorf("others %t: the undo of the table is %+v", others, s)
		}
	}
}

// A browser names its own new block without an incarnation, also when the
// block went and came back with its row.
func TestOwnNewBlockKeepsItsName(t *testing.T) {
	t.Parallel()
	f := newNotebookExample(t)
	block := f.must("a", f.paragraph("text", f.rows[0], "new")).Refs["text"]
	block.Inc = 0
	f.must("a", &DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}})
	if s := f.undo("a", false); !fullUndo(s) {
		t.Fatalf("%+v", s)
	}
	f.must("a", &SetBlockOp{Block: editTarget(block), Content: editText(Paragraph, "changed")})
	f.requireBody(f.rows[0].ID, "paragraph: changed")
}

// An undo entry counts the living text that it holds, and nothing that was
// deleted before.
func TestUndoCountsTheLivingBody(t *testing.T) {
	t.Parallel()
	f := newNotebookExample(t)
	f.fillBodies()
	f.must("c", &DeleteBlocksOp{Blocks: []Target{editTarget(f.body(f.rows[0].ID)[1].Item.Ref)}})
	f.requireBody(f.rows[0].ID, "paragraph: first")
	row, block := f.rows[0].ID, f.body(f.rows[0].ID)[0].Item.ID()
	f.must("a", &DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}})
	f.within(func(tx *sql.Tx) error {
		var counted, want int64
		err := tx.QueryRowContext(t.Context(), `SELECT bytes-length(CAST(components AS BLOB)),(SELECT length(CAST(data AS BLOB))+128 FROM items WHERE id=?) FROM undo WHERE session='a' AND stack='undo'`, block).Scan(&counted, &want)
		if err == nil && counted != want {
			t.Errorf("the undo of %s counts %d bytes for the body, want %d", row, counted, want)
		}
		return err
	})
}

// An edit that was made before a row was deleted does not reach the body that
// came back, as on a page.
func TestOldEditsDoNotReachReturnedBody(t *testing.T) {
	t.Parallel()
	for _, session := range []string{"b", ""} {
		t.Run("session "+session, func(t *testing.T) {
			t.Parallel()
			f := newNotebookExample(t)
			f.fillBodies()
			blocks := f.body(f.rows[0].ID)
			f.must("a", &DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}})
			if s := f.undo("a", false); !fullUndo(s) {
				t.Fatalf("%+v", s)
			}
			before := f.shown()
			for _, op := range []Operation{
				&SetBlockOp{Block: editTarget(blocks[0].Item.Ref), Content: editText(Paragraph, "late")},
				&DeleteBlocksOp{Blocks: []Target{editTarget(blocks[0].Item.Ref)}},
				f.paragraph("late", f.rows[0], "late"),
			} {
				result, err := f.apply(session, op)
				if session == "" && err == nil || session != "" && (err != nil || result.Results[0].Status != "ignored" || result.Results[0].Reason != "gone") {
					t.Fatalf("%s: %+v %v", op.OperationName(), result.Results, err)
				}
				if f.shown() != before {
					t.Fatalf("%s changed the body", op.OperationName())
				}
			}
			for i, block := range f.body(f.rows[0].ID) {
				if block.Item.Ref.ID != blocks[i].Item.Ref.ID || block.Item.Ref.Inc == blocks[i].Item.Ref.Inc {
					t.Fatalf("block %d came back as %v, was %v", i, block.Item.Ref, blocks[i].Item.Ref)
				}
			}
		})
	}
}

// An agent that read a row, its database or its page before somebody wrote in
// the body does not overwrite it.
func TestGuardsSeeBodies(t *testing.T) {
	t.Parallel()
	f := newNotebookExample(t)
	f.fillBodies()
	guard := func(ref Ref) ItemGuard {
		item := f.record(ref.ID).Item
		return ItemGuard{Ref: item.Ref, Ver: item.Ver}
	}
	before := map[string]ItemGuard{"row": guard(f.rows[0]), "database": guard(f.database), "page": guard(f.page), "other row": guard(f.rows[1]), "other page": guard(f.other)}
	try := func(g ItemGuard) bool {
		passed := false
		f.within(func(tx *sql.Tx) error {
			e := &edit{ctx: t.Context(), tx: tx}
			passed = e.checkGuards(&Guards{Items: []ItemGuard{g}}) == nil
			return nil
		})
		return passed
	}
	for name, g := range before {
		if !try(g) {
			t.Fatalf("%s: a fresh guard is refused", name)
		}
	}
	f.must("b", &SetBlockOp{Block: editTarget(f.body(f.rows[0].ID)[2].Item.Ref), Content: editText(Paragraph, "written")})
	for name, g := range before {
		if passes := strings.HasPrefix(name, "other"); try(g) != passes {
			t.Errorf("%s: passes %t, want %t", name, !passes, passes)
		}
	}
}
