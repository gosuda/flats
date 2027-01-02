package notebook

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// checkedStore applies edits and compares every result with the functions of
// oracle_test.go, which look at the whole notebook.
type checkedStore struct {
	*undoTestStore
	proposer
	limits *editLimits
	typing *Ref // the block in which a person types without a pause
	seen   map[string]int
}

var checkedImages = []string{strings.Repeat("a", 64), strings.Repeat("b", 64)}

func addCheckedImages(ctx context.Context, tx *sql.Tx) error {
	for _, hash := range checkedImages {
		if _, err := tx.ExecContext(ctx, `INSERT INTO assets(hash,mime,width,height,bytes,live_refs,deleted_refs,protected_until) VALUES(?,'image/png',1,1,99,0,0,0)`, hash); err != nil {
			return err
		}
	}
	return nil
}

func newCheckedStore(t *testing.T) *checkedStore {
	t.Helper()
	if raceEnabled {
		t.Skip("one goroutine edits and compares a store of its own")
	}
	f := &checkedStore{undoTestStore: newUndoTestStore(t), seen: map[string]int{}}
	f.within(func(tx *sql.Tx) error {
		if err := addCheckedImages(t.Context(), tx); err != nil {
			return err
		}
		if err := syncContentFiles(t.Context(), tx, 1); err != nil {
			return err
		}
		_, err := recordOutbox(t.Context(), tx, "created", "", "", nil, f.now, true)
		return err
	})
	return f
}

func (f *checkedStore) within(fn func(*sql.Tx) error) {
	f.t.Helper()
	if err := f.s.transaction(f.t.Context(), fn); err != nil {
		f.t.Fatal(err)
	}
}

func execute(ctx context.Context, tx *sql.Tx, queries ...string) error {
	for _, query := range queries {
		if _, err := tx.ExecContext(ctx, query); err != nil {
			return err
		}
	}
	return nil
}

// notebookFiles lists every row of files as the next revision depends on it.
func notebookFiles(ctx context.Context, tx *sql.Tx) (string, error) {
	var list string
	err := tx.QueryRowContext(ctx, `SELECT coalesce(group_concat(line,char(10)),'') FROM (SELECT path||' '||coalesce(page,'-')||' '||bytes||' '||hash||' '||(dirty_seq<>'0') AS line FROM files ORDER BY path)`).Scan(&list)
	return list, err
}

func notebookItems(ctx context.Context, tx *sql.Tx) (string, error) {
	var list strings.Builder
	err := visitHistoryRecords(ctx, tx, func(record itemRecord) error {
		data, err := json.Marshal(record)
		list.Write(append(data, '\n'))
		return err
	})
	return list.String(), err
}

func firstDifference(a, b string) string {
	left, right := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := range max(len(left), len(right)) {
		var x, y string
		if i < len(left) {
			x = left[i]
		}
		if i < len(right) {
			y = right[i]
		}
		if x != y {
			return fmt.Sprintf("line %d\n %s\n %s", i, x, y)
		}
	}
	return ""
}

// checkWhole fails if a full synchronization would repair a content file or
// if the whole notebook is not valid.
func checkWhole(ctx context.Context, tx *sql.Tx, seq Sequence) error {
	e := &edit{ctx: ctx, tx: tx, seq: seq}
	if err := e.validateStructure(); err != nil {
		return fmt.Errorf("structure: %w", err)
	}
	if err := e.validateDatabases(); err != nil {
		return fmt.Errorf("databases: %w", err)
	}
	before, err := notebookFiles(ctx, tx)
	if err != nil {
		return err
	}
	if err := execute(ctx, tx, `SAVEPOINT check_whole`); err != nil {
		return err
	}
	if err := syncContentFiles(ctx, tx, seq); err != nil {
		return err
	}
	after, err := notebookFiles(ctx, tx)
	if err != nil {
		return err
	}
	if before != after {
		return fmt.Errorf("content files are not up to date: %s", firstDifference(before, after))
	}
	return execute(ctx, tx, `ROLLBACK TO check_whole`, `RELEASE check_whole`)
}

func refusedByLimit(result editResult, err error) bool {
	var failure *editFailure
	if errors.As(err, &failure) {
		return failure.Reason == "item_limit"
	}
	return len(result.Results) > 0 && !slices.ContainsFunc(result.Results, func(r operationResult) bool { return r.Reason != "item_limit" })
}

func withoutLimits() *editLimits {
	const none = math.MaxInt64
	return &editLimits{none, none, none, none, none, none, none, none, none, none, none, none, none, none, none, none}
}

// proposer fills in what a page sends along with its operations.
type proposer struct{ ids uint64 }

// newID makes the same ids in each run, so that a failing seed fails again.
func (f *proposer) newID(kind Kind) *ID {
	f.ids++
	sum := sha256.Sum256(binary.BigEndian.AppendUint64(nil, f.ids))
	return new(ID(kindPrefixes[kind] + idEncoding.EncodeToString(sum[:16])))
}

