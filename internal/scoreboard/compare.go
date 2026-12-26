package scoreboard

import (
	"fmt"
	"math"
)

const (
	pairsPerRound = 5   // rule 34
	maxRatio      = 1.1 // rule 35
	slowerShare   = 0.8
	fewSamples    = 20 // a run with fewer gives the median of them
)

// Pair holds what the old and the new build took in one pair of runs, in this
// order. The old one is nil when that build cannot do the action.
type Pair [2]*float64

func (p Pair) complete() bool { return p[0] != nil && p[1] != nil }

// newPair rounds to 0.01 ms, so that the gate judges what the runner judged.
func newPair(old *float64, now float64) Pair {
	p := Pair{nil, new(roundTo(now, 100))}
	if old != nil {
		p[0] = new(roundTo(*old, 100))
	}
	return p
}

func roundTo(v, parts float64) float64 { return math.Round(v*parts) / parts }

// runNumber is the one number that a run gives (rule 35).
func runNumber(name string, samples []float64) float64 {
	if len(samples) < fewSamples {
		name = "median"
	}
	return statistic(name, samples)
}

// smallestDifference is the difference in milliseconds below which an action
// did not become slower, whatever the ratio (rules 35 and 36).
func smallestDifference(target float64) float64 { return min(target*0.02, 4) }

// verdict is what rule 35 says about pairs that have both sides.
type verdict struct {
	pairs       int
	old, now    float64 // medians
	ratio, diff float64 // medians over the pairs
	slowerPairs int
	slower      bool
}

func judge(target float64, pairs []Pair) verdict {
	var olds, nows, ratios, diffs []float64
	v := verdict{}
	for _, p := range pairs {
		if !p.complete() {
			continue
		}
		old, now := *p[0], *p[1]
		olds, nows = append(olds, old), append(nows, now)
		// Times are rounded, so an old one can be 0. Then only the difference
		// says something.
		ratio := math.Inf(1)
		if old > 0 {
			ratio = now / old
		}
		ratios, diffs = append(ratios, ratio), append(diffs, now-old)
		if now > old {
			v.slowerPairs++
		}
	}
	if v.pairs = len(olds); v.pairs == 0 {
		return v
	}
	v.old, v.now = statistic("median", olds), statistic("median", nows)
	v.ratio, v.diff = statistic("median", ratios), statistic("median", diffs)
	// The small amount undoes the binary rounding of a decimal limit.
	const tiny = 1e-9
	v.slower = v.ratio >= maxRatio-tiny && v.diff >= smallestDifference(target)-tiny &&
		float64(v.slowerPairs) >= slowerShare*float64(v.pairs)-tiny
	return v
}

func (v verdict) String() string {
	return fmt.Sprintf("%s before, %s now, ratio %.3f, slower in %d of %d pairs", precise(v.old), precise(v.now), v.ratio, v.slowerPairs, v.pairs)
}

// The parts of a trial (rule 42).
const (
	samePairs     = 20
	slowedPairs   = 10
	slowedBy      = 0.25 // of the undisturbed time
	reachedWithin = 0.2
)

// intendedDelay is how much slower the slowed side of a trial has to become.
func intendedDelay(target, undisturbed float64) float64 {
	return max(slowedBy*undisturbed, 2.5*smallestDifference(target))
}

// trialProblems says why the trial of an action fails. same are the pairs of
// the same build, slowed those whose new side is slower on purpose.
func trialProblems(target, intended float64, same, slowed []Pair) []string {
	var out []string
	if len(same) < samePairs || len(slowed) < slowedPairs {
		return []string{fmt.Sprintf("it has %d pairs of the same build and %d slowed ones; %d and %d are needed", len(same), len(slowed), samePairs, slowedPairs)}
	}
	for i := range len(same) - pairsPerRound + 1 {
		if v := judge(target, same[i:i+pairsPerRound]); v.slower {
			out = append(out, fmt.Sprintf("the same build counts as slower in pairs %d to %d: %s", i+1, i+pairsPerRound, v))
			break
		}
	}
	for i := range len(slowed) - pairsPerRound + 1 {
		if v := judge(target, slowed[i:i+pairsPerRound]); !v.slower {
			out = append(out, fmt.Sprintf("the slowed side does not count as slower in pairs %d to %d: %s", i+1, i+pairsPerRound, v))
			break
		}
	}
	if reached, right := reaches(target, intended, slowed); !right {
		out = append(out, fmt.Sprintf("the slowed side became %s slower instead of %s", precise(reached), precise(intended)))
	}
	return out
}

// reaches says how much slower the slowed side became and whether that is close
// enough to the intended amount.
func reaches(target, intended float64, slowed []Pair) (reached float64, right bool) {
	reached = judge(target, slowed).diff
	return reached, math.Abs(reached-intended) <= reachedWithin*intended
}

// precise shows a time with two decimals, because a comparison can turn on
// less than 0.1 ms.
func precise(ms float64) string { return fmt.Sprintf("%.2f ms", ms) }
