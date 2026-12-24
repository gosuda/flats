package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gosuda/flats/internal/ostest"
)

// installerFakes stand in for every program that knows the machine or its
// services. The service answers LISTED questions about itself with yes, and
// then it is gone; a restart succeeds only with RESTART=0.
var installerFakes = map[string]string{
	"uname": `case "$1" in -s) echo "$SYSTEM" ;; *) echo arm64 ;; esac`,
	"id":    `echo 501`,
	"curl":  `exit 0`,
	"sleep": `exit 0`,
	"listed": `n=0
if [ -f "$HOME/asked" ]; then read -r n <"$HOME/asked"; fi
echo $((n + 1)) >"$HOME/asked"
[ "$n" -lt "$LISTED" ]`,
	"restart": `echo restart >>"$HOME/calls"
[ "$RESTART" = 0 ] || echo "refused with $RESTART" >&2
exit "$RESTART"`,
	"launchctl": `case "$*" in
"print gui/501") ;;
"print gui/501/dev.flats.serve") listed && echo "state = running" ;;
"kickstart -k gui/501/dev.flats.serve") restart ;;
*) echo "unexpected: launchctl $*" >&2; exit 99 ;;
esac`,
	"systemctl": `case "$*" in
"--user is-active flats.service") if listed; then echo active; else echo inactive; exit 3; fi ;;
"--user restart flats.service") restart ;;
"--user show-environment" | "--user daemon-reload" | "--user is-enabled flats.service") ;;
*) echo "unexpected: systemctl $*" >&2; exit 99 ;;
esac`,
}

// runInstaller upgrades an installed service in a temporary home. PATH holds
// only the fakes and plain file tools, so no real service can be reached.
func runInstaller(t *testing.T, system string, listed, restart int) (string, error) {
	t.Helper()
	home, bin, release := t.TempDir(), t.TempDir(), t.TempDir()
	write := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range installerFakes {
		write(filepath.Join(bin, name), "#!/bin/sh\n"+body+"\n", 0o755)
	}
	for _, name := range []string{"awk", "cat", "chmod", "cp", "grep", "gzip", "mkdir", "mktemp", "mv", "rm", "sed", "tar", "tr", "sha256sum", "shasum"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue // One of the two checksum tools is enough.
		}
		if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}

	binary := []byte("#!/bin/sh\necho flats v9.9.9\n")
	var archive bytes.Buffer
	zip := gzip.NewWriter(&archive)
	files := tar.NewWriter(zip)
	if err := files.WriteHeader(&tar.Header{Name: "flats", Mode: 0o755, Size: int64(len(binary))}); err != nil {
		t.Fatal(err)
	}
	if _, err := files.Write(binary); err != nil {
		t.Fatal(err)
	}
	if err := files.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zip.Close(); err != nil {
		t.Fatal(err)
	}
	asset := "flats_" + strings.ToLower(system) + "_arm64.tar.gz"
	write(filepath.Join(release, asset), archive.String(), 0o644)
	write(filepath.Join(release, "checksums.txt"), fmt.Sprintf("%x  %s\n", sha256.Sum256(archive.Bytes()), asset), 0o644)

	flats := filepath.Join(home, ".local", "bin", "flats")
	write(flats, "the old binary", 0o755)
	write(filepath.Join(home, "Library", "LaunchAgents", "dev.flats.serve.plist"), "<string>"+flats+"</string>\n<string>--config</string>\n<string>"+home+"/config.json</string>\n", 0o644)
	write(filepath.Join(home, ".config", "systemd", "user", "flats.service"), "ExecStart="+flats+" serve --config "+home+"/config.json\n", 0o644)

	script, err := filepath.Abs(filepath.Join("..", "..", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", script)
	cmd.Env = []string{"PATH=" + bin, "HOME=" + home, "TMPDIR=" + t.TempDir(), "FLATS_DOWNLOAD_BASE=" + release,
		"SYSTEM=" + system, fmt.Sprintf("LISTED=%d", listed), fmt.Sprintf("RESTART=%d", restart)}
	out, runErr := cmd.CombinedOutput()
	if got, err := os.ReadFile(flats); err != nil || !bytes.Equal(got, binary) {
		t.Errorf("the new binary is not installed (%v)", err)
	}
	calls, err := os.ReadFile(filepath.Join(home, "calls"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(out) + "restarts: " + fmt.Sprint(strings.Count(string(calls), "restart")), runErr
}

// An upgrade restarts a running service and leaves one that the user stopped
// alone, also when the stop comes after the installer first looked.
func TestInstallerUpgradesTheService(t *testing.T) {
	ostest.SkipOnWindows(t, "install.ps1 installs Flats there")
	const (
		always  = 1000
		stopped = "the Flats service is installed but stopped"
		start   = "Start the service:"
		running = "Flats is running at"
	)
	for _, tc := range []struct {
		name            string
		system          string
		listed, restart int
		fails           bool
		want            []string
		not             []string
	}{
		{"macOS running", "Darwin", always, 0, false, []string{running, "restarts: 1"}, []string{stopped, start}},
		{"macOS stopped before", "Darwin", 0, 113, false, []string{stopped, start, "restarts: 0"}, []string{running}},
		{"macOS stopped during the download", "Darwin", 1, 113, false, []string{stopped, start, "restarts: 0"}, []string{running}},
		{"macOS gone at the restart", "Darwin", 2, 113, false, []string{stopped, start, "restarts: 1"}, []string{running, "refused"}},
		{"macOS still stopping", "Darwin", 12, 37, false, []string{stopped, start, "restarts: 1"}, []string{running, "refused"}},
		{"macOS refuses", "Darwin", always, 5, true, []string{"could not restart the launchd agent (refused with 5)", "restarts: 1"}, []string{stopped, start, running}},
		{"Linux running", "Linux", always, 0, false, []string{running, "restarts: 1"}, []string{stopped, start}},
		{"Linux stopped before", "Linux", 0, 0, false, []string{stopped, start, "restarts: 0"}, []string{running}},
		{"Linux stopped during the download", "Linux", 1, 0, false, []string{stopped, start, "restarts: 0"}, []string{running}},
		{"Linux refuses", "Linux", always, 1, true, []string{"could not restart flats.service", "restarts: 1"}, []string{stopped, start, running}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, err := runInstaller(t, tc.system, tc.listed, tc.restart)
			if (err != nil) != tc.fails {
				t.Errorf("err = %v, want failure %t", err, tc.fails)
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("output lacks %q", want)
				}
			}
			for _, not := range append(tc.not, "unexpected:", "not found") {
				if strings.Contains(out, not) {
					t.Errorf("output has %q", not)
				}
			}
			if t.Failed() {
				t.Log(out)
			}
		})
	}
}
