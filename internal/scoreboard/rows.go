package scoreboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
)

const (
	dataDir       = "docs/scoreboard/"
	featuresDir   = dataDir + "features/"
	unscoredFile  = dataDir + "unscored.json"
	generatedFile = dataDir + "generated.json"
	resultsDir    = dataDir + "results/"
	ciFile        = ".github/workflows/ci.yml"

	tool = "go run ./internal/scoreboard/cmd/scoreboard"
)

// table is one file of rows. Its name is the first part of the ids in it.
type table struct{ name, title string }

// area is one page of the scoreboard.
type area struct {
	name   string
	page   string // file name of its page
	tables []table
}

var areas = []area{
	{"Notebook", "notebook.md", []table{{"notebook", "Notebook"}}},
	{"Sheet", "sheet.md", []table{{"sheet", "Sheet"}}},
	{"Design and Board", "design-and-board.md", []table{{"design", "Design"}, {"board", "Board"}}},
	{"Documents", "documents.md", []table{{"docs", "Documents"}}},
	{"Websites and pages", "websites-and-pages.md", []table{{"site", "Websites and pages"}}},
	{"Shared platform", "shared-platform.md", []table{{"platform", "Shared platform"}}},
}

// Feature is a row.
type Feature struct {
	ID           string        `json:"id"`
	Name         string        `json:"name"`
	What         string        `json:"what"`
	Paths        []string      `json:"paths"`
	Requirements []Requirement `json:"requirements"`
	Speed        []Action      `json:"speed"`
	NoSpeed      string        `json:"no_speed"`
	ScoredBy     []string      `json:"scored_by"`
	Links        []Link        `json:"links"`

	table string // the file of rows that holds it
}

// requirement finds a requirement by its id. A feature that does not exist
// has none.
func (f *Feature) requirement(id string) *Requirement {
	if f == nil {
		return nil
	}
	for i := range f.Requirements {
		if f.Requirements[i].ID == id {
			return &f.Requirements[i]
		}
	}
	return nil
}

func (f *Feature) file() string { return featuresDir + f.table + ".json" }

// Ref names a rule, a success criterion or a statement of a page.
type Ref struct {
	Page      string `json:"page"`
	Under     string `json:"under"`
	Rule      string `json:"rule"`
	Criterion string `json:"criterion"`
	Starts    string `json:"starts"`
}

// place is where a reference looks, whatever stands there.
func (r Ref) place() Ref {
	r.Starts = ""
	return r
}

func (r Ref) String() string { return r.item() + " of " + r.Page }

func (r Ref) item() string {
	switch {
	case r.Criterion != "":
		return fmt.Sprintf("criterion %q", r.Criterion)
	case r.Rule != "":
		return fmt.Sprintf("rule %s under %q", r.Rule, r.Under)
	case r.Starts != "":
		return fmt.Sprintf("the statement %q under %q", r.Starts, r.Under)
	}
	return fmt.Sprintf("the section %q", r.Under)
}

// quoted names a rule or a criterion with its first words. A statement is
// named by them already.
func (r Ref) quoted() string {
	if r.Rule == "" && r.Criterion == "" {
		return r.String()
	}
	return fmt.Sprintf("%s, %q", r, r.Starts)
}

// Requirement is one promise of a spec and the checks that prove it.
type Requirement struct {
	ID string `json:"id"`
	Ref
	Checks   []Check `json:"checks"`
	Missing  string  `json:"missing"`
	NotBuilt string  `json:"not_built"`
}

func (r *Requirement) proven() bool {
	return len(r.Checks) > 0 && r.Missing == "" && r.NotBuilt == ""
}

// Check names automatic checks, or a suite that a person starts.
type Check struct {
	Go     string            `json:"go,omitempty"`
	Node   string            `json:"node,omitempty"`
	Script string            `json:"script,omitempty"`
	Manual string            `json:"manual,omitempty"`
	Tests  []string          `json:"tests,omitempty"`
	Skips  map[string]string `json:"skips,omitempty"`
	Prints []string          `json:"prints,omitempty"`
	Via    *Via              `json:"via,omitempty"`
	Job    string            `json:"job,omitempty"`
}

// Via says what starts a Node test file: a Go test or a CI job.
type Via struct {
	Go   string `json:"go,omitempty"`
	Test string `json:"test,omitempty"`
	Job  string `json:"job,omitempty"`
}

// Action is something a person or agent waits for.
type Action struct {
	ID          string  `json:"id"`
	Action      string  `json:"action"`
	Statistic   string  `json:"statistic"`
	TargetMS    float64 `json:"target_ms"`
	Source      string  `json:"source"`
	Scenario    string  `json:"scenario"`
	Data        string  `json:"data"`
	NotMeasured string  `json:"not_measured"`
}

// Link says that a feature uses another one.
type Link struct {
	To   string `json:"to"`
	Kind string `json:"kind"`
	File string `json:"file"`
}

// Unscored is a file, page, section or item without a row.
type Unscored struct {
	Path string `json:"path"`
	Ref
	Reason string `json:"reason"`
}

func (u Unscored) String() string {
	switch {
	case u.Path != "":
		return u.Path
	case u.Ref == Ref{Page: u.Page}:
		return u.Page
	}
	return u.Ref.String()
}

