package scoreboard

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// inspector compares the rows with the tree: spec pages, shipped files and
// the checks the rows name.
type inspector struct {
	tree     *Tree
	board    *Scoreboard
	shipped  []string
	pages    map[string]*page
	forms    *forms
	features map[string]*Feature
	rows     map[itemKey][]string // features that have the item as a requirement
	excused  *excuses
	findings []Finding
}

// itemKey names one item of a page.
type itemKey struct {
	kind string // "rule", "criterion" or "statement"
	page string
	line int
}

// inspect loads the scoreboard of a tree and collects the findings of 25.1.
func inspect(t *Tree) (*inspector, error) {
	board, findings, err := load(t)
	if err != nil {
		return nil, err
	}
	c := &inspector{
		tree: t, board: board, findings: findings,
		pages: map[string]*page{}, features: map[string]*Feature{}, rows: map[itemKey][]string{},
	}
	if len(findings) > 0 {
		return c, nil
	}
	if c.forms, err = newForms(t); err != nil {
		return nil, err
	}
	if c.shipped, err = shippedFiles(t, board.Generated); err != nil {
		return nil, err
	}
	for _, f := range board.Features {
		if c.features[f.ID] != nil {
			c.rowFinding(f, "", "two features have this id")
		}
		c.features[f.ID] = f
	}
	for _, f := range board.Features {
		c.feature(f)
	}
	for _, g := range board.Generated {
		c.generated(g)
	}
	c.excused = c.unscored()
	c.strays()
	c.files()
	c.items()
	sortFindings(c.findings)
	c.findings = slices.CompactFunc(c.findings, func(a, b Finding) bool { return a.String() == b.String() })
	return c, nil
}

func (c *inspector) find(file string, line int, format string, args ...any) {
	c.findings = append(c.findings, Finding{Rule: ruleRows, File: file, Line: line, Message: fmt.Sprintf(format, args...)})
}

func (c *inspector) rowFinding(f *Feature, item, format string, args ...any) {
	c.findings = append(c.findings, Finding{Rule: ruleRows, File: f.file(), Feature: f.ID, Item: item, Message: fmt.Sprintf(format, args...)})
}

// page returns a parsed page, or nil when the tree does not hold it.
func (c *inspector) page(name string) *page {
	if p, ok := c.pages[name]; ok {
		return p
	}
	var p *page
	if b, err := c.tree.Read(name); err == nil && path.Ext(name) == ".md" {
		p = parsePage(name, string(b))
	}
	c.pages[name] = p
	return p
}

// isSpec reports whether rule 5 asks for the rules of the page, as far as its
// name says so.
func isSpec(name string) bool {
	return path.Dir(name) == "docs/spec" && path.Ext(name) == ".md" &&
		path.Base(name) != "README.md" && !strings.HasSuffix(name, "technical-design.md")
}

// scored reports whether the rules and criteria of the page are requirements.
func (p *page) scored() bool {
	return isSpec(p.path) && strings.HasSuffix(p.status, "implemented")
}

var (
	featureIDRE = regexp.MustCompile(`^[a-z]+\.[a-z0-9]+(-[a-z0-9]+)*$`)
	itemIDRE    = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	linkKinds   = []string{"calls", "shares-store", "shares-protocol", "shares-ui"}
	statistics  = []string{"p95", "median", "max"}
)

func (c *inspector) feature(f *Feature) {
	if !strings.HasPrefix(f.ID, f.table+".") {
		c.rowFinding(f, "", "the id has to start with %q in this file", f.table+".")
	} else if !featureIDRE.MatchString(f.ID) {
		c.rowFinding(f, "", "an id is lower-case words and digits joined by hyphens")
	}
	if f.Name == "" || f.What == "" {
		c.rowFinding(f, "", `needs "name" and "what"`)
	}
	if len(f.Paths) == 0 {
		c.rowFinding(f, "", `needs "paths"`)
	}
	for _, p := range f.Paths {
		if len(c.tree.match(p)) == 0 {
			c.rowFinding(f, "", `"paths" has %s, which matches no file; remove it`, p)
		}
	}
	if f.Requirements == nil {
		c.rowFinding(f, "", `needs "requirements"`)
	}
	seen := map[string]bool{}
	for i := range f.Requirements {
		r := &f.Requirements[i]
		if seen[r.ID] {
			c.rowFinding(f, "", "two requirements have the id %s", r.ID)
		}
		seen[r.ID] = true
		c.requirement(f, r)
	}
	c.speed(f)
	for _, l := range f.Links {
		c.link(f, l)
	}
}

