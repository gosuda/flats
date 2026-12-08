package zrok

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// stalledController serves a fake zrok controller. It leaves one request
// without an answer until the test ends: the first that arrives as the held
// "METHOD path". Every other request goes to inner.
type stalledController struct {
	inner   http.Handler
	release chan struct{}
	holding chan struct{} // receives when the held request has arrived

	mu      sync.Mutex
	request string // the request to hold, as "METHOD path"; "" holds none
	midBody bool   // the held request first gets a status, headers and a part of a body
	held    bool   // the request arrived and is held
}

func (s *stalledController) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	hold := !s.held && s.request == r.Method+" "+r.URL.Path
	midBody := s.midBody
	if hold {
		s.held = true
	}
	s.mu.Unlock()
	if !hold {
		s.inner.ServeHTTP(w, r)
		return
	}
	if midBody {
		w.Header().Set("Content-Type", "application/zrok.v1+json")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, `{"shareToken":`)
		w.(http.Flusher).Flush()
	}
	s.holding <- struct{}{}
	select {
	case <-s.release:
	case <-r.Context().Done():
	}
}

// hold names the request that gets no answer. With midBody the controller
// answers it with a status, the headers and a part of the body, and withholds
// the rest.
func (s *stalledController) hold(request string, midBody bool) {
	s.mu.Lock()
	s.request, s.midBody = request, midBody
	s.mu.Unlock()
}

// state returns the request to hold, whether it gets a part of an answer,
// and whether it arrived.
func (s *stalledController) state() (request string, midBody, held bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.request, s.midBody, s.held
}

// newStalledController starts the controller in front of inner and returns it
// with its URL.
func newStalledController(t *testing.T, inner http.Handler) (*stalledController, string) {
	t.Helper()
	s := &stalledController{inner: inner, release: make(chan struct{}), holding: make(chan struct{}, 1)}
	srv := httptest.NewServer(s)
	t.Cleanup(func() { close(s.release); srv.Close() })
	return s, srv.URL
}

// newStalledAccount starts an account controller behind a stalled controller,
// points the zrok environment at it, and returns it with the directory of an
// environment that is not connected yet.
func newStalledAccount(t *testing.T) (*stalledController, string) {
	t.Helper()
	inner := &accountController{accounts: map[string]string{"good-token": "a", "other-account": "b"}, envs: map[string]string{}}
	s, endpoint := newStalledController(t, inner)
	t.Setenv("ZROK2_API_ENDPOINT", endpoint)
	return s, filepath.Join(t.TempDir(), "zrok-environment")
}

// patience is how long a subtest waits for a call that must end by itself: an
// eighth of the time the test binary has left. A missing bound then fails
// each subtest by name before the binary's deadline. Under the default
// deadline of ten minutes a subtest gets up to 75 seconds.
func patience(t *testing.T) time.Duration {
	t.Helper()
	d, ok := t.Deadline()
	if !ok {
		return time.Minute
	}
	return time.Until(d) / 8
}

// atBound runs call with the request bound lowered to d. The bound is read
// when a controller client is built, so call must build its own. Set-up calls
// that must succeed run outside atBound, under the bound of production.
func atBound(d time.Duration, call func() error) error {
	old := requestTimeout
	requestTimeout = d
	defer func() { requestTimeout = old }()
	return call()
}

// endsAtTheBound fails unless requestTimeout ends a call whose request the
// controller holds. attempt starts a new controller, names the request it
// holds, and runs the call with the bound lowered to bound. The context of
// the call lasts for the subtest's patience, so nothing but the bound ends
// the call sooner.
//
// On a loaded machine a call can end at the bound sooner than the test means:
// before it sends the held request, because a request that the controller
// answers took longer than the bound, or, for a request that gets a part of
// an answer, before the headers of that answer arrived. Such an attempt shows
// nothing about what the subtest names, so the next attempt doubles the bound.
func endsAtTheBound(t *testing.T, attempt func(ctx context.Context, bound time.Duration) (*stalledController, error)) {
	t.Helper()
	wait := patience(t)
	ctx, cancel := context.WithTimeout(t.Context(), wait)
	defer cancel()
	for bound := 100 * time.Millisecond; ; bound *= 2 {
		s, err := attempt(ctx, bound)
		request, midBody, held := s.state()
		if ctx.Err() != nil {
			t.Fatalf("no bound ended the call in %v (last bound %v; %s held: %v): %v", wait, bound, request, held, err)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("error = %v, want one that wraps context.DeadlineExceeded (bound %v; %s held: %v)", err, bound, request, held)
		}
		if !held {
			t.Logf("the bound of %v ended the call before it sent %s: %v", bound, request, err)
			continue
		}
		if midBody && endedInDo(err) {
			t.Logf("the bound of %v ended the call before the headers of %s arrived: %v", bound, request, err)
			continue
		}
		return
	}
}

// endedInDo reports whether http.Client.Do returned err. Do returns every
// error as a *url.Error, and it returns none once the headers of the answer
// have arrived. An error of the bound that is not a *url.Error therefore ended
// the call while it read the body.
func endedInDo(err error) bool {
	var sent *url.Error
	return errors.As(err, &sent)
}

