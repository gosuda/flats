package scoreboard

import (
	"context"
	"debug/buildinfo"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	openScenario = "scripts/scoreboard/notebook/open.mjs"
	syncScenario = "scripts/scoreboard/platform/sync.mjs"
)

// bench is a runner whose sides are pretended: each run of a scenario takes
// what times says.
type bench struct {
	c     *comparer
	out   strings.Builder
	log   []string           // what was opened, run and closed, in this order
	saved map[string]*Result // as they were when they were written
	// times answers the run of a side, "old" or "new", with an open scenario.
	// runs counts from 0, which is the run that warms up.
	times func(side, scenario string, runs int) (map[string][]float64, error)
}

type pretended struct {
	b              *bench
	side, scenario string
	runs           int
	hold           time.Duration
}

func (p *pretended) run(context.Context) (map[string][]float64, error) {
	p.b.log = append(p.b.log, p.side)
	times, err := p.b.times(p.side, p.scenario, p.runs)
	p.runs++
	return times, err
}

func (p *pretended) slow(d time.Duration) { p.hold = d }

func (p *pretended) close() error {
	p.b.log = append(p.b.log, "close "+p.side)
	return nil
}

// newBench has three measured actions: open and find of one scenario, and sync
// of another. main has the first and the last.
func newBench(m *machine) *bench {
	action := func(id, scenario string) Action {
		return Action{ID: id, Action: id, Statistic: "median", TargetMS: 100, Scenario: scenario}
	}
	b := &bench{saved: map[string]*Result{}}
	b.c = &comparer{
		runner: runner{out: &b.out, machine: m},
		old:    built{"old/flats", "old/tree"}, now: built{"new/flats", "new/tree"},
		main: &Scoreboard{Features: []*Feature{
			{ID: "notebook.notes", Speed: []Action{action("open", "scripts/scoreboard/notebook/before.mjs")}},
			{ID: "platform.store", Speed: []Action{action("sync", syncScenario)}},
		}},
		board: &Scoreboard{Results: map[string]*Result{}, Features: []*Feature{
			{ID: "notebook.notes", Speed: []Action{action("open", openScenario), action("find", openScenario)}},
			{ID: "platform.store", Speed: []Action{action("sync", syncScenario)}},
		}},
		content: "sha256:now",
		stamp:   Reference{Environment: Environment{Chip: "Chip 1", Cores: 14, MemoryGB: 36, OS: "macOS 27.3.1", Power: "ac"}},
		source:  func(f *Feature) (string, error) { return "sha256:" + f.ID, nil },
		save: func(r *Result) error {
			out, err := r.encode()
			if err != nil {
				return err
			}
			again := &Result{}
			b.saved[r.Feature] = again
			return decode(out, again, false)
		},
	}
	b.c.open = func(_ context.Context, side built, scenario string, proxied bool) (player, error) {
		if proxied {
			return nil, errors.New("a comparison needs no proxy")
		}
		p := &pretended{b: b, side: path.Dir(side.flats), scenario: path.Dir(side.tree) + ":" + path.Base(scenario)}
		b.log = append(b.log, "open "+p.side+" "+p.scenario)
		return p, nil
	}
	b.times = func(side, scenario string, runs int) (map[string][]float64, error) { return steady(50, 50)(side), nil }
	return b
}

// steady gives every action the same time on each side.
func steady(old, now float64) func(side string) map[string][]float64 {
	return func(side string) map[string][]float64 {
		ms := now
		if side == "old" {
			ms = old
		}
		return map[string][]float64{"notebook.notes/open": {ms, ms, ms}, "notebook.notes/find": {ms}, "platform.store/sync": {ms}}
	}
}

func (b *bench) pairs(feature, action string) string {
	r := b.saved[feature]
	if r.comparison(action) == nil {
		return "none"
	}
	var out []string
	for _, p := range r.comparison(action).Pairs {
		old := "-"
		if p[0] != nil {
			old = fmt.Sprint(*p[0])
		}
		out = append(out, old+"/"+fmt.Sprint(*p[1]))
	}
	return strings.Join(out, " ")
}