func (c *inspector) requirement(f *Feature, r *Requirement) {
	if !itemIDRE.MatchString(r.ID) {
		c.rowFinding(f, r.ID, "an id is lower-case words and digits joined by hyphens")
	}
	key, problem := c.resolve(r.Ref)
	if problem != "" {
		c.rowFinding(f, r.ID, "%s", problem)
	}
	if key != (itemKey{}) {
		c.rows[key] = append(c.rows[key], f.ID)
	}
	automatic := slices.ContainsFunc(r.Checks, func(k Check) bool { return k.Manual == "" })
	switch {
	case r.NotBuilt != "":
		if len(r.Checks) > 0 || r.Missing != "" {
			c.rowFinding(f, r.ID, `"not_built" stands alone, without "checks" and "missing"`)
		}
		if len(strings.Fields(plainText(r.NotBuilt))) < shortestQuote {
			c.rowFinding(f, r.ID, `"not_built" quotes at least %d words of "Current state", not %q`, shortestQuote, r.NotBuilt)
		} else if p := c.page(r.Page); p != nil && !strings.Contains(p.currentState, plainText(r.NotBuilt)) {
			c.rowFinding(f, r.ID, `"Current state" of %s does not say %q`, r.Page, r.NotBuilt)
		}
	case len(r.Checks) == 0 && r.Missing == "":
		c.rowFinding(f, r.ID, `needs "checks", "missing" or "not_built"`)
	case !automatic && r.Missing == "":
		c.rowFinding(f, r.ID, `a check that a person starts proves nothing; say what is "missing"`)
	}
	for _, k := range r.Checks {
		for _, problem := range c.forms.problems(k) {
			c.rowFinding(f, r.ID, "%s", problem)
		}
	}
}

// shortestQuote is how many words "not_built" has at least, so that it says
// something about the requirement.
const shortestQuote = 4

func (c *inspector) speed(f *Feature) {
	switch {
	case len(f.Speed) == 0 && f.NoSpeed == "":
		c.rowFinding(f, "", `needs "speed" or "no_speed" with the reason`)
	case len(f.Speed) > 0 && (f.NoSpeed != "" || len(f.ScoredBy) > 0):
		c.rowFinding(f, "", `has "speed", so "no_speed" and "scored_by" have to go`)
	}
	for _, id := range f.ScoredBy {
		switch by := c.features[id]; {
		case by == nil:
			c.rowFinding(f, "", `"scored_by" names %s, which is no feature`, id)
		case len(by.Speed) == 0:
			c.rowFinding(f, "", `"scored_by" names %s, which has no "speed"`, id)
		}
	}
	seen := map[string]bool{}
	for _, a := range f.Speed {
		if seen[a.ID] {
			c.rowFinding(f, "", "two actions have the id %s", a.ID)
		}
		seen[a.ID] = true
		c.action(f, a)
	}
}

func (c *inspector) action(f *Feature, a Action) {
	if !itemIDRE.MatchString(a.ID) {
		c.rowFinding(f, a.ID, "an id is lower-case words and digits joined by hyphens")
	}
	if a.Action == "" || a.TargetMS <= 0 {
		c.rowFinding(f, a.ID, `needs "action" and a "target_ms" above 0`)
	}
	if !slices.Contains(statistics, a.Statistic) {
		c.rowFinding(f, a.ID, `"statistic" is p95, median or max, not %q`, a.Statistic)
	}
	if !c.tree.Has(a.Source) {
		c.rowFinding(f, a.ID, `"source" names %s, which does not exist`, a.Source)
	}
	if a.Data != "" && len(c.tree.match(a.Data+"/**")) == 0 {
		c.rowFinding(f, a.ID, `"data" names %s, which is no directory with files`, a.Data)
	}
	switch {
	case a.Scenario == "" && a.NotMeasured == "":
		c.rowFinding(f, a.ID, `needs "scenario", or "not_measured" with the reason`)
	case a.Scenario != "" && !c.tree.Has(a.Scenario):
		c.rowFinding(f, a.ID, `"scenario" names %s, which does not exist`, a.Scenario)
	case a.Scenario != "":
		c.scenario(a.Scenario)
	}
}

