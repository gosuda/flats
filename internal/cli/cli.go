// Package cli implements the `flats` command line. Every command is a thin
// client of the HTTP API except serve, worker, install and uninstall, and
// config, key and secret backup-key, restore-key, rotate-key and reset, which
// work on the data directory itself.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/gosuda/flats/internal/buildinfo"
	"github.com/gosuda/flats/internal/clientstate"
	"github.com/gosuda/flats/internal/launchd"
	"github.com/gosuda/flats/internal/selfupdate"
)

// Serve runs the server (`flats serve`). It is wired by the server package;
// SERVE HOOK: assign cli.Serve from the package that assembles core.Service,
// the API, MCP and the networks.
var Serve func(args []string) error

// Worker runs a server-flat worker (`flats worker`), wired like Serve.
var Worker func(args []string) error

// Config runs `flats config <subcommand>` against config.json and the data
// directory, wired like Serve.
var Config func(ctx context.Context, args []string, out io.Writer) error

// Key runs `flats key`, wired like Serve.
var Key func(ctx context.Context, args []string, in io.Reader, out io.Writer) error

// SecretKey runs `flats secret backup-key`, `restore-key`, `rotate-key` and
// `reset`, which work on the data directory's secret.key, wired like Serve.
var SecretKey func(ctx context.Context, args []string, in io.Reader, out io.Writer) error

// Backup runs `flats backup`, which copies the data directory or checks such a
// copy without calling the host, wired like Serve.
var Backup func(ctx context.Context, args []string, out io.Writer) error

// Audit runs `flats audit ls` and `flats audit export`, which read flats.db without calling the host, wired like
// Serve.
var Audit func(ctx context.Context, args []string, out io.Writer) error

// KeyUsage is the usage of `flats key`, wired like Serve.
var KeyUsage = "key <subcommand> [args]"

// ConfigUsage is the usage of `flats config`, wired like Serve.
var ConfigUsage = "config <subcommand> [args]"

// EnsureConfig prepares the config `flats install` runs the service with
// and returns its path and the data directory, wired like Serve. Empty
// configPath and dataDir select the defaults.
var EnsureConfig func(ctx context.Context, configPath, dataDir string, serveArgs []string, out io.Writer) (string, string, error)

// hooks lists every hook above, and DataDir of auth.go, with a pointer to it.
// A flats binary wires all of them in init (internal/clihooks), and the tests
// of both entry points check Unwired.
var hooks = []struct {
	name string
	ptr  any
}{
	{"Serve", &Serve},
	{"Worker", &Worker},
	{"Config", &Config},
	{"Key", &Key},
	{"SecretKey", &SecretKey},
	{"Backup", &Backup},
	{"Audit", &Audit},
	{"EnsureConfig", &EnsureConfig},
	{"DataDir", &DataDir},
}

// Unwired names the hooks that are still nil. A command whose hook is nil
// answers that it is not wired.
func Unwired() []string {
	var names []string
	for _, h := range hooks {
		if reflect.ValueOf(h.ptr).Elem().IsZero() {
			names = append(names, h.name)
		}
	}
	return names
}

// exitCoder is an error that selects the exit code, such as 78 for a
// configuration the operator must fix.
type exitCoder interface{ ExitCode() int }

// Exit codes.
const (
	ExitOK      = 0
	ExitError   = 1
	ExitUsage   = 2
	ExitPending = 3
	ExitConfig  = 78 // the operator must fix the configuration (EX_CONFIG)
)

// Env is the process environment of one invocation; tests replace parts.
type Env struct {
	Stdin            io.Reader
	Stdout, Stderr   io.Writer
	Getenv           func(string) string
	HTTP             *http.Client
	Launchd          launchd.Runner         // nil: the real launchctl
	ServiceDir       string                 // Windows: where the service definition lives; "": the default
	Home             string                 // launchd home; "" = os.UserHomeDir
	GOOS             string                 // "" = runtime.GOOS
	PollInterval     time.Duration          // logs --follow and approvals wait; 0 = 2s (wait: 1s)
	InstallWait      time.Duration          // how long install waits for the server; 0 = 10s
	Executable       func() (string, error) // nil: os.Executable
	ReleaseTransport http.RoundTripper      // release downloads only
	CandidateProbe   func(context.Context, string) (selfupdate.Identity, error)
	ConfigDir        string               // client settings parent; "" = os.UserConfigDir
	Cwd              string               // where project scope starts and relative agent directories resolve; "" = os.Getwd
	IsTerminal       func(io.Reader) bool // nil: a terminal file descriptor
}

