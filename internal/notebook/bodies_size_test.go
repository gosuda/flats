package notebook

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// With 4,990 rows the tests below need minutes. A table has at most 5,000, and
// a few are there already.
var notebookBodyRows = flag.Int("notebook-body-rows", 300, "rows of the table in the tests of many and large bodies")

// countsOnly leaves a test out with the race detector, where these take two
// minutes each. One goroutine does what they count.
func countsOnly(t *testing.T) {
	t.Helper()
	if raceEnabled {
		t.Skip("counts records")
	}
}

const livingBlocks = `SELECT count(*) FROM blocks b JOIN items i ON i.id=b.id WHERE substr(b.page,1,2)='r_' AND i.alive=1`

var blockID = regexp.MustCompile(`b_[0-9a-zA-Z]+`)

// manyBodies adds rows with so many blocks each to the table, and returns the
// size of the blocks as the undo counts it.
func (f *bodyFixture) manyBodies(t *testing.T, rows, blocks int) (size int64) {
	t.Helper()
	if err := f.in.write(t.Context(), func(tx *sql.Tx) error {
		seq, err := nextSequence(t.Context(), tx)
		if err != nil {
			return err
		}
		put := func(kind Kind, data ItemData) (ID, error) {
			id, err := NewID(kind)
			if err != nil {
				return "", err
			}
			return id, putItem(t.Context(), tx, Item{Ref: Ref{ID: id, Inc: Incarnation(seq)}, Ver: Version(seq), V: map[GroupKey]Version{}, Data: data})
		}
		keys := rebalancePositions(max(rows, blocks))
		for i := range rows {
			row, err := put(RowKind, Row{Database: f.database.ID, Position: "z" + keys[i], Cells: map[ID]CellValue{f.title.ID: {Type: TitleType, Value: fmt.Sprint("Many ", i)}}})
			if err != nil {
				return err
			}
			for j := range blocks {
				if _, err := put(BlockKind, Block{Page: row, Position: keys[j], Content: editText(Paragraph, "Forty characters of text in each block..")}); err != nil {
					return err
				}
			}
		}
		if err := setSequence(t.Context(), tx, seq); err != nil {
			return err
		}
		if err := syncContentFiles(t.Context(), tx, seq); err != nil {
			return err
		}
		return tx.QueryRowContext(t.Context(), `SELECT coalesce(sum(length(CAST(i.data AS BLOB))+128),0) FROM blocks b JOIN items i ON i.id=b.id WHERE substr(b.page,1,2)='r_'`).Scan(&size)
	}); err != nil {
		t.Fatal(err)
	}
	return size
}

