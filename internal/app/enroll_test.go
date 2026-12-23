package app

import (
	"bytes"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/core"
	"github.com/gosuda/flats/internal/expose/zrok"
	"github.com/gosuda/flats/internal/store"
)

// waitEnrolled waits until the host's start enrollment has returned, so that a test that changes the zrok record or
// the fake account afterwards does not race it.
func waitEnrolled(t *testing.T, h *Host) {
	t.Helper()
	select {
	case <-h.enrolled:
	case <-time.After(20 * time.Second):
		t.Fatal("the start enrollment did not return")
	}
}

// parked reports whether a goroutine whose stack holds frame waits with reason, as runtime.Stack prints it, for
// example "sync.Mutex.Lock" or "select".
func parked(reason, frame string) bool {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	for _, g := range strings.Split(string(buf), "\n\n") {
		header, _, _ := strings.Cut(g, "\n")
		if strings.Contains(header, "["+reason) && strings.Contains(g, frame) {
			return true
		}
	}
	return false
}

// waitParked waits until parked(reason, frame) holds, or returns false when done receives first.
func waitParked(t *testing.T, reason, frame string, done <-chan error) bool {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !parked(reason, frame) {
		select {
		case err := <-done:
			t.Logf("ended first: %v", err)
			return false
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("no goroutine of %s waits on %s", frame, reason)
		}
		time.Sleep(time.Millisecond)
	}
	return true
}

