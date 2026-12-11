package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gosuda/flats/internal/config"
	"github.com/gosuda/flats/internal/launchd"
	"github.com/gosuda/flats/internal/systemd"
	"github.com/gosuda/flats/internal/winservice"
)

// DefaultDataDir returns the data directory: FLATS_DATA, else the user
// config directory + Flats (~/Library/Application Support/Flats on macOS,
// $XDG_CONFIG_HOME/Flats or ~/.config/Flats on Linux), or %LocalAppData%\Flats
// on Windows, matching `flats serve`.
func DefaultDataDir(getenv func(string) string) (string, error) {
	if d := getenv("FLATS_DATA"); d != "" {
		return d, nil
	}
	dir, err := config.UserDataRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "Flats"), nil
}

func (a *app) launchdOpts() launchd.Options {
	return launchd.Options{Home: a.env.Home, Run: a.env.Launchd}
}

func (a *app) requireServicePlatform() error {
	switch a.goos() {
	case "darwin", "linux", "windows":
		return nil
	}
	return errors.New("install/uninstall support macOS (launchd), Linux (systemd user units) and Windows (a scheduled task); elsewhere run `flats serve` under your service manager")
}

func (a *app) windowsOpts() winservice.Options {
	return winservice.Options{Dir: a.env.ServiceDir, Run: winservice.Runner(a.env.Launchd)}
}

// serviceDir is where the Windows service keeps its definition.
func (a *app) serviceDir() (string, error) {
	if a.env.ServiceDir != "" {
		return a.env.ServiceDir, nil
	}
	return winservice.DefinitionDir()
}

// backup runs `flats backup`, which works on the data directory instead of calling
// the host. It takes --json out of the arguments, as the global flag.
func (a *app) backup(args []string) error {
	if Backup == nil {
		return errors.New("backup is not wired")
	}
	rest := make([]string, 0, len(args))
	for _, arg := range args {
		if arg == "--json" || arg == "-json" {
			a.jsonOut = true
			continue
		}
		rest = append(rest, arg)
	}
	err := Backup(a.ctx, rest, a.out)
	var ec exitCoder
	if errors.As(err, &ec) && ec.ExitCode() == ExitUsage {
		return usageError{err.Error()}
	}
	return err
}

// audit runs `flats audit ls` and `flats audit export`, which read flats.db instead of calling the host. A --json
// argument also makes a failure print as JSON, as for the global flag.
func (a *app) audit(args []string) error {
	if Audit == nil {
		return errors.New("audit is not wired")
	}
	for _, arg := range args {
		if arg == "--json" || arg == "-json" {
			a.jsonOut = true
		}
	}
	err := Audit(a.ctx, args, a.out)
	var ec exitCoder
	if errors.As(err, &ec) && ec.ExitCode() == ExitUsage {
		return usageError{err.Error()}
	}
	return err
}

// config runs `flats config` through the Config hook.
func (a *app) config(args []string) error {
	if Config == nil {
		return errors.New("config is not wired")
	}
	err := Config(a.ctx, args, a.out)
	var ec exitCoder
	if errors.As(err, &ec) && ec.ExitCode() == ExitUsage {
		return usageError{err.Error()}
	}
	return err
}

func (a *app) key(args []string) error {
	if Key == nil {
		return errors.New("key is not wired")
	}
	err := Key(a.ctx, args, a.env.Stdin, a.out)
	var ec exitCoder
	if errors.As(err, &ec) && ec.ExitCode() == ExitUsage {
		return usageError{err.Error()}
	}
	return err
}

