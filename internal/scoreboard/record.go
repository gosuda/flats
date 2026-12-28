package scoreboard

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// The results of a test. A test that began and never ended, because its
// process did, is unfinished.
const (
	passed     = "pass"
	failed     = "fail"
	skipped    = "skip"
	unfinished = "unfinished"
)

// testResult is one line of the recorded results.
type testResult struct {
	Package string `json:"package"`
	Test    string `json:"test"`
	Result  string `json:"result"`
}

// testEvent is a line of go test -json (go doc test2json).
type testEvent struct {
	Action     string
	Package    string
	Test       string
	Output     string
	OutputType string
}

// Record reads the output of go test -json, prints what go test (or go test
// -v) would print, and writes one result for each test and subtest. It does
// not judge them: the exit status of go test does.
func Record(in io.Reader, out, results io.Writer, verbose bool) error {
	r := &recorder{
		out:     bufio.NewWriter(out),
		results: json.NewEncoder(results),
		verbose: verbose,
		open:    map[string]*packageRun{},
	}
	lines := bufio.NewReader(in)
	for {
		line, err := lines.ReadString('\n')
		if line != "" {
			if err := r.line(line); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return r.close()
		}
		if err != nil {
			return errors.Join(err, r.close())
		}
	}
}

// packageRun is a package whose tests are running.
type packageRun struct {
	name    string
	running map[string]bool
	results map[string]string // of the tests that ended
	last    string            // the test that the printed lines belong to
	lines   []outputLine      // not printed yet
	ended   bool
}

// outputLine is a line that a test printed, or a part of a very long one.
type outputLine struct {
	test, text string
	frame      bool // "=== RUN", "--- FAIL" and the like
}

type recorder struct {
	out     *bufio.Writer
	results *json.Encoder
	verbose bool
	open    map[string]*packageRun
	queue   []*packageRun // in the order in which they are printed
}

func (r *recorder) line(line string) error {
	var e testEvent
	if err := json.Unmarshal([]byte(line), &e); err != nil || e.Action == "" {
		return r.print(line)
	}
	if e.Package == "" { // the output of a build
		return r.print(e.Output)
	}
	p := r.open[e.Package]
	if p == nil {
		p = &packageRun{name: e.Package, running: map[string]bool{}, results: map[string]string{}}
		r.open[e.Package] = p
		r.queue = append(r.queue, p)
	}
	switch e.Action {
	case "output":
		r.output(p, outputLine{e.Test, e.Output, e.OutputType == "frame"})
	case "run":
		p.running[e.Test] = true
	case passed, failed, skipped:
		if e.Test == "" {
			return r.end(p, e.Action == passed || e.Action == skipped)
		}
		delete(p.running, e.Test)
		p.results[e.Test] = e.Action
		if err := r.results.Encode(testResult{e.Package, e.Test, e.Action}); err != nil {
			return err
		}
	}
	return r.flush()
}

// output keeps a line until it can be printed. go test -json leaves out the
// lines "=== NAME" that say which test a line of go test -v belongs to when
// tests run in parallel, so they are put back.
func (r *recorder) output(p *packageRun, l outputLine) {
	if r.verbose && l.test != "" {
		if !l.frame && p.last != "" && p.last != l.test {
			p.lines = append(p.lines, outputLine{l.test, "=== NAME  " + l.test + "\n", true})
		}
		p.last = l.test
	}
	p.lines = append(p.lines, l)
}

// end closes a package.
func (r *recorder) end(p *packageRun, ok bool) error {
	for _, test := range slices.Sorted(maps.Keys(p.running)) {
		if err := r.results.Encode(testResult{p.name, test, unfinished}); err != nil {
			return err
		}
	}
	p.ended = true
	delete(r.open, p.name)
	switch {
	case r.verbose:
	case ok:
		p.lines = slices.DeleteFunc(p.lines, func(l outputLine) bool {
			return l.test != "" || !strings.HasPrefix(l.text, "ok ") && !strings.HasPrefix(l.text, "? ")
		})
	default:
		p.lines = p.failures()
	}
	return r.flush()
}

// logRE matches the first line that t.Log or t.Error writes. Its other lines
// are indented deeper.
var logRE = regexp.MustCompile(`^ {4,}\S+\.go:\d+: `)

// failures is what go test without -v prints for a package that failed. With
// -json a test binary also reports the tests that passed and what they
// logged, which has to go again. Everything else stays: a timeout, a data race
// and a panic are reported under the test that printed last, which may well
// have passed. The log of a failed test stands below its "--- FAIL" line.
func (p *packageRun) failures() []outputLine {
	var kept []outputLine
	logs := map[string][]outputLine{}
	var inLog, partial = map[string]bool{}, map[string]bool{} // by test
	for _, l := range p.lines {
		if !partial[l.test] {
			inLog[l.test] = l.test != "" && !l.frame && (logRE.MatchString(l.text) || inLog[l.test] && strings.HasPrefix(l.text, "        "))
		}
		partial[l.test] = !strings.HasSuffix(l.text, "\n")
		switch {
		case l.test != "" && l.frame && !strings.HasPrefix(l.text, "--- FAIL"):
		case !inLog[l.test]:
			kept = append(kept, l)
		case p.results[l.test] == failed:
			logs[l.test] = append(logs[l.test], l)
		case p.results[l.test] == "": // it never ended
			kept = append(kept, l)
		}
	}
	var out []outputLine
	for _, l := range kept {
		out = append(out, l)
		if l.frame && l.test != "" {
			out = append(out, logs[l.test]...)
			delete(logs, l.test)
		}
	}
	for _, test := range slices.Sorted(maps.Keys(logs)) { // failed without such a line
		out = append(out, logs[test]...)
	}
	return out
}

// flush prints the packages at the head of the queue: as they run with -v,
// and when they have ended otherwise.
func (r *recorder) flush() error {
	for len(r.queue) > 0 {
		p := r.queue[0]
		if !r.verbose && !p.ended {
			return nil
		}
		for _, l := range p.lines {
			if err := r.print(l.text); err != nil {
				return err
			}
		}
		p.lines = nil
		if !p.ended {
			return nil
		}
		r.queue = r.queue[1:]
	}
	return nil
}

func (r *recorder) print(text string) error {
	if _, err := r.out.WriteString(text); err != nil {
		return err
	}
	return r.out.Flush()
}

// close ends the packages that the input left open.
func (r *recorder) close() error {
	for _, p := range slices.Clone(r.queue) {
		if !p.ended {
			if err := r.end(p, false); err != nil {
				return err
			}
		}
	}
	return r.out.Flush()
}
