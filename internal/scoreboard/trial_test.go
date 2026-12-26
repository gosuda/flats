package scoreboard

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

// waiting is a side whose actions take some milliseconds by themselves and
// wait for the host some times.
type waiting struct {
	own    map[string]float64
	waits  map[string]float64
	hold   float64
	runs   int
	closed bool
}

func (w *waiting) run(context.Context) (map[string][]float64, error) {
	w.runs++
	out := map[string][]float64{}
	for name, own := range w.own {
		out[name] = []float64{own + w.waits[name]*w.hold}
	}
	return out, nil
}

func (w *waiting) slow(d time.Duration) { w.hold = float64(d) / float64(time.Millisecond) }

func (w *waiting) close() error { w.closed = true; return nil }

// inTurn opens the sides one after the other.
func inTurn(sides ...*waiting) func(context.Context, built, string, bool) (player, error) {
	return func(context.Context, built, string, bool) (player, error) {
		next := sides[0]
		sides = sides[1:]
		return next, nil
	}
}

func TestTrialJudgesEachActionByItself(t *testing.T) {
	targets := map[string]*Action{
		"notebook.notes/open": {ID: "open", Statistic: "median", TargetMS: 100},
		"notebook.notes/find": {ID: "find", Statistic: "median", TargetMS: 100},
		"notebook.notes/save": {ID: "save", Statistic: "median", TargetMS: 100, NotMeasured: "Its trial failed."},
		"notebook.notes/left": {ID: "left", Statistic: "median", TargetMS: 100, NotMeasured: "The scenario leaves it out."},
	}
	var sides []*waiting
	r := &runner{out: io.Discard, machine: calmMachine(), open: func(_ context.Context, _ built, _ string, proxied bool) (player, error) {
		if !proxied {
			return nil, fmt.Errorf("a side of a trial needs its proxy")
		}
		w := &waiting{
			own:   map[string]float64{"notebook.notes/open": 40, "notebook.notes/find": 4, "notebook.notes/save": 10},
			waits: map[string]float64{"notebook.notes/open": 4, "notebook.notes/find": 1},
		}
		sides = append(sides, w)
		return w, nil
	}}
	record, err := r.trial(t.Context(), built{}, openScenario, targets)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]trialTimes{
		// A quarter of 40 ms, reached by four waits.
		"notebook.notes/open": {Intended: 10, Delay: 2.5},
		// 2.5 times 2 ms, which is more than a quarter of 4 ms.
		"notebook.notes/find": {Intended: 5, Delay: 5},
		// It never waits for the host.
		"notebook.notes/save": {Intended: 5, Problems: []string{"a delay of 10.00 ms does not slow it"}},
	} {
		got := record.Actions[name]
		if got.Intended != want.Intended || got.Delay != want.Delay || strings.Join(got.Problems, "\n") != strings.Join(want.Problems, "\n") {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
		if len(got.Same) != samePairs || len(got.Slowed) != slowedPairs && want.Delay > 0 {
			t.Errorf("%s: %d and %d pairs", name, len(got.Same), len(got.Slowed))
		}
	}
	if len(record.Actions) != 3 {
		t.Errorf("%d actions, want the three that the scenario times", len(record.Actions))
	}
	if record.Environment.Load != [2]float64{1, 1} {
		t.Errorf("load %v before and after", record.Environment.Load)
	}
	if len(sides) != 2 || !sides[0].closed || !sides[1].closed || sides[0].hold != 0 || sides[1].hold != 0 {
		t.Errorf("the sides at the end: %+v", sides)
	}
	if want := 1 + samePairs + 3*probePairs + 2*slowedPairs; sides[0].runs != want || sides[1].runs != want {
		t.Errorf("%d and %d runs, want %d", sides[0].runs, sides[1].runs, want)
	}
}

func TestTrialWithoutAnAction(t *testing.T) {
	first, second := &waiting{}, &waiting{}
	r := &runner{out: io.Discard, machine: calmMachine(), open: inTurn(first, second)}
	_, err := r.trial(t.Context(), built{}, openScenario, map[string]*Action{"notebook.notes/left": {Statistic: "median", TargetMS: 100, NotMeasured: "The scenario leaves it out."}})
	if message(err) != "the scenario returned no times for any action" {
		t.Error(err)
	}
	if first.runs != 1 || second.runs != 1 || !first.closed || !second.closed {
		t.Errorf("%+v and %+v, want one run of each and both closed", first, second)
	}
}

func TestTrialStopsOnABusyMachine(t *testing.T) {
	const name = "notebook.notes/open"
	targets := map[string]*Action{name: {Statistic: "median", TargetMS: 100}}
	// One reading at the start, one before each pair and one at the end.
	const atEnd = 1 + samePairs + probePairs + slowedPairs
	for state, then := range map[string]reading{"busy": {load: 9}, "on battery": {load: 1, battery: true}, "set aside": {load: 1, aside: true}} {
		for calm, runs := range map[int]int{0: 0, 1: 1, atEnd: atEnd} {
			side := func() *waiting {
				return &waiting{own: map[string]float64{name: 40}, waits: map[string]float64{name: 1}}
			}
			first, second := side(), side()
			machine := pretend(nil, append(slices.Repeat([]reading{{load: 1}}, calm), then)...)
			r := &runner{out: io.Discard, machine: machine, open: inTurn(first, second)}
			record, err := r.trial(t.Context(), built{}, openScenario, targets)
			if record != nil || !strings.HasPrefix(message(err), "nothing is measured: ") {
				t.Errorf("%s after %d calm readings: %+v, %v", state, calm, record, err)
			}
			opened := runs > 0
			if first.runs != runs || second.runs != runs || first.closed != opened || second.closed != opened {
				t.Errorf("%s after %d calm readings: %+v and %+v, want %d runs", state, calm, first, second, runs)
			}
		}
	}
}