// install makes sure config.json exists and matches the given legacy serve
// flags (creating it for a new host or migrating a legacy data directory),
// then installs a service that runs only `flats serve --config <path>`.
func (a *app) install(args []string) error {
	fs := a.flags("install")
	configPath := fs.String("config", "", "config.json for the service (default: on Windows the one of the installed service; else FLATS_CONFIG, else <data>/config.json)")
	data := fs.String("data", "", "data directory for a new host (default: FLATS_DATA, else Flats in the user data directory)")
	exe := fs.String("executable", "", "flats binary to run (default: this executable)")
	extra, err := a.parse(fs, args, 0, -1)
	if err != nil {
		return err
	}
	if err := a.requireServicePlatform(); err != nil {
		return err
	}
	dataDir := *data
	if dataDir == "" {
		dataDir = a.env.Getenv("FLATS_DATA")
	}
	if a.goos() == "darwin" || a.goos() == "windows" {
		// Refuse a `go run` binary before config.json is written.
		bin := *exe
		if bin == "" {
			if bin, err = os.Executable(); err != nil {
				return err
			}
		}
		if strings.Contains(bin, string(filepath.Separator)+"go-build") {
			return fmt.Errorf("%s looks like a temporary `go run` build; install a built binary (go build -o /usr/local/bin/flats ./cmd/flats) and run its install, or pass --executable", bin)
		}
	}
	if EnsureConfig == nil {
		return errors.New("install is not wired")
	}
	cfgPath := *configPath
	if cfgPath == "" {
		if cfgPath = a.env.Getenv("FLATS_CONFIG"); cfgPath != "" && !filepath.IsAbs(cfgPath) {
			return fmt.Errorf("FLATS_CONFIG must be an absolute path, not %q", cfgPath)
		}
	}
	// On Windows the installer upgrades through this command, and it is how a
	// user restarts the service. Without a choice of host, stay on the service's.
	if a.goos() == "windows" && *configPath == "" && *data == "" && len(extra) == 0 {
		dir, err := a.serviceDir()
		if err != nil {
			return err
		}
		installed, err := winservice.InstalledConfig(dir)
		if err != nil {
			return err
		}
		if installed != "" {
			cfgPath, dataDir = installed, ""
		}
	}
	// A running service holds the data lock that preparing the config may
	// need (install.sh reinstalls without stopping it). Stop it, keeping its
	// definition, and start it again if the config cannot be prepared.
	stopped, restart, err := a.stopService()
	if err != nil {
		return err
	}
	if stopped {
		fmt.Fprintln(a.errw, "Stopped the running Flats service to prepare its config.")
	}
	cfgPath, dataDir, err = EnsureConfig(a.ctx, cfgPath, dataDir, extra, a.errw)
	if err != nil {
		if stopped {
			if rerr := restart(); rerr != nil {
				err = errors.Join(err, fmt.Errorf("could not start the previous service again: %w", rerr))
			} else {
				fmt.Fprintln(a.errw, "Started the previous Flats service again.")
			}
		}
		return err
	}
	// launchd and systemd do not inherit the shell environment; the service
	// runs from config.json alone.
	serveArgs := []string{"--config", cfgPath}
	// If writing or loading the new definition fails, put the previous one
	// back and start it again, so a failed reinstall never leaves a
	// previously running host stopped.
	definition := launchd.PlistPath(a.env.Home)
	switch a.goos() {
	case "linux":
		definition = systemd.UnitPath(a.env.Home)
	case "windows":
		dir, err := a.serviceDir()
		if err != nil {
			return err
		}
		definition = winservice.DefinitionPath(dir)
	}
	previous, readErr := os.ReadFile(definition)
	restore := func(err error) error {
		if readErr != nil {
			return err
		}
		if a.goos() == "darwin" {
			_, _ = launchd.Stop(a.ctx, a.launchdOpts())
		}
		if werr := os.WriteFile(definition, previous, 0o644); werr != nil {
			return errors.Join(err, fmt.Errorf("could not restore the previous service definition: %w", werr))
		}
		if !stopped {
			return err
		}
		if rerr := restart(); rerr != nil {
			return errors.Join(err, fmt.Errorf("could not start the previous service again: %w", rerr))
		}
		fmt.Fprintln(a.errw, "Restored and started the previous Flats service.")
		return err
	}

	if a.goos() == "windows" {
		opts := a.windowsOpts()
		opts.Executable, opts.DataDir, opts.Args = *exe, dataDir, serveArgs
		path, started, err := winservice.Install(a.ctx, opts)
		if err != nil {
			return restore(err)
		}
		up := started && a.waitForServer()
		logFile := winservice.LogPath(dataDir)
		if a.jsonOut {
			a.writeJSON(map[string]any{"task": winservice.Task, "definition": path, "config": cfgPath, "log": logFile, "url": a.url, "running": up})
			return nil
		}
		fmt.Fprintf(a.out, "Installed scheduled task %s (%s)\n", winservice.Task, path)
		fmt.Fprintf(a.out, "  config: %s\n", cfgPath)
		fmt.Fprintf(a.out, "  logs:   %s\n", logFile)
		switch {
		case up:
			fmt.Fprintf(a.out, "Flats is running at %s\n", a.url)
		case !started:
			fmt.Fprintln(a.out, "The service is installed and starts at your next login: this session has no desktop to run it in.")
		default:
			fmt.Fprintf(a.out, "The service is installed but %s is not answering yet; check %s.\n", a.url, logFile)
		}
		return nil
	}
	if a.goos() == "linux" {
		path, err := systemd.Install(a.ctx, systemd.Options{Executable: *exe, DataDir: dataDir, Args: serveArgs, Env: map[string]string{"PATH": a.env.Getenv("PATH")}, Home: a.env.Home, Run: systemd.Runner(a.env.Launchd)})
		if err != nil {
			return restore(err)
		}
		up := a.waitForServer()
		if a.jsonOut {
			a.writeJSON(map[string]any{"unit": path, "config": cfgPath, "url": a.url, "running": up})
			return nil
		}
		fmt.Fprintf(a.out, "Installed systemd user service %s (%s)\n", systemd.Unit, path)
		fmt.Fprintf(a.out, "  config: %s\n", cfgPath)
		fmt.Fprintln(a.out, "  logs:   journalctl --user -u flats.service")
		fmt.Fprintln(a.out, "  To keep Flats running while you are logged out: loginctl enable-linger $USER")
		if up {
			fmt.Fprintf(a.out, "Flats is running at %s\n", a.url)
		} else {
			fmt.Fprintf(a.out, "The service is installed but %s is not answering yet; check `systemctl --user status flats`.\n", a.url)
		}
		return nil
	}
	opts := a.launchdOpts()
	opts.Executable = *exe
	opts.DataDir = dataDir
	opts.Args = serveArgs
	opts.Env = map[string]string{"PATH": a.env.Getenv("PATH")}
	res, err := launchd.Install(a.ctx, opts)
	if err != nil {
		return restore(err)
	}
	up := a.waitForServer()
	if a.jsonOut {
		a.writeJSON(map[string]any{"plist": res.PlistPath, "method": res.Method, "program": res.Job.Program, "config": cfgPath,
			"stdout": res.Job.Stdout, "stderr": res.Job.Stderr, "url": a.url, "running": up})
		return nil
	}
	fmt.Fprintf(a.out, "Installed launchd agent %s (%s)\n", launchd.Label, res.PlistPath)
	fmt.Fprintf(a.out, "  runs:   %s\n", strings.Join(res.Job.Program, " "))
	fmt.Fprintf(a.out, "  logs:   %s\n          %s\n", res.Job.Stdout, res.Job.Stderr)
	if up {
		fmt.Fprintf(a.out, "Flats is running at %s\n", a.url)
	} else {
		fmt.Fprintf(a.out, "The agent is loaded but %s is not answering yet; check the logs above or run `flats status`.\n", a.url)
	}
	return nil
}

