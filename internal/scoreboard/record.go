package scoreboard

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"maps"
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
	Action  string
	Package string
	Test    string
	Output  string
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
	dropped map[string]bool // tests whose output go test does not show
	lines   []outputLine    // not printed yet
	ended   bool
}

type outputLine struct{ test, text string }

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
		p = &packageRun{name: e.Package, running: map[string]bool{}, dropped: map[string]bool{}}
		r.open[e.Package] = p
		r.queue = append(r.queue, p)
	}
	switch e.Action {
	case "output":
		p.lines = append(p.lines, outputLine{e.Test, e.Output})
	case "run":
		p.running[e.Test] = true
	case passed, failed, skipped:
		if e.Test == "" {
			return r.end(p, e.Action == passed || e.Action == skipped)
		}
		delete(p.running, e.Test)
		p.dropped[e.Test] = e.Action != failed
		if err := r.results.Encode(testResult{e.Package, e.Test, e.Action}); err != nil {
			return err
		}
	}
	return r.flush()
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
	if !r.verbose {
		p.lines = slices.DeleteFunc(p.lines, func(l outputLine) bool { return p.hidden(l, ok) })
	}
	return r.flush()
}

// hidden reports whether go test without -v leaves a line out. It shows only
// the summary of a package that passed, and only the failed tests of another.
func (p *packageRun) hidden(l outputLine, ok bool) bool {
	if ok {
		return l.test != "" || !strings.HasPrefix(l.text, "ok ") && !strings.HasPrefix(l.text, "? ")
	}
	return p.dropped[l.test] || strings.HasPrefix(l.text, "=== ")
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
