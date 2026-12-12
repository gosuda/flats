package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/gosuda/flats/internal/core"
	"github.com/gosuda/flats/internal/store"
)

const KeyUsage = `key ls [--config path | --data dir]
       flats key set tailscale|zrok|netbird|webhook-url|webhook-secret [--from-file path] [--config path | --data dir]   (value from stdin)
       flats key rm tailscale|zrok|netbird|webhook-url|webhook-secret [--config path | --data dir]`

// KeyCommand runs `flats key <subcommand>`: it manages the operator keys in
// flats.db while the host is stopped, like `flats config set`. A key is read
// from stdin (without echo on a terminal) or --from-file, never from the
// command line. The Tailscale and NetBird keys are stored for every new node
// or peer; a zrok token waits for the next start, which connects it when no
// account is connected yet.
func KeyCommand(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return usagef("missing subcommand")
	}
	c := &configCmd{ctx: ctx, out: out}
	name, rest := args[0], args[1:]
	switch name {
	case "ls", "set", "rm":
	default:
		return usagef("unknown subcommand %q", name)
	}
	fs := c.flags("key " + name)
	fromFile := ""
	if name == "set" {
		fs.StringVar(&fromFile, "from-file", "", "read the key from this file instead of stdin")
	}
	want := 1
	if name == "ls" {
		want = 0
	}
	pos, extra, err := c.parse(rest, want)
	if err != nil {
		return err
	}
	if len(extra) > 0 {
		return usagef("unexpected argument %q", extra[0])
	}
	id := ""
	if want == 1 {
		if id = pos[0]; id == core.HostKeyConsoleOIDC {
			return usagef("%s is the client secret of console sign-in, and it keeps its binding to an issuer and a client ID: "+
				"set it with `flats auth oidc secret set --issuer URL --client-id ID` and remove it with `flats auth oidc secret rm`, on the running host", id)
		}
		if !slices.Contains(core.HostKeyIDs, id) {
			return usagef("unknown key %q: use tailscale, zrok, netbird, webhook-url or webhook-secret", id)
		}
	}

	dataDir, keyFile, st, done, err := c.openOffline()
	if err != nil {
		return err
	}
	defer done()
	dbPath := filepath.Join(dataDir, "flats.db")

	switch name {
	case "ls":
		return listKeys(ctx, st, out)
	case "rm":
		return removeKey(ctx, st, id, out)
	}
	value, err := readKeyValue(id, fromFile, in, out)
	if err != nil {
		return err
	}
	if err := core.CheckHostKeyValue(id, value); err != nil {
		return &ActionError{err}
	}
	if err := core.CheckSecretKey(ctx, keyFile, st); err != nil {
		return &ActionError{err}
	}
	if err := core.PutHostKeyValue(ctx, keyFile, st, id, value, core.KeySourceCLI, time.Now(), commandAudit()); err != nil {
		return err
	}
	switch id {
	case core.HostKeyTailscale:
		c.printf("stored the Tailscale auth key in %s; new tailnet nodes use it from the next start\n", dbPath)
	case core.HostKeyNetbird:
		c.printf("stored the NetBird setup key in %s; new NetBird peers register with it from the next start\n", dbPath)
	case core.HostKeyWebhookURL:
		c.printf("stored the webhook URL in %s; events are sent when both webhook keys are stored\n", dbPath)
	case core.HostKeyWebhookSecret:
		c.printf("stored the webhook secret in %s; events are sent when both webhook keys are stored\n", dbPath)
	default:
		c.printf("stored the %s key in %s; the next start connects %s with it if none is connected yet\n", id, dbPath, id)
	}
	return nil
}

