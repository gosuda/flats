package scoreboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const (
	probePairs         = 3
	calibrationRounds  = 3
	delayCapMS         = 500
	calibrationBand    = 0.1
	fivePairComparison = "five-pair comparison wall time"
	wholeTrial         = "trial wall time"
)

// pairWall records the wall-clock boundaries of one pair in the order it ran.
type pairWall struct {
	Sequence int     `json:"sequence"`
	Segment  string  `json:"segment"`
	Action   string  `json:"action"`
	Round    int     `json:"round"`
	StartMS  float64 `json:"start_ms"`
	EndMS    float64 `json:"end_ms"`
	WallMS   float64 `json:"wall_ms"`

	start time.Time
	end   time.Time
}

// probeMeasurement is the evidence of the first delay measurement.
type probeMeasurement struct {
	DelayMS     float64    `json:"delay_ms"`
	EffectMS    float64    `json:"effect_ms"`
	PairsMS     []Pair     `json:"pairs_ms"`
	PairWallsMS []pairWall `json:"pair_walls_ms"`
	NextDelayMS float64    `json:"next_delay_ms"`
	Capped      bool       `json:"capped"`
}

// calibrationMeasurement is the evidence of one calibration round.
type calibrationMeasurement struct {
	Round       int        `json:"round"`
	DelayMS     float64    `json:"delay_ms"`
	EffectMS    float64    `json:"effect_ms"`
	PairsMS     []Pair     `json:"pairs_ms"`
	PairWallsMS []pairWall `json:"pair_walls_ms"`
	NextDelayMS float64    `json:"next_delay_ms"`
	Converged   bool       `json:"converged"`
	Capped      bool       `json:"capped"`
}

// trialTimes are the raw times of one action in a trial, in milliseconds.
type trialTimes struct {
	Same            []Pair                   `json:"same_ms"`
	Slowed          []Pair                   `json:"slowed_ms"`
	Intended        float64                  `json:"intended_ms"` // how much slower the slowed side has to be
	Delay           float64                  `json:"delay_ms"`    // what the proxy held each answer for
	Probe           *probeMeasurement        `json:"probe_ms,omitempty"`
	Calibration     []calibrationMeasurement `json:"calibration_ms"`
	SlowedPairWalls []pairWall               `json:"slowed_pair_walls_ms"`
	Problems        []string                 `json:"problems"`
}

// trialRecord is what a trial leaves for the report of the task.
type trialRecord struct {
	Scenario      string                 `json:"scenario"`
	Environment   Environment            `json:"environment"`
	Seconds       float64                `json:"seconds"`
	ActionOrder   []string               `json:"action_order"`
	PairWalls     []pairWall             `json:"pair_walls_ms"`
	SamePairWalls []pairWall             `json:"same_pair_walls_ms"`
	Actions       map[string]*trialTimes `json:"actions"`
}

// Trial runs the trial of rule 42 for a scenario of the work tree and reports
// whether every action passes. It writes the raw times to raw, if there is one.
func Trial(ctx context.Context, root, scenario string, out, raw io.Writer) (passes bool, err error) {
	t, err := WorkTree(root)
	if err != nil {
		return false, err
	}
	board, unreadable, err := load(t)
	if err != nil {
		return false, err
	}
	if len(unreadable) > 0 {
		return false, fmt.Errorf("the rows cannot be read: %s", unreadable[0])
	}
	targets := map[string]*Action{}
	for _, f := range board.Features {
		for i, a := range f.Speed {
			if a.Scenario == scenario && a.Data == "" {
				targets[f.ID+"/"+a.ID] = &f.Speed[i]
			}
		}
	}
	if len(targets) == 0 {
		return false, fmt.Errorf("no row names %s as the scenario of an action without reference data", scenario)
	}
	m := thisMachine()
	if _, err := m.calm(); err != nil {
		return false, err
	}
	env, err := environment()
	if err != nil {
		return false, err
	}

	dir, err := tempDir()
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	fmt.Fprintln(out, "Building the work tree.")
	b := built{flats: filepath.Join(dir, "flats"), tree: root}
	if err := buildFlats(ctx, root, b.flats); err != nil {
		return false, err
	}
	if err := m.waitUntilCalm(ctx); err != nil {
		return false, err
	}
	r := &runner{out: out, machine: m, open: opener(dir, root)}
	record, err := r.trial(ctx, b, scenario, targets)
	if err != nil {
		return false, fmt.Errorf("%s gives no result: %w", scenario, err)
	}
	env.Load = record.Environment.Load
	record.Environment = env
	if raw != nil {
		b, err := json.Marshal(record)
		if err != nil {
			return false, err
		}
		if _, err := raw.Write(append(b, '\n')); err != nil {
			return false, err
		}
	}
	passes = true
	for _, name := range slices.Sorted(maps.Keys(record.Actions)) {
		times := record.Actions[name]
		if len(times.Problems) == 0 {
			fmt.Fprintf(out, "PASS  %s: the slowed side: %s\n", name, judge(targets[name].TargetMS, times.Slowed))
			continue
		}
		passes = false
		fmt.Fprintf(out, "FAIL  %s\n", name)
		for _, p := range times.Problems {
			fmt.Fprintf(out, "      %s\n", p)
		}
	}
	return passes, nil
}

