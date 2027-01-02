package notebook

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestEditMarkdownPreparationDoesNotHoldWriter(t *testing.T) {
	// watchdog ends the test when the action cannot commit. It is a deadline
	// for that failure, never the way the test waits for an action that works.
	const watchdog = 30 * time.Second
	f := newWriterFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var parses atomic.Int32
	f.in.hook = func(stage string, _ *sql.Tx) {
		if stage == "markdown_parse" && parses.Add(1) == 1 {
			close(entered)
			<-release
		}
	}
	released := false
	unblock := func() {
		if !released {
			released = true
			close(release)
		}
	}
	defer unblock()
	u := Update{Slug: "notes", OpID: "markdown-heavy", Ops: []Operation{MarkdownToBlocksOp{Place: Placement{Page: editTarget(f.page)}, Markdown: strings.Repeat(">", 40<<10) + " x"}}}
	done := make(chan error, 1)
	var result WriteResult
	begun := time.Now()
	go func() {
		var err error
		result, err = f.in.Update(t.Context(), u, 0)
		done <- err
	}()
	// Update either reaches the parse hook or returns, so no timer is needed.
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("update finished before preparation: %v", err)
	}
	preparing := time.Since(begun)
	start := time.Now()
	type actionOutcome struct {
		ack Ack
		err error
	}
	actionDone := make(chan actionOutcome, 1)
	go func() {
		ack, err := f.in.SubmitAction(t.Context(), f.session.Token, 1, writerAction(f.page, "Person edit"))
		actionDone <- actionOutcome{ack, err}
	}()
	// The hook holds preparation until unblock, so the action commits first
	// only if preparation leaves the writer and the admission lock free.
	var outcome actionOutcome
	select {
	case outcome = <-actionDone:
	case <-time.After(watchdog):
		// Read the stacks before the release frees whatever held the action.
		stacks := allStacks()
		unblock()
		t.Fatalf("ordinary action did not commit within %s while Markdown preparation was held at its hook; goroutines:\n%s", watchdog, stacks)
	}
	elapsed := time.Since(start)
	unblock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if outcome.err != nil || outcome.ack.Summary.Applied != 1 {
		t.Fatalf("ordinary action: ack=%+v err=%v", outcome.ack, outcome.err)
	}
	t.Logf("preparation reached its hook after %s; ordinary action=%s; concurrent Markdown bytes=%d", preparing, elapsed, len(u.Ops[0].(MarkdownToBlocksOp).Markdown))
	if got := writerTitle(t, f.in, f.page); got != "Person edit" {
		t.Fatalf("title=%q", got)
	}
	replay, err := f.in.Update(t.Context(), u, 0)
	if err != nil || !replay.Replay {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	replay.Replay = false
	if !reflect.DeepEqual(result, replay) || writerCount(t, f.in, "blocks") != 1 {
		t.Fatal("Markdown result or created items changed on replay")
	}
	if parses.Load() != 1 {
		t.Fatal("receipt replay parsed Markdown again")
	}
}

