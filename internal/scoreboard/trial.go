package scoreboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// probePairs are run before the slowed pairs of an action, to find out how
// much a delay slows it.
const probePairs = 3

// trialTimes are the raw times of one action in a trial, in milliseconds.
type trialTimes struct {
	Same     []Pair   `json:"same_ms"`
	Slowed   []Pair   `json:"slowed_ms"`
	Intended float64  `json:"intended_ms"` // how much slower the slowed side has to be
	Delay    float64  `json:"delay_ms"`    // what the proxy held each answer for
	Problems []string `json:"problems"`
}

// trialRecord is what a trial leaves for the report of the task.
type trialRecord struct {
	Scenario    string                 `json:"scenario"`
	Environment Environment            `json:"environment"`
	Seconds     float64                `json:"seconds"`
	Actions     map[string]*trialTimes `json:"actions"`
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
	before, err := m.calm()
	if err != nil {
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
	after, err := m.load()
	if err != nil {
		return false, err
	}
	record.Environment = env
	record.Environment.Load = [2]float64{before, after}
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

// trial runs the pairs of a trial. Both sides run the same build behind a
// proxy, and the proxy of the second one holds the answers.
func (r *runner) trial(ctx context.Context, b built, scenario string, targets map[string]*Action) (_ *trialRecord, err error) {
	start := time.Now()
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

	turn := 0
	// play runs n pairs and hands on the times of each.
	play := func(n int, each func(was, is map[string][]float64) error) error {
		for range n {
			if _, err := r.machine.calm(); err != nil {
				return err
			}
			was, is, err := takeTurns(ctx, turn, first, second)
			if err != nil {
				return err
			}
			turn++
			if err := each(was, is); err != nil {
				return err
			}
		}
		return nil
	}
	// pairs runs n pairs for one action.
	pairs := func(n int, name string) ([]Pair, error) {
		var out []Pair
		err := play(n, func(was, is map[string][]float64) error {
			p, err := pairOf(targets[name], was[name], is[name])
			out = append(out, p)
			return err
		})
		return out, err
	}

	record := &trialRecord{Scenario: scenario, Actions: map[string]*trialTimes{}}
	names := slices.DeleteFunc(slices.Sorted(maps.Keys(targets)), func(name string) bool {
		return targets[name].NotMeasured != "" && len(returned[name]) == 0 // the scenario left it out
	})
	if len(names) == 0 {
		return nil, errors.New("the scenario returned no times for any action")
	}
	for _, name := range names {
		record.Actions[name] = &trialTimes{}
	}
	err = play(samePairs, func(was, is map[string][]float64) error {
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
	for _, name := range names {
		target, times := targets[name].TargetMS, record.Actions[name]
		var undisturbed []float64
		for _, p := range times.Same {
			undisturbed = append(undisturbed, *p[0], *p[1])
		}
		usual := statistic("median", undisturbed)
		times.Intended = intendedDelay(target, usual)
		// A long delay for the probe, because the noise hides a short one.
		probe := max(times.Intended, usual)
		second.slow(duration(probe))
		probed, err := pairs(probePairs, name)
		if err != nil {
			return nil, err
		}
		reached := judge(target, probed).diff
		if reached <= 0 {
			times.Problems = []string{fmt.Sprintf("a delay of %s does not slow it", precise(probe))}
			second.slow(0)
			continue
		}
		answers := reached / probe
		slowed := func(delay float64) (err error) {
			times.Delay = max(0, delay)
			second.slow(duration(times.Delay))
			times.Slowed, err = pairs(slowedPairs, name)
			return err
		}
		if err := slowed(times.Intended / answers); err != nil {
			return nil, err
		}
		// An action can go on with other work while its answer is held, which
		// hides more of a short delay than of the one of the probe.
		if reached, right := reaches(target, times.Intended, times.Slowed); !right {
			if err := slowed(times.Delay + (times.Intended-reached)/answers); err != nil {
				return nil, err
			}
		}
		second.slow(0)
		times.Problems = trialProblems(target, times.Intended, times.Same, times.Slowed)
	}
	record.Seconds = roundTo(time.Since(start).Seconds(), 10)
	return record, nil
}

func duration(ms float64) time.Duration { return time.Duration(ms * float64(time.Millisecond)) }
