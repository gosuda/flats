package scoreboard

import (
	"cmp"
	"fmt"
	"slices"
)

// The parts of rule 25 of docs/spec/feature-scoreboard.md that a finding can
// break.
const (
	ruleRows     = "25.1"
	rulePages    = "25.2"
	ruleChecks   = "25.3"
	ruleProof    = "25.4"
	ruleCompare  = "25.5"
	ruleWorse    = "25.6"
	ruleUnproven = "25.7"
	ruleNoTimes  = "25.8"
)

// Finding is one reason to fail a pull request.
type Finding struct {
	Rule    string
	File    string // where to fix it
	Line    int    // 0 when it is about the whole file
	Feature string
	Item    string // requirement or action of the feature
	Message string
	Values  []string // what an acceptance is given for, besides the above
}

func (f Finding) String() string {
	s := f.File
	if f.Line > 0 {
		s = fmt.Sprintf("%s:%d", s, f.Line)
	}
	if subject := f.subject(); subject != "" {
		s += ": " + subject
	}
	return s + ": " + f.Message
}

// subject names the feature and its requirement or action.
func (f Finding) subject() string {
	if f.Item == "" {
		return f.Feature
	}
	return f.Feature + "/" + f.Item
}

func sortFindings(all []Finding) {
	slices.SortFunc(all, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(a.String(), b.String()), cmp.Compare(a.Rule, b.Rule))
	})
}