var importRE = regexp.MustCompile(`(?m)(?:^\s*import\s+|\bfrom\s+|\bimport\s*\(\s*)["']([^"']+)["']`)

// scenario checks that what a scenario imports is covered by its content
// hash.
func (c *inspector) scenario(name string) {
	if !strings.HasPrefix(name, scenarioDir) {
		c.find(name, 0, "a scenario lies under %s", scenarioDir)
	}
	b, err := c.tree.Read(name)
	if err != nil {
		c.find(name, 0, "%v", err)
		return
	}
	for _, m := range importRE.FindAllStringSubmatch(string(b), -1) {
		target := path.Join(path.Dir(name), m[1])
		if strings.HasPrefix(m[1], "node:") || strings.HasPrefix(m[1], ".") && isScenarioCode(target) {
			continue
		}
		c.find(name, 0, "imports %s. A scenario imports only files under %s and %s", m[1], scenarioDir, scenarioLib)
	}
}

const (
	scenarioDir = "scripts/scoreboard/"
	scenarioLib = "scripts/lib/"
)

func isScenarioCode(name string) bool {
	return strings.HasPrefix(name, scenarioDir) || strings.HasPrefix(name, scenarioLib)
}

func (c *inspector) link(f *Feature, l Link) {
	if c.features[l.To] == nil || l.To == f.ID {
		c.rowFinding(f, "", "a link names %s, which is no feature", l.To)
		return
	}
	if !slices.Contains(linkKinds, l.Kind) {
		c.rowFinding(f, "", "the kind of the link to %s is one of %s, not %q", l.To, strings.Join(linkKinds, ", "), l.Kind)
	}
	if !c.tree.Has(l.File) {
		c.rowFinding(f, "", "the link to %s names %s, which does not exist", l.To, l.File)
	}
}

func (c *inspector) generated(g Generated) {
	for _, field := range []struct {
		name     string
		patterns []string
		problem  string
	}{
		{"files", []string{g.Files}, "matches no file"},
		{"sources", g.Sources, "matches no file"},
		{"pins", g.Pins, "does not exist"},
		{"records", g.Records, "does not exist"},
	} {
		for _, p := range field.patterns {
			if len(c.tree.match(p)) == 0 {
				c.find(generatedFile, 0, "%s: %q has %s, which %s", g.Files, field.name, p, field.problem)
			}
		}
	}
	for _, r := range g.Records {
		if !matchPattern(g.Files, r) {
			c.find(generatedFile, 0, `%s: "records" has %s, which is not one of these files`, g.Files, r)
		}
	}
	if len(g.StandsFor) == 0 {
		c.find(generatedFile, 0, `%s: "stands_for" needs a feature`, g.Files)
	}
	for _, id := range g.StandsFor {
		if c.features[id] == nil {
			c.find(generatedFile, 0, `%s: "stands_for" names %s, which is no feature`, g.Files, id)
		}
	}
}

// resolve finds the item of a page that a reference names, and says what is
// wrong with the reference. An item whose words differ is still the one that
// is meant.
func (c *inspector) resolve(r Ref) (itemKey, string) {
	p := c.page(r.Page)
	if p == nil {
		return itemKey{}, r.Page + " does not exist"
	}
	if r.Starts == "" || (r.Under == "") == (r.Criterion == "") || r.Criterion != "" && r.Rule != "" {
		return itemKey{}, `name the item by "under" and "rule", by "criterion", or by "under" alone, each with "starts"`
	}
	if r.Rule == "" && r.Criterion == "" {
		return p.findStatement(r)
	}
	return p.findNumbered(r)
}

