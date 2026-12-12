package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/gosuda/flats/internal/core"
)

// `flats auth` and `flats token` of docs/spec/built-in-auth.md (rules 16, 38, 50 and 71): host commands, which call
// /api/auth and /api/tokens with the local credential that the running host wrote to its data directory.

// DataDir finds the data directory as `flats audit ls` does (--config, --data, FLATS_CONFIG or the default).
// internal/clihooks wires it, as it wires Serve, for both entry points.
var DataDir func(configFlag, dataFlag string) (string, error)

const hostOnly = "Every form works only on the host: it sends the local credential that the running host wrote to its data\n" +
	"directory, so run it as the user of the host, for example with `sudo -u` or `docker exec`. --config and --data\n" +
	"choose the data directory as they do for `flats audit ls`."

const authAbout = "Sets up who can sign in to the console of this host: an OpenID Connect issuer, the client ID that the\n" +
	"provider gave, and an allowlist of email addresses and sub:<subject> entries (no @domain entries).\n\n" +
	"status prints the setting, the binding of the client secret and the numbers of sessions and tokens; --json prints\n" +
	"the API response. oidc set replaces the whole setting, allow add and allow rm change the list, and oidc off removes\n" +
	"the setting and its client secret. oidc secret set reads the client secret from the terminal without echo, or from\n" +
	"a pipe, and binds it to the issuer and the client ID; oidc secret rm removes it.\n\n" + hostOnly + "\n\n" +
	core.NotRequiredYet

const tokenAbout = "Makes, lists and revokes the client tokens of this host. A token has a name, the scope agent or read, and\n" +
	"an optional expiry from 1 hour to 2 years away (--expires 720h, 90d or an RFC 3339 time). create prints the\n" +
	"value once, on standard output; no other command shows it.\n\n" + hostOnly + "\n\n" +
	core.NotRequiredYet

// authView mirrors core.AuthView.
type authView struct {
	OIDC *struct {
		Issuer       string   `json:"issuer"`
		ClientID     string   `json:"client_id"`
		Allow        []string `json:"allow"`
		Seq          int64    `json:"seq"`
		ClientSecret *struct {
			Issuer    string     `json:"issuer"`
			ClientID  string     `json:"client_id"`
			Stored    bool       `json:"stored"`
			UpdatedAt *time.Time `json:"updated_at"`
		} `json:"client_secret"`
		LastCheck *struct {
			At    time.Time `json:"at"`
			Error string    `json:"error"`
		} `json:"last_check"`
	} `json:"oidc"`
	Loopback string `json:"loopback"`
	Sessions int    `json:"sessions"`
	Tokens   int    `json:"tokens"`
}

// tokenView mirrors core.TokenView, with the value of a creation.
type tokenView struct {
	Name       string     `json:"name"`
	Scope      string     `json:"scope"`
	CreatedAt  time.Time  `json:"created_at"`
	CreatedBy  string     `json:"created_by"`
	ExpiresAt  *time.Time `json:"expires_at"`
	Expired    bool       `json:"expired"`
	LastUsedAt *time.Time `json:"last_used_at"`
	Value      string     `json:"value,omitempty"`
}

// hostFlags adds --config and --data, which choose the data directory of the local credential.
func hostFlags(fs *flag.FlagSet) (configFlag, dataFlag *string) {
	return fs.String("config", "", "the `path` of config.json, which names the data directory"),
		fs.String("data", "", "the data `dir`ectory of the host")
}

// hostCred is the credential of a request; fromEnv says that it is the value of FLATS_TOKEN.
type hostCred struct {
	value   string
	fromEnv bool
}

// errNoDataDir is the answer of a flats binary whose DataDir hook is not wired.
var errNoDataDir = errors.New("this flats binary cannot find the data directory of the host")

// credential picks the credential of a request to a.url (rules 50 and 71): FLATS_TOKEN when it is set, else the
// local credential of the data directory when the URL is at its loopback address and port, else the token saved with
// a URL of the same origin, else none. localErr says why the local credential could not be read: a host command stops
// on it, and any other command goes on without the local credential.
func (a *app) credential(configFlag, dataFlag string) (cred hostCred, localErr error) {
	if t := a.env.Getenv("FLATS_TOKEN"); t != "" {
		return hostCred{value: t, fromEnv: true}, nil
	}
	value, port, err := readLocalCredential(configFlag, dataFlag)
	if err == nil && atLocalCredential(a.url, port) {
		return hostCred{value: value}, nil
	}
	return hostCred{value: a.savedToken()}, err
}

