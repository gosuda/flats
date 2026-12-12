package core_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/config"
	"github.com/gosuda/flats/internal/core"
	"github.com/gosuda/flats/internal/store"
)

// Without a source the settings start at config.json's frozen defaults and
// never touch the database settings table.
func TestSettingsDefaultsComeFromConfig(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	if err := e.st.SetSetting(ctx, core.SetKeepVersions, "99"); err != nil {
		t.Fatal(err)
	}
	all, err := e.svc.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range all {
		key, ok := core.SettingConfigKey(k)
		if !ok {
			t.Fatalf("setting %s has no config key", k)
		}
		def, _ := config.Default(key)
		if want := core.Defaults[k]; v != want || want != formatDefault(def) {
			t.Errorf("%s = %q, default %q, config default %v", k, v, want, def)
		}
	}
	if _, err := e.svc.UpdateSettings(ctx, map[string]string{core.SetKeepVersions: "3"}); err != nil {
		t.Fatal(err)
	}
	if v, _ := e.st.GetSetting(ctx, core.SetKeepVersions, ""); v != "99" {
		t.Fatalf("settings table written: %q", v)
	}
	// config.json's ranges and rules apply to console values too.
	for k, v := range map[string]string{core.SetKeepVersions: "9007199254740992", core.SetPortalDiscover: "false"} {
		if _, err := e.svc.UpdateSettings(ctx, map[string]string{k: v}); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s=%s: %v", k, v, err)
		}
	}
}

func formatDefault(v any) string {
	switch v := v.(type) {
	case int64:
		return strconv.FormatInt(v, 10)
	case bool:
		return strconv.FormatBool(v)
	case []string:
		if len(v) == 0 {
			return ""
		}
	case string:
		return v
	}
	return "?"
}

// A source saves before it applies: a failed save changes nothing, and a
// conflict is reported as ErrConflict.
func TestSettingsSourceSavesBeforeApplying(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	doc, err := config.New(config.NewInstanceID(), dir)
	if err != nil {
		t.Fatal(err)
	}
	var saved *config.Document
	fail := error(nil)
	src, err := core.NewSettingsSource(doc, &core.SettingsFile{Mode: "config", Hash: "h0", Save: func(expected string, apply func(*config.Document) error) (string, error) {
		if fail != nil {
			return "", fail
		}
		saved = doc.Clone()
		return "h1", apply(saved)
	}})
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "flats.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc, err := core.New(ctx, core.Config{DataDir: dir, Store: st, Settings: src, Logf: t.Logf, Now: func() time.Time { return time.Now().UTC() }})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	if _, err := svc.UpdateSettings(ctx, map[string]string{core.SetUploadMaxBytes: "4096", core.SetPortalRelays: "https://relay.example.com"}); err != nil {
		t.Fatal(err)
	}
	if svc.UploadLimit() != 4096 || saved == nil {
		t.Fatal("save or apply missing")
	}
	if c, _ := saved.Effective(nil); c.System.UploadMaxBytes != 4096 || len(c.Portal.Relays) != 1 {
		t.Fatalf("saved = %+v %+v", c.System, c.Portal)
	}
	fail = &config.ConflictError{}
	if _, err := svc.UpdateSettings(ctx, map[string]string{core.SetUploadMaxBytes: "8192"}); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("conflict: %v", err)
	}
	fail = errors.New("disk full")
	if _, err := svc.UpdateSettings(ctx, map[string]string{core.SetUploadMaxBytes: "8192"}); err == nil || errors.Is(err, core.ErrInvalid) {
		t.Fatalf("write failure: %v", err)
	}
	if svc.UploadLimit() != 4096 {
		t.Fatal("a failed save was applied")
	}
}

