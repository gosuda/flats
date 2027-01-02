package notebook

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// notebookExample has each kind of item, with more than one of most.
type notebookExample struct {
	*checkedStore
	page, other, child       Ref
	list, item, image, table Ref
	database, view           Ref
	title, text, link, tag   Ref
	red, blue                Ref
	rows                     []Ref
}

func newNotebookExample(t *testing.T) *notebookExample {
	t.Helper()
	f := &notebookExample{checkedStore: newCheckedStore(t)}
	f.page, f.other = Ref{ID: vocabID(PageKind, 1), Inc: 1}, Ref{ID: vocabID(PageKind, 2), Inc: 1}
	on := func(page Ref, parent *Target) Placement { return Placement{Page: editTarget(page), Parent: parent} }
	temporary := func(name string) Target { return Target{Tmp: name} }
	list := temporary("list")
	ops := []Operation{
		&CreatePageOp{CreateFields: CreateFields{Ref: "child"}, Parent: &Target{Ref: &f.page}, Title: "Child"},
		&CreateBlockOp{CreateFields: CreateFields{Ref: "list"}, Place: on(f.page, nil), Content: editText(Bullet, "outer")},
		&CreateBlockOp{CreateFields: CreateFields{Ref: "item"}, Place: on(f.page, &list), Content: editText(Bullet, "inner")},
		&CreateBlockOp{CreateFields: CreateFields{Ref: "image"}, Place: on(f.other, nil), Content: Content{Kind: Image, Asset: checkedImages[0], Alt: "alt", Caption: RichText{}}},
		&CreateDatabaseOp{CreateFields: CreateFields{Ref: "db"}, BlockRef: "table", Place: on(f.page, nil), Title: "Things"},
		&CreatePropertyOp{CreateFields: CreateFields{Ref: "text"}, Database: temporary("db"), Definition: PropertyDef{Name: "Text", Type: TextType}},
		&CreatePropertyOp{CreateFields: CreateFields{Ref: "link"}, Database: temporary("db"), Definition: PropertyDef{Name: "Link", Type: URLType}},
		&CreatePropertyOp{CreateFields: CreateFields{Ref: "tag"}, Database: temporary("db"), Definition: PropertyDef{Name: "Tag", Type: SelectType}},
		&CreateOptionOp{CreateFields: CreateFields{Ref: "red"}, Property: temporary("tag"), Name: "red", Color: Blue},
		&CreateOptionOp{CreateFields: CreateFields{Ref: "blue"}, Property: temporary("tag"), Name: "blue", Color: Gray},
	}
	ops = append(ops, &CreateViewOp{CreateFields: CreateFields{Ref: "names"}, Database: temporary("db"), Definition: ViewDef{Name: "Names", Display: Display{Layout: "table", Visible: []Target{temporary("db.title")}, Widths: []Width{}}, Sort: []Sort{}, Filter: []Filter{}}})
	red := temporary("red")
	for i := range 3 {
		ops = append(ops, &CreateRowOp{CreateFields: CreateFields{Ref: fmt.Sprintf("row%d", i)}, Database: temporary("db"), Cells: []CellInput{
			{Property: temporary("db.title"), Value: CellInputValue{Text: new(fmt.Sprintf("Row %d", i))}},
			{Property: temporary("tag"), Value: CellInputValue{Option: &red}},
		}})
	}
	refs := f.must("c", ops...).Refs
	f.child, f.list, f.item, f.image, f.table = refs["child"], refs["list"], refs["item"], refs["image"], refs["table"]
	f.database, f.view, f.title, f.text, f.link, f.tag = refs["db"], refs["db.view"], refs["db.title"], refs["text"], refs["link"], refs["tag"]
	f.red, f.blue = refs["red"], refs["blue"]
	f.rows = []Ref{refs["row0"], refs["row1"], refs["row2"]}
	f.revision()
	return f
}

// must applies an action and requires that each operation is accepted.
func (f *checkedStore) must(session string, ops ...Operation) editResult {
	f.t.Helper()
	result, err := f.apply(session, ops...)
	if err != nil {
		f.t.Fatal(err)
	}
	for i, r := range result.Results {
		if r.Status != "applied" && r.Status != "adjusted" {
			f.t.Fatalf("%s: %+v", ops[i].OperationName(), r)
		}
	}
	return result
}

// refuse applies an action and requires that a limit refuses it.
func (f *checkedStore) refuse(session string, ops ...Operation) {
	f.t.Helper()
	if result, err := f.apply(session, ops...); !refusedByLimit(result, err) {
		f.t.Fatalf("not refused by a limit: %+v %v", result.Results, err)
	}
}

// together makes one unit of the operations.
func together(ops ...Operation) []Operation {
	for _, op := range ops {
		setUnit(op, "unit")
	}
	return ops
}

// current has the incarnation that an undo gave to a deleted item.
func (f *checkedStore) current(ref Ref) Target { return editTarget(f.record(ref.ID).Item.Ref) }

func (f *checkedStore) usage(owner ID, metric string) (value int64) {
	f.t.Helper()
	f.within(func(tx *sql.Tx) error {
		usage, err := measureEditUsage(f.t.Context(), tx)
		value = usage[usageKey{owner, metric}]
		return err
	})
	return value
}

func (f *notebookExample) paragraph(ref string, page Ref, text string) *CreateBlockOp {
	return &CreateBlockOp{CreateFields: CreateFields{Ref: ref}, Place: Placement{Page: editTarget(page)}, Content: editText(Paragraph, text)}
}

// fillBodies puts blocks into the first two rows, in one with a child.
func (f *notebookExample) fillBodies() {
	f.t.Helper()
	toggle := &CreateBlockOp{CreateFields: CreateFields{Ref: "toggle"}, Place: Placement{Page: editTarget(f.rows[0])}, Content: editText(Toggle, "more")}
	child := &CreateBlockOp{CreateFields: CreateFields{Ref: "child"}, Place: Placement{Page: editTarget(f.rows[0]), Parent: &Target{Tmp: "toggle"}}, Content: editText(Paragraph, "inside")}
	f.must("c", f.paragraph("first", f.rows[0], "first"), toggle, child, f.paragraph("second", f.rows[1], "second"))
}

