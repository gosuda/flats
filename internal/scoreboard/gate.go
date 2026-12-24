package scoreboard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// acceptable are the rules whose findings a maintainer can accept (rule 31).
var acceptable = []string{ruleProof, ruleCompare, ruleWorse, ruleNoTimes}

// GateReport is the verdict on a pull request.
type GateReport struct {
	Findings []Finding
	Text     string // for the job summary, in Markdown
	code     string // accepts the acceptable findings; "" when there are none
	accepted bool
}

// Passes reports whether every finding is accepted.
func (g *GateReport) Passes() bool {
	return !slices.ContainsFunc(g.Findings, func(f Finding) bool {
		return !g.accepted || !slices.Contains(acceptable, f.Rule)
	})
}

// Gate judges a pull request (rules 24 to 33). The work tree at root is its
// merge into main, main and head are the parents of that merge. accepted
// holds the codes that people with write access commented, one on each line,
// and lines with "# " that the report shows.
func Gate(root, main, head, accepted string) (*GateReport, error) {
	mainTree, err := Commit(root, main)
	if err != nil {
		return nil, err
	}
	merged, err := WorkTree(root)
	if err != nil {
		return nil, err
	}
	now, err := inspect(merged)
	if err != nil {
		return nil, err
	}
	audit, err := now.audit()
	if err != nil {
		return nil, err
	}
	report := &GateReport{Findings: audit.Findings}
	if now.forms == nil { // the rows cannot be read
		report.write(&gate{}, accepted)
		return report, nil
	}
	before, err := earlierRows(mainTree)
	if err != nil {
		return nil, err
	}
	g := &gate{main: before, now: now}
	if g.impact, err = pullRequestImpact(root, main, head, before, now); err != nil {
		return nil, err
	}
	if before != nil {
		g.compare()
	}
	report.Findings = append(report.Findings, g.findings...)
	sortFindings(report.Findings)
	report.write(g, accepted)
	return report, nil
}

// pullRequestImpact looks only at what the pull request itself changes: from
// the point where it left main to its head.
func pullRequestImpact(root, main, head string, before *Scoreboard, now *inspector) (*Impact, error) {
	from, err := mergeBase(root, main, head)
	if err != nil {
		return nil, err
	}
	old, err := Commit(root, from)
	if err != nil {
		return nil, err
	}
	tip, err := Commit(root, head)
	if err != nil {
		return nil, err
	}
	return impact(old, tip, before, now)
}

// gate compares the rows on main with the merged ones.
type gate struct {
	main     *Scoreboard // nil before the scoreboard
	now      *inspector
	impact   *Impact
	findings []Finding
}

func (g *gate) find(rule string, f *Feature, item, message string, values ...string) {
	g.findings = append(g.findings, Finding{Rule: rule, File: f.file(), Feature: f.ID, Item: item, Message: message, Values: values})
}

func (g *gate) compare() {
	for _, old := range g.main.Features {
		f := g.now.features[old.ID]
		if f == nil {
			f = &Feature{ID: old.ID, table: old.table}
		}
		for i := range old.Requirements {
			g.proof(old, f, &old.Requirements[i])
		}
		for i := range old.Speed {
			g.worse(old, f, &old.Speed[i])
		}
		for _, id := range old.ScoredBy {
			if !slices.Contains(f.ScoredBy, id) {
				g.find(ruleWorse, old, "", fmt.Sprintf(`"scored_by" does not name %s any more`, id),
					strings.Join(old.ScoredBy, " "), strings.Join(f.ScoredBy, " "))
			}
		}
	}
	for _, f := range g.now.board.Features {
		old := g.main.feature(f.ID)
		if old == nil {
			if correctness(f).proven == 0 {
				g.find(ruleUnproven, f, "", "the feature is new and has no proven requirement. Name checks that prove at least one")
			}
			old = &Feature{}
		}
		for i := range f.Speed {
			g.times(old, f, &f.Speed[i])
		}
	}
}

