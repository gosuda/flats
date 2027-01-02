package notebook

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/wsconn"
)

// liveTab keeps what a browser tab keeps: the items that it got in snapshots
// and deltas.
type liveTab struct {
	t          *testing.T
	in         *Instance
	ws         *wsconn.Conn
	public     bool
	generation int
	seq        Sequence
	watched    []liveScope
	complete   map[liveScope]bool // held to the end, and nothing says that it is stale
	captured   map[liveScope]Sequence
	dropped    liveScope // the last one that came for an older watch
	items      map[ID]map[string]any
	deltas     map[ID]Sequence // the last one that changed or deleted an item
	parts      map[string]map[int]string
	stale      []liveScope // named by the last delta
	changed    []ID        // by the last delta
}

func newLiveTab(t *testing.T, f writerFixture, access string) *liveTab {
	t.Helper()
	ws, _ := liveDial(t, f.in, access, nil)
	tab := &liveTab{t: t, in: f.in, ws: ws, public: access == "public", generation: 1, complete: map[liveScope]bool{}, captured: map[liveScope]Sequence{}, items: map[ID]map[string]any{}, deltas: map[ID]Sequence{}, parts: map[string]map[int]string{}}
	hello := map[string]any{"type": "hello", "version": schemaVersion, "pending": map[string]any{"count": 0}}
	if !tab.public {
		hello["session"] = f.session.Token
	}
	liveSend(t, ws, hello)
	liveUntil(t, ws, "welcome")
	tab.watched = []liveScope{{Kind: "tree"}}
	tab.settle()
	return tab
}

func liveItemID(t *testing.T, item map[string]any) ID {
	t.Helper()
	id := item["id"]
	if ref, ok := item["ref"].(map[string]any); ok {
		id = ref["id"]
	}
	text, ok := id.(string)
	if !ok {
		t.Fatalf("an item without an id: %v", item)
	}
	return ID(text)
}

// holder is the page or row of a block, and the database of a row.
func liveItemHolder(item map[string]any) ID {
	for _, name := range []string{"page", "database"} {
		if id, ok := item[name].(string); ok {
			return ID(id)
		}
	}
	return ""
}

// install puts one window of a snapshot in the place of what the tab has of its
// scope. A delta that came before a snapshot from an earlier time is newer, and
// what it changed or deleted stays as it is.
func (tab *liveTab) install(scope liveScope, seq Sequence, first bool, items []map[string]any) {
	if first {
		maps.DeleteFunc(tab.items, func(id ID, item map[string]any) bool {
			inside := (id.Kind() == BlockKind || id.Kind() == RowKind) && liveItemHolder(item) == scope.ID || id == scope.ID
			return inside && tab.deltas[id] <= seq
		})
	}
	for _, item := range items {
		if id := liveItemID(tab.t, item); tab.deltas[id] <= seq {
			tab.items[id] = item
		}
	}
}

// receive handles one frame, and returns its type.
func (tab *liveTab) receive() string {
	tab.t.Helper()
	frame := liveReceive(tab.t, tab.ws)
	kind := liveType(frame)
	var head struct {
		Generation int       `json:"generation"`
		Seq        Sequence  `json:"seq"`
		Scope      liveScope `json:"scope"`
		Window     *int      `json:"window"`
		Final      bool      `json:"final_window"`
		Part       int       `json:"part"`
		Parts      int       `json:"parts"`
		Data       string    `json:"data"`
	}
	raw := mustLiveEnvelope(kind, frame)
	if kind == "snapshot" || kind == "delta_part" || kind == "delta" || kind == "resync" {
		if err := json.Unmarshal(raw, &head); err != nil {
			tab.t.Fatalf("%s: %v", raw, err)
		}
	}
	// assemble returns the whole text when the last part is there.
	assemble := func(key string) string {
		if tab.parts[key] == nil {
			tab.parts[key] = map[int]string{}
		}
		tab.parts[key][head.Part] = head.Data
		if len(tab.parts[key]) < head.Parts {
			return ""
		}
		var text strings.Builder
		for i := range head.Parts {
			text.WriteString(tab.parts[key][i])
		}
		delete(tab.parts, key)
		return text.String()
	}
	switch kind {
	case "snapshot":
		if head.Generation != tab.generation {
			tab.dropped = head.Scope
			return kind
		}
		window := 0
		if head.Window != nil {
			window = *head.Window
		}
		text := assemble(fmt.Sprint(head.Scope, head.Seq, window))
		if text == "" {
			return kind
		}
		var data struct{ Items []map[string]any }
		if err := json.Unmarshal([]byte(text), &data); err != nil {
			tab.t.Fatal(err)
		}
		tab.install(head.Scope, head.Seq, window == 0, data.Items)
		tab.complete[head.Scope] = head.Window == nil || head.Final
		tab.captured[head.Scope] = head.Seq
		tab.seq = max(tab.seq, head.Seq)
	case "delta":
		tab.apply(raw)
	case "delta_part":
		if text := assemble(fmt.Sprint("delta", head.Seq)); text != "" {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal([]byte(text), &fields); err != nil {
				tab.t.Fatal(err)
			}
			fields["seq"] = frame["seq"]
			tab.apply(mustLiveEnvelope("delta", fields))
		}
	case "resync":
		tab.generation = head.Generation
		clear(tab.complete)
	case "fatal", "reject":
		tab.t.Fatalf("the connection ended: %s", raw)
	}
	return kind
}