// waitClosed waits until ch is closed.
func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(20 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// enrollHost is a host as an operator has it: `flats key set zrok` stored a waiting token while the host was
// stopped, and the host started. The fake zrok calls record each connect and refuse "zrok-token-rejected". Every
// describe that the enrollment makes checks that h.pmu is held.
type enrollHost struct {
	h        *Host
	f        *fakeZrok
	dir      string
	mu       sync.Mutex
	host     *Host // the host as the step hook saw it, which may be before Start returned
	tokens   []string
	unlocked []string // the enrollment's describes that ran without h.pmu
}

// fromEnrollment reports whether a function of the enrollment is on the caller's stack.
func (x *enrollHost) fromEnrollment() bool {
	pc := make([]uintptr, 64)
	frames := runtime.CallersFrames(pc[:runtime.Callers(2, pc)])
	for {
		f, more := frames.Next()
		if strings.Contains(f.Function, ".(*Host).enroll") {
			return true
		}
		if !more {
			return false
		}
	}
}

func startEnrolling(t *testing.T, connected bool, waiting string, step func(h *Host, step string), env ...string) *enrollHost {
	t.Helper()
	clearKeyEnv(t)
	for i := 0; i+1 < len(env); i += 2 {
		t.Setenv(env[i], env[i+1])
	}
	ctx := context.Background()
	x := &enrollHost{f: useFakeZrok(t, connected)}
	zrokDescribe = func(string) (zrok.Account, error) {
		if x.fromEnrollment() {
			x.mu.Lock()
			if h := x.host; h != nil && h.pmu.TryLock() {
				h.pmu.Unlock()
				x.unlocked = append(x.unlocked, "describe")
			}
			x.mu.Unlock()
		}
		return zrok.Account{Connected: x.f.connected}, nil
	}
	zrokConnect = func(_ context.Context, _, tok, _ string) error {
		x.mu.Lock()
		x.tokens = append(x.tokens, tok)
		x.mu.Unlock()
		if tok == "zrok-token-rejected" {
			return zrok.ErrRejected
		}
		x.f.connected = true
		return nil
	}
	x.dir = t.TempDir()
	config := initConfig(t, x.dir)
	if waiting != "" {
		var out bytes.Buffer
		if err := KeyCommand(ctx, []string{"set", "zrok", "--config", config}, strings.NewReader(waiting+"\n"), &out); err != nil {
			t.Fatalf("key set zrok: %v\n%s", err, out.String())
		}
	}
	opts := configModeOptions(config)
	opts.testEnrollStep = func(h *Host, s string) {
		x.mu.Lock()
		x.host = h
		x.mu.Unlock()
		if step != nil {
			step(h, s)
		}
	}
	h, err := Start(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	x.h = h
	t.Cleanup(func() { h.Close() })
	return x
}

// row is the zrok record and whether there is one.
func (x *enrollHost) row(t *testing.T) (store.HostKey, bool) {
	t.Helper()
	k, err := x.h.Store.GetHostKey(context.Background(), core.HostKeyZrok)
	if errors.Is(err, store.ErrNotFound) {
		return store.HostKey{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return k, true
}

// keyInfo is the zrok key as the console shows it.
func (x *enrollHost) keyInfo(t *testing.T) KeyInfo {
	t.Helper()
	ks, err := x.h.hostKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range ks {
		if k.ID == core.HostKeyZrok {
			return k
		}
	}
	t.Fatal("no zrok key info")
	return KeyInfo{}
}

// connectedWith lists the tokens that the fake connect received.
func (x *enrollHost) connectedWith() []string {
	x.mu.Lock()
	defer x.mu.Unlock()
	return slices.Clone(x.tokens)
}

// events are the audit events after the key.set of `flats key set zrok`.
func (x *enrollHost) events(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, e := range auditSummary(auditIn(t, x.dir)) {
		if !strings.HasPrefix(e, "key.set zrok command") {
			out = append(out, e)
		}
	}
	return out
}

// holdAt returns a step hook that stops the enrollment once at step, a channel closed when it got there, and a
// release that lets it go on. The caller registers the release as a cleanup after the host started, so that it runs
// before the host's Close, which waits for the enrollment.
func holdAt(step string) (hook func(*Host, string), reached chan struct{}, release func()) {
	reached, resume := make(chan struct{}), make(chan struct{})
	var stop, free sync.Once
	release = func() { free.Do(func() { close(resume) }) }
	hook = func(_ *Host, s string) {
		if s == step {
			stop.Do(func() { close(reached); <-resume })
		}
	}
	return hook, reached, release
}

// annCtx is a console request of the operator ann.
var annCtx = core.WithAuditActor(context.Background(), "ann")

// Every step of the enrollment, from the first read to the last write, runs with h.pmu held, and the writes of
// each path are done before it releases the lock.
func TestZrokEnrollmentHoldsProviderLock(t *testing.T) {
	for _, tc := range []struct {
		name, waiting string
		connected     bool
		env           []string
		done          func(t *testing.T, x *enrollHost) string // what is missing at the step "end"
	}{
		{"clean-up", "zrok-token-waiting", true, nil, func(t *testing.T, x *enrollHost) string {
			if r, has := x.row(t); !has || r.HasValue() {
				return "the waiting value is still stored"
			}
			return ""
		}},
		{"waiting-connect", "zrok-token-waiting", false, nil, func(t *testing.T, x *enrollHost) string {
			if r, has := x.row(t); !has || r.HasValue() || !slices.Equal(x.connectedWith(), []string{"zrok-token-waiting"}) {
				return "the token is not consumed"
			}
			return ""
		}},
		{"refused-waiting", "zrok-token-rejected", false, nil, func(t *testing.T, x *enrollHost) string {
			if r, has := x.row(t); !has || r.LastError == "" {
				return "the refusal is not recorded on the record"
			}
			return ""
		}},
		{"refused-start-input", "", false, []string{"FLATS_ZROK_TOKEN", "zrok-token-rejected"}, func(t *testing.T, x *enrollHost) string {
			if x.h.enrollErr[core.HostKeyZrok] == "" {
				return "the start input's error is not recorded"
			}
			return ""
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var seen, problems []string
			var x *enrollHost
			ready := make(chan struct{})
			x = startEnrolling(t, tc.connected, tc.waiting, func(h *Host, s string) {
				if s == "start" {
					<-ready
					return
				}
				mu.Lock()
				defer mu.Unlock()
				seen = append(seen, s)
				if h.pmu.TryLock() {
					h.pmu.Unlock()
					problems = append(problems, "h.pmu free at "+s)
				}
				select {
				case <-h.enrolled:
					problems = append(problems, "enrolled closed at "+s)
				default:
				}
				if s == "end" {
					if p := tc.done(t, x); p != "" {
						problems = append(problems, p+" at end")
					}
				}
			}, tc.env...)
			close(ready)
			waitEnrolled(t, x.h)
			mu.Lock()
			defer mu.Unlock()
			if len(seen) < 3 || seen[0] != "begin" || seen[len(seen)-1] != "end" {
				t.Errorf("steps %q, want begin first and end last", seen)
			}
			problems = append(problems, x.unlocked...)
			if len(problems) > 0 {
				t.Errorf("steps %q: %q", seen, problems)
			}
		})
	}
}

// captureProcessLog sends the log of the process to a buffer until the test ends, and returns a function that reads
// the buffer. The host logs through the log package, also from the goroutine of the start enrollment, so a test calls
// this before it starts the host. Such a test does not run in parallel.
func captureProcessLog(t *testing.T) func() string {
	t.Helper()
	var logs lockedLog
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	return logs.String
}

// startFailureLogged fails unless the host logged that the zrok account is done ("connected" or "replaced") and that
// zrok did not start, with the error of that start on the same line. It takes the error from a start of its own, which
// also shows that the backend of this host cannot start.
func startFailureLogged(t *testing.T, h *Host, logged, done string) {
	t.Helper()
	z, err := zrok.New(h.zrokOptions)
	if err == nil {
		z.Close()
		t.Fatal("the zrok backend starts on this host, so the test shows nothing about a start that fails")
	}
	prefix := "warning: the zrok account is " + done + ", but zrok did not start: "
	for line := range strings.SplitSeq(logged, "\n") {
		_, reason, found := strings.Cut(line, prefix)
		if !found {
			continue
		}
		if !strings.Contains(reason, err.Error()) {
			t.Errorf("the log gives the reason %q, want the error of the start, %q", reason, err)
		}
		return
	}
	t.Errorf("the log has no line with %q:\n%s", prefix, logged)
}

// A connect or a replace that succeeded at zrok has succeeded, also when the zrok backend then does not start. The
// fake connect creates no environment, so the start that follows it fails. The caller gets no error, nothing records
// one for the token, and the log has the reason. The test reads the process log, so it does not run in parallel.
func TestZrokStartFailureIsNotTheTokensError(t *testing.T) {
	t.Run("console", func(t *testing.T) {
		logged := captureProcessLog(t)
		x := startEnrolling(t, false, "", nil)
		waitEnrolled(t, x.h)
		if err := x.h.ConnectZrok(annCtx, "zrok-token-new"); err != nil {
			t.Fatalf("ConnectZrok: %v, want no error for a connect that succeeded at zrok", err)
		}
		if got := x.connectedWith(); !slices.Equal(got, []string{"zrok-token-new"}) {
			t.Errorf("zrok received %q, want the token of the console", got)
		}
		if r, has := x.row(t); !has || r.Source != core.KeySourceConsole || r.LastError != "" {
			t.Errorf("record: exists %v, source %q, error %q; want one from the console with no error", has, r.Source, r.LastError)
		}
		if k := x.keyInfo(t); !k.Set || k.LastError != "" {
			t.Errorf("key info: set %v, error %q; want a connected account with no error", k.Set, k.LastError)
		}
		startFailureLogged(t, x.h, logged(), "connected")
	})

	t.Run("console replace", func(t *testing.T) {
		logged := captureProcessLog(t)
		x := startEnrolling(t, true, "", nil)
		waitEnrolled(t, x.h)
		if err := x.h.ConnectZrok(annCtx, "zrok-token-new"); err != nil {
			t.Fatalf("ConnectZrok: %v, want no error for a replace that succeeded at zrok", err)
		}
		if r, has := x.row(t); !has || r.Source != core.KeySourceConsole || r.LastError != "" {
			t.Errorf("record: exists %v, source %q, error %q; want one from the console with no error", has, r.Source, r.LastError)
		}
		startFailureLogged(t, x.h, logged(), "replaced")
	})

	t.Run("waiting token", func(t *testing.T) {
		logged := captureProcessLog(t)
		x := startEnrolling(t, false, "zrok-token-waiting", nil)
		waitEnrolled(t, x.h)
		if got := x.connectedWith(); !slices.Equal(got, []string{"zrok-token-waiting"}) {
			t.Fatalf("zrok received %q, want the waiting token", got)
		}
		if r, has := x.row(t); !has || r.HasValue() || r.LastError != "" {
			t.Errorf("record: exists %v, value %v, error %q; want the token consumed and no error", has, r.HasValue(), r.LastError)
		}
		if k := x.keyInfo(t); k.LastError != "" {
			t.Errorf("key info has the error %q, want none", k.LastError)
		}
		startFailureLogged(t, x.h, logged(), "connected")
	})

	t.Run("start input", func(t *testing.T) {
		logged := captureProcessLog(t)
		x := startEnrolling(t, false, "", nil, "FLATS_ZROK_TOKEN", "zrok-token-start")
		waitEnrolled(t, x.h)
		if got := x.connectedWith(); !slices.Equal(got, []string{"zrok-token-start"}) {
			t.Fatalf("zrok received %q, want the token given at start", got)
		}
		x.h.pmu.Lock()
		recorded := x.h.enrollErr[core.HostKeyZrok]
		x.h.pmu.Unlock()
		if recorded != "" {
			t.Errorf("the enrollment recorded the error %q for the start input, want none", recorded)
		}
		if k := x.keyInfo(t); k.LastError != "" {
			t.Errorf("key info has the error %q, want none", k.LastError)
		}
		startFailureLogged(t, x.h, logged(), "connected")
	})
}

// A console action that arrives while the enrollment is at a step waits for the enrollment and then acts on its
// result. The test sees the action wait on h.pmu before it lets the enrollment go on.
func TestZrokConsoleActionDuringEnrollment(t *testing.T) {
	disconnect := func(h *Host) error { return h.DisconnectZrok(annCtx, false) }
	connect := func(h *Host) error { return h.ConnectZrok(annCtx, "zrok-token-new") }
	for _, tc := range []struct {
		name, waiting, hold, frame string
		connected                  bool
		env                        []string
		action                     func(*Host) error
		check                      func(t *testing.T, x *enrollHost)
	}{
		{"replace-during-clean-up", "zrok-token-waiting", "clear-read", "app.(*Host).connectZrok(", true, nil, connect,
			func(t *testing.T, x *enrollHost) {
				if r, has := x.row(t); !has || r.Source != core.KeySourceConsole {
					t.Errorf("record present %v source %q, want the console's", has, r.Source)
				}
				if got, want := x.events(t), []string{`key.delete zrok start {"reason":"connected"}`}; !slices.Equal(got, want) {
					t.Errorf("events %q, want %q", got, want)
				}
			}},
		{"disconnect-during-clean-up", "zrok-token-waiting", "clear-read", "app.(*Host).DisconnectZrok(", true, nil, disconnect,
			func(t *testing.T, x *enrollHost) {
				if _, has := x.row(t); has || x.f.connected {
					t.Errorf("record present %v connected %v, want neither", has, x.f.connected)
				}
			}},
		{"delete-before-connect", "zrok-token-waiting", "connect", "app.(*Host).DisconnectZrok(", false, nil, disconnect,
			func(t *testing.T, x *enrollHost) {
				if _, has := x.row(t); has || x.f.connected {
					t.Errorf("record present %v connected %v, want neither: the disconnect follows the connection", has, x.f.connected)
				}
				if got, want := x.events(t), []string{`key.delete zrok start {"reason":"connected"}`}; !slices.Equal(got, want) {
					t.Errorf("events %q, want the consumption %q", got, want)
				}
			}},
		{"delete-after-read", "zrok-token-waiting", "stored", "app.(*Host).DisconnectZrok(", false, nil, disconnect,
			func(t *testing.T, x *enrollHost) {
				if got, want := x.events(t), []string{`key.delete zrok start {"reason":"connected"}`}; !slices.Equal(got, want) {
					t.Errorf("events %q, want the consumption %q", got, want)
				}
			}},
		{"connect-before-error", "zrok-token-rejected", "set-error", "app.(*Host).connectZrok(", false, nil, connect,
			func(t *testing.T, x *enrollHost) {
				if r, has := x.row(t); !has || r.LastError != "" || r.Source != core.KeySourceConsole {
					t.Errorf("record present %v source %q last_error %q, want the console's without an error", has, r.Source, r.LastError)
				}
			}},
		{"connect-before-start-input-error", "", "start-error", "app.(*Host).connectZrok(", false,
			[]string{"FLATS_ZROK_TOKEN", "zrok-token-rejected"}, connect,
			func(t *testing.T, x *enrollHost) {
				if k := x.keyInfo(t); !k.Set || k.LastError != "" {
					t.Errorf("connected %v last error %q, want a connected account without an error", k.Set, k.LastError)
				}
			}},
		{"disconnect-before-start-input-error", "", "start-error", "app.(*Host).DisconnectZrok(", false,
			[]string{"FLATS_ZROK_TOKEN", "zrok-token-rejected"}, disconnect,
			func(t *testing.T, x *enrollHost) {
				if k := x.keyInfo(t); k.Set || k.LastError != "" {
					t.Errorf("connected %v last error %q, want no account and no error", k.Set, k.LastError)
				}
			}},
		// A console action that fails at zrok changes no connection, so the start input's error stays.
		{"refused-connect-keeps-start-input-error", "", "start-error", "app.(*Host).connectZrok(", false,
			[]string{"FLATS_ZROK_TOKEN", "zrok-token-rejected"},
			func(h *Host) error { return h.ConnectZrok(annCtx, "zrok-token-rejected") },
			func(t *testing.T, x *enrollHost) {
				if k := x.keyInfo(t); k.Set || !strings.Contains(k.LastError, "rejected") {
					t.Errorf("connected %v last error %q, want no account and the start input's error", k.Set, k.LastError)
				}
			}},
		{"refused-disconnect-keeps-start-input-error", "", "start-error", "app.(*Host).DisconnectZrok(", false,
			[]string{"FLATS_ZROK_TOKEN", "zrok-token-rejected"},
			func(h *Host) error {
				zrokDisconnect = func(context.Context, string, bool) error { return zrok.ErrStale }
				return h.DisconnectZrok(annCtx, false)
			},
			func(t *testing.T, x *enrollHost) {
				if k := x.keyInfo(t); k.Set || !strings.Contains(k.LastError, "rejected") {
					t.Errorf("connected %v last error %q, want no account and the start input's error", k.Set, k.LastError)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hook, reached, release := holdAt(tc.hold)
			x := startEnrolling(t, tc.connected, tc.waiting, hook, tc.env...)
			t.Cleanup(release)
			waitClosed(t, reached, "the enrollment at "+tc.hold)
			done := make(chan error, 1)
			go func() { done <- tc.action(x.h) }()
			if !waitParked(t, "sync.Mutex.Lock", tc.frame, done) {
				t.Fatal("the console action ended while the enrollment held its step")
			}
			release()
			select {
			case err := <-done:
				t.Logf("console action: %v", err)
			case <-time.After(20 * time.Second):
				t.Fatal("the console action did not end")
			}
			waitEnrolled(t, x.h)
			tc.check(t, x)
		})
	}
}

// hostKeys reads the error of a start input under h.pmu: a key list asked for while the enrollment is about to record
// that error waits for the enrollment and shows the error.
func TestHostKeysReadsTheEnrollmentErrorUnderTheLock(t *testing.T) {
	hook, reached, release := holdAt("start-error")
	x := startEnrolling(t, false, "", hook, "FLATS_ZROK_TOKEN", "zrok-token-rejected")
	t.Cleanup(release)
	waitClosed(t, reached, "the enrollment at start-error")
	done := make(chan error, 1)
	var zk KeyInfo
	go func() {
		ks, err := x.h.hostKeys(context.Background())
		for _, k := range ks {
			if k.ID == core.HostKeyZrok {
				zk = k
			}
		}
		done <- err
	}()
	if !waitParked(t, "sync.Mutex.Lock", "app.(*Host).hostKeys(", done) {
		t.Fatal("the key list ended while the enrollment held h.pmu")
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the key list did not end")
	}
	waitEnrolled(t, x.h)
	if zk.LastError == "" {
		t.Error("the key list shows no error: it read the start input's error before the enrollment recorded it")
	}
}

// The enrollment reads the account and the waiting token only once it holds h.pmu: a console disconnect that
// holds the lock when the enrollment begins removes the token before the enrollment can read it.
func TestZrokEnrollmentReadsUnderTheLock(t *testing.T) {
	hook, reached, release := holdAt("start")
	x := startEnrolling(t, false, "zrok-token-waiting", hook)
	t.Cleanup(release)
	inside, letGo := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(letGo) }) })
	zrokDisconnect = func(context.Context, string, bool) error {
		close(inside)
		<-letGo
		x.f.connected = false
		return nil
	}
	waitClosed(t, reached, "the start of the enrollment")
	done := make(chan error, 1)
	go func() { done <- x.h.DisconnectZrok(annCtx, false) }()
	waitClosed(t, inside, "the disconnect holding h.pmu")
	release()
	waitParked(t, "sync.Mutex.Lock", "app.(*Host).enrollWaiting(", nil)
	once.Do(func() { close(letGo) })
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	waitEnrolled(t, x.h)
	if got := x.connectedWith(); len(got) != 0 || x.f.connected {
		t.Errorf("connected with %q (account connected %v): the enrollment used a token the disconnect removed", got, x.f.connected)
	}
	if got, want := x.events(t), []string{`key.delete zrok console actor=ann {"reason":"removed"}`}; !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
}

// The enrollment is one critical section in the source. A run cannot see a release and a new acquisition of h.pmu
// between two steps, because sync.Mutex lets the goroutine that releases it take it again before a woken waiter runs.
// So this test reads the package: enrollWaiting only loops over its entries and calls enrollEntry, enrollEntry takes
// h.pmu first and releases it by defer, and no function that the enrollment reaches from there mentions a field named
// pmu, nor does forgetConnection, which runs under the lock of DisconnectZrok. Any mention counts, so an alias such as
// mu := &h.pmu fails too. The walk follows package functions, the methods of Host called through a name that holds
// the Host (the receiver, a Host parameter, or a local variable assigned from one of them; the methods that
// enrollWaiting hands to its entries are among them), and the methods of the package's other types by name. It does
// not follow function values, calls through a field, or a Host that a function gets any other way, such as from a
// struct or a function's result.
func TestZrokEnrollmentIsOneCriticalSection(t *testing.T) {
	fset := token.NewFileSet()
	methods := map[string][]*ast.FuncDecl{} // the methods of Host by name
	others := map[string][]*ast.FuncDecl{}  // the methods of the package's other types by name
	funcs := map[string][]*ast.FuncDecl{}   // the package functions by name
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			switch {
			case !ok || fd.Body == nil:
			case fd.Recv == nil:
				funcs[fd.Name.Name] = append(funcs[fd.Name.Name], fd)
			case receiverType(fd) == "Host":
				methods[fd.Name.Name] = append(methods[fd.Name.Name], fd)
			default:
				others[fd.Name.Name] = append(others[fd.Name.Name], fd)
			}
		}
	}
	method := func(name string) *ast.FuncDecl {
		t.Helper()
		if len(methods[name]) != 1 {
			t.Fatalf("%d methods %s, want 1", len(methods[name]), name)
		}
		return methods[name][0]
	}
	// pmuUses lists every mention of a field named pmu in n: the method called on it, or "pmu" for another use, such
	// as an alias mu := &h.pmu.
	pmuUses := func(n ast.Node) []string {
		var out []string
		called := map[*ast.SelectorExpr]bool{}
		ast.Inspect(n, func(n ast.Node) bool {
			if s, ok := n.(*ast.SelectorExpr); ok {
				if inner, ok := s.X.(*ast.SelectorExpr); ok && inner.Sel.Name == "pmu" {
					out = append(out, s.Sel.Name)
					called[inner] = true
				} else if s.Sel.Name == "pmu" && !called[s] {
					out = append(out, "pmu")
				}
			}
			return true
		})
		return out
	}
	isCall := func(s ast.Stmt, name string) bool {
		var call *ast.CallExpr
		switch s := s.(type) {
		case *ast.ExprStmt:
			call, _ = s.X.(*ast.CallExpr)
		case *ast.DeferStmt:
			call = s.Call
		}
		if call == nil {
			return false
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		if inner, ok := sel.X.(*ast.SelectorExpr); ok {
			return inner.Sel.Name+"."+sel.Sel.Name == name
		}
		return sel.Sel.Name == name
	}

	ew, ee := method("enrollWaiting"), method("enrollEntry")
	if len(ew.Body.List) != 1 {
		t.Errorf("enrollWaiting has %d statements, want only the loop over the entries", len(ew.Body.List))
	} else if r, ok := ew.Body.List[0].(*ast.RangeStmt); !ok || len(r.Body.List) != 1 || !isCall(r.Body.List[0], "enrollEntry") {
		t.Error("the loop of enrollWaiting does more than call enrollEntry")
	}
	body := ee.Body.List
	if len(body) < 2 || !isCall(body[0], "pmu.Lock") || !isCall(body[1], "pmu.Unlock") {
		t.Error("enrollEntry does not begin with h.pmu.Lock() and defer h.pmu.Unlock()")
	} else if _, ok := body[1].(*ast.DeferStmt); !ok {
		t.Error("enrollEntry releases h.pmu without defer")
	}
	if got := pmuUses(ee.Body); !slices.Equal(got, []string{"Lock", "Unlock"}) {
		t.Errorf("enrollEntry touches h.pmu %q, want Lock and the deferred Unlock only", got)
	}

	// Every function that the enrollment reaches from enrollWaiting and enrollEntry, apart from those two.
	reached := map[*ast.FuncDecl]bool{ew: true, ee: true}
	var order []string
	var visit func(fd *ast.FuncDecl)
	visit = func(fd *ast.FuncDecl) {
		hosts := hostNames(fd)
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			var next []*ast.FuncDecl
			switch n := n.(type) {
			case *ast.SelectorExpr:
				if id, ok := n.X.(*ast.Ident); ok && hosts[id.Name] {
					next = methods[n.Sel.Name]
				}
				next = append(slices.Clone(next), others[n.Sel.Name]...)
			case *ast.Ident:
				next = funcs[n.Name]
			}
			for _, fd := range next {
				if !reached[fd] {
					reached[fd] = true
					order = append(order, fd.Name.Name)
					visit(fd)
				}
			}
			return true
		})
	}
	visit(ew)
	visit(ee)
	for _, fd := range methods["forgetConnection"] {
		reached[fd] = true
		order = append(order, fd.Name.Name)
		visit(fd)
	}
	for _, need := range []string{"enrollLocked", "zrokEnrollable", "clearConnected", "connectZrokLocked", "recordConnection", "startZrokLocked"} {
		if !slices.Contains(order, need) {
			t.Errorf("the walk from enrollWaiting did not reach %s; reached %q", need, order)
		}
	}
	t.Logf("the enrollment reaches %q", order)
	for fd := range reached {
		if fd == ee {
			continue
		}
		if got := pmuUses(fd.Body); len(got) > 0 {
			t.Errorf("%s, which runs with h.pmu held, uses h.pmu (%s) at %s", fd.Name.Name, strings.Join(got, ", "), fset.Position(fd.Pos()))
		}
	}
}

