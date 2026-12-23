package formula

import (
	"bytes"
	"cmp"
	"encoding/json"
	"flag"
	"os"
	"slices"
	"testing"
	"unicode"
	"unicode/utf8"
)

var updateFoldClasses = flag.Bool("update-fold-classes", false, "rewrite ../web/testdata/foldclasses.json from FoldName")

// foldClassesPath is the file the sheet client's tests read to compare
// their check of tab names (web/tabs.js, sameName) with FoldName.
const foldClassesPath = "../web/testdata/foldclasses.json"

// foldClasses is foldclasses.json: the Unicode version of the fold table,
// and every class of two or more code points that FoldName makes equal,
// each class in order and the classes in the order of their first code
// point.
type foldClasses struct {
	Unicode string   `json:"unicode"`
	Classes [][]rune `json:"classes"`
}

// buildFoldClasses groups every code point by FoldName.
func buildFoldClasses() foldClasses {
	fold := func(r rune) rune {
		f, _ := utf8.DecodeRuneInString(FoldName(string(r)))
		return f
	}
	members := map[rune][]rune{}
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if !utf8.ValidRune(r) {
			continue // a surrogate: string(r) is U+FFFD
		}
		if f := fold(r); f != r {
			members[f] = append(members[f], r)
		}
	}
	var classes [][]rune
	for f, class := range members {
		if fold(f) == f {
			class = append(class, f)
		}
		if len(class) > 1 {
			slices.Sort(class)
			classes = append(classes, class)
		}
	}
	slices.SortFunc(classes, func(a, b []rune) int { return cmp.Compare(a[0], b[0]) })
	return foldClasses{Unicode: foldUnicode, Classes: classes}
}

// foldClassesFile writes one class to a line.
func foldClassesFile(fc foldClasses) ([]byte, error) {
	var b bytes.Buffer
	version, err := json.Marshal(fc.Unicode)
	if err != nil {
		return nil, err
	}
	b.WriteString(`{"unicode":`)
	b.Write(version)
	b.WriteString(`,"classes":[`)
	for i, class := range fc.Classes {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
		row, err := json.Marshal(class)
		if err != nil {
			return nil, err
		}
		b.Write(row)
	}
	b.WriteString("\n]}\n")
	return b.Bytes(), nil
}

// TestFoldClassesAreBuilt holds web/testdata/foldclasses.json to FoldName
// and to the Unicode version of the fold table, so the client's test can
// check its own comparison of tab names on every code point that folds.
// With -update-fold-classes it writes the file.
func TestFoldClassesAreBuilt(t *testing.T) {
	want := buildFoldClasses()
	if *updateFoldClasses {
		src, err := foldClassesFile(want)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(foldClassesPath, src, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	var got foldClasses
	raw, err := os.ReadFile(foldClassesPath)
	if err == nil {
		err = json.Unmarshal(raw, &got)
	}
	if err != nil {
		t.Fatalf("%s: %v: run go test ./internal/sheet/formula -run TestFoldClassesAreBuilt -update-fold-classes", foldClassesPath, err)
	}
	if got.Unicode != want.Unicode || !slices.EqualFunc(got.Classes, want.Classes, slices.Equal) {
		t.Fatalf("%s was built from Unicode %s and holds %d classes; FoldName is at Unicode %s and makes %d: run go test ./internal/sheet/formula -run TestFoldClassesAreBuilt -update-fold-classes",
			foldClassesPath, got.Unicode, len(got.Classes), want.Unicode, len(want.Classes))
	}
}
