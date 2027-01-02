package scoreboard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Selection says what to measure.
type Selection struct {
	Base     string   // the branch or tag to compare with
	All      bool     // every scenario without a comparison for the same content
	Features []string // only these
}

// built is a build of Flats with the scenarios that belong to it.
type built struct{ flats, tree string }

// player runs a scenario against one host. Tests replace it.
type player interface {
	run(ctx context.Context) (map[string][]float64, error)
	slow(d time.Duration)
	close() error
}

// runner runs scenarios on this machine.
type runner struct {
	out     io.Writer
	machine *machine
	open    func(ctx context.Context, b built, scenario string, proxied bool) (player, error)

	clock          func() time.Time
	fivePairWindow time.Duration
	trialWindow    time.Duration
}

// comparer compares two builds.
type comparer struct {
	runner
	old, now built
	main     *Scoreboard // the rows of the old commit, or nil
	board    *Scoreboard
	content  string
	stamp    Reference // what the reference times of this call have in common
	source   func(*Feature) (string, error)
	save     func(*Result) error
}

// scenarios lists the measured actions, as "feature/action", by the scenario
// that measures them.
func scenarios(s *Scoreboard) map[string][]string {
	out := map[string][]string{}
	for _, f := range s.Features {
		for _, a := range f.Speed {
			if a.Scenario != "" && a.NotMeasured == "" {
				out[a.Scenario] = append(out[a.Scenario], f.ID+"/"+a.ID)
			}
		}
	}
	for _, names := range out {
		slices.Sort(names)
	}
	return out
}

// Measure compares the committed state of the branch at root with the point
// where it left the base, writes the results, and reports whether an action
// became slower.
func Measure(ctx context.Context, root string, s Selection, out io.Writer) (slower bool, err error) {
	m := thisMachine()
	if _, err := m.calm(); err != nil {
		return false, err
	}
	env, err := environment()
	if err != nil {
		return false, err
	}
	b, err := openBranch(root, s.Base)
	if err != nil {
		return false, err
	}
	head, err := Commit(root, "HEAD")
	if err != nil {
		return false, err
	}
	if files, err := uncommitted(head, b); err != nil {
		return false, err
	} else if len(files) > 0 {
		return false, fmt.Errorf("commit these files first, because a comparison belongs to a commit: %s", strings.Join(files, ", "))
	}
	chosen, err := b.choose(s)
	if err != nil {
		return false, err
	}
	if len(chosen) == 0 {
		fmt.Fprintln(out, "Nothing has to be measured.")
		return false, nil
	}
	reference, err := isReference(b.now, env)
	if err != nil {
		return false, err
	}

	dir, err := tempDir()
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	c := &comparer{
		runner: runner{out: out, machine: m, open: opener(dir, root)},
		main:   b.main, board: b.merged.board, content: b.impact.Content,
		source: b.merged.source,
		save:   func(r *Result) error { return saveResult(root, r) },
	}
	c.stamp.Environment = env
	if reference {
		c.stamp.Date = time.Now().UTC().Format(time.DateOnly)
		if c.stamp.BuiltOn, err = mergeBase(root, defaultBase, "HEAD"); err != nil {
			return false, err
		}
	} else {
		fmt.Fprintln(out, "This is not the reference machine, so the times do not become the ones in the tables.")
	}
	if c.old, err = buildTree(ctx, b.old, filepath.Join(dir, "old"), out); err != nil {
		return false, err
	}
	if c.now, err = buildTree(ctx, head, filepath.Join(dir, "new"), out); err != nil {
		return false, err
	}
	if err := m.waitUntilCalm(ctx); err != nil {
		return false, err
	}
	return c.compareAll(ctx, chosen)
}

// uncommitted lists the files whose change a comparison depends on and that
// differ between the commit and the work tree.
func uncommitted(head *Tree, b *branch) ([]string, error) {
	i, err := impact(head, b.now, b.main, b.merged)
	if err != nil {
		return nil, err
	}
	return i.counted, nil
}

