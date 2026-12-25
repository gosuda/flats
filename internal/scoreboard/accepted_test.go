package scoreboard

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	codeA = "0123456789abcdef0123456789abcdef"
	codeB = "ffffffffffffffffffffffffffffffff"
)

// comment is an answer of the API with the fields that the filter reads and
// some that it does not.
func comment(login, kind, body string) string {
	return fmt.Sprintf(`{"id": 1, "user": {"login": %q, "type": %q, "site_admin": false}, "body": %q, "performed_via_github_app": null}`, login, kind, body)
}

func pullRequestEvent(head string) []byte {
	return fmt.Appendf(nil, `{"action": "synchronize", "number": 7, "pull_request": {"number": 7, "head": {"repo": %s}, "base": {"repo": {"full_name": "example/flats"}}}}`, head)
}

func TestAccepted(t *testing.T) {
	const sameRepository = `{"full_name": "example/flats"}`
	const unread = "# The comments or the access of their authors could not be read, so nothing is accepted.\n"
	accept := "/scoreboard accept " + codeA
	for name, c := range map[string]struct {
		comments []string // pages
		head     string
		want     string
	}{
		"a writer":     {comments: []string{comment("writer", "User", accept)}, want: codeA + "\n"},
		"a maintainer": {comments: []string{comment("maintainer", "User", accept)}, want: codeA + "\n"},
		"an admin":     {comments: []string{comment("admin", "User", accept)}, want: codeA + "\n"},
		"a reader":     {comments: []string{comment("reader", "User", accept)}},
		"a stranger":   {comments: []string{comment("stranger", "User", accept)}},
		"an app":       {comments: []string{comment("writer", "Bot", accept)}},
		"an error for one author": {
			comments: []string{comment("writer", "User", accept) + "," + comment("unknown", "User", "/scoreboard accept "+codeB)}, want: unread,
		},
		"an author without a code is not looked up": {
			comments: []string{comment("unknown", "User", "Looks good.") + "," + comment("writer", "User", accept)}, want: codeA + "\n",
		},
		"text around the line": {
			comments: []string{comment("writer", "User", "Slower, but wanted.\r\n\r\n"+accept+"\r\nThanks")}, want: codeA + "\n",
		},
		"a quoted line":            {comments: []string{comment("writer", "User", "> "+accept)}},
		"a line with more text":    {comments: []string{comment("writer", "User", accept+" $(id)")}},
		"a code of another length": {comments: []string{comment("writer", "User", accept+"0")}},
		"the second page": {
			comments: []string{strings.Repeat(comment("reader", "User", "Hm.")+",", 99) + comment("reader", "User", "Hm."), comment("writer", "User", "/scoreboard accept "+codeB)},
			want:     codeB + "\n",
		},
		"a fork": {
			comments: []string{comment("writer", "User", accept)}, head: `{"full_name": "other/flats"}`,
			want: "# This pull request comes from a fork, so nothing can be accepted on it. A maintainer can push its branch to this repository and open it from there.\n",
		},
		"a fork that is gone": {
			comments: []string{comment("writer", "User", accept)}, head: "null",
			want: "# This pull request comes from a fork, so nothing can be accepted on it. A maintainer can push its branch to this repository and open it from there.\n",
		},
		"comments that cannot be read": {want: unread},
	} {
		t.Run(name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("GET /repos/example/flats/issues/7/comments", func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer token" || r.URL.Query().Get("per_page") != "100" {
					t.Errorf("request %s with %v", r.URL, r.Header)
				}
				var page int
				fmt.Sscan(r.URL.Query().Get("page"), &page)
				switch {
				case c.comments == nil:
					http.Error(w, `{"message": "Resource not accessible by integration"}`, http.StatusForbidden)
				case page <= len(c.comments):
					fmt.Fprintf(w, "[%s]", c.comments[page-1])
				default:
					fmt.Fprint(w, "[]")
				}
			})
			mux.HandleFunc("GET /repos/example/flats/collaborators/{login}/permission", func(w http.ResponseWriter, r *http.Request) {
				permission, ok := map[string][2]string{
					"writer": {"write", "write"}, "maintainer": {"write", "maintain"}, "admin": {"admin", "admin"}, "reader": {"read", "read"}, "stranger": {"none", ""},
				}[r.PathValue("login")]
				if !ok {
					http.Error(w, `{"message": "Not Found"}`, http.StatusNotFound)
					return
				}
				fmt.Fprintf(w, `{"permission": %q, "role_name": %q, "user": {"login": %q}}`, permission[0], permission[1], r.PathValue("login"))
			})
			server := httptest.NewServer(mux)
			defer server.Close()
			head := c.head
			if head == "" {
				head = sameRepository
			}
			g := GitHub{API: server.URL, Token: "token", Client: server.Client()}
			if got := g.Accepted(t.Context(), pullRequestEvent(head)); got != c.want {
				t.Errorf("accepted %q, want %q", got, c.want)
			}
		})
	}
}
