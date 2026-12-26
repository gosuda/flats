package scoreboard

import (
	"context"
	"fmt"
	"io"
	"math"
	"strings"
	"testing"
	"time"
)

// waiting is a side whose actions take some milliseconds by themselves and
// wait for the host some times. Each wait hides some milliseconds of a delay.
type waiting struct {
	own    map[string]float64
	waits  map[string]float64
	hides  float64
	hold   float64
	runs   int
	closed bool
}

func (w *waiting) run(context.Context) (map[string][]float64, error) {
	w.runs++
	out := map[string][]float64{}
	for name, own := range w.own {
		out[name] = []float64{own + w.waits[name]*max(0, w.hold-w.hides)}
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
	if len(sides) != 2 || !sides[0].closed || !sides[1].closed || sides[0].hold != 0 || sides[1].hold != 0 {
		t.Errorf("the sides at the end: %+v", sides)
	}
	if want := 1 + samePairs + 3*probePairs + 2*slowedPairs; sides[0].runs != want || sides[1].runs != want {
		t.Errorf("%d and %d runs, want %d", sides[0].runs, sides[1].runs, want)
	}
}

func TestTrialCorrectsItsDelay(t *testing.T) {
	side := func() *waiting {
		return &waiting{own: map[string]float64{"site.static/upload": 36}, waits: map[string]float64{"site.static/upload": 2}, hides: 2}
	}
	first, second := side(), side()
	r := &runner{out: io.Discard, machine: calmMachine(), open: inTurn(first, second)}
	record, err := r.trial(t.Context(), built{}, openScenario, map[string]*Action{"site.static/upload": {Statistic: "median", TargetMS: 200}})
	if err != nil {
		t.Fatal(err)
	}
	times := record.Actions["site.static/upload"]
	reached := *times.Slowed[0][1] - *times.Slowed[0][0]
	if len(times.Problems) > 0 || math.Abs(reached-times.Intended) > 0.05*times.Intended {
		t.Errorf("became %.2f ms slower with a delay of %.2f ms, want %.2f ms: %q", reached, times.Delay, times.Intended, times.Problems)
	}
	if want := 1 + samePairs + probePairs + 2*slowedPairs; len(times.Slowed) != slowedPairs || second.runs != want {
		t.Errorf("%d slowed pairs and %d runs, want %d and %d", len(times.Slowed), second.runs, slowedPairs, want)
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
	own := map[string]float64{"notebook.notes/open": 40}
	first, second := &waiting{own: own}, &waiting{own: own}
	r := &runner{out: io.Discard, machine: pretend(nil, reading{load: 1}, reading{load: 9}), open: inTurn(first, second)}
	_, err := r.trial(t.Context(), built{}, openScenario, map[string]*Action{"notebook.notes/open": {Statistic: "median", TargetMS: 100}})
	if err == nil || !strings.Contains(err.Error(), "above 7") || !first.closed || !second.closed {
		t.Errorf("%v, closed = %v and %v", err, first.closed, second.closed)
	}
}
