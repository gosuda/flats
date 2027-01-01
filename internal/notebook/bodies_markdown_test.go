package notebook

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// rowMarkdown converts Markdown for the body of a row.
func rowMarkdown(t *testing.T, src string) ([]Operation, []Warning) {
	t.Helper()
	doc, err := prepareMarkdown(src)
	if err != nil {
		t.Fatal(err)
	}
	ops, warnings, err := doc.convert(Placement{}, nil, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	return ops, warnings
}

// tableCodes returns the code blocks that stand for tables, and fails for
// anything that makes a database.
func tableCodes(t *testing.T, ops []Operation) (codes []string) {
	t.Helper()
	for _, op := range ops {
		switch op := op.(type) {
		case CreateBlockOp:
			if op.Content.Kind == Code && op.Content.Language == "markdown" {
				codes = append(codes, op.Content.Code)
			}
		default:
			t.Fatalf("%s in a row", op.OperationName())
		}
	}
	return codes
}

// tableCells returns the cells of all tables in Markdown for a page, the names
// of the columns first. Tables with the same names become one.
func tableCells(t *testing.T, sources ...string) (cells [][]string) {
	t.Helper()
	for _, src := range sources {
		ops, _, err := ParseMarkdown(src, Placement{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		var head []string
		var rows [][]string
		for _, op := range ops {
			switch op := op.(type) {
			case CreateDatabaseOp:
				head = []string{*op.TitlePropertyName}
			case CreatePropertyOp:
				head = append(head, op.Definition.Name)
			case CreateRowOp:
				var row []string
				for _, cell := range op.Cells {
					row = append(row, *cell.Value.Text)
				}
				rows = append(rows, row)
			}
		}
		if len(cells) == 0 {
			cells = append(cells, head)
		} else if !slices.Equal(cells[0], head) {
			t.Fatalf("a part has the columns %q instead of %q", head, cells[0])
		}
		cells = append(cells, rows...)
	}
	return cells
}

func TestMarkdownTableInRowBecomesCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, src string
		line      int
		want      string
	}{
		{"alone", "| A | B |\n| --- | --- |\n| 1 | 2 |\n", 1, "| A | B |\n| --- | --- |\n| 1 | 2 |"},
		{"after text", "first\n\n| A | B |\n|:-|-:|\n| 1 | 2 |\n\nlast", 3, "| A | B |\n|:-|-:|\n| 1 | 2 |"},
		{"no outer lines", "A | B\n--- | ---\n1 | 2", 1, "A | B\n--- | ---\n1 | 2"},
		{"no rows", "| A |\n| --- |", 1, "| A |\n| --- |"},
		{"one column", "| A |\n| --- |\n| 1 |\n| 2 |", 1, "| A |\n| --- |\n| 1 |\n| 2 |"},
		{"empty first name", "| | B |\n| --- | --- |\n| 1 | 2 |", 1, "| | B |\n| --- | --- |\n| 1 | 2 |"},
		{"indented", "  | A | B |\n  | --- | --- |\n   | 1 | 2 |", 1, "| A | B |\n| --- | --- |\n| 1 | 2 |"},
		{"formats and links", "| **A** | [b](https://example.com) |\n| --- | --- |\n| `x` | ~~y~~ <br> z |", 1, "| **A** | [b](https://example.com) |\n| --- | --- |\n| `x` | ~~y~~ <br> z |"},
		{"escapes", "| A | B |\n| --- | --- |\n| a \\| b | \\* &amp; `\\|` |", 1, "| A | B |\n| --- | --- |\n| a \\| b | \\* &amp; `\\|` |"},
		{"footnote", "| A | B |\n| --- | --- |\n| x[^1] | 2 |\n\n[^1]: note", 1, "| A | B |\n| --- | --- |\n| x[^1] | 2 |"},
		{"returns", "| A | B |\r\n| --- | --- |\r\n| 1 | 2 |\r\n\r\nlast", 1, "| A | B |\n| --- | --- |\n| 1 | 2 |"},
		{"other letters", "| 이름 | 값 |\n| --- | --- |\n| 하나 | 🙂 |", 1, "| 이름 | 값 |\n| --- | --- |\n| 하나 | 🙂 |"},
		{"in a quote", "> | A | B |\n> | --- | --- |\n> | 1 | 2 |", 1, "| A | B |\n| --- | --- |\n| 1 | 2 |"},
		{"in two quotes", "> > A | B\n> > --- | ---\n>> 1 | 2", 1, "A | B\n--- | ---\n1 | 2"},
		{"in a list", "- item\n\n  | A | B |\n  | --- | --- |\n  | 1 | 2 |", 3, "| A | B |\n| --- | --- |\n| 1 | 2 |"},
		{"as the item of a list", "- | A | B |\n  | --- | --- |\n  | 1 | 2 |", 1, "| A | B |\n| --- | --- |\n| 1 | 2 |"},
		{"in a quote in a list", "1. item\n\n   > | A |\n   > | --- |\n   > | 1 |", 3, "| A |\n| --- |\n| 1 |"},
		{"ends with the next part", "| A |\n| --- |\n| 1 |\n# head", 1, "| A |\n| --- |\n| 1 |"},
		{"after text without a blank line", "text\n| A |\n| --- |\n| 1 |", 2, "| A |\n| --- |\n| 1 |"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ops, warnings := rowMarkdown(t, tc.src)
			codes := tableCodes(t, ops)
			if !slices.Equal(codes, []string{tc.want}) {
				t.Fatalf("code: %q", codes)
			}
			warnings = slices.DeleteFunc(warnings, func(w Warning) bool { return w.Code != "table_in_row" })
			if len(warnings) != 1 || warnings[0].Line != tc.line {
				t.Fatalf("warnings: %+v", warnings)
			}
			if got, want := tableCells(t, tc.want), tableCells(t, tc.src); !reflect.DeepEqual(got, want) {
				t.Fatalf("the code has the cells %q, the source %q", got, want)
			}
		})
	}
}