func calmMachine() *machine { return pretend(nil, reading{load: 1}) }

func TestCompareTakesTurns(t *testing.T) {
	b := newBench(calmMachine())
	slower, err := b.c.compareAll(t.Context(), []string{openScenario})
	if err != nil || slower {
		t.Fatal(slower, err)
	}
	want := "open new new:open.mjs, new, open old new:open.mjs, old, " +
		"old, new, new, old, old, new, new, old, old, new, close old, close new"
	if got := strings.Join(b.log, ", "); got != want {
		t.Errorf("order:\n%s\nwant:\n%s", got, want)
	}
	for _, action := range []string{"open", "find"} {
		if got := b.pairs("notebook.notes", action); got != "50/50 50/50 50/50 50/50 50/50" {
			t.Errorf("pairs of %s: %s", action, got)
		}
	}
	c := b.saved["notebook.notes"].comparison("open")
	if c.Content != "sha256:now" || c.OldScenario || c.Environment.Load != [2]float64{1, 1} || c.Environment.Chip != "Chip 1" {
		t.Errorf("comparison %+v", c)
	}
	if b.saved["notebook.notes"].reference("open") != nil {
		t.Error("another machine than the reference machine wrote reference times")
	}
	if len(b.saved) != 1 {
		t.Errorf("saved %v", slices.Sorted(maps.Keys(b.saved)))
	}
}

func TestCompareMeasuresAgainBeforeItCallsAnActionSlower(t *testing.T) {
	// The new side is slower in the first five pairs only.
	noise := newBench(calmMachine())
	noise.times = func(side, _ string, runs int) (map[string][]float64, error) {
		if runs > 5 {
			return steady(50, 49)(side), nil
		}
		return steady(50, 60)(side), nil
	}
	slower, err := noise.c.compareAll(t.Context(), []string{openScenario})
	if err != nil || slower {
		t.Errorf("noise: slower = %v, %v", slower, err)
	}
	if got, want := noise.pairs("notebook.notes", "open"), "50/60 50/60 50/60 50/60 50/60 50/49 50/49 50/49 50/49 50/49"; got != want {
		t.Errorf("noise: pairs %s", got)
	}

	b := newBench(calmMachine())
	b.times = func(side, _ string, _ int) (map[string][]float64, error) { return steady(50, 60)(side), nil }
	slower, err = b.c.compareAll(t.Context(), []string{openScenario, syncScenario})
	if err != nil || !slower {
		t.Errorf("slower = %v, %v", slower, err)
	}
	if want := "platform.store/sync: SLOWER: 50.00 ms before, 60.00 ms now, ratio 1.200, slower in 10 of 10 pairs"; !strings.Contains(b.out.String(), want) {
		t.Errorf("printed:\n%s", &b.out)
	}
}

// Rule 38: pairs for the same content stay, others go.
func TestCompareAddsToEarlierPairs(t *testing.T) {
	for content, want := range map[string]string{
		"sha256:now":     "10/90 50/50 50/50 50/50 50/50 50/50",
		"sha256:earlier": "50/50 50/50 50/50 50/50 50/50",
	} {
		b := newBench(calmMachine())
		b.c.board.Results["notebook.notes"] = &Result{Feature: "notebook.notes", Actions: map[string]*ActionResult{
			"open": {Comparison: &Comparison{Content: content, Pairs: pairsOf(10, 90)}},
		}}
		if _, err := b.c.compareAll(t.Context(), []string{openScenario}); err != nil {
			t.Fatal(err)
		}
		if got := b.pairs("notebook.notes", "open"); got != want {
			t.Errorf("after a comparison for %s: %s, want %s", content, got, want)
		}
	}
}