// proof checks that a requirement of main is not lost (25.4).
func (g *gate) proof(old, f *Feature, r *Requirement) {
	was, err := json.Marshal(r)
	if err != nil {
		panic(err) // a requirement was read from JSON
	}
	if i := slices.IndexFunc(f.Requirements, func(n Requirement) bool { return n.ID == r.ID }); i >= 0 {
		n := &f.Requirements[i]
		if r.proven() && !samePromise(r.Ref, n.Ref) {
			g.find(ruleProof, old, r.ID, "was proven on main and its row now names another promise. Put the original promise back with the checks that prove it", string(was))
		} else if r.proven() && !n.proven() {
			why := n.Missing
			if n.NotBuilt != "" {
				why = `it is "not_built" now`
			}
			g.find(ruleProof, old, r.ID, fmt.Sprintf("was proven on main and is not any more: %s Name checks that cover the whole rule", sentence(why)), string(was))
		}
		return
	}
	stated := g.stated(r.Ref)
	if len(stated) == 0 {
		return
	}
	switch {
	case r.proven() && !slices.ContainsFunc(stated, func(it statedItem) bool {
		return g.provenElsewhere(it.key)
	}):
		g.find(ruleProof, old, r.ID, fmt.Sprintf("was proven on main and left the rows, but %s still states %s. Put it back with the checks that prove it", r.Page, r.item()), string(was))
	case !r.proven() && !slices.ContainsFunc(stated, func(it statedItem) bool {
		return len(g.now.rows[it.key]) > 0 || g.now.excused.cover(it.key, it.under)
	}):
		g.find(ruleProof, old, r.ID, fmt.Sprintf("left the rows and is not on the unscored list, but %s still states %s", r.Page, r.item()), string(was))
	}
}

// samePromise reports whether two references name the same promise. Numbers,
// headings and criterion labels can move without making it another promise;
// its kind, page and opening words cannot.
func samePromise(a, b Ref) bool {
	kind := func(r Ref) string {
		switch {
		case r.Criterion != "":
			return "criterion"
		case r.Rule != "":
			return "rule"
		default:
			return "statement"
		}
	}
	return kind(a) == kind(b) && a.Page == b.Page && a.Starts == b.Starts
}

type statedItem struct {
	key   itemKey
	under string
}

// stated finds every item of main that the merged page still states by the
// same words, also under another number or a renamed heading or criterion.
func (g *gate) stated(r Ref) []statedItem {
	p := g.now.page(r.Page)
	if p == nil {
		return nil
	}
	if key, problem := g.now.resolve(r); problem == "" {
		return []statedItem{{key, itemUnder(p, key)}}
	}
	var hits []statedItem
	add := func(kind string, it item) {
		if strings.HasPrefix(it.text, r.Starts) {
			hits = append(hits, statedItem{itemKey{kind, r.Page, it.line}, it.under})
		}
	}
	switch {
	case r.Criterion != "":
		if p.scored() {
			for _, it := range p.criteria {
				add("criterion", it)
			}
		}
	case r.Rule != "":
		if p.scored() {
			for _, it := range p.rules {
				add("rule", it)
			}
		}
	default:
		for _, items := range p.statements {
			for _, it := range items {
				add("statement", it)
			}
		}
	}
	return hits
}

func itemUnder(p *page, key itemKey) string {
	var items []item
	switch key.kind {
	case "criterion":
		items = p.criteria
	case "rule":
		items = p.rules
	default:
		for _, statements := range p.statements {
			items = append(items, statements...)
		}
	}
	for _, it := range items {
		if it.line == key.line {
			return it.under
		}
	}
	return ""
}

// provenElsewhere reports whether another requirement proves the item.
func (g *gate) provenElsewhere(key itemKey) bool {
	for _, id := range g.now.rows[key] {
		for _, r := range g.now.features[id].Requirements {
			if k, _ := g.now.resolve(r.Ref); k == key && r.proven() {
				return true
			}
		}
	}
	return false
}

