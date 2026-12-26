package scoreboard

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	referenceFile = dataDir + "reference.json"

	calmWait = 5 * time.Minute // rule 41
	calmPoll = 5 * time.Second

	backgroundPriority = 4 // the highest one that macOS gives to background work
)

// machine answers what rule 41 asks about the computer.
type machine struct {
	load      func() (float64, error) // of the last minute
	onBattery func() (bool, error)
	setAside  func() (bool, error) // whether the system runs this as background work
	cores     int
	sleep     func(ctx context.Context, d time.Duration) error
}

func thisMachine() *machine {
	return &machine{load: loadAverage, onBattery: onBattery, setAside: setAside, cores: runtime.NumCPU(), sleep: sleep}
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// limit is the highest load at which something is measured.
func (m *machine) limit() float64 { return float64(m.cores) / 2 }

// busy says why nothing can be measured now, or "". It also returns the load.
func (m *machine) busy() (why string, load float64, err error) {
	if load, err = m.load(); err != nil {
		return "", 0, err
	}
	battery, err := m.onBattery()
	if err != nil {
		return "", 0, err
	}
	aside, err := m.setAside()
	switch limit := m.limit(); {
	case err != nil:
		return "", 0, err
	case aside:
		why = "macOS runs this as background work, on its slow cores; keep the window it was started from in front"
	case battery:
		why = "the computer runs on battery power"
	case load > limit:
		why = fmt.Sprintf("the load of the last minute is %.1f, above %g, which is half the number of cores", load, limit)
	}
	return why, load, nil
}

// calm returns the load, or an error when the machine is busy.
func (m *machine) calm() (float64, error) {
	why, load, err := m.busy()
	if err == nil && why != "" {
		err = fmt.Errorf("nothing is measured: %s", why)
	}
	return load, err
}

// waitUntilCalm gives the load of a build time to go down. It waits for a fifth
// less than the limit, because the runs that follow add some load themselves.
func (m *machine) waitUntilCalm(ctx context.Context) error {
	for waited := time.Duration(0); ; waited += calmPoll {
		why, load, err := m.busy()
		if err != nil || why == "" && (load <= 0.8*m.limit() || waited >= calmWait) {
			return err
		}
		if waited >= calmWait {
			return fmt.Errorf("nothing is measured: %s, also %s after the builds", why, calmWait)
		}
		if err := m.sleep(ctx, calmPoll); err != nil {
			return err
		}
	}
}

var errNoMachine = fmt.Errorf("times are measured on macOS and Linux only, not on %s", runtime.GOOS)

// environment describes the kind of machine. It holds no name of the machine
// or of a person.
func environment() (Environment, error) {
	e := Environment{Cores: runtime.NumCPU(), Power: "ac"}
	var memory int64
	var err error
	switch runtime.GOOS {
	case "darwin":
		var version, bytes string
		if e.Chip, err = output("sysctl", "-n", "machdep.cpu.brand_string"); err != nil {
			return e, err
		}
		if version, err = output("sw_vers", "-productVersion"); err != nil {
			return e, err
		}
		if bytes, err = output("sysctl", "-n", "hw.memsize"); err != nil {
			return e, err
		}
		e.OS = "macOS " + version
		memory, err = strconv.ParseInt(bytes, 10, 64)
	case "linux":
		var info, sizes, kernel []byte
		if info, err = os.ReadFile("/proc/cpuinfo"); err != nil {
			return e, err
		}
		if sizes, err = os.ReadFile("/proc/meminfo"); err != nil {
			return e, err
		}
		if kernel, err = os.ReadFile("/proc/sys/kernel/osrelease"); err != nil {
			return e, err
		}
		if e.Chip = field(string(info), "model name"); e.Chip == "" {
			e.Chip = runtime.GOARCH
		}
		// What follows the version can be a name that the builder chose.
		version, _, _ := strings.Cut(strings.TrimSpace(string(kernel)), "-")
		e.OS = "Linux " + version
		kib, _, _ := strings.Cut(field(string(sizes), "MemTotal"), " ")
		memory, err = strconv.ParseInt(kib, 10, 64)
		memory <<= 10
	default:
		err = errNoMachine
	}
	e.MemoryGB = int(memory >> 30)
	return e, err
}

// field returns the value of the first line "name: value".
func field(text, name string) string {
	for line := range strings.Lines(text) {
		if key, value, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(key) == name {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func output(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C") // some languages write 1,90
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return strings.TrimSpace(string(out)), nil
}

func loadAverage() (float64, error) {
	var text string
	switch runtime.GOOS {
	case "darwin": // { 1.90 2.30 2.10 }
		out, err := output("sysctl", "-n", "vm.loadavg")
		if err != nil {
			return 0, err
		}
		text = strings.Trim(out, "{ }")
	case "linux":
		out, err := os.ReadFile("/proc/loadavg")
		if err != nil {
			return 0, err
		}
		text = string(out)
	default:
		return 0, errNoMachine
	}
	first, _, _ := strings.Cut(text, " ")
	return strconv.ParseFloat(first, 64)
}

func onBattery() (bool, error) {
	switch runtime.GOOS {
	case "darwin":
		out, err := output("pmset", "-g", "batt")
		return strings.Contains(out, "'Battery Power'"), err
	case "linux":
		return discharging("/sys/class/power_supply")
	}
	return false, errNoMachine
}

// setAside reports whether macOS gives this process the priority of background
// work. Everything started from an app that is not in use gets it. It then runs
// on the efficiency cores only and is several times slower, which the load does
// not show.
func setAside() (bool, error) {
	if runtime.GOOS != "darwin" {
		return false, nil
	}
	out, err := output("ps", "-o", "pri=", "-p", strconv.Itoa(os.Getpid()))
	if err != nil {
		return false, err
	}
	return isBackground(out)
}

// isBackground reads a priority as ps prints it.
func isBackground(priority string) (bool, error) {
	p, err := strconv.Atoi(priority)
	return err == nil && p <= backgroundPriority, err
}

// discharging reports whether a battery of the computer itself loses charge.
// Linux lists those of a mouse or a headset in the same directory.
func discharging(dir string) (bool, error) {
	supplies, err := filepath.Glob(filepath.Join(dir, "*"))
	for _, s := range supplies {
		is := func(name, value string) bool {
			b, err := os.ReadFile(filepath.Join(s, name))
			return err == nil && strings.TrimSpace(string(b)) == value
		}
		if is("type", "Battery") && is("status", "Discharging") && !is("scope", "Device") {
			return true, nil
		}
	}
	return false, err
}

// isReference reports whether the environment is that of the reference
// machine.
func isReference(t *Tree, e Environment) (bool, error) {
	b, err := t.Read(referenceFile)
	if err != nil {
		return false, err
	}
	var r struct {
		Chip     string `json:"chip"`
		Cores    int    `json:"cores"`
		MemoryGB int    `json:"memory_gb"`
	}
	if err := decode(b, &r, false); err != nil {
		return false, fmt.Errorf("%s: %w", referenceFile, err)
	}
	return r.Chip == e.Chip && r.Cores == e.Cores && r.MemoryGB == e.MemoryGB, nil
}
