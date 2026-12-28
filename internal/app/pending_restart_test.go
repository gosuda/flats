package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/config"
	"github.com/gosuda/flats/internal/core"
	"github.com/gosuda/flats/internal/expose/portal"
	"github.com/gosuda/flats/internal/expose/provider"
)

type settingsAPIView struct {
	Settings             map[string]string `json:"settings"`
	Applied              []string          `json:"applied"`
	RestartRequired      []string          `json:"restart_required"`
	PendingRestart       []string          `json:"pending_restart"`
	ApplyOnProviderStart []string          `json:"apply_on_provider_start"`
	Note                 string            `json:"note"`
}

func getSettingsView(t *testing.T, h *Host, client *http.Client) settingsAPIView {
	t.Helper()
	var out settingsAPIView
	if code := consoleCall(t, h, client, "GET", "/console/api/settings", nil, &out); code != 200 {
		t.Fatalf("GET /console/api/settings = %d", code)
	}
	return out
}

func putSettingsView(t *testing.T, h *Host, client *http.Client, body string) (int, settingsAPIView) {
	t.Helper()
	var out settingsAPIView
	code := consoleCall(t, h, client, "PUT", "/console/api/settings", strings.NewReader(body), &out)
	return code, out
}

// Host started with Portal on: clean start has no pending restart; editing a
// Portal relay setting persists pending_restart; reverting clears it; editing
// and starting a fresh Host clears it.
func TestPortalPendingRestartLifecycle(t *testing.T) {
	dir := t.TempDir()
	h, client := consoleHostWith(t, dir, func(o *Options) { o.Portal = true })
	v := getSettingsView(t, h, client)
	if len(v.PendingRestart) != 0 || len(v.ApplyOnProviderStart) != 0 {
		t.Fatalf("portal-on start = %+v", v)
	}

	code, put := putSettingsView(t, h, client, `{"portal_max_relays":"5"}`)
	if code != 200 || !slices.Equal(put.RestartRequired, []string{"portal_max_relays"}) || !slices.Equal(put.PendingRestart, []string{"portal_max_relays"}) {
		t.Fatalf("edit max relays = %d %+v", code, put)
	}
	if v = getSettingsView(t, h, client); !slices.Equal(v.PendingRestart, []string{"portal_max_relays"}) {
		t.Fatalf("GET after edit = %+v", v)
	}

	// Reverting back to the running value clears pending_restart without restarting.
	code, put = putSettingsView(t, h, client, `{"portal_max_relays":"3"}`)
	if code != 200 || !slices.Equal(put.Applied, []string{"portal_max_relays"}) || len(put.RestartRequired) != 0 || len(put.PendingRestart) != 0 {
		t.Fatalf("revert max relays = %d %+v", code, put)
	}
	if v = getSettingsView(t, h, client); len(v.PendingRestart) != 0 {
		t.Fatalf("GET after revert = %+v", v)
	}

	// Edit again and restart the host: the new process starts with 6, so pending_restart clears.
	if code, put = putSettingsView(t, h, client, `{"portal_max_relays":"6"}`); code != 200 || !slices.Equal(put.PendingRestart, []string{"portal_max_relays"}) {
		t.Fatalf("second edit = %d %+v", code, put)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}

	h2, client2 := consoleHostWith(t, dir, func(o *Options) { o.Portal = true })
	v = getSettingsView(t, h2, client2)
	if v.Settings["portal_max_relays"] != "6" || len(v.PendingRestart) != 0 || len(v.ApplyOnProviderStart) != 0 {
		t.Fatalf("after restart = %+v", v)
	}
}