// propose adds the ids of new items, the version that a new text replaces and
// the confirmation of a new type.
func (f *proposer) propose(ctx context.Context, tx *sql.Tx, seq Sequence, ops []Operation) error {
	names := 0
	for _, op := range ops {
		if fields := reflect.ValueOf(op).Elem().FieldByName("ProposedID"); fields.IsValid() && fields.IsNil() {
			fields.Set(reflect.ValueOf(f.newID(Kind(strings.TrimPrefix(op.OperationName(), "create_")))))
		}
		switch op := op.(type) {
		case *CreateDatabaseOp:
			op.BlockProposedID, op.TitlePropertyProposedID, op.ViewProposedID = f.newID(BlockKind), f.newID(PropertyKind), f.newID(ViewKind)
		case *SetBlockOp:
			op.BaseV = new(Version(1))
			if op.Block.Ref == nil {
				continue
			}
			record, err := loadRecord(ctx, tx, op.Block.Ref.ID)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			version, err := record.Item.GroupVersion(ContentGroup)
			if err != nil {
				return err
			}
			op.BaseV = &version
		case *SetPropertyOp:
			e := &edit{ctx: ctx, tx: tx, seq: seq, browser: true, refs: map[string]Ref{}}
			preview, err := e.previewProperty(op)
			var failure *editFailure
			if err != nil && !errors.As(err, &failure) {
				return err
			}
			op.ConfirmedPreview = &preview.Token
		case *MarkdownToBlocksOp:
			// The examples have one block in each line with text.
			op.ProposedIDs = []ProposedItem{}
			for line := range strings.Lines(op.Markdown) {
				if strings.TrimSpace(line) != "" {
					names++
					op.ProposedIDs = append(op.ProposedIDs, ProposedItem{Ref: fmt.Sprintf("$md%d", names), ProposedID: *f.newID(BlockKind)})
				}
			}
		}
	}
	return nil
}

// apply runs one action of a person, or a call of an agent without a session.
func (f *checkedStore) apply(session string, ops ...Operation) (result editResult, outcome error) {
	f.t.Helper()
	f.seq++
	pause := 2 * time.Second
	if f.typing != nil {
		pause = time.Millisecond
	}
	f.now = f.now.Add(pause)
	ctx := f.t.Context()
	limits := defaultEditLimits()
	if f.limits != nil {
		limits = *f.limits
	}
	opts := editOptions{Browser: session != "", Session: session, Seq: f.seq, Now: f.now, Limits: &limits}
	if f.typing != nil && opts.Browser {
		opts.ActionID, opts.TypingBlock = "typing", f.typing
	}
	f.within(func(tx *sql.Tx) error {
		before, err := measureEditUsage(ctx, tx)
		if err != nil {
			return err
		}
		items, err := notebookItems(ctx, tx)
		if err != nil {
			return err
		}
		files, err := notebookFiles(ctx, tx)
		if err != nil {
			return err
		}
		if opts.Browser {
			if err := f.propose(ctx, tx, f.seq, ops); err != nil {
				return err
			}
		}
		if err := execute(ctx, tx, `SAVEPOINT checked_edit`); err != nil {
			return err
		}
		result, outcome = applyEdit(ctx, tx, opts, ops)
		var failure *editFailure
		if outcome != nil && !errors.As(outcome, &failure) {
			return outcome
		}
		limited := refusedByLimit(result, outcome)
		switch {
		case limited:
			f.seen["limited"]++
		case outcome != nil:
			f.seen["refused"]++
		default:
			f.seen["accepted"]++
			for i, r := range result.Results {
				f.seen[ops[i].OperationName()+" "+r.Status]++
			}
			if err := checkEditUsage(ctx, tx, before, &limits); err != nil {
				return fmt.Errorf("accepted over a limit: %w (%+v)", err, err)
			}
		}
		if limited || outcome != nil {
			if now, err := notebookItems(ctx, tx); err != nil || now != items {
				return fmt.Errorf("refused edit changed items: %v %s", err, firstDifference(items, now))
			}
			if now, err := notebookFiles(ctx, tx); err != nil || now != files {
				return fmt.Errorf("refused edit changed files: %v %s", err, firstDifference(files, now))
			}
		}
		if limited {
			if err := f.refusedRightly(tx, before, opts, ops); err != nil {
				return err
			}
			if err := execute(ctx, tx, `ROLLBACK TO checked_edit`); err != nil {
				return err
			}
		}
		if err := execute(ctx, tx, `RELEASE checked_edit`); err != nil {
			return err
		}
		if err := checkWhole(ctx, tx, f.seq); err != nil {
			return err
		}
		return setSequence(ctx, tx, f.seq)
	})
	return result, outcome
}

// refusedRightly applies the same edit without limits and expects the check of
// the whole notebook to refuse it. New ids are random, and with them the
// number of files, so each new item can make two bytes of difference.
func (f *checkedStore) refusedRightly(tx *sql.Tx, before editUsage, opts editOptions, ops []Operation) error {
	ctx := f.t.Context()
	count := func() (n int64, err error) {
		err = tx.QueryRowContext(ctx, `SELECT count(*) FROM items`).Scan(&n)
		return n, err
	}
	old, err := count()
	if err != nil {
		return err
	}
	strict := *opts.Limits
	opts.Limits = withoutLimits()
	if _, err := applyEdit(ctx, tx, opts, ops); err != nil {
		return fmt.Errorf("the same edit without limits: %w", err)
	}
	all, err := count()
	if err != nil {
		return err
	}
	strict.PageBytes = max(0, strict.PageBytes-2*(all-old))
	strict.DatabaseBytes = max(0, strict.DatabaseBytes-2*(all-old))
	if err := checkEditUsage(ctx, tx, before, &strict); err == nil {
		return fmt.Errorf("refused below every limit")
	}
	return nil
}

