package core

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/store"
)

// connWriter stands for the response writer of a connection: it takes
// write deadlines and records the one each write was given.
type connWriter struct {
	header   http.Header
	code     int
	deadline time.Time
	writes   []time.Time
	body     bytes.Buffer
}

func (w *connWriter) Header() http.Header { return w.header }

func (w *connWriter) WriteHeader(code int) {
	if w.code == 0 {
		w.code = code
	}
}

func (w *connWriter) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	w.writes = append(w.writes, w.deadline)
	return w.body.Write(p)
}

func (w *connWriter) SetWriteDeadline(t time.Time) error {
	w.deadline = t
	return nil
}

// TestSheetCSVDeadlineThroughHostWriters downloads a tab of a Public sheet
// through the flat's Public route, whose usage writer wraps the
// connection's writer. The write deadlines of the sheet's download, which
// carry its pace (technical design, section 13), reach the connection's
// writer through it. The writer of Private links unwraps the same way.
func TestSheetCSVDeadlineThroughHostWriters(t *testing.T) {
	s, _ := newTestService(t)
	newSheet(t, s, "budget")
	writeSheet(t, s, "budget", "op-1", sheetBudgetRows)
	f, err := s.st.GetFlat(t.Context(), "budget")
	if err != nil {
		t.Fatal(err)
	}
	f.Visibility, f.PublicAccess = store.Public, store.AccessView
	if err := s.st.UpdateFlat(t.Context(), f); err != nil {
		t.Fatal(err)
	}
	usage := s.state("budget").usage
	counted := usage.responseBytes.Load()
	w := &connWriter{header: http.Header{}}
	before := time.Now()
	s.siteHandler("budget", true).ServeHTTP(w, httptest.NewRequest("GET", "http://budget.test/_sheet/csv?tab=1", nil))
	after := time.Now()
	if w.code != http.StatusOK || !strings.HasPrefix(w.body.String(), "\xEF\xBB\xBFItem,Amount\r\n") {
		t.Fatalf("the Public download answered %d %q", w.code, w.body.String())
	}
	if got := usage.responseBytes.Load() - counted; got != uint64(w.body.Len()) {
		t.Fatalf("the usage writer counted %d bytes of %d", got, w.body.Len())
	}
	if len(w.writes) == 0 {
		t.Fatal("the download wrote nothing")
	}
	for i, d := range w.writes {
		if d.Before(before) || d.After(after.Add(15*time.Second)) {
			t.Fatalf("write %d had the deadline %v; the download ran from %v to %v", i, d, before, after)
		}
	}

	w = &connWriter{header: http.Header{}}
	at := before.Add(time.Minute)
	if err := http.NewResponseController(&privateLinkWriter{ResponseWriter: w}).SetWriteDeadline(at); err != nil || !w.deadline.Equal(at) {
		t.Fatalf("a deadline through the Private link writer: %v, the connection has %v", err, w.deadline)
	}
}