func setCellText(row, property Ref, text string) *SetCellOp {
	return &SetCellOp{Row: editTarget(row), Cell: CellInput{Property: editTarget(property), Value: CellInputValue{Text: &text}}}
}

// Every operation, its undo and its redo leave what the checks of the whole
// notebook expect. A new operation needs an example in editGenerator.
func TestEditChecksEveryOperation(t *testing.T) {
	t.Parallel()
	for i, name := range operationNames(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newNotebookExample(t)
			f.fillBodies()
			g := newEditGenerator(t, rand.New(rand.NewPCG(uint64(i), 9)))
			for range 200 {
				f.within(func(tx *sql.Tx) error { return g.load(t.Context(), tx) })
				op := g.operation(name)
				if op == nil {
					continue
				}
				result, err := f.apply("a", op)
				if err != nil {
					t.Fatal(err)
				}
				if f.count("a", "undo") == 0 || result.Results[0].Status != "applied" && result.Results[0].Status != "adjusted" {
					continue
				}
				if got := f.undo("a", false); got.Applied == 0 || got.Skipped != 0 {
					t.Fatalf("undo: %+v", got)
				}
				if got := f.undo("a", true); got.Applied == 0 || got.Skipped != 0 {
					t.Fatalf("redo: %+v", got)
				}
				return
			}
			t.Fatal("no example was accepted")
		})
	}
}

// Each limit holds at its value, refuses one more, and accepts what is over it
// already as long as it does not grow.
func TestEditLimitsOfItems(t *testing.T) {
	t.Parallel()
	text := func(kind ContentKind) func(*notebookExample, int) Operation {
		return func(f *notebookExample, n int) Operation {
			content := editText(kind, strings.Repeat("가", n))
			if kind == Code {
				content = Content{Kind: Code, Code: strings.Repeat("가", n), Language: "go"}
			}
			return &SetBlockOp{Block: editTarget(f.item), Content: content}
		}
	}
	for _, tc := range []struct {
		name  string
		limit func(*editLimits) *int64
		set   func(*notebookExample, int) Operation
	}{
		{"text", func(l *editLimits) *int64 { return &l.Text }, text(Bullet)},
		{"code", func(l *editLimits) *int64 { return &l.Code }, text(Code)},
		{"language", func(l *editLimits) *int64 { return &l.Name }, func(f *notebookExample, n int) Operation {
			return &SetBlockOp{Block: editTarget(f.item), Content: Content{Kind: Code, Code: "x", Language: strings.Repeat("l", n)}}
		}},
		{"alt", func(l *editLimits) *int64 { return &l.Alt }, func(f *notebookExample, n int) Operation {
			return &SetBlockOp{Block: editTarget(f.image), Content: Content{Kind: Image, Asset: checkedImages[0], Alt: strings.Repeat("a", n), Caption: RichText{}}}
		}},
		{"caption", func(l *editLimits) *int64 { return &l.Text }, func(f *notebookExample, n int) Operation {
			return &SetBlockOp{Block: editTarget(f.image), Content: Content{Kind: Image, Asset: checkedImages[0], Caption: RichText{{Text: strings.Repeat("a", n), Marks: []Mark{}}}}}
		}},
		{"address of a text", func(l *editLimits) *int64 { return &l.URL }, func(f *notebookExample, n int) Operation {
			content := editText(Bullet, "x")
			content.Text[0].Link = &Link{URL: "https://" + strings.Repeat("a", n-8)}
			return &SetBlockOp{Block: editTarget(f.item), Content: content}
		}},
		{"page title", func(l *editLimits) *int64 { return &l.Title }, func(f *notebookExample, n int) Operation {
			return &SetPageTitleOp{Page: editTarget(f.child), Title: strings.Repeat("t", n)}
		}},
		{"database title", func(l *editLimits) *int64 { return &l.Title }, func(f *notebookExample, n int) Operation {
			return &SetDatabaseTitleOp{Database: editTarget(f.database), Title: strings.Repeat("t", n)}
		}},
		{"property name", func(l *editLimits) *int64 { return &l.Name }, func(f *notebookExample, n int) Operation {
			return &SetPropertyOp{Property: editTarget(f.text), Definition: PropertyDef{Name: strings.Repeat("n", n), Type: TextType}}
		}},
		{"option name", func(l *editLimits) *int64 { return &l.Name }, func(f *notebookExample, n int) Operation {
			return &SetOptionOp{Option: editTarget(f.red), Name: strings.Repeat("n", n), Color: Blue}
		}},
		{"view name", func(l *editLimits) *int64 { return &l.Name }, func(f *notebookExample, n int) Operation {
			view := schemaTable(f.title)
			view.Name = strings.Repeat("n", n)
			return &SetViewOp{View: editTarget(f.view), Definition: view}
		}},
		{"cell", func(l *editLimits) *int64 { return &l.Cell }, func(f *notebookExample, n int) Operation {
			return setCellText(f.rows[0], f.text, strings.Repeat("c", n))
		}},
		{"address in a cell", func(l *editLimits) *int64 { return &l.URL }, func(f *notebookExample, n int) Operation {
			return setCellText(f.rows[0], f.link, "https://"+strings.Repeat("a", n-8))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newNotebookExample(t)
			limits := defaultEditLimits()
			f.limits = &limits
			*tc.limit(&limits) = 40
			f.must("a", tc.set(f, 40))
			f.refuse("a", tc.set(f, 41))
			f.refuse("", tc.set(f, 41))
			// The excess from before the action may stay, but not grow.
			*tc.limit(&limits) = 30
			f.refuse("b", tc.set(f, 41))
			f.must("b", tc.set(f, 40))
			f.must("b", tc.set(f, 35))
			f.refuse("b", tc.set(f, 36))
			f.refuse("b", tc.set(f, 34), tc.set(f, 36))
			f.must("b", tc.set(f, 50), tc.set(f, 35))
			// An undo is judged in the same way.
			if got := f.undo("b", false); got.Applied+got.Skipped == 0 {
				t.Fatalf("%+v", got)
			}
			f.undo("a", false)
		})
	}
}

