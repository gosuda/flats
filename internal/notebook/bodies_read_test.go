package notebook

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// readers are the two ways to read a notebook that take the same query:
// what it has now, and a revision with the same content.
func (f *bodyFixture) readers(t *testing.T, public bool) map[string]func(query map[string]any) (map[string]json.RawMessage, error) {
	t.Helper()
	source := historySource(t, f.in, 1)
	decode := func(read func(raw []byte) ([]byte, error)) func(map[string]any) (map[string]json.RawMessage, error) {
		return func(query map[string]any) (fields map[string]json.RawMessage, err error) {
			raw, err := json.Marshal(query)
			if err != nil {
				t.Fatal(err)
			}
			body, err := read(raw)
			if err != nil {
				return nil, err
			}
			if public {
				for _, private := range []string{`"inc"`, `"ver"`, `"v"`} {
					if strings.Contains(string(body), private+":") {
						t.Fatalf("private field %s: %s", private, body)
					}
				}
			}
			return fields, json.Unmarshal(body, &fields)
		}
	}
	readers := map[string]func(map[string]any) (map[string]json.RawMessage, error){
		"current": decode(func(raw []byte) ([]byte, error) { return f.in.Read(t.Context(), raw, public) }),
	}
	if !public {
		readers["revision"] = decode(func(raw []byte) ([]byte, error) { return f.in.ReadRevision(t.Context(), source, raw) })
	}
	return readers
}

// allItems follows the cursors of a read and returns the items below a name.
func allItems(t *testing.T, read func(map[string]any) (map[string]json.RawMessage, error), name string, query map[string]any) (items []map[string]any) {
	t.Helper()
	for range 200 {
		fields, err := read(query)
		if err != nil {
			t.Fatalf("%v: %v (%v)", query, err, errors.Unwrap(err))
		}
		var part struct {
			Items []map[string]any `json:"items"`
		}
		if name == "rows" {
			err = json.Unmarshal(fields["rows"], &part.Items)
		} else {
			err = json.Unmarshal(fields[name], &part)
		}
		if err != nil {
			t.Fatalf("%v: %v in %s", query, err, fields[name])
		}
		items = append(items, part.Items...)
		if string(fields["complete"]) == "true" {
			return items
		}
		var next string
		if err := json.Unmarshal(fields["next"], &next); err != nil {
			t.Fatal(err)
		}
		query = map[string]any{"cursor": next}
	}
	t.Fatal("the read does not end")
	return nil
}

func kindsOf(t *testing.T, items []map[string]any) (kinds []string) {
	t.Helper()
	for _, item := range items {
		kinds = append(kinds, string(liveItemID(t, item).Kind()))
	}
	return kinds
}

// fill writes a text with children into the first row, only empty paragraphs
// into the second and nothing into the third.
func (f *bodyFixture) fill(t *testing.T) map[string]Ref {
	t.Helper()
	refs := f.update(t,
		&CreateBlockOp{CreateFields: CreateFields{Ref: "head"}, Place: Placement{Page: editTarget(f.rows[0])}, Content: editText(Heading2, "Head")},
		&CreateBlockOp{CreateFields: CreateFields{Ref: "point"}, Place: Placement{Page: editTarget(f.rows[0])}, Content: editText(Bullet, "point")},
		&CreateBlockOp{CreateFields: CreateFields{Ref: "under"}, Place: Placement{Page: editTarget(f.rows[0]), Parent: &Target{Tmp: "point"}}, Content: editText(Bullet, "under it")},
		&CreateBlockOp{CreateFields: CreateFields{Ref: "code"}, Place: Placement{Page: editTarget(f.rows[0])}, Content: Content{Kind: Code, Code: "x := 1", Language: "go"}},
		&CreateBlockOp{CreateFields: CreateFields{Ref: "empty1"}, Place: Placement{Page: editTarget(f.rows[1])}, Content: editText(Paragraph, "")},
		&CreateBlockOp{CreateFields: CreateFields{Ref: "empty2"}, Place: Placement{Page: editTarget(f.rows[1])}, Content: editText(Paragraph, "")},
		textIn(f.page, "onpage", "on the page"),
	)
	return refs
}