// stopService stops the installed Flats service if it runs, keeping its
// plist or unit, and returns how to start it again.
func (a *app) stopService() (bool, func() error, error) {
	if a.goos() == "windows" {
		opts := a.windowsOpts()
		stopped, err := winservice.Stop(a.ctx, opts)
		return stopped, func() error { return winservice.Start(a.ctx, opts) }, err
	}
	if a.goos() == "linux" {
		opts := systemd.Options{Home: a.env.Home, Run: systemd.Runner(a.env.Launchd)}
		stopped, err := systemd.Stop(a.ctx, opts)
		return stopped, func() error { return systemd.Start(a.ctx, opts) }, err
	}
	opts := a.launchdOpts()
	stopped, err := launchd.Stop(a.ctx, opts)
	return stopped, func() error { return launchd.Start(a.ctx, opts) }, err
}

// waitForServer polls /api/status until it answers or InstallWait passes.
func (a *app) waitForServer() bool {
	wait := a.env.InstallWait
	if wait <= 0 {
		wait = 10 * time.Second
	}
	deadline := time.Now().Add(wait)
	c := a.client()
	for {
		if _, err := c.call(a.ctx, http.MethodGet, "/api/status", nil, nil, nil); err == nil {
			return true
		}
		if time.Now().After(deadline) || a.ctx.Err() != nil {
			return false
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// uninstallAgentNote ends the text output of uninstall. Removing the service
// does not touch the files that `flats agent-setup docs` edits.
const uninstallAgentNote = "Agent files are left as they are. `flats agent-setup docs --undo` reverts a setup made with `flats agent-setup docs`."

func (a *app) uninstall(args []string) error {
	fs := a.flags("uninstall")
	if _, err := a.parse(fs, args, 0, 0); err != nil {
		return err
	}
	if err := a.requireServicePlatform(); err != nil {
		return err
	}
	if a.goos() == "windows" {
		removed, err := winservice.Uninstall(a.ctx, a.windowsOpts())
		if err != nil {
			return err
		}
		if a.jsonOut {
			a.writeJSON(map[string]any{"removed": removed})
			return nil
		}
		if removed {
			fmt.Fprintf(a.out, "Removed scheduled task %s. Your flats and data are kept.\n", winservice.Task)
		} else {
			fmt.Fprintln(a.out, "The scheduled task was not installed.")
		}
		fmt.Fprintln(a.out, uninstallAgentNote)
		return nil
	}
	if a.goos() == "linux" {
		removed, err := systemd.Uninstall(a.ctx, systemd.Options{Home: a.env.Home, Run: systemd.Runner(a.env.Launchd)})
		if err != nil {
			return err
		}
		if removed {
			fmt.Fprintf(a.out, "Removed systemd user service %s. Your flats and data are kept.\n", systemd.Unit)
		} else {
			fmt.Fprintln(a.out, "The systemd user service was not installed.")
		}
		fmt.Fprintln(a.out, uninstallAgentNote)
		return nil
	}
	removed, err := launchd.Uninstall(a.ctx, a.launchdOpts())
	if err != nil {
		return err
	}
	if a.jsonOut {
		a.writeJSON(map[string]any{"removed": removed})
		return nil
	}
	if removed {
		fmt.Fprintf(a.out, "Removed launchd agent %s. Your flats and data are kept.\n", launchd.Label)
	} else {
		fmt.Fprintln(a.out, "The launchd agent was not installed.")
	}
	fmt.Fprintln(a.out, uninstallAgentNote)
	return nil
}

func (a *app) windowsTaskState() *windowsTask {
	task := &windowsTask{Name: winservice.Task}
	installed, err := winservice.Installed(a.ctx, a.windowsOpts())
	if err != nil {
		task.Problem = err.Error()
		return task
	}
	task.Installed = installed
	if installed {
		if task.Running, err = winservice.Running(a.windowsOpts()); err != nil {
			task.Problem = err.Error()
		}
	}
	return task
}

// windowsTask is the state of the Windows service in `flats status`.
type windowsTask struct {
	Name      string `json:"name"`
	Installed bool   `json:"installed"`
	Running   bool   `json:"running"`
	Problem   string `json:"problem,omitempty"` // why the two above are not known
}

func (a *app) status(args []string) error {
	fs := a.flags("status")
	if _, err := a.parse(fs, args, 0, 0); err != nil {
		return err
	}
	var sys json.RawMessage
	resp, serr := a.client().call(a.ctx, http.MethodGet, "/api/status", nil, nil, nil)
	if serr == nil {
		sys = resp.Body
	}
	var ld *launchd.Status
	if a.goos() == "darwin" {
		if st, err := launchd.GetStatus(a.ctx, a.launchdOpts()); err == nil {
			ld = &st
		}
	}
	var task *windowsTask
	if a.goos() == "windows" {
		task = a.windowsTaskState()
	}
	if a.jsonOut {
		out := map[string]any{"url": a.url, "server": sys, "launchd": ld}
		if task != nil {
			out["task"] = task
		}
		if serr != nil {
			out["server_error"] = serr.Error()
		}
		a.writeJSON(out)
		if serr != nil {
			return exitCode(ExitError)
		}
		return nil
	}
	w := a.out
	if serr != nil {
		fmt.Fprintf(w, "server:  not reachable at %s\n", a.url)
	} else {
		fmt.Fprintf(w, "server:  running at %s\n", a.url)
		var body map[string]json.RawMessage
		if json.Unmarshal(sys, &body) == nil {
			for _, k := range sortedKeys(body) {
				if k == "ok" {
					continue
				}
				fmt.Fprintf(w, "  %s: %s\n", k, indentJSON(body[k], "  "))
			}
			if hasPublicHosts(body["system"]) {
				fmt.Fprintf(w, "  note: the public hosts above serve public flats. %s %s\n", publicURLNotice, signInHostsNote)
			}
			if note := requireAuthNote(body["system"]); note != "" {
				fmt.Fprintf(w, "  note: %s\n", note)
			}
		}
	}
	if task != nil {
		switch {
		case task.Problem != "":
			fmt.Fprintf(w, "service: scheduled task %s: %s\n", task.Name, task.Problem)
		case !task.Installed:
			fmt.Fprintln(w, "service: not installed")
		case task.Running:
			fmt.Fprintf(w, "service: scheduled task %s, running\n", task.Name)
		default:
			fmt.Fprintf(w, "service: scheduled task %s, stopped\n", task.Name)
		}
	}
	if ld != nil {
		switch {
		case ld.Loaded:
			line := "launchd: loaded"
			if ld.State != "" {
				line += ", " + ld.State
			}
			if ld.PID > 0 {
				line += fmt.Sprintf(", pid %d", ld.PID)
			}
			if ld.LastExit != "" {
				line += ", last exit " + ld.LastExit
			}
			fmt.Fprintln(w, line)
		case ld.Installed:
			fmt.Fprintf(w, "launchd: plist present but not loaded (%s); run `flats install` again\n", ld.PlistPath)
		default:
			fmt.Fprintln(w, "launchd: not installed (`flats install` runs the server at login)")
		}
	}
	if serr != nil {
		return serr
	}
	return nil
}

// requireAuthNote is the note of `flats status` for portal.require_auth (docs/spec/portal-require-auth.md, rule 11). It
// is empty with the setting off, and for a host that does not send the members.
func requireAuthNote(raw json.RawMessage) string {
	var sys struct {
		On      bool      `json:"portal_require_auth"`
		Refused *[]string `json:"portal_refused"`
	}
	if json.Unmarshal(raw, &sys) != nil || !sys.On {
		return ""
	}
	note := "portal.require_auth is on, so Portal serves only flats that have sign-in."
	switch {
	case sys.Refused == nil:
		note += " The refused flats cannot be read now."
	case len(*sys.Refused) > 0:
		names := *sys.Refused
		list := strings.Join(names[:min(len(names), requireAuthNoteMax)], ", ")
		if len(names) > requireAuthNoteMax {
			list += fmt.Sprintf(", and %d more", len(names)-requireAuthNoteMax)
		}
		note += " Portal does not serve these flats: " + list + ". The Networks section of each flat in the console says what to do, or turn the setting off in the console."
	}
	return note
}

// requireAuthNoteMax is how many refused flats the note of `flats status` names.
const requireAuthNoteMax = 10

// hasPublicHosts reports whether a status "system" object lists public
// (Portal) hosts with URLs.
func hasPublicHosts(raw json.RawMessage) bool {
	var sys struct {
		Public *struct {
			Hosts []struct {
				URL string `json:"url"`
			} `json:"hosts"`
		} `json:"public"`
	}
	if json.Unmarshal(raw, &sys) != nil || sys.Public == nil {
		return false
	}
	for _, h := range sys.Public.Hosts {
		if h.URL != "" {
			return true
		}
	}
	return false
}

func indentJSON(raw json.RawMessage, prefix string) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	b, err := json.MarshalIndent(v, prefix, "  ")
	if err != nil {
		return string(raw)
	}
	return string(b)
}

// --- MCP setup ---

func (a *app) mcpConfig(args []string) error {
	fs := a.flags("mcp-config")
	if _, err := a.parse(fs, args, 0, 0); err != nil {
		return err
	}
	// Verified 2026-10-03 by scripts/agent-gate.sh: Claude Code 2.1.287
	// (--mcp-config), codex-cli 0.160.0 (mcp_servers.flats.url plus
	// default_tools_approval_mode) and cursor-agent 2026.10.01 (.cursor/mcp.json)
	// each deployed a flat over this endpoint.
	// Verified 2026-12-01 with agy 1.5.20: `agy mcp add` writes
	// mcpServers.flats.serverUrl to ~/.gemini/config/mcp_config.json and both
	// the plugin and direct routes reach the host over MCP (not part of
	// scripts/agent-gate.sh).
	endpoint := strings.TrimRight(a.url, "/") + "/mcp"
	claude := fmt.Sprintf("claude mcp add --transport http flats %s", endpoint)
	codexCmd := fmt.Sprintf("codex mcp add flats --url %s", endpoint)
	codexTOML := fmt.Sprintf("[mcp_servers.flats]\nurl = %q\n# needed for `codex exec`; interactive sessions can prompt instead\ndefault_tools_approval_mode = \"approve\"\n", endpoint)
	cursor, _ := json.MarshalIndent(map[string]any{"mcpServers": map[string]any{"flats": map[string]string{"url": endpoint}}}, "", "  ")
	antigravityCmd := fmt.Sprintf("agy mcp add flats %s", endpoint)
	antigravity, _ := json.MarshalIndent(map[string]any{"mcpServers": map[string]any{"flats": map[string]string{"serverUrl": endpoint}}}, "", "  ")
	remote := !isLoopbackURL(a.url)
	withToken := tokenForms(endpoint)

	if a.jsonOut {
		out := map[string]any{
			"url":         endpoint,
			"claude":      map[string]string{"command": claude},
			"codex":       map[string]string{"command": codexCmd, "file": "~/.codex/config.toml", "toml": codexTOML},
			"cursor":      map[string]any{"file": ".cursor/mcp.json (project) or ~/.cursor/mcp.json (global)", "json": json.RawMessage(cursor)},
			"antigravity": map[string]any{"command": antigravityCmd, "file": "~/.gemini/config/mcp_config.json (global) or .agents/mcp_config.json (workspace)", "json": json.RawMessage(antigravity)},
		}
		if remote {
			out["with_token"] = map[string]any{"note": "A client can send a client token, which names it in the host's records and limits it to its scope. The host does not require one yet.",
				"claude": withToken.claude, "codex_toml": withToken.codex,
				"cursor_json": json.RawMessage(withToken.cursor), "vscode_json": json.RawMessage(withToken.vscode)}
		}
		a.writeJSON(out)
		return nil
	}
	fmt.Fprintf(a.out, `Flats MCP endpoint: %s  (Streamable HTTP)

Claude Code:
  %s
  (add --scope user to make it available in every project)

Codex (~/.codex/config.toml):
%s
  or: %s
  Flats requires operator approval for every version creation, deployment, rollback,
  deletion and visibility change in both directions. Client auto-approval
  permits Draft edits and pending requests; it does not make a version live
  or grant operator authority. Exception: while Autopilot (console Settings >
  Experiments) is on, agents may decide requests of the operations it allows,
  so an auto-approved agent can make those live. Use only with trusted agents.
  Discover runtime APIs: read flats://docs/runtime-api/v1 or call
  get_runtime_reference with {} (no installed skill required).

Cursor (.cursor/mcp.json in a project, or ~/.cursor/mcp.json for all projects):
%s

Antigravity (~/.gemini/config/mcp_config.json for all projects, or .agents/mcp_config.json in a workspace):
  %s
  or in mcp_config.json:
%s
`, endpoint, claude, indent(codexTOML, "  "), codexCmd, indent(string(cursor)+"\n", "  "), antigravityCmd, indent(string(antigravity)+"\n", "  "))
	fmt.Fprint(a.out, "\nThe Flats plugin for these clients runs `flats mcp` instead of the direct setup above; choose its host with `flats connect <url>`.\n"+
		"Use either the plugin or the direct registration, not both (in Antigravity, both register `flats_flats` and `flats`).\n"+
		"The plugin needs the flats CLI on the agent's PATH. The person who sets up the agent client installs it with:\n"+
		"  claude plugin marketplace add gosuda/flats && claude plugin install flats@flats\n"+
		"  codex plugin marketplace add gosuda/flats && codex plugin add flats@flats\n"+
		"  agy plugin install https://github.com/gosuda/flats\n"+
		"For Cursor, see https://github.com/gosuda/flats/blob/main/docs/agents.md#plugin\n")
	if remote {
		fmt.Fprintf(a.out, "\nA client of a host that is not at a loopback address can send a client token, which names it in the host's\n"+
			"records and limits it to its scope. The host does not require one yet. Make one on the host with\n"+
			"`flats token create NAME --scope agent`, and give it to the client in place of <token>:\n"+
			"  Claude Code:\n    %s\n"+
			"  Codex (~/.codex/config.toml; set FLATS_TOKEN to the token in the environment of codex):\n%s\n"+
			"  Cursor (.cursor/mcp.json):\n%s\n"+
			"  VS Code (.vscode/mcp.json):\n%s\n"+
			"The plugin's `flats mcp` sends the token that `flats connect %s --token-stdin` saved, or FLATS_TOKEN.\n",
			withToken.claude, indent(withToken.codex, "    "), indent(string(withToken.cursor)+"\n", "    "), indent(string(withToken.vscode)+"\n", "    "), strings.TrimRight(a.url, "/"))
		fmt.Fprintln(a.out, "\nNote: save_draft_from_dir only works for agents on the Flats host (loopback URL).")
	}
	return nil
}

// clientTokenForms are the setups of rule 72 of docs/spec/built-in-auth.md: each client sends a client token in a
// header, with a placeholder in place of the token.
type clientTokenForms struct {
	claude, codex  string
	cursor, vscode []byte
}

func tokenForms(endpoint string) clientTokenForms {
	const header = "Bearer <token>"
	headers := map[string]string{"Authorization": header}
	return clientTokenForms{
		claude: fmt.Sprintf("claude mcp add --transport http flats %s --header %q", endpoint, "Authorization: "+header),
		codex:  fmt.Sprintf("[mcp_servers.flats]\nurl = %q\nbearer_token_env_var = \"FLATS_TOKEN\"\n", endpoint),
		cursor: indentedJSON(map[string]any{"mcpServers": map[string]any{"flats": map[string]any{"url": endpoint, "headers": headers}}}),
		vscode: indentedJSON(map[string]any{"servers": map[string]any{"flats": map[string]any{"type": "http", "url": endpoint, "headers": headers}}}),
	}
}

// indentedJSON is json.MarshalIndent without the escape of <, > and &, so that a person can copy the placeholder.
func indentedJSON(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

func indent(s, prefix string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i := range lines {
		lines[i] = prefix + lines[i]
	}
	return strings.Join(lines, "\n")
}

// isLoopbackURL reports whether rawURL is at a loopback address as rule 50 says, on any port: the scheme http and a
// host that, compared as parsed, is a loopback address or the name localhost. mcp-config prints the token forms for
// every other URL (rule 72).
func isLoopbackURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "http" {
		return false
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	return (ip != nil && ip.IsLoopback()) || strings.EqualFold(host, "localhost")
}
