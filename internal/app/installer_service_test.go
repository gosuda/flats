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
	"sleep": `echo "sleep $*" >>"$HOME/calls"`,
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

// runInstaller upgrades a service that runs the binary at runs, or the
// installed one. PATH holds only the fakes and plain file tools, so no real
// service can be reached. The output ends with the calls that were made.
func runInstaller(t *testing.T, system string, listed, restart int, runs string) (string, error) {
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
		if err != nil && strings.HasPrefix(name, "sha") {
			continue // One of the two checksum tools is enough.
		}
		if err != nil {
			t.Fatal(err)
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
	if runs == "" {
		runs = flats
	}
	write(filepath.Join(home, "Library", "LaunchAgents", "dev.flats.serve.plist"), "<string>"+runs+"</string>\n<string>--config</string>\n<string>"+home+"/config.json</string>\n", 0o644)
	write(filepath.Join(home, ".config", "systemd", "user", "flats.service"), "ExecStart="+runs+" serve --config "+home+"/config.json\n", 0o644)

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
	return fmt.Sprintf("%srestarts: %d, waits of 1 s: %d\n", out, strings.Count(string(calls), "restart\n"), strings.Count(string(calls), "sleep 1\n")), runErr
}

// An upgrade restarts a running service and leaves one that the user stopped
// alone, also when the stop comes after the installer first looked.
func TestInstallerUpgradesTheService(t *testing.T) {
	ostest.SkipOnWindows(t, "install.ps1 installs Flats there")
	const (
		always  = 1000
		stopped = "the Flats service is installed but stopped"
		since   = "the service was stopped and stays stopped"
		restart = "restarting the existing Flats service"
		start   = "Start the service:"
		running = "Flats is running at"
	)
	for _, tc := range []struct {
		name            string
		system          string
		listed, refusal int
		runs            string
		fails           bool
		want            []string
		not             []string
	}{
		{"macOS running", "Darwin", always, 0, "", false, []string{restart, running, "restarts: 1, waits of 1 s: 0\n"}, []string{stopped, since, start}},
		{"macOS stopped before", "Darwin", 0, 113, "", false, []string{stopped, start, "restarts: 0, waits of 1 s: 0\n"}, []string{restart, since, running}},
		{"macOS stopped during the download", "Darwin", 1, 113, "", false, []string{since, stopped, start, "restarts: 0, waits of 1 s: 0\n"}, []string{restart, running}},
		{"macOS gone at the restart", "Darwin", 2, 113, "", false, []string{since, stopped, start, "restarts: 1, waits of 1 s: 0\n"}, []string{running, "refused"}},
		{"macOS still stopping", "Darwin", 12, 37, "", false, []string{since, stopped, start, "restarts: 1, waits of 1 s: 10\n"}, []string{running, "refused"}},
		{"macOS still stopping, another binary", "Darwin", 12, 37, "/opt/flats", false, []string{since, start, "restarts: 1, waits of 1 s: 10\n"}, []string{stopped, running}},
		{"macOS refuses", "Darwin", always, 5, "", true, []string{"could not restart the launchd agent (exit status 5: refused with 5)", "restarts: 1, waits of 1 s: 30\n"}, []string{since, stopped, start, running}},
		{"Linux running", "Linux", always, 0, "", false, []string{restart, running, "restarts: 1, waits of 1 s: 0\n"}, []string{stopped, since, start}},
		{"Linux stopped before", "Linux", 0, 0, "", false, []string{stopped, start, "restarts: 0, waits of 1 s: 0\n"}, []string{restart, since, running}},
		{"Linux stopped during the download", "Linux", 1, 0, "", false, []string{since, stopped, start, "restarts: 0, waits of 1 s: 0\n"}, []string{restart, running}},
		{"Linux refuses", "Linux", always, 1, "", true, []string{"could not restart flats.service", "restarts: 1, waits of 1 s: 0\n"}, []string{since, stopped, start, running}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, err := runInstaller(t, tc.system, tc.listed, tc.refusal, tc.runs)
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