func TestReadRowWithBody(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	refs := f.fill(t)
	for _, public := range []bool{false, true} {
		for name, read := range f.readers(t, public) {
			t.Run(fmt.Sprintf("%s public %t", name, public), func(t *testing.T) {
				for _, limit := range []int{1, 2, 500} {
					items := allItems(t, read, "row", map[string]any{"row": f.rows[0].ID, "limit": limit})
					if got := kindsOf(t, items); !slices.Equal(got, []string{"row", "block", "block", "block", "block"}) {
						t.Fatalf("limit %d: %v", limit, got)
					}
					var ids []ID
					for _, item := range items {
						ids = append(ids, liveItemID(t, item))
						var mark any // only the row says that it has text
						if liveItemID(t, item) == f.rows[0].ID {
							mark = true
						}
						if item["body"] != mark {
							t.Fatalf("limit %d: %v", limit, item)
						}
					}
					want := []ID{f.rows[0].ID, refs["head"].ID, refs["point"].ID, refs["under"].ID, refs["code"].ID}
					slices.Sort(ids)
					if slices.Sort(want); !slices.Equal(ids, want) {
						t.Fatalf("limit %d: %v, want %v", limit, ids, want)
					}
				}
				fields, err := read(map[string]any{"row": f.rows[0].ID, "format": "markdown"})
				if err != nil {
					t.Fatal(err)
				}
				var markdown string
				if err := json.Unmarshal(fields["markdown"], &markdown); err != nil {
					t.Fatalf("%v: %s", err, fields)
				}
				want := "## Head\n\n- point\n\n  - under it\n\n```go\nx := 1\n```"
				if got := strings.TrimSpace(markdownStripMarkers(markdown)); !strings.Contains(got, want) {
					t.Fatalf("Markdown:\n%s\nwant\n%s", got, want)
				}
				empty := allItems(t, read, "row", map[string]any{"row": f.rows[2].ID})
				if got := kindsOf(t, empty); !slices.Equal(got, []string{"row"}) {
					t.Fatalf("a row without text: %v", got)
				}
			})
		}
	}
}