func (tab *liveTab) apply(raw []byte) {
	tab.t.Helper()
	if tab.public && !publicDeltaClean(raw) {
		tab.t.Fatalf("private data: %s", raw)
	}
	var delta struct {
		Seq     Sequence         `json:"seq"`
		Changes []map[string]any `json:"changes"`
		Tree    []map[string]any `json:"tree"`
		Scopes  []liveScope      `json:"scopes"`
	}
	if err := json.Unmarshal(raw, &delta); err != nil {
		tab.t.Fatal(err)
	}
	tab.stale, tab.changed = delta.Scopes, nil
	for _, change := range append(delta.Tree, delta.Changes...) {
		id := liveItemID(tab.t, change)
		tab.deltas[id] = delta.Seq
		if content, ok := change["content"].(map[string]any); ok && content["kind"] == string(InlineDatabase) {
			// A tab reads the page again when it starts to show a table.
			if page := liveItemHolder(change); tab.items[id] == nil || liveItemHolder(tab.items[id]) != page {
				delete(tab.complete, liveScope{Kind: "page", ID: page})
			}
		}
		if deleted, _ := change["deleted"].(bool); !deleted {
			tab.items[id] = change
		} else {
			delete(tab.items, id)
			if id.Kind() == RowKind {
				maps.DeleteFunc(tab.items, func(block ID, item map[string]any) bool {
					if liveItemHolder(item) != id {
						return false
					}
					tab.deltas[block] = delta.Seq
					return true
				})
			}
		}
		if id.Kind() != PageKind {
			tab.changed = append(tab.changed, id)
		}
	}
	for _, scope := range delta.Scopes {
		delete(tab.complete, scope)
	}
	tab.seq = delta.Seq
}

// settle reads until the tab has every watched scope.
func (tab *liveTab) settle() {
	tab.t.Helper()
	for slices.ContainsFunc(tab.watched, func(s liveScope) bool { return !tab.complete[s] }) {
		tab.receive()
	}
}

// held names the last capture of each scope that the tab got.
func (tab *liveTab) held(scopes ...liveScope) []liveHeld {
	held := make([]liveHeld, len(scopes))
	for i, scope := range scopes {
		held[i] = liveHeld{scope.Kind, scope.ID, max(tab.captured[scope], 1)}
	}
	return held
}

// lastScope is a row that no notebook has. A watch asks for it after all else,
// so when it comes, the host has sent the rest and has noted that.
var lastScope = liveScope{Kind: "row", ID: vocabID(RowKind, 177)}

// watch shows other things, and returns the scopes that the tab did not have.
func (tab *liveTab) watch(page, row ID, databases ...ID) []liveScope {
	tab.t.Helper()
	missing := tab.ask(page, row, databases...)
	for !tab.complete[lastScope] {
		tab.receive()
	}
	for _, scope := range tab.watched {
		if !tab.complete[scope] {
			tab.t.Fatalf("%v did not come", scope)
		}
	}
	return missing
}

// overtake is a watch whose answer comes after the tab has sent the next one,
// so the tab drops it.
func (tab *liveTab) overtake(page, row ID, databases ...ID) {
	tab.t.Helper()
	tab.ask(page, row, databases...)
	tab.generation++
	for tab.dropped = (liveScope{}); tab.dropped != lastScope; {
		tab.receive()
	}
}

// ask sends a watch. As a browser does, it names what the tab holds and nothing
// has marked stale, also if the tab did not watch it lately.
func (tab *liveTab) ask(page, row ID, databases ...ID) (missing []liveScope) {
	tab.t.Helper()
	tab.generation++
	tab.watched = []liveScope{{Kind: "tree"}}
	if page != "" {
		tab.watched = append(tab.watched, liveScope{Kind: "page", ID: page})
	}
	if row != "" {
		tab.watched = append(tab.watched, liveScope{Kind: "row", ID: row})
	}
	for _, id := range databases {
		tab.watched = append(tab.watched, liveScope{Kind: "database", ID: id})
	}
	have := []liveScope{}
	for _, scope := range tab.watched {
		if tab.complete[scope] {
			have = append(have, scope)
		} else {
			missing = append(missing, scope)
		}
	}
	if databases == nil {
		databases = []ID{}
	}
	delete(tab.complete, lastScope)
	frame := map[string]any{"type": "watch", "generation": tab.generation, "visible_databases": databases, "pending_scopes": []liveScope{lastScope}, "have": tab.held(have...)}
	if page != "" {
		frame["page"] = page
	}
	if row != "" {
		frame["row"] = row
	}
	liveSend(tab.t, tab.ws, frame)
	return missing
}

// until reads the deltas up to what the notebook has now.
func (tab *liveTab) until(seq Sequence) {
	tab.t.Helper()
	for tab.seq < seq {
		tab.receive()
	}
}

func (f writerFixture) sequence(t *testing.T) (seq Sequence) {
	t.Helper()
	if err := f.in.ReadTx(t.Context(), func(_ *sql.Tx, now Sequence) error { seq = now; return nil }); err != nil {
		t.Fatal(err)
	}
	return seq
}

// check compares everything that the tab holds of a scope with a new snapshot.
// Versions of a whole item are not compared: an edit of a text raises the one
// of its row, its database and its page, and the delta does not say that.
func (tab *liveTab) check(scope liveScope) error {
	selection, err := scope.selection(tab.public)
	if err != nil {
		return err
	}
	other := &liveTab{t: tab.t, in: tab.in, public: tab.public, items: map[ID]map[string]any{}, parts: map[string]map[int]string{}, complete: map[liveScope]bool{}}
	spill, err := tab.in.spills.Capture(tab.t.Context(), tab.in.ReadTx, selection, nil)
	if err != nil {
		return err
	}
	defer spill.Close()
	var text strings.Builder
	for i := range spill.parts {
		raw, _, err := spill.Part(i)
		if err != nil {
			return err
		}
		var part struct {
			Part  int    `json:"part"`
			Parts int    `json:"parts"`
			Data  string `json:"data"`
		}
		if err := json.Unmarshal(raw, &part); err != nil {
			return err
		}
		text.WriteString(part.Data)
		if part.Part+1 < part.Parts {
			continue
		}
		var data struct{ Items []map[string]any }
		if err := json.Unmarshal([]byte(text.String()), &data); err != nil {
			return err
		}
		text.Reset()
		for _, item := range data.Items {
			other.items[liveItemID(tab.t, item)] = item
		}
	}
	plain := func(item map[string]any) map[string]any {
		item = maps.Clone(item)
		delete(item, "ver")
		return item
	}
	for id, want := range other.items {
		if got, ok := tab.items[id]; !ok || !reflect.DeepEqual(plain(got), plain(want)) {
			return fmt.Errorf("%s: %s is\n%v, want\n%v", scope.Kind, id, got, want)
		}
	}
	for id, item := range tab.items {
		if (id.Kind() == BlockKind || id.Kind() == RowKind) && liveItemHolder(item) == scope.ID && other.items[id] == nil {
			return fmt.Errorf("%s %s: %s is gone", scope.Kind, scope.ID, id)
		}
	}
	return nil
}

