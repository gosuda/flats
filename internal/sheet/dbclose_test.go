package sheet

import (
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
)

// The test binary holds the driver versions keepLogOnClose was checked
// against, so after a change of either module in go.mod this test fails
// until auditedSQLiteDriver names the new versions. Another version of
// either module, a replace of either, a missing module and a binary
// without module information each fail the audit, which names the module.
func TestKeepLogDriverIsAudited(t *testing.T) {
	if err := auditDriver(debug.ReadBuildInfo()); err != nil {
		t.Fatalf("the test binary fails the audit of %s: %v", auditedSQLiteDriver, err)
	}
	if err := driverAudit(); err != nil {
		t.Fatalf("the audit of this binary failed: %v", err)
	}
	audited := func() *debug.BuildInfo {
		info := &debug.BuildInfo{Deps: []*debug.Module{{Path: "golang.org/x/sys", Version: "v0.1.0"}}}
		for _, m := range strings.Fields(auditedSQLiteDriver) {
			path, version, _ := strings.Cut(m, "@")
			info.Deps = append(info.Deps, &debug.Module{Path: path, Version: version})
		}
		return info
	}
	if err := auditDriver(audited(), true); err != nil {
		t.Fatalf("the audited modules fail the audit: %v", err)
	}
	for _, path := range []string{"modernc.org/sqlite", "modernc.org/libc"} {
		for _, tc := range []struct {
			name   string
			change func(info *debug.BuildInfo, m *debug.Module)
			names  string
		}{
			{"another version", func(_ *debug.BuildInfo, m *debug.Module) { m.Version = "v9.9.9" }, "v9.9.9"},
			{"a replace", func(_ *debug.BuildInfo, m *debug.Module) {
				m.Replace = &debug.Module{Path: "example.com/fork", Version: "v9.9.9"}
			}, "example.com/fork v9.9.9"},
			{"no module", func(info *debug.BuildInfo, m *debug.Module) {
				info.Deps = slices.DeleteFunc(info.Deps, func(d *debug.Module) bool { return d == m })
			}, ""},
		} {
			info := audited()
			i := slices.IndexFunc(info.Deps, func(m *debug.Module) bool { return m.Path == path })
			tc.change(info, info.Deps[i])
			if err := auditDriver(info, true); err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), tc.names) {
				t.Errorf("%s with %s: the audit answered %v", path, tc.name, err)
			}
		}
	}
	if err := auditDriver(nil, false); err == nil || !strings.Contains(err.Error(), "modernc.org/sqlite") {
		t.Errorf("a binary without module information: the audit answered %v", err)
	}
}

// When the audit of the driver fails, keepLogOnClose returns its error
// before it reads a field of the connection or calls SQLite, and the close
// goes on as when the fields are missing: the load refusal of a sheet with
// a long log closes its connections, the instance holds no handle, the
// rows stay the same and the host log has the warning. SQLite, not told to
// keep the log, checkpoints it into sheet.db on that close.
func TestKeepLogOnCloseRefusesAnUnauditedDriver(t *testing.T) {
	ownTempDir(t)
	e := behindLog(t, 6*copyChunk)
	rows := refusedRows(t, e.dir)
	db := filepath.Join(e.dir, dbName)
	hash := func() [sha256.Size]byte {
		t.Helper()
		data, err := os.ReadFile(db)
		if err != nil {
			t.Fatal(err)
		}
		return sha256.Sum256(data)
	}
	before := hash()
	audit := errors.New("the binary has modernc.org/sqlite v9.9.9, checked at v1.63.0")
	was := driverAudit
	driverAudit = func() error { return audit }
	t.Cleanup(func() { driverAudit = was })
	if err := keepLogOnClose(struct{}{}); !errors.Is(err, audit) {
		t.Fatalf("keepLogOnClose of a value without a handle = %v, want the audit's error", err)
	}

	r := openRefused(t, e, "behind flats.db")
	if got := refusedRows(t, e.dir); got != rows {
		t.Fatalf("the refusal changed the rows:\n%s", dumpDiff(rows, got))
	}
	r.noHandle(t, e.dir)
	r.wantRefusals(t)
	lines := r.log.lines("sheet close")
	if len(lines) != 1 || !strings.Contains(lines[0], "level=WARN") || !strings.Contains(lines[0], audit.Error()) {
		t.Fatalf("the log lines about the close are %q, want a warning with %q", lines, audit)
	}
	if hash() == before {
		t.Fatal("sheet.db kept its bytes: the close kept the log, so SQLite was told to")
	}
	r.in.Stop()
	if got := refusedRows(t, e.dir); got != rows {
		t.Fatalf("the stop changed the rows:\n%s", dumpDiff(rows, got))
	}
	noPrivateCopies(t)
}