// choose lists the scenarios to run.
func (b *branch) choose(s Selection) ([]string, error) {
	board := b.merged.board
	want := b.impact.Comparisons
	if s.All {
		want = slices.Concat(slices.Collect(maps.Values(scenarios(board)))...)
		want = slices.DeleteFunc(want, func(name string) bool {
			f, a := board.action(name)
			return board.Results[f.ID].comparedFor(a.ID, b.impact.Content, b.main.has(f.ID, a.ID))
		})
	}
	if len(s.Features) > 0 {
		want = nil
	}
	for _, id := range s.Features {
		f := board.feature(id)
		if f == nil {
			return nil, fmt.Errorf("no feature has the id %s", id)
		}
		before := len(want)
		for _, a := range f.Speed {
			if a.Scenario != "" && a.NotMeasured == "" {
				want = append(want, id+"/"+a.ID)
			}
		}
		if len(want) == before {
			return nil, fmt.Errorf("%s has no action that can be measured", id)
		}
	}
	var out []string
	for _, name := range want {
		_, a := board.action(name)
		if a.Data != "" {
			return nil, fmt.Errorf("%s needs reference data from %s, which this version cannot make yet", name, a.Data)
		}
		out = append(out, a.Scenario)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// buildTree writes a commit into dir and builds it.
func buildTree(ctx context.Context, t *Tree, dir string, out io.Writer) (built, error) {
	fmt.Fprintf(out, "Building the %s side.\n", filepath.Base(dir))
	b := built{flats: filepath.Join(dir, "flats"), tree: filepath.Join(dir, "tree")}
	for _, name := range t.files {
		data, err := t.Read(name)
		if err != nil {
			return b, err
		}
		to := filepath.Join(b.tree, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return b, err
		}
		if err := os.WriteFile(to, data, 0o644); err != nil {
			return b, err
		}
	}
	return b, buildFlats(ctx, b.tree, b.flats)
}

// buildFlats makes the binary of the source at root, as a release does.
func buildFlats(ctx context.Context, root, to string) error {
	cmd := exec.CommandContext(ctx, "go", "build", "-trimpath", "-buildvcs=false", "-o", to, "./cmd/flats")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build ./cmd/flats: %w\n%s", err, out)
	}
	return nil
}

// opener starts sides with directories of their own below dir. root holds this
// version of the driver.
func opener(dir, root string) func(context.Context, built, string, bool) (player, error) {
	count := 0
	return func(ctx context.Context, b built, scenario string, proxied bool) (player, error) {
		count++
		h, err := newHost(b.flats, filepath.Join(dir, fmt.Sprint(count)))
		if err != nil {
			return nil, err
		}
		s, err := openSide(ctx, h, root, filepath.Join(b.tree, filepath.FromSlash(scenario)), proxied)
		if err != nil {
			return nil, errors.Join(err, s.close(), os.RemoveAll(h.dir))
		}
		return s, nil
	}
}

func (c *comparer) compareAll(ctx context.Context, chosen []string) (slower bool, err error) {
	actions := scenarios(c.board)
	for i, scenario := range chosen {
		fmt.Fprintf(c.out, "\n%s (%d of %d)\n", scenario, i+1, len(chosen))
		s, err := c.compare(ctx, scenario, actions[scenario])
		if err != nil {
			return slower, fmt.Errorf("%s gives no result: %w", scenario, err)
		}
		slower = slower || s
	}
	return slower, nil
}

// compare measures the actions of one scenario and saves their times.
func (c *comparer) compare(ctx context.Context, scenario string, names []string) (slower bool, err error) {
	before, err := c.machine.calm()
	if err != nil {
		return false, err
	}
	now, _, err := c.warm(ctx, c.now, scenario, false)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, now.close()) }()
	old, oldScenario, err := c.openOld(ctx, scenario, names)
	if err != nil {
		return false, err
	}
	if old != nil {
		defer func() { err = errors.Join(err, old.close()) }()
	}

	pairs, samples := map[string][]Pair{}, map[string][][]float64{}
	for _, name := range names {
		f, a := c.board.action(name)
		if earlier := c.board.Results[f.ID].comparison(a.ID); earlier.isFor(c.content) {
			pairs[name] = slices.Clone(earlier.Pairs) // rule 38
			if old != nil && c.existed(name) {
				// They come from a call in which the old build failed.
				pairs[name] = slices.DeleteFunc(pairs[name], func(p Pair) bool { return p[0] == nil })
			}
		}
	}
	judged := func(name string) verdict {
		_, a := c.board.action(name)
		return judge(a.TargetMS, pairs[name])
	}
	isSlower := func(name string) bool { return judged(name).slower }
	for round := 0; round == 0 || round == 1 && slices.ContainsFunc(names, isSlower); round++ {
		for i := range pairsPerRound {
			if _, err := c.machine.calm(); err != nil {
				return false, err
			}
			was, is, err := takeTurns(ctx, i, old, now)
			if err != nil {
				return false, err
			}
			for _, name := range names {
				_, a := c.board.action(name)
				p, err := pairOf(a, was[name], is[name])
				if err != nil {
					return false, fmt.Errorf("%s: %w", name, err)
				}
				pairs[name] = append(pairs[name], p)
				if round == 0 { // the reference always has the same number of runs
					samples[name] = append(samples[name], rounded(is[name]))
				}
			}
		}
	}
	after, err := c.machine.calm() // or the last pair was disturbed
	if err != nil {
		return false, err
	}

	for _, name := range names {
		f, a := c.board.action(name)
		v := judged(name)
		slower = slower || v.slower
		fmt.Fprintf(c.out, "  %s: %s\n", name, describe(v, pairs[name], c.existed(name)))
		if err := c.keep(f, a, pairs[name], samples[name], oldScenario, [2]float64{before, after}); err != nil {
			return false, err
		}
	}
	return slower, nil
}