// Host started with Portal off: edits before attach stay deferred; turning
// Portal on attaches with the saved settings (including MaxInt32), updates
// h.portalOptions and the provider policy token to match a fresh start without
// changing flat permissions, and clears apply_on_provider_start. Subsequent
// edits mark pending_restart even if Portal is turned off and back on.
func TestPortalDeferredAttachAndPolicyToken(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	h, client := consoleHostWith(t, dir, nil)
	v := getSettingsView(t, h, client)
	if len(v.PendingRestart) != 0 || !slices.Equal(v.ApplyOnProviderStart, core.RestartSettings()) {
		t.Fatalf("portal-off start = %+v", v)
	}

	if _, err := h.Svc.CreateFlat(ctx, "site", "Site", core.ViaMCP); err != nil {
		t.Fatal(err)
	}
	beforeFlat, err := h.Svc.GetFlat(ctx, "site")
	if err != nil {
		t.Fatal(err)
	}

	code, put := putSettingsView(t, h, client, `{"portal_relays":"https://custom.relay.example","portal_discovery":"false","portal_max_relays":"2147483647"}`)
	if code != 200 || len(put.RestartRequired) != 0 || len(put.PendingRestart) != 0 || !slices.Equal(put.ApplyOnProviderStart, core.RestartSettings()) {
		t.Fatalf("deferred edit = %d %+v", code, put)
	}

	// Turning Portal on adopts the saved settings and refreshes the policy token.
	if code, out := setHost(t, h, client, "portal", true); code != 200 {
		t.Fatalf("turn on portal = %d %v", code, out)
	}
	policyAfter, err := h.Providers.ExposurePolicy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h.pmu.Lock()
	attachedOpts := h.portalOptions
	h.pmu.Unlock()
	if !slices.Equal(attachedOpts.Relays, []string{"https://custom.relay.example"}) || attachedOpts.Discovery || attachedOpts.MaxActiveRelays != 2147483647 {
		t.Fatalf("attached portalOptions = %+v", attachedOpts)
	}
	afterFlat, err := h.Svc.GetFlat(ctx, "site")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(beforeFlat.Providers, afterFlat.Providers) {
		t.Fatalf("flat providers changed on attach: %v -> %v", beforeFlat.Providers, afterFlat.Providers)
	}

	v = getSettingsView(t, h, client)
	if len(v.PendingRestart) != 0 || len(v.ApplyOnProviderStart) != 0 {
		t.Fatalf("after attach = %+v", v)
	}

	// Editing after attach marks pending_restart and persists across turning Portal off and on.
	code, put = putSettingsView(t, h, client, `{"portal_max_relays":"5"}`)
	if code != 200 || !slices.Equal(put.RestartRequired, []string{"portal_max_relays"}) || !slices.Equal(put.PendingRestart, []string{"portal_max_relays"}) {
		t.Fatalf("post-attach edit = %d %+v", code, put)
	}
	if code, out := setHost(t, h, client, "portal", false); code != 200 {
		t.Fatalf("turn off portal = %d %v", code, out)
	}
	if v = getSettingsView(t, h, client); !slices.Equal(v.PendingRestart, []string{"portal_max_relays"}) || len(v.ApplyOnProviderStart) != 0 {
		t.Fatalf("after turning off portal = %+v", v)
	}
	if code, out := setHost(t, h, client, "portal", true); code != 200 {
		t.Fatalf("turn portal back on = %d %v", code, out)
	}
	if v = getSettingsView(t, h, client); !slices.Equal(v.PendingRestart, []string{"portal_max_relays"}) {
		t.Fatalf("after turning portal back on = %+v", v)
	}

	// Reverting to the attached MaxInt32 value clears pending_restart.
	code, put = putSettingsView(t, h, client, `{"portal_max_relays":"2147483647"}`)
	if code != 200 || !slices.Equal(put.Applied, []string{"portal_max_relays"}) || len(put.PendingRestart) != 0 {
		t.Fatalf("revert to attached value = %d %+v", code, put)
	}

	// Restarting a fresh Host from the same config.json must produce the exact
	// same ExposurePolicy token, proving the Configuration part of the token
	// moved from startup defaults to the lazily attached Portal options.
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	hFresh, _ := consoleHostWith(t, dir, nil)
	policyFresh, err := hFresh.Providers.ExposurePolicy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if policyAfter != policyFresh {
		t.Fatalf("lazy-attach ExposurePolicy %s != fresh-start ExposurePolicy %s", policyAfter, policyFresh)
	}
}

