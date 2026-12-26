package scoreboard

import (
	"strings"
	"testing"
)

// pairsOf builds pairs from old and new times that take turns.
func pairsOf(times ...float64) []Pair {
	var out []Pair
	for i := 0; i < len(times); i += 2 {
		out = append(out, newPair(&times[i], times[i+1]))
	}
	return out
}

// repeated is n pairs with the same times.
func repeated(n int, old, now float64) []Pair {
	var out []Pair
	for range n {
		out = append(out, newPair(&old, now))
	}
	return out
}

func TestJudge(t *testing.T) {
	const target = 100 // the smallest difference that counts is 2 ms
	for name, c := range map[string]struct {
		target float64
		pairs  []Pair
		slower bool
		text   string
	}{
		// At 1% of the target a tenth is far below 2% of the target.
		"fast, twice as slow":            {target, repeated(5, 1, 2.9), false, "1.00 ms before, 2.90 ms now, ratio 2.900, slower in 5 of 5 pairs"},
		"fast, the smallest that counts": {target, repeated(5, 1, 3), true, "1.00 ms before, 3.00 ms now, ratio 3.000, slower in 5 of 5 pairs"},
		"at 8%, too small a difference":  {target, repeated(5, 8, 9.9), false, "8.00 ms before, 9.90 ms now, ratio 1.238, slower in 5 of 5 pairs"},
		"at 8%, enough":                  {target, repeated(5, 8, 10), true, "8.00 ms before, 10.00 ms now, ratio 1.250, slower in 5 of 5 pairs"},
		"at 50%, below a tenth":          {target, repeated(5, 50, 54.9), false, "50.00 ms before, 54.90 ms now, ratio 1.098, slower in 5 of 5 pairs"},
		"at 50%, a tenth":                {target, repeated(5, 50, 55), true, "50.00 ms before, 55.00 ms now, ratio 1.100, slower in 5 of 5 pairs"},
		// 2% of 3 s would be 60 ms.
		"a large target counts from 4 ms": {3000, repeated(5, 30, 34), true, "30.00 ms before, 34.00 ms now, ratio 1.133, slower in 5 of 5 pairs"},
		"a frame counts from 0.33 ms":     {16.7, repeated(5, 2, 2.33), false, "2.00 ms before, 2.33 ms now, ratio 1.165, slower in 5 of 5 pairs"},
		"a frame over 0.33 ms":            {16.7, repeated(5, 2, 2.34), true, "2.00 ms before, 2.34 ms now, ratio 1.170, slower in 5 of 5 pairs"},

		"slower in 4 of 5":             {target, pairsOf(50, 60, 50, 60, 50, 60, 50, 60, 50, 49), true, "50.00 ms before, 60.00 ms now, ratio 1.200, slower in 4 of 5 pairs"},
		"slower in 3 of 5":             {target, pairsOf(50, 60, 50, 60, 50, 60, 50, 50, 50, 49), false, "50.00 ms before, 60.00 ms now, ratio 1.200, slower in 3 of 5 pairs"},
		"a tie is not slower":          {target, repeated(5, 50, 50), false, "50.00 ms before, 50.00 ms now, ratio 1.000, slower in 0 of 5 pairs"},
		"one slow outlier":             {target, pairsOf(50, 500, 50, 51, 50, 51, 50, 51, 50, 51), false, "50.00 ms before, 51.00 ms now, ratio 1.020, slower in 5 of 5 pairs"},
		"faster":                       {target, repeated(5, 60, 50), false, "60.00 ms before, 50.00 ms now, ratio 0.833, slower in 0 of 5 pairs"},
		"five clear pairs added":       {target, append(repeated(5, 50, 51), repeated(5, 50, 60)...), true, "50.00 ms before, 55.50 ms now, ratio 1.110, slower in 10 of 10 pairs"},
		"five pairs clear it up":       {target, append(repeated(5, 50, 60), repeated(5, 50, 49)...), false, "50.00 ms before, 54.50 ms now, ratio 1.090, slower in 5 of 10 pairs"},
		"an old time that rounds to 0": {target, repeated(5, 0.001, 3), true, "0.00 ms before, 3.00 ms now, ratio +Inf, slower in 5 of 5 pairs"},
	} {
		t.Run(name, func(t *testing.T) {
			v := judge(c.target, c.pairs)
			if v.slower != c.slower || v.String() != c.text {
				t.Errorf("slower = %v, %s\nwant %v, %s", v.slower, v, c.slower, c.text)
			}
		})
	}

	onlyNew := []Pair{newPair(nil, 80), newPair(nil, 90)}
	if v := judge(target, onlyNew); v.pairs != 0 || v.slower {
		t.Errorf("pairs without an old time: %+v", v)
	}
	if v := judge(target, append(onlyNew, repeated(5, 50, 60)...)); v.pairs != 5 || !v.slower {
		t.Errorf("a missing side beside five pairs: %+v", v)
	}
}

func TestRunNumber(t *testing.T) {
	var twenty []float64
	for i := range 20 {
		twenty = append(twenty, float64(i+1))
	}
	for _, c := range []struct {
		name    string
		samples []float64
		want    float64
	}{
		{"p95", twenty, 19},
		{"max", twenty, 20},
		{"p95", twenty[:19], 10}, // too few for the slowest cases
		{"max", twenty[:3], 2},
	} {
		if got := runNumber(c.name, c.samples); got != c.want {
			t.Errorf("runNumber(%s of %d samples) = %v, want %v", c.name, len(c.samples), got, c.want)
		}
	}
}

func TestIntendedDelay(t *testing.T) {
	for _, c := range []struct{ target, usual, want float64 }{
		{50, 1, 2.5}, // 2.5 times 1 ms
		{50, 40, 10}, // a quarter
		{3000, 20, 10},
	} {
		if got := intendedDelay(c.target, c.usual); got != c.want {
			t.Errorf("intendedDelay(%v, %v) = %v, want %v", c.target, c.usual, got, c.want)
		}
	}
}

// A scenario of two actions, of which only the first passes, is in
// TestTrialJudgesEachActionByItself.
func TestTrialProblems(t *testing.T) {
	const target = 100
	calm := repeated(20, 50, 50)
	noisy := append(repeated(8, 50, 50), append(repeated(5, 50, 60), repeated(7, 50, 50)...)...)
	for name, c := range map[string]struct {
		same, slowed []Pair
		want         string
	}{
		"steady":  {calm, repeated(10, 50, 62.5), ""},
		"too few": {calm[:19], repeated(10, 50, 62.5), "it has 19 pairs of the same build and 10 slowed ones; 20 and 10 are needed"},
		"a false alarm in the middle": {noisy, repeated(10, 50, 62.5),
			"the same build counts as slower in pairs 8 to 12: 50.00 ms before, 60.00 ms now, ratio 1.200, slower in 4 of 5 pairs"},
		"a miss at the end": {calm, append(repeated(7, 50, 62.5), repeated(3, 50, 50)...),
			"the slowed side does not count as slower in pairs 5 to 9: 50.00 ms before, 62.50 ms now, ratio 1.250, slower in 3 of 5 pairs"},
		"slowed too much":   {calm, repeated(10, 50, 65.1), "the slowed side became 15.10 ms slower instead of 12.50 ms"},
		"slowed too little": {calm, repeated(10, 50, 59.9), "the slowed side became 9.90 ms slower instead of 12.50 ms"},
		"a fifth more":      {calm, repeated(10, 50, 65), ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := strings.Join(trialProblems(target, 12.5, c.same, c.slowed), "\n"); got != c.want {
				t.Errorf("got %q\nwant %q", got, c.want)
			}
		})
	}
}