// The numbers of items and the sizes in bytes belong to a page or database.
func TestEditLimitsOfOwners(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		limit func(*editLimits) *int64
		owner func(*notebookExample) (ID, string)
		add   func(*notebookExample, string) Operation
		drop  func(*notebookExample) Operation
	}{
		{"pages", func(l *editLimits) *int64 { return &l.Pages }, func(f *notebookExample) (ID, string) { return "", "pages" },
			func(f *notebookExample, ref string) Operation {
				return &CreatePageOp{CreateFields: CreateFields{Ref: ref}, Title: ref}
			},
			func(f *notebookExample) Operation { return &DeletePageOp{Page: f.current(f.child)} }},
		{"blocks", func(l *editLimits) *int64 { return &l.BlocksPerPage }, func(f *notebookExample) (ID, string) { return f.page.ID, "blocks" },
			func(f *notebookExample, ref string) Operation { return f.paragraph(ref, f.page, "x") },
			func(f *notebookExample) Operation { return &DeleteBlocksOp{Blocks: []Target{f.current(f.item)}} }},
		{"databases", func(l *editLimits) *int64 { return &l.Databases }, func(f *notebookExample) (ID, string) { return "", "databases" },
			func(f *notebookExample, ref string) Operation {
				return &CreateDatabaseOp{CreateFields: CreateFields{Ref: ref}, BlockRef: ref + "block", Place: Placement{Page: editTarget(f.other)}}
			},
			func(f *notebookExample) Operation { return &DeleteBlocksOp{Blocks: []Target{f.current(f.table)}} }},
		{"rows", func(l *editLimits) *int64 { return &l.RowsPerDatabase }, func(f *notebookExample) (ID, string) { return f.database.ID, "rows" },
			func(f *notebookExample, ref string) Operation {
				return &CreateRowOp{CreateFields: CreateFields{Ref: ref}, Database: editTarget(f.database), Cells: []CellInput{}}
			},
			func(f *notebookExample) Operation { return &DeleteRowsOp{Rows: []Target{f.current(f.rows[2])}} }},
		{"properties", func(l *editLimits) *int64 { return &l.PropertiesPerDatabase }, func(f *notebookExample) (ID, string) { return f.database.ID, "properties" },
			func(f *notebookExample, ref string) Operation {
				return &CreatePropertyOp{CreateFields: CreateFields{Ref: ref}, Database: editTarget(f.database), Definition: PropertyDef{Name: ref, Type: TextType}}
			},
			func(f *notebookExample) Operation { return &DeletePropertyOp{Property: f.current(f.link)} }},
		{"options", func(l *editLimits) *int64 { return &l.OptionsPerProperty }, func(f *notebookExample) (ID, string) { return f.tag.ID, "options" },
			func(f *notebookExample, ref string) Operation {
				return &CreateOptionOp{CreateFields: CreateFields{Ref: ref}, Property: editTarget(f.tag), Name: ref, Color: Blue}
			},
			func(f *notebookExample) Operation { return &DeleteOptionOp{Option: f.current(f.blue)} }},
		{"views", func(l *editLimits) *int64 { return &l.ViewsPerDatabase }, func(f *notebookExample) (ID, string) { return f.database.ID, "views" },
			func(f *notebookExample, ref string) Operation {
				return &CreateViewOp{CreateFields: CreateFields{Ref: ref}, Database: editTarget(f.database), Definition: schemaTable(f.title)}
			},
			func(f *notebookExample) Operation { return &DeleteViewOp{View: editTarget(f.view)} }},
		{"bytes of a page", func(l *editLimits) *int64 { return &l.PageBytes }, func(f *notebookExample) (ID, string) { return f.page.ID, "page_bytes" },
			func(f *notebookExample, ref string) Operation { return f.paragraph(ref, f.page, "x") },
			func(f *notebookExample) Operation { return &DeleteBlocksOp{Blocks: []Target{f.current(f.table)}} }},
		{"bytes of a database", func(l *editLimits) *int64 { return &l.DatabaseBytes }, func(f *notebookExample) (ID, string) { return f.database.ID, "database_bytes" },
			func(f *notebookExample, ref string) Operation {
				return &CreateRowOp{CreateFields: CreateFields{Ref: ref}, Database: editTarget(f.database), Cells: []CellInput{}}
			},
			func(f *notebookExample) Operation {
				return &DeleteRowsOp{Rows: []Target{f.current(f.rows[1]), f.current(f.rows[2])}}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newNotebookExample(t)
			owner, metric := tc.owner(f)
			limits := defaultEditLimits()
			f.limits = &limits
			f.must("a", tc.add(f, "one"))
			at := f.usage(owner, metric)
			*tc.limit(&limits) = at
			f.refuse("a", tc.add(f, "two"))
			f.refuse("", tc.add(f, "two"))
			// What comes and what goes in one action count together.
			if metric != "views" {
				for _, first := range []bool{true, false} {
					ops := []Operation{tc.add(f, "three"), tc.drop(f)}
					if first {
						slices.Reverse(ops)
					}
					f.must("b", together(ops...)...)
					if got := f.undo("b", false); got.Applied == 0 || got.Skipped != 0 {
						t.Fatalf("%+v", got)
					}
				}
			}
			// What an earlier action deleted does not count.
			f.must("c", tc.drop(f))
			f.must("c", tc.add(f, "four"))
			for range 2 {
				if got := f.undo("c", false); metric != "views" && (got.Applied == 0 || got.Skipped != 0) {
					t.Fatalf("%+v", got)
				}
			}
			// Over the limit: smaller is accepted, and a refused unit beside
			// it does not count.
			*tc.limit(&limits) = at - 1
			f.refuse("a", tc.add(f, "five"))
			if metric != "views" {
				refused := together(tc.add(f, "six"), &SetPageTitleOp{Page: editTarget(Ref{ID: vocabID(PageKind, 99), Inc: 1})})
				result, err := f.apply("b", append(refused, tc.drop(f))...)
				if err != nil {
					t.Fatal(err)
				}
				requireOutcomes(t, result, "ignored:gone", "ignored:gone", "applied")
				// The undo brings back what was over the limit, but not more
				// than before it.
				*tc.limit(&limits) = 0
				if got := f.undo("b", false); got.Capacity != 1 {
					t.Fatalf("%+v", got)
				}
			}
		})
	}
}

