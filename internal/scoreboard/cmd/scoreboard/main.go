// Command scoreboard checks and generates the feature scoreboard in
// docs/scoreboard/ and judges pull requests by it. See
// docs/spec/feature-scoreboard-technical-design.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/gosuda/flats/internal/doccheck"
	"github.com/gosuda/flats/internal/scoreboard"
)

const usage = `usage: scoreboard [-root DIR] COMMAND

  check [-list]                                 check the rows and the generated pages
  generate                                      write the pages
  affected -base REF                            list what this branch changes and what to measure
  record [-v] -o FILE                           record and print the output of go test -json
  evidence -lanes pr|main DIR                   judge the checks by the recorded results
  accepted -o FILE                              write the codes that maintainers commented (GitHub Actions)
  gate -main REF -head REF [-accepted FILE]     judge the merge of a pull request
  measure [-base REF] [-all] [FEATURE ...]      compare the speed of this branch with where it left REF
  trial [-o FILE] SCENARIO                      find out whether a scenario is steady enough to compare
`

// Exit codes besides 0.
const (
	exitFindings = 1
	exitError    = 2
)

// errFindings ends a command that already printed its findings.
var errFindings = errors.New("findings")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

type command struct {
	ctx    context.Context
	root   string // of the repository; "" looks for it
	in     io.Reader
	out    io.Writer
	errOut io.Writer
}

func run(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) int {
	c := &command{ctx: ctx, in: in, out: out, errOut: errOut}
	flags := c.flags("scoreboard")
	flags.StringVar(&c.root, "root", "", "repository root (default: the Git work tree containing the current directory)")
	flags.Usage = func() { fmt.Fprint(errOut, usage) }
	if err := flags.Parse(args); err != nil {
		return exitError
	}
	commands := map[string]func([]string) error{
		"check":    c.check,
		"generate": c.generate,
		"affected": c.affected,
		"record":   c.record,
		"evidence": c.evidence,
		"accepted": c.accepted,
		"gate":     c.gate,
		"measure":  c.measure,
		"trial":    c.trial,
	}
	do := commands[flags.Arg(0)]
	if do == nil {
		flags.Usage()
		return exitError
	}
	switch err := do(flags.Args()[1:]); {
	case err == nil:
		return 0
	case errors.Is(err, errFindings):
		return exitFindings
	default:
		fmt.Fprintln(errOut, "scoreboard:", err)
		return exitError
	}
}

func (c *command) flags(name string) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(c.errOut)
	return flags
}

// parse reads the flags of a command that takes n arguments after them.
func parse(flags *flag.FlagSet, args []string, n int) error {
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != n {
		return fmt.Errorf("%s takes %d arguments, got %d", flags.Name(), n, flags.NArg())
	}
	return nil
}

func (c *command) repository() (string, error) {
	if c.root != "" {
		return c.root, nil
	}
	return doccheck.RepoRoot(".")
}

func (c *command) tree() (string, *scoreboard.Tree, error) {
	root, err := c.repository()
	if err != nil {
		return "", nil, err
	}
	t, err := scoreboard.WorkTree(root)
	return root, t, err
}

// report prints findings, or what passes when there are none.
func (c *command) report(findings []scoreboard.Finding, passes string) error {
	if len(findings) == 0 {
		fmt.Fprintln(c.out, "PASS ", passes)
		return nil
	}
	fmt.Fprintf(c.out, "FAIL  %d finding(s):\n", len(findings))
	for _, f := range findings {
		fmt.Fprintf(c.out, "  %s %s\n", f.Rule, f)
	}
	return errFindings
}

func (c *command) check(args []string) error {
	flags := c.flags("check")
	list := flags.Bool("list", false, "print every shipped file, rule, criterion and statement")
	if err := parse(flags, args, 0); err != nil {
		return err
	}
	_, t, err := c.tree()
	if err != nil {
		return err
	}
	r, err := scoreboard.Audit(t)
	if err != nil {
		return err
	}
	if *list && r.List != "" {
		_, err := io.WriteString(c.out, r.List)
		return err
	}
	return c.report(r.Findings, "scoreboard rows and pages")
}

func (c *command) generate(args []string) error {
	if err := parse(c.flags("generate"), args, 0); err != nil {
		return err
	}
	root, t, err := c.tree()
	if err != nil {
		return err
	}
	pages, err := scoreboard.Generate(t)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(pages)) {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), []byte(pages[name]), 0o644); err != nil {
			return err
		}
	}
	fmt.Fprintf(c.out, "Wrote %d pages.\n", len(pages))
	return nil
}