func readLocalCredential(configFlag, dataFlag string) (string, int, error) {
	if DataDir == nil {
		return "", 0, errNoDataDir
	}
	dir, err := DataDir(configFlag, dataFlag)
	if err != nil {
		return "", 0, err
	}
	return core.ReadLocalCredential(dir)
}

// hostCredential is the credential of a host command. A local credential that cannot be read stops the command, which
// cannot work without it.
func (a *app) hostCredential(configFlag, dataFlag string) (hostCred, error) {
	cred, err := a.credential(configFlag, dataFlag)
	switch {
	case errors.Is(err, errNoDataDir):
		return hostCred{}, err
	case err != nil:
		return hostCred{}, fmt.Errorf("cannot read the local credential of the host: %w. This command works only on the host, with a running host: run it as the user of the host, "+
			"for example `sudo -u <user> flats ...` or `docker exec <container> flats ...`, and choose its data directory with --config or --data", err)
	}
	return cred, nil
}

// atLocalCredential reports whether rawURL is at the loopback address of a local credential for port (rule 50): the
// scheme http, a host that is an IP address in 127.0.0.0/8, ::1 or the name localhost, compared as parsed, and the
// port, a URL without a port having port 80.
func atLocalCredential(rawURL string, port int) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "http" {
		return false
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); (ip == nil || !ip.IsLoopback()) && !strings.EqualFold(host, "localhost") {
		return false
	}
	p := u.Port()
	if p == "" {
		p = "80"
	}
	return p == strconv.Itoa(port)
}

// origin is the scheme, host and port of u, a missing port being the default port of the scheme (rule 71).
func origin(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	return u.Scheme + "://" + strings.ToLower(u.Hostname()) + ":" + port
}

// clientWith is the client of base that sends cred, or no credential when cred is empty.
func (a *app) clientWith(base, cred string) *client {
	c := &client{base: strings.TrimRight(base, "/"), hc: a.env.HTTP}
	if cred != "" {
		c.hc, c.bearer = sameOriginAuth(c.hc), cred
	}
	return c
}

