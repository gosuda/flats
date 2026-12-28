package scoreboard

import (
	"fmt"
	"math"
	"slices"
)

// correctnessScore counts the requirements of a feature that are built.
type correctnessScore struct {
	proven, stated int
	empty          bool
}

func correctness(f *Feature) correctnessScore {
	s := correctnessScore{empty: len(f.Requirements) == 0}
	for i := range f.Requirements {
		r := &f.Requirements[i]
		if r.NotBuilt != "" {
			continue
		}
		s.stated++
		if r.proven() {
			s.proven++
		}
	}
	return s
}

func (s correctnessScore) String() string {
	if s.empty {
		return "no requirements listed"
	}
	if s.stated == 0 {
		return "not built"
	}
	return fmt.Sprintf("%d%% (%d of %d)", s.proven*100/s.stated, s.proven, s.stated)
}

// speedScore is the lowest score among the measured actions of a feature.
type speedScore struct {
	stated, measured int
	score            int
	slowest          *Action // nil when nothing is measured
	time             float64 // of the slowest action
}

func speed(f *Feature, r *Result) speedScore {
	s := speedScore{stated: len(f.Speed)}
	for i := range f.Speed {
		a := &f.Speed[i]
		ref := r.reference(a.ID)
		if ref == nil {
			continue
		}
		s.measured++
		time := statistic(a.Statistic, slices.Concat(ref.Samples...))
		if score := actionScore(a.TargetMS, time); s.slowest == nil || score < s.score {
			s.score, s.slowest, s.time = score, a, time
		}
	}
	return s
}

func (s speedScore) String() string {
	switch {
	case s.stated == 0:
		return "no speed score"
	case s.measured == 0:
		return "not measured"
	case s.measured < s.stated:
		return fmt.Sprintf("%d%% (%d of %d measured)", s.score, s.measured, s.stated)
	}
	return fmt.Sprintf("%d%%", s.score)
}

// actionScore is target divided by measured time in percent, rounded down and
// at most 100.
func actionScore(target, measured float64) int {
	if measured <= target {
		return 100
	}
	// The small amount undoes the binary rounding of an exact percentage.
	return int(math.Floor(target/measured*100 + 1e-9))
}

// statistic is the p95 (nearest rank), the median or the maximum of samples.
func statistic(name string, samples []float64) float64 {
	s := slices.Sorted(slices.Values(samples))
	n := len(s)
	switch name {
	case "p95":
		return s[(n*95+99)/100-1]
	case "median":
		return (s[(n-1)/2] + s[n/2]) / 2
	}
	return s[n-1]
}