// Pairs of a call in which the old build failed do not stay beside complete
// ones, except those of an action that is new.
func TestCompareReplacesPairsWithoutOldTimes(t *testing.T) {
	b := newBench(calmMachine())
	b.times = func(side, _ string, _ int) (map[string][]float64, error) {
		if side == "old" {
			return nil, errors.New("the port is taken")
		}
		return steady(50, 60)(side), nil
	}
	if _, err := b.c.compareAll(t.Context(), []string{openScenario}); err != nil {
		t.Fatal(err)
	}
	if got := b.pairs("notebook.notes", "open"); got != "-/60 -/60 -/60 -/60 -/60" {
		t.Fatalf("pairs without the old build: %s", got)
	}
	b.times = func(side, _ string, _ int) (map[string][]float64, error) {
		times := steady(50, 50)(side)
		if side == "old" {
			delete(times, "notebook.notes/find")
		}
		return times, nil
	}
	if _, err := b.c.compareAll(t.Context(), []string{openScenario}); err != nil {
		t.Fatal(err)
	}
	for action, want := range map[string]string{
		"open": "50/50 50/50 50/50 50/50 50/50",
		"find": "-/60 -/60 -/60 -/60 -/60 -/50 -/50 -/50 -/50 -/50",
	} {
		if got := b.pairs("notebook.notes", action); got != want {
			t.Errorf("pairs of %s: %s, want %s", action, got, want)
		}
	}
}

func TestReferenceTimes(t *testing.T) {
	b := newBench(calmMachine())
	b.c.stamp.BuiltOn, b.c.stamp.Date = "0123456789", "2027-01-05"
	b.times = func(side, _ string, runs int) (map[string][]float64, error) {
		// find is slower, so there are five more pairs.
		return map[string][]float64{"notebook.notes/open": {40.04, float64(runs)}, "notebook.notes/find": steady(50, 90)(side)["notebook.notes/find"]}, nil
	}
	if _, err := b.c.compareAll(t.Context(), []string{openScenario}); err != nil {
		t.Fatal(err)
	}
	ref := b.saved["notebook.notes"].reference("open")
	if ref == nil {
		t.Fatal("no reference times")
	}
	if got := fmt.Sprint(ref.Samples); got != "[[40 1] [40 2] [40 3] [40 4] [40 5]]" {
		t.Errorf("samples %s", got)
	}
	if ref.Source != "sha256:notebook.notes" || ref.BuiltOn != "0123456789" || ref.Date != "2027-01-05" || ref.Environment.Load != [2]float64{1, 1} {
		t.Errorf("reference %+v", ref)
	}
}

// The results are published (rule 48).
func TestResultsNameNoPersonAndNoComputer(t *testing.T) {
	const marker = "marker-4711"
	for _, name := range []string{"USER", "LOGNAME", "HOME", "HOSTNAME", "TMPDIR"} {
		t.Setenv(name, "/"+marker)
	}
	env, err := environment()
	if err != nil {
		t.Skip(err)
	}
	b := newBench(calmMachine())
	b.c.stamp = Reference{BuiltOn: "0123456789", Date: "2027-01-05", Environment: env}
	if _, err := b.c.compareAll(t.Context(), []string{openScenario}); err != nil {
		t.Fatal(err)
	}
	out, err := b.saved["notebook.notes"].encode()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), env.Chip) {
		t.Fatalf("the results do not name the chip:\n%s", out)
	}
	private := map[string]string{"environment": marker}
	if private["computer"], err = os.Hostname(); err != nil {
		t.Fatal(err)
	}
	if u, err := user.Current(); err == nil {
		private["login"], private["name"], private["home"] = u.Username, u.Name, u.HomeDir
	}
	for what, value := range private {
		if len(value) > 3 && strings.Contains(string(out), value) { // a short one can be part of a word
			t.Errorf("the results hold the %s:\n%s", what, out)
		}
	}

	var fields []string
	for _, m := range regexp.MustCompile(`"([a-z_]+)":`).FindAllStringSubmatch(string(out), -1) {
		fields = append(fields, m[1])
	}
	slices.Sort(fields)
	want := []string{"actions", "built_on", "chip", "comparison", "content", "cores", "date", "environment", "feature", "find", "load", "memory_gb", "open", "os", "pairs_ms", "power", "reference", "samples_ms", "source"}
	if got := slices.Compact(fields); !slices.Equal(got, want) {
		t.Errorf("fields %q, want %q", got, want)
	}
}

