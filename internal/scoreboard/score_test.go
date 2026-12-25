package scoreboard

import (
	"slices"
	"testing"
)

// The expected scores are worked out by hand from rules 8, 13 and 14 of
// docs/spec/feature-scoreboard.md.

func TestCorrectnessScore(t *testing.T) {
	check := []Check{{Go: "./x", Tests: []string{"TestX"}}}
	proven := Requirement{Checks: check}
	partly := Requirement{Checks: check, Missing: "A part."}
	unproven := Requirement{Missing: "Everything."}
	notBuilt := Requirement{NotBuilt: "Not yet."}
	for name, c := range map[string]struct {
		requirements []Requirement
		want         string
	}{
		"all proven":                       {[]Requirement{proven, proven}, "100% (2 of 2)"},
		"one of three, rounded down":       {[]Requirement{proven, unproven, partly}, "33% (1 of 3)"},
		"two of three, rounded down":       {[]Requirement{proven, proven, unproven}, "66% (2 of 3)"},
		"a part does not count":            {[]Requirement{partly}, "0% (0 of 1)"},
		"not built is left out":            {[]Requirement{proven, notBuilt, unproven}, "50% (1 of 2)"},
		"nothing is built":                 {[]Requirement{notBuilt}, "not built"},
		"no requirements are listed":       {nil, "no requirements listed"},
		"199 of 200 is not rounded to 100": {append(slices.Repeat([]Requirement{proven}, 199), unproven), "99% (199 of 200)"},
	} {
		if got := correctness(&Feature{Requirements: c.requirements}).String(); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

func TestActionScore(t *testing.T) {
	for _, c := range []struct {
		target, measured float64
		want             int
	}{
		{200, 200, 100},    // at the target
		{200, 100, 100},    // faster does not give more than 100
		{200, 200.1, 99},   // 99.95
		{200, 250, 80},     // 80
		{16.7, 33.4, 50},   // 50
		{16.7, 33.5, 49},   // 49.85
		{200, 60000, 0},    // 0.33
		{1500, 1530, 98},   // 98.03
		{0.3, 0.3, 100},    // no rounding error at the target
		{4.1, 41, 10},      // 10
		{200, 0, 100},      // below the resolution of the clock
		{1.1, 1.1 * 3, 33}, // 33.33
		{29, 100, 29},      // 29, though the division gives 28.999999999999996
	} {
		if got := actionScore(c.target, c.measured); got != c.want {
			t.Errorf("actionScore(%v, %v) = %d, want %d", c.target, c.measured, got, c.want)
		}
	}
}

func TestStatistic(t *testing.T) {
	var hundred []float64
	for i := 100; i >= 1; i-- {
		hundred = append(hundred, float64(i))
	}
	for _, c := range []struct {
		name    string
		samples []float64
		want    float64
	}{
		{"p95", hundred, 95},
		{"p95", []float64{3, 1, 2}, 3},
		{"p95", hundred[:20], 99}, // 81 to 100: the 19th of 20
		{"median", []float64{5, 1, 3}, 3},
		{"median", []float64{4, 1, 3, 2}, 2.5},
		{"max", []float64{4, 9, 3}, 9},
	} {
		if got := statistic(c.name, c.samples); got != c.want {
			t.Errorf("statistic(%s, %v) = %v, want %v", c.name, c.samples, got, c.want)
		}
	}
}

func TestSpeedScore(t *testing.T) {
	open := Action{ID: "open", Action: "Open", Statistic: "median", TargetMS: 100}
	save := Action{ID: "save", Action: "Save", Statistic: "max", TargetMS: 50}
	times := func(ms ...float64) *ActionResult {
		return &ActionResult{Reference: &Reference{Samples: [][]float64{ms[:1], ms[1:]}}}
	}
	both := []Action{open, save}
	for name, c := range map[string]struct {
		feature Feature
		result  map[string]*ActionResult
		want    string
		slowest string
	}{
		"no result":         {Feature{Speed: both}, nil, "not measured", ""},
		"the lowest counts": {Feature{Speed: both}, map[string]*ActionResult{"open": times(90, 110, 125), "save": times(80, 20)}, "62%", "save"},
		"only some measured": {
			Feature{Speed: both}, map[string]*ActionResult{"open": times(90, 110, 125)}, "90% (1 of 2 measured)", "open",
		},
		"a result of an action that is gone": {
			Feature{Speed: []Action{save}}, map[string]*ActionResult{"open": times(90, 110)}, "not measured", "",
		},
		"nobody waits": {Feature{NoSpeed: "Nobody waits."}, nil, "no speed score", ""},
	} {
		var r *Result
		if c.result != nil {
			r = &Result{Actions: c.result}
		}
		got := speed(&c.feature, r)
		if got.String() != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
		id := ""
		if got.slowest != nil {
			id = got.slowest.ID
		}
		if id != c.slowest {
			t.Errorf("%s: slowest action %q, want %q", name, id, c.slowest)
		}
	}
}