// bodyFixture is a notebook with a table of three rows on its page, and one
// more page.
type bodyFixture struct {
	writerFixture
	other, database, title, table Ref
	rows                          []Ref
	n                             int
	acts                          int // of the first session
}

func newBodyFixture(t *testing.T) *bodyFixture {
	t.Helper()
	f := &bodyFixture{writerFixture: liveReadFixture(t)}
	ops := []Operation{
		&CreatePageOp{CreateFields: CreateFields{Ref: "other"}, Title: "Other"},
		&CreateDatabaseOp{CreateFields: CreateFields{Ref: "db"}, BlockRef: "table", Place: Placement{Page: editTarget(f.page)}, Title: "Things"},
	}
	for i := range 3 {
		ops = append(ops, &CreateRowOp{CreateFields: CreateFields{Ref: fmt.Sprint("row", i)}, Database: Target{Tmp: "db"}, Cells: []CellInput{{Property: Target{Tmp: "db.title"}, Value: CellInputValue{Text: new(fmt.Sprint("Row ", i))}}}})
	}
	refs := f.update(t, ops...)
	f.other, f.database, f.title, f.table = refs["other"], refs["db"], refs["db.title"], refs["table"]
	f.rows = []Ref{refs["row0"], refs["row1"], refs["row2"]}
	return f
}

// update applies an edit of an agent.
func (f *bodyFixture) update(t *testing.T, ops ...Operation) map[string]Ref {
	t.Helper()
	f.n++
	result := liveReadUpdate(t, f.writerFixture, fmt.Sprint("update", f.n), ops...)
	refs := map[string]Ref{}
	for name, ref := range result.Refs {
		refs[name] = ref.Ref
	}
	return refs
}

func scopeNames(scopes []liveScope) (names []string) {
	for _, scope := range scopes {
		names = append(names, scope.Kind+" "+string(scope.ID))
	}
	return names
}

func textIn(holder Ref, ref, text string) *CreateBlockOp {
	return &CreateBlockOp{CreateFields: CreateFields{Ref: ref}, Place: Placement{Page: editTarget(holder)}, Content: editText(Paragraph, text)}
}

// bodyText of a tab is the texts of the blocks of a holder, sorted.
func (tab *liveTab) bodyText(holder ID) (texts []string) {
	for id, item := range tab.items {
		if id.Kind() == BlockKind && liveItemHolder(item) == holder {
			content := item["content"].(map[string]any)
			text := ""
			for _, run := range content["text"].([]any) {
				text += run.(map[string]any)["text"].(string)
			}
			texts = append(texts, text)
		}
	}
	slices.Sort(texts)
	return texts
}

// A tab that sends an edit again after a lost connection gets the body before
// the answer. A body that went with its row is no part of the receipt.
func TestLiveResentBodyEditBringsTheRow(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	row := f.rows[0]
	ops := []Operation{}
	for i := range 50 {
		ops = append(ops, textIn(row, fmt.Sprint("text", i), fmt.Sprint("text ", i)))
	}
	block := f.update(t, ops...)["text0"]
	for _, tc := range []struct {
		name   string
		action Operation
		scope  liveScope
		units  int // for blocks
		holds  int
	}{
		{"change", &SetBlockOp{Block: editTarget(block), Content: editText(Paragraph, "sent again"), BaseV: new(Version)}, liveScope{Kind: "row", ID: row.ID}, 1, 50},
		{"delete", &DeleteRowsOp{Rows: []Target{editTarget(row)}}, liveScope{Kind: "database", ID: f.database.ID}, 0, 0},
	} {
		f.acts++
		action := Action{N: Sequence(f.acts), ActionID: tc.name, Ops: []Operation{tc.action}}
		undoBrowserSubmit(t, f.writerFixture, action)
		ws, _ := liveDial(t, f.in, "private", nil)
		tab := &liveTab{t: t, in: f.in, ws: ws, generation: 1, complete: map[liveScope]bool{}, captured: map[liveScope]Sequence{}, items: map[ID]map[string]any{}, deltas: map[ID]Sequence{}, parts: map[string]map[int]string{}}
		liveSend(t, ws, map[string]any{"type": "hello", "version": schemaVersion, "session": f.session.Token, "page": f.other.ID, "pending": map[string]any{"count": 1, "first_n": fmt.Sprint(f.acts)}})
		liveUntil(t, ws, "welcome")
		sendLiveAction(t, ws, action)
		for tab.receive() != "ack" {
		}
		for scope := range tab.complete {
			if scope.Kind != "tree" && scope.ID != f.other.ID && scope != tc.scope {
				t.Errorf("%s: the tab got %v", tc.name, scope)
			}
		}
		if !tab.complete[tc.scope] {
			t.Errorf("%s: the answer came before %v", tc.name, tc.scope)
		}
		texts := tab.bodyText(row.ID)
		if len(texts) != tc.holds || tc.holds > 0 && !slices.Contains(texts, "sent again") {
			t.Errorf("%s: the tab has %q", tc.name, texts)
		}
		if err := f.in.ReadTx(t.Context(), func(tx *sql.Tx, _ Sequence) error {
			var units int
			if err := tx.QueryRowContext(t.Context(), `SELECT count(*) FROM notebook_receipt_units WHERE n=? AND substr(item,1,2)='b_'`, sequenceString(action.N)).Scan(&units); err != nil {
				return err
			}
			if units != tc.units {
				return fmt.Errorf("the receipt names %d blocks, want %d", units, tc.units)
			}
			return nil
		}); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		ws.Close(1000, "")
		<-ws.Done()
	}
}