// OSEnv is the real process environment.
func OSEnv() Env {
	return Env{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Getenv: os.Getenv}
}

// app is one invocation.
type app struct {
	env       Env
	ctx       context.Context
	url       string
	urlSource string // "flag", "env", "saved" or "default"
	warned    bool   // an unreadable saved connection was reported
	jsonOut   bool
	out       io.Writer
	errw      io.Writer
}

type command struct {
	name     string
	synopsis string
	usage    string
	run      func(a *app, args []string) error
}

var commands []*command

func init() {
	commands = []*command{
		{"save-document", "replace a whole live document bundle", "save-document <slug> <dir|archive> [--message m]", (*app).saveDocument},
		{"save-draft", "save complete output as a Private Draft", "save-draft <slug> <dir|archive> [--expected-revision n] [--message m]", (*app).saveDraft},
		{"get-draft", "read Private Draft metadata", "get-draft <slug>", (*app).getDraft},
		{"draft", "read or save a Private Draft", "draft <slug> [<dir|archive>] [--expected-revision n] [--message m]", (*app).draft},
		{"create-version", "request operator approval to save Draft as a new version", "create-version <slug> [--revision n] [--hash hash]", (*app).createVersion},
		{"deploy", "request approval to deploy a saved version", "deploy --flat <slug> --version <n>", (*app).deploy},
		{"list", "list flats", "list", (*app).list},
		{"info", "show one flat", "info <slug>", (*app).info},
		{"delete-version", "request operator approval to delete a retained version", "delete-version <slug> --version n", (*app).deleteVersion},
		{"versions", "list retained versions", "versions <slug>", (*app).versions},
		{"rollback", "request approval to activate an earlier version", "rollback <slug> [--to n] [--restore-data]", (*app).rollback},
		{"preview", "open a private preview of a version", "preview <slug> [--version n]", (*app).preview},
		{"visibility", "change who can open a flat", "visibility <slug> private|public [--access view|edit] [--reason r]", (*app).visibility},
		{"rename", "change a flat's slug", "rename <slug> <new-slug>", (*app).rename},
		{"delete", "request deletion of a flat", "delete <slug> [--reason r]", (*app).delete},
		{"logs", "show a flat's events", "logs <slug> [--follow] [--kind k] [--limit n]", (*app).logs},
		{"board", "read, write or import a board", "board get <slug> [--outline] [--revision n]\n       flats board apply <slug> <ops.json> [--message m]\n       flats board import <slug> <file.zip> [--replace] [--op-id id]", (*app).board},
		{"notebook", "read or atomically update a notebook", "notebook get <slug> [--page id|--row id|--database id] [--view id|--sort json --filter json] [--today day|--time-zone name] [--format structured|markdown] [--limit n] [--revision n]\n       flats notebook get <slug> --cursor cursor [--op-id id]\n       flats notebook apply <slug> <ops.json> [--message m] [--op-id id] [--max-input-bytes n]\n       get follows every continuation; --json returns an array of unchanged response pages\n       apply bounds input before decoding: default 8 MiB + 4 * ceil(20 MiB / 3) bytes\n       for larger host upload limits, set --max-input-bytes to 8 MiB + 4 * ceil(upload_max_bytes / 3)\n       this local limit does not raise the host's upload or operation limits", (*app).notebook},
		{"sheet", "read or atomically update a sheet", "sheet get <slug> [--tab name] [--range A1:D9] [--format json|csv] [--include shown,formats,widths] [--revision n] [--limit n] [--output file]\n       flats sheet apply <slug> <ops.json> [--state s] [--op-id id] [--message m]\n       get follows every continuation and prints one result; --format csv writes a CSV file\n       apply reads {state, guard, ops} from the file; after a timeout send it again with the same --op-id", (*app).sheet},
		{"env", "manage ordinary server environment variables", "env set <slug> <NAME> <VALUE>\n       flats env rm <slug> <NAME>\n       flats env ls <slug>", (*app).envVars},
		{"network", "manage server HTTP(S) origin permissions", "network ls <slug>\n       flats network set <slug> <origin>...\n       flats network clear <slug>", (*app).network},
		{"secret", "manage server-flat secrets", "secret set <slug> <NAME> [--origin URL --header NAME]   (value from stdin; with --origin and --header the host sends the value as that header of each fetch to that https origin, and it is not in env)\n       flats secret rm <slug> <NAME>\n       flats secret ls <slug>\n       flats secret backup-key [--out path] [--password-file path] [--config path | --data dir]\n       flats secret restore-key [--from path] [--password-file path] [--config path | --data dir]\n       flats secret rotate-key [--out file] [--password-file path] [--yes] [--config path | --data dir]\n       flats secret reset [--yes] [--config path | --data dir]", (*app).secret},
		{"signin", "manage the Portal sign-in of a flat (it protects the Portal URL only)", "signin show <slug> [--json]\n       flats signin set <slug> oidc --issuer URL --client-id ID --allow ENTRY [--allow ENTRY ...] [--reason TEXT]\n       flats signin set <slug> credential --allow SUBJECT [--allow SUBJECT ...] [--reason TEXT]\n       flats signin off <slug> [--reason TEXT]\n       flats signin secret set <slug> --issuer URL --client-id ID   (value from stdin)\n       flats signin secret rm <slug>\n       flats signin revoke <slug>", (*app).signin},
		{"auth", "set up console sign-in on the host (stored; sign-in is not used yet)", "auth status [--json]\n       flats auth oidc set --issuer URL --client-id ID --allow ENTRY [--allow ENTRY ...]\n       flats auth oidc allow add ENTRY [ENTRY ...]\n       flats auth oidc allow rm ENTRY [ENTRY ...]\n       flats auth oidc off\n       flats auth oidc secret set --issuer URL --client-id ID   (value from stdin)\n       flats auth oidc secret rm\n       each form also takes [--config path | --data dir] and works only on the host", (*app).auth},
		{"token", "make, list and revoke client tokens on the host", "token create NAME --scope agent|read [--expires DURATION|TIME] [--json]\n       flats token ls [--json]\n       flats token revoke NAME\n       each form also takes [--config path | --data dir] and works only on the host", (*app).token},
		{"approvals", "list approval requests, or wait for one to be decided", "approvals [--status pending|approved|rejected|failed]\n       flats approvals wait <id> [--timeout seconds]", (*app).approvals},
		{"status", "show server and service status", "status", (*app).status},
		{"install", "run `flats serve` at login (launchd/systemd/scheduled task)", "install [--config path] [--data dir] [--executable path] [-- legacy serve flags...]", (*app).install},
		{"uninstall", "remove the login service", "uninstall", (*app).uninstall},
		{"connect", "choose which host this CLI and `flats mcp` talk to (to connect an agent, see mcp-config)", "connect [<url> [--token-stdin]] [--clear]", (*app).connect},
		{"mcp", "relay the host's MCP tools over stdio (what the agent plugins run)", "mcp [--url url]", (*app).mcpBridge},
		{"mcp-config", "print setup commands for Claude Code, Codex, Cursor and Antigravity", "mcp-config [--url url]", (*app).mcpConfig},
		{"agent-setup", "make Flats your agents' document tool (opt-in, with a preview)", "agent-setup docs [--agent claude|codex|cursor|antigravity|all] [--scope user|project] [--dry-run] [--yes] [--undo]", (*app).agentSetup},
		{"audit", "list the audit log, or export it with the approval records as JSON lines", "audit ls [--since time] [--kind kind] [--flat slug] [--flat-id id] [--limit n] [--json] [--config path | --data dir]\n       flats audit export [--since time] [--config path | --data dir]", (*app).audit},
		{"backup", "copy the host's data into a new folder while it runs, or check such a copy", "backup --out path [--exclude-secret-key] [--config path | --data dir]\n       flats backup --verify path", (*app).backup},
		{"config", "manage the host configuration (config.json)", "", (*app).config},
		{"key", "manage the host's operator keys (Tailscale, zrok, NetBird, the event webhook) while it is stopped", "", (*app).key},
		{"client", "check local client compatibility", "client check [--skill-file path]", (*app).clientCommand},
		{"update", "update this standalone CLI (never share with a running foreground/custom server)", "update [--version tag]\n       Do not share the client path with a running foreground/custom Flats server; new workers may use the replaced binary immediately.", (*app).updateCommand},
		{"skill", "sync a standalone skill (managed plugins must use their plugin manager)", "skill sync --output SKILL.md [--expected-sha256 hash]\n       Standalone files only; managed plugins must use their plugin manager.", (*app).skillCommand},
		{"version", "print the flats version", "version", (*app).version},
	}
}