// findNumbered finds a rule or a criterion.
func (p *page) findNumbered(r Ref) (itemKey, string) {
	switch {
	case !isSpec(p.path) || p.status == "":
		return itemKey{}, p.path + " is not a spec page with a status line"
	case !p.scored():
		return itemKey{}, fmt.Sprintf("%s is %s, so its rules and criteria are not scored", p.path, p.status)
	}
	kind, items, number := "rule", p.rules, r.Rule
	if r.Criterion != "" {
		kind, items, number = "criterion", p.criteria, r.Criterion
	}
	i := slices.IndexFunc(items, func(it item) bool {
		return it.number == number && (kind == "criterion" || it.under == r.Under)
	})
	switch {
	case i < 0 && kind == "criterion":
		return itemKey{}, fmt.Sprintf("%s has no criterion %q", p.path, r.Criterion)
	case i < 0 && p.headings[r.Under] == 0:
		return itemKey{}, fmt.Sprintf("%s has no heading %q", p.path, r.Under)
	case i < 0:
		return itemKey{}, fmt.Sprintf("%s has no rule %s under %q", p.path, r.Rule, r.Under)
	case !strings.HasPrefix(items[i].text, r.Starts):
		return itemKey{kind, p.path, items[i].line}, fmt.Sprintf("%s does not start with %q. It says %q", r, r.Starts, firstWords(items[i].text))
	}
	return itemKey{kind, p.path, items[i].line}, ""
}

func (p *page) findStatement(r Ref) (itemKey, string) {
	switch {
	case isSpec(p.path):
		return itemKey{}, p.path + ` is a spec page: name the "rule" or the "criterion"`
	case p.headings[r.Under] == 0:
		return itemKey{}, fmt.Sprintf("%s has no heading %q", p.path, r.Under)
	case p.headings[r.Under] > 1:
		return itemKey{}, fmt.Sprintf("%s has the heading %q %d times", p.path, r.Under, p.headings[r.Under])
	}
	var hits []item
	for _, it := range p.statements[r.Under] {
		if strings.HasPrefix(it.text, r.Starts) {
			hits = append(hits, it)
		}
	}
	switch len(hits) {
	case 0:
		return itemKey{}, fmt.Sprintf("no statement under %q of %s starts with %q", r.Under, p.path, r.Starts)
	case 1:
		return itemKey{"statement", p.path, hits[0].line}, ""
	}
	return itemKey{}, fmt.Sprintf("%q fits %d statements under %q of %s; quote more words", r.Starts, len(hits), r.Under, p.path)
}

// firstWords is the start of a text, long enough to recognize it.
func firstWords(text string) string {
	words := strings.Fields(text)
	return strings.Join(words[:min(len(words), 8)], " ")
}

// excuses are the pages, sections and items on the unscored list.
type excuses struct {
	pages    map[string]bool
	sections map[[2]string]bool
	items    map[itemKey]bool
}

func (e *excuses) cover(k itemKey, under string) bool {
	return e.pages[k.page] || e.sections[[2]string{k.page, under}] || e.items[k]
}

func (c *inspector) unscored() *excuses {
	e := &excuses{map[string]bool{}, map[[2]string]bool{}, map[itemKey]bool{}}
	for _, u := range c.board.Unscored {
		if u.Reason == "" {
			c.find(unscoredFile, 0, `%s needs a "reason"`, u)
		}
		switch {
		case u.Path != "":
			if u.Ref != (Ref{}) {
				c.find(unscoredFile, 0, `%s: "path" stands alone, without "page"`, u.Path)
			}
		case c.page(u.Page) == nil:
			c.find(unscoredFile, 0, "%s does not exist", u.Page)
		case u.Ref == Ref{Page: u.Page}:
			e.pages[u.Page] = true
		case u.Ref == Ref{Page: u.Page, Under: u.Under}:
			if c.page(u.Page).headings[u.Under] != 1 {
				c.find(unscoredFile, 0, "%s has the heading %q %d times", u.Page, u.Under, c.page(u.Page).headings[u.Under])
			}
			e.sections[[2]string{u.Page, u.Under}] = true
		default:
			key, problem := c.resolve(u.Ref)
			if problem != "" {
				c.find(unscoredFile, 0, "%s", problem)
			}
			e.items[key] = true
		}
	}
	return e
}