// The blocks of a row go to who watches the row. Others hear once that it
// changed, and get the row only when it gets its first text or loses its last.
func TestLiveBodyGoesToWhoWatchesTheRow(t *testing.T) {
	t.Parallel()
	for _, access := range []string{"private", "public"} {
		t.Run(access, func(t *testing.T) {
			t.Parallel()
			f := newBodyFixture(t)
			inside, outside, beside := newLiveTab(t, f.writerFixture, access), newLiveTab(t, f.writerFixture, access), newLiveTab(t, f.writerFixture, access)
			inside.watch(f.page.ID, f.rows[0].ID)
			outside.watch(f.page.ID, "", f.database.ID)
			beside.watch(f.page.ID, f.rows[1].ID)
			tabs := []*liveTab{inside, outside, beside}
			step := func(name string, ops ...Operation) map[string]Ref {
				t.Helper()
				refs := f.update(t, ops...)
				for _, tab := range tabs {
					tab.until(f.sequence(t))
				}
				return refs
			}
			expect := func(name string, tab *liveTab, changed []ID, stale ...liveScope) {
				t.Helper()
				if got := slices.Sorted(slices.Values(tab.changed)); !slices.Equal(got, slices.Sorted(slices.Values(changed))) {
					t.Errorf("%s: changed %v, want %v", name, got, changed)
				}
				if got := slices.Sorted(slices.Values(scopeNames(tab.stale))); !slices.Equal(got, slices.Sorted(slices.Values(scopeNames(stale)))) {
					t.Errorf("%s: stale %v, want %v", name, got, stale)
				}
			}
			body := liveScope{Kind: "row", ID: f.rows[0].ID}
			row := f.rows[0].ID
			shown := func(want bool) {
				t.Helper()
				if got, _ := outside.items[row]["body"].(bool); got != want {
					t.Errorf("the row has text %t, want %t", got, want)
				}
			}

			refs := step("first text", textIn(f.rows[0], "a", "a"), textIn(f.rows[0], "b", "b"))
			a, b := refs["a"].ID, refs["b"].ID
			expect("inside, first text", inside, []ID{a, b, row})
			expect("outside, first text", outside, []ID{row}, body)
			shown(true)

			step("more text", &SetBlockOp{Block: editTarget(refs["a"]), Content: editText(Paragraph, "more")})
			expect("inside, more text", inside, []ID{a})
			expect("outside, more text", outside, nil, body)
			expect("beside, more text", beside, nil, body)
			if !slices.Equal(inside.bodyText(row), []string{"b", "more"}) {
				t.Errorf("inside has %q", inside.bodyText(row))
			}

			step("to another row", &MoveBlocksOp{Blocks: []Target{editTarget(refs["a"])}, Place: Placement{Page: editTarget(f.rows[1])}})
			other := f.rows[1].ID
			expect("inside, to another row", inside, []ID{a}, liveScope{Kind: "database", ID: f.database.ID}, liveScope{Kind: "row", ID: other})
			if !slices.Equal(inside.bodyText(row), []string{"b"}) || !slices.Equal(beside.bodyText(other), []string{"more"}) {
				t.Errorf("the block moved to another row: %q %q", inside.bodyText(row), beside.bodyText(other))
			}

			step("to the page", &MoveBlocksOp{Blocks: []Target{editTarget(refs["b"])}, Place: Placement{Page: editTarget(f.page)}})
			expect("outside, to the page", outside, []ID{b, row})
			shown(false)
			if len(inside.bodyText(row)) != 0 {
				t.Errorf("inside has %q", inside.bodyText(row))
			}

			step("from the page", &MoveBlocksOp{Blocks: []Target{editTarget(refs["b"])}, Place: Placement{Page: editTarget(f.rows[0])}})
			expect("outside, from the page", outside, []ID{b, row}, body)
			shown(true)
			if !slices.Equal(inside.bodyText(row), []string{"b"}) {
				t.Errorf("inside has %q", inside.bodyText(row))
			}
			if outside.items[b] != nil {
				t.Error("outside keeps the block")
			}

			// What changed in the body before that in the same edit is no news.
			step("the other row goes", &SetBlockOp{Block: editTarget(refs["a"]), Content: editText(Paragraph, "last")}, &DeleteRowsOp{Rows: []Target{editTarget(f.rows[1])}})
			expect("outside, the other row goes", outside, []ID{other, f.database.ID})
			if beside.items[other] != nil || len(beside.bodyText(other)) != 0 {
				t.Error("beside keeps the row")
			}

			step("the row goes", &DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}})
			expect("outside, the row goes", outside, []ID{row, f.database.ID})
			if inside.items[row] != nil || len(inside.bodyText(row)) != 0 {
				t.Error("inside keeps the row")
			}
		})
	}
}

// One edit moves a block into a row and deletes the row. The message says that
// the block is gone, and not that it stands in a row that nobody has.
func TestMessageOfABlockThatWentWithItsRow(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	refs := f.update(t, textIn(f.page, "text", "text"), textIn(f.rows[1], "stays", "stays"))
	block, stays := refs["text"], refs["stays"]
	f.update(t, &MoveBlocksOp{Blocks: []Target{editTarget(block)}, Place: Placement{Page: editTarget(f.rows[0])}},
		&SetBlockOp{Block: editTarget(stays), Content: editText(Paragraph, "changed")}, &DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}})
	var raw string
	if err := f.in.readers.QueryRowContext(t.Context(), `SELECT effects FROM deltas WHERE seq=?`, sequenceString(f.sequence(t))).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var message struct {
		Changes []struct {
			Ref     Ref  `json:"ref"`
			Deleted bool `json:"deleted"`
		} `json:"changes"`
	}
	if err := json.Unmarshal([]byte(raw), &message); err != nil {
		t.Fatal(err)
	}
	gone := map[ID]bool{}
	for _, change := range message.Changes {
		gone[change.Ref.ID] = change.Deleted
	}
	if other, ok := gone[stays.ID]; !gone[block.ID] || !gone[f.rows[0].ID] || !ok || other {
		t.Errorf("the message is %s", raw)
	}
}

