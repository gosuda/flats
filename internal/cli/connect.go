package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// The client connection is the one setting a client machine keeps: which
// Flats host the CLI and `flats mcp` talk to, and the client token for that
// host (docs/spec/built-in-auth.md, rule 68). It lives outside the host's
// data directory, so a machine that is both host and client never mixes it
// into the operator's config.json.

// urlFlag is the --url flag; setting it records that the flag chose the URL.
type urlFlag struct{ a *app }

func (f urlFlag) String() string {
	if f.a == nil {
		return ""
	}
	return f.a.url
}

func (f urlFlag) Set(v string) error {
	f.a.url, f.a.urlSource = v, "flag"
	return nil
}

type savedConnection struct {
	URL   string `json:"url"`
	Token string `json:"token,omitempty"`
}

// connectionPath is <user config dir>/flats-client/connection.json.
func (a *app) connectionPath() (string, error) {
	dir := a.env.ConfigDir
	if dir == "" {
		d, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		dir = d
	}
	return filepath.Join(dir, "flats-client", "connection.json"), nil
}

// readConnection returns the saved connection, with an empty URL when none is saved.
func (a *app) readConnection() (savedConnection, error) {
	p, err := a.connectionPath()
	if err != nil {
		return savedConnection{}, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return savedConnection{}, nil
	}
	if err != nil {
		return savedConnection{}, err
	}
	var c savedConnection
	if err := json.Unmarshal(b, &c); err != nil {
		return savedConnection{}, fmt.Errorf("%s: %w", p, err)
	}
	if c.URL, err = normalizeHostURL(c.URL); err != nil {
		return savedConnection{}, fmt.Errorf("%s: %w", p, err)
	}
	return c, nil
}

// savedToken returns the token saved with the connection when a.url has the origin of the saved URL: the CLI never
// sends a saved token to another origin (rule 71).
func (a *app) savedToken() string {
	c, err := a.readConnection()
	if err != nil || c.Token == "" {
		return ""
	}
	u, err := url.Parse(a.url)
	saved, serr := url.Parse(c.URL)
	if err != nil || serr != nil || origin(u) != origin(saved) {
		return ""
	}
	return c.Token
}

// resolveURL sets the server URL unless --url chose it (defaultURL). It
// reads the saved connection either way, so an unreadable one is reported
// once whether or not --url was given.
func (a *app) resolveURL() {
	u, source := a.defaultURL()
	if a.urlSource != "flag" {
		a.url, a.urlSource = u, source
	}
}

// defaultURL picks the server URL when --url is absent: FLATS_URL, then the
// saved connection, then the loopback default.
func (a *app) defaultURL() (string, string) {
	if u := a.env.Getenv("FLATS_URL"); u != "" {
		return u, "env"
	}
	c, err := a.readConnection()
	if err != nil {
		if !a.warned {
			a.warned = true
			fmt.Fprintf(a.errw, "flats: ignoring the saved connection: %v\n", err)
		}
		return DefaultURL, "default"
	}
	if c.URL != "" {
		return c.URL, "saved"
	}
	return DefaultURL, "default"
}

// normalizeHostURL accepts the console address, with or without a trailing
// slash or /mcp, and returns it without either.
func normalizeHostURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("invalid URL %q: %v", raw, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("invalid URL %q: use http:// or https:// and a host, such as https://flats.example.ts.net", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("invalid URL %q: give only the scheme, host and optional path", raw)
	}
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/mcp")
	u.RawPath = ""
	return strings.TrimRight(u.String(), "/"), nil
}

func (a *app) connect(args []string) error {
	flags := a.flags("connect")
	forget := flags.Bool("clear", false, "forget the saved host and its token")
	tokenStdin := flags.Bool("token-stdin", false, "read a client token for the host from standard input")
	pos, err := a.parse(flags, args, 0, 1)
	if err != nil {
		return err
	}
	p, err := a.connectionPath()
	if err != nil {
		return err
	}
	switch {
	case *forget && (len(pos) > 0 || *tokenStdin):
		return usagef("give a URL or --clear, not both")
	case *tokenStdin && len(pos) == 0:
		return usagef("--token-stdin needs the URL of the host")
	case *forget:
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if a.urlSource != "flag" {
			a.url, a.urlSource = a.defaultURL()
		}
		return a.reportConnection(p, "Forgot the saved host.")
	case len(pos) == 0:
		return a.reportConnection(p, "")
	}

	base, err := normalizeHostURL(pos[0])
	if err != nil {
		return usageError{err.Error()}
	}
	example := "flats connect " + base + " --token-stdin"
	token := ""
	if *tokenStdin {
		if token, err = a.readSecret("the client token", example); err != nil {
			return err
		}
	}
	needToken, err := a.checkHost(base, token)
	if needToken && token == "" {
		// The host asks for a token (rule 68): from a terminal without echo, or with --token-stdin.
		if !a.isTerminal() {
			return fmt.Errorf("%s needs a client token: make one on the host with `flats token create NAME --scope agent`, then run `printf %%s \"$TOKEN\" | %s` (nothing saved)", base, example)
		}
		if token, err = a.readSecret("the client token", example); err != nil {
			return err
		}
		_, err = a.checkHost(base, token)
	}
	if err != nil {
		return err
	}
	// Saving a URL without a token drops a token saved before.
	b, _ := json.MarshalIndent(savedConnection{URL: base, Token: token}, "", "  ")
	if err := writeFileAtomic(p, append(b, '\n')); err != nil {
		return err
	}
	if a.urlSource != "flag" {
		a.url, a.urlSource = a.defaultURL()
	}
	return a.reportConnection(p, "Saved "+base+".")
}

