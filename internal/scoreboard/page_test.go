package scoreboard

import (
	"maps"
	"reflect"
	"slices"
	"testing"
)

const samplePage = `# Sample

Status: partly implemented

## Principles

1. Fast.

## Behavior

Intro text that
runs over two lines.

12. Undo reverts **only** your
    own [changes](x.md).
    - A nested point.

    A second paragraph of the rule.
21a. The ` + "`id`" + ` never *changes*.

` + "```" + `
13. Not a rule, this is code.
` + "```" + `

### Records

12. The same number under another heading.

| Field | Meaning |
| --- | --- |
| ` + "`a\\|b`" + ` | First |
| c | Second |

- An item
  with a second line.
- Another item

## Success criteria

| Criterion | Target |
| --- | --- |
| Fast ` + "`open`" + ` | Within 2 s |

## Current state

The records are **not built**
yet.

## Open questions

1. Whether to do more.
`

func TestParsePage(t *testing.T) {
	p := parsePage("docs/spec/sample.md", samplePage)
	if p.status != "partly implemented" {
		t.Errorf("status = %q", p.status)
	}
	if want := "The records are not built yet."; p.currentState != want {
		t.Errorf("current state = %q, want %q", p.currentState, want)
	}

	wantRules := []item{
		{under: "Principles", number: "1", line: 7, text: "Fast."},
		{under: "Behavior", number: "12", line: 14, text: "Undo reverts only your own changes."},
		{under: "Behavior", number: "21a", line: 19, text: "The id never changes."},
		{under: "Behavior > Records", number: "12", line: 27, text: "The same number under another heading."},
	}
	if !reflect.DeepEqual(p.rules, wantRules) {
		t.Errorf("rules:\n got %+v\nwant %+v", p.rules, wantRules)
	}

	wantCriteria := []item{{under: "Success criteria", number: "Fast `open`", line: 42, text: "Within 2 s"}}
	if !reflect.DeepEqual(p.criteria, wantCriteria) {
		t.Errorf("criteria:\n got %+v\nwant %+v", p.criteria, wantCriteria)
	}

	statements := map[string][]item{
		"Behavior": {
			{under: "Behavior", line: 11, text: "Intro text that runs over two lines."},
			{under: "Behavior", line: 14, text: "Undo reverts only your own changes."},
			{under: "Behavior", line: 19, text: "The id never changes."},
		},
		"Behavior > Records": {
			{under: "Behavior > Records", line: 27, text: "The same number under another heading."},
			{under: "Behavior > Records", line: 31, text: "a\\|b | First"},
			{under: "Behavior > Records", line: 32, text: "c | Second"},
			{under: "Behavior > Records", line: 34, text: "An item with a second line."},
			{under: "Behavior > Records", line: 36, text: "Another item"},
		},
	}
	for under, want := range statements {
		if got := p.statements[under]; !reflect.DeepEqual(got, want) {
			t.Errorf("statements under %q:\n got %+v\nwant %+v", under, got, want)
		}
	}
	wantBelow := map[int]string{14: "A nested point. A second paragraph of the rule.", 19: "13. Not a rule, this is code."}
	if !reflect.DeepEqual(p.below, wantBelow) {
		t.Errorf("below:\n got %v\nwant %v", p.below, wantBelow)
	}
	if p.headings["Behavior"] != 1 || p.headings["Nothing"] != 0 {
		t.Errorf("headings = %v", p.headings)
	}
}

// TestIndentedItems checks that spaces before an item do not hide it, as they
// do not in Markdown, and that the points below an item stay part of it.
func TestIndentedItems(t *testing.T) {
	p := parsePage("docs/spec/sample.md", `# Sample

## Behavior

1. First.
   1. Nested.
 2. Second.
  3) Third.
     - Nested.

 A paragraph.

   4. Fourth, after a paragraph.

     5. Nested, because the fourth starts further left.
	6. Behind a tab.

## Files

 - One.
   - Nested.
- Two.
 | A | B |
 | --- | --- |
 | c | d |
`)
	var rules []string
	for _, r := range p.rules {
		rules = append(rules, r.number+" "+r.text)
	}
	if want := []string{"1 First.", "2 Second.", "3 Third.", "4 Fourth, after a paragraph."}; !slices.Equal(rules, want) {
		t.Errorf("rules: %q, want %q", rules, want)
	}
	for under, want := range map[string][]string{
		"Behavior": {"First.", "Second.", "Third.", "A paragraph.", "Fourth, after a paragraph."},
		"Files":    {"One.", "Two.", "c | d"},
	} {
		var got []string
		for _, s := range p.statements[under] {
			got = append(got, s.text)
		}
		if !slices.Equal(got, want) {
			t.Errorf("statements under %q: %q, want %q", under, got, want)
		}
	}
}