// TestRequestsEndAtTheRequestBound runs each kind of request against a
// controller that accepts it and never answers it in full. No context of the
// test ends the call in time, so only requestTimeout can. The test is serial:
// it changes requestTimeout.
func TestRequestsEndAtTheRequestBound(t *testing.T) {
	if requestTimeout <= 0 {
		t.Fatalf("requestTimeout = %v: an http.Client with no positive Timeout has no bound", requestTimeout)
	}
	t.Run("a caller's context still ends a request sooner", func(t *testing.T) {
		s, endpoint := newStalledController(t, &controller{})
		s.hold("POST /api/v2/share/name", false)
		b := &sdkBackend{root: fakeRoot{endpoint: endpoint}}
		wait, stop := context.WithTimeout(t.Context(), patience(t))
		defer stop()
		ctx, cancel := context.WithCancel(wait)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- b.CreateName(ctx, "public", "blog") }()
		select {
		case <-s.holding:
		case err := <-done:
			t.Fatalf("the call ended before the controller held its request: %v", err)
		case <-wait.Done():
			t.Fatal("the request did not reach the controller")
		}
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("error = %v, want one that wraps context.Canceled", err)
			}
		case <-wait.Done():
			t.Fatal("the cancelled context did not end the request")
		}
	})

	for _, site := range []struct {
		name    string
		request string
		midBody bool
		call    func(ctx context.Context, b *sdkBackend) error
	}{
		{"version check", "POST /api/v2/clientVersionCheck", false, func(ctx context.Context, b *sdkBackend) error {
			return b.Unshare(ctx, "x")
		}},
		{"create name", "POST /api/v2/share/name", false, func(ctx context.Context, b *sdkBackend) error {
			return b.CreateName(ctx, "public", "blog")
		}},
		{"lookup name", "GET /api/v2/share/names/public", false, func(ctx context.Context, b *sdkBackend) error {
			_, _, err := b.LookupName(ctx, "public", "blog")
			return err
		}},
		{"release name", "DELETE /api/v2/share/name", false, func(ctx context.Context, b *sdkBackend) error {
			return b.ReleaseName(ctx, "public", "blog")
		}},
		{"share", "POST /api/v2/share", false, func(ctx context.Context, b *sdkBackend) error {
			_, _, err := b.Share(ctx, "public", "blog", shareTarget("host-a", "blog"))
			return err
		}},
		{"unshare", "DELETE /api/v2/unshare", false, func(ctx context.Context, b *sdkBackend) error {
			return b.Unshare(ctx, "mine")
		}},
		{"unshare detail", "GET /api/v2/detail/share/gone", false, func(ctx context.Context, b *sdkBackend) error {
			return b.Unshare(ctx, "gone")
		}},
		{"share owned", "GET /api/v2/detail/share/mine", false, func(ctx context.Context, b *sdkBackend) error {
			_, err := b.ShareOwned(ctx, "mine", shareTarget("host-a", "blog"))
			return err
		}},
		{"share owned, the answer stops in its body", "GET /api/v2/detail/share/mine", true, func(ctx context.Context, b *sdkBackend) error {
			_, err := b.ShareOwned(ctx, "mine", shareTarget("host-a", "blog"))
			return err
		}},
	} {
		t.Run(site.name, func(t *testing.T) {
			endsAtTheBound(t, func(ctx context.Context, bound time.Duration) (*stalledController, error) {
				s, endpoint := newStalledController(t, &controller{})
				s.hold(site.request, site.midBody)
				b := &sdkBackend{root: fakeRoot{endpoint: endpoint}}
				return s, atBound(bound, func() error { return site.call(ctx, b) })
			})
		})
	}

	t.Run("connect", func(t *testing.T) {
		var dir string
		endsAtTheBound(t, func(ctx context.Context, bound time.Duration) (*stalledController, error) {
			var s *stalledController
			s, dir = newStalledAccount(t)
			s.hold("POST /api/v2/enable", false)
			return s, atBound(bound, func() error { return Connect(ctx, dir, "good-token", "flats@test") })
		})
		if ok, err := Connected(dir); ok || err != nil {
			t.Fatalf("after a connect that got no answer: %v %v", ok, err)
		}
	})

	t.Run("disconnect", func(t *testing.T) {
		var dir string
		endsAtTheBound(t, func(ctx context.Context, bound time.Duration) (*stalledController, error) {
			var s *stalledController
			s, dir = newStalledAccount(t)
			if err := Connect(ctx, dir, "good-token", "flats@test"); err != nil {
				t.Fatal(err)
			}
			s.hold("POST /api/v2/disable", false)
			return s, atBound(bound, func() error { return Disconnect(ctx, dir, false) })
		})
		if ok, err := Connected(dir); !ok || err != nil {
			t.Fatalf("after a disconnect that got no answer: %v %v", ok, err)
		}
	})

	t.Run("replace", func(t *testing.T) {
		var dir string
		var before Account
		endsAtTheBound(t, func(ctx context.Context, bound time.Duration) (*stalledController, error) {
			var s *stalledController
			s, dir = newStalledAccount(t)
			if err := Connect(ctx, dir, "good-token", "flats@test"); err != nil {
				t.Fatal(err)
			}
			var err error
			if before, err = Describe(dir); err != nil || !before.Connected {
				t.Fatalf("before the replace: %+v %v", before, err)
			}
			s.hold("POST /api/v2/disable", false)
			return s, atBound(bound, func() error { return Replace(ctx, dir, "other-account", "flats@test") })
		})
		if after, err := Describe(dir); err != nil || after != before {
			t.Fatalf("after a replace that got no answer: %+v %v, want %+v", after, err, before)
		}
	})
}
