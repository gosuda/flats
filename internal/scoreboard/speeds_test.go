package scoreboard

import (
	"maps"
	"strings"
	"testing"
)

const (
	notesResult = "docs/scoreboard/results/notebook.notes.json"
	// needsTimes is what the gate says about notebook.notes/open-note when a
	// pull request without a comparison changes its code.
	needsTimes = "25.5 docs/scoreboard/features/notebook.json: notebook.notes/open-note: needs a speed comparison for what this pull request changes now, and it has none" + again
	again      = ". Run `go run ./internal/scoreboard/cmd/scoreboard measure` on a calm machine and commit " + notesResult
)

// compared is a pull request that changes a file of notebook.notes, or what
// change does, and brings a comparison for its present content.
func compared(t *testing.T, comparison string, change func(files map[string]string)) *repo {
	t.Helper()
	if change == nil {
		change = func(files map[string]string) { files["internal/notes/web/app.js"] = "2" }
	}
	i, err := Affected(pullRequest(t, gateFiles(t), change).root, "HEAD^1")
	if err != nil {
		t.Fatal(err)
	}
	return pullRequest(t, gateFiles(t), func(files map[string]string) {
		change(files)
		files[notesResult] = `{"feature": "notebook.notes", "actions": {` + strings.ReplaceAll(comparison, "CONTENT", i.Content) + "}}\n"
	})
}

func TestGateSpeeds(t *testing.T) {
	const open = "docs/scoreboard/features/notebook.json: notebook.notes/open-note"
	const same = `[100, 101], [100, 99], [100, 101], [100, 99], [100, 100]`
	const slow = `[100, 120], [100, 121], [100, 119], [100, 120], [100, 120]`
	const lacksOld = "25.5 " + open + ": needs a speed comparison for what this pull request changes now, and the one it has lacks times of the old build, which has this action too. When that build cannot give any, a maintainer has to accept that" + again
	newAction := func(files map[string]string) {
		files["internal/notes/web/app.js"] = "2"
		edit(t, files, notesRow, `"speed": [`, `"speed": [{"id": "find", "action": "Find", "statistic": "p95", "target_ms": 200, "source": "docs/spec/notes.md", "scenario": "`+notesJS+`"},`)
	}
	for name, c := range map[string]struct {
		comparison string
		change     func(files map[string]string)
		want       string
		row        string // of the report
	}{
		"not slower": {
			comparison: `"open-note": {"comparison": {"content": "CONTENT", "pairs_ms": [` + same + `]}}`,
			row:        "| Open a note (`notebook.notes/open-note`) | 100.00 ms | 100.00 ms | 1.000 | 0.00 ms | 4.00 ms | 2 of 5 | not slower |",
		},
		"slower": {
			comparison: `"open-note": {"comparison": {"content": "CONTENT", "pairs_ms": [` + slow + `, ` + slow + `]}}`,
			want:       "25.6 " + open + ": became slower: 100.00 ms before, 120.00 ms now, ratio 1.200, slower in 10 of 10 pairs",
			row:        "| Open a note (`notebook.notes/open-note`) | 100.00 ms | 120.00 ms | 1.200 | 20.00 ms | 4.00 ms | 10 of 10 | **slower** |",
		},
		"earlier pairs stay": {
			comparison: `"open-note": {"comparison": {"content": "CONTENT", "pairs_ms": [` + same + `, ` + slow + `, ` + slow + `]}}`,
			want:       "25.6 " + open + ": became slower: 100.00 ms before, 120.00 ms now, ratio 1.200, slower in 12 of 15 pairs",
		},
		"the old scenario on the old build": {
			comparison: `"open-note": {"comparison": {"content": "CONTENT", "old_scenario": true, "pairs_ms": [` + same + `]}}`,
			row:        "| not slower; the old build ran its old scenario |",
		},
		"no comparison": {
			comparison: `"open-note": {"reference": {"samples_ms": [[150]]}}`,
			want:       needsTimes,
		},
		"for other content": {
			comparison: `"open-note": {"comparison": {"content": "sha256:old", "pairs_ms": [` + slow + `]}}`,
			want:       "25.5 " + open + ": needs a speed comparison for what this pull request changes now, and the one it has belongs to other content" + again,
		},
		"too few pairs": {
			comparison: `"open-note": {"comparison": {"content": "CONTENT", "pairs_ms": [[100, 100], [100, 100]]}}`,
			want:       "25.5 " + open + ": needs a speed comparison for what this pull request changes now, and it has 2 of 5 pairs" + again,
		},
		"no old times of an action on main": {
			comparison: `"open-note": {"comparison": {"content": "CONTENT", "pairs_ms": [[null, 100], [100, 100], [100, 100], [100, 100], [100, 100]]}}`,
			want:       lacksOld,
		},
		"no old times at all of an action on main": {
			comparison: `"open-note": {"comparison": {"content": "CONTENT", "pairs_ms": [[null, 100], [null, 100], [null, 100], [null, 100], [null, 100]]}}`,
			want:       lacksOld,
			row:        "| Open a note (`notebook.notes/open-note`) | | 100.00 ms | | | | | no times of the old build |",
		},
		"a new action has no old times": {
			comparison: `"open-note": {"comparison": {"content": "CONTENT", "pairs_ms": [` + same + `]}}, "find": {"comparison": {"content": "CONTENT", "pairs_ms": [[null, 70], [null, 71], [null, 70], [null, 70], [null, 90]]}}`,
			change:     newAction,
			row:        "| Find (`notebook.notes/find`) | | 70.00 ms | | | | | new action |",
		},
		"one of two actions": {
			comparison: `"open-note": {"comparison": {"content": "CONTENT", "pairs_ms": [` + same + `]}}`,
			change:     newAction,
			want:       "25.5 docs/scoreboard/features/notebook.json: notebook.notes/find: needs a speed comparison for what this pull request changes now, and it has none" + again,
		},
		"a pair without a new time": {
			comparison: `"open-note": {"comparison": {"content": "CONTENT", "pairs_ms": [` + same + `, [100, null]]}}`,
			want:       "25.1 " + notesResult + ": a pair of open-note has no time of the new build",
		},
		"a pair without any time": {
			comparison: `"open-note": {"comparison": {"content": "CONTENT", "pairs_ms": [` + same + `]}}, "find": {"comparison": {"content": "CONTENT", "pairs_ms": [[null, null], [null, null], [null, null], [null, null], [null, null]]}}`,
			change:     newAction,
			want:       "25.1 " + notesResult + ": a pair of find has no time of the new build",
		},
		"times of an action that no row names": {
			comparison: `"open-note": {"comparison": {"content": "CONTENT", "pairs_ms": [` + same + `]}}, "close-note": {}`,
			want:       "25.1 " + notesResult + ": holds times of close-note, which the row does not name",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := compared(t, c.comparison, c.change).gate("")
			if got := g.findingLines(); got != c.want {
				t.Errorf("findings:\n%s\nwant:\n%s", got, c.want)
			}
			if !strings.Contains(g.Text, c.row) {
				t.Errorf("report:\n%s\nwithout: %s", g.Text, c.row)
			}
		})
	}
}