// If portal.New fails during a deferred attach, a racing PUT sees transient
// restart_required while attach runs; once portal.New fails, CancelPortalAttach
// restores deferred state (pending_restart [] and apply_on_provider_start
// restored), and a subsequent attach succeeds with the saved settings.
func TestPortalAttachFailureRestoresDeferred(t *testing.T) {
	orig := newPortalNet
	t.Cleanup(func() { newPortalNet = orig })
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	unlock := func() { releaseOnce.Do(func() { close(release) }) }
	newPortalNet = func(portal.Config) (*portal.Net, error) {
		enterOnce.Do(func() { close(entered) })
		<-release
		return nil, errors.New("simulated portal init failure")
	}

	h, client := consoleHost(t)
	if code, _ := putSettingsView(t, h, client, `{"portal_relays":"https://failing.example"}`); code != 200 {
		t.Fatalf("deferred save failed: %d", code)
	}
	failed := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := h.SetNetworkProvider(context.Background(), "portal", true, "")
		failed <- err
	}()
	// Register after consoleHost(t) so LIFO cleanup unblocks and joins the attach
	// goroutine before h.Close() acquires h.pmu or restores newPortalNet.
	t.Cleanup(func() {
		unlock()
		<-done
	})
	select {
	case <-entered:
	case err := <-failed:
		t.Fatalf("attach returned before entering newPortalNet: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for failing attach")
	}
	// A racing PUT during the failing attach reports transient restart_required.
	code, racing := putSettingsViewWithTimeout(t, h, client, `{"portal_relays":"https://retry.example"}`, 5*time.Second)
	unlock()
	if err := <-failed; err == nil {
		t.Fatal("attach unexpectedly succeeded")
	}
	if code != 200 || !slices.Equal(racing.RestartRequired, []string{"portal_relays"}) {
		t.Fatalf("racing PUT during failing attach = %d %+v", code, racing)
	}
	// After CancelPortalAttach, deferred state is restored and pending_restart is [].
	v := getSettingsView(t, h, client)
	if len(v.PendingRestart) != 0 || !slices.Equal(v.ApplyOnProviderStart, core.RestartSettings()) {
		t.Fatalf("after failed attach = %+v", v)
	}
	// Retrying attach after recovery adopts the saved relay and clears deferred state.
	newPortalNet = orig
	if code, out := setHost(t, h, client, "portal", true); code != 200 {
		t.Fatalf("retry attach = %d %v", code, out)
	}
	h.pmu.Lock()
	relays := slices.Clone(h.portalOptions.Relays)
	h.pmu.Unlock()
	if !slices.Equal(relays, []string{"https://retry.example"}) {
		t.Fatalf("retried attached relays = %v", relays)
	}
	if v = getSettingsView(t, h, client); len(v.PendingRestart) != 0 || len(v.ApplyOnProviderStart) != 0 {
		t.Fatalf("after retried attach = %+v", v)
	}
}

// If saving network.permitted fails (for example on a stale If-Match ETag)
// after attachLocked created h.portalNet, h.portalNet stays allocated and the
// running baseline stays synced to it so later edits mark pending_restart.
func TestPortalAttachPreservesBaselineOnPermittedConflict(t *testing.T) {
	h, client := consoleHost(t)
	if code, _ := putSettingsView(t, h, client, `{"portal_relays":"https://stale-etag.example"}`); code != 200 {
		t.Fatalf("deferred save failed: %d", code)
	}
	base := "http://" + h.Addr()
	req, _ := http.NewRequest("PUT", base+"/console/api/providers/portal", strings.NewReader(`{"enabled":true}`))
	for k, v := range map[string]string{
		"X-Flats-Console": "1",
		"Origin":          base,
		"Sec-Fetch-Site":  "same-origin",
		"Content-Type":    "application/json",
		"If-Match":        `"stale"`,
	} {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("stale ETag attach = %d, want 412", resp.StatusCode)
	}
	// h.portalNet was already constructed with https://stale-etag.example, so
	// deferred tracking is cleared and pending_restart is [] until edited again.
	if v := getSettingsView(t, h, client); len(v.PendingRestart) != 0 || len(v.ApplyOnProviderStart) != 0 {
		t.Fatalf("after 412 attach = %+v", v)
	}
	code, put := putSettingsView(t, h, client, `{"portal_relays":"https://after-conflict.example"}`)
	if code != 200 || !slices.Equal(put.RestartRequired, []string{"portal_relays"}) || !slices.Equal(put.PendingRestart, []string{"portal_relays"}) {
		t.Fatalf("edit after 412 attach = %d %+v", code, put)
	}
}