func TestEditMarkdownPreparedUpdateDestination(t *testing.T) {
	f := newWriterFixture(t)
	var ops []Operation
	for i := range 5 {
		place := Placement{Page: editTarget(f.page)}
		if i > 0 {
			place.Parent = &Target{Tmp: fmt.Sprintf("parent%d", i-1)}
		}
		ops = append(ops, CreateBlockOp{CreateFields: CreateFields{Ref: fmt.Sprintf("parent%d", i)}, Place: place, Content: Content{Kind: Bullet, Text: RichText{}}})
	}
	for _, parent := range []*Target{nil, {Tmp: "parent4"}} {
		ops = append(ops, MarkdownToBlocksOp{Place: Placement{Page: editTarget(f.page), Parent: parent}, Markdown: "- first\n  - second"})
	}
	result, err := f.in.Update(t.Context(), Update{Slug: "notes", OpID: "markdown-placements", Ops: ops}, 0)
	if err != nil {
		t.Fatal(err)
	}
	var conversionWarnings []WriteWarning
	for _, warning := range result.Warnings {
		if warning.Code != "revision_pending" {
			conversionWarnings = append(conversionWarnings, warning)
		}
	}
	if result.Applied != 7 || len(conversionWarnings) != 1 || conversionWarnings[0].Code != "nesting_flattened" || conversionWarnings[0].Line != 2 {
		t.Fatalf("result=%+v", result)
	}
	if err := f.in.ReadTx(t.Context(), func(tx *sql.Tx, _ Sequence) error {
		first, err := loadRecord(t.Context(), tx, result.Refs["$md1"].Ref.ID)
		if err != nil {
			return err
		}
		second, err := loadRecord(t.Context(), tx, result.Refs["$md2"].Ref.ID)
		if err != nil {
			return err
		}
		if !sameParent(second.Item.Data.(Block).Parent, &first.Item.Ref.ID) {
			t.Error("root fragment lost its list nesting")
		}
		parentID := result.Refs["parent4"].Ref.ID
		for _, name := range []string{"$md3", "$md4"} {
			block, err := loadRecord(t.Context(), tx, result.Refs[name].Ref.ID)
			if err != nil {
				return err
			}
			if !sameParent(block.Item.Data.(Block).Parent, &parentID) {
				t.Errorf("%s escaped its current destination", name)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func runEditMarkdown(t *testing.T, f *undoTestStore, browser bool, ops []Operation, fn func(*edit) error) (*edit, error) {
	t.Helper()
	f.seq++
	var e *edit
	err := f.s.transaction(t.Context(), func(tx *sql.Tx) error {
		e = &edit{ctx: t.Context(), tx: tx, seq: f.seq, browser: browser, session: "a", refs: map[string]Ref{}}
		if err := e.reserveMarkdownNames(ops); err != nil {
			return err
		}
		return fn(e)
	})
	return e, err
}

func TestEditMarkdownCurrentDestinationDepth(t *testing.T) {
	t.Parallel()
	f := newUndoTestStore(t)
	page := f.record(vocabID(PageKind, 1)).Item.Ref
	var ancestor *ID
	var ancestorRef Ref
	for n := byte(1); n <= 4; n++ {
		ancestorRef = f.block("b", n, ancestor, Bullet)
		id := ancestorRef.ID
		ancestor = &id
	}
	destination := f.block("b", 5, nil, Toggle)
	e, err := runEditMarkdown(t, f, false, nil, func(e *edit) error {
		if err := e.apply(&MoveBlocksOp{Blocks: []Target{editTarget(destination)}, Place: Placement{Page: editTarget(page), Parent: &Target{Ref: &ancestorRef}}}); err != nil {
			return err
		}
		e.refs["destination"] = destination
		if err := e.markdownToBlocks(&MarkdownToBlocksOp{Place: Placement{Page: editTarget(page), Parent: &Target{Tmp: "destination"}}, Markdown: "- first\n  - second\n    - third"}); err != nil {
			return err
		}
		return e.validateStructure()
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(e.result.Warnings) != 2 {
		t.Fatalf("warnings=%+v", e.result.Warnings)
	}
	for _, warning := range e.result.Warnings {
		if warning.Code != "nesting_flattened" {
			t.Fatalf("warning=%+v", warning)
		}
	}
	for i, text := range []string{"first", "second", "third"} {
		ref := e.refs[fmt.Sprintf("$md%d", i+1)]
		block := f.record(ref.ID).Item.Data.(Block)
		if !sameParent(block.Parent, &destination.ID) || markdownPlain(block.Content.Text) != text {
			t.Fatalf("block=%+v want parent=%s text=%q", block, destination.ID, text)
		}
	}
}

func TestEditMarkdownAssets(t *testing.T) {
	t.Parallel()
	hash := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name    string
		path    string
		aliases []AssetInput
		known   bool
		want    string
	}{
		{name: "export alias", path: "assets/" + hash, known: true},
		{name: "bare hash", path: hash, known: true},
		{name: "named alias", path: "photo.png", aliases: []AssetInput{{Path: "photo.png", Asset: AssetTarget{Hash: hash}}}, known: true},
		{name: "missing asset", path: "assets/" + hash, want: "markdown"},
		{name: "unknown alias", path: "photo.png", known: true, want: "markdown"},
		{name: "external", path: "https://example.com/photo.png", known: true, want: "markdown"},
		{name: "unprepared", path: "photo.png", aliases: []AssetInput{{Path: "photo.png", Asset: AssetTarget{Tmp: "upload"}}}, want: "assets_unprepared"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newUndoTestStore(t)
			page := f.record(vocabID(PageKind, 1)).Item.Ref
			if tc.known {
				if _, err := f.s.db.ExecContext(t.Context(), `INSERT INTO assets(hash,mime,width,height,bytes,live_refs,deleted_refs,protected_until) VALUES(?,'image/png',1,1,1,0,0,0)`, hash); err != nil {
					t.Fatal(err)
				}
			}
			e, err := runEditMarkdown(t, f, false, nil, func(e *edit) error {
				return e.markdownToBlocks(&MarkdownToBlocksOp{Place: Placement{Page: editTarget(page)}, Markdown: "before ![image](" + tc.path + ") after", AssetRefs: tc.aliases})
			})
			if tc.want != "" {
				var failure *editFailure
				if !errors.As(err, &failure) || failure.Reason != tc.want || !strings.Contains(failure.Detail, tc.path) {
					t.Fatalf("error=%v detail=%+v", err, failure)
				}
				var count int
				if err := f.s.db.QueryRowContext(t.Context(), `SELECT count(*) FROM blocks`).Scan(&count); err != nil || count != 0 {
					t.Fatalf("failed conversion left %d blocks: %v", count, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			image := f.record(e.refs["$md2"].ID).Item.Data.(Block).Content
			if len(e.refs) != 3 || image.Kind != Image || image.Asset != hash {
				t.Fatalf("refs=%+v image=%+v", e.refs, image)
			}
		})
	}
}

func TestEditMarkdownCallWideNamesAndTable(t *testing.T) {
	t.Parallel()
	f := newUndoTestStore(t)
	page := f.record(vocabID(PageKind, 1)).Item.Ref
	reserved := &CreateBlockOp{CreateFields: CreateFields{Ref: "$md1"}}
	reservedTitle := &CreateBlockOp{CreateFields: CreateFields{Ref: "$md3.title"}}
	e, err := runEditMarkdown(t, f, false, []Operation{reserved, reservedTitle}, func(e *edit) error {
		first := &MarkdownToBlocksOp{Place: Placement{Page: editTarget(page)}, Markdown: "first"}
		if err := e.markdownToBlocks(first); err != nil {
			return err
		}
		firstRef := e.refs["$md2"]
		e.index = 3
		return e.markdownToBlocks(&MarkdownToBlocksOp{Place: Placement{Page: editTarget(page), After: &Target{Ref: &firstRef}}, Markdown: "| Name | Note |\n| --- | --- |\n| Alice | hello |"})
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Kind{"$md2": BlockKind, "$md4": DatabaseKind, "$md5": BlockKind, "$md4.title": PropertyKind, "$md4.view": ViewKind, "$md6": PropertyKind, "$md7": RowKind}
	if len(e.refs) != len(want) {
		t.Fatalf("refs=%+v", e.refs)
	}
	for name, kind := range want {
		if e.refs[name].ID.Kind() != kind {
			t.Fatalf("%s=%+v want kind=%s", name, e.refs[name], kind)
		}
	}
	for i, create := range e.result.MarkdownCreates {
		wantIndex := 3
		if i == 0 {
			wantIndex = 0
		}
		if create.Index != wantIndex || e.refs[create.Name].ID == "" {
			t.Fatalf("creation=%+v want index=%d", create, wantIndex)
		}
	}
	if len(e.result.MarkdownCreates) != len(want) {
		t.Fatalf("creations=%+v", e.result.MarkdownCreates)
	}
	database := f.record(e.refs["$md4"].ID).Item.Data.(Database)
	if database.Block != e.refs["$md5"].ID || !reflect.DeepEqual(database.PropertyOrder, []ID{e.refs["$md4.title"].ID, e.refs["$md6"].ID}) {
		t.Fatalf("database=%+v", database)
	}
	if view := f.record(e.refs["$md4.view"].ID).Item.Data.(View).Definition; view.Name != "Table" || !slices.Equal(view.Display.Visible, database.PropertyOrder) {
		t.Fatalf("view=%+v want every column", view)
	}
	var value string
	if err := f.s.db.QueryRowContext(t.Context(), `SELECT value FROM cells WHERE row_id=? AND property_id=?`, e.refs["$md7"].ID, e.refs["$md6"].ID).Scan(&value); err != nil || !strings.Contains(value, "hello") {
		t.Fatalf("cell=%s err=%v", value, err)
	}
}

func TestEditMarkdownBrowserProposedIDs(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"exact", "missing", "extra", "wrong kind", "duplicate id", "wrong name", "allocated"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			f := newUndoTestStore(t)
			page := f.record(vocabID(PageKind, 1)).Item.Ref
			proposed := []ProposedItem{
				{Ref: "$md1", ProposedID: vocabID(DatabaseKind, 40)},
				{Ref: "$md2", ProposedID: vocabID(BlockKind, 40)},
				{Ref: "$md1.title", ProposedID: vocabID(PropertyKind, 40)},
				{Ref: "$md1.view", ProposedID: vocabID(ViewKind, 40)},
				{Ref: "$md3", ProposedID: vocabID(PropertyKind, 41)},
				{Ref: "$md4", ProposedID: vocabID(RowKind, 40)},
			}
			switch tc {
			case "missing":
				proposed = proposed[:len(proposed)-1]
			case "extra":
				proposed = append(proposed, ProposedItem{Ref: "$md5", ProposedID: vocabID(BlockKind, 41)})
			case "wrong kind":
				proposed[4].ProposedID = vocabID(RowKind, 41)
			case "duplicate id":
				proposed[4].ProposedID = proposed[2].ProposedID
			case "wrong name":
				proposed[5].Ref = "$md99"
			case "allocated":
				if _, err := f.s.db.ExecContext(t.Context(), `INSERT INTO allocated_ids(id,kind) VALUES(?,'row')`, proposed[5].ProposedID); err != nil {
					t.Fatal(err)
				}
			}
			e, err := runEditMarkdown(t, f, true, nil, func(e *edit) error {
				if err := e.markdownToBlocks(&MarkdownToBlocksOp{Place: Placement{Page: editTarget(page)}, Markdown: "| Name | Note |\n| --- | --- |\n| Alice | hello |", ProposedIDs: proposed}); err != nil {
					return err
				}
				return e.validateStructure()
			})
			if tc != "exact" {
				if err == nil {
					t.Fatal("invalid proposals accepted")
				}
				var count int
				if err := f.s.db.QueryRowContext(t.Context(), `SELECT count(*) FROM items WHERE kind<>'page'`).Scan(&count); err != nil || count != 0 {
					t.Fatalf("partial table: count=%d err=%v", count, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range proposed {
				if e.refs[item.Ref].ID != item.ProposedID {
					t.Fatalf("%s=%+v want=%s", item.Ref, e.refs[item.Ref], item.ProposedID)
				}
				var inc string
				if err := f.s.db.QueryRowContext(t.Context(), `SELECT inc FROM created WHERE session='a' AND id=?`, item.ProposedID).Scan(&inc); err != nil || inc != sequenceString(f.seq) {
					t.Fatalf("created inc=%s err=%v", inc, err)
				}
			}
		})
	}
}

func TestEditMarkdownPastedTableShowsEveryColumn(t *testing.T) {
	t.Parallel()
	f := newUndoTestStore(t)
	database, view := vocabID(DatabaseKind, 40), vocabID(ViewKind, 40)
	name, note, due := vocabID(PropertyKind, 40), vocabID(PropertyKind, 41), vocabID(PropertyKind, 42)
	f.execute("a", &MarkdownToBlocksOp{Place: Placement{Page: editTarget(f.record(vocabID(PageKind, 1)).Item.Ref)},
		Markdown: "| Name | Note | Due |\n| --- | --- | --- |\n| Alice | hello | today |\n| Bob | bye | Friday |", ProposedIDs: []ProposedItem{
			{Ref: "$md1", ProposedID: database}, {Ref: "$md2", ProposedID: vocabID(BlockKind, 40)},
			{Ref: "$md1.title", ProposedID: name}, {Ref: "$md1.view", ProposedID: view},
			{Ref: "$md3", ProposedID: note}, {Ref: "$md4", ProposedID: due},
			{Ref: "$md5", ProposedID: vocabID(RowKind, 40)}, {Ref: "$md6", ProposedID: vocabID(RowKind, 41)},
		}})
	shown := func() {
		t.Helper()
		if !f.record(vocabID(RowKind, 40)).Alive || !f.record(vocabID(RowKind, 41)).Alive {
			t.Fatal("a row is missing")
		}
		if record := f.record(view); !record.Alive || !slices.Equal(record.Item.Data.(View).Definition.Display.Visible, []ID{name, note, due}) {
			t.Fatalf("view=%+v", record)
		}
	}
	shown()
	if summary := f.undo("a", false); summary.Skipped != 0 || f.record(database).Alive || f.record(view).Alive || f.record(vocabID(RowKind, 40)).Alive {
		t.Fatalf("undo left the table: applied=%d skipped=%d", summary.Applied, summary.Skipped)
	}
	if summary := f.undo("a", true); summary.Skipped != 0 {
		t.Fatalf("redo: applied=%d skipped=%d", summary.Applied, summary.Skipped)
	}
	shown()
}

func TestEditMarkdownPasteIsUndoneWholeOrNotAtAll(t *testing.T) {
	t.Parallel()
	database, row := vocabID(DatabaseKind, 40), vocabID(RowKind, 40)
	for name, edited := range map[string]bool{"untouched": false, "row edited by another person": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newUndoTestStore(t)
			item := vocabID(BlockKind, 41)
			f.execute("a", &MarkdownToBlocksOp{Place: Placement{Page: editTarget(f.record(vocabID(PageKind, 1)).Item.Ref)},
				Markdown: "- item\n\n  | Name |\n  | --- |\n  | Alice |", ProposedIDs: []ProposedItem{
					{Ref: "$md1", ProposedID: item}, {Ref: "$md2", ProposedID: database}, {Ref: "$md3", ProposedID: vocabID(BlockKind, 40)},
					{Ref: "$md2.title", ProposedID: vocabID(PropertyKind, 40)}, {Ref: "$md2.view", ProposedID: vocabID(ViewKind, 40)},
					{Ref: "$md4", ProposedID: row},
				}})
			if edited {
				text := "Bob"
				f.execute("b", &SetCellOp{Row: editTarget(f.record(row).Item.Ref), Cell: CellInput{Property: editTarget(f.record(vocabID(PropertyKind, 40)).Item.Ref), Value: CellInputValue{Text: &text}}})
			}
			summary := f.undo("a", false)
			for _, id := range []ID{item, database, row} {
				if f.record(id).Alive != edited {
					t.Errorf("%s alive=%v", id, !edited)
				}
			}
			if edited && summary.LaterEdits != 1 || !edited && summary.Skipped != 0 {
				t.Fatalf("summary=%+v", summary)
			}
		})
	}
}

func TestEditMarkdownBrowserCallWideNames(t *testing.T) {
	t.Parallel()
	f := newUndoTestStore(t)
	page := f.record(vocabID(PageKind, 1)).Item.Ref
	firstID, secondID := vocabID(BlockKind, 40), vocabID(BlockKind, 41)
	e, err := runEditMarkdown(t, f, true, nil, func(e *edit) error {
		if err := e.markdownToBlocks(&MarkdownToBlocksOp{Place: Placement{Page: editTarget(page)}, Markdown: "first", ProposedIDs: []ProposedItem{{Ref: "$md1", ProposedID: firstID}}}); err != nil {
			return err
		}
		e.index++
		return e.markdownToBlocks(&MarkdownToBlocksOp{Place: Placement{Page: editTarget(page), After: &Target{Tmp: "$md1"}}, Markdown: "second", ProposedIDs: []ProposedItem{{Ref: "$md2", ProposedID: secondID}}})
	})
	if err != nil {
		t.Fatal(err)
	}
	if e.refs["$md1"].ID != firstID || e.refs["$md2"].ID != secondID || len(e.result.MarkdownCreates) != 2 || e.result.MarkdownCreates[1].Index != 1 {
		t.Fatalf("refs=%+v creates=%+v", e.refs, e.result.MarkdownCreates)
	}
}

func TestEditMarkdownInvalidDestinations(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"too deep", "stale parent", "leaf parent", "wrong page", "wrong anchor"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			f := newUndoTestStore(t)
			page := f.record(vocabID(PageKind, 1)).Item.Ref
			parent := f.block("b", 1, nil, Bullet)
			place := Placement{Page: editTarget(page), Parent: &Target{Ref: &parent}}
			switch tc {
			case "too deep":
				for n := byte(2); n <= MaxBlockDepth; n++ {
					parent = f.block("b", n, &parent.ID, Bullet)
				}
			case "stale parent":
				parent.Inc++
			case "leaf parent":
				parent = f.block("b", 2, nil, Paragraph)
			case "wrong page":
				place.Page = editTarget(f.record(vocabID(PageKind, 2)).Item.Ref)
			case "wrong anchor":
				anchor := f.block("b", 2, nil, Paragraph)
				place.Before = &Target{Ref: &anchor}
			}
			before := f.record(page.ID).Item.Ver
			e, err := runEditMarkdown(t, f, false, nil, func(e *edit) error {
				return e.markdownToBlocks(&MarkdownToBlocksOp{Place: place, Markdown: "new"})
			})
			var failure *editFailure
			if !errors.As(err, &failure) || len(e.refs) != 0 || f.record(page.ID).Item.Ver != before {
				t.Fatalf("error=%v refs=%+v", err, e.refs)
			}
		})
	}
}

func TestEditMarkdownResolvedPlacementDoesNotCaptureParserNames(t *testing.T) {
	t.Parallel()
	f := newUndoTestStore(t)
	page := f.record(vocabID(PageKind, 1)).Item.Ref
	parent := f.block("b", 1, nil, Bullet)
	anchor := f.block("b", 2, &parent.ID, Paragraph)
	e, err := runEditMarkdown(t, f, false, nil, func(e *edit) error {
		e.refs["$md1"] = parent
		e.refs["$md2"] = anchor
		return e.markdownToBlocks(&MarkdownToBlocksOp{Place: Placement{Page: editTarget(page), Parent: &Target{Tmp: "$md1"}, Before: &Target{Tmp: "$md2"}}, Markdown: "- inserted\n  - nested"})
	})
	if err != nil {
		t.Fatal(err)
	}
	inserted := f.record(e.refs["$md3"].ID).Item.Data.(Block)
	nested := f.record(e.refs["$md4"].ID).Item.Data.(Block)
	if !sameParent(inserted.Parent, &parent.ID) || !sameParent(nested.Parent, idPointer(e.refs["$md3"].ID)) || inserted.Position >= f.record(anchor.ID).Item.Data.(Block).Position {
		t.Fatalf("inserted=%+v nested=%+v", inserted, nested)
	}
}

// allStacks returns the stacks of every goroutine.
func allStacks() []byte {
	stacks := make([]byte, 1<<16)
	n := runtime.Stack(stacks, true)
	for n == len(stacks) {
		stacks = make([]byte, 2*len(stacks))
		n = runtime.Stack(stacks, true)
	}
	return stacks[:n]
}

// parkedIn reports whether a goroutine whose stack holds frame waits with
// reason, as runtime.Stack prints it, for example "select".
func parkedIn(reason, frame string) bool {
	for g := range strings.SplitSeq(string(allStacks()), "\n\n") {
		header, _, _ := strings.Cut(g, "\n")
		if strings.Contains(header, "["+reason) && strings.Contains(g, frame) {
			return true
		}
	}
	return false
}

// pasteOp is the operation a browser sends for one paragraph of pasted
// Markdown. ref is the name of the block it creates, which counts on through
// the operations of one action, and id numbers the block it proposes, so
// that two pastes of one test do not propose the same block.
func pasteOp(page Ref, markdown, ref string, id byte) Operation {
	return MarkdownToBlocksOp{Place: Placement{Page: editTarget(page)}, Markdown: markdown, ProposedIDs: []ProposedItem{{Ref: ref, ProposedID: vocabID(BlockKind, id)}}}
}

// browserPaste is the action a browser sends for pasted Markdown.
func browserPaste(page Ref, markdown string, id byte) Action {
	return Action{N: 1, ActionID: "paste", Ops: []Operation{pasteOp(page, markdown, "$md1", id)}}
}

// pastedText returns the text of the block that a paste proposed as id.
func pastedText(t *testing.T, in *Instance, id byte) string {
	t.Helper()
	var text string
	if err := in.ReadTx(t.Context(), func(tx *sql.Tx, _ Sequence) error {
		r, err := loadRecord(t.Context(), tx, vocabID(BlockKind, id))
		if err == nil {
			text = markdownPlain(r.Item.Data.(Block).Content.Text)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return text
}

func TestBrowserMarkdownPreparationDoesNotHoldWriter(t *testing.T) {
	// watchdog ends the test when the other session's action cannot commit. It
	// is a deadline for that failure, never the way the test waits for an
	// action that works.
	const watchdog = 30 * time.Second
	f := newWriterFixture(t)
	other, err := f.in.NewSession(t.Context(), "other", "Other", true)
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var parses atomic.Int32
	f.in.hook = func(stage string, _ *sql.Tx) {
		if stage == "markdown_parse" && parses.Add(1) == 1 {
			close(entered)
			<-release
		}
	}
	released := false
	unblock := func() {
		if !released {
			released = true
			close(release)
		}
	}
	defer unblock()
	type outcome struct {
		ack Ack
		err error
	}
	submit := func(session Session, a Action) chan outcome {
		done := make(chan outcome, 1)
		go func() {
			ack, err := f.in.SubmitAction(t.Context(), session.Token, 1, a)
			done <- outcome{ack, err}
		}()
		return done
	}
	pasted := submit(f.session, browserPaste(f.page, "pasted", 40))
	// The paste either reaches the parse hook before the writer admits it, or
	// it finishes, so no timer is needed.
	select {
	case <-entered:
	case got := <-pasted:
		t.Fatalf("the paste finished before its Markdown was prepared outside the writer: ack=%+v err=%v", got.ack, got.err)
	}
	// The hook holds the paste's preparation until unblock, so the other
	// session's action commits first only if the preparation is outside the
	// writer.
	var edited outcome
	select {
	case edited = <-submit(other, writerAction(f.page, "Other edit")):
	case <-time.After(watchdog):
		// Read the stacks before the release frees whatever held the action.
		stacks := allStacks()
		unblock()
		t.Fatalf("another session's action did not commit within %s while a paste's Markdown preparation was held at its hook; goroutines:\n%s", watchdog, stacks)
	}
	if edited.err != nil || edited.ack.Summary.Applied != 1 {
		t.Fatalf("other session's action: ack=%+v err=%v", edited.ack, edited.err)
	}
	if got := writerTitle(t, f.in, f.page); got != "Other edit" {
		t.Fatalf("title=%q while the paste was held", got)
	}
	if n := writerCount(t, f.in, "blocks"); n != 0 {
		t.Fatalf("blocks=%d before the paste was released", n)
	}
	unblock()
	if got := <-pasted; got.err != nil || got.ack.Summary.Applied != 1 {
		t.Fatalf("paste: ack=%+v err=%v", got.ack, got.err)
	}
	if n := writerCount(t, f.in, "blocks"); n != 1 {
		t.Fatalf("blocks=%d after the paste", n)
	}
}

// TestBrowserMarkdownUsesItsPreparation pins that the writer applies what was
// prepared for an action and does not parse the source again: a preparation
// that carries an error refuses an operation whose source parses. The entry
// comes from the preparation itself, so the writer finds it only under the key
// the preparation stores it under.
func TestBrowserMarkdownUsesItsPreparation(t *testing.T) {
	f := newWriterFixture(t)
	raw, err := EncodeAction(browserPaste(f.page, "pasted", 40))
	if err != nil {
		t.Fatal(err)
	}
	a, err := DecodeAction(raw)
	if err != nil {
		t.Fatal(err)
	}
	prepared := f.in.prepareOpsMarkdown(a.Ops)
	if len(prepared) != 1 {
		t.Fatalf("%d prepared entries for the one text of the paste", len(prepared))
	}
	for source := range prepared {
		prepared[source] = markdownPreparation{err: errors.New("prepared")}
	}
	r := &actionRequest{page: schemaVersion, session: contentHash([]byte(f.session.Token)), n: 1, action: a, hash: contentHash(raw), prepared: prepared}
	if err := f.in.execute(t.Context(), &writerWork{action: r}); err != nil {
		t.Fatal(err)
	}
	if r.ack.Summary.Applied != 0 || len(r.ack.Results) != 1 || r.ack.Results[0].Status != "refused" || r.ack.Results[0].Reason != "markdown" {
		t.Fatalf("ack=%+v, want the operation refused for its prepared error", r.ack)
	}
	if n := writerCount(t, f.in, "blocks"); n != 0 {
		t.Fatalf("blocks=%d after a refused paste", n)
	}
}

// TestBrowserMarkdownPreparesEveryOperation pins that the Markdown of every
// operation of a browser action is parsed before the writer admits the
// action, wherever the operation is in the action: the first operation here
// has no Markdown. The parse hook runs only in that preparation, so it runs
// once for each source text.
func TestBrowserMarkdownPreparesEveryOperation(t *testing.T) {
	f := newWriterFixture(t)
	var parses atomic.Int32
	f.in.hook = func(stage string, _ *sql.Tx) {
		if stage == "markdown_parse" {
			parses.Add(1)
		}
	}
	a := Action{N: 1, ActionID: "paste", Ops: []Operation{
		SetPageTitleOp{Page: editTarget(f.page), Title: "Pasted"},
		pasteOp(f.page, "first", "$md1", 40),
		pasteOp(f.page, "second", "$md2", 41),
	}}
	ack, err := f.in.SubmitAction(t.Context(), f.session.Token, 1, a)
	if err != nil || ack.Summary.Applied != 3 {
		t.Fatalf("a title and a paste of two texts: ack=%+v err=%v", ack, err)
	}
	if n := parses.Load(); n != 2 {
		t.Fatalf("%d of the action's two texts were prepared before the writer", n)
	}
	if n := writerCount(t, f.in, "blocks"); n != 2 {
		t.Fatalf("blocks=%d after a paste of two texts", n)
	}
	// Each operation applies the document of its own text. A preparation that
	// hands one parsed document to both leaves two blocks too.
	for _, pasted := range []struct {
		id   byte
		text string
	}{{40, "first"}, {41, "second"}} {
		if got := pastedText(t, f.in, pasted.id); got != pasted.text {
			t.Fatalf("the paste of %q applied %q", pasted.text, got)
		}
	}
}

// TestBrowserMarkdownActionsTakeTurns pins the bound on parsed Markdown. A
// parsed document is many times the size of its source, so a notebook keeps
// at most one of a browser action alive: a second action with Markdown does
// not start its parse while the first is between the start of its parse and
// the writer's answer. The hook holds the first paste at its parse and again
// in the writer, before its commit. At both points the second paste must be
// parked at the turn, which the test reads from the goroutine stacks.
func TestBrowserMarkdownActionsTakeTurns(t *testing.T) {
	f := newWriterFixture(t)
	other, err := f.in.NewSession(t.Context(), "other", "Other", true)
	if err != nil {
		t.Fatal(err)
	}
	firstParse, firstCommit, secondParse := make(chan struct{}), make(chan struct{}), make(chan struct{})
	releaseParse, releaseCommit := make(chan struct{}), make(chan struct{})
	var parses, commits atomic.Int32
	f.in.hook = func(stage string, _ *sql.Tx) {
		switch stage {
		case "markdown_parse":
			switch parses.Add(1) {
			case 1:
				close(firstParse)
				<-releaseParse
			case 2:
				close(secondParse)
			}
		case "commit":
			if commits.Add(1) == 1 {
				close(firstCommit)
				<-releaseCommit
			}
		}
	}
	var unblockParse, unblockCommit sync.Once
	letParse := func() { unblockParse.Do(func() { close(releaseParse) }) }
	letCommit := func() { unblockCommit.Do(func() { close(releaseCommit) }) }
	defer letCommit()
	defer letParse()
	type outcome struct {
		ack Ack
		err error
	}
	submit := func(session Session, a Action) chan outcome {
		done := make(chan outcome, 1)
		go func() {
			ack, err := f.in.SubmitAction(t.Context(), session.Token, 1, a)
			done <- outcome{ack, err}
		}()
		return done
	}
	first := submit(f.session, browserPaste(f.page, "first", 40))
	select {
	case <-firstParse:
	case <-firstCommit:
		t.Fatal("the writer reached the commit of the first paste before its Markdown was prepared")
	case got := <-first:
		t.Fatalf("the first paste finished before its Markdown was prepared: ack=%+v err=%v", got.ack, got.err)
	}
	second := submit(other, browserPaste(f.page, "second", 41))
	// waitsForTurn returns when the second paste is parked at the turn. It
	// fails the test when that paste starts its parse or finishes instead.
	deadline := livePatience(t)
	waitsForTurn := func(when string) {
		t.Helper()
		for !parkedIn("select", "(*Instance).takeMarkdownTurn") {
			select {
			case <-secondParse:
				t.Fatalf("the second paste started its parse %s", when)
			case got := <-second:
				t.Fatalf("the second paste finished %s: ack=%+v err=%v", when, got.ack, got.err)
			default:
			}
			if time.Now().After(deadline) {
				stacks := allStacks()
				letParse()
				letCommit()
				t.Fatalf("the second paste neither waits for its turn nor parses %s; goroutines:\n%s", when, stacks)
			}
			time.Sleep(time.Millisecond)
		}
	}
	waitsForTurn("while the first paste was at its parse")
	letParse()
	select {
	case <-firstCommit:
	case got := <-first:
		t.Fatalf("the first paste finished before the writer reached its commit: ack=%+v err=%v", got.ack, got.err)
	}
	waitsForTurn("while the first paste was in the writer")
	letCommit()
	// finished returns the outcome of a paste. Its timer is the deadline of a
	// paste that never finishes, as one does behind a turn that was not given
	// back.
	finished := func(which string, done chan outcome) outcome {
		t.Helper()
		var got outcome
		select {
		case got = <-done:
		case <-time.After(time.Until(deadline)):
			t.Fatalf("the %s paste did not finish; goroutines:\n%s", which, allStacks())
		}
		return got
	}
	if got := finished("first", first); got.err != nil || got.ack.Summary.Applied != 1 {
		t.Fatalf("first paste: ack=%+v err=%v", got.ack, got.err)
	}
	if got := finished("second", second); got.err != nil || got.ack.Summary.Applied != 1 {
		t.Fatalf("second paste: ack=%+v err=%v", got.ack, got.err)
	}
	select {
	case <-secondParse:
	default:
		t.Fatal("the second paste finished and its Markdown was never prepared before the writer")
	}
	if n := writerCount(t, f.in, "blocks"); n != 2 {
		t.Fatalf("blocks=%d after two pastes", n)
	}
}

// TestBrowserMarkdownTurnComesBackAfterARefusal pins that an action gives the
// turn back when the writer refuses it, as it does when the writer applies it.
// A turn that a refused paste kept would hold every later paste of the
// notebook at the turn. The writer refuses in two ways: the whole action with
// an error, and one operation in an answer that has no error. The parse hook
// shows that the refused paste had the turn, so that its refusal is one that
// comes after the take.
func TestBrowserMarkdownTurnComesBackAfterARefusal(t *testing.T) {
	for _, tc := range []struct {
		name string
		// n is the number the refused paste is sent with. A new session's next
		// action is number 1.
		n        uint64
		markdown string
		want     func(t *testing.T, ack Ack, err error)
	}{
		{"the writer refuses the action", 5, "refused", func(t *testing.T, _ Ack, err error) {
			writerReason(t, err, "action_gap", false)
		}},
		// The image names an asset that the notebook does not have.
		{"the writer refuses the operation", 1, "![image](assets/" + strings.Repeat("a", 64) + ")", func(t *testing.T, ack Ack, err error) {
			if err != nil || ack.Summary.Applied != 0 || len(ack.Results) != 1 || ack.Results[0].Status != "refused" {
				t.Fatalf("ack=%+v err=%v, want the operation refused in an answer with no error", ack, err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWriterFixture(t)
			other, err := f.in.NewSession(t.Context(), "other", "Other", true)
			if err != nil {
				t.Fatal(err)
			}
			var underTurn atomic.Int32
			f.in.hook = func(stage string, _ *sql.Tx) {
				if stage == "markdown_parse" && len(f.in.mdTurn) == 1 {
					underTurn.Add(1)
				}
			}
			refused := browserPaste(f.page, tc.markdown, 40)
			refused.N = Sequence(tc.n)
			ack, err := f.in.SubmitAction(t.Context(), f.session.Token, tc.n, refused)
			tc.want(t, ack, err)
			if n := underTurn.Load(); n != 1 {
				t.Fatalf("%d parses under the turn, want that of the refused paste", n)
			}
			if len(f.in.mdTurn) != 0 {
				t.Fatal("the refused paste kept the turn")
			}
			// The context is the deadline of a paste that waits for a turn that
			// does not come back. A paste of a working notebook applies at once.
			ctx, cancel := context.WithDeadline(t.Context(), livePatience(t))
			defer cancel()
			ack, err = f.in.SubmitAction(ctx, other.Token, 1, browserPaste(f.page, "applied", 41))
			if err != nil || ack.Summary.Applied != 1 {
				t.Fatalf("the paste after the refused one: ack=%+v err=%v", ack, err)
			}
			if got := pastedText(t, f.in, 41); got != "applied" {
				t.Fatalf("the paste after the refused one applied %q", got)
			}
			if n := writerCount(t, f.in, "blocks"); n != 1 {
				t.Fatalf("blocks=%d after a refused paste and one that applied", n)
			}
		})
	}
}

// TestBrowserMarkdownTurnWaitEnds pins the two ways a browser action leaves
// the wait for its turn without the turn: its own context ends, or the
// notebook stops. The first paste is held at its parse, so the second paste
// can only wait at the turn. A wait that ended gives no turn back: the first
// paste still holds its own, and it finishes when its parse is released.
func TestBrowserMarkdownTurnWaitEnds(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(cancel context.CancelFunc, in *Instance)
		want func(t *testing.T, err error)
	}{
		{"its context ends", func(cancel context.CancelFunc, _ *Instance) { cancel() }, func(t *testing.T, err error) {
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("err=%v, want the error of the context that ended", err)
			}
		}},
		// Stop waits for the writer, so it runs beside the test: a parse that
		// a wrong implementation holds in the writer must not block the test.
		{"the notebook stops", func(_ context.CancelFunc, in *Instance) { go in.Stop() }, func(t *testing.T, err error) {
			writerReason(t, err, "stopped", true)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWriterFixture(t)
			other, err := f.in.NewSession(t.Context(), "other", "Other", true)
			if err != nil {
				t.Fatal(err)
			}
			firstParse, releaseParse := make(chan struct{}), make(chan struct{})
			var parses atomic.Int32
			f.in.hook = func(stage string, _ *sql.Tx) {
				if stage == "markdown_parse" && parses.Add(1) == 1 {
					close(firstParse)
					<-releaseParse
				}
			}
			var unblockParse sync.Once
			letParse := func() { unblockParse.Do(func() { close(releaseParse) }) }
			defer letParse()
			first := make(chan error, 1)
			go func() {
				_, err := f.in.SubmitAction(t.Context(), f.session.Token, 1, browserPaste(f.page, "first", 40))
				first <- err
			}()
			select {
			case <-firstParse:
			case err := <-first:
				t.Fatalf("the first paste finished before its Markdown was prepared: %v", err)
			}
			// The second paste has a context of its own, so only the test ends it.
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			second := make(chan error, 1)
			go func() {
				_, err := f.in.SubmitAction(ctx, other.Token, 1, browserPaste(f.page, "second", 41))
				second <- err
			}()
			deadline := livePatience(t)
			for !parkedIn("select", "(*Instance).takeMarkdownTurn") {
				select {
				case err := <-second:
					t.Fatalf("the second paste finished while the first paste was at its parse: %v", err)
				default:
				}
				if time.Now().After(deadline) {
					t.Fatalf("the second paste does not wait for its turn; goroutines:\n%s", allStacks())
				}
				time.Sleep(time.Millisecond)
			}
			tc.end(cancel, f.in)
			// The wait of a working notebook ends at once. The timer is the
			// deadline of the failure.
			select {
			case err := <-second:
				tc.want(t, err)
			case <-time.After(time.Until(deadline)):
				t.Fatalf("the second paste still waits for its turn; goroutines:\n%s", allStacks())
			}
			if n := parses.Load(); n != 1 {
				t.Fatalf("%d parses, want only that of the first paste", n)
			}
			if len(f.in.mdTurn) != 1 {
				t.Fatal("the wait that ended gave back the turn of the first paste")
			}
			// The timer is the deadline of a first paste that never finishes, as
			// one does that waits to give back a turn that is gone.
			letParse()
			select {
			case <-first:
			case <-time.After(time.Until(deadline)):
				t.Fatalf("the first paste did not finish after its parse was released; goroutines:\n%s", allStacks())
			}
		})
	}
}