// checkHost checks that base answers GET /api/status as a Flats host, with token when it is not empty. needToken says
// that the host answered 401 with a Bearer challenge.
func (a *app) checkHost(base, token string) (needToken bool, err error) {
	// Save only an address that answers as a Flats host: a catch-all page or
	// a login redirect can also answer 200.
	c := a.clientWith(base, token)
	var st struct {
		OK             bool  `json:"ok"`
		UploadMaxBytes int64 `json:"upload_max_bytes"`
	}
	resp, err := c.call(a.ctx, http.MethodGet, "/api/status", nil, nil, &st)
	if err != nil {
		var ae *apiError
		var ue *unreachableError
		switch {
		case errors.As(err, &ae) && ae.Status == http.StatusUnauthorized && token != "":
			return false, fmt.Errorf("%s refused the client token: it is malformed, unknown, expired or revoked (nothing saved)", base)
		case errors.As(err, &ae) && ae.Status == http.StatusUnauthorized && bearerChallenge(resp.Header):
			return true, fmt.Errorf("%s needs a client token (nothing saved)", base)
		case errors.As(err, &ae):
			return false, fmt.Errorf("%s answered %d to /api/status; is it a Flats console address? (nothing saved)", base, ae.Status)
		case errors.As(err, &ue), a.ctx.Err() != nil:
			return false, fmt.Errorf("%w\n(nothing saved)", err)
		}
		return false, fmt.Errorf("%s did not answer /api/status as a Flats host; is it the console address? (nothing saved)", base)
	}
	if !st.OK || st.UploadMaxBytes <= 0 {
		return false, fmt.Errorf("%s did not answer /api/status as a Flats host; is it the console address? (nothing saved)", base)
	}
	return false, nil
}

// bearerChallenge reports whether h has a WWW-Authenticate challenge of the scheme Bearer.
func bearerChallenge(h http.Header) bool {
	for _, v := range h.Values("WWW-Authenticate") {
		scheme, _, _ := strings.Cut(strings.TrimSpace(v), " ")
		if strings.EqualFold(scheme, "Bearer") {
			return true
		}
	}
	return false
}

func (a *app) reportConnection(path, note string) error {
	saved, _ := a.readConnection()
	if a.jsonOut {
		a.writeJSON(map[string]any{"url": a.url, "source": a.urlSource, "saved": saved.URL, "token_saved": saved.Token != "", "file": path})
		return nil
	}
	if note != "" {
		fmt.Fprintln(a.out, note)
	}
	fmt.Fprintf(a.out, "Flats host: %s (%s)\n", a.url, map[string]string{
		"flag": "from --url", "env": "from FLATS_URL", "saved": "saved in " + path, "default": "loopback default",
	}[a.urlSource])
	if a.urlSource == "env" && saved.URL != "" {
		fmt.Fprintf(a.out, "FLATS_URL overrides the saved host %s.\n", saved.URL)
	}
	if saved.Token != "" {
		fmt.Fprintf(a.out, "Client token: saved for %s; the CLI and `flats mcp` send it only to that host.\n", saved.URL)
	} else {
		fmt.Fprintln(a.out, "Client token: none saved.")
	}
	if note != "" {
		fmt.Fprintln(a.out, "The CLI and `flats mcp` use it from now on; restart or reconnect agent tools that already started `flats mcp`.")
	} else {
		fmt.Fprintln(a.out, "`flats connect` only chooses the host. The setup commands for an agent are in `flats mcp-config`.")
	}
	return nil
}

// writeFileAtomic writes data to path through a temporary file, which os.CreateTemp makes with mode 0600, so a saved
// token stays private to the user (rule 68).
func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".connection-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