// A block or a database that moves counts for its new page.
func TestEditLimitsAfterMove(t *testing.T) {
	t.Parallel()
	for _, metric := range []string{"blocks", "page_bytes"} {
		t.Run(metric, func(t *testing.T) {
			t.Parallel()
			f := newNotebookExample(t)
			f.must("c", f.paragraph("p", f.other, strings.Repeat("x", 4000)), f.paragraph("q", f.other, "x"))
			limits := defaultEditLimits()
			f.limits = &limits
			limit := &limits.BlocksPerPage
			if metric == "page_bytes" {
				limit = &limits.PageBytes
			}
			to := func(page Ref) *MoveBlocksOp {
				return &MoveBlocksOp{Blocks: []Target{editTarget(f.table)}, Place: Placement{Page: editTarget(page)}}
			}
			*limit = f.usage(f.page.ID, metric)
			if metric == "blocks" {
				*limit = f.usage(f.other.ID, metric)
			}
			f.refuse("a", to(f.other))
			*limit = f.usage(f.page.ID, metric) + f.usage(f.other.ID, metric)
			f.must("a", to(f.other))
			// The page is over the limit now. A row makes it larger.
			*limit = f.usage(f.other.ID, metric) - 1
			row := &CreateRowOp{CreateFields: CreateFields{Ref: "row"}, Database: editTarget(f.database), Cells: []CellInput{}}
			if metric == "page_bytes" {
				f.refuse("b", row)
			} else {
				f.must("b", row)
			}
			f.must("a", to(f.page))
			*limit = math.MaxInt32
			for _, redo := range []bool{false, false, true, true} {
				if got := f.undo("a", redo); got.Applied != 1 || got.Skipped != 0 {
					t.Fatalf("%+v", got)
				}
			}
			*limit = f.usage(f.other.ID, metric)
			if got := f.undo("a", false); got.Capacity != 1 {
				t.Fatalf("%+v", got)
			}
		})
	}
}

// A page over its limit loses a file, and an edit before one on a deleted page
// is synchronized and counted.
func TestEditFilesOfAcceptedOperations(t *testing.T) {
	t.Parallel()
	f := newNotebookExample(t)
	limits := defaultEditLimits()
	f.limits = &limits
	limits.PageBytes = 10
	f.must("a", &DeleteBlocksOp{Blocks: []Target{editTarget(f.item)}})
	f.must("a", &DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}})
	limits = defaultEditLimits()
	f.must("a", &DeletePageOp{Page: editTarget(f.child)})
	result, err := f.apply("a",
		&SetBlockOp{Block: editTarget(f.list), Content: editText(Bullet, "accepted")},
		f.paragraph("late", f.child, "refused"),
		setCellText(f.rows[1], f.text, "accepted"),
		&MovePageOp{Page: editTarget(f.page), Parent: &Target{Ref: &f.child}},
	)
	if err != nil {
		t.Fatal(err)
	}
	requireOutcomes(t, result, "applied", "ignored:gone", "applied", "ignored:gone")
	if got := f.record(f.list.ID).Item.Data.(Block).Content.Text[0].Text; got != "accepted" {
		t.Fatal(got)
	}
}

// Components of one undo are judged against the start of the undo, and one
// that is refused leaves the others alone.
func TestEditLimitsOfUndoComponents(t *testing.T) {
	t.Parallel()
	f := newNotebookExample(t)
	limits := defaultEditLimits()
	f.limits = &limits
	// A code block has no links and no limit of a text, so each block that
	// becomes a paragraph again counts for more.
	paragraphs := func(name string, lengths ...int) *TurnBlocksOp {
		turn := &TurnBlocksOp{Kind: Code}
		for i, length := range lengths {
			block := f.paragraph(fmt.Sprint(name, i), f.page, strings.Repeat("x", length))
			block.Content.Text[0].Link = &Link{URL: "https://example.com/" + strings.Repeat("y", 400)}
			turn.Blocks = append(turn.Blocks, editTarget(f.must("c", block).Refs[block.Ref]))
		}
		return turn
	}
	kinds := func(turn *TurnBlocksOp) (list []ContentKind) {
		for _, block := range turn.Blocks {
			list = append(list, f.record(block.Ref.ID).Item.Data.(Block).Content.Kind)
		}
		return list
	}
	turn := paragraphs("p", 50, 100, 50, 50)
	f.must("a", turn)
	if got := f.lastUndo("a"); len(got.Components) != 4 {
		t.Fatalf("%d components", len(got.Components))
	}
	limits.Text = 60
	if got := f.undo("a", false); got.Applied != 3 || got.Capacity != 1 {
		t.Fatalf("%+v", got)
	}
	if got := kinds(turn); !slices.Equal(got, []ContentKind{Paragraph, Code, Paragraph, Paragraph}) {
		t.Fatal(got)
	}
	// The sum counts: the size of the page has room for two of three links.
	turn = paragraphs("q", 5, 5, 5)
	full := f.usage(f.page.ID, "page_bytes")
	f.must("a", turn)
	limits.PageBytes = full - 200
	if got := f.undo("a", false); got.Applied != 2 || got.Capacity != 1 {
		t.Fatalf("%+v", got)
	}
}