// undo reverses the last action of a session and compares the outcome with
// wholeUndo.
func (f *checkedStore) undo(session string, redo bool) undoSummary {
	f.t.Helper()
	f.seq++
	f.now = f.now.Add(2 * time.Second)
	ctx := f.t.Context()
	opts := editOptions{Browser: true, Session: session, Seq: f.seq, Now: f.now, Limits: f.limits}
	var got undoSummary
	f.within(func(tx *sql.Tx) error {
		if err := execute(ctx, tx, `SAVEPOINT checked_undo`); err != nil {
			return err
		}
		want, err := wholeUndo(ctx, tx, opts, redo)
		if err != nil {
			return err
		}
		items, err := notebookItems(ctx, tx)
		if err != nil {
			return err
		}
		if err := execute(ctx, tx, `ROLLBACK TO checked_undo`, `RELEASE checked_undo`); err != nil {
			return err
		}
		if got, err = undoEdit(ctx, tx, opts, redo); err != nil {
			return err
		}
		counts := func(s undoSummary) [6]int {
			return [6]int{s.Applied, s.Skipped, s.LaterEdits, s.Missing, s.Structure, s.Capacity}
		}
		if counts(got) != counts(want) {
			return fmt.Errorf("undo applied, skipped, later, missing, structure, capacity: %v, want %v", counts(got), counts(want))
		}
		now, err := notebookItems(ctx, tx)
		if err != nil {
			return err
		}
		if now != items {
			return fmt.Errorf("undo leaves other items: %s", firstDifference(items, now))
		}
		if err := checkWhole(ctx, tx, f.seq); err != nil {
			return err
		}
		return setSequence(ctx, tx, f.seq)
	})
	f.seen["undo applied"] += got.Applied
	f.seen["undo structure"] += got.Structure
	f.seen["undo capacity"] += got.Capacity
	return got
}