// All other blocks are the same as on a page, and in the same order.
func TestMarkdownInRowKeepsTheRest(t *testing.T) {
	t.Parallel()
	before, after := "# Head\n\n- item\n  - [ ] task\n\n> quote\n\n", "\n\n```go\nx\n```\n\nlast\n"
	table := "| A | B |\n| --- | --- |\n| 1 | 2 |"
	got, warnings := rowMarkdown(t, before+table+after)
	want, _, err := ParseMarkdown(before+"```markdown\n"+table+"\n```"+after, Placement{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if len(warnings) != 1 {
		t.Fatalf("warnings: %+v", warnings)
	}
}

// A table that does not fit into one code block becomes several, and each has
// the names of the columns.
func TestMarkdownLongTableInRow(t *testing.T) {
	t.Parallel()
	head := "| A | B |\n| --- | --- |"
	line := func(n int) string { return "| " + strings.Repeat("가", n-8) + " | 1 |" } // of n characters
	size := utf8.RuneCountInString(head)
	rows := func(n int) string { return strings.Repeat("\n"+line(99), n) } // 100 characters each
	fill := MaxCodeCodePoints - size - 7900
	for _, tc := range []struct {
		name  string
		src   string
		parts int
	}{
		{"just fits", head + rows(79) + "\n" + line(fill-1), 1},
		{"one character too much", head + rows(79) + "\n" + line(fill), 2},
		{"many", head + rows(1000), 13},
		{"longest row that fits beside the names", head + "\n" + line(MaxCodeCodePoints-size-1) + rows(1), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ops, warnings := rowMarkdown(t, tc.src)
			codes := tableCodes(t, ops)
			if len(codes) != tc.parts {
				t.Fatalf("%d parts", len(codes))
			}
			for _, code := range codes {
				if n := utf8.RuneCountInString(code); n > MaxCodeCodePoints {
					t.Fatalf("a part has %d characters", n)
				}
			}
			if got, want := tableCells(t, codes...), tableCells(t, tc.src); !reflect.DeepEqual(got, want) {
				t.Fatalf("%d rows became %d", len(want), len(got))
			}
			if len(warnings) != 1 || tc.parts > 1 != strings.Contains(warnings[0].Message, fmt.Sprint(tc.parts, " code blocks")) {
				t.Fatalf("warnings: %+v", warnings)
			}
		})
	}
	// Some lines fit beside no names. Then the text is only cut.
	for name, src := range map[string]string{
		"row that does not fit beside the names": head + "\n" + line(MaxCodeCodePoints-size) + rows(1),
		"row longer than a block":                head + rows(1) + "\n" + line(2*MaxCodeCodePoints+5) + rows(1),
		"names longer than a block":              "| " + strings.Repeat("N", MaxCodeCodePoints) + " |\n| --- |" + "\n| 1 |",
	} {
		t.Run(name, func(t *testing.T) {
			ops, _ := rowMarkdown(t, src)
			codes := tableCodes(t, ops)
			if strings.Join(codes, "") != src {
				t.Fatal("the text is another one")
			}
			for i, code := range codes {
				if n := utf8.RuneCountInString(code); n != MaxCodeCodePoints && i < len(codes)-1 || n > MaxCodeCodePoints {
					t.Fatalf("part %d has %d characters", i, n)
				}
			}
		})
	}
}

// The parts of random tables, read for a page, have the same cells as the
// table.
func TestMarkdownSplitTableKeepsCells(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(361, 8))
	word := func() string {
		words := []string{"", "a", "가나다", `a \| b`, "`x`", "**b**", "[l](https://example.com)", "🙂", "- x", "# x", "> x", "1", strings.Repeat("long ", 30)}
		return words[random.IntN(len(words))]
	}
	for range 300 {
		columns := 1 + random.IntN(4)
		wrap := []string{"", "> ", "> > "}[random.IntN(3)]
		line := func(cell func() string) string {
			cells := make([]string, columns)
			for i := range cells {
				cells[i] = cell()
			}
			return "| " + strings.Join(cells, " | ") + " |"
		}
		lines := []string{line(func() string { return "N" + word() }), line(func() string { return "---" })}
		for range random.IntN(30) {
			lines = append(lines, line(word))
		}
		src := wrap + strings.Join(lines, "\n"+wrap)
		ops, _ := rowMarkdown(t, src)
		if codes := tableCodes(t, ops); !slices.Equal(codes, []string{strings.Join(lines, "\n")}) {
			t.Fatalf("%q became %q", src, codes)
		}
		longest := 0
		for _, line := range lines[2:] {
			longest = max(longest, utf8.RuneCountInString(line))
		}
		limit := utf8.RuneCountInString(lines[0]+lines[1]) + 2 + longest + random.IntN(200)
		parts := splitTable(lines, limit)
		for i, part := range parts {
			if utf8.RuneCountInString(part) > limit || len(parts) > 1 && strings.Count(part, "\n") < 2 {
				t.Fatalf("part %d of %d with the limit %d: %q", i, len(parts), limit, part)
			}
		}
		if got, want := tableCells(t, parts...), tableCells(t, src); !reflect.DeepEqual(got, want) {
			t.Fatalf("%q became %q", want, got)
		}
	}
}