func TestMissingSecretKeyWithSecretsRefused(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	if _, err := e.svc.CreateFlat(ctx, "app", "", core.ViaAPI); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SetSecret(ctx, "app", "TOKEN", "v", core.ViaCLI); err != nil {
		t.Fatal(err)
	}
	if err := core.CheckSecretKey(ctx, core.NewKeyFile(e.dataDir, ""), e.st); err != nil {
		t.Fatal(err)
	}
	if err := core.CheckSecretKey(ctx, core.NewKeyFile(t.TempDir(), ""), e.st); !errors.Is(err, core.ErrSecretKeyMissing) {
		t.Fatalf("missing key over secrets: %v", err)
	}
	if _, err := core.New(ctx, core.Config{DataDir: t.TempDir(), Store: e.st, Logf: t.Logf}); !errors.Is(err, core.ErrSecretKeyMissing) {
		t.Fatalf("core.New created a key over secrets: %v", err)
	}
}

func TestPinnedSettingRefusesChanges(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	doc, err := config.New(config.NewInstanceID(), dir)
	if err != nil {
		t.Fatal(err)
	}
	src, err := core.NewSettingsSource(doc, nil)
	if err != nil {
		t.Fatal(err)
	}
	src.Pin(core.SetPortalRelays, "the service's --relays flag")
	st, err := store.Open(filepath.Join(dir, "flats.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc, err := core.New(ctx, core.Config{DataDir: dir, Store: st, Settings: src, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	_, err = svc.UpdateSettings(ctx, map[string]string{core.SetPortalRelays: "https://relay.example.com", core.SetKeepVersions: "2"})
	if !errors.Is(err, core.ErrConfigOverridden) || !errors.Is(err, core.ErrConflict) || core.ErrorCategory(err) != "config_overridden" {
		t.Fatalf("pinned change: %v", err)
	}
	if all, _ := svc.Settings(ctx); all[core.SetKeepVersions] != "20" {
		t.Fatal("a refused update applied another setting")
	}
	if _, err := svc.UpdateSettings(ctx, map[string]string{core.SetPortalRelays: "", core.SetKeepVersions: "2"}); err != nil {
		t.Fatalf("unchanged pinned value: %v", err)
	}
	snap, err := svc.SettingsSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.PendingRestart) != 0 {
		t.Fatalf("pinned setting entered pending_restart: %v", snap.PendingRestart)
	}
}

func TestSettingsPendingRestartAndDeferredPortal(t *testing.T) {
	ctx := context.Background()

	// In-memory service: Config is nil while PendingRestart and ApplyOnProviderStart are tracked.
	e := newEnv(t)
	snap, err := e.svc.SettingsSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snap.Config != nil || snap.PendingRestart == nil || len(snap.PendingRestart) != 0 || snap.ApplyOnProviderStart == nil || len(snap.ApplyOnProviderStart) != 0 {
		t.Fatalf("initial memory snapshot = %+v", snap)
	}
	u, err := e.svc.UpdateSettingsMatch(ctx, map[string]string{
		core.SetPortalRelays:   "https://relay.example.com",
		core.SetPortalMaxRelay: "5",
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(u.PendingRestart, []string{core.SetPortalMaxRelay, core.SetPortalRelays}) {
		t.Fatalf("update pending = %v", u.PendingRestart)
	}
	snap, err = e.svc.SettingsSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(snap.PendingRestart, []string{core.SetPortalMaxRelay, core.SetPortalRelays}) {
		t.Fatalf("snapshot pending = %v", snap.PendingRestart)
	}
	// Updating an unrelated setting keeps pending restart intact.
	u, err = e.svc.UpdateSettingsMatch(ctx, map[string]string{core.SetVersionQuota: "4"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(u.PendingRestart, []string{core.SetPortalMaxRelay, core.SetPortalRelays}) {
		t.Fatalf("pending after unrelated update = %v", u.PendingRestart)
	}
	// Reverting one key clears only that key; reverting the second clears all.
	u, err = e.svc.UpdateSettingsMatch(ctx, map[string]string{core.SetPortalRelays: ""}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(u.PendingRestart, []string{core.SetPortalMaxRelay}) {
		t.Fatalf("pending after partial revert = %v", u.PendingRestart)
	}
	u, err = e.svc.UpdateSettingsMatch(ctx, map[string]string{core.SetPortalMaxRelay: "3"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if u.PendingRestart == nil || len(u.PendingRestart) != 0 {
		t.Fatalf("pending after full revert = %#v", u.PendingRestart)
	}

	// File-backed service with PortalDeferred: Portal edits apply when Portal turns on until BeginPortalAttach.
	dir := t.TempDir()
	doc, err := config.New(config.NewInstanceID(), dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.json")
	hash, err := config.Create(path, doc)
	if err != nil {
		t.Fatal(err)
	}
	src, err := core.NewSettingsSource(doc, &core.SettingsFile{
		Mode:           "config",
		Hash:           hash,
		PortalDeferred: true,
		Save:           config.NewWriter(path).Save,
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "flats.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc, err := core.New(ctx, core.Config{DataDir: dir, Store: st, Settings: src, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	snap, err = svc.SettingsSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snap.Config == nil || len(snap.PendingRestart) != 0 || !slices.Equal(snap.ApplyOnProviderStart, core.RestartSettings()) {
		t.Fatalf("deferred initial snapshot = %+v", snap)
	}
	u, err = svc.UpdateSettingsMatch(ctx, map[string]string{
		core.SetPortalRelays:   "https://deferred.example.com",
		core.SetPortalDiscover: "false",
		core.SetPortalMaxRelay: "2147483647",
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(u.PendingRestart) != 0 || !slices.Equal(u.ApplyOnProviderStart, core.RestartSettings()) {
		t.Fatalf("deferred update = %+v", u)
	}

	// CancelPortalAttach restores deferred state after a failed attach.
	attached, wasDeferred := svc.BeginPortalAttach()
	if !wasDeferred || attached[core.SetPortalRelays] != "https://deferred.example.com" || attached[core.SetPortalMaxRelay] != "2147483647" {
		t.Fatalf("begin attach = %v wasDeferred=%t", attached, wasDeferred)
	}
	svc.CancelPortalAttach()
	snap, err = svc.SettingsSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.PendingRestart) != 0 || !slices.Equal(snap.ApplyOnProviderStart, core.RestartSettings()) {
		t.Fatalf("after cancel attach = %+v", snap)
	}

	// Successful attach locks in the snapshotted strings and clears deferred state.
	attached, wasDeferred = svc.BeginPortalAttach()
	if !wasDeferred || attached[core.SetPortalDiscover] != "false" {
		t.Fatalf("second begin attach = %v wasDeferred=%t", attached, wasDeferred)
	}
	snap, err = svc.SettingsSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.PendingRestart) != 0 || len(snap.ApplyOnProviderStart) != 0 {
		t.Fatalf("after attach = %+v", snap)
	}
	// Editing after attach marks pending restart; reverting to the attached value clears it.
	u, err = svc.UpdateSettingsMatch(ctx, map[string]string{core.SetPortalMaxRelay: "7"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(u.PendingRestart, []string{core.SetPortalMaxRelay}) || len(u.ApplyOnProviderStart) != 0 {
		t.Fatalf("post-attach edit = %+v", u)
	}
	u, err = svc.UpdateSettingsMatch(ctx, map[string]string{core.SetPortalMaxRelay: "2147483647"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(u.PendingRestart) != 0 {
		t.Fatalf("post-attach revert = %+v", u.PendingRestart)
	}
	// BeginPortalAttach when already non-deferred still updates running and returns wasDeferred=false.
	if _, err := svc.UpdateSettingsMatch(ctx, map[string]string{core.SetPortalMaxRelay: "9"}, ""); err != nil {
		t.Fatal(err)
	}
	snap2, wasDeferred2 := svc.BeginPortalAttach()
	if wasDeferred2 || snap2[core.SetPortalMaxRelay] != "9" {
		t.Fatalf("non-deferred begin attach = %v wasDeferred=%t", snap2, wasDeferred2)
	}
	snap, err = svc.SettingsSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.PendingRestart) != 0 {
		t.Fatalf("pending after non-deferred re-snapshot = %v", snap.PendingRestart)
	}
}