// strays reports files beside the rows and the results that nothing reads,
// such as one with a misspelled name.
func (c *inspector) strays() {
	for _, name := range c.tree.match(featuresDir + "**") {
		if !slices.ContainsFunc(areas, func(a area) bool {
			return slices.ContainsFunc(a.tables, func(t table) bool { return featuresDir+t.name+".json" == name })
		}) {
			c.find(name, 0, "no table has this name, so nobody reads the file")
		}
	}
	for _, name := range c.tree.match(resultsDir + "**") {
		id, isJSON := strings.CutSuffix(strings.TrimPrefix(name, resultsDir), ".json")
		if !isJSON || c.features[id] == nil {
			c.find(name, 0, "no feature has this id, so nobody reads the file")
		} else if r := c.board.Results[id]; r != nil {
			if problem := r.problem(c.features[id]); problem != "" {
				c.find(name, 0, "%s", problem)
			}
		}
	}
}

// files reports shipped files without an owner, and patterns of the unscored
// list that no file needs.
func (c *inspector) files() {
	needed := map[string]bool{}
	for _, name := range c.shipped {
		if len(c.board.owners(name)) > 0 || slices.ContainsFunc(c.board.Generated, func(g Generated) bool {
			return matchPattern(g.Files, name) || g.isPin(name)
		}) {
			continue
		}
		listed := false
		for _, u := range c.board.Unscored {
			if u.Path != "" && matchPattern(u.Path, name) {
				listed, needed[u.Path] = true, true
			}
		}
		if !listed {
			c.find(name, 0, `this shipped file belongs to no feature. Add it to "paths" of its feature in %s, or to %s with a reason.%s`,
				featuresDir, unscoredFile, c.neighbours(name))
		}
	}
	for _, u := range c.board.Unscored {
		if u.Path != "" && !needed[u.Path] {
			c.find(unscoredFile, 0, "%s matches no shipped file without an owner; remove it", u.Path)
		}
	}
}

// owners are the features whose paths match the file.
func (s *Scoreboard) owners(name string) []string {
	var out []string
	for _, f := range s.Features {
		if matchesAny(f.Paths, name) {
			out = append(out, f.ID)
		}
	}
	return out
}

// neighbours names the owners of the files in the same directory, or of those
// below the nearest directory above that has any.
func (c *inspector) neighbours(name string) string {
	found := map[string]bool{}
	collect := func(beside func(string) bool) {
		for _, f := range c.shipped {
			if beside(f) {
				for _, id := range c.board.owners(f) {
					found[id] = true
				}
			}
		}
	}
	dir := path.Dir(name)
	collect(func(f string) bool { return path.Dir(f) == dir })
	for ; len(found) == 0 && dir != "."; dir = path.Dir(dir) {
		collect(func(f string) bool { return strings.HasPrefix(f, dir+"/") })
	}
	ids := slices.Sorted(maps.Keys(found))
	switch {
	case len(ids) == 0:
		return ""
	case len(ids) > maxNeighbours:
		return fmt.Sprintf(" Files beside it belong to %s and %d others", strings.Join(ids[:maxNeighbours], ", "), len(ids)-maxNeighbours)
	}
	return " Files beside it belong to " + strings.Join(ids, ", ")
}

const maxNeighbours = 6

// askedItem is an item of a page that rule 5 asks for.
type askedItem struct {
	key  itemKey
	ref  Ref
	text string
}

func newAskedItem(kind, page string, it item) askedItem {
	ref := Ref{Page: page, Under: it.under, Starts: firstWords(it.text)}
	switch kind {
	case "rule":
		ref.Rule = it.number
	case "criterion":
		ref.Under, ref.Criterion = "", it.number
	}
	return askedItem{itemKey{kind, page, it.line}, ref, it.text}
}

