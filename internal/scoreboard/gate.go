package scoreboard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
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
	rows, unreadable, err := earlierRows(mainTree)
	if err != nil {
		return nil, err
	}
	g := &gate{main: rows, before: &inspector{tree: mainTree, pages: map[string]*page{}}, now: now, unread: map[string]bool{}, taken: map[string]bool{}}
	for _, f := range unreadable {
		if err := g.unreadable(f); err != nil {
			return nil, err
		}
	}
	if g.impact, err = pullRequestImpact(root, main, head, rows, now); err != nil {
		return nil, err
	}
	if rows != nil {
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
	before   *inspector  // the pages of main, and nothing else of it
	now      *inspector
	impact   *Impact
	unread   map[string]bool // files of main that cannot be read
	texts    map[string]bool // what the items of main say, for stoodOnMain
	taken    map[string]bool // requirements that stand in for a lost proof
	reworded []string        // lines about proven items with new words
	findings []Finding
}

// unreadable reports rows of main that nothing can be compared with. A
// maintainer has to accept that, for what the pull request puts there.
func (g *gate) unreadable(f Finding) error {
	g.unread[f.File] = true
	now := "removed"
	if g.now.tree.Has(f.File) {
		b, err := g.now.tree.Read(f.File)
		if err != nil {
			return err
		}
		now = string(b)
	}
	g.findings = append(g.findings, Finding{
		Rule: ruleProof, File: f.File,
		Message: "cannot be read on main, so nobody can see whether a proof is lost: " + f.Message,
		Values:  []string{now},
	})
	return nil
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
		if old == nil && g.unread[f.file()] {
			continue
		}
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
	lost := func(format string, args ...any) {
		g.find(ruleProof, old, r.ID, fmt.Sprintf(format, args...), string(was))
	}
	var now *Requirement
	left := "left the rows"
	if i := slices.IndexFunc(f.Requirements, func(n Requirement) bool { return n.ID == r.ID }); i >= 0 {
		now, left = &f.Requirements[i], "names another item now"
	}
	if now != nil && r.proven() && !now.proven() {
		why := now.Missing
		if now.NotBuilt != "" {
			why = `it is "not_built" now`
		}
		lost("was proven on main and is not any more: %s Name checks that cover the whole rule", sentence(why))
		return
	}

	said := g.before.says(r.Ref)
	places := g.stated(r.Ref, said)
	if !r.proven() {
		if len(places) > 0 && !slices.ContainsFunc(places, func(p askedItem) bool {
			return len(g.now.rows[p.key]) > 0 || g.now.excused.cover(p.key, p.ref.Under)
		}) {
			lost("%s and is not on the unscored list, but %s still states %s", left, places[0].ref.Page, places[0].ref.item())
		}
		return
	}
	switch i := g.proved(places, old, r); {
	case i >= 0:
		if places[i].text != said {
			g.newWords(old, r, places[i].ref)
		}
	case len(places) > 0:
		lost("was proven on main and %s, but %s still states %s. Put it back with the checks that prove it", left, places[0].ref.Page, places[0].ref.item())
	case now != nil && !g.stoodOnMain(now.Ref, said):
		if g.now.says(now.Ref) != said {
			g.newWords(old, r, now.Ref)
		}
	default:
		lost("was proven on main and %s, and no page says %q any more. If the item has new words, keep the id, with checks that prove them. If it was dropped, a maintainer has to accept that", left, firstWords(said))
	}
}

// newWords notes a proven item that does not say the same as on main.
func (g *gate) newWords(f *Feature, r *Requirement, now Ref) {
	g.reworded = append(g.reworded, fmt.Sprintf("- `%s/%s`: %s\n", f.ID, r.ID, escape(now.quoted())))
}

// stated finds an item of main on the merged pages. The same words on its page
// come first, under any number, name or heading. Next comes its old place,
// where an item with the same first words may go on in another way. Last come
// the same words on a page that did not say them on main, also when that page
// is not scored.
func (g *gate) stated(r Ref, said string) []askedItem {
	key, problem := g.now.resolve(r)
	there := askedItem{key, r, g.now.says(r)}
	if problem == "" && there.text == said {
		return []askedItem{there}
	}
	if found := g.now.saying(r.Page, r, said); len(found) > 0 {
		return found
	}
	if problem == "" {
		return []askedItem{there}
	}
	var out []askedItem
	for _, name := range g.now.tree.match("**.md") {
		if len(g.before.saying(name, r, said)) == 0 {
			out = append(out, g.now.saying(name, r, said)...)
		}
	}
	return out
}

// says is the text of the item that a reference names, or "" when it names
// none.
func (c *inspector) says(r Ref) string {
	key, problem := c.resolve(r)
	if problem != "" {
		return ""
	}
	_, items := c.page(r.Page).like(r)
	return items[slices.IndexFunc(items, func(it item) bool { return it.line == key.line })].text
}

