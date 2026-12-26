package scoreboard

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Result holds the measured times of one feature.
type Result struct {
	Feature string                   `json:"feature"`
	Actions map[string]*ActionResult `json:"actions"`
}

// ActionResult holds the times of one action.
type ActionResult struct {
	Reference  *Reference  `json:"reference,omitempty"`
	Comparison *Comparison `json:"comparison,omitempty"`
}

// Environment says where times come from. It names no person, host or path.
type Environment struct {
	Chip     string     `json:"chip"`
	Cores    int        `json:"cores"`
	MemoryGB int        `json:"memory_gb"`
	OS       string     `json:"os"`
	Power    string     `json:"power"`
	Load     [2]float64 `json:"load"` // before and after
}

// Reference is the last measurement on the reference machine.
type Reference struct {
	BuiltOn     string      `json:"built_on"` // commit of main
	Source      string      `json:"source"`   // hash of the feature's files
	Date        string      `json:"date"`
	Environment Environment `json:"environment"`
	Samples     [][]float64 `json:"samples_ms"` // of each run
}

// Comparison is the last comparison of two builds.
type Comparison struct {
	Content     string      `json:"content"` // what the pull request changed
	Environment Environment `json:"environment"`
	// OldScenario says that the old build ran its own scenario, because it
	// could not run the new one (rule 39).
	OldScenario bool   `json:"old_scenario,omitempty"`
	Pairs       []Pair `json:"pairs_ms"`
}

// reference returns the reference times of an action, or nil.
func (r *Result) reference(action string) *Reference {
	if r == nil || r.Actions[action] == nil {
		return nil
	}
	ref := r.Actions[action].Reference
	if ref == nil || len(slices.Concat(ref.Samples...)) == 0 {
		return nil
	}
	return ref
}

// comparison returns the comparison of an action, or nil.
func (r *Result) comparison(action string) *Comparison {
	if r == nil || r.Actions[action] == nil {
		return nil
	}
	c := r.Actions[action].Comparison
	if c == nil || len(c.Pairs) == 0 {
		return nil
	}
	return c
}

// comparedFor reports whether the action has the comparison that a branch with
// this content needs. An action that existed before needs old times in it.
func (r *Result) comparedFor(action, content string, existed bool) bool {
	c := r.comparison(action)
	return c.isFor(content) && len(c.Pairs) >= pairsPerRound && !(existed && c.lacksOldTimes())
}

// isFor reports whether the comparison is for this content. None is for a
// branch that changes nothing a comparison depends on.
func (c *Comparison) isFor(content string) bool {
	return c != nil && content != "" && c.Content == content
}

func (c *Comparison) lacksOldTimes() bool {
	return slices.ContainsFunc(c.Pairs, func(p Pair) bool { return p[0] == nil })
}

// hasTimes reports whether the action was measured at all.
func (r *Result) hasTimes(action string) bool {
	return r.reference(action) != nil || r.comparison(action) != nil
}

// problem says what makes the results of a feature unusable, or "".
func (r *Result) problem(f *Feature) string {
	if r.Feature != f.ID {
		return fmt.Sprintf(`"feature" is %q`, r.Feature)
	}
	for _, id := range slices.Sorted(maps.Keys(r.Actions)) {
		if !slices.ContainsFunc(f.Speed, func(a Action) bool { return a.ID == id }) {
			return fmt.Sprintf("holds times of %s, which the row does not name", id)
		}
		if c := r.comparison(id); c != nil && slices.ContainsFunc(c.Pairs, func(p Pair) bool { return p[1] == nil }) {
			return fmt.Sprintf("a pair of %s has no time of the new build", id)
		}
	}
	return ""
}

var numbersRE = regexp.MustCompile(`\[[\s\d.,null-]*\]`)

// encode writes a result with one line for each run and each pair.
func (r *Result) encode() ([]byte, error) {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	b = numbersRE.ReplaceAllFunc(b, func(list []byte) []byte {
		inside := strings.Fields(strings.Trim(string(list), "[]"))
		return []byte("[" + strings.Join(inside, " ") + "]")
	})
	return append(b, '\n'), nil
}