// A page that is over its limit may not grow, but what one component of an undo
// frees is there for the next one, in the same file and in another.
func TestEditLimitsAcrossUndoComponents(t *testing.T) {
	t.Parallel()
	for _, same := range []bool{true, false} {
		t.Run(fmt.Sprintf("same file %t", same), func(t *testing.T) {
			t.Parallel()
			f := newNotebookExample(t)
			choose := func(accept func(ID) bool) Ref {
				for {
					if id := f.newID(BlockKind); accept(*id) {
						return Ref{ID: *id, Inc: Incarnation(f.seq + 1)}
					}
				}
			}
			// Components are undone in the order of the ids.
			last := choose(func(id ID) bool { return id > "b_t" })
			turn := &TurnBlocksOp{Kind: Code}
			var blocks []Operation
			for i := range 7 {
				ref, text := last, ""
				if i < 6 {
					ref = choose(func(id ID) bool { return id < last.ID && (contentBucket(id) == contentBucket(last.ID)) == same })
				} else {
					text = "x"
				}
				block := f.paragraph(fmt.Sprint(i), f.page, text)
				if text == "" {
					block.Content.Text = RichText{}
				} else {
					block.Content.Text[0].Link = &Link{URL: "https://example.com"}
				}
				block.ProposedID = &ref.ID
				blocks = append(blocks, block)
				turn.Blocks = append(turn.Blocks, editTarget(ref))
			}
			f.must("c", blocks...)
			before := f.usage(f.page.ID, "page_bytes")
			f.must("a", turn)
			if after := f.usage(f.page.ID, "page_bytes"); after <= before {
				t.Fatalf("%d bytes became %d; the undo should free some", before, after)
			}
			limits := defaultEditLimits()
			f.limits = &limits
			limits.PageBytes = 10
			if got := f.undo("a", false); got.Applied != 7 || got.Skipped != 0 {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestItemUsage(t *testing.T) {
	t.Parallel()
	link := func(size int) Run {
		return Run{Text: "xy", Marks: []Mark{}, Link: &Link{URL: strings.Repeat("u", size)}}
	}
	record := func(data ItemData) *itemRecord { return &itemRecord{Item: Item{Data: data}, Alive: true} }
	block := record(Block{Content: Content{Kind: Paragraph, Text: RichText{link(MaxURLBytes + 3), link(MaxURLBytes + 4), link(5)}}})
	got := itemUsage(block)
	for metric, want := range map[string]int64{"text": 6, "url": MaxURLBytes + 4, "url_excess": 7} {
		if got[metric] != want {
			t.Errorf("%s: %d, want %d", metric, got[metric], want)
		}
	}
	number := vocabID(PropertyKind, 1)
	row := record(Row{Cells: map[ID]CellValue{number: {Type: NumberType, Value: Decimal("-12.5")}}})
	if got := itemUsage(row); got["cell:"+string(number)] != 5 {
		t.Errorf("a number: %v", got)
	}
}

func (f *checkedStore) lastUndo(session string) (entry undoEntry) {
	f.t.Helper()
	f.within(func(tx *sql.Tx) error {
		rows, err := queryUndoRows(f.t.Context(), tx, `SELECT session,stack,entry_order,components FROM undo WHERE session=? AND stack='undo' ORDER BY entry_order DESC LIMIT 1`, session)
		if err == nil && len(rows) > 0 {
			entry = rows[0].Entry
		}
		return err
	})
	return entry
}

// An undo or an edit that would leave an invalid tree or database is refused,
// although only the changed items are looked at.
func TestEditChecksNamedStructure(t *testing.T) {
	t.Parallel()
	at := func(page Ref, parent *Ref) Placement {
		place := Placement{Page: editTarget(page)}
		if parent != nil {
			place.Parent = &Target{Ref: parent}
		}
		return place
	}
	t.Run("a block moves back and a new child stays", func(t *testing.T) {
		t.Parallel()
		f := newNotebookExample(t)
		f.must("a", &MoveBlocksOp{Blocks: []Target{editTarget(f.list)}, Place: at(f.other, nil)})
		f.must("b", &CreateBlockOp{CreateFields: CreateFields{Ref: "new"}, Place: at(f.other, &f.list), Content: editText(Paragraph, "x")})
		if got := f.undo("a", false); got.Structure != 1 {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("a parent becomes a kind without children", func(t *testing.T) {
		t.Parallel()
		f := newNotebookExample(t)
		f.must("a", &TurnBlocksOp{Blocks: []Target{editTarget(f.item)}, Kind: Toggle})
		f.must("a", &TurnBlocksOp{Blocks: []Target{editTarget(f.item)}, Kind: Bullet})
		f.must("a", &TurnBlocksOp{Blocks: []Target{editTarget(f.item)}, Kind: Code})
		f.must("a", &TurnBlocksOp{Blocks: []Target{editTarget(f.item)}, Kind: Bullet})
		f.must("b", &CreateBlockOp{CreateFields: CreateFields{Ref: "new"}, Place: at(f.page, &f.item), Content: editText(Paragraph, "x")})
		if got := f.undo("a", false); got.Structure != 1 {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("a page comes back into a deleted one", func(t *testing.T) {
		t.Parallel()
		f := newNotebookExample(t)
		f.must("a", &MovePageOp{Page: editTarget(f.child)})
		f.must("b", &DeletePageOp{Page: editTarget(f.page)})
		if got := f.undo("a", false); got.Applied != 0 {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("a circle of pages", func(t *testing.T) {
		t.Parallel()
		f := newNotebookExample(t)
		result, err := f.apply("a", &MovePageOp{Page: editTarget(f.page), Parent: &Target{Ref: &f.child}})
		if err != nil {
			t.Fatal(err)
		}
		requireOutcomes(t, result, "refused:structure")
	})
	t.Run("the last page", func(t *testing.T) {
		t.Parallel()
		f := newNotebookExample(t)
		result, err := f.apply("a", &DeletePageOp{Page: editTarget(f.page)}, &DeletePageOp{Page: editTarget(f.other)})
		if err != nil {
			t.Fatal(err)
		}
		requireOutcomes(t, result, "applied", "refused:last_page")
	})
	t.Run("too deep", func(t *testing.T) {
		t.Parallel()
		f := newNotebookExample(t)
		parent := f.child
		for i := range MaxPageDepth {
			result, err := f.apply("a", &CreatePageOp{CreateFields: CreateFields{Ref: "deep"}, Parent: &Target{Ref: &parent}, Title: "x"})
			if err != nil {
				t.Fatal(err)
			}
			// The child is on the second level.
			if last := i == MaxPageDepth-2; last {
				requireOutcomes(t, result, "refused:structure")
				break
			}
			requireOutcomes(t, result, "applied")
			parent = result.Refs["deep"]
		}
		block := f.item
		for i := range MaxBlockDepth {
			result, err := f.apply("a", &CreateBlockOp{CreateFields: CreateFields{Ref: "deep"}, Place: at(f.page, &block), Content: editText(Bullet, "x")})
			if err != nil {
				t.Fatal(err)
			}
			if last := i == MaxBlockDepth-2; last {
				requireOutcomes(t, result, "refused:structure")
				break
			}
			requireOutcomes(t, result, "applied")
			block = result.Refs["deep"]
		}
	})
	t.Run("a row comes back after its property", func(t *testing.T) {
		t.Parallel()
		for _, change := range []func(*notebookExample) Operation{
			func(f *notebookExample) Operation { return &DeletePropertyOp{Property: editTarget(f.tag)} },
			func(f *notebookExample) Operation { return &DeleteOptionOp{Option: editTarget(f.red)} },
			func(f *notebookExample) Operation {
				return &SetPropertyOp{Property: editTarget(f.tag), Definition: PropertyDef{Name: "Tag", Type: TextType}}
			},
		} {
			f := newNotebookExample(t)
			f.must("a", &DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}})
			f.must("b", change(f))
			if got := f.undo("a", false); got.Structure != 1 {
				t.Fatalf("%s: %+v", change(f).OperationName(), got)
			}
		}
	})
	t.Run("a cell comes back after its property", func(t *testing.T) {
		t.Parallel()
		f := newNotebookExample(t)
		f.must("a", &SetCellOp{Row: editTarget(f.rows[0]), Cell: CellInput{Property: editTarget(f.tag), Value: CellInputValue{Option: &Target{Ref: &f.blue}}}})
		f.must("b", &DeleteOptionOp{Option: editTarget(f.red)})
		if got := f.undo("a", false); got.Applied != 0 {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("a view comes back after its option", func(t *testing.T) {
		t.Parallel()
		f := newNotebookExample(t)
		view := schemaTable(f.title)
		view.Filter = []Filter{{Property: editTarget(f.tag), Op: Is, Value: schemaRaw(editTarget(f.blue))}}
		f.must("c", &SetViewOp{View: editTarget(f.view), Definition: view})
		f.must("a", &SetViewOp{View: editTarget(f.view), Definition: schemaTable(f.title)})
		f.must("b", &DeleteOptionOp{Option: editTarget(f.blue)})
		if got := f.undo("a", false); got.Structure != 1 {
			t.Fatalf("%+v", got)
		}
	})
}

// damage is a direct write to one item, which mostly leaves an invalid notebook.
type damage struct {
	name   string
	id     ID
	change func(*itemRecord)
}

func damaged[T ItemData](name string, item Ref, change func(*T)) damage {
	return damage{name, item.ID, func(r *itemRecord) {
		data := r.Item.Data.(T)
		change(&data)
		r.Item.Data = data
	}}
}

// The checks of a step refuse what the check of the whole notebook refuses. No
// operation leads to most of these states, so the items are written directly.
func TestEditChecksFindDamage(t *testing.T) {
	t.Parallel()
	f := newNotebookExample(t)
	temporary := func(name string) Target { return Target{Tmp: name} }
	red, blue := temporary("red"), temporary("blue")
	refs := f.must("c",
		&CreateDatabaseOp{CreateFields: CreateFields{Ref: "db"}, BlockRef: "table", Place: Placement{Page: editTarget(f.other)}, Title: "Others"},
		&CreatePropertyOp{CreateFields: CreateFields{Ref: "tags"}, Database: temporary("db"), Definition: PropertyDef{Name: "Tags", Type: MultiSelectType}},
		&CreatePropertyOp{CreateFields: CreateFields{Ref: "note"}, Database: temporary("db"), Definition: PropertyDef{Name: "Note", Type: TextType}},
		&CreateOptionOp{CreateFields: CreateFields{Ref: "red"}, Property: temporary("tags"), Name: "red", Color: Blue},
		&CreateOptionOp{CreateFields: CreateFields{Ref: "blue"}, Property: temporary("tags"), Name: "blue", Color: Blue},
		&CreateRowOp{CreateFields: CreateFields{Ref: "row"}, Database: temporary("db"), Cells: []CellInput{{Property: temporary("tags"), Value: CellInputValue{Options: []Target{red, blue}}}}},
	).Refs
	absent := Ref{ID: vocabID(PageKind, 99), Inc: 1}
	filter := func(op Operator, value string, options ...any) func(*View) {
		return func(v *View) {
			v.Definition.Filter = []StoredFilter{{Property: f.tag.ID, Op: op, Value: json.RawMessage(fmt.Sprintf(value, options...))}}
		}
	}
	contains := func(options ...Ref) func(*View) {
		return func(v *View) {
			v.Definition.Filter = []StoredFilter{{Property: refs["tags"].ID, Op: ContainsAllOf, Value: json.RawMessage(fmt.Sprintf(`[{"option":%q},{"option":%q}]`, options[0].ID, options[1].ID))}}
		}
	}
	group := func(property, option Ref) func(*View) {
		return func(v *View) {
			empty := StoredFilter{Property: f.text.ID, Op: IsEmpty}
			v.Definition.Filter = []StoredFilter{{Any: []StoredFilter{empty, {All: []StoredFilter{empty, {Property: property.ID, Op: Is, Value: json.RawMessage(fmt.Sprintf(`{"option":%q}`, option.ID))}}}}}}
		}
	}
	withoutTag := damaged("an order without a property", f.database, func(d *Database) {
		d.PropertyOrder = slices.DeleteFunc(d.PropertyOrder, func(id ID) bool { return id == f.tag.ID })
	})
	gone := func(ref Ref) damage {
		return damage{"no " + string(ref.ID), ref.ID, func(r *itemRecord) { r.Alive, r.DeletedAt = false, f.seq+1 }}
	}
	damages := []damage{
		damaged("a page goes to the top", f.child, func(p *Page) { p.Parent = nil }),
		damaged("a page is its own parent", f.child, func(p *Page) { p.Parent = &f.child.ID }),
		damaged("a circle of pages", f.page, func(p *Page) { p.Parent = &f.child.ID }),
		damaged("a page without its parent", f.child, func(p *Page) { p.Parent = &absent.ID }),
		damaged("a title", f.child, func(p *Page) { p.Title = "x" }),
		damaged("a block leaves its parent", f.item, func(b *Block) { b.Page = f.other.ID }),
		damaged("a block leaves its child", f.list, func(b *Block) { b.Page = f.other.ID }),
		damaged("a block on an absent page", f.image, func(b *Block) { b.Page = absent.ID }),
		damaged("a block goes up", f.item, func(b *Block) { b.Parent = nil }),
		damaged("a parent on another page", f.item, func(b *Block) { b.Parent = &f.image.ID }),
		damaged("a parent without children", f.item, func(b *Block) { b.Parent = &f.table.ID }),
		damaged("a circle of blocks", f.list, func(b *Block) { b.Parent = &f.item.ID }),
		damaged("a parent becomes code", f.list, func(b *Block) { b.Content = Content{Kind: Code, Code: "x"} }),
		damaged("a table becomes code", f.table, func(b *Block) { b.Content = Content{Kind: Code, Code: "x"} }),
		damaged("a table holds another database", f.table, func(b *Block) { b.Content.Database = refs["db"].ID }),
		damaged("a table moves", f.table, func(b *Block) { b.Page = f.other.ID }),
		damaged("a database names an image", f.database, func(d *Database) { d.Block = f.image.ID }),
		damaged("an unordered property", f.database, func(d *Database) { d.PropertyOrder = d.PropertyOrder[:2] }),
		damaged("the title is not first", f.database, func(d *Database) { slices.Reverse(d.PropertyOrder) }),
		damaged("a property of another database in the order", f.database, func(d *Database) { d.PropertyOrder[1] = refs["tags"].ID }),
		damaged("one property too many in the order", f.database, func(d *Database) { d.PropertyOrder = append(d.PropertyOrder, refs["tags"].ID) }),
		withoutTag,
		damaged("an unordered view", f.database, func(d *Database) { d.ViewOrder = d.ViewOrder[:1] }),
		damaged("no view in the order", f.database, func(d *Database) { d.ViewOrder = []ID{} }),
		damaged("a view of another database in the order", f.database, func(d *Database) { d.ViewOrder[0] = refs["db.view"].ID }),
		damaged("a second title", f.text, func(p *Property) { p.Definition.Type = TitleType }),
		damaged("no title", f.title, func(p *Property) { p.Definition.Type = TextType }),
		damaged("a property goes to another database", f.link, func(p *Property) { p.Database = refs["db"].ID }),
		damaged("a select becomes a multi-select", f.tag, func(p *Property) { p.Definition.Type = MultiSelectType }),
		damaged("a used option leaves the order", f.tag, func(p *Property) { p.OptionOrder = []ID{f.blue.ID} }),
		damaged("an unused option leaves the order", f.tag, func(p *Property) { p.OptionOrder = []ID{f.red.ID} }),
		damaged("one of two options leaves the order", refs["tags"], func(p *Property) { p.OptionOrder = []ID{refs["blue"].ID} }),
		damaged("an option of another property in the order", f.tag, func(p *Property) { p.OptionOrder = append(p.OptionOrder, refs["red"].ID) }),
		damaged("an option goes to another property", f.blue, func(o *Option) { o.Property = refs["tags"].ID; o.Name = "third" }),
		damaged("a cell of another database", f.rows[0], func(r *Row) { r.Cells[refs["tags"].ID] = CellValue{Type: MultiSelectType, Value: []ID{refs["red"].ID}} }),
		damaged("a text of another database", f.rows[0], func(r *Row) { r.Cells[refs["note"].ID] = CellValue{Type: TextType, Value: "x"} }),
		damaged("a cell of another type", f.rows[0], func(r *Row) { r.Cells[f.text.ID] = CellValue{Type: URLType, Value: "https://example.com"} }),
		damaged("a cell with another option", f.rows[0], func(r *Row) { r.Cells[f.tag.ID] = CellValue{Type: SelectType, Value: f.blue.ID} }),
		damaged("a cell with an option of another property", f.rows[0], func(r *Row) { r.Cells[f.tag.ID] = CellValue{Type: SelectType, Value: refs["red"].ID} }),
		damaged("a cell with one such option", refs["row"], func(r *Row) {
			r.Cells[refs["tags"].ID] = CellValue{Type: MultiSelectType, Value: []ID{refs["blue"].ID, f.red.ID}}
		}),
		damaged("a row goes to another database", f.rows[1], func(r *Row) { r.Database = refs["db"].ID }),
		damaged("a view shows another property", f.view, func(v *View) { v.Definition.Display.Visible = []ID{refs["tags"].ID} }),
		damaged("a view sorts by another property", f.view, func(v *View) { v.Definition.Sort = []StoredSort{{Property: refs["tags"].ID, Direction: "asc"}} }),
		damaged("a filter with an option", f.view, filter(Is, `{"option":%q}`, f.blue.ID)),
		damaged("a filter with an option of another property", f.view, filter(Is, `{"option":%q}`, refs["red"].ID)),
		damaged("a filter with several options", f.view, filter(IsAnyOf, `[{"option":%q},{"option":%q}]`, f.red.ID, refs["red"].ID)),
		damaged("a filter without a value", f.view, filter(IsEmpty, "")),
		damaged("a filter against an option of another property", f.view, filter(IsNoneOf, `[{"option":%q}]`, refs["red"].ID)),
		damaged("a filter with all of two options", refs["db.view"], contains(refs["red"], refs["blue"])),
		damaged("a filter with all of two options, one of another property", refs["db.view"], contains(refs["red"], f.red)),
		damaged("a group of filters with an option", f.view, group(f.tag, f.blue)),
		damaged("a group of filters with an option of another property", f.view, group(f.tag, refs["red"])),
		damaged("a group of filters with another property", f.view, group(refs["tags"], refs["red"])),
		damaged("a view in groups", f.view, func(v *View) { v.Definition.Display.GroupBy = &f.tag.ID }),
		damaged("a view in groups of texts", f.view, func(v *View) { v.Definition.Display.GroupBy = &f.text.ID }),
		damaged("a view in groups of another property", f.view, func(v *View) { v.Definition.Display.GroupBy = new(refs["tags"].ID) }),
		damaged("a width of another property", f.view, func(v *View) {
			v.Definition.Display.Widths = []StoredWidth{{Property: refs["tags"].ID, PX: 200}}
		}),
		damaged("a view goes to another database", f.view, func(v *View) { v.Database = refs["db"].ID }),
	}
	for _, ref := range []Ref{f.page, f.other, f.child, f.list, f.item, f.image, f.table, f.database, f.view, f.title, f.text, f.tag, f.red, f.blue, f.rows[0], refs["table"], refs["db"], refs["db.view"], refs["tags"], refs["red"], refs["row"]} {
		damages = append(damages, gone(ref))
	}
	outcomes := map[string]int{}
	try := func(tx *sql.Tx, list ...damage) (err error) {
		ctx := t.Context()
		if err := execute(ctx, tx, `SAVEPOINT damage`); err != nil {
			return err
		}
		defer func() { err = errors.Join(err, execute(ctx, tx, `ROLLBACK TO damage`, `RELEASE damage`)) }()
		e := &edit{ctx: ctx, tx: tx, seq: f.seq + 1}
		e.startStep()
		var names []string
		for _, damage := range list {
			names = append(names, damage.name)
			before, err := loadRecord(ctx, tx, damage.id)
			if err != nil {
				return err
			}
			record, err := loadRecord(ctx, tx, damage.id) // shares nothing with the first
			if err != nil {
				return err
			}
			damage.change(&record)
			if err := e.put(&before, record); err != nil {
				return fmt.Errorf("%s: %w", names, err)
			}
		}
		describe := func(err error) string {
			var failure *editFailure
			switch {
			case err == nil:
				return "valid"
			case errors.As(err, &failure):
				return failure.Reason
			}
			return "error"
		}
		want := describe(cmp.Or(e.validateStructure(), e.validateDatabases()))
		if got := describe(e.finishStep()); got != want {
			t.Errorf("%s: %s, want %s", names, got, want)
		}
		outcomes[want]++
		return nil
	}
	random := rand.New(rand.NewPCG(1, 361))
	const pairs = 400
	f.within(func(tx *sql.Tx) error {
		for _, damage := range damages {
			if err := try(tx, damage); err != nil {
				return err
			}
		}
		// Only a cell still names the property.
		if err := try(tx, withoutTag, gone(f.tag)); err != nil {
			return err
		}
		for range pairs {
			first, second := damages[random.IntN(len(damages))], damages[random.IntN(len(damages))]
			if first.id == second.id {
				continue
			}
			if err := try(tx, first, second); err != nil {
				return err
			}
		}
		return nil
	})
	if outcomes["valid"] < pairs/40 || outcomes["structure"] < pairs/4 {
		t.Errorf("%v", outcomes)
	}
	t.Log(outcomes)
}

// The state before is the real one also when an undo buries a name for a
// moment, and when neighbours are pushed apart.
func TestEditKeepsStateBefore(t *testing.T) {
	t.Parallel()
	f := newNotebookExample(t)
	long := strings.Repeat("n", 40)
	f.must("a", &SetPropertyOp{Property: editTarget(f.text), Definition: PropertyDef{Name: long, Type: TextType}})
	f.must("a", &SetOptionOp{Option: editTarget(f.red), Name: long, Color: Blue})
	limits := defaultEditLimits()
	f.limits = &limits
	limits.Name = 20
	// Names that are over the limit may come back only from longer ones.
	f.must("a", &SetOptionOp{Option: editTarget(f.red), Name: long[:30], Color: Blue})
	if got := f.undo("a", false); got.Capacity != 1 {
		t.Fatalf("%+v", got)
	}
	f.must("b", &SetOptionOp{Option: editTarget(f.blue), Name: "short", Color: Blue}, &SetPropertyOp{Property: editTarget(f.text), Definition: PropertyDef{Name: long[:35], Type: TextType}})
	limits.Name = 34
	if got := f.undo("b", false); got.Capacity != 1 {
		t.Fatalf("%+v", got)
	}
	if got := f.undo("b", false); got.Applied != 1 {
		t.Fatalf("%+v", got)
	}
	limits = defaultEditLimits()
	f.must("a", &DeletePropertyOp{Property: editTarget(f.tag)})
	limits.Name = 20
	if got := f.undo("a", false); got.Capacity != 1 {
		t.Fatalf("%+v", got)
	}
	limits = defaultEditLimits()

	// A key between these two would be longer than keys may be.
	adjacent := func(kind Kind, a, b Ref) {
		f.within(func(tx *sql.Tx) error {
			for ref, position := range map[Ref]string{a: "V" + strings.Repeat("z", MaxPositionBytes-1), b: "W"} {
				record, err := loadRecord(f.t.Context(), tx, ref.ID)
				if err != nil {
					return err
				}
				if kind == RowKind {
					data := record.Item.Data.(Row)
					data.Position = position
					record.Item.Data = data
				} else {
					data := record.Item.Data.(Block)
					data.Position = position
					record.Item.Data = data
				}
				if err := putRecord(f.t.Context(), tx, record); err != nil {
					return err
				}
			}
			return syncContentFiles(f.t.Context(), tx, f.seq)
		})
	}
	places := func(refs ...Ref) (list []string) {
		for _, ref := range refs {
			switch data := f.record(ref.ID).Item.Data.(type) {
			case Row:
				list = append(list, data.Position)
			case Block:
				list = append(list, data.Position)
			}
		}
		return list
	}
	adjacent(RowKind, f.rows[0], f.rows[1])
	before := places(f.rows[0], f.rows[1])
	f.must("a", &CreateRowOp{CreateFields: CreateFields{Ref: "between"}, Database: editTarget(f.database), Cells: []CellInput{}, Before: &Target{Ref: &f.rows[1]}})
	if slices.Equal(before, places(f.rows[0], f.rows[1])) {
		t.Fatal("the rows were not pushed apart")
	}
	f.undo("a", false)
	adjacent(BlockKind, f.list, f.table)
	before = places(f.list, f.table)
	f.must("a", &MoveBlocksOp{Blocks: []Target{editTarget(f.image)}, Place: Placement{Page: editTarget(f.page), Before: &Target{Ref: &f.table}}})
	if slices.Equal(before, places(f.list, f.table)) {
		t.Fatal("the blocks were not pushed apart")
	}
	f.undo("a", false)
}
