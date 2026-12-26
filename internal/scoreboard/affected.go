package scoreboard

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strings"
)

// moduleFiles pin the dependencies of the binaries. A change of them alone
// needs no comparison (rule 30).
var moduleFiles = []string{"go.mod", "go.sum", "netbird/go.mod", "netbird/go.sum"}

// Impact says what a pull request changes, as rules 24 to 30 see it.
type Impact struct {
	Files map[string][]string // changed files that count, by changed feature
	// Linked are the features one link away from a changed one.
	Linked []string
	// Comparisons are the actions (feature/action) that still need times for
	// the present content.
	Comparisons []string
	// Without are the changed files that could make something slower and still
	// need no comparison.
	Without []string
	// Content is the hash of everything that changed and that a comparison
	// depends on, or "" when nothing did.
	Content string

	paths   []string // every changed file
	counted []string // those that Content depends on
}

// Changed lists the changed features.
func (i *Impact) Changed() []string { return slices.Sorted(maps.Keys(i.Files)) }

// defaultBase is the branch that pull requests merge into.
const defaultBase = "origin/main"

// branch is the work tree beside the commit where it left its base.
type branch struct {
	old, now *Tree
	main     *Scoreboard // the rows of the old commit, or nil
	merged   *inspector
	impact   *Impact
}

// Affected compares the work tree at root with the point where it left base.
func Affected(root, base string) (*Impact, error) {
	b, err := openBranch(root, base)
	if err != nil {
		return nil, err
	}
	return b.impact, nil
}

func openBranch(root, base string) (*branch, error) {
	from, err := mergeBase(root, base, "HEAD")
	if err != nil {
		return nil, err
	}
	old, err := Commit(root, from)
	if err != nil {
		return nil, err
	}
	now, err := WorkTree(root)
	if err != nil {
		return nil, err
	}
	merged, err := inspect(now)
	if err != nil {
		return nil, err
	}
	if merged.forms == nil {
		return nil, fmt.Errorf("the rows cannot be read: %s", merged.findings[0])
	}
	main, unreadable, err := earlierRows(old)
	if err != nil {
		return nil, err
	}
	if len(unreadable) > 0 {
		return nil, fmt.Errorf("the earlier rows cannot be read: %s", unreadable[0])
	}
	i, err := impact(old, now, main, merged)
	return &branch{old, now, main, merged, i}, err
}