// The History of the browser names the row in the address, as it names a page.
func TestHistoryRouteReadsRow(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	refs := f.fill(t)
	f.in.b = &historyHTTPBackend{source: historySource(t, f.in, 1)}
	query := "row=" + string(f.rows[0].ID) + "&limit=2"
	var got []string
	for range 5 {
		r := httptest.NewRequest("GET", "http://example.test/_notebook/api/revisions/1?"+query, nil)
		r.Header.Set("X-Flats-Access", "private")
		r.Header.Set("X-Flats-Notebook", "1")
		w := httptest.NewRecorder()
		f.in.serveHistory(w, r)
		var part struct {
			Row struct {
				Items []struct {
					Ref Ref `json:"ref"`
				} `json:"items"`
			} `json:"row"`
			Next string `json:"next"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &part); err != nil || w.Code != 200 {
			t.Fatalf("%d %v: %s", w.Code, err, w.Body)
		}
		for _, item := range part.Row.Items {
			got = append(got, string(item.Ref.ID))
		}
		if part.Next == "" {
			break
		}
		query = url.Values{"cursor": {part.Next}}.Encode()
	}
	want := []string{string(f.rows[0].ID), string(refs["head"].ID), string(refs["point"].ID), string(refs["under"].ID), string(refs["code"].ID)}
	if slices.Sort(got); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// A row that is read alone has the cells that it has in its table, with every
// option that they name. This one has no text, so that only its cells count.
func TestReadRowWithOptions(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	ops := []Operation{
		&CreatePropertyOp{CreateFields: CreateFields{Ref: "one"}, Database: editTarget(f.database), Definition: PropertyDef{Name: "One", Type: SelectType}},
		&CreatePropertyOp{CreateFields: CreateFields{Ref: "many"}, Database: editTarget(f.database), Definition: PropertyDef{Name: "Many", Type: MultiSelectType}},
		&CreateOptionOp{CreateFields: CreateFields{Ref: "only"}, Property: Target{Tmp: "one"}, Name: "Only", Color: "blue"},
	}
	var options []Target
	for i := range 20 {
		name := fmt.Sprint("option", i)
		ops = append(ops, &CreateOptionOp{CreateFields: CreateFields{Ref: name}, Property: Target{Tmp: "many"}, Name: name, Color: "red"})
		options = append(options, Target{Tmp: name})
	}
	ops = append(ops, &CreateRowOp{CreateFields: CreateFields{Ref: "row"}, Database: editTarget(f.database), Cells: []CellInput{
		{Property: Target{Tmp: "one"}, Value: CellInputValue{Option: &Target{Tmp: "only"}}},
		{Property: Target{Tmp: "many"}, Value: CellInputValue{Options: options}},
	}})
	refs := f.update(t, ops...)
	for _, public := range []bool{false, true} {
		for name, read := range f.readers(t, public) {
			table := allItems(t, read, "rows", map[string]any{"database": f.database.ID})
			i := slices.IndexFunc(table, func(item map[string]any) bool { return liveItemID(t, item) == refs["row"].ID })
			if i < 0 {
				t.Fatalf("%s public %t: the table has no such row: %v", name, public, table)
			}
			items := allItems(t, read, "row", map[string]any{"row": refs["row"].ID})
			if len(items) != 1 || !reflect.DeepEqual(items[0], table[i]) {
				t.Errorf("%s public %t: the row is\n%v\nand in its table\n%v", name, public, items, table[i])
			}
			for _, option := range []string{"only", "option0", "option19"} {
				if raw, err := json.Marshal(items); err != nil || !strings.Contains(string(raw), string(refs[option].ID)) {
					t.Errorf("%s public %t: no %s in %s (%v)", name, public, option, raw, err)
				}
			}
		}
	}
}

// The files of a revision hold the text of several rows. A read of one row
// takes its own text, and opens no file where none of it can be.
func TestReadRowOfSharedFiles(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	refs := f.update(t, &CreateDatabaseOp{CreateFields: CreateFields{Ref: "db"}, BlockRef: "table", Place: Placement{Page: editTarget(f.other)}, Title: "More"})
	databases := []Ref{f.database, refs["db"]}
	var ops []Operation
	for i := range 80 {
		ops = append(ops, &CreateRowOp{CreateFields: CreateFields{Ref: fmt.Sprint("row", i)}, Database: editTarget(databases[i%2]), Cells: []CellInput{}})
		for n := range 2 {
			ops = append(ops, textIn(Ref{}, fmt.Sprint("text", i, "-", n), fmt.Sprint(i, "-", n)))
			ops[len(ops)-1].(*CreateBlockOp).Place.Page = Target{Tmp: fmt.Sprint("row", i)}
		}
	}
	refs = f.update(t, ops...)
	source := historySource(t, f.in, 1)
	paths, opened := map[string]string{}, map[string]bool{}
	for _, file := range source.Files {
		paths[file.Hash] = file.Path
	}
	read := source.Read
	source.Read = func(ctx context.Context, hash string) ([]byte, error) {
		opened[paths[hash]] = true
		return read(ctx, hash)
	}
	shared := 0
	for i := range 8 {
		row := refs[fmt.Sprint("row", i)].ID
		want, others := map[string]bool{"notebook.json": true}, 0
		for _, file := range source.Files {
			p, err := parseRevisionPath(file.Path)
			if err != nil {
				t.Fatal(err)
			}
			if p.kind == "row" && p.bucket == contentBucket(row) || p.kind == "body" && p.database == databases[i%2].ID && slices.Contains(bodyBuckets(row), p.bucket) {
				want[file.Path] = true
				data, err := read(t.Context(), file.Hash)
				if err != nil {
					t.Fatal(err)
				}
				if p.kind == "body" {
					others += strings.Count(string(data), `"page"`) - strings.Count(string(data), string(row))
				}
			}
		}
		if others > 0 {
			shared++
		}
		clear(opened)
		raw, err := json.Marshal(map[string]any{"row": row})
		if err != nil {
			t.Fatal(err)
		}
		body, err := f.in.ReadRevision(t.Context(), source, raw)
		if err != nil {
			t.Fatalf("row %d: %v (%v)", i, err, errors.Unwrap(err))
		}
		for n := range 2 {
			if text := fmt.Sprintf(`"%d-%d"`, i, n); !strings.Contains(string(body), text) {
				t.Errorf("row %d has no %s: %s", i, text, body)
			}
		}
		if blocks := strings.Count(string(body), `"b_`); blocks != 2 {
			t.Errorf("row %d has %d blocks: %s", i, blocks, body)
		}
		if !maps.Equal(opened, want) {
			t.Errorf("row %d: %v are opened, want %v", i, slices.Sorted(maps.Keys(opened)), slices.Sorted(maps.Keys(want)))
		}
	}
	if shared == 0 {
		t.Error("no two rows share a file")
	}
}

