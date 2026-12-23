package app

import (
	"context"
	"testing"

	"github.com/gosuda/flats/internal/config"
	"github.com/gosuda/flats/internal/core"
	"github.com/gosuda/flats/internal/expose/portal"
	"github.com/gosuda/flats/internal/expose/provider"
)

// portalOptionsForSavedSettings reports the Portal configuration that a
// deferred attach would read from the saved settings.
func portalOptionsForSavedSettings(t *testing.T, h *Host) portal.Config {
	t.Helper()
	st, err := h.Svc.Settings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return portalOptionsFrom(h.portalOptions, st)
}

// docs/spec/portal-name-suffix.md, rules 2 and 4 (C14): the Portal backend gets the value of portal.name_suffix that
// is saved when the backend starts. A save does not reach the options of a running host, and each later start reads
// the value from config.json.
func TestNameSuffixReachesThePortalBackendAtStart(t *testing.T) {
	dir := t.TempDir()
	start := func() *Host {
		t.Helper()
		opts := localOptions(dir)
		opts.Overrides["host.server_runtime"] = "false"
		opts.Portal, opts.Set = true, map[string]bool{"portal": true}
		h, err := Start(context.Background(), opts)
		if err != nil {
			t.Fatal(err)
		}
		if h.portalNet == nil {
			h.Close()
			t.Fatal("the host started without Portal")
		}
		return h
	}
	policy := func(h *Host) string {
		t.Helper()
		token, err := h.Providers.ExposurePolicy(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return token
	}

	h := start()
	off := policy(h)
	if h.portalOptions.NameSuffix || h.Config.Portal.NameSuffix {
		t.Fatal("the key is on for a new host")
	}
	if _, err := h.Svc.UpdateSettings(t.Context(), map[string]string{core.SetNameSuffix: "true"}); err != nil {
		t.Fatal(err)
	}
	if h.portalOptions.NameSuffix || policy(h) != off {
		t.Fatal("a save changed the Portal options of the running host")
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}

	var on string
	for _, run := range []string{"the first start after the save", "the second start"} {
		h = start()
		if !h.Config.Portal.NameSuffix || !h.portalOptions.NameSuffix {
			h.Close()
			t.Fatalf("%s: config %t, Portal options %t, want both on", run, h.Config.Portal.NameSuffix, h.portalOptions.NameSuffix)
		}
		// The approval policy token includes the key, so an approval from the run with the key off is stale. Two runs
		// with the key on have one token.
		token := policy(h)
		if err := h.Close(); err != nil {
			t.Fatal(err)
		}
		if token == off || (on != "" && token != on) {
			t.Fatalf("%s: the approval policy token is the token with the key off, or differs between two runs with the key on", run)
		}
		on = token
	}
}

// Rule 4 (C14): in a run that started without Portal, the turn-on of Portal reads the value that is saved at that
// moment, so it needs no restart. The approval policy token then takes the value that the backend runs with: an
// approval from that run stays valid across a restart with the same value and is stale after one with the other.
func TestNameSuffixReachesAPortalTurnedOnFromTheConsole(t *testing.T) {
	for _, tc := range []struct{ name, permitted string }{
		{"no other provider", ""},
		// zrok is permitted with an account, so its backend runs. The turn-on of Portal must leave the zrok
		// part of the token as the start computed it.
		{"zrok permitted with an account", "zrok"},
	} {
		t.Run(tc.name, func(t *testing.T) { portalTurnOnKeepsTheToken(t, tc.permitted) })
	}
}

func portalTurnOnKeepsTheToken(t *testing.T, permitted string) {
	dir := t.TempDir()
	if permitted != "" {
		first, _ := consoleHostWith(t, dir, nil)
		editHostConfig(t, first, func(d *config.Document) error { return d.Set("network.permitted", permitted) })
		if err := first.Close(); err != nil {
			t.Fatal(err)
		}
		if permitted == "zrok" {
			fakeZrokEnvironment(t, dir)
		}
	}
	h, client := consoleHostWith(t, dir, nil)
	if permitted != "" && !h.Providers.HostAllows(provider.ID(permitted)) {
		t.Fatalf("the host does not permit %s", permitted)
	}
	if h.portalNet != nil || portalOptionsForSavedSettings(t, h).NameSuffix {
		t.Fatal("the host started with Portal or with the key on")
	}
	if _, err := h.Svc.UpdateSettings(t.Context(), map[string]string{core.SetNameSuffix: "true"}); err != nil {
		t.Fatal(err)
	}
	if h.portalOptions.NameSuffix {
		t.Fatal("a save changed the Portal options that the host read at its start")
	}
	if !portalOptionsForSavedSettings(t, h).NameSuffix {
		t.Fatal("the options that a turn-on reads do not carry the saved key")
	}
	h.pmu.Lock()
	zrokBefore, netbirdBefore := h.zrokPolicy, h.netbirdPolicy
	zrokRunning := h.zrokNet != nil
	h.pmu.Unlock()
	if permitted == "zrok" && (!zrokRunning || zrokBefore == "") {
		t.Fatalf("zrok evidence setup: running=%t, policy part %q", zrokRunning, zrokBefore)
	}
	if code, out := setHost(t, h, client, "portal", true); code != 200 {
		t.Fatalf("turn Portal on: %d %v", code, out)
	}
	h.pmu.Lock()
	started := h.portalNet != nil
	zrokAfter, netbirdAfter := h.zrokPolicy, h.netbirdPolicy
	h.pmu.Unlock()
	if zrokAfter != zrokBefore || netbirdAfter != netbirdBefore {
		t.Fatalf("Portal attach changed other provider policy parts: zrok %q -> %q, netbird %q -> %q", zrokBefore, zrokAfter, netbirdBefore, netbirdAfter)
	}
	if !started || !h.Providers.HostAllows(provider.Portal) {
		t.Fatal("the turn-on did not start the Portal backend")
	}
	policy := func(h *Host) string {
		t.Helper()
		token, err := h.Providers.ExposurePolicy(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	h.pmu.Lock()
	runsWith := h.portalOptions.NameSuffix
	h.pmu.Unlock()
	if !runsWith {
		t.Fatal("the host does not record the key that the backend runs with")
	}
	turnedOn := policy(h)

	// A later save does not reach the backend that runs, and it does not change the token.
	if _, err := h.Svc.UpdateSettings(t.Context(), map[string]string{core.SetNameSuffix: "false"}); err != nil {
		t.Fatal(err)
	}
	h.pmu.Lock()
	reads, runsWith := portalOptionsForSavedSettings(t, h).NameSuffix, h.portalOptions.NameSuffix
	h.pmu.Unlock()
	if reads || !runsWith || policy(h) != turnedOn {
		t.Fatalf("after a save of false: a turn-on reads %t, the backend runs with %t, token changed %t", reads, runsWith, policy(h) != turnedOn)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}

	// The next start reads the key as off: an approval from the run with the suffix is stale.
	restart := func() *Host {
		t.Helper()
		opts := localOptions(dir)
		opts.Overrides["host.server_runtime"] = "false"
		h, err := Start(context.Background(), opts)
		if err != nil {
			t.Fatal(err)
		}
		if h.portalNet == nil {
			h.Close()
			t.Fatal("the restart did not start Portal from the saved grant")
		}
		return h
	}
	h2 := restart()
	off := policy(h2)
	if _, err := h2.Svc.UpdateSettings(t.Context(), map[string]string{core.SetNameSuffix: "true"}); err != nil {
		t.Fatal(err)
	}
	if err := h2.Close(); err != nil {
		t.Fatal(err)
	}
	if off == turnedOn {
		t.Fatal("a start with the key off has the token of the run whose backend used the suffix")
	}
	// A start with the key on has the token of the turn-on that read it as on.
	h3 := restart()
	on := policy(h3)
	if err := h3.Close(); err != nil {
		t.Fatal(err)
	}
	if on != turnedOn {
		t.Fatal("a start with the key on does not have the token of the turn-on that read the key as on")
	}
}

// Rule 4: the approval policy token names the key only while it is on, so a host with the key off keeps the token it
// had before the key existed.
func TestNameSuffixInTheProviderConfiguration(t *testing.T) {
	off := providerConfiguration(portal.Config{Discovery: true, MaxActiveRelays: 3}, "", "")
	on := providerConfiguration(portal.Config{Discovery: true, MaxActiveRelays: 3, NameSuffix: true}, "", "")
	if before := `{"Relays":[],"Discovery":true,"MaxActiveRelays":3}`; off != before {
		t.Fatalf("with the key off the configuration is %s, want %s", off, before)
	}
	if on == off {
		t.Fatal("the key does not reach the provider configuration")
	}
}