// What comes back with a row is not in the delta. A tab that watches the row
// hears that it has to read the body again, and gets it with the next watch.
func TestLiveBodyComesBackWithItsRow(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	f.update(t, textIn(f.rows[0], "a", "a"), textIn(f.rows[0], "b", "b"))
	tab := newLiveTab(t, f.writerFixture, "private")
	tab.watch(f.page.ID, f.rows[0].ID, f.database.ID)
	row := liveScope{Kind: "row", ID: f.rows[0].ID}
	for n, tc := range []struct {
		op   Operation
		want []string
	}{{&DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}}, nil}, {&UndoOp{}, []string{"a", "b"}}, {&RedoOp{}, nil}, {&UndoOp{}, []string{"a", "b"}}} {
		if ack := undoBrowserSubmit(t, f.writerFixture, Action{N: Sequence(n + 1), ActionID: fmt.Sprint(n), Ops: []Operation{tc.op}}); ack.Summary.Applied == 0 && ack.Undo == nil {
			t.Fatalf("%+v", ack)
		}
		tab.until(f.sequence(t))
		if tc.want != nil {
			if !slices.Contains(tab.stale, row) {
				t.Fatalf("step %d: the tab does not hear of the body: %v", n, tab.stale)
			}
			if sent := tab.watch(f.page.ID, f.rows[0].ID, f.database.ID); !slices.Equal(sent, []liveScope{row}) {
				t.Fatalf("step %d: sent %v", n, sent)
			}
		}
		if got := tab.bodyText(f.rows[0].ID); !slices.Equal(got, tc.want) {
			t.Fatalf("step %d: the body is %q, want %q", n, got, tc.want)
		}
	}
}

// A watch sends nothing again that the tab holds and that the connection has
// sent and watched since.
func TestLiveWatchSendsOnlyWhatIsMissing(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	f.update(t, textIn(f.rows[0], "a", "a"), textIn(f.rows[1], "b", "b"))
	tree, page, database := liveScope{Kind: "tree"}, liveScope{Kind: "page", ID: f.page.ID}, liveScope{Kind: "database", ID: f.database.ID}
	first, second := liveScope{Kind: "row", ID: f.rows[0].ID}, liveScope{Kind: "row", ID: f.rows[1].ID}
	// The host sends the scopes in their order, and the tab never says that it
	// has the last one.
	last := liveScope{Kind: "page", ID: f.other.ID}
	tab := newLiveTab(t, f.writerFixture, "private")
	for i, tc := range []struct {
		row        liveScope
		returned   bool // the row goes and comes back before
		have, want []liveScope
	}{
		{first, false, nil, []liveScope{tree, page, first, database}},
		{first, false, []liveScope{tree, page, first, database}, nil},
		{second, false, []liveScope{tree, page, first, database}, []liveScope{second}},
		{first, false, []liveScope{tree, page, second, database}, []liveScope{first}}, // nobody watched it meanwhile
		{first, false, []liveScope{database}, []liveScope{tree, page, first}},
		{second, false, []liveScope{tree, page, second, database}, []liveScope{second}}, // the tab is wrong
		{second, false, []liveScope{tree, page, second, database}, nil},
		{second, true, []liveScope{tree, page, second, database}, []liveScope{second}},
		{second, false, []liveScope{tree, page, second, database}, nil}, // it was sent since
	} {
		if tc.returned {
			f.person(t, &DeleteRowsOp{Rows: []Target{editTarget(f.rows[1])}})
			f.person(t, &UndoOp{})
			tab.until(f.sequence(t))
		}
		tab.generation++
		liveSend(t, tab.ws, liveWatch{Type: "watch", Generation: tab.generation, Page: f.page.ID, Row: tc.row.ID, Databases: []ID{f.database.ID}, Pending: []liveScope{last}, Have: tab.held(tc.have...)})
		clear(tab.complete)
		tab.watched = []liveScope{last}
		tab.settle()
		delete(tab.complete, last)
		if got := slices.Collect(maps.Keys(tab.complete)); len(got) != len(tc.want) || slices.ContainsFunc(tc.want, func(s liveScope) bool { return !tab.complete[s] }) {
			t.Fatalf("watch %d: %v came, want %v", i, got, tc.want)
		}
	}
}

// A tab that watches neither a row nor its table does not hear that the row was
// deleted and came back. It names what it got before, also after it has dropped
// what the host sent since, because its next watch overtook that.
func TestLiveWatchSendsWhatAnotherWatchOvertook(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	f.update(t, textIn(f.rows[0], "a", "a"))
	row := liveScope{Kind: "row", ID: f.rows[0].ID}
	tab := newLiveTab(t, f.writerFixture, "private")
	tab.watch("", row.ID)
	tab.watch("", "")
	f.person(t, &DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}})
	f.person(t, &UndoOp{})
	tab.until(f.sequence(t))
	if !tab.complete[row] {
		t.Fatal("the tab knows that the row is stale")
	}
	tab.overtake("", row.ID)
	tab.watch("", row.ID)
	if err := tab.check(row); err != nil {
		t.Fatal(err)
	}
}

// The answer to an edit that is sent again brings parts of the table, and a tab
// counts a table of which it got parts as not complete. It gets all of it again,
// although it said before that it holds it.
func TestLiveResentEditEndsWhatTheTabHolds(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	edit := Action{N: 1, ActionID: "edit", Ops: []Operation{&SetCellOp{Row: editTarget(f.rows[0]), Cell: CellInput{Property: editTarget(f.title), Value: CellInputValue{Text: new("sent again")}}}}}
	undoBrowserSubmit(t, f.writerFixture, edit)
	tab := newLiveTab(t, f.writerFixture, "private")
	table := liveScope{Kind: "database", ID: f.database.ID}
	tab.watch("", "", f.database.ID)
	tab.watch("", f.rows[0].ID, f.database.ID)
	sendLiveAction(t, tab.ws, edit)
	for tab.receive() != "ack" {
	}
	if tab.complete[table] {
		t.Error("the answer brought the whole table")
	}
	tab.settle() // ends only when the table comes
}

// A table that moves to the page brings its schema only with the page, so the
// page is sent again whatever the tab says.
func TestLiveWatchSendsSchemaOfMovedTable(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	tab := newLiveTab(t, f.writerFixture, "private")
	tab.watch(f.other.ID, "")
	f.update(t, &MoveBlocksOp{Blocks: []Target{editTarget(f.table)}, Place: Placement{Page: editTarget(f.other)}})
	tab.until(f.sequence(t))
	page := liveScope{Kind: "page", ID: f.other.ID}
	tab.generation++
	tab.watched, tab.complete = []liveScope{page}, map[liveScope]bool{}
	liveSend(t, tab.ws, map[string]any{"type": "watch", "generation": tab.generation, "page": f.other.ID, "visible_databases": []ID{}, "pending_scopes": []liveScope{}, "have": tab.held(liveScope{Kind: "tree"}, page)})
	tab.settle() // ends only when the page comes
	for _, id := range []ID{f.table.ID, f.database.ID, f.title.ID} {
		if tab.items[id] == nil {
			t.Errorf("the tab has no %s", id)
		}
	}
}