// saying finds the items of a page that say the text and are of the kind that
// r names. Without a text, because main does not hold the item that r names,
// the first words decide.
func (c *inspector) saying(name string, r Ref, text string) []askedItem {
	p := c.page(name)
	if p == nil {
		return nil
	}
	var out []askedItem
	kind, items := p.like(r)
	for _, it := range items {
		if it.text == text || text == "" && strings.HasPrefix(it.text, r.Starts) {
			out = append(out, newAskedItem(kind, name, it))
		}
	}
	return out
}

// like lists the items of a page that are of the kind that r names.
func (p *page) like(r Ref) (kind string, items []item) {
	switch {
	case r.Rule != "":
		return "rule", p.rules
	case r.Criterion != "":
		return "criterion", p.criteria
	}
	for _, under := range slices.Sorted(maps.Keys(p.statements)) {
		items = append(items, p.statements[under]...)
	}
	return "statement", items
}

// proved finds the first place that r, a requirement of the feature old, still
// proves, or else one that another requirement proves in its place. It is -1
// when there is none. A requirement that was proven on main already takes no
// other's place: it covered its own part of the item there, or another item.
// Any other one takes the place of one lost proof only, because each feature
// proved its own part.
func (g *gate) proved(places []askedItem, old *Feature, r *Requirement) int {
	at, name := -1, ""
	for i, p := range places {
		for _, id := range g.now.rows[p.key] {
			for _, n := range g.now.features[id].Requirements {
				if k, _ := g.now.resolve(n.Ref); k != p.key || !n.proven() {
					continue
				}
				if id == old.ID && n.ID == r.ID {
					return i
				}
				if other := id + "/" + n.ID; at < 0 && !g.provenOnMain(id, n.ID) && !g.taken[other] {
					at, name = i, other
				}
			}
		}
	}
	if at >= 0 {
		g.taken[name] = true
	}
	return at
}

func (g *gate) provenOnMain(feature, id string) bool {
	f := g.main.feature(feature)
	return f != nil && slices.ContainsFunc(f.Requirements, func(r Requirement) bool { return r.ID == id && r.proven() })
}

// stoodOnMain reports whether a page of main that has rows already said what
// r names in the merge, as another item than the one that said the text.
func (g *gate) stoodOnMain(r Ref, said string) bool {
	if g.texts == nil {
		g.texts = map[string]bool{}
		for _, f := range g.main.Features {
			for _, old := range f.Requirements {
				if p := g.before.page(old.Page); p != nil {
					_, items := p.like(old.Ref)
					for _, it := range items {
						g.texts[it.text] = true
					}
				}
			}
		}
	}
	text := g.now.says(r)
	return text != said && g.texts[text]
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
		line, err := json.Marshal(append([]string{f.Rule, f.File, f.Feature, f.Item, f.Message}, f.Values...))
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
// go.mod is not among them: the report lists a change of it by itself.
var judging = []string{
	"internal/scoreboard/**", "internal/doccheck/**", scenarioDir + "**", scenarioLib + "**", unscoredFile, generatedFile,
	ciFile, ".github/workflows/scoreboard.yml", ".github/actions/**", "scripts/ci-*",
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
	if changed := g.judgedBy(); len(changed) > 0 {
		fmt.Fprintf(&b, "> This pull request changes how it is judged. Read these changes before you trust the result: %s\n\n", codeList(changed))
	}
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
	r.writeFindings(&b, notes)
	if len(g.reworded) > 0 {
		b.WriteString("\n## Proven, with new words\n\nThese do not say the same as on `main`. Make sure that their checks prove the new words.\n\n" + strings.Join(g.reworded, ""))
	}
	if g.impact != nil {
		g.writeFeatures(&b)
	}
	r.Text = b.String()
}

// judgedBy are the changed files that decide the verdict on the pull request.
func (g *gate) judgedBy() []string {
	if g.impact == nil {
		return nil
	}
	patterns := slices.Clone(judging)
	for _, s := range []*Scoreboard{g.main, g.now.board} {
		if s == nil {
			continue
		}
		for _, f := range s.Features {
			for _, a := range f.Speed {
				if a.Data != "" {
					patterns = append(patterns, a.Data+"/**")
				}
			}
		}
	}
	return slices.DeleteFunc(slices.Clone(g.impact.paths), func(p string) bool { return !matchesAny(patterns, p) })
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
		fmt.Fprintf(b, " the line below on the pull request and run this check again.\n\n```text\n/scoreboard accept %s\n```\n", r.code)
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
					manual = append(manual, fmt.Sprintf("- `%s`: %s: %s\n", id, codeList([]string{k.Manual}), escape(strings.Join(k.Tests, ", "))))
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

// codeSafe replaces what would end a code span, a table cell or a line.
var codeSafe = strings.NewReplacer("`", `\x60`, "|", `\x7c`, "\n", `\n`, "\r", `\r`)

func codeList(names []string) string {
	spans := make([]string, len(names))
	for i, n := range names {
		spans[i] = "`" + codeSafe.Replace(n) + "`"
	}
	return strings.Join(spans, ", ")
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}