func putSettingsViewWithTimeout(t *testing.T, h *Host, client *http.Client, body string, timeout time.Duration) (int, settingsAPIView) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	base := "http://" + h.Addr()
	req, err := http.NewRequestWithContext(ctx, "PUT", base+"/console/api/settings", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Flats-Console", "1")
	req.Header.Set("Origin", base)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("PUT /console/api/settings: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var out settingsAPIView
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode settings (%d): %v\n%s", resp.StatusCode, err, raw)
	}
	return resp.StatusCode, out
}

// A settings PUT racing portal.New sees portalDeferred == false (because
// BeginPortalAttach already ran) and reports restart_required + pending_restart
// instead of falsely reporting applied.
func TestPortalAttachRaceWithSettingsSave(t *testing.T) {
	orig := newPortalNet
	t.Cleanup(func() { newPortalNet = orig })
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var releaseOnce sync.Once
	unlock := func() { releaseOnce.Do(func() { close(release) }) }
	newPortalNet = func(cfg portal.Config) (*portal.Net, error) {
		once.Do(func() { close(entered) })
		<-release
		return orig(cfg)
	}

	h, client := consoleHost(t)
	attached := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := h.SetNetworkProvider(context.Background(), "portal", true, "")
		attached <- err
	}()
	// Register after consoleHost(t) so LIFO cleanup unblocks and joins the attach
	// goroutine before h.Close() acquires h.pmu or restores newPortalNet.
	t.Cleanup(func() {
		unlock()
		<-done
	})

	select {
	case <-entered:
	case err := <-attached:
		t.Fatalf("attach returned before reaching newPortalNet: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for attach to enter newPortalNet")
	}
	code, put := putSettingsViewWithTimeout(t, h, client, `{"portal_relays":"https://racer.example.com"}`, 5*time.Second)
	unlock()
	if err := <-attached; err != nil {
		t.Fatalf("attach finished with error: %v", err)
	}
	if code != 200 || !slices.Equal(put.RestartRequired, []string{"portal_relays"}) || !slices.Equal(put.PendingRestart, []string{"portal_relays"}) || len(put.Applied) != 0 {
		t.Fatalf("racing PUT = %d %+v", code, put)
	}
	v := getSettingsView(t, h, client)
	if !slices.Equal(v.PendingRestart, []string{"portal_relays"}) || len(v.ApplyOnProviderStart) != 0 {
		t.Fatalf("GET after raced attach = %+v", v)
	}
}