// After a gap the tab holds nothing for sure, so it gets everything again,
// also what it named in its last watch.
func TestLiveResyncSendsWhatTheTabHeld(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	f.update(t, textIn(f.rows[0], "a", "a"))
	tab := newLiveTab(t, f.writerFixture, "private")
	tab.watch(f.page.ID, f.rows[0].ID)
	if sent := scopeNames(tab.watch(f.page.ID, f.rows[0].ID, f.database.ID)); !slices.Equal(sent, []string{"database " + string(f.database.ID)}) {
		t.Fatalf("%v is sent before the gap", sent)
	}
	next := f.sequence(t) + 1
	if err := f.in.write(t.Context(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(t.Context(), `INSERT INTO deltas(seq,effects,source,bytes,at) VALUES(?,?,'',?,?)`, sequenceString(next), `{"changes":[]}`, livePrivateQueue+1, f.in.now().Unix()); err != nil {
			return err
		}
		return setSequence(t.Context(), tx, next)
	}); err != nil {
		t.Fatal(err)
	}
	for tab.receive() != "resync" {
	}
	tab.settle() // ends only when everything came
}

// A watch that names nonsense as held ends the connection, like one that asks
// for nonsense.
func TestLiveWatchRefusesWrongHave(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	row := liveHeld{"row", f.rows[0].ID, 1}
	for name, have := range map[string][]liveHeld{
		"another kind": {{"row", f.page.ID, 1}},
		"no such kind": {{"rows", row.ID, 1}},
		"no capture":   {{"row", row.ID, 0}},
		"too many":     slices.Repeat([]liveHeld{row}, 132),
	} {
		t.Run(name, func(t *testing.T) {
			ws, _ := liveDial(t, f.in, "private", nil)
			liveHelloSend(t, ws, f.session.Token, f.page.ID)
			liveUntil(t, ws, "welcome")
			liveSend(t, ws, liveWatch{Type: "watch", Generation: 2, Page: f.page.ID, Row: row.ID, Databases: []ID{}, Pending: []liveScope{}, Have: slices.Repeat([]liveHeld{row}, 131)})
			for {
				var head struct {
					Generation int       `json:"generation"`
					Scope      liveScope `json:"scope"`
				}
				if err := json.Unmarshal(mustLiveEnvelope("snapshot", liveUntil(t, ws, "snapshot")), &head); err != nil {
					t.Fatal(err)
				}
				if head.Generation == 2 && head.Scope.ID == row.ID {
					break
				}
			}
			liveSend(t, ws, liveWatch{Type: "watch", Generation: 3, Page: f.page.ID, Row: row.ID, Databases: []ID{}, Pending: []liveScope{}, Have: have})
			if fatal := liveUntil(t, ws, "fatal"); string(fatal["code"]) != `"protocol"` {
				t.Fatalf("%s", fatal)
			}
		})
	}
}

// What the tab names is sent again if this connection has not sent it to the
// end, or has not watched it since.
func TestLiveWatchDoesNotTrustTheTab(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	f.update(t, textIn(f.rows[0], "a", "a"), textIn(f.rows[1], "b", "b"))
	row := func(i int) liveScope { return liveScope{Kind: "row", ID: f.rows[i].ID} }
	for name, prepare := range map[string]func(*liveTab){
		"never watched": func(*liveTab) {},
		"watched before": func(tab *liveTab) {
			tab.watch("", f.rows[0].ID)
			tab.watch("", f.rows[1].ID)
		},
		"after a rollback": func(tab *liveTab) {
			tab.watch("", f.rows[0].ID)
			if _, err := f.in.Rollback(t.Context(), historySource(t, f.in, 1), "Person"); err != nil {
				t.Fatal(err)
			}
			tab.until(f.sequence(t))
		},
		"after the row came back": func(tab *liveTab) {
			tab.watch("", f.rows[0].ID)
			for n, op := range []Operation{&DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}}, &UndoOp{}} {
				if ack := undoBrowserSubmit(t, f.writerFixture, Action{N: Sequence(n + 1), ActionID: fmt.Sprint(n), Ops: []Operation{op}}); ack.Summary.Applied == 0 && ack.Undo == nil {
					t.Fatalf("%+v", ack)
				}
			}
			tab.until(f.sequence(t))
		},
	} {
		t.Run(name, func(t *testing.T) {
			tab := newLiveTab(t, f.writerFixture, "private")
			prepare(tab)
			tab.watched, tab.generation = []liveScope{row(0)}, tab.generation+1
			liveSend(t, tab.ws, map[string]any{"type": "watch", "generation": tab.generation, "row": f.rows[0].ID, "visible_databases": []ID{}, "pending_scopes": []liveScope{}, "have": tab.held(row(0))})
			delete(tab.complete, row(0))
			tab.settle() // ends only when the row comes
			if got := tab.bodyText(f.rows[0].ID); !slices.Equal(got, []string{"a"}) {
				t.Fatalf("the body is %q", got)
			}
		})
	}
}