// sameOriginAuth returns a copy of hc whose redirects to another origin carry no Authorization (rule 71); the Go
// client by itself keeps it on another port or scheme of the same host.
func sameOriginAuth(hc *http.Client) *http.Client {
	out := *hc
	next := hc.CheckRedirect
	out.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if origin(req.URL) != origin(via[0].URL) {
			req.Header.Del("Authorization")
		}
		if next != nil {
			return next(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	return &out
}

// hostCall calls a host command route with cred and decodes its answer into out.
func (a *app) hostCall(cred hostCred, method, path string, in, out any) (response, error) {
	resp, err := a.clientWith(a.url, cred.value).call(a.ctx, method, path, nil, in, out)
	var ae *apiError
	if !errors.As(err, &ae) {
		return resp, err
	}
	switch {
	case ae.Status == http.StatusNotFound && !json.Valid(ae.Raw):
		// The mux of an older host answers an unknown route with text; a 404 of this host is a JSON error.
		return resp, fmt.Errorf("the Flats host at %s is older than this command: it has no route %s %s. Update the host, then run the command again", a.url, method, path)
	case (ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden) && cred.fromEnv:
		// FLATS_TOKEN wins over the local credential (rule 71), so the host's advice alone does not help in this shell.
		return resp, ae.withHint("flats sent FLATS_TOKEN, and a client token never opens a host command. Unset FLATS_TOKEN, then run the command again on the host")
	}
	return resp, err
}

// hostAction runs a host command that answers an action result and prints its message.
func (a *app) hostAction(cred hostCred, method, path string, body any) error {
	var res actionResult
	resp, err := a.hostCall(cred, method, path, body, &res)
	if err != nil {
		return err
	}
	if a.jsonOut {
		a.emitRaw(resp)
		return nil
	}
	fmt.Fprintln(a.out, res.Message)
	return nil
}

func (a *app) auth(args []string) error {
	if len(args) == 0 {
		return usagef("missing subcommand (status or oidc)")
	}
	sub, args := args[0], args[1:]
	fs := a.flags("auth")
	configFlag, dataFlag := hostFlags(fs)
	switch sub {
	case "status":
		if _, err := a.parse(fs, args, 0, 0); err != nil {
			return err
		}
		return a.authStatus(*configFlag, *dataFlag)
	case "oidc":
		if len(args) == 0 {
			return usagef("missing oidc subcommand (set, allow, off or secret)")
		}
		host := func(method, path string, body any) error {
			cred, err := a.hostCredential(*configFlag, *dataFlag)
			if err != nil {
				return err
			}
			return a.hostAction(cred, method, path, body)
		}
		sub, args = args[0], args[1:]
		switch sub {
		case "set":
			issuer := fs.String("issuer", "", "the https `URL` of the issuer")
			clientID := fs.String("client-id", "", "the client `ID` that the provider gave")
			var allow stringsFlag
			fs.Var(&allow, "allow", "an allowlist `ENTRY`, once for each: an email address or sub:<subject>")
			if _, err := a.parse(fs, args, 0, 0); err != nil {
				return err
			}
			if err := needFlags(fs, "issuer", "client-id", "allow"); err != nil {
				return err
			}
			return host(http.MethodPut, "/api/auth/oidc", map[string]any{"issuer": *issuer, "client_id": *clientID, "allow": []string(allow)})
		case "allow":
			if len(args) == 0 || (args[0] != "add" && args[0] != "rm") {
				return usagef("allow needs add or rm, then one or more entries")
			}
			entries, err := a.parse(fs, args[1:], 1, -1)
			if err != nil {
				return err
			}
			member := map[string]string{"add": "add", "rm": "remove"}[args[0]]
			return host(http.MethodPatch, "/api/auth/oidc", map[string]any{member: entries})
		case "off":
			if _, err := a.parse(fs, args, 0, 0); err != nil {
				return err
			}
			return host(http.MethodDelete, "/api/auth/oidc", nil)
		case "secret":
			return a.authSecret(fs, args, configFlag, dataFlag, host)
		}
		return usagef("unknown oidc subcommand %q (use set, allow, off or secret)", sub)
	}
	return usagef("unknown auth subcommand %q (use status or oidc)", sub)
}

func (a *app) authSecret(fs *flag.FlagSet, args []string, configFlag, dataFlag *string, host func(method, path string, body any) error) error {
	if len(args) == 0 {
		return usagef("missing secret subcommand (set or rm)")
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "set":
		issuer := fs.String("issuer", "", "the https `URL` of the issuer that the client secret belongs to")
		clientID := fs.String("client-id", "", "the client `ID` that the client secret belongs to")
		if _, err := a.parse(fs, args, 0, 0); err != nil {
			return err
		}
		if err := needFlags(fs, "issuer", "client-id"); err != nil {
			return err
		}
		// The credential first: a user who cannot read the data directory is refused before typing the secret.
		cred, err := a.hostCredential(*configFlag, *dataFlag)
		if err != nil {
			return err
		}
		value, err := a.readSecret("the console sign-in client secret", "flats auth oidc secret set --issuer "+*issuer+" --client-id "+*clientID)
		if err != nil {
			return err
		}
		return a.hostAction(cred, http.MethodPut, "/api/auth/oidc/secret", map[string]string{"value": value, "issuer": *issuer, "client_id": *clientID})
	case "rm":
		if _, err := a.parse(fs, args, 0, 0); err != nil {
			return err
		}
		return host(http.MethodDelete, "/api/auth/oidc/secret", nil)
	}
	return usagef("unknown oidc secret subcommand %q (use set or rm)", sub)
}

// needFlags refuses a missing flag as a usage error (rule 16).
func needFlags(fs *flag.FlagSet, names ...string) error {
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	for _, n := range names {
		if !given[n] {
			return usagef("missing --%s", n)
		}
	}
	return nil
}

func (a *app) authStatus(configFlag, dataFlag string) error {
	cred, err := a.hostCredential(configFlag, dataFlag)
	if err != nil {
		return err
	}
	var v authView
	resp, err := a.hostCall(cred, http.MethodGet, "/api/auth", nil, &v)
	if err != nil {
		return err
	}
	if a.jsonOut {
		a.emitRaw(resp)
		return nil
	}
	w := a.out
	if o := v.OIDC; o == nil {
		fmt.Fprintln(w, "Console sign-in: off. Set it up with `flats auth oidc set --issuer URL --client-id ID --allow ENTRY`.")
	} else {
		fmt.Fprintf(w, "Console sign-in (sequence %d):\n  issuer: %s\n  client ID: %s\n  allowlist (%d):\n", o.Seq, o.Issuer, o.ClientID, len(o.Allow))
		for _, e := range o.Allow {
			fmt.Fprintf(w, "    %s\n", e)
		}
		switch cs := o.ClientSecret; {
		case cs == nil:
			fmt.Fprintln(w, "  client secret: none (sign-in uses a public client with PKCE)")
		case !cs.Stored:
			fmt.Fprintf(w, "  client secret: gone (`flats secret reset` removed its value), so sign-in uses a public client; set it again with `flats auth oidc secret set --issuer %s --client-id %s`\n", cs.Issuer, cs.ClientID)
		default:
			// This host always sends the time of a stored secret; another host may not.
			at := ""
			if cs.UpdatedAt != nil {
				at = ", set " + cs.UpdatedAt.Local().Format(timeFmt)
			}
			fmt.Fprintf(w, "  client secret: stored%s, for issuer %s and client ID %s\n", at, cs.Issuer, cs.ClientID)
		}
		if cs := o.ClientSecret; cs != nil && cs.Stored && (cs.Issuer != o.Issuer || cs.ClientID != o.ClientID) {
			fmt.Fprintf(w, "  warning: the client secret belongs to another issuer or client ID, so sign-in will not send it; set it again with `flats auth oidc secret set --issuer %s --client-id %s`\n", o.Issuer, o.ClientID)
		}
		if c := o.LastCheck; c == nil {
			fmt.Fprintln(w, "  last check of the issuer: not yet checked")
		} else if c.Error != "" {
			fmt.Fprintf(w, "  last check of the issuer: failed %s: %s\n", c.At.Local().Format(timeFmt), c.Error)
		} else {
			fmt.Fprintf(w, "  last check of the issuer: passed %s\n", c.At.Local().Format(timeFmt))
		}
	}
	fmt.Fprintf(w, "Loopback: %s\nSessions: %d\nClient tokens: %d\n%s\n", v.Loopback, v.Sessions, v.Tokens, core.NotRequiredYet)
	return nil
}

func (a *app) token(args []string) error {
	if len(args) == 0 {
		return usagef("missing subcommand (create, ls or revoke)")
	}
	sub, args := args[0], args[1:]
	fs := a.flags("token")
	configFlag, dataFlag := hostFlags(fs)
	switch sub {
	case "create":
		scope := fs.String("scope", "", "agent or read")
		expires := fs.String("expires", "", "an expiry from 1 hour to 2 years away: a `DURATION` such as 720h or 90d, or an RFC 3339 time; none by default")
		pos, err := a.parse(fs, args, 1, 1)
		if err != nil {
			return err
		}
		if err := needFlags(fs, "scope"); err != nil {
			return err
		}
		cred, err := a.hostCredential(*configFlag, *dataFlag)
		if err != nil {
			return err
		}
		var t tokenView
		resp, err := a.hostCall(cred, http.MethodPost, "/api/tokens", map[string]string{"name": pos[0], "scope": *scope, "expires": *expires}, &t)
		if err != nil {
			return err
		}
		if a.jsonOut {
			a.emitRaw(resp)
			return nil
		}
		fmt.Fprintln(a.out, t.Value)
		until := "it does not expire"
		if t.ExpiresAt != nil {
			until = "it expires " + t.ExpiresAt.Local().Format(timeFmt)
		}
		fmt.Fprintf(a.errw, "made the token %s with the scope %s; %s. Its value is above, and no command shows it again.\n%s\n", t.Name, t.Scope, until, core.NotRequiredYet)
		return nil
	case "ls":
		if _, err := a.parse(fs, args, 0, 0); err != nil {
			return err
		}
		cred, err := a.hostCredential(*configFlag, *dataFlag)
		if err != nil {
			return err
		}
		var res struct {
			Tokens []tokenView `json:"tokens"`
		}
		resp, err := a.hostCall(cred, http.MethodGet, "/api/tokens", nil, &res)
		if err != nil {
			return err
		}
		if a.jsonOut {
			a.emitRaw(resp)
			return nil
		}
		if len(res.Tokens) == 0 {
			fmt.Fprintln(a.out, "no client tokens")
			return nil
		}
		tw := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tSCOPE\tCREATED\tEXPIRES\tLAST USED")
		for _, t := range res.Tokens {
			expires, used := "never", "never"
			if t.ExpiresAt != nil {
				expires = t.ExpiresAt.Local().Format(timeFmt)
				if t.Expired {
					expires += " (expired)"
				}
			}
			if t.LastUsedAt != nil {
				used = t.LastUsedAt.Local().Format(timeFmt)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", t.Name, t.Scope, t.CreatedAt.Local().Format(timeFmt), expires, used)
		}
		return tw.Flush()
	case "revoke":
		pos, err := a.parse(fs, args, 1, 1)
		if err != nil {
			return err
		}
		if pos[0] == "" {
			// An empty name would ask for the route /api/tokens/, which does not exist.
			return usagef("the token name is empty")
		}
		cred, err := a.hostCredential(*configFlag, *dataFlag)
		if err != nil {
			return err
		}
		return a.hostAction(cred, http.MethodDelete, "/api/tokens/"+pathEscape(pos[0]), nil)
	}
	return usagef("unknown token subcommand %q (use create, ls or revoke)", sub)
}