func (c *command) commandUsage() string {
	if c.name == "config" {
		return ConfigUsage
	}
	if c.name == "key" {
		return KeyUsage
	}
	return c.usage
}

// commandAbout holds the longer description that `flats help <command>` and
// `flats <command> -h` print after the synopsis. A command without an entry
// shows its synopsis only.
var commandAbout = map[string]string{
	"connect": "Saves the address of the Flats host that this CLI and `flats mcp` use, after checking that it\n" +
		"answers as a Flats host. Without arguments it shows the current host, where that choice came from and\n" +
		"whether a client token is saved, never the token. --clear forgets the host and its token, and returns to\n" +
		"the loopback default.\n\n" +
		"--token-stdin reads a client token from standard input and saves it with the address, after the host\n" +
		"accepts it. When the host asks for a token, the command asks for one on the terminal without echo. The\n" +
		"file is private to your user, and the CLI and `flats mcp` send the token only to the saved host.\n\n" +
		"It does not register an agent. `flats mcp-config` prints the setup commands for Claude Code,\n" +
		"Codex, Cursor and Antigravity.",
	"mcp": "Serves the host's MCP tools over stdio and relays them to the selected host. The Flats plugin for\n" +
		"Claude Code, Codex, Cursor and Antigravity runs this command, so the flats CLI must be on the\n" +
		"agent's PATH. Choose the host with `flats connect`. It sends FLATS_TOKEN, or the token that `flats connect`\n" +
		"saved for the host, and never the local credential of the host.",
	"mcp-config": "Prints the commands that register this host's MCP endpoint with Claude Code, Codex, Cursor and\n" +
		"Antigravity, and the commands that install the Flats plugin. Use --url for a host at another address.\n" +
		"For a host that is not at a loopback address it also prints how each client sends a client token, with\n" +
		"<token> in place of the token.\n" +
		"--json prints the endpoint and the registration commands as JSON, without the plugin commands.",
	"agent-setup": "Makes Flats the document tool of the agents you choose. It adds a short instruction to the agent's\n" +
		"CLAUDE.md or AGENTS.md (Cursor and Antigravity: an owned rule file) and, for Claude Code at user scope,\n" +
		"blocks the Claude Docs connector and skill, which otherwise win by default. `--agent agy` is an alias for\n" +
		"`antigravity`.\n\n" +
		"It shows every change first and asks before it writes. Without a terminal it needs --yes, and --dry-run\n" +
		"only prints the plan. Each changed file is backed up first. --undo reverses the setup; it also removes a\n" +
		"settings entry that was already there before. --scope user is the default. At user scope --agent defaults\n" +
		"to the agents found in your home directory; at project scope it is required.\n\n" +
		"The agent still needs Flats connected: see `flats mcp-config`.",
	"client": "Checks whether this CLI is compatible with the host and, with --skill-file, whether the named\n" +
		"standalone skill file is current. The check changes nothing. `flats update` replaces a CLI that\n" +
		"the check reports as incompatible.",
	"signin": signInAbout,
	"auth":   authAbout,
	"token":  tokenAbout,
}

