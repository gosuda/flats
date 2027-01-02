package notebook

import (
	"database/sql"
	"fmt"
	"slices"
	"testing"
)

// person applies an edit of the first session.
func (f *bodyFixture) person(t *testing.T, ops ...Operation) Ack {
	t.Helper()
	f.acts++
	ack := undoBrowserSubmit(t, f.writerFixture, Action{N: Sequence(f.acts), ActionID: fmt.Sprint("person", f.acts), Ops: ops})
	if ack.Undo == nil && ack.Summary.Applied != len(ops) {
		t.Fatalf("an edit was refused: %+v", ack)
	}
	return ack
}

// holds lists the texts of the living blocks of a page or a row, in the order
// of their places.
func (f *bodyFixture) holds(t *testing.T, holder Ref) (texts []string) {
	t.Helper()
	if err := f.in.ReadTx(t.Context(), func(tx *sql.Tx, _ Sequence) error {
		e := &edit{ctx: t.Context(), tx: tx}
		blocks, err := e.records(`SELECT b.id FROM blocks b JOIN items i ON i.id=b.id WHERE b.page=? AND i.alive=1 ORDER BY b.position,b.id`, holder.ID)
		for _, block := range blocks {
			if text := block.Item.Data.(Block).Content.Text; len(text) > 0 {
				texts = append(texts, text[0].Text)
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return texts
}

func (f *bodyFixture) requireHolds(t *testing.T, holder Ref, want ...string) {
	t.Helper()
	if got := f.holds(t, holder); !slices.Equal(got, want) {
		t.Fatalf("%s holds %q, want %q", holder.ID, got, want)
	}
	if err := f.whole(t); err != nil {
		t.Fatal(err)
	}
}

// A step of a person still names the row that somebody else deleted, but it
// does not bring the row back. So the text leaves the store, and with it the
// note of who created the blocks.
func TestTextOfADeletedRowLeaves(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	proposed := func(kind Kind, name string) CreateFields {
		id, err := NewID(kind)
		if err != nil {
			t.Fatal(err)
		}
		return CreateFields{Ref: name, ProposedID: &id}
	}
	fields := proposed(RowKind, "row")
	ops := []Operation{&CreateRowOp{CreateFields: fields, Database: editTarget(f.database), Cells: []CellInput{}}}
	for _, name := range []string{"one", "two", "three"} {
		ops = append(ops, &CreateBlockOp{CreateFields: proposed(BlockKind, name), Place: Placement{Page: Target{Tmp: "row"}}, Content: editText(Paragraph, name)})
	}
	row := Ref{ID: *fields.ProposedID, Inc: Incarnation(f.person(t, together(ops...)...).Seq)}
	f.requireHolds(t, row, "one", "two", "three")
	f.update(t, &DeleteRowsOp{Rows: []Target{editTarget(row)}})
	f.maintain(t)
	if left := f.number(t, `SELECT count(*) FROM blocks WHERE page=?`, row.ID); left != 0 {
		t.Errorf("%d blocks are left", left)
	}
	if left := f.number(t, `SELECT count(*) FROM created WHERE id NOT IN (SELECT id FROM items)`); left != 0 {
		t.Errorf("%d notes of blocks that are gone are left", left)
	}
	if ack := f.person(t, &UndoOp{}); ack.Summary.Applied != 0 {
		t.Errorf("the undo says %+v", ack)
	}
}

// A page recovery and a rollback give a row the body of the revision. What
// else went with the row must not come back with it later.
func TestReturnedRowHasTheBodyOfTheRevision(t *testing.T) {
	t.Parallel()
	for _, way := range []string{"recovery", "rollback"} {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			f := newBodyFixture(t)
			row := f.rows[0]
			kept := f.update(t, textIn(row, "kept", "kept"))["kept"]
			source := historySource(t, f.in, 1)
			late := f.update(t, textIn(row, "late", "late"), &SetBlockOp{Block: editTarget(kept), Content: editText(Paragraph, "changed")})["late"]
			if way == "recovery" {
				f.person(t, &DeletePageOp{Page: editTarget(f.page)})
				if _, err := f.in.Recover(t.Context(), source, f.page.ID, Placement{}, f.session.Token, "recover"); err != nil {
					t.Fatal(err)
				}
			} else {
				f.person(t, &DeleteRowsOp{Rows: []Target{editTarget(row)}})
				if _, err := f.in.Rollback(t.Context(), source, "Person"); err != nil {
					t.Fatal(err)
				}
			}
			f.requireHolds(t, row, "kept")
			if r := historyItem(t, f.in, late.ID); r.Alive || r.DeletedAt == 0 {
				t.Fatalf("the block that the revision does not have: %+v", r)
			}
			for range 2 {
				f.person(t, &DeleteRowsOp{Rows: []Target{editTarget(historyItem(t, f.in, row.ID).Item.Ref)}})
				f.requireHolds(t, row)
				if undo := f.person(t, &UndoOp{}).Undo; undo.Applied != 1 {
					t.Fatalf("undo %+v", undo)
				}
				f.requireHolds(t, row, "kept")
			}
		})
	}
}

// A rollback that changes the text of a row raises the versions of the row, its
// database and its page, so an agent that read them before does not overwrite
// what came back. A row whose text stays as it is keeps its version.
func TestRollbackOfABodyRaisesItsOwners(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(f *bodyFixture, block Ref) Operation{
		"changed": func(_ *bodyFixture, block Ref) Operation {
			return &SetBlockOp{Block: editTarget(block), Content: editText(Paragraph, "changed")}
		},
		"added":   func(f *bodyFixture, _ Ref) Operation { return textIn(f.rows[0], "more", "more") },
		"deleted": func(_ *bodyFixture, block Ref) Operation { return &DeleteBlocksOp{Blocks: []Target{editTarget(block)}} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newBodyFixture(t)
			block := f.update(t, textIn(f.rows[0], "a", "a"), textIn(f.rows[1], "b", "b"))["a"]
			source := historySource(t, f.in, 1)
			f.update(t, change(f, block))
			versions := func() (all []Version) {
				for _, ref := range []Ref{f.rows[0], f.database, f.page, f.rows[1], f.other} {
					all = append(all, historyItem(t, f.in, ref.ID).Item.Ver)
				}
				return all
			}
			before := versions()
			if _, err := f.in.Rollback(t.Context(), source, "Person"); err != nil {
				t.Fatal(err)
			}
			f.requireHolds(t, f.rows[0], "a")
			after := versions()
			for i, name := range []string{"the row", "the database", "the page", "another row", "another page"} {
				if raised := after[i] > before[i]; raised != (i < 3) {
					t.Errorf("%s has version %d after %d", name, after[i], before[i])
				}
			}
		})
	}
}

// A page recovery can use the id of a block that went with a row, because the
// block was on that page before. Then the row comes back without it. A block
// that had children in the body would leave them without a parent, so the row
// stays away.
func TestReturnedRowLeavesABlockThatIsElsewhere(t *testing.T) {
	t.Parallel()
	for _, child := range []bool{false, true} {
		t.Run(fmt.Sprint("child ", child), func(t *testing.T) {
			t.Parallel()
			f := newBodyFixture(t)
			row := f.rows[0]
			moved := f.update(t, &CreateBlockOp{CreateFields: CreateFields{Ref: "moved"}, Place: Placement{Page: editTarget(f.other)}, Content: editText(Bullet, "moved")}, textIn(row, "own", "own"))["moved"]
			source := historySource(t, f.in, 1)
			f.update(t, &MoveBlocksOp{Blocks: []Target{editTarget(moved)}, Place: Placement{Page: editTarget(row)}})
			want := []string{"own", "moved"}
			if child {
				f.update(t, &CreateBlockOp{CreateFields: CreateFields{Ref: "child"}, Place: Placement{Page: editTarget(row), Parent: new(editTarget(moved))}, Content: editText(Bullet, "child")})
			}
			f.update(t, &DeletePageOp{Page: editTarget(f.other)})
			if !child {
				f.requireHolds(t, row, want...)
			}
			f.person(t, &DeleteRowsOp{Rows: []Target{editTarget(row)}})
			second, err := f.in.NewSession(t.Context(), "person", "Second", true)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.in.Recover(t.Context(), source, f.other.ID, Placement{}, second.Token, "recover"); err != nil {
				t.Fatal(err)
			}
			f.requireHolds(t, f.other, "moved")
			undo := f.person(t, &UndoOp{}).Undo
			if child {
				if undo.Applied != 0 {
					t.Fatalf("undo %+v", undo)
				}
				f.requireHolds(t, row)
			} else {
				if undo.Applied != 1 {
					t.Fatalf("undo %+v", undo)
				}
				f.requireHolds(t, row, "own")
			}
			f.requireHolds(t, f.other, "moved")
		})
	}
}

// A notebook asks for the number of bodies when a row first holds a block, and
// not before. A tab of an earlier release must not go on then.
func TestBodyRaisesTheNumber(t *testing.T) {
	t.Parallel()
	back := func(t *testing.T, in *Instance, to int) {
		t.Helper()
		if err := in.write(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), fmt.Sprintf(`DROP INDEX IF EXISTS items_dead; PRAGMA user_version=%d`, to))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	// The maintenance needs the index as soon as there are bodies.
	number := func(t *testing.T, in *Instance, want int) {
		t.Helper()
		wantNumber(t, in, want)
		var indexes int
		if err := in.readers.QueryRowContext(t.Context(), `SELECT count(*) FROM sqlite_master WHERE type='index' AND name='items_dead'`).Scan(&indexes); err != nil {
			t.Fatal(err)
		}
		if (indexes == 1) != (want >= bodySchema) {
			t.Fatalf("%d indexes of dead items at number %d", indexes, want)
		}
	}
	block := func(f bodyFixture, page Ref) Operation {
		return &CreateBlockOp{CreateFields: CreateFields{Ref: "text"}, Place: Placement{Page: editTarget(page)}, Content: editText(Paragraph, "text")}
	}
	for name, c := range map[string]struct {
		first, then func(f bodyFixture) Operation
		want        int
	}{
		"text in a row": {nil, func(f bodyFixture) Operation { return textIn(f.rows[0], "text", "text") }, bodySchema},
		"a page with text into a row": {
			func(f bodyFixture) Operation { return block(f, f.other) },
			func(f bodyFixture) Operation {
				return &MovePageIntoRowOp{Page: editTarget(f.other), Row: editTarget(f.rows[0])}
			}, bodySchema,
		},
		"text on a page": {nil, func(f bodyFixture) Operation { return block(f, f.other) }, filterSchema},
		"a row deleted":  {nil, func(f bodyFixture) Operation { return &DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}} }, filterSchema},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newBodyFixture(t)
			if c.first != nil {
				f.update(t, c.first(*f))
			}
			back(t, f.in, filterSchema)
			for _, access := range []string{"private", "public"} {
				earlier, _ := liveDial(t, f.in, access, nil)
				liveSend(t, earlier, map[string]any{"type": "hello", "version": filterSchema, "pending": map[string]any{"count": 0}})
				liveUntil(t, earlier, "snapshot")
				if c.want == bodySchema {
					defer wantFatal(t, earlier, "outdated_page")
				}
			}
			f.update(t, c.then(*f))
			number(t, f.in, c.want)
		})
	}
	f := newBodyFixture(t)
	f.update(t, textIn(f.rows[0], "text", "text"))
	source := historySource(t, f.in, 1)
	for name, restore := range map[string]func(*Instance, string) (WriteResult, error){
		"rollback": func(in *Instance, _ string) (WriteResult, error) { return in.Rollback(t.Context(), source, "Person") },
		"recovery": func(in *Instance, session string) (WriteResult, error) {
			return in.Recover(t.Context(), source, f.page.ID, Placement{}, session)
		},
	} {
		other := newWriterFixture(t)
		number(t, other.in, baseSchema)
		if _, err := restore(other.in, other.session.Token); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		number(t, other.in, bodySchema)
	}
}
