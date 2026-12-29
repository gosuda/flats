package scoreboard

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

// waiting is a side whose actions take some milliseconds by themselves and
// wait for the host some times.
type waiting struct {
	own       map[string]float64
	waits     map[string]float64
	hold      float64
	runs      int
	closed    bool
	deadlines []time.Time
	clock     *time.Time
	advance   time.Duration
}

func (w *waiting) run(ctx context.Context) (map[string][]float64, error) {
	if deadline, ok := ctx.Deadline(); ok {
		w.deadlines = append(w.deadlines, deadline)
	}
	if w.clock != nil {
		*w.clock = w.clock.Add(w.advance)
	}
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
func inTurn(sides ...player) func(context.Context, built, string, bool) (player, error) {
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
		// A quarter of 40 ms, reached exactly by the evidence-based first candidate.
		"notebook.notes/open": {Intended: 10, Delay: 2.5},
		// 2.5 times 2 ms, which is more than a quarter of 4 ms.
		"notebook.notes/find": {Intended: 5, Delay: 5},
		// It never waits for the host, so calibration is impossible and the probe delay is the fallback.
		"notebook.notes/save": {Intended: 5, Delay: 10},
	} {
		got := record.Actions[name]
		if got.Intended != want.Intended || got.Delay != want.Delay {
			t.Errorf("%s: intended %v and delay %v, want %+v", name, got.Intended, got.Delay, want)
		}
		if len(got.Same) != samePairs || len(got.Slowed) != slowedPairs {
			t.Errorf("%s: %d and %d pairs", name, len(got.Same), len(got.Slowed))
		}
		if len(got.SlowedPairWalls) != slowedPairs {
			t.Errorf("%s: %d final wall records", name, len(got.SlowedPairWalls))
		}
	}
	for _, name := range []string{"notebook.notes/open", "notebook.notes/find"} {
		got := record.Actions[name]
		if len(got.Calibration) != 1 || !got.Calibration[0].Converged {
			t.Errorf("%s: calibration %+v, want one converged round", name, got.Calibration)
		}
		if len(got.Problems) != 0 {
			t.Errorf("%s: problems %v", name, got.Problems)
		}
	}
	save := record.Actions["notebook.notes/save"]
	if save.Probe == nil || save.Probe.EffectMS != 0 || len(save.Calibration) != 0 {
		t.Errorf("save probe %+v and calibration %+v, want a non-positive probe without calibration", save.Probe, save.Calibration)
	}
	if len(save.Problems) == 0 {
		t.Error("save has no problems, want the failed final sequence reported")
	}
	if len(record.Actions) != 3 {
		t.Errorf("%d actions, want the three that the scenario times", len(record.Actions))
	}
	if strings.Join(record.ActionOrder, ",") != "notebook.notes/find,notebook.notes/open,notebook.notes/save" {
		t.Errorf("action order %v", record.ActionOrder)
	}
	if len(record.PairWalls) != 65 || len(record.SamePairWalls) != samePairs {
		t.Errorf("%d global and %d same wall records", len(record.PairWalls), len(record.SamePairWalls))
	}
	for i, wall := range record.PairWalls {
		if wall.Sequence != i || wall.EndMS < wall.StartMS || wall.WallMS != wall.EndMS-wall.StartMS {
			t.Errorf("wall %d: %+v", i, wall)
		}
		if i >= pairsPerRound && wall.EndMS-record.PairWalls[i-pairsPerRound].StartMS > 60_000 {
			t.Errorf("pairs %d through %d cross the comparison wall-time limit", i-pairsPerRound, i)
		}
	}
	if record.Environment.Load != [2]float64{1, 1} {
		t.Errorf("load %v before and after", record.Environment.Load)
	}
	if len(sides) != 2 || !sides[0].closed || !sides[1].closed || sides[0].hold != 0 || sides[1].hold != 0 {
		t.Errorf("the sides at the end: %+v", sides)
	}
	if want := 1 + samePairs + 2*(probePairs+probePairs+slowedPairs) + probePairs + slowedPairs; sides[0].runs != want || sides[1].runs != want {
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

// responding is a side whose measured slowdown is a synthetic function of the
// proxy delay. It makes calibration outcomes deterministic without wall-clock
// sleeps.
type responding struct {
	base   float64
	effect func(float64) float64
	hold   float64
	runs   int
}

func (s *responding) run(context.Context) (map[string][]float64, error) {
	s.runs++
	return map[string][]float64{"notebook.notes/open": {s.base + s.effect(s.hold)}}, nil
}

func (s *responding) slow(d time.Duration) { s.hold = float64(d) / float64(time.Millisecond) }

func (s *responding) close() error { return nil }

func respond(effect func(float64) float64) func(context.Context, built, string, bool) (player, error) {
	return func(_ context.Context, _ built, _ string, proxied bool) (player, error) {
		if !proxied {
			return nil, fmt.Errorf("a side of a trial needs its proxy")
		}
		return &responding{base: 40, effect: effect}, nil
	}
}

func trialOf(t *testing.T, effect func(float64) float64) *trialRecord {
	t.Helper()
	r := &runner{out: io.Discard, machine: calmMachine(), open: respond(effect)}
	record, err := r.trial(t.Context(), built{}, openScenario, map[string]*Action{"notebook.notes/open": {Statistic: "median", TargetMS: 100}})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func openTimes(record *trialRecord) *trialTimes { return record.Actions["notebook.notes/open"] }

func closeTo(got, want float64) bool { return math.Abs(got-want) < 1e-6 }

func TestTrialDoublesANonPositiveCalibrationEffect(t *testing.T) {
	effect := func(delay float64) float64 {
		switch {
		case closeTo(delay, 40):
			return 80
		case closeTo(delay, 5):
			return 0
		default:
			return delay
		}
	}
	times := openTimes(trialOf(t, effect))
	if len(times.Calibration) != 2 {
		t.Fatalf("calibration %+v, want two rounds", times.Calibration)
	}
	first := times.Calibration[0]
	if first.EffectMS != 0 || !closeTo(first.NextDelayMS, 10) {
		t.Errorf("first calibration %+v, want a non-positive effect doubled to 10 ms", first)
	}
	if !times.Calibration[1].Converged || !closeTo(times.Delay, 10) {
		t.Errorf("second calibration %+v and final delay %v", times.Calibration[1], times.Delay)
	}
}

func TestTrialCorrectsOvershootAndUndershoot(t *testing.T) {
	t.Run("overshoot", func(t *testing.T) {
		effect := func(delay float64) float64 {
			switch {
			case closeTo(delay, 40):
				return 80
			case closeTo(delay, 5):
				return 20
			case closeTo(delay, 5*math.Sqrt(0.5)):
				return 10
			default:
				return delay
			}
		}
		times := openTimes(trialOf(t, effect))
		if len(times.Calibration) != 2 || !closeTo(times.Calibration[0].NextDelayMS, 5*math.Sqrt(0.5)) {
			t.Errorf("calibration %+v, want the overshoot corrected downward", times.Calibration)
		}
	})
	t.Run("undershoot", func(t *testing.T) {
		effect := func(delay float64) float64 {
			switch {
			case closeTo(delay, 40):
				return 40
			case closeTo(delay, 10):
				return 5
			case closeTo(delay, 10*math.Sqrt2):
				return 10
			default:
				return delay
			}
		}
		times := openTimes(trialOf(t, effect))
		if len(times.Calibration) != 2 || !closeTo(times.Calibration[0].NextDelayMS, 10*math.Sqrt2) {
			t.Errorf("calibration %+v, want the undershoot corrected upward", times.Calibration)
		}
	})
}

func TestTrialStopsCalibrationAfterThreeMisses(t *testing.T) {
	times := openTimes(trialOf(t, func(delay float64) float64 {
		if delay == 0 {
			return 0
		}
		return 100
	}))
	if len(times.Calibration) != calibrationRounds {
		t.Fatalf("%d calibration rounds, want %d", len(times.Calibration), calibrationRounds)
	}
	for _, round := range times.Calibration {
		if round.Converged {
			t.Errorf("round %+v converged with a constant 100 ms effect", round)
		}
	}
	if len(times.Slowed) != slowedPairs {
		t.Errorf("%d final pairs, want exactly %d", len(times.Slowed), slowedPairs)
	}
}

func TestTrialUsesTheCapAsTheFinalCandidate(t *testing.T) {
	times := openTimes(trialOf(t, func(delay float64) float64 {
		if closeTo(delay, 40) {
			return 0.1
		}
		return delay / 50
	}))
	if times.Probe == nil || !times.Probe.Capped || len(times.Calibration) != 0 || times.Delay != delayCapMS {
		t.Errorf("probe %+v, calibration %+v and delay %v, want a capped final candidate", times.Probe, times.Calibration, times.Delay)
	}
}

func TestCalibrationCandidateBounds(t *testing.T) {
	for name, test := range map[string]struct {
		candidate, current, want float64
		capped                   bool
	}{
		"lower":                     {1, 20, 10, false},
		"upper":                     {100, 20, 40, false},
		"floor":                     {0, 0.1, 0.1, false},
		"relative bound before cap": {600, 20, 40, false},
		"cap":                       {600, 300, delayCapMS, true},
		"cap at edge":               {40, 20, 40, false},
	} {
		t.Run(name, func(t *testing.T) {
			got, capped := clampDelay(test.candidate, test.current)
			if got != test.want || capped != test.capped {
				t.Errorf("clampDelay(%v, %v) = %v, %v; want %v, %v", test.candidate, test.current, got, capped, test.want, test.capped)
			}
		})
	}
	if got, capped := clampFirstDelay(600); got != delayCapMS || !capped {
		t.Errorf("first 600 ms candidate = %v, %v", got, capped)
	}
	if got, capped := clampFirstDelay(0); got != 0.1 || capped {
		t.Errorf("first zero candidate = %v, %v", got, capped)
	}
}

func TestTrialRecordJSONRoundTrip(t *testing.T) {
	wall := pairWall{Sequence: 2, Segment: "calibration", Action: "notebook.notes/open", Round: 1, StartMS: 10, EndMS: 15, WallMS: 5}
	record := trialRecord{
		Scenario:      openScenario,
		Seconds:       1.5,
		ActionOrder:   []string{"notebook.notes/open"},
		PairWalls:     []pairWall{wall},
		SamePairWalls: []pairWall{{Sequence: 0, Segment: "same", StartMS: 1, EndMS: 2, WallMS: 1}},
		Actions: map[string]*trialTimes{"notebook.notes/open": {
			Same:            []Pair{{ptr(float64(40)), ptr(float64(41))}},
			Slowed:          []Pair{{ptr(float64(40)), ptr(float64(50))}},
			Intended:        10,
			Delay:           5,
			Probe:           &probeMeasurement{DelayMS: 40, EffectMS: 80, PairsMS: []Pair{{ptr(float64(40)), ptr(float64(120))}}, PairWallsMS: []pairWall{wall}, NextDelayMS: 5},
			Calibration:     []calibrationMeasurement{{Round: 1, DelayMS: 5, EffectMS: 10, PairsMS: []Pair{{ptr(float64(40)), ptr(float64(50))}}, PairWallsMS: []pairWall{wall}, NextDelayMS: 5, Converged: true}},
			SlowedPairWalls: []pairWall{wall},
			Problems:        []string{"kept"},
		}},
	}
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	var decoded trialRecord
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.PairWalls) != 1 || decoded.PairWalls[0] != wall {
		t.Errorf("global walls %+v, want %+v", decoded.PairWalls, wall)
	}
	got := decoded.Actions["notebook.notes/open"]
	if got.Probe == nil || len(got.Calibration) != 1 || len(got.SlowedPairWalls) != 1 || got.SlowedPairWalls[0] != wall || len(got.Slowed) != 1 || len(got.Probe.PairsMS) != 1 {
		t.Errorf("decoded action %+v", got)
	}
}

func ptr[T any](v T) *T { return &v }

func TestTrialSharesOneDeadlineAcrossBothSides(t *testing.T) {
	const name = "notebook.notes/open"
	first := &waiting{own: map[string]float64{name: 40}, waits: map[string]float64{name: 1}}
	second := &waiting{own: map[string]float64{name: 40}, waits: map[string]float64{name: 1}}
	r := &runner{out: io.Discard, machine: calmMachine(), open: inTurn(first, second)}
	if _, err := r.trial(t.Context(), built{}, openScenario, map[string]*Action{name: {Statistic: "median", TargetMS: 100}}); err != nil {
		t.Fatal(err)
	}
	if len(first.deadlines) != len(second.deadlines) || len(first.deadlines) == 0 {
		t.Fatalf("%d and %d deadlines", len(first.deadlines), len(second.deadlines))
	}
	for i := range first.deadlines {
		if !first.deadlines[i].Equal(second.deadlines[i]) {
			t.Errorf("pair %d deadlines %s and %s", i, first.deadlines[i], second.deadlines[i])
		}
	}
}

func TestTrialRollsTheFivePairWindow(t *testing.T) {
	const name = "notebook.notes/open"
	now := time.Now()
	makeSide := func() *waiting {
		return &waiting{own: map[string]float64{name: 40}, waits: map[string]float64{name: 1}, clock: &now, advance: 10 * time.Millisecond}
	}
	first, second := makeSide(), makeSide()
	r := &runner{out: io.Discard, machine: calmMachine(), open: inTurn(first, second), clock: func() time.Time { return now }, fivePairWindow: 100 * time.Millisecond, trialWindow: time.Hour}
	if _, err := r.trial(t.Context(), built{}, openScenario, map[string]*Action{name: {Statistic: "median", TargetMS: 100}}); err != nil {
		t.Fatal(err)
	}
}

func TestTrialRule43StopsPrintTheRowReadyReason(t *testing.T) {
	for budget, window := range map[string]time.Duration{"five-pair": -time.Second} {
		var out strings.Builder
		first, second := &waiting{}, &waiting{}
		r := &runner{out: &out, machine: calmMachine(), open: inTurn(first, second), fivePairWindow: window, trialWindow: time.Hour}
		_, err := r.trial(t.Context(), built{}, openScenario, map[string]*Action{"notebook.notes/open": {Statistic: "median", TargetMS: 100}})
		if message(err) != "the five-pair comparison wall time was exhausted" {
			t.Errorf("%s: %v", budget, err)
		}
		if !strings.Contains(out.String(), "A reliable measurement needs longer than the five-pair comparison wall time.\n") {
			t.Errorf("%s output %q", budget, out.String())
		}
	}
	var out strings.Builder
	first, second := &waiting{}, &waiting{}
	r := &runner{out: &out, machine: calmMachine(), open: inTurn(first, second), fivePairWindow: time.Hour, trialWindow: -time.Second}
	_, err := r.trial(t.Context(), built{}, openScenario, map[string]*Action{"notebook.notes/open": {Statistic: "median", TargetMS: 100}})
	if message(err) != "the trial wall time was exhausted" || !strings.Contains(out.String(), "A reliable measurement needs longer than the trial wall time.\n") {
		t.Errorf("trial-wall stop: %v, output %q", err, out.String())
	}
}

// blockingAfterWarmup waits for the pair context after its warmup run.
type blockingAfterWarmup struct {
	runs int
}

func (b *blockingAfterWarmup) run(ctx context.Context) (map[string][]float64, error) {
	b.runs++
	if b.runs == 1 {
		return map[string][]float64{"notebook.notes/open": {40}}, nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func (b *blockingAfterWarmup) slow(time.Duration) {}
func (b *blockingAfterWarmup) close() error       { return nil }

func TestTrialStopsWhenThePairContextExpires(t *testing.T) {
	var out strings.Builder
	first, second := &blockingAfterWarmup{}, &blockingAfterWarmup{}
	r := &runner{out: &out, machine: calmMachine(), open: inTurn(first, second), fivePairWindow: 20 * time.Millisecond, trialWindow: time.Hour}
	_, err := r.trial(t.Context(), built{}, openScenario, map[string]*Action{"notebook.notes/open": {Statistic: "median", TargetMS: 100}})
	if message(err) != "the five-pair comparison wall time was exhausted" {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "A reliable measurement needs longer than the five-pair comparison wall time.\n") {
		t.Errorf("output %q", out.String())
	}
}

func TestTrialStopsAfterAMeasuredPairOverrunsTheWindow(t *testing.T) {
	const name = "notebook.notes/open"
	now := time.Now()
	makeSide := func() *waiting {
		return &waiting{own: map[string]float64{name: 40}, waits: map[string]float64{name: 1}, clock: &now, advance: 10 * time.Millisecond}
	}
	first, second := makeSide(), makeSide()
	var out strings.Builder
	r := &runner{out: &out, machine: calmMachine(), open: inTurn(first, second), clock: func() time.Time { return now }, fivePairWindow: 50 * time.Millisecond, trialWindow: time.Hour}
	_, err := r.trial(t.Context(), built{}, openScenario, map[string]*Action{name: {Statistic: "median", TargetMS: 100}})
	if message(err) != "the five-pair comparison wall time was exhausted" {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "A reliable measurement needs longer than the five-pair comparison wall time.\n") {
		t.Errorf("output %q", out.String())
	}
}
