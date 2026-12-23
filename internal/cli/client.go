package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultURL is the management server's loopback address.
const DefaultURL = "http://127.0.0.1:7878"

// client talks to the Flats HTTP API.
type client struct {
	base string
	hc   *http.Client
	// bearer is the credential that each request sends as Authorization: Bearer, or empty.
	bearer string
}

// apiError is a non-2xx API response.
type apiError struct {
	Status int
	Body   errorBody
	Raw    []byte
	// Hint is a line that the CLI adds to the answer, or empty.
	Hint string
}

// withHint returns a copy of e with hint, which the CLI prints after the answer. When the host's body is a JSON object
// without the member "hint", the copy's body also carries hint as that member. --json then shows every member of the
// host as the host sent it.
func (e *apiError) withHint(hint string) *apiError {
	out := *e
	out.Hint = hint
	var body map[string]json.RawMessage
	if json.Unmarshal(e.Raw, &body) != nil || body == nil {
		return &out
	}
	if _, sent := body["hint"]; sent {
		return &out
	}
	body["hint"], _ = json.Marshal(hint)
	if raw, err := json.MarshalIndent(body, "", "  "); err == nil {
		out.Raw = raw
	}
	return &out
}

func (e *apiError) Error() string {
	if e.Body.Error != "" {
		return e.Body.Error
	}
	return fmt.Sprintf("server returned %d %s", e.Status, http.StatusText(e.Status))
}

// unreachableError means the server could not be contacted at all.
type unreachableError struct {
	base string
	err  error
}

func (e *unreachableError) Error() string {
	return fmt.Sprintf("cannot reach Flats at %s: %v\n(is the server running? start it with `flats install` or `flats serve`, or point --url / FLATS_URL at it)", e.base, e.err)
}

func (e *unreachableError) Unwrap() error { return e.err }

// response is a raw API reply.
type response struct {
	Status int
	Header http.Header
	Body   []byte
}

// do sends one request and returns the raw reply; it only fails when no
// reply was received.
func (c *client) do(ctx context.Context, method, path string, q url.Values, body io.Reader, ctype string) (response, error) {
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return response{}, err
	}
	req.Header.Set("X-Flats-Client", "cli")
	req.Header.Set("Accept", "application/json")
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return response{}, ctx.Err()
		}
		return response{}, &unreachableError{base: c.base, err: errors.Unwrap(err)}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return response{}, fmt.Errorf("read response: %w", err)
	}
	return response{Status: resp.StatusCode, Header: resp.Header, Body: raw}, nil
}

// sentAsWritten is a JSON body that call sends byte for byte. Marshalling
// it would write some characters as escapes and change its size.
type sentAsWritten []byte

// call sends JSON (when in != nil), and decodes a 2xx reply into out.
// Non-2xx replies become *apiError.
func (c *client) call(ctx context.Context, method, path string, q url.Values, in, out any) (response, error) {
	var body io.Reader
	ctype := ""
	if in != nil {
		b, written := in.(sentAsWritten)
		if !written {
			var err error
			if b, err = json.Marshal(in); err != nil {
				return response{}, err
			}
		}
		body, ctype = bytes.NewReader(b), "application/json"
	}
	resp, err := c.do(ctx, method, path, q, body, ctype)
	if err != nil {
		return resp, err
	}
	if resp.Status >= 300 {
		return resp, newAPIError(resp)
	}
	if out != nil {
		if err := json.Unmarshal(resp.Body, out); err != nil {
			return resp, fmt.Errorf("unexpected reply from %s %s: %w", method, path, err)
		}
	}
	return resp, nil
}

func newAPIError(resp response) *apiError {
	e := &apiError{Status: resp.Status, Raw: resp.Body}
	if json.Unmarshal(resp.Body, &e.Body) != nil {
		e.Body.Error = strings.TrimSpace(string(resp.Body))
		if len(e.Body.Error) > 300 {
			e.Body.Error = e.Body.Error[:300]
		}
	}
	return e
}

func pathEscape(s string) string { return url.PathEscape(s) }

// --- API shapes (mirrors of internal/core and internal/store JSON) ---

type version struct {
	Type       string          `json:"type"`
	Published  bool            `json:"published"`
	Role       string          `json:"role,omitempty"`
	Revision   int             `json:"revision,omitempty"`
	Flat       string          `json:"flat"`
	Number     int             `json:"number"`
	Hash       string          `json:"hash"`
	Size       int64           `json:"size"`
	Files      int             `json:"files"`
	Kind       string          `json:"kind"`
	Manifest   json.RawMessage `json:"manifest"`
	GitSHA     string          `json:"git_sha,omitempty"`
	GitDirty   bool            `json:"git_dirty"`
	Message    string          `json:"message,omitempty"`
	CreatedAt  time.Time       `json:"created_at"`
	Screenshot string          `json:"screenshot,omitempty"`
	Pruned     bool            `json:"pruned"`
}

