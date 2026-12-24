package scoreboard

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strings"
)

// webJob is the job that runs the Node tests of the document editor, and
// webPackage names them.
const (
	webJob     = "docs-web"
	webPackage = "internal/apps/docs/_web/package.json"
)

// forms checks that what a check names exists.
type forms struct {
	tree  *Tree
	jobs  map[string]string          // text of each job of ci.yml
	web   string                     // pattern of the test files of webJob
	tests map[string]map[string]bool // Go tests by package directory
}

func newForms(t *Tree) (*forms, error) {
	f := &forms{tree: t, tests: map[string]map[string]bool{}}
	ci, err := t.Read(ciFile)
	if err != nil {
		return nil, err
	}
	f.jobs = ciJobs(string(ci))
	b, err := t.Read(webPackage)
	if err != nil {
		return nil, err
	}
	var web struct {
		Scripts struct {
			Test string `json:"test"`
		} `json:"scripts"`
	}
	if err := json.Unmarshal(b, &web); err != nil {
		return nil, fmt.Errorf("%s: %w", webPackage, err)
	}
	pattern, ok := strings.CutPrefix(web.Scripts.Test, "node --test ")
	if !ok || strings.Contains(pattern, " ") {
		return nil, fmt.Errorf(`%s: "test" is %q; the scoreboard reads only "node --test <pattern>"`, webPackage, web.Scripts.Test)
	}
	f.web = path.Join(path.Dir(webPackage), pattern)
	return f, nil
}

var jobRE = regexp.MustCompile(`^  ([A-Za-z0-9_-]+):\s*$`)

// ciJobs splits a workflow into the text of its jobs.
func ciJobs(src string) map[string]string {
	jobs := map[string]string{}
	inJobs, name := false, ""
	for line := range strings.Lines(src) {
		switch m := jobRE.FindStringSubmatch(line); {
		case strings.TrimSpace(line) == "jobs:":
			inJobs = true
		case inJobs && m != nil:
			name = m[1]
			jobs[name] = ""
		case name != "":
			jobs[name] += line
		}
	}
	return jobs
}

// problems says what is wrong with a check.
func (f *forms) problems(k Check) []string {
	named := 0
	for _, form := range []string{k.Go, k.Node, k.Script, k.Manual} {
		if form != "" {
			named++
		}
	}
	if named != 1 {
		return []string{`a check has exactly one of "go", "node", "script" and "manual"`}
	}
	var out []string
	if k.Job != "" && !f.hasJob(k.Job) {
		out = append(out, ciFile+" has no job "+k.Job)
	}
	switch {
	case k.Go != "":
		out = append(out, f.goProblems(k)...)
	case k.Node != "":
		out = append(out, f.nodeProblems(k)...)
	case k.Script != "":
		out = append(out, f.scriptProblems(k)...)
	case len(k.Skips) > 0 || len(k.Prints) > 0 || k.Via != nil || k.Job != "":
		out = append(out, `a manual check has only "tests"`)
	}
	return out
}

func (f *forms) hasJob(name string) bool {
	_, ok := f.jobs[name]
	return ok
}

func (f *forms) goProblems(k Check) []string {
	if len(k.Prints) > 0 || k.Via != nil {
		return []string{`a Go check has only "tests", "skips" and "job"`}
	}
	if len(k.Tests) == 0 {
		return []string{k.Go + `: name its "tests"`}
	}
	var out []string
	for _, name := range k.Tests {
		out = append(out, f.goTest(k.Go, name)...)
	}
	for name, reason := range k.Skips {
		if reason == "" {
			out = append(out, fmt.Sprintf(`"skips" needs a reason for %s`, name))
		}
	}
	return out
}

// goTest checks that the package has the test. The name of a subtest is only
// known when it runs.
func (f *forms) goTest(pkg, name string) []string {
	tests, err := f.goTests(path.Clean(pkg))
	if err != nil {
		return []string{err.Error()}
	}
	if top, _, _ := strings.Cut(name, "/"); !tests[top] {
		return []string{fmt.Sprintf("%s has no test %s", pkg, top)}
	}
	return nil
}

// goTests lists the tests of a package, also those behind build tags.
func (f *forms) goTests(dir string) (map[string]bool, error) {
	if tests, ok := f.tests[dir]; ok {
		return tests, nil
	}
	tests := map[string]bool{}
	for _, name := range f.tree.dirs[dir] {
		if !strings.HasSuffix(name, "_test.go") {
			continue
		}
		b, err := f.tree.Read(path.Join(dir, name))
		if err != nil {
			return nil, err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path.Join(dir, name), b, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, d := range file.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") {
				tests[fn.Name.Name] = true
			}
		}
	}
	f.tests[dir] = tests
	return tests, nil
}