// The rows of a table say which of them have text. Empty paragraphs are none.
func TestReadMarksRowsWithText(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	refs := f.fill(t)
	marks := func(t *testing.T, public bool) map[string][]bool {
		found := map[string][]bool{}
		for name, read := range f.readers(t, public) {
			for _, query := range []map[string]any{{"database": f.database.ID}, {"database": f.database.ID, "limit": 1}} {
				items := allItems(t, read, "rows", query)
				got := make([]bool, len(f.rows))
				for _, item := range items {
					i := slices.IndexFunc(f.rows, func(r Ref) bool { return r.ID == liveItemID(t, item) })
					got[i], _ = item["body"].(bool)
				}
				found[fmt.Sprint(name, query["limit"])] = got
			}
		}
		return found
	}
	check := func(what string, want ...bool) {
		t.Helper()
		for _, public := range []bool{false, true} {
			for name, got := range marks(t, public) {
				if !slices.Equal(got, want) {
					t.Errorf("%s, %s public %t: %v, want %v", what, name, public, got, want)
				}
			}
		}
	}
	check("text in one row", true, false, false)
	f.update(t, &SetBlockOp{Block: editTarget(refs["empty1"]), Content: editText(Paragraph, "now")})
	check("text in two rows", true, true, false)
	f.update(t, &SetBlockOp{Block: editTarget(refs["empty1"]), Content: editText(Heading1, "")})
	check("an empty heading is something that a person made", true, true, false)
	f.update(t, &DeleteBlocksOp{Blocks: []Target{editTarget(refs["empty1"])}})
	check("only an empty paragraph", true, false, false)
	f.update(t, &DeleteBlocksOp{Blocks: []Target{editTarget(refs["head"]), editTarget(refs["point"]), editTarget(refs["code"])}})
	check("everything is deleted", false, false, false)

	// The mark is never stored, and nobody can send it.
	f.update(t, textIn(f.rows[2], "x", "x"))
	if err := f.in.ReadTx(t.Context(), func(tx *sql.Tx, _ Sequence) error {
		var n int
		err := tx.QueryRow(`SELECT count(*) FROM items WHERE kind='row' AND json_extract(data,'$.body') IS NOT NULL`).Scan(&n)
		if n != 0 {
			return fmt.Errorf("%d rows are stored with the mark", n)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, file := range historySource(t, f.in, 1).Files {
		if strings.Contains(file.Path, "/rows/") {
			data, err := historySource(t, f.in, 1).Read(t.Context(), file.Hash)
			if err != nil || strings.Contains(string(data), `"body"`) {
				t.Fatalf("%s: %v %s", file.Path, err, data)
			}
		}
	}
}

// Every kind of block is text, except a paragraph without any.
func TestReadMarksEachKind(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	if err := f.in.write(t.Context(), func(tx *sql.Tx) error { return addCheckedImages(t.Context(), tx) }); err != nil {
		t.Fatal(err)
	}
	contents := map[string]Content{
		"empty":      editText(Paragraph, ""),
		"text":       editText(Paragraph, "x"),
		"long":       editText(Paragraph, strings.Repeat("x", 7000)),
		"bullet":     editText(Bullet, ""),
		"code":       {Kind: Code, Code: "x", Language: "go"},
		"empty code": {Kind: Code, Language: "go"},
		"divider":    {Kind: Divider},
		"image":      {Kind: Image, Asset: checkedImages[0], Caption: RichText{}},
	}
	rows := map[ID]string{}
	for name, content := range contents {
		refs := f.update(t, &CreateRowOp{CreateFields: CreateFields{Ref: "row"}, Database: editTarget(f.database), Cells: []CellInput{}},
			&CreateBlockOp{CreateFields: CreateFields{Ref: "block"}, Place: Placement{Page: Target{Tmp: "row"}}, Content: content})
		rows[refs["row"].ID] = name
	}
	for name, read := range f.readers(t, false) {
		seen := 0
		for _, item := range allItems(t, read, "rows", map[string]any{"database": f.database.ID}) {
			kind, ok := rows[liveItemID(t, item)]
			if !ok {
				continue
			}
			seen++
			if got, _ := item["body"].(bool); got != (kind != "empty") {
				t.Errorf("%s, %s: the mark is %t", name, kind, got)
			}
		}
		if seen != len(contents) {
			t.Errorf("%s: %d rows, want %d", name, seen, len(contents))
		}
	}
}

// A page as Markdown says which tables have rows with text that it leaves out.
func TestReadMarkdownNamesRowsWithText(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	f.fill(t)
	refs := f.update(t,
		&CreateDatabaseOp{CreateFields: CreateFields{Ref: "db"}, BlockRef: "table", Place: Placement{Page: editTarget(f.page)}, Title: "More"},
		&CreateRowOp{CreateFields: CreateFields{Ref: "one"}, Database: Target{Tmp: "db"}, Cells: []CellInput{}},
		&CreateRowOp{CreateFields: CreateFields{Ref: "two"}, Database: Target{Tmp: "db"}, Cells: []CellInput{}},
	)
	f.update(t, textIn(refs["one"], "a", "a"), textIn(refs["two"], "b", "b"))
	for name, read := range f.readers(t, false) {
		t.Run(name, func(t *testing.T) {
			fields, err := read(map[string]any{"page": f.page.ID, "format": "markdown"})
			if err != nil {
				t.Fatal(err)
			}
			var warnings []Warning
			if err := json.Unmarshal(fields["warnings"], &warnings); err != nil {
				t.Fatalf("%v: %s", err, fields["warnings"])
			}
			warnings = slices.DeleteFunc(warnings, func(w Warning) bool { return w.Code != "row_bodies" })
			for i, want := range []struct {
				database ID
				rows     string
			}{{f.database.ID, "own: 1."}, {refs["db"].ID, "own: 2."}} {
				if len(warnings) != 2 || warnings[i].Path != string(want.database) || !strings.Contains(warnings[i].Message, want.rows) {
					t.Fatalf("warnings: %+v", warnings)
				}
			}
			if strings.Contains(string(fields["markdown"]), "under it") {
				t.Fatal("the page has the text of a row")
			}
			fields, err = read(map[string]any{"page": f.other.ID, "format": "markdown"})
			if err != nil || strings.Contains(string(fields["warnings"]), "row_bodies") {
				t.Fatalf("a page without a table: %v %s", err, fields["warnings"])
			}
		})
	}
}

// A long body uses all of its files, and a block is in none but those.
func TestBodyIsSpreadOverItsFiles(t *testing.T) {
	t.Parallel()
	row, used := vocabID(RowKind, 1), map[string]bool{}
	for n := range 256 {
		used[bodyBucket(row, vocabID(BlockKind, byte(n)))] = true
	}
	files := bodyBuckets(row)
	slices.Sort(files)
	if got := slices.Sorted(maps.Keys(used)); len(files) != 16 || !slices.Equal(got, files) {
		t.Errorf("the blocks are in %v, the files of the row are %v", got, files)
	}
}

func TestReadRowRefusals(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	f.fill(t)
	for name, read := range f.readers(t, false) {
		for what, query := range map[string]map[string]any{
			"row and page":     {"row": f.rows[0].ID, "page": f.page.ID},
			"row and database": {"row": f.rows[0].ID, "database": f.database.ID},
			"row and view":     {"row": f.rows[0].ID, "view": vocabID(ViewKind, 1)},
			"row and sort":     {"row": f.rows[0].ID, "sort": []any{}},
			"row and today":    {"row": f.rows[0].ID, "today": "2027-01-01"},
			"another kind":     {"row": f.page.ID},
		} {
			_, err := read(query)
			if problem := (*WriteError)(nil); !errors.As(err, &problem) || problem.Code != "invalid" {
				t.Errorf("%s, %s: %v", name, what, err)
			}
		}
		if _, err := read(map[string]any{"row": vocabID(RowKind, 99)}); err == nil {
			t.Errorf("%s: an unknown row is read", name)
		}
	}
	f.update(t, &DeleteRowsOp{Rows: []Target{editTarget(f.rows[0])}})
	for name, read := range f.readers(t, false) {
		if _, err := read(map[string]any{"row": f.rows[0].ID}); err == nil {
			t.Errorf("%s: a deleted row is read", name)
		}
	}
}

// A revision is refused if the text of a row is not where it belongs.
func TestReadDamagedBodyOfRevision(t *testing.T) {
	t.Parallel()
	f := newBodyFixture(t)
	refs := f.fill(t)
	source := historySource(t, f.in, 1)
	bodyFile := func(files []File) int {
		folder := databaseFolder(f.page.ID, f.database.ID) + "bodies/"
		i := slices.IndexFunc(files, func(file File) bool {
			return file.Path == folder+bodyBucket(f.rows[0].ID, refs["head"].ID)+".json"
		})
		if i < 0 {
			t.Fatalf("no file of the body in %v", files)
		}
		return i
	}
	replace := func(edit func(data string) string) RevisionSource {
		changed := source
		changed.Files = slices.Clone(source.Files)
		i := bodyFile(changed.Files)
		data, err := source.Read(t.Context(), changed.Files[i].Hash)
		if err != nil {
			t.Fatal(err)
		}
		text := []byte(edit(string(data)))
		if string(text) == string(data) {
			t.Fatal("nothing is damaged")
		}
		hash := contentHash(text)
		changed.Files[i].Hash, changed.Files[i].Size = hash, int64(len(text))
		changed.Read = func(ctx context.Context, want string) ([]byte, error) {
			if want == hash {
				return text, nil
			}
			return source.Read(ctx, want)
		}
		return changed
	}
	move := func(path string) RevisionSource {
		changed := source
		changed.Files = slices.Clone(source.Files)
		changed.Files[bodyFile(changed.Files)].Path = path
		slices.SortFunc(changed.Files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
		return changed
	}
	folder := databaseFolder(f.page.ID, f.database.ID) + "bodies/"
	foreign := vocabID(RowKind, 55)
	// A read opens only the files that it needs: the one of a row those where
	// its blocks belong, and the one of a table the bodies of its database.
	row, table, page := map[string]any{"row": f.rows[0].ID}, map[string]any{"database": f.database.ID}, map[string]any{"page": f.page.ID, "format": "markdown"}
	for _, tc := range []struct {
		name    string
		damaged RevisionSource
		queries []map[string]any
	}{
		{"a row that is not there", replace(func(s string) string { return strings.ReplaceAll(s, string(f.rows[0].ID), string(foreign)) }), []map[string]any{table, page}},
		{"a page as the holder", replace(func(s string) string { return strings.ReplaceAll(s, string(f.rows[0].ID), string(f.page.ID)) }), []map[string]any{table, page}},
		{"a file with another number", move(folder + otherBucket(bodyBucket(f.rows[0].ID, refs["head"].ID)) + ".json"), []map[string]any{table, page}},
		{"a file without a number", move(folder + ".json"), []map[string]any{row, table, page}},
		{"a folder of another table", move(databaseFolder(f.page.ID, vocabID(DatabaseKind, 55)) + "bodies/" + bodyBucket(f.rows[0].ID, refs["head"].ID) + ".json"), []map[string]any{page}},
		{"a folder with another name", move(databaseFolder(f.page.ID, f.database.ID) + "texts/" + bodyBucket(f.rows[0].ID, refs["head"].ID) + ".json"), []map[string]any{row, table, page}},
		{"a table in the text of a row", replace(func(s string) string { return inlineDatabaseInstead(t, s, refs["head"].ID, f.database.ID) }), []map[string]any{row}},
	} {
		name, damaged, queries := tc.name, tc.damaged, tc.queries
		t.Run(name, func(t *testing.T) {
			for _, query := range queries {
				raw, err := json.Marshal(query)
				if err != nil {
					t.Fatal(err)
				}
				if body, err := f.in.ReadRevision(t.Context(), damaged, raw); err == nil {
					t.Errorf("%v is read: %.300s", query, body)
				}
			}
			if _, err := f.in.Recover(t.Context(), damaged, f.page.ID, Placement{}, f.session.Token, "recover "+name); err == nil {
				t.Error("the page is recovered")
			}
			if _, err := f.in.Rollback(t.Context(), damaged, "Person"); err == nil {
				t.Error("the notebook is rolled back")
			}
		})
	}
	raw, _ := json.Marshal(map[string]any{"row": f.rows[0].ID})
	if _, err := f.in.ReadRevision(t.Context(), source, raw); err != nil {
		t.Fatalf("the undamaged revision: %v (%v)", err, errors.Unwrap(err))
	}
}

func otherBucket(bucket string) string {
	if bucket == "00" {
		return "01"
	}
	return "00"
}

// inlineDatabaseInstead puts a table in place of a block in a content file.
func inlineDatabaseInstead(t *testing.T, file string, block, database ID) string {
	t.Helper()
	var items []map[string]any
	if err := json.Unmarshal([]byte(file), &items); err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if liveItemID(t, item) == block {
			item["content"] = map[string]any{"kind": "inline_database", "database": database}
		}
	}
	data, err := CanonicalJSON(items)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