// SIGHUP reload on a live host: deferred changes log OnProviderStart and keep
// pending_restart empty; simultaneous permit+relay edit attaches with the new
// relay and leaves nothing pending; post-attach reload marks pending_restart
// and reverting clears it.
func TestReloadPortalPendingRestartOnLiveHost(t *testing.T) {
	ctx := context.Background()
	h, client := consoleHost(t)
	logs := captureLog(h)

	editHostConfig(t, h, func(d *config.Document) error {
		return d.Set("portal.relays", "https://first.example.com")
	})
	if err := h.ReloadConfig(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs(), "applying when its provider turns on") || strings.Contains(logs(), "applying at the next start: portal.relays") {
		t.Fatalf("deferred reload logs = %q", logs())
	}
	if v := getSettingsView(t, h, client); len(v.PendingRestart) != 0 || !slices.Equal(v.ApplyOnProviderStart, core.RestartSettings()) {
		t.Fatalf("after deferred reload = %+v", v)
	}

	// The reload that first permits Portal supplies its new relay and suffix setting.
	editHostConfig(t, h, func(d *config.Document) error {
		if err := d.Set("portal.relays", "https://second.example.com"); err != nil {
			return err
		}
		if err := d.Set("portal.name_suffix", "true"); err != nil {
			return err
		}
		return d.Set("network.permitted", "portal")
	})
	if err := h.ReloadConfig(ctx); err != nil {
		t.Fatal(err)
	}
	if !h.Providers.HostAllows(provider.Portal) {
		t.Fatal("portal was not granted by reload")
	}
	h.pmu.Lock()
	relays := slices.Clone(h.portalOptions.Relays)
	suffix := h.portalOptions.NameSuffix
	h.pmu.Unlock()
	if !slices.Equal(relays, []string{"https://second.example.com"}) || !suffix {
		t.Fatalf("attached relays = %v, name suffix = %t", relays, suffix)
	}
	const keys = "portal.relays, portal.name_suffix"
	if !strings.Contains(logs(), "applying when its provider turns on (or at the next start): "+keys) ||
		strings.Contains(logs(), "applying at the next start:") {
		t.Fatalf("reload+attach logs = %q", logs())
	}
	if v := getSettingsView(t, h, client); len(v.PendingRestart) != 0 || len(v.ApplyOnProviderStart) != 0 {
		t.Fatalf("after reload+attach = %+v", v)
	}

	// After attach, only values that differ from the running options await restart.
	editHostConfig(t, h, func(d *config.Document) error {
		if err := d.Set("portal.relays", "https://third.example.com"); err != nil {
			return err
		}
		return d.Set("portal.name_suffix", "false")
	})
	if err := h.ReloadConfig(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs(), "applying at the next start: "+keys) {
		t.Fatalf("post-attach reload logs = %q", logs())
	}
	if v := getSettingsView(t, h, client); !slices.Equal(v.PendingRestart, []string{"portal_name_suffix", "portal_relays"}) {
		t.Fatalf("after post-attach reload = %+v", v)
	}
	editHostConfig(t, h, func(d *config.Document) error {
		if err := d.Set("portal.relays", "https://second.example.com"); err != nil {
			return err
		}
		return d.Set("portal.name_suffix", "true")
	})
	if err := h.ReloadConfig(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Count(logs(), "applying at the next start:") != 1 {
		t.Fatalf("revert reload logged stale AwaitRestart = %q", logs())
	}
	if v := getSettingsView(t, h, client); len(v.PendingRestart) != 0 {
		t.Fatalf("after revert reload = %+v", v)
	}
}

// A legacy host started with --relays refuses changes in both PUT and SIGHUP
// reload, so portal_relays never enters pending_restart.
func TestLegacyPinnedRelaysNeverPendingRestart(t *testing.T) {
	dir := t.TempDir()
	h, client := consoleHostWith(t, dir, func(o *Options) {
		o.Portal = true
		o.Relays = []string{"https://pinned.example.com"}
		o.Set = map[string]bool{"portal": true, "relays": true}
	})
	if v := getSettingsView(t, h, client); len(v.PendingRestart) != 0 {
		t.Fatalf("initial pinned host = %+v", v)
	}
	if code, _ := putSettingsView(t, h, client, `{"portal_relays":"https://other.example.com"}`); code != http.StatusConflict {
		t.Fatalf("pinned PUT = %d", code)
	}
	editHostConfig(t, h, func(d *config.Document) error {
		return d.Set("portal.relays", "https://other.example.com")
	})
	if err := h.ReloadConfig(context.Background()); !errors.Is(err, core.ErrConfigOverridden) {
		t.Fatalf("pinned reload = %v", err)
	}
	if v := getSettingsView(t, h, client); len(v.PendingRestart) != 0 {
		t.Fatalf("pinned host after refusals = %+v", v)
	}
}