// openOffline takes the host lock of the selected configuration's data
// directory, checks that flats.db belongs to that configuration, and opens
// it. done closes the store and releases the lock.
func (c *configCmd) openOffline() (dataDir string, keyFile core.KeyFile, st *store.Store, done func(), err error) {
	configPath, _, err := c.paths()
	if err != nil {
		return "", core.KeyFile{}, nil, nil, err
	}
	_, cfg, err := load(configPath)
	if err != nil {
		return "", core.KeyFile{}, nil, nil, err
	}
	dataDir = cfg.Host.DataDir
	keyFile = core.NewKeyFile(dataDir, cfg.Host.SecretKeyPath)
	lock, err := lockOffline(dataDir)
	if err != nil {
		return "", core.KeyFile{}, nil, nil, err
	}
	dbPath := filepath.Join(dataDir, "flats.db")
	info, err := inspectDB(dbPath)
	if err == nil && (info.Binding == nil || info.Binding.InstanceID != cfg.Host.InstanceID) {
		err = actionf("%s is not the database of %s; run `flats config init` or start the host once first", dbPath, configPath)
	}
	if err == nil {
		st, err = store.Open(dbPath)
	}
	if err != nil {
		lock.Close()
		return "", core.KeyFile{}, nil, nil, err
	}
	return dataDir, keyFile, st, func() { st.Close(); lock.Close() }, nil
}

// readKeyValue prompts without echo on a terminal.
func readKeyValue(id, fromFile string, in io.Reader, out io.Writer) (string, error) {
	if fromFile != "" {
		return readKeyFile(fromFile, "--from-file")
	}
	if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fmt.Fprintf(out, "%s key: ", id)
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(out)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	}
	if in == nil {
		return "", usagef("no key on stdin: pipe the key in, or use --from-file")
	}
	b, err := io.ReadAll(io.LimitReader(in, 64<<10))
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(b))
	if v == "" {
		return "", usagef("no key on stdin: pipe the key in, or use --from-file")
	}
	return v, nil
}

func listKeys(ctx context.Context, st *store.Store, out io.Writer) error {
	rows, err := st.ListHostKeys(ctx)
	if err != nil {
		return err
	}
	byID := map[string]store.HostKey{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	// console-oidc is listed too; only `flats auth oidc secret` changes it.
	for _, id := range append(slices.Clone(core.HostKeyIDs), core.HostKeyConsoleOIDC) {
		r, ok := byID[id]
		state := "none"
		switch {
		case !ok:
		case r.HasValue() && (id == core.HostKeyWebhookURL || id == core.HostKeyWebhookSecret || id == core.HostKeyConsoleOIDC):
			state = "set"
		case r.HasValue() && (id == core.HostKeyTailscale || id == core.HostKeyNetbird):
			state = "stored"
		case r.HasValue():
			state = "waiting for the next start"
		default:
			state = "connected"
		}
		line := fmt.Sprintf("%-14s %s", id, state)
		if ok {
			line += fmt.Sprintf(" (from %s, %s)", r.Source, r.UpdatedAt.Local().Format(time.DateTime))
			if r.LastError != "" {
				line += "; last error: " + r.LastError
			}
		}
		fmt.Fprintln(out, line)
	}
	return nil
}

func removeKey(ctx context.Context, st *store.Store, id string, out io.Writer) error {
	r, err := st.GetHostKey(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		fmt.Fprintf(out, "no %s key is stored\n", id)
		return nil
	}
	if err != nil {
		return err
	}
	if !r.HasValue() {
		return actionf("%s is connected and keeps no key in flats.db; disconnect it in the console (Settings > Keys)", id)
	}
	if err := st.DeleteHostKey(ctx, id, commandAudit()); err != nil {
		return err
	}
	switch id {
	case core.HostKeyTailscale:
		fmt.Fprintln(out, "removed the Tailscale auth key; new tailnet nodes wait for an interactive login")
	case core.HostKeyNetbird:
		fmt.Fprintln(out, "removed the NetBird setup key; running peers keep working, new ones cannot register until a key is stored")
	case core.HostKeyWebhookURL:
		fmt.Fprintln(out, "removed the webhook URL; the webhook is off")
	case core.HostKeyWebhookSecret:
		fmt.Fprintln(out, "removed the webhook secret; the webhook is off")
	default:
		fmt.Fprintf(out, "removed the waiting %s key\n", id)
	}
	return nil
}
