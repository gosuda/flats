package notebook

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gosuda/flats/internal/sqliteuri"
)

// whole runs checkWhole without the synchronization that precedes an edit.
func (f writerFixture) whole(t *testing.T) error {
	t.Helper()
	return f.in.write(t.Context(), func(tx *sql.Tx) error {
		seq, err := nextSequence(t.Context(), tx)
		if err != nil {
			return err
		}
		return checkWhole(t.Context(), tx, seq)
	})
}

// damagedFixture opens a notebook whose list of files is wrong in several ways.
func damagedFixture(t *testing.T) writerFixture {
	t.Helper()
	f := newWriterFixture(t)
	if _, err := f.in.Update(t.Context(), Update{Slug: "notes", OpID: "setup", Ops: []Operation{
		&CreatePageOp{CreateFields: CreateFields{Ref: "other"}, Title: "Other"},
		&CreateBlockOp{CreateFields: CreateFields{Ref: "text"}, Place: Placement{Page: Target{Tmp: "other"}}, Content: editText(Paragraph, "text")},
		&CreateDatabaseOp{CreateFields: CreateFields{Ref: "db"}, BlockRef: "table", Place: Placement{Page: Target{Tmp: "other"}}, Title: "Things"},
		&CreateRowOp{CreateFields: CreateFields{Ref: "row"}, Database: Target{Tmp: "db"}, Cells: []CellInput{}},
	}}, 0); err != nil {
		t.Fatal(err)
	}
	path := f.in.db.path
	f.in.Stop()
	db, err := sql.Open("sqlite", sqliteuri.File(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`UPDATE files SET bytes=1,hash='` + strings.Repeat("0", 64) + `' WHERE path LIKE '%/blocks/%' OR path LIKE '%/page.json'`,
		`DELETE FROM files WHERE path LIKE '%/schema.json'`,
		`UPDATE files SET page=NULL WHERE path LIKE '%/rows/%'`,
		`INSERT INTO files(path,page,bytes,dirty_seq,hash) VALUES('pages/` + string(vocabID(PageKind, 90)) + `/page.json',NULL,5,'0','` + strings.Repeat("1", 64) + `')`,
	} {
		if result, err := db.ExecContext(t.Context(), query); err != nil {
			t.Fatal(err)
		} else if n, err := result.RowsAffected(); err != nil || n == 0 {
			t.Fatalf("%s: %d rows, %v", query, n, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	in, created, err := openNotebookFixture(t, filepath.Dir(path), f.b, Options{Slug: "notes", Now: f.in.now})
	if err != nil || created {
		t.Fatalf("Open: %t %v", created, err)
	}
	f.in = in
	if f.session, err = in.NewSession(t.Context(), "person", "Person", true); err != nil {
		t.Fatal(err)
	}
	if err := f.whole(t); err == nil || !strings.Contains(err.Error(), "content files") {
		t.Fatalf("the list of files is not wrong: %v", err)
	}
	return f
}

func (f writerFixture) newestFiles(t *testing.T) []File {
	t.Helper()
	var files []File
	if err := f.in.ReadTx(t.Context(), func(tx *sql.Tx, _ Sequence) (err error) {
		files, err = newestContentFiles(t.Context(), tx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

// The first change after opening finds all files right, whatever it changes.
func TestFilesAreRightAfterOpening(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*testing.T, writerFixture)
	}{
		{"accepted", func(t *testing.T, f writerFixture) {
			ack, err := f.in.SubmitAction(t.Context(), f.session.Token, 1, writerAction(f.page, "New"))
			if err != nil || ack.Summary.Applied != 1 {
				t.Fatalf("%+v %v", ack, err)
			}
		}},
		{"refused", func(t *testing.T, f writerFixture) {
			ack, err := f.in.SubmitAction(t.Context(), f.session.Token, 1, Action{N: 1, ActionID: "a", Ops: []Operation{&MovePageOp{Page: editTarget(f.page), Parent: &Target{Ref: &f.page}}}})
			if err != nil || ack.Summary.Refused != 1 {
				t.Fatalf("%+v %v", ack, err)
			}
		}},
		{"agent", func(t *testing.T, f writerFixture) {
			if _, err := f.in.Update(t.Context(), Update{Slug: "notes", OpID: "agent", Ops: []Operation{&SetPageTitleOp{Page: editTarget(f.page), Title: "New"}}}, 0); err != nil {
				t.Fatal(err)
			}
			if got, want := f.newestFiles(t), historySource(t, f.in, 1).Files; !slices.Equal(got, want) {
				t.Fatalf("the revision has\n%v, want\n%v", got, want)
			}
		}},
		{"recovery", func(t *testing.T, f writerFixture) {
			if _, err := f.in.Recover(t.Context(), historySource(t, f.in, 1), f.page.ID, Placement{}, f.session.Token, "again"); err != nil {
				t.Fatal(err)
			}
			if got, want := f.newestFiles(t), historySource(t, f.in, 1).Files; !slices.Equal(got, want) {
				t.Fatalf("the revision has\n%v, want\n%v", got, want)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := damagedFixture(t)
			tc.change(t, f)
			if err := f.whole(t); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// All files are synchronized before the first change after opening, but not
// before the ones after it, and not at all in a new notebook.
func TestFilesAreSynchronizedOnce(t *testing.T) {
	t.Parallel()
	for _, reopened := range []bool{true, false} {
		t.Run(fmt.Sprint("reopened ", reopened), func(t *testing.T) {
			t.Parallel()
			f := newWriterFixture(t)
			if reopened {
				f = damagedFixture(t)
			}
			for n := range Sequence(2) {
				first := n == 0
				if err := f.in.write(t.Context(), func(tx *sql.Tx) error {
					if f.in.filesCurrent == (reopened && first) {
						t.Errorf("before change %d: the files are right: %t", n+1, f.in.filesCurrent)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				ack, err := f.in.SubmitAction(t.Context(), f.session.Token, uint64(n+1), Action{N: n + 1, ActionID: fmt.Sprint(n), Ops: []Operation{&SetPageTitleOp{Page: editTarget(f.page), Title: fmt.Sprint("New", n)}}})
				if err != nil || ack.Summary.Applied != 1 {
					t.Fatalf("%+v %v", ack, err)
				}
			}
		})
	}
}

// If the files cannot be synchronized, nothing is changed and the next change
// tries again.
func TestFilesSynchronizationFails(t *testing.T) {
	t.Parallel()
	f := damagedFixture(t)
	triggers := func(query string) {
		if err := f.in.write(t.Context(), func(tx *sql.Tx) error {
			for _, event := range []string{"INSERT", "UPDATE", "DELETE"} {
				if _, err := tx.ExecContext(t.Context(), strings.ReplaceAll(query, "EVENT", event)); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	triggers(`CREATE TEMP TRIGGER refuse_EVENT BEFORE EVENT ON files BEGIN SELECT RAISE(ABORT,'no space'); END`)
	for range 2 {
		_, err := f.in.SubmitAction(t.Context(), f.session.Token, 1, writerAction(f.page, "New"))
		writerReason(t, err, "storage", true)
		_, err = f.in.Update(t.Context(), Update{Slug: "notes", OpID: "agent", Ops: []Operation{&SetPageTitleOp{Page: editTarget(f.page), Title: "New"}}}, 0)
		writerReason(t, err, "storage", true)
	}
	if got := writerTitle(t, f.in, f.page); got != "First" {
		t.Fatal(got)
	}
	triggers(`DROP TRIGGER refuse_EVENT`)
	ack, err := f.in.SubmitAction(t.Context(), f.session.Token, 1, writerAction(f.page, "New"))
	if err != nil || ack.Summary.Applied != 1 {
		t.Fatalf("%+v %v", ack, err)
	}
	if err := f.whole(t); err != nil {
		t.Fatal(err)
	}
}

// A revision of an older Flats can have other bytes for the same content. The
// rollback keeps its list, and the next change makes the files new.
func TestFilesAfterRollbackToOtherBytes(t *testing.T) {
	t.Parallel()
	f := newWriterFixture(t)
	source := historySource(t, f.in, 1)
	read, written := source.Read, map[string][]byte{}
	for i, file := range source.Files {
		data, err := read(t.Context(), file.Hash)
		if err != nil {
			t.Fatal(err)
		}
		var spaced bytes.Buffer
		if err := json.Indent(&spaced, data, "", " "); err != nil {
			t.Fatal(err)
		}
		hash := contentHash(spaced.Bytes())
		written[hash] = spaced.Bytes()
		source.Files[i].Hash, source.Files[i].Size = hash, int64(spaced.Len())
	}
	source.Read = func(_ context.Context, hash string) ([]byte, error) { return written[hash], nil }
	ack, err := f.in.SubmitAction(t.Context(), f.session.Token, 1, writerAction(f.page, "Changed"))
	if err != nil || ack.Summary.Applied != 1 {
		t.Fatalf("%+v %v", ack, err)
	}
	if _, err := f.in.Rollback(t.Context(), source, "Person"); err != nil {
		t.Fatal(err)
	}
	if got := f.newestFiles(t); !slices.Equal(got, source.Files) {
		t.Fatalf("the rollback has\n%v, want\n%v", got, source.Files)
	}
	if err := f.whole(t); err == nil {
		t.Fatal("the files have the same bytes")
	}
	id := vocabID(PageKind, 7)
	ack, err = f.in.SubmitAction(t.Context(), f.session.Token, 2, Action{N: 2, ActionID: "b", Ops: []Operation{&CreatePageOp{CreateFields: CreateFields{Ref: "new", ProposedID: &id}, Title: "New"}}})
	if err != nil || ack.Summary.Applied != 1 {
		t.Fatalf("%+v %v", ack, err)
	}
	if err := f.whole(t); err != nil {
		t.Fatal(err)
	}
}

// Two people, an agent, page recovery and rollback on one notebook with its
// writer leave the files and the structure right after every step.
func TestFilesStayRight(t *testing.T) {
	t.Parallel()
	for seed := range *notebookEditSeeds {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			random := rand.New(rand.NewPCG(seed, 362))
			g := newEditGenerator(t, random)
			f, ids := newWriterFixture(t), proposer{}
			if seed%2 == 0 {
				f.b.quota.Store(1 << 32)
			}
			second, err := f.in.NewSession(t.Context(), "person", "Second", true)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.in.write(t.Context(), func(tx *sql.Tx) error { return addCheckedImages(t.Context(), tx) }); err != nil {
				t.Fatal(err)
			}
			tokens, numbers := []string{f.session.Token, second.Token}, []uint64{1, 1}
			type revision struct {
				source RevisionSource
				pages  []ID
			}
			var revisions []revision
			seen := map[string]int{}
			tolerate := func(name string, err error) {
				t.Helper()
				var refusal *WriteError
				if err == nil {
					seen[name]++
				} else if errors.As(err, &refusal) && refusal.Code != "unavailable" {
					seen[name+" "+refusal.Reason]++
				} else {
					t.Fatalf("%s: %v", name, err)
				}
			}
			for step := range 80 {
				if random.IntN(6) == 0 {
					// Enough for the revision of a person to be recorded.
					f.clock.Add(40)
					if err := f.in.Remeasure(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				if err := f.in.ReadTx(t.Context(), func(tx *sql.Tx, _ Sequence) error { return g.load(t.Context(), tx) }); err != nil {
					t.Fatal(err)
				}
				who := random.IntN(2)
				submit := func(name string, ops []Operation) {
					ack, err := f.in.SubmitAction(t.Context(), tokens[who], numbers[who], Action{N: Sequence(numbers[who]), ActionID: fmt.Sprint("step", step), Ops: ops})
					tolerate(name, err)
					if err == nil {
						numbers[who]++
						seen[name+" applied"] += ack.Summary.Applied
					}
				}
				switch choice := random.IntN(20); {
				case choice < 10:
					ops := g.action(true)
					if err := f.in.write(t.Context(), func(tx *sql.Tx) error {
						seq, err := nextSequence(t.Context(), tx)
						if err != nil {
							return err
						}
						return ids.propose(t.Context(), tx, seq, ops)
					}); err != nil {
						t.Fatal(err)
					}
					submit("edit", ops)
				case choice < 13:
					submit("undo", []Operation{&UndoOp{}})
				case choice < 14:
					submit("redo", []Operation{&RedoOp{}})
				case choice < 16:
					_, err := f.in.Update(t.Context(), Update{Slug: "notes", OpID: fmt.Sprint("agent", step), Ops: g.action(false)}, 0)
					tolerate("agent", err)
				case choice < 18 || len(revisions) == 0:
					next := revision{source: historySource(t, f.in, len(revisions)+1)}
					for _, page := range g.items[PageKind] {
						if page.Alive {
							next.pages = append(next.pages, page.Item.ID())
						}
					}
					revisions = append(revisions, next)
				case choice < 19:
					old := revisions[random.IntN(len(revisions))]
					_, err := f.in.Recover(t.Context(), old.source, old.pages[random.IntN(len(old.pages))], Placement{}, tokens[who], fmt.Sprint("step", step))
					tolerate("recovery", err)
				default:
					_, err := f.in.Rollback(t.Context(), revisions[random.IntN(len(revisions))].source, "Person")
					tolerate("rollback", err)
				}
				if err := f.whole(t); err != nil {
					t.Fatalf("step %d: %v", step, err)
				}
			}
			t.Log(seen)
		})
	}
}