func (f *bodyFixture) number(t *testing.T, query string, args ...any) (n int64) {
	t.Helper()
	if err := f.in.ReadTx(t.Context(), func(tx *sql.Tx, _ Sequence) error {
		return tx.QueryRowContext(t.Context(), query, args...).Scan(&n)
	}); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// maintain runs the maintenance once, and returns how many blocks of bodies
// and how many other items it removed. The instance runs it every five seconds
// too. What first does is done before, with no such run in between.
func (f *bodyFixture) maintain(t *testing.T, first ...func(tx *sql.Tx) error) (blocks, others int64, more bool) {
	t.Helper()
	if err := f.in.execute(t.Context(), &writerWork{barrier: func() error {
		for _, do := range first {
			if err := f.in.db.transaction(t.Context(), do); err != nil {
				return err
			}
		}
		count := func() (n [2]int64, err error) {
			return n, f.in.db.db.QueryRowContext(t.Context(), `SELECT count(*) FILTER (WHERE substr(coalesce(b.page,''),1,2)='r_'),count(*) FROM items i LEFT JOIN blocks b ON b.id=i.id`).Scan(&n[0], &n[1])
		}
		before, err := count()
		if err != nil {
			return err
		}
		more = f.in.maintain() != nil
		after, err := count()
		blocks, others = before[0]-after[0], before[1]-after[1]-(before[0]-after[0])
		return err
	}}); err != nil {
		t.Fatal(err)
	}
	return blocks, others, more
}

// A body is spread over 16 of the 256 files of its table. So a character typed
// into it writes one small file, and reading it from a revision opens 16. What
// both have to look at is about a sixteenth of all bodies.
func TestOneBodyTouchesASixteenth(t *testing.T) {
	countsOnly(t)
	t.Parallel()
	const per = 32
	f := newBodyFixture(t)
	f.manyBodies(t, *notebookBodyRows, per)
	blocks := *notebookBodyRows * per
	// The ids are random, so a file can have more than its share.
	atMost := func(what string, got, all int) {
		t.Helper()
		t.Logf("%s: %d of %d", what, got, all*5/2)
		if got > all*5/2 {
			t.Errorf("%s: %d, want about %d", what, got, all)
		}
	}
	var row, block ID
	var source contentSource
	listed := 0
	folder := databaseFolder(f.page.ID, f.database.ID) + "bodies/"
	within := func(do func(tx *sql.Tx) error) {
		t.Helper()
		if err := f.in.ReadTx(t.Context(), func(tx *sql.Tx, _ Sequence) error { return do(tx) }); err != nil {
			t.Fatal(err)
		}
	}
	within(func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), `SELECT page,id FROM blocks WHERE substr(page,1,2)='r_' ORDER BY id LIMIT 1`).Scan(&row, &block)
	})
	typed := historyItem(t, f.in, block).Item
	version, err := typed.GroupVersion(ContentGroup)
	if err != nil {
		t.Fatal(err)
	}
	f.person(t, &SetBlockOp{Block: editTarget(typed.Ref), Content: editText(Paragraph, "typed"), BaseV: &version})
	within(func(tx *sql.Tx) error {
		written, err := queryIDs(t.Context(), tx, `SELECT path FROM files WHERE dirty_seq=(SELECT seq FROM meta)`)
		if err != nil {
			return err
		}
		path := folder + bodyBucket(row, block) + ".json"
		if len(written) != 1 || string(written[0]) != path {
			return fmt.Errorf("the edit wrote %v, want %s", written, path)
		}
		set := contentSet{path: true}
		sources, err := contentSources(t.Context(), tx, set)
		if err != nil || len(sources) != 1 {
			return fmt.Errorf("%d files for %s: %w", len(sources), path, err)
		}
		source = sources[0]
		files := set.bodyFiles(folder)
		rows, err := queryIDs(t.Context(), tx, `SELECT id FROM rows`)
		for _, id := range rows {
			if slices.ContainsFunc(bodyBuckets(id), func(name string) bool { return files[name] }) {
				listed += per
			}
		}
		return err
	})
	atMost("blocks listed for an edit", listed, blocks/16)
	atMost("blocks loaded for an edit", len(source.ids), blocks/256)

	revision := historySource(t, f.in, 1)
	all, read, opened, sizes := 0, 0, 0, map[string]int{}
	for _, file := range revision.Files {
		if strings.HasPrefix(file.Path, folder) {
			sizes[file.Hash] = int(file.Size)
			all += int(file.Size)
		}
	}
	stored := revision.Read
	revision.Read = func(ctx context.Context, hash string) ([]byte, error) {
		if size, ok := sizes[hash]; ok {
			read, opened = read+size, opened+1
		}
		return stored(ctx, hash)
	}
	query, err := json.Marshal(map[string]any{"row": row})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.in.ReadRevision(t.Context(), revision, query); err != nil {
		t.Fatal(err)
	}
	if opened == 0 || opened > 16 {
		t.Errorf("the read opened %d files with bodies", opened)
	}
	atMost("bytes read from a revision", read, all/16)
}