// Rule 39 and its limits.
func TestOldBuildWithTheOldScenario(t *testing.T) {
	cannot := errors.New("no such address")
	for name, c := range map[string]struct {
		times      func(side, scenario string, runs int) (map[string][]float64, error)
		noRows     bool
		open, find string
		oldOne     bool
		says       string
	}{
		"its own scenario": {
			times: func(side, scenario string, _ int) (map[string][]float64, error) {
				if scenario == "old:before.mjs" {
					return map[string][]float64{"notebook.notes/open": {40}}, nil
				}
				if side == "old" {
					return nil, cannot
				}
				return steady(0, 50)(side), nil
			},
			open: "40/50 40/50 40/50 40/50 40/50 40/50 40/50 40/50 40/50 40/50", find: "-/50 -/50 -/50 -/50 -/50 -/50 -/50 -/50 -/50 -/50", oldOne: true,
			says: "notebook.notes/find: new action, 50.00 ms",
		},
		"neither works": {
			times: func(side, _ string, _ int) (map[string][]float64, error) {
				if side == "old" {
					return nil, cannot
				}
				return steady(0, 50)(side), nil
			},
			open: "-/50 -/50 -/50 -/50 -/50", find: "-/50 -/50 -/50 -/50 -/50",
			says: "notebook.notes/open: the old build gave no times, although it has this action. Run this again; the gate does not pass without them unless a maintainer accepts it",
		},
		"no rows on main": {
			times: func(side, _ string, _ int) (map[string][]float64, error) {
				if side == "old" {
					return nil, cannot
				}
				return steady(0, 50)(side), nil
			},
			noRows: true,
			open:   "-/50 -/50 -/50 -/50 -/50", find: "-/50 -/50 -/50 -/50 -/50",
			says: "notebook.notes/open: new action, 50.00 ms",
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(calmMachine())
			b.times = c.times
			if c.noRows {
				b.c.main = nil
			}
			if _, err := b.c.compareAll(t.Context(), []string{openScenario}); err != nil {
				t.Fatal(err)
			}
			if got := b.pairs("notebook.notes", "open"); got != c.open {
				t.Errorf("open: %s, want %s", got, c.open)
			}
			if got := b.pairs("notebook.notes", "find"); got != c.find {
				t.Errorf("find: %s, want %s", got, c.find)
			}
			if got := b.saved["notebook.notes"].comparison("open").OldScenario; got != c.oldOne {
				t.Errorf("old scenario = %v", got)
			}
			if !strings.Contains(b.out.String(), c.says) {
				t.Errorf("printed:\n%s\nwithout: %s", &b.out, c.says)
			}
			for _, side := range []string{"old", "new"} {
				if opened, closed := entries(b.log, "open "+side), entries(b.log, "close "+side); opened != closed {
					t.Errorf("%s: opened %d, closed %d times", side, opened, closed)
				}
			}
		})
	}
}

// entries counts those that start with a text.
func entries(log []string, start string) int {
	n := 0
	for _, l := range log {
		if strings.HasPrefix(l, start) {
			n++
		}
	}
	return n
}