// receiverType is the type name of the receiver of fd, without a pointer.
func receiverType(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return ""
	}
	x := fd.Recv.List[0].Type
	if s, ok := x.(*ast.StarExpr); ok {
		x = s.X
	}
	if id, ok := x.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// hostNames are the names in fd that hold the Host: the receiver and the parameters of type Host or *Host, and the
// local variables assigned from one of them (host := h).
func hostNames(fd *ast.FuncDecl) map[string]bool {
	out := map[string]bool{}
	var fields []*ast.Field
	if fd.Recv != nil {
		fields = append(fields, fd.Recv.List...)
	}
	fields = append(fields, fd.Type.Params.List...)
	for _, f := range fields {
		x := f.Type
		if s, ok := x.(*ast.StarExpr); ok {
			x = s.X
		}
		if id, ok := x.(*ast.Ident); ok && id.Name == "Host" {
			for _, n := range f.Names {
				out[n.Name] = true
			}
		}
	}
	isHost := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return ok && out[id.Name]
	}
	for grew := true; grew; {
		grew = false
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			var lhs, rhs []ast.Expr
			switch n := n.(type) {
			case *ast.AssignStmt:
				lhs, rhs = n.Lhs, n.Rhs
			case *ast.ValueSpec:
				for _, id := range n.Names {
					lhs = append(lhs, id)
				}
				rhs = n.Values
			}
			for i, r := range rhs {
				if id, ok := lhs[min(i, len(lhs)-1)].(*ast.Ident); ok && isHost(r) && !out[id.Name] {
					out[id.Name] = true
					grew = true
				}
			}
			return true
		})
	}
	return out
}

// consoleHostWith returns only after the start enrollment ended: a test that changes the zrok record afterwards
// cannot race it.
func TestConsoleHostWaitsForTheStartEnrollment(t *testing.T) {
	clearKeyEnv(t)
	held, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	go func() {
		<-held
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) && !parked("select", "app.waitEnrolled(") {
			select {
			case <-returned:
				deadline = time.Time{}
			case <-time.After(time.Millisecond):
			}
		}
		close(release)
	}()
	h, _ := consoleHostWith(t, t.TempDir(), func(o *Options) {
		o.testEnrollStep = func(_ *Host, s string) {
			if s == "begin" {
				once.Do(func() { close(held); <-release })
			}
		}
	})
	select {
	case <-h.enrolled:
	default:
		close(returned)
		t.Fatal("consoleHostWith returned while the start enrollment was still running")
	}
}