// The bodies of a table go and come back with it as one thing: no message, no
// receipt and no undo entry grows by a record for each block.
func TestManyBodiesAreOneThing(t *testing.T) {
	countsOnly(t)
	t.Parallel()
	const per = 10
	f := newBodyFixture(t)
	rows := *notebookBodyRows
	size, blocks := f.manyBodies(t, rows, per), int64(rows*per)
	rows += len(f.rows)
	// 25 bytes are an id, 6 its marks in a list.
	const listed = 31
	for i, tc := range []struct {
		op     Operation
		living int64
		stack  string // that gets the entry
	}{
		{&DeleteBlocksOp{Blocks: []Target{editTarget(f.table)}}, 0, "undo"},
		{&UndoOp{}, blocks, "redo"},
		{&RedoOp{}, 0, "undo"},
		{&UndoOp{}, blocks, "redo"},
	} {
		if ack := f.person(t, tc.op); ack.Summary.Applied != 1 {
			t.Fatalf("step %d: %+v", i, ack)
		}
		if living := f.number(t, livingBlocks); living != tc.living {
			t.Fatalf("step %d: %d living blocks in rows, want %d", i, living, tc.living)
		}
		var effects, components string
		var units, bytes int64
		if err := f.in.ReadTx(t.Context(), func(tx *sql.Tx, _ Sequence) error {
			if err := tx.QueryRowContext(t.Context(), `SELECT effects FROM deltas ORDER BY seq DESC LIMIT 1`).Scan(&effects); err != nil {
				return err
			}
			if err := tx.QueryRowContext(t.Context(), `SELECT count(*) FROM notebook_receipt_units WHERE n=? AND substr(item,1,2)='b_'`, sequenceString(Sequence(f.acts))).Scan(&units); err != nil {
				return err
			}
			return tx.QueryRowContext(t.Context(), `SELECT components,bytes FROM undo WHERE stack=?`, tc.stack).Scan(&components, &bytes)
		}); err != nil {
			t.Fatal(err)
		}
		for _, id := range blockID.FindAllString(effects, -1) {
			if ID(id) != f.table.ID {
				t.Fatalf("step %d: the message names %s", i, id)
			}
		}
		if units > 1 {
			t.Errorf("step %d: the receipt names %d blocks", i, units)
		}
		var entry undoEntry
		if err := json.Unmarshal([]byte(components), &entry); err != nil {
			t.Fatal(err)
		}
		parts, bodies := 0, 0
		for _, component := range entry.Components {
			parts += len(component.Parts)
			for _, part := range component.Parts {
				bodies += len(part.Body)
			}
		}
		// The rows, the table, its block, its title and its view.
		if parts > rows+4 {
			t.Errorf("step %d: the undo entry has %d parts for %d rows", i, parts, rows)
		}
		if tc.living == 0 {
			if bodies != 0 || bytes != int64(len(components))+size {
				t.Errorf("step %d: the undo entry has %d bytes and names %d blocks, and counts %d for a body of %d", i, len(components), bodies, bytes, size)
			}
		} else if names := blockID.FindAllString(components, -1); int64(bodies) != blocks || int64(len(names)) > blocks+10 || bytes != int64(len(components)) {
			t.Errorf("step %d: the undo entry names %d blocks (%d in lists) and counts %d for %d bytes", i, len(names), bodies, bytes, len(components))
		}
		t.Logf("step %d: message %d bytes, undo entry %d bytes, counted as %d; lists take about %d", i, len(effects), len(components), bytes, int64(bodies)*listed)

		// While the undo holds the bodies, the maintenance leaves them alone.
		if gone, others, more := f.maintain(t); gone != 0 || others != 0 || more {
			t.Errorf("step %d: the maintenance removed %d blocks and %d other items, more: %t", i, gone, others, more)
		}
	}
	// It does not even look at them.
	for query, args := range map[string][]any{deadItems: nil, leftBodies: {"[]", maxCollected}} {
		var plan []string
		if err := f.in.ReadTx(t.Context(), func(tx *sql.Tx, _ Sequence) error {
			return eachRow(t.Context(), tx, `EXPLAIN QUERY PLAN `+query, func(rows *sql.Rows) error {
				var id, parent, unused int
				var detail string
				err := rows.Scan(&id, &parent, &unused, &detail)
				plan = append(plan, detail)
				return err
			}, args...)
		}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(plan[0], "items_dead") || strings.Contains(strings.Join(plan[1:], "\n"), "SCAN i") || strings.Contains(strings.Join(plan, "\n"), "SCAN b") {
			t.Errorf("the plan is\n%s", strings.Join(plan, "\n"))
		}
	}
	if err := f.whole(t); err != nil {
		t.Fatal(err)
	}
}

// An agent that copies a table gets the new id of every block.
func TestCopyOfManyBodiesNamesEachBlock(t *testing.T) {
	countsOnly(t)
	t.Parallel()
	const per = 10
	f := newBodyFixture(t)
	rows := *notebookBodyRows
	f.manyBodies(t, rows, per)
	result := liveReadUpdate(t, f.writerFixture, "copy", &DuplicateBlocksOp{Blocks: []Target{editTarget(f.table)}, After: editTarget(f.table)})
	if result.Mapping.Complete {
		t.Fatalf("the answer names all: %+v", result.Mapping)
	}
	copies := map[ID]ID{}
	cursor := result.Mapping.Cursor
	for range rows {
		raw, err := f.in.readMapping(t.Context(), "copy", cursor)
		if err != nil {
			t.Fatal(err)
		}
		var page struct {
			Entries  []MappingEntry
			Next     string
			Complete bool
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatal(err)
		}
		for _, entry := range page.Entries {
			if copies[entry.Source.ID] != "" {
				t.Fatalf("%s is named twice", entry.Source.ID)
			}
			copies[entry.Source.ID] = entry.Ref.ID
		}
		if cursor = page.Next; page.Complete {
			break
		}
	}
	// The block, the table, its title and its view, and the rows.
	if want := 4 + rows + len(f.rows) + rows*per; len(copies) != want {
		t.Fatalf("%d copies are named, want %d", len(copies), want)
	}
	if err := f.in.ReadTx(t.Context(), func(tx *sql.Tx, _ Sequence) error {
		return eachRow(t.Context(), tx, `SELECT id,page FROM blocks WHERE substr(page,1,2)='r_'`, func(rows *sql.Rows) error {
			var id, row ID
			if err := rows.Scan(&id, &row); err != nil {
				return err
			}
			if copied, ok := copies[id]; ok {
				var holder ID
				if err := tx.QueryRowContext(t.Context(), `SELECT page FROM blocks WHERE id=?`, copied).Scan(&holder); err != nil || holder != copies[row] {
					return fmt.Errorf("the copy of %s is in %s, want %s (%v)", id, holder, copies[row], err)
				}
			}
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	if living := f.number(t, livingBlocks); living != int64(2*rows*per) {
		t.Fatalf("%d living blocks in rows", living)
	}
}

// Bodies above the budget of the undo leave the store in parts, and edits go
// on in between.
func TestBodiesAboveTheUndoBudgetLeaveInParts(t *testing.T) {
	countsOnly(t)
	t.Parallel()
	const per = 28
	f := newBodyFixture(t)
	size := f.manyBodies(t, *notebookBodyRows, per)
	if size <= MaxUndoBytes {
		f.b.quota.Store(12 * size) // the undo gets a sixteenth
	}
	f.person(t, &SetPageTitleOp{Page: editTarget(f.other), Title: "Before"})
	f.person(t, &DeleteBlocksOp{Blocks: []Target{editTarget(f.table)}})
	if ack := f.person(t, &UndoOp{}); ack.Summary.Applied != 0 || ack.Results[0].Reason != "undo_evicted" {
		t.Fatalf("the undo says %+v", ack)
	}
	runs := 0
	for more := true; more; runs++ {
		var gone int64
		if gone, _, more = f.maintain(t); gone > maxCollected || gone < maxCollected && more {
			t.Fatalf("run %d removed %d blocks, more: %t", runs, gone, more)
		}
		f.person(t, &SetPageTitleOp{Page: editTarget(f.other), Title: fmt.Sprint("Title ", runs)})
	}
	if stored := f.number(t, `SELECT count(*) FROM blocks WHERE substr(page,1,2)='r_'`); stored != 0 {
		t.Fatalf("after %d runs %d blocks are in the store", runs, stored)
	}
	if err := f.whole(t); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d bytes of blocks left in %d runs", size, runs)
}

// A rollback can delete many items at once. They leave in parts too, and only
// what is above the space for deleted items. A row waits until its blocks are
// gone, because only the row says that they can go.
func TestDeletedItemsLeaveInParts(t *testing.T) {
	countsOnly(t)
	t.Parallel()
	f := newBodyFixture(t)
	text := strings.Repeat("x", 4000)
	f.update(t, &DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}})
	deleted := f.sequence(t)
	var each, items int64
	fill := func(tx *sql.Tx) error {
		for range maxCollected + 500 {
			id, err := NewID(BlockKind)
			if err != nil {
				return err
			}
			if err := putRecord(t.Context(), tx, itemRecord{Item: Item{Ref: Ref{ID: id, Inc: 1}, Ver: 1, V: map[GroupKey]Version{}, Data: Block{Page: f.rows[0].ID, Position: "a1", Content: editText(Paragraph, "x")}}}); err != nil {
				return err
			}
		}
		for items = 0; items == 0 || items < maxDeletedPayload/each+maxCollected+500; items++ {
			id, err := NewID(BlockKind)
			if err != nil {
				return err
			}
			if err := putRecord(t.Context(), tx, itemRecord{Item: Item{Ref: Ref{ID: id, Inc: 1}, Ver: 1, V: map[GroupKey]Version{}, Data: Block{Page: f.other.ID, Position: "a1", Content: editText(Paragraph, text)}}, DeletedAt: deleted + 1}); err != nil {
				return err
			}
			if items == 0 {
				if err := tx.QueryRowContext(t.Context(), `SELECT length(CAST(data AS BLOB))+128 FROM items WHERE id=?`, id).Scan(&each); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if blocks, others, more := f.maintain(t, fill); blocks != maxCollected || others != maxCollected || !more {
		t.Fatalf("the first run removed %d blocks of the row and %d items, more: %t", blocks, others, more)
	}
	if _, others, more := f.maintain(t); others > maxCollected || more {
		t.Fatalf("the second run removed %d items, more: %t", others, more)
	}
	if left := f.number(t, `SELECT count(*) FROM blocks WHERE page=?`, f.rows[0].ID); left != 0 {
		t.Fatalf("%d blocks of the row are left", left)
	}
	held := f.number(t, `SELECT sum(length(CAST(data AS BLOB))+128) FROM items WHERE alive=0`)
	if held > maxDeletedPayload || held < maxDeletedPayload-2*each {
		t.Fatalf("%d bytes of %d items are left", held, items)
	}
}