// wholeUndo applies the components of an undo and checks the whole notebook
// after each of them.
func wholeUndo(ctx context.Context, tx *sql.Tx, opts editOptions, redo bool) (undoSummary, error) {
	summary := undoSummary{}
	if err := closeUndoAction(ctx, tx, opts.Session, ""); err != nil {
		return summary, err
	}
	stack := "undo"
	if redo {
		stack = "redo"
	}
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT components FROM undo WHERE session=? AND stack=? ORDER BY entry_order DESC LIMIT 1`, opts.Session, stack).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return summary, nil
	}
	if err != nil {
		return summary, err
	}
	var entry undoEntry
	if err := json.Unmarshal([]byte(raw), &entry); err != nil {
		return summary, err
	}
	start, missing := map[ID]itemRecord{}, map[ID]bool{}
	for _, component := range entry.Components {
		for _, part := range component.Parts {
			id := part.Written.Item.ID()
			record, err := loadRecord(ctx, tx, id)
			if errors.Is(err, sql.ErrNoRows) {
				missing[id] = true
			} else if err != nil {
				return summary, err
			} else {
				start[id] = record
			}
		}
	}
	reasons := make([]string, len(entry.Components))
	for i, component := range entry.Components {
		if reasons[i], err = undoGuard(ctx, tx, component, start, missing); err != nil {
			return summary, err
		}
	}
	before, err := measureEditUsage(ctx, tx)
	if err != nil {
		return summary, err
	}
	e := &edit{ctx: ctx, tx: tx, seq: opts.Seq, session: opts.Session, browser: true, refs: map[string]Ref{}}
	for i, component := range entry.Components {
		if reasons[i] == "" {
			if err := execute(ctx, tx, `SAVEPOINT whole_component`); err != nil {
				return summary, err
			}
			e.changes, e.dbLineage = map[ID]itemChange{}, map[ID]undoAggregate{}
			e.pageBefore, e.oldPlaces = map[ID]Version{}, map[ID]Item{}
			err := applyUndoComponent(e, component)
			if err == nil {
				err = e.validateStructure()
			}
			if err == nil {
				err = e.validateDatabases()
			}
			if err == nil {
				err = checkEditUsage(ctx, tx, before, opts.Limits)
			}
			var failure *editFailure
			var constraint *sqlite.Error
			if errors.As(err, &failure) && failure.Reason == "item_limit" {
				reasons[i] = "capacity"
			} else if failure != nil || errors.As(err, &constraint) && constraint.Code()&0xff == sqlite3.SQLITE_CONSTRAINT {
				reasons[i] = "structure"
			} else if err != nil {
				return summary, err
			}
			if reasons[i] != "" {
				if err := execute(ctx, tx, `ROLLBACK TO whole_component`); err != nil {
					return summary, err
				}
			}
			if err := execute(ctx, tx, `RELEASE whole_component`); err != nil {
				return summary, err
			}
		}
		switch reasons[i] {
		case "":
			summary.Applied++
			continue
		case "later":
			summary.LaterEdits++
		case "missing":
			summary.Missing++
		case "structure":
			summary.Structure++
		case "capacity":
			summary.Capacity++
		}
		summary.Skipped++
	}
	return summary, nil
}

// revision records one, so that nothing is dirty.
func (f *checkedStore) revision() {
	f.t.Helper()
	f.within(func(tx *sql.Tx) error {
		_, err := recordOutbox(f.t.Context(), tx, "person", "", "", nil, f.now, false)
		return err
	})
}

// limitsAround sets limits that the notebook has reached or nearly reached, or
// that it is already over.
func (f *checkedStore) limitsAround(random *rand.Rand, over bool) {
	f.t.Helper()
	largest := map[string]int64{}
	f.within(func(tx *sql.Tx) error {
		usage, err := measureEditUsage(f.t.Context(), tx)
		for key, value := range usage {
			metric, _, _ := strings.Cut(key.Metric, ":")
			largest[metric] = max(largest[metric], value)
		}
		return err
	})
	limit := func(metric string, spare int64) int64 {
		if over && random.IntN(2) == 0 {
			return random.Int64N(largest[metric] + 1)
		}
		return largest[metric] + random.Int64N(spare+1)
	}
	f.limits = &editLimits{
		Pages: limit("pages", 2), BlocksPerPage: limit("blocks", 3), PageBytes: limit("page_bytes", 900),
		Text: limit("text", 20), Code: limit("code", 20), Alt: limit("alt", 10), Title: limit("title", 6),
		Databases: limit("databases", 1), RowsPerDatabase: limit("rows", 3), PropertiesPerDatabase: limit("properties", 2),
		OptionsPerProperty: limit("options", 2), ViewsPerDatabase: limit("views", 2), DatabaseBytes: limit("database_bytes", 400),
		Cell: limit("cell", 12), Name: limit("name", 4), URL: limit("url", 20),
	}
}

// editGenerator makes random operations for the notebook as it is.
type editGenerator struct {
	random *rand.Rand
	items  map[Kind][]itemRecord
	names  []string
	n      int
}

func newEditGenerator(t *testing.T, random *rand.Rand) *editGenerator {
	return &editGenerator{random: random, names: operationNames(t)}
}

var operationCase = regexp.MustCompile(`case "([a-z_]+)":\n\t\treturn &`)

// operationNames reads the operations from the function that decodes them, so
// that a new one is not forgotten here.
func operationNames(t *testing.T) []string {
	t.Helper()
	source, err := os.ReadFile("operation_decode.go")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, match := range operationCase.FindAllStringSubmatch(string(source), -1) {
		if match[1] != "undo" && match[1] != "redo" {
			names = append(names, match[1])
		}
	}
	if len(names) < 30 {
		t.Fatalf("found only %d operations", len(names))
	}
	return names
}

func (g *editGenerator) load(ctx context.Context, tx *sql.Tx) error {
	g.items = map[Kind][]itemRecord{}
	return visitHistoryRecords(ctx, tx, func(record itemRecord) error {
		// Now and then a deleted item is a target too.
		if record.Alive || g.random.IntN(30) == 0 {
			g.items[record.Item.Kind()] = append(g.items[record.Item.Kind()], record)
		}
		return nil
	})
}

func (g *editGenerator) one(kind Kind, accept func(itemRecord) bool) (itemRecord, bool) {
	list := g.items[kind]
	if accept != nil {
		list = slices.DeleteFunc(slices.Clone(list), func(r itemRecord) bool { return !accept(r) })
	}
	if len(list) == 0 {
		return itemRecord{}, false
	}
	return list[g.random.IntN(len(list))], true
}

func (g *editGenerator) target(kind Kind) Target {
	record, ok := g.one(kind, nil)
	if !ok {
		return editTarget(Ref{ID: vocabID(kind, 200), Inc: 1})
	}
	return editTarget(record.Item.Ref)
}

func (g *editGenerator) maybe(kind Kind, accept func(itemRecord) bool) *Target {
	record, ok := g.one(kind, accept)
	if !ok || g.random.IntN(2) == 0 {
		return nil
	}
	target := editTarget(record.Item.Ref)
	return &target
}

func (g *editGenerator) some(kind Kind, accept func(itemRecord) bool) []Target {
	targets := []Target{}
	for range 1 + g.random.IntN(3) {
		if record, ok := g.one(kind, accept); ok && !slices.ContainsFunc(targets, func(t Target) bool { return t.Ref.ID == record.Item.ID() }) {
			targets = append(targets, editTarget(record.Item.Ref))
		}
	}
	return targets
}

func (g *editGenerator) word(length int) string {
	return strings.Repeat(string(rune('a'+g.random.IntN(4))), 1+g.random.IntN(length))
}

func (g *editGenerator) created() CreateFields {
	g.n++
	return CreateFields{Ref: fmt.Sprintf("new%d", g.n)}
}

func (g *editGenerator) content() Content {
	kinds := []ContentKind{Paragraph, Paragraph, Heading1, Bullet, Toggle, Quote, Callout, Code, Divider, Image, PageLink}
	kind := kinds[g.random.IntN(len(kinds))]
	switch kind {
	case Code:
		return Content{Kind: Code, Code: g.word(40), Language: g.word(4)}
	case Divider:
		return Content{Kind: Divider}
	case Image:
		return Content{Kind: Image, Asset: checkedImages[g.random.IntN(2)], Alt: g.word(12), Caption: RichText{{Text: g.word(20), Marks: []Mark{}}}}
	case PageLink:
		return Content{Kind: PageLink, Target: g.target(PageKind).Ref.ID}
	}
	content := editText(kind, g.word(60))
	if g.random.IntN(4) == 0 {
		content.Text[0].Link = &Link{URL: "https://example.com/" + g.word(30)}
	}
	return content
}

func onPage(page ID) func(itemRecord) bool {
	return func(r itemRecord) bool { return r.Item.Data.(Block).Page == page }
}

func inDatabase(database ID) func(itemRecord) bool {
	return func(r itemRecord) bool {
		switch data := r.Item.Data.(type) {
		case Property:
			return data.Database == database
		case Row:
			return data.Database == database
		case View:
			return data.Database == database
		}
		return false
	}
}

func (g *editGenerator) placement() Placement {
	page := g.target(PageKind)
	if row, ok := g.one(RowKind, nil); ok && g.random.IntN(3) == 0 {
		page = editTarget(row.Item.Ref)
	}
	place := Placement{Page: page, Parent: g.maybe(BlockKind, func(r itemRecord) bool {
		return onPage(page.Ref.ID)(r) && r.Item.Data.(Block).Content.Kind.HoldsChildren()
	})}
	siblings := func(r itemRecord) bool {
		parent := r.Item.Data.(Block).Parent
		return onPage(page.Ref.ID)(r) && (place.Parent == nil && parent == nil || place.Parent != nil && parent != nil && *parent == place.Parent.Ref.ID)
	}
	if place.Before = g.maybe(BlockKind, siblings); place.Before == nil {
		place.After = g.maybe(BlockKind, siblings)
	}
	return place
}

func (g *editGenerator) definition() PropertyDef {
	types := []PropertyType{TextType, NumberType, SelectType, SelectType, MultiSelectType, DateType, CheckboxType, URLType}
	definition := PropertyDef{Name: g.word(5), Type: types[g.random.IntN(len(types))]}
	if definition.Type == NumberType {
		definition.Format = PlainFormat
	}
	return definition
}

func (g *editGenerator) cell(database ID) (CellInput, bool) {
	record, ok := g.one(PropertyKind, inDatabase(database))
	if !ok {
		return CellInput{}, false
	}
	property := record.Item.Data.(Property)
	input := CellInput{Property: editTarget(record.Item.Ref), Value: CellInputValue{Null: true}}
	text := func(s string) { input.Value = CellInputValue{Text: &s} }
	options := g.some(OptionKind, func(r itemRecord) bool { return r.Item.Data.(Option).Property == record.Item.ID() })
	switch property.Definition.Type {
	case TitleType, TextType:
		text(g.word(30))
	case NumberType:
		text(fmt.Sprint(g.random.IntN(100000)))
	case DateType:
		text("2027-01-0" + fmt.Sprint(1+g.random.IntN(9)))
	case URLType:
		text("https://example.com/" + g.word(20))
	case CheckboxType:
		checked := g.random.IntN(2) == 0
		input.Value = CellInputValue{Bool: &checked}
	case SelectType:
		if len(options) > 0 {
			input.Value = CellInputValue{Option: &options[0]}
		}
	case MultiSelectType:
		input.Value = CellInputValue{Options: options}
	}
	return input, true
}

// condition is a filter on a property, with an operator of its type.
func (g *editGenerator) condition(property itemRecord) Filter {
	filter := Filter{Property: editTarget(property.Item.Ref), Op: []Operator{IsEmpty, IsNotEmpty}[g.random.IntN(2)]}
	pick := func(value any, ops ...Operator) {
		filter.Op, filter.Value = ops[g.random.IntN(len(ops))], schemaRaw(value)
	}
	options := g.some(OptionKind, func(r itemRecord) bool { return r.Item.Data.(Option).Property == property.Item.ID() })
	several := g.random.IntN(2) == 0
	switch typ := property.Item.Data.(Property).Definition.Type; typ {
	case TitleType, TextType, URLType:
		if several {
			pick(g.word(6), Is, IsNot, Contains, DoesNotContain)
		}
	case NumberType:
		pick("50000", Equal, NotEqual, Less, LessEqual, Greater, GreaterEqual)
		if several {
			pick([]string{"1", "50000"}, IsBetween)
		}
	case DateType:
		switch g.random.IntN(3) {
		case 0:
			pick("2027-01-05", Is, Before, After, OnOrBefore, OnOrAfter)
		case 1:
			pick([]string{"2027-01-02", "2027-01-05"}, IsBetween)
		default:
			pick(map[string]int{"past_days": 1 + g.random.IntN(30)}, IsRelative)
		}
	case CheckboxType:
		filter.Op = []Operator{IsChecked, IsNotChecked}[g.random.IntN(2)]
	case SelectType, MultiSelectType:
		switch {
		case len(options) == 0:
		case typ == SelectType && several:
			pick(options, IsAnyOf, IsNoneOf)
		case typ == SelectType:
			pick(options[0], Is, IsNot)
		case several:
			pick(options, ContainsAnyOf, ContainsAllOf, ContainsNoneOf)
		default:
			pick(options[0], Contains, DoesNotContain)
		}
	}
	return filter
}

func (g *editGenerator) view(database ID) ViewDef {
	view := ViewDef{Name: g.word(6), Display: Display{Layout: "table", Visible: []Target{}, Widths: []Width{}}, Sort: []Sort{}, Filter: []Filter{}}
	ofType := func(typ PropertyType) func(itemRecord) bool {
		return func(r itemRecord) bool {
			return inDatabase(database)(r) && r.Item.Data.(Property).Definition.Type == typ
		}
	}
	if title, ok := g.one(PropertyKind, ofType(TitleType)); ok {
		view.Display.Visible = append(view.Display.Visible, editTarget(title.Item.Ref))
	}
	view.Display.Visible = append(view.Display.Visible, g.some(PropertyKind, func(r itemRecord) bool { return inDatabase(database)(r) && !ofType(TitleType)(r) })...)
	for _, property := range g.some(PropertyKind, inDatabase(database)) {
		if g.random.IntN(2) == 0 {
			view.Sort = append(view.Sort, Sort{Property: property, Direction: "asc"})
		}
		if g.random.IntN(3) == 0 {
			view.Display.Widths = append(view.Display.Widths, Width{Property: property, PX: 80 + g.random.IntN(1000)})
		}
	}
	if view.Display.GroupBy = g.maybe(PropertyKind, ofType(SelectType)); view.Display.GroupBy != nil {
		view.Display.ShowEmpty = g.random.IntN(2) == 0
	}
	if view.Display.GroupBy != nil && g.random.IntN(2) == 0 {
		view.Display.Layout, view.Display.Widths = "kanban", nil
	} else if g.random.IntN(2) == 0 {
		view.Display.Wrap = new(false)
	}
	conditions := func(count int) (list []Filter) {
		for range count {
			if property, ok := g.one(PropertyKind, inDatabase(database)); ok {
				list = append(list, g.condition(property))
			}
		}
		return list
	}
	view.Filter = append(view.Filter, conditions(g.random.IntN(3))...)
	if group := conditions(2); g.random.IntN(2) == 0 && len(group) == 2 {
		if g.random.IntN(2) == 0 {
			group[1] = Filter{All: conditions(2)}
		}
		view.Filter = append(view.Filter, Filter{Any: group})
	}
	return view
}

// operation makes one operation of the given name, or nil if the notebook has
// nothing for it.
func (g *editGenerator) operation(name string) Operation {
	database := g.target(DatabaseKind)
	owner := database.Ref.ID
	switch name {
	case "create_page":
		return &CreatePageOp{CreateFields: g.created(), Parent: g.maybe(PageKind, nil), Title: g.word(20)}
	case "set_page_title":
		return &SetPageTitleOp{Page: g.target(PageKind), Title: g.word(20)}
	case "set_page_layout":
		return &SetPageLayoutOp{Page: g.target(PageKind), Narrow: g.random.IntN(2) == 0}
	case "move_page":
		return &MovePageOp{Page: g.target(PageKind), Parent: g.maybe(PageKind, nil)}
	case "delete_page":
		return &DeletePageOp{Page: g.target(PageKind)}
	case "move_page_into_row":
		// Mostly a page that it accepts.
		page, ok := g.one(PageKind, func(page itemRecord) bool {
			_, hasDatabase := g.one(BlockKind, func(r itemRecord) bool {
				return onPage(page.Item.ID())(r) && r.Item.Data.(Block).Content.Kind == InlineDatabase
			})
			_, hasPage := g.one(PageKind, func(r itemRecord) bool {
				parent := r.Item.Data.(Page).Parent
				return parent != nil && *parent == page.Item.ID()
			})
			return !hasDatabase && !hasPage || g.random.IntN(10) == 0
		})
		if row, found := g.one(RowKind, nil); ok && found {
			return &MovePageIntoRowOp{Page: editTarget(page.Item.Ref), Row: editTarget(row.Item.Ref)}
		}
	case "duplicate_page":
		return &DuplicatePageOp{Page: g.target(PageKind)}
	case "create_block":
		return &CreateBlockOp{CreateFields: g.created(), Place: g.placement(), Content: g.content()}
	case "set_block":
		return &SetBlockOp{Block: g.target(BlockKind), Content: g.content()}
	case "turn_blocks":
		kinds := []ContentKind{Paragraph, Heading2, Bullet, Code, Toggle}
		if blocks := g.some(BlockKind, nil); len(blocks) > 0 {
			return &TurnBlocksOp{Blocks: blocks, Kind: kinds[g.random.IntN(len(kinds))]}
		}
	case "move_blocks":
		if blocks := g.some(BlockKind, nil); len(blocks) > 0 {
			return &MoveBlocksOp{Blocks: blocks, Place: g.placement()}
		}
	case "delete_blocks":
		if blocks := g.some(BlockKind, nil); len(blocks) > 0 {
			return &DeleteBlocksOp{Blocks: blocks}
		}
	case "duplicate_blocks":
		if blocks := g.some(BlockKind, nil); len(blocks) > 0 {
			return &DuplicateBlocksOp{Blocks: blocks, After: blocks[g.random.IntN(len(blocks))]}
		}
	case "create_database":
		fields := g.created()
		return &CreateDatabaseOp{CreateFields: fields, BlockRef: fields.Ref + "block", Place: g.placement(), Title: g.word(20)}
	case "set_database_title":
		return &SetDatabaseTitleOp{Database: database, Title: g.word(20)}
	case "create_property":
		return &CreatePropertyOp{CreateFields: g.created(), Database: database, Definition: g.definition()}
	case "set_property":
		record, ok := g.one(PropertyKind, nil)
		if !ok {
			return nil
		}
		definition := record.Item.Data.(Property).Definition
		if definition.Type != TitleType && g.random.IntN(2) == 0 {
			definition = g.definition()
		}
		definition.Name = g.word(5)
		return &SetPropertyOp{Property: editTarget(record.Item.Ref), Definition: definition}
	case "delete_property":
		return &DeletePropertyOp{Property: g.target(PropertyKind)}
	case "set_property_order":
		if properties := g.some(PropertyKind, inDatabase(owner)); len(properties) > 0 {
			return &SetPropertyOrderOp{Database: database, Properties: properties}
		}
	case "create_option":
		if property, ok := g.one(PropertyKind, func(r itemRecord) bool {
			typ := r.Item.Data.(Property).Definition.Type
			return typ == SelectType || typ == MultiSelectType
		}); ok {
			return &CreateOptionOp{CreateFields: g.created(), Property: editTarget(property.Item.Ref), Name: g.word(6), Color: Blue}
		}
	case "set_option":
		return &SetOptionOp{Option: g.target(OptionKind), Name: g.word(6), Color: Gray}
	case "delete_option":
		return &DeleteOptionOp{Option: g.target(OptionKind)}
	case "set_option_order":
		if option, ok := g.one(OptionKind, nil); ok {
			property := option.Item.Data.(Option).Property
			if record, ok := g.one(PropertyKind, func(r itemRecord) bool { return r.Item.ID() == property }); ok {
				return &SetOptionOrderOp{Property: editTarget(record.Item.Ref), Options: []Target{editTarget(option.Item.Ref)}}
			}
		}
	case "create_row":
		op := &CreateRowOp{CreateFields: g.created(), Database: database, Cells: []CellInput{}, Before: g.maybe(RowKind, inDatabase(owner)), View: g.maybe(ViewKind, inDatabase(owner))}
		if cell, ok := g.cell(owner); ok {
			op.Cells = append(op.Cells, cell)
		}
		return op
	case "set_cell":
		if row, ok := g.one(RowKind, nil); ok {
			if cell, ok := g.cell(row.Item.Data.(Row).Database); ok {
				return &SetCellOp{Row: editTarget(row.Item.Ref), Cell: cell}
			}
		}
	case "move_rows":
		if rows := g.some(RowKind, inDatabase(owner)); len(rows) > 0 {
			return &MoveRowsOp{Rows: rows, Before: g.maybe(RowKind, inDatabase(owner))}
		}
	case "delete_rows":
		if rows := g.some(RowKind, inDatabase(owner)); len(rows) > 0 {
			return &DeleteRowsOp{Rows: rows}
		}
	case "create_view":
		return &CreateViewOp{CreateFields: g.created(), Database: database, Definition: g.view(owner)}
	case "set_view":
		if view, ok := g.one(ViewKind, nil); ok {
			return &SetViewOp{View: editTarget(view.Item.Ref), Definition: g.view(view.Item.Data.(View).Database)}
		}
	case "delete_view":
		return &DeleteViewOp{View: g.target(ViewKind)}
	case "set_view_order":
		if views := g.some(ViewKind, inDatabase(owner)); len(views) > 0 {
			return &SetViewOrderOp{Database: database, Views: views}
		}
	case "markdown_to_blocks":
		return &MarkdownToBlocksOp{Place: g.placement(), Markdown: "# " + g.word(9) + "\n\n- " + g.word(9) + "\n  - " + g.word(9) + "\n"}
	default:
		panic("no example of " + name)
	}
	return nil
}

func setUnit(op Operation, unit string) {
	reflect.ValueOf(op).Elem().FieldByName("UnitID").Set(reflect.ValueOf(&unit))
}

// action makes one to four operations, some of them in units.
func (g *editGenerator) action(browser bool) []Operation {
	var ops []Operation
	for len(ops) == 0 || len(ops) < 4 && g.random.IntN(3) == 0 {
		name := g.names[g.random.IntN(len(g.names))]
		// A page takes everything on it along, so these are rarer.
		if (name == "delete_page" || name == "duplicate_page") && g.random.IntN(3) != 0 {
			continue
		}
		if op := g.operation(name); op != nil {
			ops = append(ops, op)
		}
	}
	if browser && len(ops) > 1 && g.random.IntN(2) == 0 {
		unit := fmt.Sprintf("unit%d", g.n)
		for _, op := range ops[g.random.IntN(len(ops)-1):] {
			setUnit(op, unit)
		}
	}
	return ops
}

var notebookEditSeeds = flag.Uint64("notebook-edit-seeds", 6, "number of random notebooks whose edits are compared with checks of the whole notebook (use 200 for the full run)")

func TestEditChecksEqualWholeNotebook(t *testing.T) {
	t.Parallel()
	for seed := range *notebookEditSeeds {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			random := rand.New(rand.NewPCG(seed, 361))
			example := newNotebookExample(t)
			example.fillBodies()
			f := example.checkedStore
			g := newEditGenerator(t, random)
			for step := range 80 {
				if step%10 == 9 && seed%3 != 0 {
					f.limitsAround(random, seed%3 == 2)
				}
				if random.IntN(12) == 0 {
					f.revision()
				}
				session := []string{"a", "b", "b", ""}[random.IntN(4)]
				if session != "" && random.IntN(3) == 0 {
					f.undo(session, random.IntN(3) == 0)
					continue
				}
				f.within(func(tx *sql.Tx) error { return g.load(t.Context(), tx) })
				f.apply(session, g.action(session != "")...)
			}
			t.Log(f.seen)
		})
	}
}

// An edit looks only at the files of what it changes. Without this the results
// are the same, but an edit takes as long as the notebook is large.
func TestEditNotesFewFiles(t *testing.T) {
	t.Parallel()
	f := newNotebookExample(t)
	table := databaseFolder(f.page.ID, f.database.ID)
	bucket := func(folder string, id ID) string { return folder + contentBucket(id) + ".json" }
	blocks := pageFolder(f.page.ID) + "blocks/"
	in := func(row, block Ref) string { return table + "bodies/" + bodyBucket(row.ID, block.ID) + ".json" }
	body := f.must("a", &CreateBlockOp{CreateFields: CreateFields{Ref: "body"}, Place: Placement{Page: editTarget(f.rows[0])}, Content: editText(Paragraph, "text")}).Refs["body"]
	created := f.newID(RowKind)
	f.within(func(tx *sql.Tx) error {
		e := &edit{ctx: t.Context(), tx: tx, seq: f.seq + 1, session: "a", browser: true, refs: map[string]Ref{}, changes: map[ID]itemChange{}}
		for _, tc := range []struct {
			op   Operation
			want []string
		}{
			{&SetBlockOp{Block: editTarget(f.item), Content: editText(Bullet, "typed")}, []string{bucket(blocks, f.item.ID)}},
			{setCellText(f.rows[0], f.text, "typed"), []string{bucket(table+"rows/", f.rows[0].ID)}},
			{&CreateRowOp{CreateFields: CreateFields{Ref: "row", ProposedID: created}, Database: editTarget(f.database), Cells: []CellInput{}}, []string{bucket(table+"rows/", *created)}},
			{&SetPageTitleOp{Page: editTarget(f.child), Title: "typed"}, []string{pageFolder(f.child.ID) + "page.json"}},
			{&SetOptionOp{Option: editTarget(f.red), Name: "typed", Color: Blue}, []string{table + "schema.json"}},
			{&MoveBlocksOp{Blocks: []Target{editTarget(f.image)}, Place: Placement{Page: editTarget(f.page)}}, []string{bucket(pageFolder(f.other.ID)+"blocks/", f.image.ID), bucket(blocks, f.image.ID)}},
			{&MoveBlocksOp{Blocks: []Target{editTarget(f.table)}, Place: Placement{Page: editTarget(f.page)}}, []string{bucket(blocks, f.table.ID)}},
			{&SetBlockOp{Block: editTarget(body), Content: editText(Paragraph, "typed")}, []string{in(f.rows[0], body)}},
			{&MoveBlocksOp{Blocks: []Target{editTarget(body)}, Place: Placement{Page: editTarget(f.rows[1])}}, []string{in(f.rows[0], body), in(f.rows[1], body)}},
			{&MoveBlocksOp{Blocks: []Target{editTarget(f.item)}, Place: Placement{Page: editTarget(f.rows[1])}}, []string{bucket(blocks, f.item.ID), in(f.rows[1], f.item)}},
		} {
			if err := f.propose(t.Context(), tx, e.seq, []Operation{tc.op}); err != nil {
				return err
			}
			e.startStep()
			if err := errors.Join(e.apply(tc.op), e.finishStep()); err != nil {
				return fmt.Errorf("%s: %w", tc.op.OperationName(), err)
			}
			got := slices.Sorted(maps.Keys(e.files))
			if slices.Sort(tc.want); !slices.Equal(got, tc.want) {
				t.Errorf("%s: %v, want %v", tc.op.OperationName(), got, tc.want)
			}
			replaced, err := e.syncFiles()
			if err != nil {
				return err
			}
			if slices.Sort(replaced); !slices.Equal(replaced, tc.want) || len(e.files) != 0 {
				t.Errorf("%s: replaced %v, want %v, left %v", tc.op.OperationName(), replaced, tc.want, e.files)
			}
		}
		return nil
	})
}

// An action leaves every file alone that it does not change, also if nothing
// comes of the action.
func TestEditLeavesOtherFiles(t *testing.T) {
	t.Parallel()
	f := newNotebookExample(t)
	gone := editTarget(Ref{ID: vocabID(PageKind, 77), Inc: 1})
	for _, tc := range []struct {
		name string
		ops  []Operation
		want []string
	}{
		{"applied", []Operation{&SetPageTitleOp{Page: editTarget(f.child), Title: "typed"}}, []string{"applied"}},
		{"refused", []Operation{&MovePageOp{Page: editTarget(f.child), Parent: new(editTarget(f.child))}}, []string{"refused"}},
		{"ignored", []Operation{&SetPageTitleOp{Page: gone, Title: "typed"}}, []string{"ignored"}},
		{"empty", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := pageFolder(f.other.ID) + "page.json"
			f.within(func(tx *sql.Tx) error {
				if err := execute(t.Context(), tx, `SAVEPOINT other_files`, `UPDATE files SET bytes=1 WHERE path='`+path+`'`); err != nil {
					return err
				}
				result, err := applyEdit(t.Context(), tx, editOptions{Browser: true, Session: "a", Seq: f.seq + 1, Now: f.now}, tc.ops)
				if err != nil {
					return err
				}
				var got []string
				for _, r := range result.Results {
					got = append(got, r.Status)
				}
				if !slices.Equal(got, tc.want) {
					t.Errorf("results %v, want %v", got, tc.want)
				}
				var size int
				if err := tx.QueryRowContext(t.Context(), `SELECT bytes FROM files WHERE path=?`, path).Scan(&size); err != nil {
					return err
				}
				if size != 1 {
					t.Errorf("the action replaced the file of another page")
				}
				return execute(t.Context(), tx, `ROLLBACK TO other_files`, `RELEASE other_files`)
			})
		})
	}
}

// A synchronization replaces only what differs, and names the size from before.
func TestSyncReplacesDifferences(t *testing.T) {
	t.Parallel()
	f := newNotebookExample(t)
	f.within(func(tx *sql.Tx) error {
		sync := func(when string, set contentSet, want map[string]int64) error {
			recorded, err := recordedFiles(t.Context(), tx)
			if err != nil {
				return err
			}
			replaced, err := syncContentSet(t.Context(), tx, f.seq+1, set, recorded)
			if err == nil && !maps.Equal(replaced, want) {
				t.Errorf("%s: replaced %v, want %v", when, replaced, want)
			}
			return err
		}
		change := func(id ID, fn func(*itemRecord)) error {
			record, err := loadRecord(t.Context(), tx, id)
			if err != nil {
				return err
			}
			fn(&record)
			return putRecord(t.Context(), tx, record)
		}
		stored, err := storedFiles(t.Context(), tx, nil)
		if err != nil {
			return err
		}
		title := pageFolder(f.child.ID) + "page.json"
		row := databaseFolder(f.page.ID, f.database.ID) + "rows/" + contentBucket(f.rows[0].ID) + ".json"
		both := contentSet{title: true, row: true}
		if stored[title].Size == 0 || stored[row].Size == 0 {
			return fmt.Errorf("no file of the page or of the row in %v", stored)
		}
		none := map[string]int64{}
		if err := errors.Join(
			sync("after a revision", nil, none),
			change(f.child.ID, func(r *itemRecord) {
				page := r.Item.Data.(Page)
				page.Title = "Another title"
				r.Item.Data = page
			}),
			change(f.rows[0].ID, func(r *itemRecord) { r.Alive, r.DeletedAt = false, f.seq+1 }),
			sync("after changes", both, map[string]int64{title: stored[title].Size, row: stored[row].Size}),
			sync("again", both, none),
			sync("again, all", nil, none),
		); err != nil {
			return err
		}
		if _, err := recordOutbox(t.Context(), tx, "person", "", "", nil, f.now, false); err != nil {
			return err
		}
		return sync("after another revision", nil, none)
	})
}

// putCalls finds the calls that write an item.
var putCalls = regexp.MustCompile(`\b(putRecord|putItem)\(`)

func TestEditWritesHaveOneWay(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(putCalls.FindAll(source, -1)); n > 0 {
			calls[name] = n
		}
	}
	// db.go has the two functions. A rollback and the scratch store of a
	// revision write a whole notebook.
	delete(calls, "db.go")
	delete(calls, "rollback.go")
	delete(calls, "history.go")
	if want := map[string]int{"edit_writes.go": 1}; !maps.Equal(calls, want) {
		t.Fatalf("items are written in %v; an edit writes them only with put", calls)
	}
}