type flatView struct {
	Type            string         `json:"type"`
	Running         bool           `json:"running"`
	Publication     string         `json:"publication"`
	Draft           *draftView     `json:"draft"`
	Providers       []string       `json:"providers"`
	ConnectionState string         `json:"connection_state,omitempty"`
	Endpoints       []endpointView `json:"endpoints"`
	Slug            string         `json:"slug"`
	Name            string         `json:"name"`
	Visibility      string         `json:"visibility"`
	PublicAccess    string         `json:"public_access,omitempty"`
	LiveVersion     int            `json:"live_version"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
	OldSlug         string         `json:"old_slug,omitempty"`
	OldSlugTill     *time.Time     `json:"old_slug_until,omitempty"`
	PrivateURL      string         `json:"private_url"`
	PrivateLinksOff bool           `json:"private_links_off,omitempty"`
	PrivateState    string         `json:"private_state,omitempty"`
	PrivateDetail   string         `json:"private_detail,omitempty"`
	PublicURL       string         `json:"public_url,omitempty"`
	PublicNotice    string         `json:"public_notice,omitempty"`
	Live            *version       `json:"live,omitempty"`
	Versions        int            `json:"versions"`
	DiskBytes       int64          `json:"disk_bytes"`
}

type health struct {
	Path     string `json:"path"`
	Status   int    `json:"status"`
	OK       bool   `json:"ok"`
	Millis   int64  `json:"millis"`
	Error    string `json:"error,omitempty"`
	BodyHead string `json:"body_head,omitempty"`
}

type deployResult struct {
	Status      string    `json:"status"`
	Approval    *approval `json:"approval,omitempty"`
	ApprovalURL string    `json:"approval_url,omitempty"`
	Message     string    `json:"message,omitempty"`
	Flat        flatView  `json:"flat"`
	Version     int       `json:"version"`
	Previous    int       `json:"previous"`
	Health      health    `json:"health"`
	Millis      int64     `json:"millis"`
}

type problem struct {
	Path    string `json:"path,omitempty"`
	Message string `json:"message"`
	Fix     string `json:"fix"`
}

type errorBody struct {
	Category string    `json:"category,omitempty"`
	Error    string    `json:"error"`
	Reason   string    `json:"reason,omitempty"`
	Retry    *bool     `json:"retry,omitempty"`
	Detail   string    `json:"detail,omitempty"`
	Problems []problem `json:"problems,omitempty"`
	Health   *health   `json:"health,omitempty"`
}

type approval struct {
	DecidedBy    string           `json:"decided_by,omitempty"`
	AuthorizedAt *time.Time       `json:"authorized_at,omitempty"`
	ResultData   *executionResult `json:"result_data,omitempty"`
	ID           string           `json:"id"`
	Flat         string           `json:"flat"`
	Action       string           `json:"action"`
	Params       json.RawMessage  `json:"params"`
	Status       string           `json:"status"`
	Via          string           `json:"via"`
	Reason       string           `json:"reason,omitempty"`
	Result       string           `json:"result,omitempty"`
	RequestedAt  time.Time        `json:"requested_at"`
	DecidedAt    *time.Time       `json:"decided_at,omitempty"`
}

type actionResult struct {
	CleanupPending bool      `json:"cleanup_pending,omitempty"`
	Status         string    `json:"status"`
	Approval       *approval `json:"approval,omitempty"`
	ApprovalURL    string    `json:"approval_url,omitempty"`
	Flat           *flatView `json:"flat,omitempty"`
	Notice         string    `json:"notice,omitempty"`
	Message        string    `json:"message"`
}

type event struct {
	ID      int64           `json:"id"`
	Flat    string          `json:"flat"`
	Time    time.Time       `json:"time"`
	Level   string          `json:"level"`
	Kind    string          `json:"kind"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type secretInfo struct {
	Name      string        `json:"name"`
	UpdatedAt time.Time     `json:"updated_at"`
	Inject    *secretInject `json:"inject,omitempty"`
}

// secretInject is the binding of an injected secret: the host sends the value as Header to Origin.
type secretInject struct {
	Origin string `json:"origin"`
	Header string `json:"header"`
}

type previewView struct {
	Target     string    `json:"target"`
	Revision   int       `json:"revision,omitempty"`
	Host       string    `json:"host"`
	Flat       string    `json:"flat"`
	Version    int       `json:"version"`
	CreatedAt  time.Time `json:"created_at"`
	LastAccess time.Time `json:"last_access"`
	URL        string    `json:"url"`
	ExpiresAt  time.Time `json:"expires_at"`
	State      string    `json:"state,omitempty"`
	Detail     string    `json:"detail,omitempty"`
}

type draftView struct {
	GitSHA      string    `json:"git_sha"`
	GitDirty    bool      `json:"git_dirty"`
	Type        string    `json:"type"`
	Flat        string    `json:"flat"`
	Revision    int       `json:"revision"`
	Hash        string    `json:"hash"`
	BaseVersion int       `json:"base_version"`
	Dirty       bool      `json:"dirty"`
	Files       int       `json:"files"`
	Size        int64     `json:"size"`
	Kind        string    `json:"kind"`
	UpdatedAt   time.Time `json:"updated_at"`
}
type endpointView struct {
	Provider   string `json:"provider"`
	URL        string `json:"url,omitempty"`
	State      string `json:"state"`
	Detail     string `json:"detail,omitempty"`
	Configured bool   `json:"configured"`
	Permitted  bool   `json:"permitted"`
	Ready      bool   `json:"ready"`
	Audience   string `json:"audience,omitempty"`
	Host       string `json:"host,omitempty"`
}
type executionResult struct {
	CleanupPending bool   `json:"cleanup_pending,omitempty"`
	Status         string `json:"status"`
	FailureCode    string `json:"failure_code,omitempty"`
	DataImpact     string `json:"data_impact"`
	HealthData     string `json:"health_data"`
	LiveData       string `json:"live_data"`
}