// printCommandHelp prints the usage line, then the synopsis and the longer
// description when the command has one.
func printCommandHelp(w io.Writer, c *command) {
	fmt.Fprintf(w, "usage: flats %s\n\n%s\n", c.commandUsage(), capitalize(c.synopsis))
	if about := commandAbout[c.name]; about != "" {
		fmt.Fprintf(w, "\n%s\n", about)
	}
}

// capitalize upper-cases the first byte; every synopsis starts with ASCII.
func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func findCommand(name string) *command {
	for _, c := range commands {
		if c.name == name {
			return c
		}
	}
	return nil
}

// usageError is a command-line mistake (exit 2).
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func usagef(format string, a ...any) error { return usageError{fmt.Sprintf(format, a...)} }

// exitCode ends a command with a code after it printed its own output.
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit %d", int(e)) }

// Run executes one command line (without the program name) and returns the
// process exit code.
func Run(ctx context.Context, args []string, env Env) int {
	if env.Getenv == nil {
		env.Getenv = func(string) string { return "" }
	}
	if env.Stdin == nil {
		env.Stdin = strings.NewReader("")
	}
	if env.Stdout == nil {
		env.Stdout = io.Discard
	}
	if env.Stderr == nil {
		env.Stderr = io.Discard
	}
	if env.HTTP == nil {
		env.HTTP = &http.Client{Timeout: 10 * time.Minute}
	}
	a := &app{env: env, ctx: ctx, out: newSafeWriter(env.Stdout), errw: newSafeWriter(env.Stderr)}

	top := flag.NewFlagSet("flats", flag.ContinueOnError)
	top.SetOutput(io.Discard)
	a.globalFlags(top)
	err := top.Parse(args)
	rest := top.Args()
	// A worker has no use for the server URL, so it does not read the saved
	// connection: its environment is minimal (no $HOME), which every worker
	// would otherwise report.
	if err != nil || len(rest) == 0 || rest[0] != "worker" {
		a.resolveURL()
	}
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			a.printUsage(a.out)
			return ExitOK
		}
		return a.finish(usageError{err.Error()})
	}
	if len(rest) == 0 {
		a.printUsage(a.errw)
		return ExitUsage
	}
	name, rest := rest[0], rest[1:]
	switch name {
	case "serve":
		return a.runHook("serve", Serve, rest)
	case "worker":
		return a.runHook("worker", Worker, rest)
	case "help", "-h", "--help":
		if len(rest) > 0 {
			if c := findCommand(rest[0]); c != nil {
				printCommandHelp(a.out, c)
				return ExitOK
			}
		}
		a.printUsage(a.out)
		return ExitOK
	}
	c := findCommand(name)
	if c == nil {
		a.printUsage(a.errw)
		return a.finish(usagef("unknown command %q", name))
	}
	err = c.run(a, rest)
	var ue usageError
	if errors.As(err, &ue) {
		fmt.Fprintf(a.errw, "flats %s: %s\nusage: flats %s\n", c.name, ue.msg, c.commandUsage())
		return ExitUsage
	}
	return a.finish(err)
}