// A change can bring content to a scope that its delta does not hold, while the
// host still sends the scope as it was before. The end of that is not the end of
// the scope: a later watch gets it again.
func TestLiveOldCaptureCompletesNothing(t *testing.T) {
	t.Parallel()
	for _, public := range []bool{false, true} {
		for name, tc := range map[string]struct {
			scope  func(f *bodyFixture) Scope
			change func(f *bodyFixture)
		}{
			"a row came back": {func(f *bodyFixture) Scope { return Scope{Row: f.rows[0].ID} }, func(f *bodyFixture) {
				f.person(t, &DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}})
				f.person(t, &UndoOp{})
			}},
			"a table came from another page": {func(f *bodyFixture) Scope { return Scope{Page: f.other.ID} }, func(f *bodyFixture) {
				f.update(t, &MoveBlocksOp{Blocks: []Target{editTarget(f.table)}, Place: Placement{Page: editTarget(f.other)}})
			}},
		} {
			t.Run(fmt.Sprintf("%s, public %t", name, public), func(t *testing.T) {
				f := newBodyFixture(t)
				f.update(t, textIn(f.rows[0], "a", "a"))
				scope := tc.scope(f)
				scope.Public = public
				c := &liveConn{in: f.in, ctx: t.Context(), public: public, scopes: []Scope{scope}}
				ends := func(seq Sequence) bool {
					c.installSnapshot(liveSnapshot{complete: &scope, seq: seq})
					return c.delivered[scope] == seq
				}
				before := f.sequence(t)
				if !ends(before) {
					t.Fatal("a capture that was sent to the end does not count")
				}
				tc.change(f)
				if err := eachRow(t.Context(), f.in.readers, `SELECT seq,effects FROM deltas WHERE seq>? ORDER BY seq`, func(rows *sql.Rows) error {
					var seq uint64
					var effects []byte
					if err := rows.Scan(&seq, &effects); err != nil {
						return err
					}
					_, err := c.projectDelta(Sequence(seq), effects, "")
					return err
				}, sequenceString(before)); err != nil {
					t.Fatal(err)
				}
				if c.delivered[scope] != 0 {
					t.Error("the scope counts as delivered after the change")
				}
				if ends(before) {
					t.Error("the capture from before the change completes the scope")
				}
				if !ends(f.sequence(t)) {
					t.Error("a capture from after the change does not complete the scope")
				}
			})
		}
	}
}

// A rollback gives a tab everything that it shows as it is then: a page, a table
// and the text of a row, and nothing of what the rollback took away. It does so
// also if the tab has read only the first frame of these.
func TestLiveRollbackOfWhatATabShows(t *testing.T) {
	t.Parallel()
	for _, access := range []string{"private", "public"} {
		for _, stays := range []bool{true, false} {
			for _, settled := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, stays %t, settled %t", access, stays, settled), func(t *testing.T) {
					t.Parallel()
					f := newBodyFixture(t)
					var clock atomic.Int64
					f.in.live.now = func() time.Time { return time.Unix(clock.Add(1), 0) }
					f.update(t, textIn(f.rows[0], "a", "old"))
					source := historySource(t, f.in, 1)
					page, row, database := f.page, f.rows[0], f.database
					if stays {
						f.update(t, textIn(row, "b", "new"), textIn(page, "c", "new"), &DeleteRowsOp{Rows: []Target{editTarget(f.rows[1])}})
					} else {
						refs := f.update(t, &CreatePageOp{CreateFields: CreateFields{Ref: "page"}, Title: "New"},
							&CreateDatabaseOp{CreateFields: CreateFields{Ref: "db"}, BlockRef: "table", Place: Placement{Page: Target{Tmp: "page"}}, Title: "New"},
							&CreateRowOp{CreateFields: CreateFields{Ref: "row"}, Database: Target{Tmp: "db"}, Cells: []CellInput{}})
						page, row, database = refs["page"], refs["row"], refs["db"]
						f.update(t, textIn(row, "b", "new"))
					}
					tab := newLiveTab(t, f.writerFixture, access)
					if settled {
						tab.watch(page.ID, row.ID, database.ID)
					} else {
						tab.ask(page.ID, row.ID, database.ID)
						tab.receive() // the host has the watch
					}
					if _, err := f.in.Rollback(t.Context(), source, "Person"); err != nil {
						t.Fatal(err)
					}
					for tab.receive() != "resync" {
					}
					tab.settle()
					for _, scope := range tab.watched {
						if scope.ID == database.ID && !stays { // the store has no table to compare with
							if item := tab.items[database.ID]; item != nil {
								t.Errorf("the tab still has the table: %v", item)
							}
						} else if err := tab.check(scope); err != nil {
							t.Error(err)
						}
					}
					want := map[bool][]string{true: {"old"}}[stays]
					if got := tab.bodyText(row.ID); !slices.Equal(got, want) {
						t.Errorf("the text of the row is %q, want %q", got, want)
					}
					rows := 0
					for id, item := range tab.items {
						if id.Kind() == RowKind && liveItemHolder(item) == database.ID {
							rows++
						}
					}
					if want := map[bool]int{true: 3}[stays]; rows != want {
						t.Errorf("the table has %d rows, want %d", rows, want)
					}
				})
			}
		}
	}
}

// An edit that is saved right before a rollback, or right after it, gets its
// answer, and then the tab has what the notebook has.
func TestLiveRollbackBesideAnEdit(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	source := historySource(t, f.in, 1)
	tab := newLiveTab(t, f.writerFixture, "private")
	tab.watch(f.page.ID, f.rows[0].ID, f.database.ID)
	before, rounds, ids := 0, 30, proposer{}
	if raceEnabled {
		rounds = 6 // a rollback takes a second then
	}
	for n := range rounds {
		ops := []Operation{textIn(f.page, "a", fmt.Sprint(n)), textIn(f.rows[0], "b", fmt.Sprint(n))}
		for _, op := range ops {
			op.(*CreateBlockOp).ProposedID = ids.newID(BlockKind)
		}
		edit := Action{N: Sequence(n + 1), ActionID: fmt.Sprint(n), Ops: ops}
		frame := map[string]any{}
		raw, err := EncodeAction(edit)
		if err == nil {
			err = json.Unmarshal(raw, &frame)
		}
		if err != nil {
			t.Fatal(err)
		}
		frame["type"] = "action"
		first := n%2 == 0 // the edit, or the rollback, which the tab has not heard of
		saved := n%4 == 0 // surely before the rollback
		if first {
			was := f.sequence(t)
			liveSend(t, tab.ws, frame)
			for saved && f.sequence(t) == was {
				time.Sleep(time.Millisecond)
			}
			time.Sleep(time.Duration(n%10) * 200 * time.Microsecond)
		}
		if _, err := f.in.Rollback(t.Context(), source, "Person"); err != nil {
			t.Fatal(err)
		}
		if !first {
			liveSend(t, tab.ws, frame)
		}
		for resynced, answered := false, false; !resynced || !answered; {
			switch tab.receive() {
			case "resync":
				resynced = true
			case "ack":
				answered = true
			}
		}
		tab.settle()
		tab.until(f.sequence(t))
		for _, scope := range tab.watched {
			if err := tab.check(scope); err != nil {
				t.Fatalf("round %d: %v", n, err)
			}
		}
		got := tab.bodyText(f.rows[0].ID)
		if !first && !slices.Equal(got, []string{fmt.Sprint(n)}) {
			t.Fatalf("round %d: the edit after the rollback left %q", n, got)
		}
		if saved && len(got) != 0 {
			t.Fatalf("round %d: the rollback left %q of an edit from before", n, got)
		}
		if first && len(got) == 0 {
			before++
		}
	}
	t.Logf("%d of %d edits that were sent first were saved before the rollback", before, rounds/2)
}