func (c *command) affected(args []string) error {
	flags := c.flags("affected")
	base := flags.String("base", "origin/main", "the branch to merge into")
	if err := parse(flags, args, 0); err != nil {
		return err
	}
	root, err := c.repository()
	if err != nil {
		return err
	}
	impact, err := scoreboard.Affected(root, *base)
	if err != nil {
		return err
	}
	for _, part := range []struct {
		title string
		lines []string
	}{
		{"Changed features", impact.Changed()},
		{"Linked features", impact.Linked},
		{"Comparisons still needed", impact.Comparisons},
		{"Changed files that need no comparison", impact.Without},
	} {
		if len(part.lines) == 0 {
			part.lines = []string{"none"}
		}
		fmt.Fprintf(c.out, "%s:\n  %s\n", part.title, strings.Join(part.lines, "\n  "))
	}
	return nil
}

func (c *command) record(args []string) error {
	flags := c.flags("record")
	verbose := flags.Bool("v", false, "print what go test -v prints")
	to := flags.String("o", "", "the file for the results")
	if err := parse(flags, args, 0); err != nil {
		return err
	}
	return writeFile(*to, func(w io.Writer) error {
		return scoreboard.Record(c.in, c.out, w, *verbose)
	})
}

func (c *command) evidence(args []string) error {
	flags := c.flags("evidence")
	lanes := flags.String("lanes", "", "pr or main: which jobs had to run")
	if err := parse(flags, args, 1); err != nil {
		return err
	}
	if *lanes != "pr" && *lanes != "main" {
		return errors.New("evidence needs -lanes pr or -lanes main")
	}
	_, t, err := c.tree()
	if err != nil {
		return err
	}
	findings, err := scoreboard.Evidence(t, flags.Arg(0), *lanes)
	if err != nil {
		return err
	}
	return c.report(findings, "every automatic check of the scoreboard ran and passed")
}

// accepted runs in GitHub Actions. What it cannot read it does not accept, and
// the report of gate says so, so only a file that cannot be written fails it.
func (c *command) accepted(args []string) error {
	flags := c.flags("accepted")
	to := flags.String("o", "", "the file for the codes")
	if err := parse(flags, args, 0); err != nil {
		return err
	}
	event, err := os.ReadFile(os.Getenv("GITHUB_EVENT_PATH"))
	if err != nil {
		fmt.Fprintln(c.errOut, "scoreboard:", err)
	}
	g := scoreboard.GitHub{
		API:    os.Getenv("GITHUB_API_URL"),
		Token:  os.Getenv("GITHUB_TOKEN"),
		Client: &http.Client{Timeout: 30 * time.Second},
	}
	return writeFile(*to, func(w io.Writer) error {
		_, err := io.WriteString(w, g.Accepted(c.ctx, event))
		return err
	})
}

func (c *command) gate(args []string) error {
	flags := c.flags("gate")
	main := flags.String("main", "", "the commit of the main branch in the merge")
	head := flags.String("head", "", "the commit of the pull request in the merge")
	accepted := flags.String("accepted", "", "the file that the command accepted wrote")
	if err := parse(flags, args, 0); err != nil {
		return err
	}
	if *main == "" || *head == "" {
		return errors.New("gate needs -main and -head")
	}
	root, err := c.repository()
	if err != nil {
		return err
	}
	var codes []byte
	if *accepted != "" {
		if codes, err = os.ReadFile(*accepted); err != nil {
			return err
		}
	}
	r, err := scoreboard.Gate(root, *main, *head, string(codes))
	if err != nil {
		return err
	}
	if _, err := io.WriteString(c.out, r.Text); err != nil {
		return err
	}
	if !r.Passes() {
		return errFindings
	}
	return nil
}

func (c *command) measure(args []string) error {
	flags := c.flags("measure")
	var s scoreboard.Selection
	flags.StringVar(&s.Base, "base", "origin/main", "the branch or tag to compare with")
	flags.BoolVar(&s.All, "all", false, "run every scenario that has no comparison for this content")
	if err := flags.Parse(args); err != nil {
		return err
	}
	s.Features = flags.Args()
	if s.All && len(s.Features) > 0 {
		return errors.New("measure takes -all or features, not both")
	}
	root, err := c.repository()
	if err != nil {
		return err
	}
	slower, err := scoreboard.Measure(c.ctx, root, s, c.out)
	if err != nil {
		return err
	}
	if slower {
		return errFindings
	}
	return nil
}

func (c *command) trial(args []string) error {
	flags := c.flags("trial")
	to := flags.String("o", "", "a file for the raw times")
	if err := parse(flags, args, 1); err != nil {
		return err
	}
	root, err := c.repository()
	if err != nil {
		return err
	}
	var passes bool
	run := func(raw io.Writer) (err error) {
		passes, err = scoreboard.Trial(c.ctx, root, filepath.ToSlash(filepath.Clean(flags.Arg(0))), c.out, raw)
		return err
	}
	if *to == "" {
		err = run(nil)
	} else {
		err = writeFile(*to, run)
	}
	if err == nil && !passes {
		return errFindings
	}
	return err
}

// writeFile creates a file and its directory for write.
func writeFile(name string, write func(io.Writer) error) error {
	if name == "" {
		return errors.New("-o is missing")
	}
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	f, err := os.Create(name)
	if err != nil {
		return err
	}
	return errors.Join(write(f), f.Close())
}
