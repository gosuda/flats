package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gosuda/flats/internal/api"
	"github.com/gosuda/flats/internal/bundle"
	"github.com/gosuda/flats/internal/core"
	"github.com/gosuda/flats/internal/expose/local"
	"github.com/gosuda/flats/internal/expose/provider"
	"github.com/gosuda/flats/internal/mcpx"
	"github.com/gosuda/flats/internal/runtime"
	"github.com/gosuda/flats/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The real manager re-executes this test binary as a disposable worker.
func TestMain(m *testing.M) {
	if os.Getenv("FLATS_CONTENT_TEST_WORKER") == "1" {
		if dir := os.Getenv(spareHoldEnv); dir != "" {
			holdPreStartedWorker(dir)
		}
		if err := runtime.WorkerMain(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	isolateKeyInputs()
	os.Exit(m.Run())
}

// spareHoldEnv names a directory in which pre-started workers wait before
// they prepare; see holdPreStartedWorker.
const spareHoldEnv = "FLATS_CONTENT_TEST_SPARE_HOLD"

// holdPreStartedWorker holds a pre-started worker (its first line is the
// prewarm message) after it created dir/<pid>, until dir/release exists, its
// marker is gone or its parent exited. Other workers are not held. The worker
// then reads its stdin unchanged.
func holdPreStartedWorker(dir string) {
	in := bufio.NewReader(os.Stdin)
	line, err := in.ReadBytes('\n')
	r, w, perr := os.Pipe()
	if perr != nil {
		fmt.Fprintln(os.Stderr, perr)
		os.Exit(1)
	}
	os.Stdin = r
	go func() {
		w.Write(line)
		io.Copy(w, in)
		w.Close()
	}()
	if err != nil || !bytes.HasPrefix(line, []byte(`{"prewarm":`)) {
		return
	}
	marker := filepath.Join(dir, strconv.Itoa(os.Getpid()))
	if os.WriteFile(marker, nil, 0o600) != nil {
		return
	}
	parent := os.Getppid()
	for os.Getppid() == parent {
		if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
			return
		}
		if _, err := os.Stat(marker); err != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

const documentTestApp = `import content from "./content.js";
export default { async fetch(request, env) {
 const u=new URL(request.url);
 const access=request.headers.get("x-flats-access");
 if (u.pathname==="/_docs/healthz") return new Response(access==="private" ? "ok" : "untrusted health", {status: access==="private" ? 200 : 500});
 if (u.pathname.startsWith("/_docs/host/revisions/")) {
  if (access!=="private" || request.headers.get("x-flats-host-op")!=="revisions") return new Response("untrusted", {status:403});
  const op=u.pathname.slice("/_docs/host/revisions/".length);
  if (op==="sync") return Response.json({store:"test",ready:0,quiescent:true});
  if (op==="outbox") return Response.json({store:"test",entries:[],more:false});
  if (["budget/revoke","budget","ack","checkpoint"].includes(op)) return Response.json({ok:true});
  return new Response("unknown host operation", {status:404});
 }
 if (u.pathname==="/edit") {env.FILES.put("live", "# People's live edits\n한글 😀");return new Response("edited");}
 if (u.pathname==="/_docs/api/document") {
  if (access!=="private") return new Response("untrusted", {status:403});
  const doc=content.documents.find(d=>d.path===(u.searchParams.get("doc") || content.entry));
  if (!doc) return new Response("missing",{status:404});
  return Response.json({format:1,doc:doc.path,markdown:env.FILES.get("live") || doc.text,epoch:"test",seq:1,source:"live"});
 }
 return new Response("worker:"+access+":"+content.documents[0].text);
}};`

// docsRuntimeFixture is a core service with the real worker runtime on a
// temporary data directory.
type docsRuntimeFixture struct {
	svc *core.Service
	// cleanup closes everything in reverse order of creation. It is
	// idempotent and registered with t.Cleanup after t.TempDir, so it runs
	// before the directory is removed.
	cleanup func()
}

func newDocsRuntimeFixture(t *testing.T, env ...string) *docsRuntimeFixture {
	t.Helper()
	dir := t.TempDir()
	var closers []func()
	var once sync.Once
	f := &docsRuntimeFixture{cleanup: func() {
		once.Do(func() {
			for i := len(closers) - 1; i >= 0; i-- {
				closers[i]()
			}
		})
	}}
	t.Cleanup(f.cleanup)
	st, err := store.Open(filepath.Join(dir, "flats.db"))
	if err != nil {
		t.Fatal(err)
	}
	closers = append(closers, func() { st.Close() })
	net, err := local.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closers = append(closers, func() { net.Close() })
	manager, err := provider.New(dir, provider.Options{Local: net})
	if err != nil {
		t.Fatal(err)
	}
	closers = append(closers, func() { manager.Close() })
	workerEnv := append(append([]string{"FLATS_CONTENT_TEST_WORKER=1"}, testImageEnv()...), env...)
	rt := &runtime.Manager{DataDir: dir, Env: workerEnv, Logf: t.Logf}
	// Closed after the service: stopping the last instance only asks the
	// pre-started worker to exit, and Close waits until it did.
	closers = append(closers, rt.Close)
	app := core.DocsApp{FS: fstest.MapFS{"server.js": &fstest.MapFile{Data: []byte(documentTestApp)}}, Hash: strings.Repeat("b", 64), Entry: "server.js", ContentModule: "content.js"}
	svc, err := core.New(context.Background(), core.Config{DataDir: dir, Store: st, Private: net, Lifecycle: manager, Runtime: rt, DocsApp: app, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	closers = append(closers, func() { svc.Close() })
	f.svc = svc
	return f
}

func TestDocsRealRuntimeEndToEnd(t *testing.T) {
	ctx := context.Background()
	svc := newDocsRuntimeFixture(t).svc
	files := []bundle.File{{Path: "flats.json", Data: []byte(`{"type":"docs"}`)}, {Path: "index.md", Data: []byte("# Initial\n한글 😀")}, {Path: "image.txt", Data: []byte("host asset")}}
	saved, err := svc.SaveVersion(ctx, "documents", files, core.SaveMeta{}, core.ViaMCP)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Number != 0 || saved.Kind != "server" {
		t.Fatalf("save: %+v", saved)
	}
	running, err := svc.GetDocument(ctx, "documents", "")
	if err != nil || running.Source != "live" || running.Markdown != "# Initial\n한글 😀" {
		t.Fatalf("saved document is not running: %+v %v", running, err)
	}
	fetchRoute := func(base, path, forged string) (int, string, http.Header) {
		t.Helper()
		r, _ := http.NewRequest("GET", base+path, nil)
		r.Header.Set("X-Flats-Access", forged)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}
	if _, err := svc.OpenPreview(ctx, "documents", 0); !errors.Is(err, core.ErrDocsUnversioned) {
		t.Fatalf("document preview: %v", err)
	}
	if as, _ := svc.ListApprovals(ctx, "pending"); len(as) != 0 {
		t.Fatalf("document save requested approval: %+v", as)
	}
	flat, err := svc.GetFlat(ctx, "documents")
	if err != nil || flat.Type != "docs" || flat.LiveVersion != 1 || flat.Visibility.Public() {
		t.Fatalf("flat: %+v %v", flat, err)
	}
	for _, forged := range []string{"public", "private"} {
		if code, body, _ := fetchRoute(flat.PrivateURL, "/", forged); code != 200 || !strings.Contains(body, "worker:private:# Initial") {
			t.Fatalf("live %d %s", code, body)
		}
	}
	if code, body, headers := fetchRoute(flat.PrivateURL, "/image.txt", "public"); code != 200 || body != "host asset" || headers.Get("ETag") == "" {
		t.Fatalf("asset %d %q %v", code, body, headers)
	}
	if code, body, _ := fetchRoute(flat.PrivateURL, "/edit", "public"); code != 200 || body != "edited" {
		t.Fatalf("edit %d %s", code, body)
	}
	live, err := svc.GetDocument(ctx, "documents", "")
	if err != nil || live.Source != "live" || live.Markdown != "# People's live edits\n한글 😀" {
		t.Fatalf("live: %+v %v", live, err)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcpx.Handler(svc, mcpx.Options{Version: "test"}))
	mux.Handle("/", (&api.Server{Svc: svc}).Handler())
	management := httptest.NewServer(mux)
	defer management.Close()
	for _, prefix := range []string{"/api", "/console/api"} {
		r, _ := http.NewRequest("GET", management.URL+prefix+"/flats/documents/document?doc=index.md", nil)
		r.Header.Set("X-Flats-Console", "1")
		r.Header.Set("X-Flats-Access", "public")
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		var out core.Document
		err = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 || out.Markdown != live.Markdown || out.Source != "live" {
			t.Fatalf("API %s: %+v %v", prefix, out, err)
		}
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "docs-e2e", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: management.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "get_document", Arguments: map[string]any{"slug": "documents"}})
	if err != nil || result.IsError {
		t.Fatalf("MCP read %+v %v", result, err)
	}
	b, _ := json.Marshal(result.StructuredContent)
	var out core.Document
	_ = json.Unmarshal(b, &out)
	if out.Markdown != live.Markdown || out.Source != "live" {
		t.Fatalf("MCP document %s", b)
	}
	if _, err := svc.GetDocument(ctx, "documents", "missing.md"); !errors.Is(err, core.ErrDocumentNotFound) {
		t.Fatal(err)
	}
	// Saving again runs the new text at once; the document keeps its data.
	files[1].Data = []byte("# Saved again")
	if _, err := svc.SaveVersion(ctx, "documents", files, core.SaveMeta{}, core.ViaAPI); err != nil {
		t.Fatal(err)
	}
	if code, body, _ := fetchRoute(flat.PrivateURL, "/", "public"); code != 200 || !strings.Contains(body, "worker:private:# Saved again") {
		t.Fatalf("saved text is not running %d %s", code, body)
	}
	live, err = svc.GetDocument(ctx, "documents", "")
	if err != nil || live.Markdown != "# People's live edits\n한글 😀" {
		t.Fatalf("save lost the document data: %+v %v", live, err)
	}
	if as, _ := svc.ListApprovals(ctx, "pending"); len(as) != 0 {
		t.Fatalf("document save requested approval: %+v", as)
	}
}

// testImageEnv forwards the suite's document image switches
// (FLATS_NO_IMAGES, FLATS_FORCE_IMAGES) to the test Manager's workers, whose
// environment is otherwise only the dispatch variable.
func testImageEnv() []string {
	var env []string
	for _, k := range []string{"FLATS_NO_IMAGES", "FLATS_FORCE_IMAGES"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}