// worse checks an action of main against rule 19 (25.6).
func (g *gate) worse(old, f *Feature, a *Action) {
	n := &Action{}
	var what []string
	if i := slices.IndexFunc(f.Speed, func(n Action) bool { return n.ID == a.ID }); i < 0 {
		what = append(what, "the action was removed")
	} else {
		n = &f.Speed[i]
		if n.TargetMS > a.TargetMS {
			what = append(what, fmt.Sprintf("the target went up from %s to %s", milliseconds(a.TargetMS), milliseconds(n.TargetMS)))
		}
		if n.Statistic != a.Statistic {
			what = append(what, fmt.Sprintf("the statistic changed from %s to %s", a.Statistic, n.Statistic))
		}
		if a.Scenario != "" && n.Scenario == "" {
			what = append(what, "the scenario was removed")
		}
		if a.NotMeasured == "" && n.NotMeasured != "" {
			what = append(what, `the action was measured on main and is "not measured" now`)
		}
	}
	if len(what) > 0 {
		g.find(ruleWorse, old, a.ID, strings.Join(what, "; "), actionValues(old, a), actionValues(f, n))
	}
}

// actionValues are the values an acceptance of a worse row is given for.
func actionValues(f *Feature, a *Action) string {
	return fmt.Sprintf("%v %s %q %q %s", a.TargetMS, a.Statistic, a.Scenario, a.NotMeasured, strings.Join(f.ScoredBy, " "))
}

// times checks that an action that main does not have was measured (25.8).
func (g *gate) times(old, f *Feature, a *Action) {
	if slices.ContainsFunc(old.Speed, func(o Action) bool { return o.ID == a.ID }) || g.now.board.Results[f.ID].hasTimes(a.ID) {
		return
	}
	message := fmt.Sprintf("the action is new and has no times in %s%s.json. When it cannot be measured yet, a maintainer has to accept that", resultsDir, f.ID)
	if a.NotMeasured != "" {
		message += ". The row says: " + sentence(a.NotMeasured)
	}
	g.find(ruleNoTimes, f, a.ID, message, g.impact.Content, a.NotMeasured)
}

// acceptanceCode is computed from the findings that can be accepted and from
// what they were found in.
func acceptanceCode(findings []Finding) string {
	var lines []string
	for _, f := range findings {
		if !slices.Contains(acceptable, f.Rule) {
			continue
		}
		line, err := json.Marshal(append([]string{f.Rule, f.Feature, f.Item, f.Message}, f.Values...))
		if err != nil {
			panic(err) // strings always encode
		}
		lines = append(lines, string(line))
	}
	if len(lines) == 0 {
		return ""
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])[:32]
}

// judging are the files that decide how a pull request is judged (rule 33).
var judging = []string{
	"internal/scoreboard/**", scenarioDir + "**", scenarioLib + "**", unscoredFile, generatedFile, ciFile, ".github/workflows/scoreboard.yml",
}

func (r *GateReport) write(g *gate, accepted string) {
	r.code = acceptanceCode(r.Findings)
	var notes []string
	for line := range strings.Lines(accepted) {
		line = strings.TrimSpace(line)
		if note, ok := strings.CutPrefix(line, "# "); ok {
			notes = append(notes, note)
		} else if line != "" && line == r.code {
			r.accepted = true
		}
	}

	var b strings.Builder
	b.WriteString("# Feature scoreboard\n\n")
	switch n := len(r.Findings); {
	case n == 0 && (g.impact == nil || len(g.impact.Files) == 0):
		b.WriteString("**Passes.** No feature is changed.\n")
	case n == 0:
		b.WriteString("**Passes.**\n")
	case r.Passes():
		fmt.Fprintf(&b, "**Passes.** A person with write access accepted %s.\n", count(n, "finding"))
	default:
		fmt.Fprintf(&b, "**Fails** with %s.\n", count(n, "finding"))
	}
	if g.impact != nil {
		patterns := slices.Clone(judging)
		for _, f := range g.now.board.Features {
			for _, a := range f.Speed {
				if a.Data != "" {
					patterns = append(patterns, a.Data+"/**")
				}
			}
		}
		if changed := slices.DeleteFunc(slices.Clone(g.impact.paths), func(p string) bool { return !matchesAny(patterns, p) }); len(changed) > 0 {
			fmt.Fprintf(&b, "\n> This pull request changes how it is judged. Read these changes before you trust the result: %s\n", codeList(changed))
		}
	}
	r.writeFindings(&b, notes)
	if g.impact != nil {
		g.writeFeatures(&b)
	}
	r.Text = b.String()
}

