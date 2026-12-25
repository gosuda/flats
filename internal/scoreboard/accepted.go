package scoreboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// GitHub reads who accepted findings on a pull request.
type GitHub struct {
	API    string // base address
	Token  string
	Client *http.Client
}

const (
	fromFork = "# This pull request comes from a fork, so nothing can be accepted on it. A maintainer can push its branch to this repository and open it from there.\n"
	notRead  = "# The comments or the access of their authors could not be read, so nothing is accepted.\n"

	commentsPerPage = 100
)

// acceptRE matches a line that is only the command. No other text of a
// comment is passed on.
var acceptRE = regexp.MustCompile(`(?m)^/scoreboard accept ([0-9a-f]{32})[ \t\r]*$`)

// Accepted returns the codes that people with write access commented on the
// pull request of an event, one on each line. When it cannot establish them,
// it returns only a line for the report (rule 32).
func (g GitHub) Accepted(ctx context.Context, event []byte) string {
	type repository struct {
		FullName string `json:"full_name"`
	}
	var e struct {
		PullRequest struct {
			Number int
			Head   struct{ Repo *repository }
			Base   struct{ Repo repository }
		} `json:"pull_request"`
	}
	if err := json.Unmarshal(event, &e); err != nil || e.PullRequest.Number == 0 {
		return notRead
	}
	pr := e.PullRequest
	if pr.Head.Repo == nil || pr.Head.Repo.FullName != pr.Base.Repo.FullName {
		return fromFork
	}
	codes, err := g.codes(ctx, pr.Base.Repo.FullName, pr.Number)
	if err != nil {
		return notRead
	}
	var b strings.Builder
	for _, c := range codes {
		b.WriteString(c + "\n")
	}
	return b.String()
}

func (g GitHub) codes(ctx context.Context, repository string, number int) ([]string, error) {
	var codes []string
	writes := map[string]bool{}
	for page := 1; ; page++ {
		var comments []struct {
			Body string
			User struct{ Login, Type string }
		}
		if err := g.get(ctx, fmt.Sprintf("/repos/%s/issues/%d/comments?per_page=%d&page=%d", repository, number, commentsPerPage, page), &comments); err != nil {
			return nil, err
		}
		for _, c := range comments {
			found := acceptRE.FindAllStringSubmatch(c.Body, -1)
			if len(found) == 0 || c.User.Type != "User" {
				continue
			}
			if _, known := writes[c.User.Login]; !known {
				var access struct{ Permission string }
				if err := g.get(ctx, fmt.Sprintf("/repos/%s/collaborators/%s/permission", repository, url.PathEscape(c.User.Login)), &access); err != nil {
					return nil, err
				}
				// The API reports "write" for the role "maintain".
				writes[c.User.Login] = slices.Contains([]string{"write", "maintain", "admin"}, access.Permission)
			}
			if writes[c.User.Login] {
				for _, m := range found {
					codes = append(codes, m[1])
				}
			}
		}
		if len(comments) < commentsPerPage {
			return codes, nil
		}
	}
}

func (g GitHub) get(ctx context.Context, path string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.API+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+g.Token)
	resp, err := g.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub answered %s", resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(into)
}