// Rule 41: a machine that gets busy ends the call. What was finished stays.
func TestCompareStopsOnABusyMachine(t *testing.T) {
	// The first scenario reads the load at its start, before each of its five
	// pairs and at its end. The second one is at its third pair.
	readings := slices.Repeat([]reading{{load: 1}}, 7+3)
	for name, then := range map[string]reading{"busy": {load: 9}, "on battery": {load: 1, battery: true}, "set aside": {load: 1, aside: true}} {
		b := newBench(pretend(nil, append(slices.Clone(readings), then)...))
		_, err := b.c.compareAll(t.Context(), []string{openScenario, syncScenario})
		if err == nil || !strings.HasPrefix(err.Error(), syncScenario+" gives no result: nothing is measured: ") {
			t.Errorf("%s: %v", name, err)
		}
		if got := b.pairs("notebook.notes", "open"); got != "50/50 50/50 50/50 50/50 50/50" {
			t.Errorf("%s: the finished scenario has the pairs %s", name, got)
		}
		if b.saved["platform.store"] != nil {
			t.Errorf("%s: the scenario that stopped has a result", name)
		}
		if got := entries(b.log[slices.Index(b.log, "open new new:sync.mjs"):], "old"); got != 1+2 {
			t.Errorf("%s: the old side ran %d times in the second scenario, want the warm-up and two pairs", name, got)
		}
		if got := strings.Join(b.log[len(b.log)-2:], ", "); got != "close old, close new" {
			t.Errorf("%s: ended with %s", name, got)
		}

		b = newBench(pretend(nil, append(slices.Clone(readings[:6]), then)...))
		if _, err := b.c.compareAll(t.Context(), []string{openScenario}); err == nil || len(b.saved) > 0 {
			t.Errorf("%s during the last pair: %v, and %d results", name, err, len(b.saved))
		}

		b = newBench(pretend(nil, then))
		if _, err := b.c.compareAll(t.Context(), []string{openScenario}); err == nil || len(b.log) > 0 || len(b.saved) > 0 {
			t.Errorf("%s at the start: %v, %q, and %d results", name, err, b.log, len(b.saved))
		}
	}
}

// Rule 45: a run that fails is no time.
func TestCompareStopsWhenARunFails(t *testing.T) {
	for name, c := range map[string]struct {
		times map[string][]float64
		err   error
		want  string
	}{
		"an error":  {nil, errors.New("the page did not load"), openScenario + " gives no result: the page did not load"},
		"no times":  {map[string][]float64{"notebook.notes/open": {1}}, nil, openScenario + " gives no result: notebook.notes/find: the scenario returned no times for it"},
		"no sample": {map[string][]float64{"notebook.notes/open": {1}, "notebook.notes/find": {}}, nil, openScenario + " gives no result: notebook.notes/find: the scenario returned no times for it"},
	} {
		b := newBench(calmMachine())
		b.times = func(side, _ string, runs int) (map[string][]float64, error) {
			if side == "new" && runs == 3 {
				return c.times, c.err
			}
			return steady(50, 50)(side), nil
		}
		if _, err := b.c.compareAll(t.Context(), []string{openScenario}); message(err) != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
		if len(b.saved) > 0 {
			t.Errorf("%s: saved a result", name)
		}
	}
}

