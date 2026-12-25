package scoreboard

import "slices"

// Result holds the measured times of one feature.
type Result struct {
	Feature string                   `json:"feature"`
	Actions map[string]*ActionResult `json:"actions"`
}

// ActionResult holds the times of one action.
type ActionResult struct {
	Reference  *Reference  `json:"reference"`
	Comparison *Comparison `json:"comparison"`
}

// Reference is the last measurement on the reference machine.
type Reference struct {
	BuiltOn string      `json:"built_on"` // commit of main
	Source  string      `json:"source"`   // hash of the feature's files
	Date    string      `json:"date"`
	Samples [][]float64 `json:"samples_ms"` // of each run
}

// Comparison is the last comparison of two builds.
type Comparison struct {
	Content string      `json:"content"` // what the pull request changed
	Pairs   [][]float64 `json:"pairs_ms"`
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

func (r *Result) comparedFor(action, content string) bool {
	c := r.comparison(action)
	return c != nil && c.Content == content
}

// hasTimes reports whether the action was measured at all.
func (r *Result) hasTimes(action string) bool {
	return r.reference(action) != nil || r.comparison(action) != nil
}