func mergeBase(root, a, b string) (string, error) {
	out, err := exec.Command("git", "-C", root, "merge-base", a, b).Output()
	if err != nil {
		return "", fmt.Errorf("git merge-base %s %s: %w", a, b, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// earlierRows loads the rows of a tree that another version of this tool may
// have checked, and names the files of them that cannot be read. It returns
// nil for a tree that is older than the scoreboard.
func earlierRows(t *Tree) (*Scoreboard, []Finding, error) {
	s, unreadable, err := loadRows(t, true)
	if errors.Is(err, errNoScoreboard) {
		return nil, nil, nil
	}
	return s, unreadable, err
}

// change is a file with its content before and after, as names of blobs. A
// file that is not there has the name "".
type change struct{ path, old, now string }

func changes(old, now *Tree) ([]change, error) {
	var out []change
	for _, name := range slices.Compact(slices.Sorted(slices.Values(slices.Concat(old.files, now.files)))) {
		before, err := old.blob(name)
		if err != nil {
			return nil, err
		}
		after, err := now.blob(name)
		if err != nil {
			return nil, err
		}
		if before != after {
			out = append(out, change{name, before, after})
		}
	}
	return out, nil
}

// impact finds the changed features between two trees. main holds the rows
// before the change, or nil, and merged the present ones.
func impact(old, now *Tree, main *Scoreboard, merged *inspector) (*Impact, error) {
	boards := []*Scoreboard{merged.board}
	if main != nil {
		boards = append(boards, main)
	}
	var entries []Generated
	for _, s := range boards {
		entries = append(entries, s.Generated...)
	}
	before, err := shippedFiles(old, entries)
	if err != nil {
		return nil, err
	}
	shipped := map[string]bool{}
	for _, f := range slices.Concat(before, merged.shipped) {
		shipped[f] = true
	}
	all, err := changes(old, now)
	if err != nil {
		return nil, err
	}

	i := &Impact{Files: map[string][]string{}}
	content := sha256.New()
	for _, c := range all {
		i.paths = append(i.paths, c.path)
		measured, isData := scenarioOf(boards, c.path)
		isScenario := isData || isScenarioCode(c.path)
		if !shipped[c.path] && !isScenario {
			if slices.Contains(moduleFiles, c.path) {
				i.Without = append(i.Without, c.path)
			}
			continue
		}
		if slices.ContainsFunc(entries, func(g Generated) bool { return g.isRecord(c.path) }) {
			continue
		}
		fmt.Fprintf(content, "%s %s %s\n", c.path, c.old, c.now)
		i.counted = append(i.counted, c.path)
		features := measured
		if shipped[c.path] {
			features = append(features, standing(boards, entries, all, c.path)...)
		}
		if isScenario && len(features) == 0 {
			i.Without = append(i.Without, c.path)
		}
		for _, id := range slices.Compact(slices.Sorted(slices.Values(features))) {
			i.Files[id] = append(i.Files[id], c.path)
		}
	}
	if len(i.counted) > 0 {
		i.Content = "sha256:" + hex.EncodeToString(content.Sum(nil))
	}
	i.Linked = linkedTo(boards, i.Changed())
	i.Comparisons = missingComparisons(merged.board, main, i.Changed(), i.Content)
	return i, nil
}

// scenarioOf lists the features with an action whose scenario or generator of
// reference data is the file, and reports whether it is one.
func scenarioOf(boards []*Scoreboard, name string) (features []string, found bool) {
	for _, s := range boards {
		for _, f := range s.Features {
			for _, a := range f.Speed {
				if a.Scenario == name || a.Data != "" && strings.HasPrefix(name, a.Data+"/") {
					features, found = append(features, f.ID), true
				}
			}
		}
	}
	return features, found
}

// standing lists the features that a changed shipped file changes: its
// owners, or for a generated file the features that stand for it.
func standing(boards []*Scoreboard, entries []Generated, all []change, name string) []string {
	for i := range entries {
		g := &entries[i]
		switch {
		case g.isPin(name):
			return g.StandsFor
		case !matchPattern(g.Files, name):
			continue
		case slices.ContainsFunc(all, func(c change) bool { return g.isSource(c.path) }):
			return nil // the owners of the sources are the changed features
		}
		return g.StandsFor
	}
	var out []string
	for _, s := range boards {
		out = append(out, s.owners(name)...)
	}
	return out
}

func linkedTo(boards []*Scoreboard, changed []string) []string {
	found := map[string]bool{}
	for _, s := range boards {
		for _, id := range changed {
			for _, l := range s.linked(id) {
				found[l] = !slices.Contains(changed, l)
			}
		}
	}
	return slices.DeleteFunc(slices.Sorted(maps.Keys(found)), func(id string) bool { return !found[id] })
}

// missingComparisons lists the actions of the changed features, and of those
// that measure their speed, without a comparison for the content. main can be
// nil.
func missingComparisons(now, main *Scoreboard, changed []string, content string) []string {
	need := map[string]bool{}
	for _, s := range []*Scoreboard{now, main} {
		if s == nil {
			continue
		}
		for _, id := range changed {
			need[id] = true
			if f := s.feature(id); f != nil {
				for _, by := range f.ScoredBy {
					need[by] = true
				}
			}
		}
	}
	var out []string
	for _, id := range slices.Sorted(maps.Keys(need)) {
		f := now.feature(id)
		if f == nil {
			continue
		}
		for _, a := range f.Speed {
			if a.Scenario != "" && a.NotMeasured == "" && !now.Results[id].comparedFor(a.ID, content, main.has(id, a.ID)) {
				out = append(out, id+"/"+a.ID)
			}
		}
	}
	return out
}