// asked lists every rule, criterion and statement that has to be in a row or
// on the unscored list.
func (c *inspector) asked() []askedItem {
	var out []askedItem
	add := func(kind, page string, items []item) {
		for _, it := range items {
			out = append(out, newAskedItem(kind, page, it))
		}
	}
	for _, name := range c.tree.files {
		if isSpec(name) && c.page(name).scored() {
			add("rule", name, c.page(name).rules)
			add("criterion", name, c.page(name).criteria)
		}
	}
	for _, s := range c.sections() {
		if p := c.page(s[0]); p != nil {
			add("statement", s[0], p.statements[s[1]])
		}
	}
	return out
}

// sections are the sections of contract pages that a row or the unscored list
// names.
func (c *inspector) sections() [][2]string {
	found := map[[2]string]bool{}
	add := func(r Ref) {
		if r.Under != "" && !isSpec(r.Page) {
			found[[2]string{r.Page, r.Under}] = true
		}
	}
	for _, f := range c.board.Features {
		for _, r := range f.Requirements {
			add(r.Ref)
		}
	}
	for _, u := range c.board.Unscored {
		add(u.Ref)
	}
	return slices.SortedFunc(maps.Keys(found), func(a, b [2]string) int { return slices.Compare(a[:], b[:]) })
}

// items reports pages without a status, numbers used twice, and items that
// are in no row and not excused, or in both.
func (c *inspector) items() {
	repeated := map[itemKey]bool{}
	for _, name := range c.tree.files {
		if !isSpec(name) {
			continue
		}
		p := c.page(name)
		if p.status == "" {
			c.find(name, 0, `the page has no status line. Start it with "Status: implemented", "partly implemented", "planned" or "proposed"`)
		}
		seen := map[[2]string]bool{}
		for _, r := range p.rules {
			k := [2]string{r.under, r.number}
			if seen[k] && p.scored() {
				c.find(name, r.line, "rule %s stands twice under %q; give each rule its own number", r.number, r.under)
				repeated[itemKey{"rule", name, r.line}] = true
			}
			seen[k] = true
		}
	}
	for _, a := range c.asked() {
		inRow, listed := c.rows[a.key], c.excused.cover(a.key, a.ref.Under)
		switch {
		case len(inRow) > 0 && listed:
			c.find(unscoredFile, 0, "%s is also in the row of %s; remove one of the two", a.ref, strings.Join(inRow, ", "))
		case len(inRow) == 0 && !listed && !repeated[a.key]:
			c.find(a.key.page, a.key.line, `%s is in no row. Add it to "requirements" of its feature in %s, with "checks" or "missing": `+"`%s`", a.ref.item(), featuresDir, a.ref.line())
		}
	}
}

// line is the entry to add to a row for an item.
func (r Ref) line() string {
	fields := []string{`"id": "..."`, `"page": ` + strconv.Quote(r.Page)}
	for _, f := range [][2]string{{"under", r.Under}, {"rule", r.Rule}, {"criterion", r.Criterion}, {"starts", r.Starts}} {
		if f[1] != "" {
			fields = append(fields, fmt.Sprintf("%q: %s", f[0], quoteJSON(f[1])))
		}
	}
	return "{" + strings.Join(fields, ", ") + "}"
}

// list prints every item and shipped file that rules 4 and 5 ask for.
func (c *inspector) list() string {
	var lines []string
	for _, f := range c.shipped {
		lines = append(lines, "file\t"+f)
	}
	for _, a := range c.asked() {
		fields := []string{a.key.kind, a.ref.Page}
		switch a.key.kind {
		case "rule":
			fields = append(fields, a.ref.Under, a.ref.Rule)
		case "criterion":
			fields = append(fields, a.ref.Criterion)
		case "statement":
			fields = append(fields, a.ref.Under)
		}
		lines = append(lines, strings.Join(append(fields, strconv.Itoa(a.key.line)), "\t"))
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n") + "\n"
}
