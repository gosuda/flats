package scoreboard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// reading is what a pretended machine shows once.
type reading struct {
	load    float64
	battery bool
	aside   bool
}

// pretend is a machine of 14 cores that shows the readings one after the
// other, and the last one from then on. slept counts how long it waited.
func pretend(slept *time.Duration, readings ...reading) *machine {
	i := -1
	return &machine{
		cores: 14,
		load: func() (float64, error) {
			i = min(i+1, len(readings)-1)
			return readings[i].load, nil
		},
		onBattery: func() (bool, error) { return readings[max(i, 0)].battery, nil },
		setAside:  func() (bool, error) { return readings[max(i, 0)].aside, nil },
		sleep: func(_ context.Context, d time.Duration) error {
			if slept != nil {
				*slept += d
			}
			return nil
		},
	}
}

func TestCalm(t *testing.T) {
	for name, c := range map[string]struct {
		reading reading
		want    string
	}{
		"calm":       {reading{load: 7}, ""},
		"busy":       {reading{load: 7.1}, "nothing is measured: the load of the last minute is 7.1, above 7, which is half the number of cores"},
		"on battery": {reading{load: 1, battery: true}, "nothing is measured: the computer runs on battery power"},
		"set aside":  {reading{load: 1, aside: true}, "nothing is measured: macOS runs this as background work, on its slow cores; keep the window it was started from in front"},
	} {
		load, err := pretend(nil, c.reading).calm()
		if got := message(err); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
		if load != c.reading.load {
			t.Errorf("%s: load %v", name, load)
		}
	}
	broken := pretend(nil, reading{})
	broken.onBattery = func() (bool, error) { return false, errors.New("pmset: gone") }
	if _, err := broken.calm(); message(err) != "pmset: gone" {
		t.Errorf("a power source that cannot be read: %v", err)
	}
	broken = pretend(nil, reading{})
	broken.setAside = func() (bool, error) { return false, errors.New("ps: gone") }
	if _, err := broken.calm(); message(err) != "ps: gone" {
		t.Errorf("a priority that cannot be read: %v", err)
	}
}

func message(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestWaitUntilCalm(t *testing.T) {
	var slept time.Duration
	if err := pretend(&slept, reading{load: 20}, reading{load: 9}, reading{load: 3}).waitUntilCalm(t.Context()); err != nil || slept != 2*calmPoll {
		t.Errorf("a load that goes down: %v after %s", err, slept)
	}
	slept = 0
	if err := pretend(&slept, reading{load: 6.9}, reading{load: 5.7}, reading{load: 5.6}).waitUntilCalm(t.Context()); err != nil || slept != 2*calmPoll {
		t.Errorf("a load just below the limit: %v after %s", err, slept)
	}
	slept = 0
	if err := pretend(&slept, reading{load: 6.9}).waitUntilCalm(t.Context()); err != nil || slept != calmWait {
		t.Errorf("a load that stays just below the limit: %v after %s", err, slept)
	}
	slept = 0
	err := pretend(&slept, reading{load: 20}).waitUntilCalm(t.Context())
	if want := "nothing is measured: the load of the last minute is 20.0, above 7, which is half the number of cores, also 5m0s after the builds"; message(err) != want || slept != calmWait {
		t.Errorf("a load that stays: %v after %s", err, slept)
	}
	slept = 0
	if err := pretend(&slept, reading{load: 1, battery: true}, reading{load: 1}).waitUntilCalm(t.Context()); err != nil || slept != calmPoll {
		t.Errorf("a cable that is plugged in again: %v after %s", err, slept)
	}
}

// The real readings, on the systems where the runner measures.
func TestThisMachine(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		if _, err := environment(); !errors.Is(err, errNoMachine) {
			t.Fatalf("environment on %s: %v", runtime.GOOS, err)
		}
		return
	}
	t.Setenv("LC_ALL", "de_DE.UTF-8") // writes 1,90
	m := thisMachine()
	if load, err := m.load(); err != nil || load < 0 {
		t.Errorf("load %v, %v", load, err)
	}
	if _, err := m.onBattery(); err != nil {
		t.Error(err)
	}
	if _, err := m.setAside(); err != nil {
		t.Error(err)
	}
	e, err := environment()
	if err != nil {
		t.Fatal(err)
	}
	if e.Chip == "" || e.Cores < 1 || e.MemoryGB < 1 || !strings.Contains(e.OS, " ") || e.Power != "ac" {
		t.Errorf("environment %+v", e)
	}
}

func TestIsBackground(t *testing.T) {
	for priority, want := range map[string]bool{"0": true, "4": true, "5": false, "31": false} {
		if got, err := isBackground(priority); err != nil || got != want {
			t.Errorf("priority %s: %v, %v", priority, got, err)
		}
	}
	if aside, err := isBackground(""); err == nil || aside {
		t.Errorf("no priority: %v, %v", aside, err)
	}
}

func TestDischarging(t *testing.T) {
	mains := map[string]string{"type": "Mains", "online": "1"}
	port := map[string]string{"type": "USB", "online": "0"}
	mouse := map[string]string{"type": "Battery", "scope": "Device", "status": "Discharging", "online": "1"}
	battery := func(status string) map[string]string { return map[string]string{"type": "Battery", "status": status} }
	for name, c := range map[string]struct {
		supplies []map[string]string
		want     bool
	}{
		"a server":                        {nil, false},
		"a desktop with a port and mouse": {[]map[string]string{port, mouse}, false},
		"a laptop with its cable":         {[]map[string]string{mains, battery("Charging")}, false},
		"a full battery":                  {[]map[string]string{mains, battery("Full")}, false},
		"a laptop on battery":             {[]map[string]string{port, mouse, battery("Discharging")}, true},
	} {
		dir := t.TempDir()
		for i, files := range c.supplies {
			supply := filepath.Join(dir, fmt.Sprint(i))
			if err := os.Mkdir(supply, 0o755); err != nil {
				t.Fatal(err)
			}
			for file, text := range files {
				if err := os.WriteFile(filepath.Join(supply, file), []byte(text+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		if got, err := discharging(dir); err != nil || got != c.want {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
}

func TestIsReference(t *testing.T) {
	tree := treeOf(map[string]string{referenceFile: `{"chip": "Chip 1", "cores": 14, "memory_gb": 36}`})
	same := Environment{Chip: "Chip 1", Cores: 14, MemoryGB: 36, OS: "macOS 27.3.1", Load: [2]float64{1, 2}}
	for name, c := range map[string]struct {
		change func(e *Environment)
		want   bool
	}{
		"the same kind": {func(*Environment) {}, true},
		"another chip":  {func(e *Environment) { e.Chip = "Chip 2" }, false},
		"fewer cores":   {func(e *Environment) { e.Cores = 12 }, false},
		"more memory":   {func(e *Environment) { e.MemoryGB = 48 }, false},
	} {
		e := same
		c.change(&e)
		if got, err := isReference(tree, e); err != nil || got != c.want {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
	if _, err := isReference(treeOf(nil), same); err == nil {
		t.Error("a repository without the file has a reference machine")
	}
}