func describe(v verdict, pairs []Pair, existed bool) string {
	switch {
	case v.pairs == 0 && existed:
		return "the old build gave no times, although it has this action. Run this again; the gate does not pass without them unless a maintainer accepts it"
	case v.pairs == 0:
		var now []float64
		for _, p := range pairs {
			now = append(now, *p[1])
		}
		return "new action, " + precise(statistic("median", now))
	case v.slower:
		return "SLOWER: " + v.String()
	}
	return "not slower: " + v.String()
}

// warm opens a side and runs the scenario once. The times of that run do not
// count.
func (r *runner) warm(ctx context.Context, b built, scenario string, proxied bool) (player, map[string][]float64, error) {
	p, err := r.open(ctx, b, scenario, proxied)
	if err != nil {
		return nil, nil, err
	}
	times, err := p.run(ctx)
	if err != nil {
		return nil, nil, errors.Join(err, p.close())
	}
	return p, times, nil
}

// openOld opens the old build with the new scenario or, when it cannot run
// that, with its own (rule 39). It returns nil when neither works.
func (c *comparer) openOld(ctx context.Context, scenario string, names []string) (p player, oldScenario bool, err error) {
	p, _, err = c.warm(ctx, built{flats: c.old.flats, tree: c.now.tree}, scenario, false)
	if err == nil || ctx.Err() != nil {
		return p, false, err
	}
	fmt.Fprintf(c.out, "  The old build cannot run this scenario: %v\n", err)
	own := c.ownScenario(names)
	if own == "" {
		return nil, false, nil
	}
	p, _, err = c.warm(ctx, c.old, own, false)
	if err == nil || ctx.Err() != nil {
		return p, true, err
	}
	fmt.Fprintf(c.out, "  Nor can it run its own, %s: %v\n", own, err)
	return nil, false, nil
}

// existed reports whether the old rows have the action.
func (c *comparer) existed(name string) bool {
	feature, action, _ := strings.Cut(name, "/")
	return c.main.has(feature, action)
}

// ownScenario is the scenario that the old rows name for the first of the
// actions that has one.
func (c *comparer) ownScenario(names []string) string {
	for _, name := range names {
		if c.existed(name) {
			if _, a := c.main.action(name); a.Scenario != "" {
				return a.Scenario
			}
		}
	}
	return ""
}

// takeTurns runs both sides once. The one that goes first alternates.
func takeTurns(ctx context.Context, i int, old, now player) (was, is map[string][]float64, err error) {
	if old == nil {
		is, err = now.run(ctx)
		return nil, is, err
	}
	if i%2 == 0 {
		if was, err = old.run(ctx); err == nil {
			is, err = now.run(ctx)
		}
		return was, is, err
	}
	if is, err = now.run(ctx); err == nil {
		was, err = old.run(ctx)
	}
	return was, is, err
}

func pairOf(a *Action, was, is []float64) (Pair, error) {
	if len(is) == 0 {
		return Pair{}, errors.New("the scenario returned no times for it")
	}
	var old *float64
	if len(was) > 0 {
		old = new(runNumber(a.Statistic, was))
	}
	return newPair(old, runNumber(a.Statistic, is)), nil
}

func rounded(samples []float64) []float64 {
	out := make([]float64, len(samples))
	for i, s := range samples {
		out[i] = roundTo(s, 10)
	}
	return out
}

// keep saves the times of an action.
func (c *comparer) keep(f *Feature, a *Action, pairs []Pair, samples [][]float64, oldScenario bool, load [2]float64) error {
	env := c.stamp.Environment
	env.Load = [2]float64{roundTo(load[0], 10), roundTo(load[1], 10)}
	r := c.board.Results[f.ID]
	if r == nil {
		r = &Result{Feature: f.ID}
		c.board.Results[f.ID] = r
	}
	if r.Actions == nil {
		r.Actions = map[string]*ActionResult{}
	}
	if r.Actions[a.ID] == nil {
		r.Actions[a.ID] = &ActionResult{}
	}
	r.Actions[a.ID].Comparison = &Comparison{Content: c.content, Environment: env, OldScenario: oldScenario, Pairs: pairs}
	if c.stamp.BuiltOn != "" {
		source, err := c.source(f)
		if err != nil {
			return err
		}
		ref := c.stamp
		ref.Environment, ref.Source, ref.Samples = env, source, samples
		r.Actions[a.ID].Reference = &ref
	}
	return c.save(r)
}

func saveResult(root string, r *Result) error {
	b, err := r.encode()
	if err != nil {
		return err
	}
	name := filepath.Join(root, filepath.FromSlash(resultsDir), r.Feature+".json")
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	return os.WriteFile(name, b, 0o644)
}