// A tab can watch a row that is gone, and hears when it comes back.
func TestLiveWatchOfAMissingRow(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	f.update(t, textIn(f.rows[0], "a", "a"))
	undoBrowserSubmit(t, f.writerFixture, Action{N: 1, ActionID: "delete", Ops: []Operation{&DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}}}})
	tab := newLiveTab(t, f.writerFixture, "private")
	tab.watch(f.page.ID, f.rows[0].ID)
	if len(tab.bodyText(f.rows[0].ID)) != 0 || tab.items[f.rows[0].ID] != nil {
		t.Fatal("the tab got a deleted row")
	}
	unknown := vocabID(RowKind, 77)
	tab.watch(f.page.ID, unknown)
	tab.watch(f.page.ID, f.rows[0].ID)
	undoBrowserSubmit(t, f.writerFixture, Action{N: 2, ActionID: "undo", Ops: []Operation{&UndoOp{}}})
	tab.until(f.sequence(t))
	tab.watch(f.page.ID, f.rows[0].ID)
	if got := tab.bodyText(f.rows[0].ID); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("the body is %q", got)
	}
}

// Whatever happens in the notebook, a tab that reads again what is stale has
// what the store has.
func TestLiveTabsKeepUp(t *testing.T) {
	t.Parallel()
	for seed := range *notebookEditSeeds {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			random := rand.New(rand.NewPCG(seed, 363))
			f := newBodyFixture(t)
			f.update(t, textIn(f.rows[0], "a", "a"), textIn(f.rows[1], "b", "b"), textIn(f.other, "c", "c"))
			if err := f.in.write(t.Context(), func(tx *sql.Tx) error { return addCheckedImages(t.Context(), tx) }); err != nil {
				t.Fatal(err)
			}
			g, ids := newEditGenerator(t, random), proposer{}
			// Each watch comes a second after the last one, as the limit for
			// Public visitors asks for.
			var clock atomic.Int64
			f.in.live.now = func() time.Time { return time.Unix(clock.Add(1), 0) }
			tabs := []*liveTab{newLiveTab(t, f.writerFixture, "private"), newLiveTab(t, f.writerFixture, "private"), newLiveTab(t, f.writerFixture, "public")}
			n, deltas, sent := Sequence(1), 0, 0
			pick := func(kind Kind) ID {
				if record, ok := g.one(kind, func(r itemRecord) bool { return r.Alive || kind == RowKind }); ok && random.IntN(8) > 0 {
					return record.Item.ID()
				}
				return ""
			}
			for step := range 60 {
				if err := f.in.ReadTx(t.Context(), func(tx *sql.Tx, _ Sequence) error { return g.load(t.Context(), tx) }); err != nil {
					t.Fatal(err)
				}
				for _, tab := range tabs {
					// Mostly the tab stays, and reads what is stale.
					var page, row, database ID
					for _, scope := range tab.watched {
						switch scope.Kind {
						case "page":
							page = scope.ID
						case "row":
							row = scope.ID
						case "database":
							database = scope.ID
						}
					}
					if step == 0 || random.IntN(4) == 0 {
						row = pick(RowKind)
					}
					if step == 0 || random.IntN(10) == 0 {
						page = pick(PageKind)
					}
					if step == 0 || random.IntN(10) == 0 {
						database = pick(DatabaseKind)
					}
					// A tab leaves a page or a table that is gone.
					alive := func(id ID) bool { return id != "" && historyItem(t, f.in, id).Alive }
					if !alive(page) {
						page = ""
					}
					var databases []ID
					if alive(database) {
						databases = []ID{database}
					}
					// The host gives Public visitors only 8 scopes in a second.
					if !tab.public && random.IntN(6) == 0 {
						tab.overtake(page, cmp.Or(pick(RowKind), row), databases...)
					}
					if !tab.public && random.IntN(6) == 0 {
						tab.overtake(page, row, databases...)
					}
					sent += len(tab.watch(page, row, databases...))
				}
				ops := g.action(true)
				switch random.IntN(6) {
				case 0, 1:
					ops = []Operation{&UndoOp{}}
				case 2:
					ops = []Operation{&RedoOp{}}
				default:
					if err := f.in.write(t.Context(), func(tx *sql.Tx) error {
						seq, err := nextSequence(t.Context(), tx)
						return errors.Join(err, ids.propose(t.Context(), tx, seq, ops))
					}); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := f.in.SubmitAction(t.Context(), f.session.Token, uint64(n), Action{N: n, ActionID: fmt.Sprint(step), Ops: ops}); err != nil {
					var refusal *WriteError
					if errors.As(err, &refusal) && refusal.Code != "unavailable" {
						continue
					}
					raw, _ := json.Marshal(ops)
					t.Fatalf("step %d: %v (%v) %s", step, err, errors.Unwrap(err), raw)
				}
				n++
				end := f.sequence(t)
				for i, tab := range tabs {
					tab.until(end)
					deltas++
					for _, scope := range tab.watched {
						if scope.Kind == "tree" || !tab.complete[scope] || scope.Kind != "row" && !historyItem(t, f.in, scope.ID).Alive {
							continue
						}
						if err := tab.check(scope); err != nil {
							names := []string{}
							for _, op := range ops {
								names = append(names, op.OperationName())
							}
							t.Fatalf("step %d, %v, tab %d: %v", step, names, i, err)
						}
					}
				}
			}
			t.Logf("%d deltas checked, %d scopes sent", deltas, sent)
		})
	}
}
