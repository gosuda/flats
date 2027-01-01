package notebook

import (
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

var bodyTwinSeeds = flag.Uint64("notebook-body-seeds", 12, "number of random histories that bodies and pages go through together (use 300 for the full run)")

// A row holds its blocks as a page does, although a body that comes or goes
// with its row is stored in a shorter way. So two notebooks go through the same
// history: in one the blocks are in the rows of databases, in the other on the
// subpages of pages. After each step both must show the same.
//
// The ids of new blocks are the same in both, because ids decide the order of
// blocks that got the same place. The ids of copies are random, so a history
// ends where a copy gets the same place as another block.
type bodyTwins struct {
	t           *testing.T
	random      *rand.Rand
	rows, pages *checkedStore
	names       int
	log         []string
	gone        []twinPair // what a person may still name
	now         twinPair
	ended       bool
	versions    map[ID]Version         // of the databases
	writers     map[ID]map[string]bool // who changed something in a database
}

type twinPair struct{ rows, pages twinState }

// twinState lists the groups (databases, or pages with subpages), the holders
// in them, and the blocks of each holder in the order of reading.
type twinState struct {
	home    twinHolder
	groups  []twinGroup
	holders []twinHolder
	blocks  []twinBlock
}

type twinGroup struct{ table, ref Ref }

type twinHolder struct {
	ref   Ref
	group int
	title string
}

type twinBlock struct {
	ref      Ref
	holder   int // -1 is the home page
	parent   int // in blocks, or -1
	position string
	content  Content
	versions map[GroupKey]Version
}

// twinHome is the page with blocks of its own, twinShelf the one with the
// databases or the pages that stand for them.
var twinHome, twinShelf = vocabID(PageKind, 1), vocabID(PageKind, 2)

func (f *checkedStore) twinState() (s twinState) {
	f.t.Helper()
	s.home = twinHolder{ref: f.record(twinHome).Item.Ref, group: -1}
	f.within(func(tx *sql.Tx) error {
		ctx := f.t.Context()
		e := &edit{ctx: ctx, tx: tx}
		blocks := func(holder ID, index int) error {
			var visit func(parent *ID, at int) error
			visit = func(parent *ID, at int) error {
				children, err := e.siblings(BlockKind, holder, parent, nil)
				if err != nil {
					return err
				}
				for _, child := range children {
					block := child.Item.Data.(Block)
					versions := map[GroupKey]Version{}
					for _, group := range []GroupKey{PlaceGroup, ContentGroup} {
						if versions[group], err = child.Item.GroupVersion(group); err != nil {
							return err
						}
					}
					s.blocks = append(s.blocks, twinBlock{child.Item.Ref, index, at, block.Position, block.Content, versions})
					if err := visit(idPointer(child.Item.ID()), len(s.blocks)-1); err != nil {
						return err
					}
				}
				return nil
			}
			return visit(nil, -1)
		}
		if err := blocks(twinHome, -1); err != nil {
			return err
		}
		holder := func(record itemRecord, title string) error {
			s.holders = append(s.holders, twinHolder{record.Item.Ref, len(s.groups) - 1, title})
			return blocks(record.Item.ID(), len(s.holders)-1)
		}
		tables, err := e.records(`SELECT b.id FROM blocks b JOIN databases d ON d.block=b.id JOIN items i ON i.id=b.id WHERE i.alive=1 AND b.page=? ORDER BY b.position,b.id`, twinShelf)
		if err != nil {
			return err
		}
		for _, table := range tables {
			database, err := loadRecord(ctx, tx, table.Item.Data.(Block).Content.Database)
			if err != nil {
				return err
			}
			s.groups = append(s.groups, twinGroup{table.Item.Ref, database.Item.Ref})
			rows, err := e.dbRows(database.Item.ID())
			if err != nil {
				return err
			}
			for _, row := range rows {
				if err := holder(row, fmt.Sprint(row.Item.Data.(Row).Cells[database.Item.Data.(Database).PropertyOrder[0]].Value)); err != nil {
					return err
				}
			}
		}
		groups, err := e.siblings(PageKind, "", &twinShelf, nil)
		if err != nil {
			return err
		}
		for _, group := range groups {
			s.groups = append(s.groups, twinGroup{group.Item.Ref, group.Item.Ref})
			pages, err := e.siblings(PageKind, "", idPointer(group.Item.ID()), nil)
			if err != nil {
				return err
			}
			for _, page := range pages {
				if err := holder(page, page.Item.Data.(Page).Title); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return s
}

// shown is the state without the ids, which differ.
func (s twinState) shown() string {
	var out strings.Builder
	for _, group := range s.groups {
		fmt.Fprintf(&out, "group %d\n", group.ref.Inc)
	}
	for _, holder := range s.holders {
		fmt.Fprintf(&out, "holder %d in %d: %q\n", holder.ref.Inc, holder.group, holder.title)
	}
	for _, block := range s.blocks {
		content, _ := json.Marshal(block.content)
		fmt.Fprintf(&out, "block %d in %d under %d, place %d, content %d: %s\n", block.ref.Inc, block.holder, block.parent, block.versions[PlaceGroup], block.versions[ContentGroup], content)
	}
	return out.String()
}

func newBodyTwins(t *testing.T, random *rand.Rand) *bodyTwins {
	w := &bodyTwins{t: t, random: random, rows: newCheckedStore(t), pages: newCheckedStore(t), versions: map[ID]Version{}, writers: map[ID]map[string]bool{}}
	shelf := editTarget(Ref{ID: twinShelf, Inc: 1})
	// Nobody takes the first group back: what another person does in a table
	// stands in the way of that even when it is undone, and in a page not.
	w.rows.must("c", &CreateDatabaseOp{CreateFields: CreateFields{Ref: "group"}, BlockRef: "table", Place: Placement{Page: shelf}, Title: "Group"})
	w.pages.must("c", &CreatePageOp{CreateFields: CreateFields{Ref: "group"}, Parent: &shelf, Title: "Group"})
	w.pages.ids = w.rows.ids
	w.look("start")
	for i := range 2 {
		w.step("a", w.newHolder(fmt.Sprint("first", i)))
		w.step("b", w.newBlock())
	}
	return w
}

func (w *bodyTwins) fail(format string, args ...any) {
	w.t.Helper()
	w.t.Fatalf("%s\n%s", fmt.Sprintf(format, args...), strings.Join(w.log, "\n"))
}

// copiesDecide is true if a copy has the same place as another block.
func (s twinState) copiesDecide(other twinState) bool {
	type place struct {
		holder, parent int
		position       string
	}
	ids, places := map[ID]bool{}, map[place]ID{}
	for _, block := range other.blocks {
		ids[block.ref.ID] = true
	}
	for _, block := range s.blocks {
		at := place{block.holder, block.parent, block.position}
		if beside, ok := places[at]; ok && !(ids[beside] && ids[block.ref.ID]) {
			return true
		}
		places[at] = block.ref.ID
	}
	return false
}

// look reads both notebooks and requires that they show the same.
func (w *bodyTwins) look(step string) {
	w.t.Helper()
	w.log = append(w.log, step)
	if step != "start" {
		w.gone = append(w.gone, w.now)
	}
	w.now = twinPair{w.rows.twinState(), w.pages.twinState()}
	if w.now.rows.copiesDecide(w.now.pages) || w.now.pages.copiesDecide(w.now.rows) {
		w.ended = true
		return
	}
	if rows, pages := w.now.rows.shown(), w.now.pages.shown(); rows != pages {
		w.fail("the body differs from the page: %s\nrows:\n%spages:\n%s", firstDifference(rows, pages), rows, pages)
	}
}

// twinOps is the same step for both notebooks.
type twinOps struct {
	name        string
	rows, pages []Operation
}

// noteWriter remembers whose step raised the version of a database.
func (w *bodyTwins) noteWriter(session string) {
	w.t.Helper()
	w.rows.within(func(tx *sql.Tx) error {
		e := &edit{ctx: w.t.Context(), tx: tx}
		databases, err := e.records(`SELECT id FROM items WHERE kind='database'`)
		for _, database := range databases {
			id := database.Item.ID()
			if w.versions[id] == database.Item.Ver {
				continue
			}
			w.versions[id] = database.Item.Ver
			if w.writers[id] == nil {
				w.writers[id] = map[string]bool{}
			}
			w.writers[id][session] = true
		}
		return err
	})
}

// tablesDiffer says why an undo does less in a table than on pages, with and
// without text in the rows. A new table stays once someone else has changed
// anything in it, even if they took it back. And a row does not come back
// without its table, while a page without its parent comes back at the top.
func (w *bodyTwins) tablesDiffer(session string, redo bool) bool {
	w.t.Helper()
	stack, differ := "undo", false
	if redo {
		stack = "redo"
	}
	w.rows.within(func(tx *sql.Tx) error {
		rows, err := queryUndoRows(w.t.Context(), tx, `SELECT session,stack,entry_order,components FROM undo WHERE session=? AND stack=? ORDER BY entry_order DESC LIMIT 1`, session, stack)
		if err != nil || len(rows) == 0 {
			return err
		}
		for _, component := range rows[0].Entry.Components {
			back := map[ID]bool{}
			for _, part := range component.Parts {
				back[part.Written.Item.ID()] = part.revives()
			}
			for _, part := range component.Parts {
				switch data := part.Written.Item.Data.(type) {
				case Database:
					writers := w.writers[part.Written.Item.ID()]
					differ = differ || part.deletes() && (len(writers) > 1 || !writers[session])
				case Row:
					database, err := loadRecord(w.t.Context(), tx, data.Database)
					if err != nil {
						return err
					}
					differ = differ || part.revives() && !database.Alive && !back[data.Database]
				}
			}
		}
		return nil
	})
	return differ
}

func (w *bodyTwins) step(session string, all ...twinOps) {
	w.t.Helper()
	var rows, pages []Operation
	var names []string
	for _, ops := range all {
		rows, pages, names = append(rows, ops.rows...), append(pages, ops.pages...), append(names, ops.name)
	}
	if len(rows) == 0 {
		return
	}
	if len(rows) > 1 || len(pages) > 1 {
		rows, pages = together(rows...), together(pages...)
	}
	outcome := func(f *checkedStore, ops []Operation) string {
		result, err := f.apply(session, ops...)
		if err != nil {
			return err.Error()
		}
		r := result.Results[0] // the others of a unit say the same
		return r.Status + " " + r.Reason
	}
	name := session + ": " + strings.Join(names, " + ")
	a, b := outcome(w.rows, rows), outcome(w.pages, pages)
	if a != b {
		w.fail("%s: %q for the row, %q for the page", name, a, b)
	}
	w.noteWriter(session)
	w.look(name + " = " + a)
}

func (w *bodyTwins) control(session string, redo bool) {
	w.t.Helper()
	if w.ended {
		return
	}
	name := session + ": undo"
	if redo {
		name = session + ": redo"
	}
	outcome := func(s undoSummary) string {
		return fmt.Sprintf("applied %t, skipped %t", s.Applied > 0, s.Skipped > 0)
	}
	differ := w.tablesDiffer(session, redo)
	a, b := outcome(w.rows.undo(session, redo)), outcome(w.pages.undo(session, redo))
	if a != b && differ && a == "applied false, skipped true" {
		w.ended = true
		return
	}
	if a != b {
		w.fail("%s: %s for the row, %s for the page, from\n%s", name, a, b, w.now.rows.shown())
	}
	w.noteWriter(session)
	w.look(name + " = " + a)
}

// from is mostly what both show now, and now and then what they showed before.
func (w *bodyTwins) from() twinPair {
	if w.random.IntN(10) == 0 {
		return w.gone[w.random.IntN(len(w.gone))]
	}
	return w.now
}

func twinTarget(ref Ref) *Target { return new(editTarget(ref)) }

// place picks the same place in both: a holder or the home page, and there a
// parent or a neighbour.
func (w *bodyTwins) place(s twinPair) (name string, rows, pages Placement) {
	index := w.random.IntN(len(s.rows.holders)+1) - 1
	on := func(s twinState) Placement {
		if index < 0 {
			return Placement{Page: editTarget(s.home.ref)}
		}
		return Placement{Page: editTarget(s.holders[index].ref)}
	}
	rows, pages = on(s.rows), on(s.pages)
	name = fmt.Sprintf("holder %d", index)
	var inside []int
	for i, block := range s.rows.blocks {
		if block.holder == index {
			inside = append(inside, i)
		}
	}
	if len(inside) == 0 || w.random.IntN(3) == 0 {
		return name, rows, pages
	}
	i := inside[w.random.IntN(len(inside))]
	a, b := s.rows.blocks[i], s.pages.blocks[i]
	if a.content.Kind.HoldsChildren() && w.random.IntN(2) == 0 {
		rows.Parent, pages.Parent = twinTarget(a.ref), twinTarget(b.ref)
		return fmt.Sprintf("%s in block %d", name, i), rows, pages
	}
	if a.parent >= 0 {
		rows.Parent, pages.Parent = twinTarget(s.rows.blocks[a.parent].ref), twinTarget(s.pages.blocks[a.parent].ref)
	}
	if w.random.IntN(2) == 0 {
		rows.Before, pages.Before = twinTarget(a.ref), twinTarget(b.ref)
		return fmt.Sprintf("%s before block %d", name, i), rows, pages
	}
	rows.After, pages.After = twinTarget(a.ref), twinTarget(b.ref)
	return fmt.Sprintf("%s after block %d", name, i), rows, pages
}

func (w *bodyTwins) content() Content {
	kinds := []ContentKind{Paragraph, Toggle, Bullet, Heading1, Code}
	kind := kinds[w.random.IntN(len(kinds))]
	word := string(rune('a' + w.random.IntN(26)))
	if kind == Code {
		return Content{Kind: Code, Code: word}
	}
	return editText(kind, word)
}

func (w *bodyTwins) newBlock() twinOps {
	s := w.from()
	place, rows, pages := w.place(s)
	content := w.content()
	w.names++
	op := func(place Placement) []Operation {
		return []Operation{&CreateBlockOp{CreateFields: CreateFields{Ref: fmt.Sprint("block", w.names)}, Place: place, Content: content}}
	}
	return twinOps{fmt.Sprintf("new %s at %s", content.Kind, place), op(rows), op(pages)}
}

func (w *bodyTwins) newHolder(title string) twinOps {
	s := w.now
	if len(s.rows.groups) == 0 {
		return twinOps{}
	}
	group := w.random.IntN(len(s.rows.groups))
	database := s.rows.groups[group].ref
	title += fmt.Sprint(w.random.IntN(100))
	w.names++
	return twinOps{fmt.Sprintf("new holder %q in group %d", title, group),
		[]Operation{&CreateRowOp{CreateFields: CreateFields{Ref: fmt.Sprint("holder", w.names)}, Database: editTarget(database), Cells: []CellInput{{Property: editTarget(w.titleOf(database.ID)), Value: CellInputValue{Text: &title}}}}},
		[]Operation{&CreatePageOp{CreateFields: CreateFields{Ref: fmt.Sprint("holder", w.names)}, Parent: twinTarget(s.pages.groups[group].ref), Title: title}}}
}

func (w *bodyTwins) titleOf(database ID) Ref {
	return w.rows.record(w.rows.record(database).Item.Data.(Database).PropertyOrder[0]).Item.Ref
}

// operation picks one step. It is empty if the notebooks have nothing for it.
func (w *bodyTwins) operation() (ops twinOps) {
	s := w.from()
	some := func(n int) (picked []int) {
		for range 1 + w.random.IntN(2) {
			if i := w.random.IntN(n); !slices.Contains(picked, i) {
				picked = append(picked, i)
			}
		}
		return picked
	}
	blocks, holders, groups := len(s.rows.blocks), len(s.rows.holders), len(s.rows.groups)
	switch kind := w.random.IntN(20); {
	case kind < 5:
		return w.newBlock()
	case kind < 7:
		return w.newHolder("h")
	case kind < 10 && blocks > 0:
		i, content := w.random.IntN(blocks), w.content()
		op := func(ref Ref) []Operation { return []Operation{&SetBlockOp{Block: editTarget(ref), Content: content}} }
		return twinOps{fmt.Sprintf("block %d becomes %s", i, content.Kind), op(s.rows.blocks[i].ref), op(s.pages.blocks[i].ref)}
	case kind < 13 && blocks > 0:
		picked := some(blocks)
		place, rows, pages := w.place(s)
		op := func(list []twinBlock, place Placement) []Operation {
			var targets []Target
			for _, i := range picked {
				targets = append(targets, editTarget(list[i].ref))
			}
			return []Operation{&MoveBlocksOp{Blocks: targets, Place: place}}
		}
		return twinOps{fmt.Sprintf("move blocks %v to %s", picked, place), op(s.rows.blocks, rows), op(s.pages.blocks, pages)}
	case kind < 14 && blocks > 0:
		i := w.random.IntN(blocks)
		op := func(ref Ref) []Operation { return []Operation{&DeleteBlocksOp{Blocks: []Target{editTarget(ref)}}} }
		return twinOps{fmt.Sprintf("delete block %d", i), op(s.rows.blocks[i].ref), op(s.pages.blocks[i].ref)}
	case kind < 16 && holders > 0:
		i := w.random.IntN(holders)
		return twinOps{fmt.Sprintf("delete holder %d", i),
			[]Operation{&DeleteRowsOp{Rows: []Target{editTarget(s.rows.holders[i].ref)}}},
			[]Operation{&DeletePageOp{Page: editTarget(s.pages.holders[i].ref)}}}
	case kind < 17 && holders > 0:
		i, title := w.random.IntN(holders), fmt.Sprint("t", w.random.IntN(100))
		holder := s.rows.holders[i]
		return twinOps{fmt.Sprintf("holder %d is called %s", i, title),
			[]Operation{setCellText(holder.ref, w.titleOf(s.rows.groups[holder.group].ref.ID), title)},
			[]Operation{&SetPageTitleOp{Page: editTarget(s.pages.holders[i].ref), Title: title}}}
	case kind < 18 && groups > 0 && groups < 4:
		i := w.random.IntN(groups)
		table := editTarget(s.rows.groups[i].table)
		return twinOps{fmt.Sprintf("copy group %d", i),
			[]Operation{&DuplicateBlocksOp{Blocks: []Target{table}, After: table}},
			[]Operation{&DuplicatePageOp{Page: editTarget(s.pages.groups[i].ref)}}}
	case kind < 19 && groups > 0:
		i := w.random.IntN(groups)
		return twinOps{fmt.Sprintf("delete group %d", i),
			[]Operation{&DeleteBlocksOp{Blocks: []Target{editTarget(s.rows.groups[i].table)}}},
			[]Operation{&DeletePageOp{Page: editTarget(s.pages.groups[i].ref)}}}
	}
	return twinOps{}
}

func TestBodiesAreLikePages(t *testing.T) {
	t.Parallel()
	seeds := *bodyTwinSeeds
	if raceEnabled {
		// One goroutine goes through a history, so more of them show no other race.
		seeds = max(seeds/4, 1)
	}
	for seed := range seeds {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			random := rand.New(rand.NewPCG(seed, 5))
			w := newBodyTwins(t, random)
			// Undo and redo come in runs, as people press the keys.
			for range 70 {
				if w.ended {
					t.Log("the two may differ from here on, after", len(w.log), "steps")
					break
				}
				session := []string{"a", "a", "b"}[random.IntN(3)]
				if random.IntN(3) == 0 {
					for range 1 + random.IntN(4) {
						w.control(session, random.IntN(3) == 0)
					}
					continue
				}
				ops := []twinOps{w.operation()}
				if random.IntN(5) == 0 {
					ops = append(ops, w.operation())
				}
				w.step(session, ops...)
			}
			t.Log(w.rows.seen)
		})
	}
}