func (a *app) runHook(name string, fn func([]string) error, args []string) int {
	if fn == nil {
		fmt.Fprintf(a.errw, "flats: %s is not wired yet\n", name)
		return ExitError
	}
	if err := fn(args); err != nil {
		fmt.Fprintf(a.errw, "flats %s: %v\n", name, err)
		var ec exitCoder
		if errors.As(err, &ec) {
			return ec.ExitCode()
		}
		return ExitError
	}
	return ExitOK
}

// finish prints err and maps it to an exit code.
func (a *app) finish(err error) int {
	if err == nil {
		return ExitOK
	}
	var ec exitCode
	if errors.As(err, &ec) {
		return int(ec)
	}
	if errors.Is(err, flag.ErrHelp) {
		return ExitOK
	}
	var ue usageError
	if errors.As(err, &ue) {
		fmt.Fprintf(a.errw, "flats: %s\n", ue.msg)
		return ExitUsage
	}
	var coded exitCoder
	if errors.As(err, &coded) && !a.jsonOut {
		fmt.Fprintf(a.errw, "flats: %v\n", err)
		return coded.ExitCode()
	}
	var ae *apiError
	if errors.As(err, &ae) {
		if a.jsonOut {
			a.out.Write(ensureNewline(ae.Raw))
		} else {
			printAPIError(a.errw, ae)
		}
		return ExitError
	}
	if a.jsonOut {
		a.writeJSON(map[string]string{"error": err.Error()})
		if errors.As(err, &coded) {
			return coded.ExitCode()
		}
	} else {
		fmt.Fprintf(a.errw, "flats: %v\n", err)
	}
	return ExitError
}

func printAPIError(w io.Writer, e *apiError) {
	msg := e.Error()
	if len(e.Body.Problems) > 0 {
		// The message repeats the problems; print only its first line.
		msg, _, _ = strings.Cut(msg, "\n")
	}
	fmt.Fprintf(w, "error: %s\n", msg)
	if e.Body.Reason != "" {
		fmt.Fprintf(w, "  reason: %s\n", e.Body.Reason)
	}
	if e.Body.Detail != "" {
		fmt.Fprintf(w, "  detail: %s\n", e.Body.Detail)
	}
	if e.Body.Retry != nil {
		fmt.Fprintf(w, "  retry: %t\n", *e.Body.Retry)
	}
	printProblems(w, e.Body.Problems)
	if h := e.Body.Health; h != nil {
		printHealth(w, *h)
	}
	if e.Hint != "" {
		fmt.Fprintln(w, e.Hint)
	}
}