func TestChooseScenarios(t *testing.T) {
	r := pullRequest(t, gateFiles(t), func(files map[string]string) {
		edit(t, files, notesRow, `, "data": "internal/notes/benchdata"`, ``)
		files["internal/notes/sync.go"] = "package notes\n\nvar synced int\n"
	})
	b, err := openBranch(r.root, "HEAD^1")
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		selection Selection
		want      string
	}{
		"what the branch needs":  {Selection{}, notesJS},
		"everything":             {Selection{All: true}, notesJS},
		"a feature":              {Selection{Features: []string{"notebook.notes"}}, notesJS},
		"a feature twice":        {Selection{Features: []string{"notebook.notes", "notebook.notes"}}, notesJS},
		"an unknown feature":     {Selection{Features: []string{"notebook.none"}}, "no feature has the id notebook.none"},
		"a feature without time": {Selection{Features: []string{"platform.store"}}, "platform.store has no action that can be measured"},
	} {
		got, err := b.choose(c.selection)
		if text := strings.Join(got, " ") + message(err); text != c.want {
			t.Errorf("%s: %s, want %s", name, text, c.want)
		}
	}

	// A call in which the old build failed has to be repeated.
	for want, pairs := range map[string][]Pair{
		"":      pairsOf(1, 1, 1, 1, 1, 1, 1, 1, 1, 1),
		notesJS: {newPair(nil, 1), newPair(nil, 1), newPair(nil, 1), newPair(nil, 1), newPair(nil, 1)},
	} {
		b.merged.board.Results["notebook.notes"] = &Result{Feature: "notebook.notes", Actions: map[string]*ActionResult{
			"open-note": {Comparison: &Comparison{Content: b.impact.Content, Pairs: pairs}},
		}}
		if got, err := b.choose(Selection{All: true}); err != nil || strings.Join(got, " ") != want {
			t.Errorf("with %d pairs: %q, %v, want %q", len(pairs), got, err, want)
		}
	}
	delete(b.merged.board.Results, "notebook.notes")

	_, notes := b.merged.board.action("notebook.notes/open-note")
	notes.Data = "internal/notes/benchdata"
	if _, err := b.choose(Selection{All: true}); message(err) != "notebook.notes/open-note needs reference data from internal/notes/benchdata, which this version cannot make yet" {
		t.Errorf("reference data: %v", err)
	}
}

func TestUncommittedFiles(t *testing.T) {
	r := pullRequest(t, gateFiles(t), func(files map[string]string) { files["internal/notes/sync.go"] += "\n" })
	for name, c := range map[string]struct{ file, text, want string }{
		"nothing":            {"", "", ""},
		"a page":             {"docs/other.md", "# Other\n", ""},
		"a shipped file":     {"internal/notes/web/app.js", "2", "internal/notes/web/app.js"},
		"a new shipped file": {"internal/notes/web/more.js", "2", "internal/notes/web/more.js"},
		"a scenario":         {notesJS, "'use strict';\n", notesJS},
		"a shared helper":    {"scripts/lib/more.mjs", "'use strict';\n", "scripts/lib/more.mjs"},
		"a removed file":     {"internal/notes/sync.go", "", "internal/notes/sync.go"},
	} {
		r.git("reset", "-q", "--hard")
		r.git("clean", "-q", "-fd")
		if c.file != "" {
			writeFiles(t, r.root, map[string]string{c.file: c.text})
		}
		if name == "a removed file" {
			r.git("rm", "-q", "-f", c.file)
		}
		b, err := openBranch(r.root, "HEAD^1")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		head, err := Commit(r.root, "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		if got, err := uncommitted(head, b); err != nil || strings.Join(got, " ") != c.want {
			t.Errorf("%s: %q, %v; want %q", name, got, err, c.want)
		}
	}
}

// The scenarios of a test drive another build, so only this shows that the
// flags of the measured one work.
func TestBuildFlats(t *testing.T) {
	root := t.TempDir()
	for name, text := range map[string]string{
		"go.mod":            "module example.com/flats\n\ngo 1.27\n",
		"cmd/flats/main.go": "package main\n\nfunc main() {}\n",
	} {
		to := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	to := filepath.Join(root, "flats")
	if err := buildFlats(t.Context(), root, to); err != nil {
		t.Fatal(err)
	}
	info, err := buildinfo.ReadFile(to)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range info.Settings {
		got[s.Key] = s.Value
	}
	if got["-trimpath"] != "true" || got["CGO_ENABLED"] != "0" {
		t.Errorf("built with %v, want the flags of a release", got)
	}
	if err := os.WriteFile(filepath.Join(root, "cmd/flats/main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := buildFlats(t.Context(), root, to); err == nil || !strings.Contains(err.Error(), "main is undeclared") {
		t.Errorf("%v, want what the compiler says", err)
	}
}