// TestWhereAnItemEnds checks what ends the text column of a list item, so that
// the next item is not taken for a part of it.
func TestWhereAnItemEnds(t *testing.T) {
	p := parsePage("docs/spec/sample.md", `# Sample

## Rules

1. One.

   1. Nested.

A paragraph.

   2. Two, after a paragraph.

    8. Code, not a rule.

3. Three.

| A | B |
| --- | --- |
| c | d |

   4. Four, after a table.

5.	Five, after a tab.

`+"```"+`
9. Code.
~~~
9. Still code.
`+"```"+`

   6. Six, after code.

7. Seven.
   -	A part, after a tab.

## More rules

   1. One, after a heading.
 2. Two, further left.
   3. Three, not far enough right to be a part of it.
`)
	var got []string
	for _, r := range p.rules {
		got = append(got, r.number+" "+r.text)
	}
	want := []string{
		"1 One.", "2 Two, after a paragraph.", "3 Three.", "4 Four, after a table.", "5 Five, after a tab.", "6 Six, after code.", "7 Seven.",
		"1 One, after a heading.", "2 Two, further left.", "3 Three, not far enough right to be a part of it.",
	}
	if !slices.Equal(got, want) {
		t.Errorf("rules:\n%q\nwant:\n%q", got, want)
	}
}

// TestBelowAnItem checks which lines count with an item, below its first
// paragraph.
func TestBelowAnItem(t *testing.T) {
	p := parsePage("docs/spec/sample.md", `# Sample

Before the first section.

## Behavior

    Code that follows no item.

1. One, on
   two lines.
   - A part.

     More of the part.
2. Two.

   | A | B |
   | --- | --- |
   | c | d |

   `+"```"+`
   code of two
   `+"```"+`
3. Three.
   - A part
of three, further left.
4. Four.

`+"```"+`
code after four

more code
`+"```"+`

A paragraph.

| E | F |
| --- | --- |
| g | h |

`+"```"+`
code after g
`+"```"+`

5. Five.

## Empty

`+"```"+`
code that follows no item
`+"```"+`
`)
	got := map[string]string{}
	for _, it := range p.statements["Behavior"] {
		got[it.text] = p.below[it.line]
	}
	want := map[string]string{
		"One, on two lines.": "A part. More of the part.",
		"Two.":               "| A | B | | --- | --- | | c | d | code of two",
		"Three.":             "A part of three, further left.",
		"Four.":              "code after four more code",
		"A paragraph.":       "",
		"g | h":              "code after g",
		"Five.":              "",
	}
	if !maps.Equal(got, want) {
		t.Errorf("below:\n got %q\nwant %q", got, want)
	}
	if len(p.below) != 5 {
		t.Errorf("lines that belong to no item are kept: %v", p.below)
	}
}

func TestPlainText(t *testing.T) {
	for in, want := range map[string]string{
		"- **Bold** and `code`":            "Bold and code",
		"3. A [link](https://x.test/a) .":  "A link .",
		"![alt text](a.png) after":         "alt text after",
		"2 * 3 stays, *this* goes":         "2 * 3 stays, this goes",
		"files `*.md`  and   more":         "files *.md and more",
		"`[a](b)` and `__x__` are code":    "[a](b) and __x__ are code",
		"a*b*c keeps its stars":            "a*b*c keeps its stars",
		"__init__ loses its underscores _": "init loses its underscores _",
	} {
		if got := plainText(in); got != want {
			t.Errorf("plainText(%q) = %q, want %q", in, got, want)
		}
	}
}