func printProblems(w io.Writer, ps []problem) {
	for _, p := range ps {
		if p.Path != "" {
			fmt.Fprintf(w, "  - %s: %s\n", p.Path, p.Message)
		} else {
			fmt.Fprintf(w, "  - %s\n", p.Message)
		}
		if p.Fix != "" {
			fmt.Fprintf(w, "    fix: %s\n", p.Fix)
		}
	}
}

// globalFlags registers --url and --json. Run resolves the default URL once
// it knows the command (resolveURL).
func (a *app) globalFlags(fs *flag.FlagSet) {
	fs.Var(urlFlag{a}, "url", "Flats server `URL` (env FLATS_URL, else the host saved by flats connect)")
	fs.BoolVar(&a.jsonOut, "json", a.jsonOut, "machine-readable JSON output")
}

func (a *app) printUsage(w io.Writer) {
	fmt.Fprintf(w, "flats hosts agent-built websites on this machine.\n\nusage: flats [--url url] [--json] <command> [args]\n\ncommands:\n")
	for _, c := range commands {
		fmt.Fprintf(w, "  %-11s %s\n", c.name, c.synopsis)
	}
	fmt.Fprintf(w, "  %-11s %s\n  %-11s %s\n\n`flats status` checks the host. `flats mcp-config` shows how to connect an agent.\nRun `flats help <command>` for details. Exit codes: 0 ok, 1 error, 2 usage, 3 pending approval.\n",
		"serve", "run the server", "worker", "internal: server-flat worker process")
}

// flags creates a subcommand flag set that also accepts the global flags.
func (a *app) flags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	a.globalFlags(fs)
	return fs
}

// parse parses flags that may appear before, between or after positional
// arguments, and checks the positional count.
func (a *app) parse(fs *flag.FlagSet, args []string, minPos, maxPos int) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				if c := findCommand(fs.Name()); c != nil {
					printCommandHelp(a.out, c)
					fmt.Fprintln(a.out)
				}
				fs.SetOutput(a.out)
				fs.PrintDefaults()
				return nil, exitCode(ExitOK)
			}
			return nil, usageError{err.Error()}
		}
		rest := fs.Args()
		consumed := len(args) - len(rest)
		if consumed > 0 && args[consumed-1] == "--" {
			pos = append(pos, rest...)
			break
		}
		if len(rest) == 0 {
			break
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
	a.url = strings.TrimRight(a.url, "/")
	if len(pos) < minPos {
		return nil, usagef("missing arguments")
	}
	if maxPos >= 0 && len(pos) > maxPos {
		return nil, usagef("unexpected argument %q", pos[maxPos])
	}
	return pos, nil
}

// client is the client of a.url with the credential of rule 71.
func (a *app) client() *client {
	cred, _ := a.credential("", "")
	return a.clientWith(a.url, cred.value)
}

func (a *app) writeJSON(v any) {
	enc := json.NewEncoder(a.out)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

// emitRaw prints an API reply verbatim in --json mode.
func (a *app) emitRaw(resp response) {
	a.out.Write(ensureNewline(resp.Body))
}

func ensureNewline(b []byte) []byte {
	if len(b) == 0 || b[len(b)-1] != '\n' {
		return append(append([]byte{}, b...), '\n')
	}
	return b
}

func (a *app) goos() string {
	if a.env.GOOS != "" {
		return a.env.GOOS
	}
	return runtime.GOOS
}

func (a *app) version(args []string) error {
	fs := a.flags("version")
	if _, err := a.parse(fs, args, 0, 0); err != nil {
		return err
	}
	b := buildinfo.Get()
	if a.jsonOut {
		a.writeJSON(struct {
			buildinfo.Info
			ClientContract int `json:"client_contract"`
		}{b, clientstate.ContractRevision})
		return nil
	}
	// A release names its commit; a development version already is one.
	line := "flats " + b.Version
	if b.Release && b.Commit != "" {
		line += " (" + shortSHA(b.Commit)
		if b.Dirty {
			line += "+dirty"
		}
		line += ")"
	}
	fmt.Fprintf(a.out, "%s %s %s/%s\n", line, b.Go, b.OS, b.Arch)
	return nil
}

func sortedKeys[M ~map[string]V, V any](m M) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