// Markdown for a row makes the same blocks through the operation and through
// the paste route, and no database.
func TestEditMarkdownTableInRow(t *testing.T) {
	t.Parallel()
	const source = "before\n\n- | A | B |\n  | --- | --- |\n  | 1 | 2 |\n"
	const code = "| A | B |\n| --- | --- |\n| 1 | 2 |"
	f := newNotebookExample(t)
	databases := func() (n int) {
		f.within(func(tx *sql.Tx) error {
			return tx.QueryRow(`SELECT count(*) FROM databases d JOIN items i ON i.id=d.id WHERE i.alive=1`).Scan(&n)
		})
		return n
	}
	before := databases()
	result := f.must("", &MarkdownToBlocksOp{Place: Placement{Page: editTarget(f.rows[0])}, Markdown: source})
	if warnings := result.Warnings; len(warnings) != 1 || warnings[0].Code != "table_in_row" || warnings[0].Line != 3 {
		t.Fatalf("warnings: %+v", warnings)
	}
	if n := databases(); n != before {
		t.Fatalf("%d databases instead of %d", n, before)
	}
	var kinds []ContentKind
	for _, record := range f.body(f.rows[0].ID) {
		content := record.Item.Data.(Block).Content
		kinds = append(kinds, content.Kind)
		if content.Kind == Code && (content.Code != code || content.Language != "markdown") {
			t.Fatalf("code: %+v", content)
		}
	}
	if !slices.Equal(kinds, []ContentKind{Paragraph, Bullet, Code}) {
		t.Fatalf("the row has %v", kinds)
	}

	// The browser asks for the names of the new items first, and sends their
	// ids with the operation.
	in := newWriterFixture(t).in
	html := "<p>before</p><ul><li><table><tr><th>A</th><th>B</th></tr><tr><td>1</td><td>2</td></tr></table></li></ul>"
	for i, request := range []map[string]any{{"markdown": source}, {"markdown": source, "row": true}, {"html": html}, {"html": html, "row": true}} {
		row := request["row"] == true
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		in.ServeHTTP(w, liveHTTPRequest("POST", "/_notebook/api/paste", string(body), "private"))
		var paste struct {
			Markdown string    `json:"markdown"`
			Warnings []Warning `json:"warnings"`
			Refs     []struct {
				Ref  string `json:"ref"`
				Kind Kind   `json:"kind"`
			} `json:"refs"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &paste); err != nil || w.Code != 200 {
			t.Fatalf("%d %s: %v", w.Code, w.Body, err)
		}
		op := &MarkdownToBlocksOp{Place: Placement{Page: editTarget(f.rows[1])}, Markdown: paste.Markdown}
		databases := 0
		for _, ref := range paste.Refs {
			op.ProposedIDs = append(op.ProposedIDs, ProposedItem{Ref: ref.Ref, ProposedID: *f.newID(ref.Kind)})
			if ref.Kind == DatabaseKind {
				databases++
			}
		}
		if row != (databases == 0) {
			t.Fatalf("request %d: %+v", i, paste.Refs)
		}
		if row {
			if len(paste.Warnings) != 1 || paste.Warnings[0].Code != "table_in_row" {
				t.Fatalf("warnings: %+v", paste.Warnings)
			}
			had := len(f.body(f.rows[1].ID))
			result := f.execute("a", op)
			if result.Results[0].Status != "applied" || len(f.body(f.rows[1].ID)) != had+len(paste.Refs) {
				t.Fatalf("request %d: %+v", i, result.Results)
			}
		}
	}
}

// body returns the living blocks of a holder in the order of reading.
func (f *checkedStore) body(holder ID) (blocks []itemRecord) {
	f.t.Helper()
	f.within(func(tx *sql.Tx) error {
		e := &edit{ctx: f.t.Context(), tx: tx}
		var visit func(parent *ID) error
		visit = func(parent *ID) error {
			children, err := e.siblings(BlockKind, holder, parent, nil)
			if err != nil {
				return err
			}
			for _, child := range children {
				blocks = append(blocks, child)
				if err := visit(idPointer(child.Item.ID())); err != nil {
					return err
				}
			}
			return nil
		}
		return visit(nil)
	})
	return blocks
}