// Times that somebody took on an unchanged main say nothing about a pull
// request that changes no code either.
func TestGateWithoutAChangeOfCode(t *testing.T) {
	t.Parallel()
	g := compared(t, `"open-note": {"comparison": {"content": "CONTENT", "pairs_ms": [[100, 120], [100, 120], [100, 120], [100, 120], [100, 120]]}}`, func(files map[string]string) {
		files["docs/other.md"] = "# Other\n"
	}).gate("")
	if !g.Passes() || strings.Contains(g.Text, "Speed comparisons") {
		t.Errorf("report:\n%s", g.Text)
	}
}

// An acceptance of a slower action is for the content and the pairs it was
// given for.
func TestAcceptedSlowdown(t *testing.T) {
	t.Parallel()
	pairs := func(p string) string {
		return `"open-note": {"comparison": {"content": "CONTENT", "pairs_ms": [` + p + `]}}`
	}
	const slow = `[100, 120], [100, 121], [100, 119], [100, 120], [100, 120]`
	first := compared(t, pairs(slow), nil)
	code := codeOf(t, first.gate(""))
	if !first.gate(code).Passes() {
		t.Error("the accepted report fails")
	}
	more := func(files map[string]string) { maps.Copy(files, map[string]string{"internal/notes/web/app.js": "3"}) }
	for name, r := range map[string]*repo{
		"after five more pairs":   compared(t, pairs(slow+`, `+slow), nil),
		"after another change":    compared(t, pairs(slow), more),
		"after the times changed": compared(t, pairs(strings.Replace(slow, "121", "122", 1)), nil),
	} {
		if g := r.gate(code); g.Passes() {
			t.Errorf("%s: the old acceptance still counts:\n%s", name, g.Text)
		}
	}
}

func TestResultFile(t *testing.T) {
	r := &Result{Feature: "notebook.notes", Actions: map[string]*ActionResult{"open": {
		Reference: &Reference{
			BuiltOn: "0123456789", Source: "sha256:1", Date: "2027-01-05",
			Environment: Environment{Chip: "Chip [1, 2]", Cores: 14, MemoryGB: 36, OS: "macOS 27.3.1", Power: "ac", Load: [2]float64{1.9, 2.3}},
			Samples:     [][]float64{{40.8, 41.2}, {43}},
		},
		Comparison: &Comparison{Content: "sha256:2", OldScenario: true, Pairs: append(pairsOf(40.8, 41), newPair(nil, 7))},
	}}}
	const want = `{
  "feature": "notebook.notes",
  "actions": {
    "open": {
      "reference": {
        "built_on": "0123456789",
        "source": "sha256:1",
        "date": "2027-01-05",
        "environment": {
          "chip": "Chip [1, 2]",
          "cores": 14,
          "memory_gb": 36,
          "os": "macOS 27.3.1",
          "power": "ac",
          "load": [1.9, 2.3]
        },
        "samples_ms": [
          [40.8, 41.2],
          [43]
        ]
      },
      "comparison": {
        "content": "sha256:2",
        "environment": {
          "chip": "",
          "cores": 0,
          "memory_gb": 0,
          "os": "",
          "power": "",
          "load": [0, 0]
        },
        "old_scenario": true,
        "pairs_ms": [
          [40.8, 41],
          [null, 7]
        ]
      }
    }
  }
}
`
	got, err := r.encode()
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("wrote\n%s\nwant\n%s", got, want)
	}
}
