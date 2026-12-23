package store

import (
	"context"
	"testing"
	"time"
)

// The last use of a token is written at most once per interval, with the network it arrived on (rule 44): a second
// write within the interval, such as one of a concurrent request, changes nothing.
func TestTouchClientToken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := open(t)
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	tok, err := s.CreateClientToken(ctx, ClientToken{Name: "ci", Scope: TokenScopeAgent, CreatedAt: now, CreatedBy: "cli"}, tokenHash("flats_tk_ci"), hostCLI)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		at, arrival string
		wantAt      time.Time
		wantFrom    string
	}{
		{"0s", "local", now, "local"},
		{"59s", "listener", now, "local"},
		{"60s", "tailscale", now.Add(time.Minute), "tailscale"},
		{"61s", "netbird", now.Add(time.Minute), "tailscale"},
	} {
		d, _ := time.ParseDuration(step.at)
		if err := s.TouchClientToken(ctx, tok.ID, step.arrival, now.Add(d), time.Minute); err != nil {
			t.Fatal(err)
		}
		got, err := s.ClientTokenByHash(ctx, tokenHash("flats_tk_ci"))
		if err != nil || !got.LastUsedAt.Equal(step.wantAt) || got.LastUsedFrom != step.wantFrom {
			t.Errorf("at %s: %v from %q, %v; want %v from %q", step.at, got.LastUsedAt, got.LastUsedFrom, err, step.wantAt, step.wantFrom)
		}
	}
}