var (
	jsString   = `(?:'(?:\\.|[^'\\\n])*'|"(?:\\.|[^"\\\n])*"|\x60(?:\\.|[^\x60\\])*\x60)`
	jsClass    = `\[(?:\\.|[^\]\\\n])*\]`
	nodeRunner = `\b(?:test|it|describe|suite)`
	skipWord   = `\b(?:skip|todo|only)\b`
	// nodeSkipRE finds what can leave a case out: test.skip or t.skip, called
	// or handed on; an option of a case or of a group; and a name that is taken
	// out of the runner.
	nodeSkipRE = regexp.MustCompile(`\b(?:test|it|describe|suite|t|ctx|context)\s*(?:\??\.\s*|(?:\?\.\s*)?\[\s*['"\x60])` + skipWord +
		`|` + nodeRunner + `\s*\(\s*` + jsString + `\s*,\s*\{[^{}]*` + skipWord +
		`|\{[^{}]*` + skipWord + `[^{}]*\}\s*(?:from|=)\s*(?:` + nodeRunner + `\b|[^\n;]*\bnode:test\b)`)
	// A group can leave out every case in it, so its title and its options have
	// to be written out like those of a case. It has no other name: outside its
	// calls, its own name stands only in a list of imported names.
	nodeGroupRE  = regexp.MustCompile(`\b(?:describe|suite)\b`)
	plainGroupRE = regexp.MustCompile(`^\s*(?:[,}]|\(\s*` + jsString + afterTitle + `)`)
	// jsCommentRE also finds strings and regular expressions, so that a sign of
	// a comment in one of them starts none. A regular expression stands behind
	// a sign that no value ends with.
	jsCommentRE = regexp.MustCompile(`(?s)` + jsString + `|//[^\n]*|/\*.*?\*/` +
		`|(?:[=(,:\[!&|?{};>]|\breturn\b)\s*/(?:\\.|` + jsClass + `|[^/\\\n\[*])(?:\\.|` + jsClass + `|[^/\\\n\[])*/`)
	jsEscapeRE = regexp.MustCompile(`(?s)\\(.)`)
	// Before the title of a case stands only its call, or a loop that repeats
	// it. After the title comes the function, or options that are written out.
	beforeTitle = `(?m)^[ \t]*(?:for \([^\n]*\) )?(?:await )?(?:test|it)\(\s*`
	afterTitle  = `\s*,\s*(?:\{[^{}.\[]*\}\s*,\s*)?(?:async\b\s*)?(?:\([^()]*\)\s*=>|function\b|\w+\s*=>)`

	viaProblem   = `"via" needs "go" and "test", or "job": "` + webJob + `"`
	skipsProblem = ` uses skip, todo or only, or describe or suite without a title and options that are written out, so nobody would notice a skipped case. Name the Go test that starts it as a "go" check, or say what is "missing"`
)

func (f *forms) nodeProblems(k Check) []string {
	if len(k.Skips) > 0 || len(k.Prints) > 0 || k.Job != "" {
		return []string{`a Node check has only "tests" and "via"`}
	}
	b, err := f.tree.Read(k.Node)
	if err != nil {
		return []string{k.Node + " does not exist"}
	}
	var out []string
	// A skip counts in a string, too: a sign that is misread as the start of one
	// must not hide it. A group counts in a template string, which can hold code
	// and has more than one line.
	all := strip(string(b), func(string) bool { return false })
	code := strip(string(b), func(s string) bool { return s[0] != '`' })
	if nodeSkipRE.MatchString(all) || slices.ContainsFunc(nodeGroupRE.FindAllStringIndex(code, -1), func(at []int) bool {
		return !plainGroupRE.MatchString(code[at[1]:])
	}) {
		out = append(out, k.Node+skipsProblem)
	}
	if len(k.Tests) == 0 {
		out = append(out, k.Node+`: name its "tests"`)
	}
	// A string with lines of its own may hold what looks like a case.
	src := strip(string(b), func(s string) bool { return strings.Contains(s, "\n") })
	src = jsEscapeRE.ReplaceAllString(src, "$1")
	for _, title := range k.Tests {
		if !hasCase(src, title) {
			out = append(out, fmt.Sprintf("%s has no case test(%q, …) that starts a line and has its function, or plain options, after the title", k.Node, title))
		}
	}
	switch v := k.Via; {
	case v == nil:
		out = append(out, viaProblem)
	case v.Go != "" && v.Test != "" && v.Job == "":
		out = append(out, f.goTest(v.Go, v.Test)...)
	case v.Go != "" || v.Test != "" || v.Job != webJob:
		out = append(out, viaProblem)
	case !matchPattern(f.web, k.Node):
		out = append(out, fmt.Sprintf("%s does not run %s; it runs %s", webJob, k.Node, f.web))
	}
	return out
}

// strip takes the comments out of a source, and empties the strings for which
// empty reports true.
func strip(src string, empty func(s string) bool) string {
	return jsCommentRE.ReplaceAllStringFunc(src, func(s string) string {
		switch s[0] {
		case '/':
			return ""
		case '\'', '"', '`':
			if empty(s) {
				return "''"
			}
		}
		return s
	})
}

// hasCase reports whether the source calls the test runner with the title. A
// title in a comment or in other data is no case.
func hasCase(src, title string) bool {
	title = regexp.QuoteMeta(title)
	return regexp.MustCompile(beforeTitle + `(?:'` + title + `'|"` + title + `"|\x60` + title + `\x60)` + afterTitle).MatchString(src)
}

func (f *forms) scriptProblems(k Check) []string {
	switch {
	case len(k.Tests) > 0 || len(k.Skips) > 0 || k.Via != nil:
		return []string{`a script check has only "prints" and "job"`}
	case !f.tree.Has(k.Script):
		return []string{k.Script + " does not exist"}
	case k.Job == "" || len(k.Prints) == 0:
		return []string{k.Script + `: name the "job" that runs it and the lines it "prints"`}
	case f.hasJob(k.Job) && !strings.Contains(f.jobs[k.Job], k.Script):
		return []string{fmt.Sprintf("the job %s does not run %s", k.Job, k.Script)}
	}
	return nil
}