// Scoreboard is the content of docs/scoreboard/ without the pages.
type Scoreboard struct {
	Features  []*Feature
	Unscored  []Unscored
	Generated []Generated
	Results   map[string]*Result // by feature
}

func (s *Scoreboard) feature(id string) *Feature {
	for _, f := range s.Features {
		if f.ID == id {
			return f
		}
	}
	return nil
}

// action finds a measured action by the name "feature/action", which exists.
func (s *Scoreboard) action(name string) (*Feature, *Action) {
	id, action, _ := strings.Cut(name, "/")
	f := s.feature(id)
	i := slices.IndexFunc(f.Speed, func(a Action) bool { return a.ID == action })
	return f, &f.Speed[i]
}

// has reports whether the rows, if there are any, name the action.
func (s *Scoreboard) has(feature, action string) bool {
	if s == nil {
		return false
	}
	f := s.feature(feature)
	return f != nil && slices.ContainsFunc(f.Speed, func(a Action) bool { return a.ID == action })
}

// errNoScoreboard says that a tree has no rows, as every commit before the
// scoreboard.
var errNoScoreboard = errors.New(featuresDir + " has no rows")

// load reads the scoreboard of a tree. Files that cannot be decoded are
// findings, so that one run reports all of them, and are left out.
func load(t *Tree) (*Scoreboard, []Finding, error) { return loadRows(t, false) }

// loadRows also reads rows of another version of this tool: then fields that
// this one does not know mean nothing, and a file may be missing.
func loadRows(t *Tree, otherVersion bool) (*Scoreboard, []Finding, error) {
	s := &Scoreboard{Results: map[string]*Result{}}
	var findings []Finding
	unreadable := func(name, message string) {
		findings = append(findings, Finding{Rule: ruleRows, File: name, Message: message})
	}
	read := func(name string, into any) (bool, error) {
		if otherVersion && !t.Has(name) {
			return false, nil
		}
		b, err := t.Read(name)
		if err != nil {
			return false, err
		}
		if err := decode(b, into, otherVersion); err != nil {
			unreadable(name, err.Error())
			return false, nil
		}
		return true, nil
	}
	for _, a := range areas {
		for _, tab := range a.tables {
			name := featuresDir + tab.name + ".json"
			if !t.Has(name) {
				continue
			}
			var file struct {
				Features []*Feature `json:"features"`
			}
			ok, err := read(name, &file)
			if err != nil {
				return nil, nil, err
			}
			if slices.Contains(file.Features, nil) {
				unreadable(name, `"features" holds null in place of a feature`)
				ok = false
			}
			if what := incomplete(file.Features); ok && otherVersion && what != "" {
				unreadable(name, what)
				ok = false
			}
			if !ok {
				continue
			}
			for _, f := range file.Features {
				f.table = tab.name
			}
			s.Features = append(s.Features, file.Features...)
		}
	}
	if len(s.Features) == 0 && len(findings) == 0 {
		return nil, nil, errNoScoreboard
	}
	var unscored struct {
		Unscored []Unscored `json:"unscored"`
	}
	var generated struct {
		Generated []Generated `json:"generated"`
	}
	if ok, err := read(unscoredFile, &unscored); err != nil {
		return nil, nil, err
	} else if ok {
		s.Unscored = unscored.Unscored
	}
	if ok, err := read(generatedFile, &generated); err != nil {
		return nil, nil, err
	} else if ok {
		s.Generated = generated.Generated
	}
	for _, name := range t.match(resultsDir + "*.json") {
		r := &Result{}
		if ok, err := read(name, r); err != nil {
			return nil, nil, err
		} else if ok {
			s.Results[strings.TrimSuffix(path.Base(name), ".json")] = r
		}
	}
	return s, findings, nil
}

// incomplete names something that every row says and one of these does not, so
// that a field which had another name is not taken for nothing.
func incomplete(features []*Feature) string {
	for _, f := range features {
		switch {
		case f == nil:
			continue
		case f.Requirements == nil:
			return f.ID + ` has no "requirements"`
		case len(f.Speed) == 0 && f.NoSpeed == "":
			return f.ID + ` has neither "speed" nor "no_speed"`
		}
		for _, r := range f.Requirements {
			if len(r.Checks) == 0 && r.Missing == "" && r.NotBuilt == "" {
				return fmt.Sprintf(`%s/%s has none of "checks", "missing" and "not_built"`, f.ID, r.ID)
			}
		}
		for _, a := range f.Speed {
			if a.Scenario == "" && a.NotMeasured == "" {
				return fmt.Sprintf(`%s/%s has neither "scenario" nor "not_measured"`, f.ID, a.ID)
			}
		}
	}
	return ""
}

// decode reads one JSON value and refuses trailing data, and unknown fields
// unless they are allowed.
func decode(b []byte, into any, unknownFields bool) error {
	d := json.NewDecoder(bytes.NewReader(b))
	if !unknownFields {
		d.DisallowUnknownFields()
	}
	if err := d.Decode(into); err != nil {
		return err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return errors.New("there is more after the JSON value")
	}
	return nil
}

// quoteJSON writes a string as JSON, without escaping "<", ">" and "&".
func quoteJSON(s string) string {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(s) // a string always encodes
	return strings.TrimSuffix(b.String(), "\n")
}