func (r *GateReport) writeFindings(b *strings.Builder, notes []string) {
	if len(r.Findings) == 0 {
		return
	}
	b.WriteString("\n## Findings\n\n")
	for _, f := range r.Findings {
		fmt.Fprintf(b, "- %s %s\n", f.Rule, escape(f.String()))
	}
	if r.code != "" && !r.accepted {
		b.WriteString("\n")
		if slices.ContainsFunc(r.Findings, func(f Finding) bool { return !slices.Contains(acceptable, f.Rule) }) {
			fmt.Fprintf(b, "Findings of %s, %s, %s and %s have to be fixed. A person with write access can accept the others. They comment", ruleRows, rulePages, ruleChecks, ruleUnproven)
		} else {
			b.WriteString("A person with write access can accept this. They comment")
		}
		fmt.Fprintf(b, " the line below on the pull request and run this check again.\n\n    /scoreboard accept %s\n", r.code)
	}
	for _, n := range notes {
		b.WriteString("\n" + n + "\n")
	}
}

func (g *gate) writeFeatures(b *strings.Builder) {
	if changed := g.impact.Changed(); len(changed) > 0 {
		b.WriteString("\n## Changed features\n\n| Feature | Correctness | Speed | Changed files |\n| --- | --- | --- | --- |\n")
		for _, id := range changed {
			b.WriteString(row(append(g.scores(id), codeList(g.impact.Files[id]))...))
		}
	}
	if len(g.impact.Linked) > 0 {
		b.WriteString("\n## Linked features\n\n| Feature | Correctness | Speed |\n| --- | --- | --- |\n")
		for _, id := range g.impact.Linked {
			b.WriteString(row(g.scores(id)...))
		}
	}
	var manual []string
	for _, id := range slices.Concat(g.impact.Changed(), g.impact.Linked) {
		f := g.now.features[id]
		if f == nil {
			continue
		}
		for _, r := range f.Requirements {
			for _, k := range r.Checks {
				if k.Manual != "" {
					manual = append(manual, fmt.Sprintf("- `%s`: `%s`: %s\n", id, k.Manual, escape(strings.Join(k.Tests, ", "))))
				}
			}
		}
	}
	if len(manual) > 0 {
		b.WriteString("\n## Checks that a person starts\n\n" + strings.Join(slices.Compact(manual), ""))
	}
	if len(g.impact.Without) > 0 {
		fmt.Fprintf(b, "\n## Changed without a comparison\n\nThese files need no speed comparison of their own; the full run before the next release covers them: %s\n", codeList(g.impact.Without))
	}
}

// scores are the name and the scores of a feature, before and after.
func (g *gate) scores(id string) []string {
	var old, now *Feature
	oldCorrect, oldSpeed, correct, fast := "", "", "removed", "removed"
	name := id
	if g.main != nil {
		if old = g.main.feature(id); old != nil {
			name = old.Name
			oldCorrect, oldSpeed = correctness(old).String(), speed(old, g.main.Results[id]).String()
		}
	}
	if now = g.now.features[id]; now != nil {
		name = now.Name
		correct, fast = correctness(now).String(), speed(now, g.now.board.Results[id]).String()
	}
	return []string{fmt.Sprintf("%s (`%s`)", cell(name), id), fromTo(oldCorrect, correct), fromTo(oldSpeed, fast)}
}

func fromTo(old, now string) string {
	if old == "" || old == now {
		return now
	}
	return old + " → " + now
}

func codeList(names []string) string {
	return "`" + strings.Join(names, "`, `") + "`"
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}