func (r *runner) timeNow() time.Time {
	if r.clock != nil {
		return r.clock()
	}
	return time.Now()
}

func (r *runner) rule43Windows() (fivePairs, trial time.Duration) {
	fivePairs, trial = time.Minute, 10*time.Minute
	if r.fivePairWindow != 0 {
		fivePairs = r.fivePairWindow
	}
	if r.trialWindow != 0 {
		trial = r.trialWindow
	}
	return fivePairs, trial
}

func wallMilliseconds(start, end time.Time) float64 {
	return float64(end.Sub(start)) / float64(time.Millisecond)
}

// rule43Stop records the row-ready reason and returns the error that ends the
// scenario.
func (r *runner) rule43Stop(budget string) error {
	fmt.Fprintf(r.out, "A reliable measurement needs longer than the %s.\n", budget)
	return fmt.Errorf("the %s was exhausted", budget)
}

// trial runs the pairs of a trial. Both sides run the same build behind a
// proxy, and the proxy of the second one holds the answers.
func (r *runner) trial(ctx context.Context, b built, scenario string, targets map[string]*Action) (_ *trialRecord, err error) {
	start := r.timeNow()
	before, err := r.machine.calm()
	if err != nil {
		return nil, err
	}
	first, returned, err := r.warm(ctx, b, scenario, true)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, first.close()) }()
	second, _, err := r.warm(ctx, b, scenario, true)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, second.close()) }()

	record := &trialRecord{Scenario: scenario, Actions: map[string]*trialTimes{}}
	turn := 0

	// runPair runs one pair in the global rule-43 sequence. One context is
	// derived before the pair and governs both of its sides.
	runPair := func(segment, action string, round int) (was, is map[string][]float64, wall pairWall, err error) {
		sequence := len(record.PairWalls)
		pairStart := r.timeNow()
		fiveWindow, trialWindow := r.rule43Windows()
		reference := pairStart
		if sequence > 0 {
			reference = record.PairWalls[max(0, sequence-(pairsPerRound-1))].start
		}
		fiveDeadline := reference.Add(fiveWindow)
		trialDeadline := start.Add(trialWindow)
		deadline, budget := fiveDeadline, fivePairComparison
		if !trialDeadline.After(fiveDeadline) {
			deadline, budget = trialDeadline, wholeTrial
		}
		if now := r.timeNow(); !deadline.After(now) {
			return nil, nil, wall, r.rule43Stop(budget)
		}
		pairCtx, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		if _, err := r.machine.calm(); err != nil {
			return nil, nil, wall, err
		}
		if now := r.timeNow(); !deadline.After(now) || pairCtx.Err() != nil && ctx.Err() == nil {
			return nil, nil, wall, r.rule43Stop(budget)
		}
		was, is, err = takeTurns(pairCtx, turn, first, second)
		end := r.timeNow()
		wall = pairWall{
			Sequence: sequence,
			Segment:  segment,
			Action:   action,
			Round:    round,
			StartMS:  wallMilliseconds(start, pairStart),
			EndMS:    wallMilliseconds(start, end),
			start:    pairStart,
			end:      end,
		}
		wall.WallMS = wall.EndMS - wall.StartMS
		if err != nil {
			if pairCtx.Err() != nil && ctx.Err() == nil {
				return nil, nil, wall, r.rule43Stop(budget)
			}
			return nil, nil, wall, err
		}
		record.PairWalls = append(record.PairWalls, wall)
		if end.Sub(reference) > fiveWindow {
			return nil, nil, wall, r.rule43Stop(fivePairComparison)
		}
		if end.Sub(start) > trialWindow {
			return nil, nil, wall, r.rule43Stop(wholeTrial)
		}
		turn++
		return was, is, wall, nil
	}

	// play runs n pairs and hands on the times of each.
	play := func(n int, segment, action string, round int, each func(was, is map[string][]float64, wall pairWall) error) error {
		for range n {
			was, is, wall, err := runPair(segment, action, round)
			if err != nil {
				return err
			}
			if err := each(was, is, wall); err != nil {
				return err
			}
		}
		return nil
	}
	// pairs runs n pairs for one action.
	pairs := func(n int, segment, name string, round int) ([]Pair, []pairWall, error) {
		var out []Pair
		var walls []pairWall
		err := play(n, segment, name, round, func(was, is map[string][]float64, wall pairWall) error {
			p, err := pairOf(targets[name], was[name], is[name])
			out = append(out, p)
			walls = append(walls, wall)
			return err
		})
		return out, walls, err
	}

	names := slices.DeleteFunc(slices.Sorted(maps.Keys(targets)), func(name string) bool {
		return targets[name].NotMeasured != "" && len(returned[name]) == 0 // the scenario left it out
	})
	if len(names) == 0 {
		return nil, errors.New("the scenario returned no times for any action")
	}
	record.ActionOrder = append(record.ActionOrder, names...)
	for _, name := range names {
		record.Actions[name] = &trialTimes{Calibration: []calibrationMeasurement{}}
	}
	err = play(samePairs, "same", "", 0, func(was, is map[string][]float64, wall pairWall) error {
		record.SamePairWalls = append(record.SamePairWalls, wall)
		for _, name := range names {
			p, err := pairOf(targets[name], was[name], is[name])
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			record.Actions[name].Same = append(record.Actions[name].Same, p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	measure := func(delay float64, segment, name string, round int) ([]Pair, []pairWall, error) {
		second.slow(duration(delay))
		defer second.slow(0)
		return pairs(probePairs, segment, name, round)
	}

	for _, name := range names {
		target, times := targets[name].TargetMS, record.Actions[name]
		var undisturbed []float64
		for _, p := range times.Same {
			undisturbed = append(undisturbed, *p[0], *p[1])
		}
		usual := statistic("median", undisturbed)
		times.Intended = intendedDelay(target, usual)
		uncappedProbe := max(times.Intended, usual)
		probeDelay := min(uncappedProbe, delayCapMS)
		probed, probeWalls, err := measure(probeDelay, "probe", name, 0)
		if err != nil {
			return nil, err
		}
		effect := judge(target, probed).diff
		selected := probeDelay
		probe := &probeMeasurement{
			DelayMS:     probeDelay,
			EffectMS:    effect,
			PairsMS:     probed,
			PairWallsMS: probeWalls,
			NextDelayMS: selected,
			Capped:      uncappedProbe > delayCapMS,
		}
		times.Probe = probe
		if effect > 0 {
			next, capped := clampFirstDelay(probeDelay * times.Intended / effect)
			probe.NextDelayMS = next
			probe.Capped = probe.Capped || capped
			selected = next
			if !capped {
				for round := 1; round <= calibrationRounds; round++ {
					measured, walls, err := measure(selected, "calibration", name, round)
					if err != nil {
						return nil, err
					}
					current := selected
					effect = judge(target, measured).diff
					converged := math.Abs(effect-times.Intended) <= calibrationBand*times.Intended
					result := calibrationMeasurement{
						Round:       round,
						DelayMS:     current,
						EffectMS:    effect,
						PairsMS:     measured,
						PairWallsMS: walls,
						NextDelayMS: current,
						Converged:   converged,
					}
					if !converged {
						uncapped := 2 * current
						if effect > 0 {
							uncapped = current * math.Sqrt(times.Intended/effect)
						}
						next, capped := clampDelay(uncapped, current)
						result.NextDelayMS = next
						result.Capped = capped
						selected = next
					}
					times.Calibration = append(times.Calibration, result)
					if converged || result.Capped {
						break
					}
				}
			}
		}

		times.Delay = selected
		second.slow(duration(selected))
		if times.Slowed, times.SlowedPairWalls, err = pairs(slowedPairs, "final", name, 0); err != nil {
			second.slow(0)
			return nil, err
		}
		second.slow(0)
		times.Problems = trialProblems(target, times.Intended, times.Same, times.Slowed)
	}
	after, err := r.machine.calm() // or the last pair was disturbed
	if err != nil {
		return nil, err
	}
	record.Environment.Load = [2]float64{before, after}
	record.Seconds = roundTo(r.timeNow().Sub(start).Seconds(), 10)
	return record, nil
}

// clampFirstDelay applies the absolute bounds to the evidence-based first
// candidate. Later corrections keep relative bounds as well.
func clampFirstDelay(candidate float64) (float64, bool) {
	if candidate > delayCapMS {
		return delayCapMS, true
	}
	return max(candidate, 0.1), false
}

// clampDelay applies the relative candidate bounds and the absolute cap. The
// boolean reports selection of the absolute cap, which stops calibration.
func clampDelay(candidate, current float64) (float64, bool) {
	if candidate > delayCapMS {
		return delayCapMS, true
	}
	lower := max(0.1, current/2)
	upper := min(2*current, delayCapMS)
	return min(max(candidate, lower), upper), false
}

func duration(ms float64) time.Duration { return time.Duration(ms * float64(time.Millisecond)) }
