package notebook

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/wsconn"
)

func liveDial(t *testing.T, in *Instance, access string, epoch context.Context) (*wsconn.Conn, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Flats-Access", access)
		r.Header.Set("Origin", "http://"+r.Host)
		if epoch != nil {
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			stop := context.AfterFunc(epoch, cancel)
			defer stop()
			r = r.WithContext(ctx)
		}
		in.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	ws, err := liveConnect(t.Context(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close(1000, ""); <-ws.Done() })
	return ws, server
}
func liveConnect(ctx context.Context, base string) (*wsconn.Conn, error) {
	host := strings.TrimPrefix(base, "http://")
	return wsconn.Dial(ctx, func(ctx context.Context) (net.Conn, error) { return new(net.Dialer).DialContext(ctx, "tcp", host) }, host, "/_notebook/ws")
}

func liveSend(t *testing.T, ws *wsconn.Conn, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteFrame(wsconn.OpText, raw); err != nil {
		t.Fatal(err)
	}
}

// liveReceive reads the next frame from ws, waiting until livePatience.
func liveReceive(t *testing.T, ws *wsconn.Conn) map[string]json.RawMessage {
	t.Helper()
	return liveFrame(t, ws, "frame")
}

// liveFrame is liveReceive with a name for the frame the caller waits for,
// which the failure of a wait that ends without one gives.
func liveFrame(t *testing.T, ws *wsconn.Conn, what string) map[string]json.RawMessage {
	t.Helper()
	raw, err := liveRead(t, ws, "no "+what)
	if err != nil {
		t.Fatalf("the connection ended with no %s: %v", what, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

// liveRead reads the next message from ws, waiting until livePatience. A
// wait that runs out fails the test with what. A read that ends sooner
// returns its error, which is how a test sees the server end the connection.
func liveRead(t *testing.T, ws *wsconn.Conn, what string) (string, error) {
	t.Helper()
	end := livePatience(t)
	if err := ws.NetConn().SetReadDeadline(end); err != nil {
		return "", err
	}
	raw, err := ws.ReadMessage(liveServerFrame)
	if err != nil && !time.Now().Before(end) {
		ranOut(t, what+" ("+err.Error()+")")
	}
	return raw, err
}
func liveType(fields map[string]json.RawMessage) string {
	var kind string
	_ = json.Unmarshal(fields["type"], &kind)
	return kind
}
func liveUntil(t *testing.T, ws *wsconn.Conn, kind string) map[string]json.RawMessage {
	t.Helper()
	for i := 0; i < 50; i++ {
		f := liveFrame(t, ws, kind+" frame")
		if liveType(f) == kind {
			return f
		}
		if liveType(f) == "fatal" || liveType(f) == "reject" {
			t.Fatalf("unexpected frame: %s", mustLiveEnvelope("frame", f))
		}
	}
	t.Fatal("frame not received")
	return nil
}
func liveHelloSend(t *testing.T, ws *wsconn.Conn, session string, page ID) {
	t.Helper()
	hello := map[string]any{"type": "hello", "version": 1, "pending": map[string]any{"count": 0}}
	if session != "" {
		hello["session"] = session
	}
	if page != "" {
		hello["page"] = page
	}
	liveSend(t, ws, hello)
}

func TestLiveSavedAfterCommitAndReconnect(t *testing.T) {
	f := newWriterFixture(t)
	ws, server := liveDial(t, f.in, "private", nil)
	liveHelloSend(t, ws, f.session.Token, f.page.ID)
	liveUntil(t, ws, "welcome")
	liveUntil(t, ws, "snapshot")
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.in.hook = func(stage string, _ *sql.Tx) {
		if stage == "commit" {
			once.Do(func() { close(entered); <-release })
		}
	}
	action := writerAction(f.page, "Saved over socket")
	raw, err := EncodeAction(action)
	if err != nil {
		t.Fatal(err)
	}
	var frame map[string]any
	_ = json.Unmarshal(raw, &frame)
	frame["type"] = "action"
	liveSend(t, ws, frame)
	<-entered
	if got := writerCount(t, f.in, "receipts"); got != 0 {
		t.Fatalf("receipt visible before commit: %d", got)
	}
	close(release)
	var sawDelta bool
	var ack map[string]json.RawMessage
	for {
		v := liveReceive(t, ws)
		if liveType(v) == "delta" {
			sawDelta = true
		}
		if liveType(v) == "ack" {
			ack = v
			break
		}
	}
	if !sawDelta {
		t.Fatal("ack preceded canonical delta")
	}
	ws.Close(1000, "")
	<-ws.Done()
	ws2, err := liveConnect(t.Context(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer ws2.Close(1000, "")
	liveHelloSend(t, ws2, f.session.Token, f.page.ID)
	liveUntil(t, ws2, "welcome")
	liveUntil(t, ws2, "snapshot")
	liveSend(t, ws2, frame)
	replay := liveUntil(t, ws2, "ack")
	if string(ack["seq"]) != string(replay["seq"]) || string(ack["summary"]) != string(replay["summary"]) {
		t.Fatalf("different replay: %s / %s", ack, replay)
	}
	if got := writerCount(t, f.in, "receipts"); got != 1 {
		t.Fatalf("replayed action executed again: %d", got)
	}
}

func TestLiveConsecutiveTwoConnections(t *testing.T) {
	f := newWriterFixture(t)
	one, _ := liveDial(t, f.in, "private", nil)
	two, _ := liveDial(t, f.in, "private", nil)
	for _, ws := range []*wsconn.Conn{one, two} {
		liveHelloSend(t, ws, f.session.Token, f.page.ID)
		liveUntil(t, ws, "welcome")
		liveUntil(t, ws, "snapshot")
	}
	for n := 1; n <= 3; n++ {
		a := writerAction(f.page, fmt.Sprint(n))
		a.N = Sequence(n)
		a.ActionID = fmt.Sprint(n)
		if _, err := f.in.SubmitAction(t.Context(), f.session.Token, uint64(n), a); err != nil {
			t.Fatal(err)
		}
	}
	for _, ws := range []*wsconn.Conn{one, two} {
		for seq := Sequence(2); seq <= 4; seq++ {
			v := liveUntil(t, ws, "delta")
			var got Sequence
			_ = json.Unmarshal(v["seq"], &got)
			if got != seq {
				t.Fatalf("seq=%v want %v", got, seq)
			}
		}
	}
}

func TestLivePublicProjectionAndRefusals(t *testing.T) {
	f := newWriterFixture(t)
	ws, _ := liveDial(t, f.in, "public", nil)
	liveHelloSend(t, ws, "", f.page.ID)
	welcome := liveUntil(t, ws, "welcome")
	if _, ok := welcome["session"]; ok {
		t.Fatal("public session")
	}
	snapshot := liveUntil(t, ws, "snapshot")
	var fragment string
	_ = json.Unmarshal(snapshot["data"], &fragment)
	if strings.Contains(fragment, `"inc"`) || strings.Contains(fragment, `"ver"`) {
		t.Fatalf("private stamps: %s", fragment)
	}
	if _, err := f.in.SubmitAction(t.Context(), f.session.Token, 1, writerAction(f.page, "Public live")); err != nil {
		t.Fatal(err)
	}
	delta := liveUntil(t, ws, "delta")
	raw, _ := json.Marshal(delta)
	if !publicDeltaClean(raw) {
		t.Fatalf("private metadata: %s", raw)
	}
	for _, kind := range []string{"action", "presence", "hello"} {
		publicWS, _ := liveDial(t, f.in, "public", nil)
		liveHelloSend(t, publicWS, "", f.page.ID)
		liveUntil(t, publicWS, "welcome")
		frame := map[string]any{"type": kind}
		expected, code := "fatal", `"protocol"`
		if kind == "action" {
			frame["n"] = "1"
			expected, code = "reject", `"forbidden"`
		}
		liveSend(t, publicWS, frame)
		refusal := liveUntil(t, publicWS, expected)
		if string(refusal["code"]) != code {
			t.Fatalf("public %s accepted: %s", kind, refusal)
		}
	}
	if got := writerCount(t, f.in, "receipts"); got != 1 {
		t.Fatalf("public mutation: %d", got)
	}
}

func TestLiveRouteCancellationDeletesSpills(t *testing.T) {
	f := newWriterFixture(t)
	epoch, cancel := context.WithCancel(t.Context())
	ws, _ := liveDial(t, f.in, "public", epoch)
	liveHelloSend(t, ws, "", f.page.ID)
	liveUntil(t, ws, "welcome")
	s, err := f.in.spills.Capture(t.Context(), f.in.ReadTx, Scope{Tree: true, Public: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.in.live.mu.Lock()
	f.in.live.resumes[s.Cursor()] = liveResume{spill: s, public: true}
	f.in.live.mu.Unlock()
	cancel()
	deadline := livePatience(t)
	for time.Now().Before(deadline) {
		if _, ok := f.in.spills.Lookup(s.Cursor()); !ok {
			if _, err := os.Stat(s.dir); !os.IsNotExist(err) {
				t.Fatalf("spill remains: %v", err)
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	ranOut(t, "route cancellation retained spill")
}

func publicDeltaClean(data []byte) bool {
	var value any
	if json.Unmarshal(data, &value) != nil {
		return false
	}
	return publicValueClean(value)
}
func publicValueClean(value any) bool {
	switch v := value.(type) {
	case map[string]any:
		for k, child := range v {
			switch k {
			case "inc", "ver", "v", "from", "overwrote", "store", "session", "session_id", "editors", "reset":
				return false
			}
			if !publicValueClean(child) {
				return false
			}
		}
	case []any:
		for _, child := range v {
			if !publicValueClean(child) {
				return false
			}
		}
	}
	return true
}

func TestLiveMultipartBoundsAndAssembly(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"changes": strings.Repeat("\\\n한", 300000)})
	var parts []string
	err := liveParts(raw, "delta_part", 3, 2, func(frame []byte) error {
		if len(frame) > liveServerFrame {
			t.Fatalf("frame %d", len(frame))
		}
		var f struct {
			Data string `json:"data"`
		}
		if err := json.Unmarshal(frame, &f); err != nil {
			return err
		}
		parts = append(parts, f.Data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(parts, "") != string(raw) {
		t.Fatal("multipart changed payload")
	}
	var a liveAssembly
	defer a.reset()
	action := `{"type":"action","n":"1","action_id":"x","ops":[]}`
	for i, part := range []string{action[:20], action[20:]} {
		b, _ := json.Marshal(map[string]any{"type": "action_part", "n": "1", "part": i, "parts": 2, "data": part})
		got, err := a.add(b, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if i == 1 && string(got) != action {
			t.Fatalf("assembled %s", got)
		}
	}
	if liveAssemblyBytes.Load() != 0 {
		t.Fatal("assembly budget leak")
	}
}

func TestLivePresenceNoopAndShutdown(t *testing.T) {
	f := newWriterFixture(t)
	one, _ := liveDial(t, f.in, "private", nil)
	two, _ := liveDial(t, f.in, "private", nil)
	for _, ws := range []*wsconn.Conn{one, two} {
		liveHelloSend(t, ws, f.session.Token, f.page.ID)
		liveUntil(t, ws, "welcome")
		liveUntil(t, ws, "snapshot")
	}
	liveSend(t, one, map[string]any{"type": "presence", "page": f.page.ID, "edit": nil})
	for {
		p := liveUntil(t, two, "presence")
		var editors []livePresence
		_ = json.Unmarshal(p["editors"], &editors)
		if len(editors) > 0 {
			if editors[0].Label != f.session.Label || !editors[0].Verified {
				t.Fatalf("presence %s", p)
			}
			break
		}
	}
	// An accepted empty action still consumes a sequence and has a canonical delta.
	empty := Action{N: 1, ActionID: "empty", Ops: []Operation{}}
	if _, err := f.in.SubmitAction(t.Context(), f.session.Token, 1, empty); err != nil {
		t.Fatal(err)
	}
	for _, ws := range []*wsconn.Conn{one, two} {
		d := liveUntil(t, ws, "delta")
		if string(d["seq"]) != `"2"` {
			t.Fatalf("empty delta %s", d)
		}
	}
	f.in.Shutdown("renamed")
	fatal := liveUntil(t, one, "fatal")
	if string(fatal["code"]) != `"renamed"` {
		t.Fatalf("shutdown %s", fatal)
	}
}

func TestLiveResumeSpillAndCoverage(t *testing.T) {
	f := newWriterFixture(t)
	spill, err := f.in.spills.Capture(t.Context(), f.in.ReadTx, Scope{Tree: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.in.live.mu.Lock()
	f.in.live.resumes[spill.Cursor()] = liveResume{spill: spill, session: f.session.ID}
	f.in.live.mu.Unlock()
	if _, err := f.in.SubmitAction(t.Context(), f.session.Token, 1, writerAction(f.page, "After capture")); err != nil {
		t.Fatal(err)
	}
	ws, _ := liveDial(t, f.in, "private", nil)
	liveSend(t, ws, map[string]any{"type": "hello", "version": 1, "session": f.session.Token, "pending": map[string]any{"count": 0}, "watermark": spill.Sequence, "spill": spill.Cursor(), "next_window": 0})
	liveUntil(t, ws, "welcome")
	delta := liveUntil(t, ws, "delta")
	if string(delta["seq"]) != `"2"` {
		t.Fatalf("resume delta %s", delta)
	}
	snapshot := liveUntil(t, ws, "snapshot")
	var token string
	_ = json.Unmarshal(snapshot["spill"], &token)
	if token != spill.Cursor() {
		t.Fatal("did not resume original spill")
	}
	if string(snapshot["seq"]) != `"1"` {
		t.Fatalf("resume changed snapshot: %s", snapshot)
	}
}

func TestLiveCrossPageMoveUsesCommittedLocations(t *testing.T) {
	f := newWriterFixture(t)
	result := liveReadUpdate(t, f, "move-setup", CreatePageOp{CreateFields: CreateFields{Ref: "other"}, Title: "Other"}, CreateBlockOp{CreateFields: CreateFields{Ref: "block"}, Place: Placement{Page: Target{Ref: &f.page}}, Content: Content{Kind: Paragraph, Text: []Run{{Text: "Moved", Marks: []Mark{}}}}})
	other, block := result.Refs["other"].Ref, result.Refs["block"].Ref
	one, _ := liveDial(t, f.in, "private", nil)
	two, _ := liveDial(t, f.in, "private", nil)
	for i, ws := range []*wsconn.Conn{one, two} {
		page := f.page.ID
		if i == 1 {
			page = other.ID
		}
		liveHelloSend(t, ws, f.session.Token, page)
		liveUntil(t, ws, "welcome")
		liveUntil(t, ws, "snapshot")
	}
	liveReadUpdate(t, f, "move-action", MoveBlocksOp{Blocks: []Target{{Ref: &block}}, Place: Placement{Page: Target{Ref: &other}}})
	for i, ws := range []*wsconn.Conn{one, two} {
		delta := liveUntil(t, ws, "delta")
		var changes []struct {
			Ref     Ref  `json:"ref"`
			Deleted bool `json:"deleted"`
			Page    ID   `json:"page"`
		}
		if err := json.Unmarshal(delta["changes"], &changes); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, change := range changes {
			if change.Ref.ID == block.ID {
				found = true
				if i == 0 && !change.Deleted {
					t.Fatal("old scope kept moved block")
				}
				if i == 1 && (change.Deleted || change.Page != other.ID) {
					t.Fatal("new scope missing moved block")
				}
			}
		}
		if !found {
			t.Fatalf("move absent: %s", delta)
		}
	}
}

// A block that crosses several pages in one update left only its first page.
func TestLiveSeveralMovesKeepTheFirstPage(t *testing.T) {
	f := newWriterFixture(t)
	first := Target{Ref: &f.page}
	content := Content{Kind: Paragraph, Text: []Run{{Text: "Moved", Marks: []Mark{}}}}
	setup := liveReadUpdate(t, f, "setup",
		CreatePageOp{CreateFields: CreateFields{Ref: "second"}, Title: "Second"},
		CreatePageOp{CreateFields: CreateFields{Ref: "third"}, Title: "Third"},
		CreateBlockOp{CreateFields: CreateFields{Ref: "gone"}, Place: Placement{Page: first}, Content: content},
		CreateBlockOp{CreateFields: CreateFields{Ref: "back"}, Place: Placement{Page: first}, Content: content})
	second, third := setup.Refs["second"].Ref, setup.Refs["third"].Ref
	gone, back := setup.Refs["gone"].Ref, setup.Refs["back"].Ref
	tabs := map[ID]*wsconn.Conn{}
	for _, page := range []ID{f.page.ID, second.ID, third.ID} {
		ws, _ := liveDial(t, f.in, "private", nil)
		liveHelloSend(t, ws, f.session.Token, page)
		liveUntil(t, ws, "welcome")
		liveUntil(t, ws, "snapshot")
		tabs[page] = ws
	}
	move := func(block Ref, page Target) Operation {
		return MoveBlocksOp{Blocks: []Target{{Ref: &block}}, Place: Placement{Page: page}}
	}
	liveReadUpdate(t, f, "moves",
		move(gone, Target{Ref: &second}), move(gone, Target{Ref: &third}),
		move(back, Target{Ref: &second}), move(back, first))
	type change struct {
		Page    ID
		Deleted bool
	}
	want := map[ID]map[ID]change{
		f.page.ID: {gone.ID: {Deleted: true}, back.ID: {Page: f.page.ID}},
		second.ID: {},
		third.ID:  {gone.ID: {Page: third.ID}},
	}
	for page, ws := range tabs {
		var changes []struct {
			Ref     Ref  `json:"ref"`
			Deleted bool `json:"deleted"`
			Page    ID   `json:"page"`
		}
		if err := json.Unmarshal(liveUntil(t, ws, "delta")["changes"], &changes); err != nil {
			t.Fatal(err)
		}
		got := map[ID]change{}
		for _, c := range changes {
			got[c.Ref.ID] = change{c.Page, c.Deleted}
		}
		if !maps.Equal(got, want[page]) {
			t.Errorf("tab on %s: got %v, want %v", page, got, want[page])
		}
	}
}

// Each update and each action starts with the page its block is on now.
func TestLiveMovesInTurnStartFromTheCurrentPage(t *testing.T) {
	f := newWriterFixture(t)
	setup := liveReadUpdate(t, f, "setup",
		CreatePageOp{CreateFields: CreateFields{Ref: "second"}, Title: "Second"},
		CreatePageOp{CreateFields: CreateFields{Ref: "third"}, Title: "Third"},
		CreateBlockOp{CreateFields: CreateFields{Ref: "block"}, Place: Placement{Page: Target{Ref: &f.page}}, Content: Content{Kind: Paragraph, Text: []Run{}}})
	second, third, block := setup.Refs["second"].Ref, setup.Refs["third"].Ref, setup.Refs["block"].Ref
	from := f.page.ID
	for i, step := range []struct {
		page   Ref
		action Sequence
	}{{page: second}, {page: third}, {page: second, action: 1}, {page: f.page, action: 2}, {page: third}} {
		name := fmt.Sprintf("move-%d", i)
		move := MoveBlocksOp{Blocks: []Target{{Ref: &block}}, Place: Placement{Page: Target{Ref: &step.page}}}
		if step.action != 0 {
			undoBrowserSubmit(t, f, Action{N: step.action, ActionID: name, Ops: []Operation{move}})
		} else {
			liveReadUpdate(t, f, name, move)
		}
		var effects string
		if err := f.in.readers.QueryRowContext(t.Context(), `SELECT effects FROM deltas ORDER BY seq DESC LIMIT 1`).Scan(&effects); err != nil {
			t.Fatal(err)
		}
		var delta struct {
			Locations map[ID]deltaLocation `json:"locations"`
		}
		if err := json.Unmarshal([]byte(effects), &delta); err != nil {
			t.Fatal(err)
		}
		if got, want := delta.Locations[block.ID], (deltaLocation{PreviousPage: from, Page: step.page.ID}); got != want {
			t.Fatalf("%s: got %+v, want %+v", name, got, want)
		}
		from = step.page.ID
	}
}

func TestLiveQueueOverflowResyncThenClose(t *testing.T) {
	f := newWriterFixture(t)
	ws, _ := liveDial(t, f.in, "private", nil)
	liveHelloSend(t, ws, f.session.Token, f.page.ID)
	liveUntil(t, ws, "welcome")
	liveUntil(t, ws, "snapshot")
	// Retention bytes make lag deterministic without relying on OS socket buffers.
	add := func(n Sequence) {
		t.Helper()
		if err := f.in.write(t.Context(), func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(t.Context(), `INSERT INTO deltas(seq,effects,source,bytes,at) VALUES(?,?,'',?,?)`, sequenceString(n), `{"changes":[]}`, livePrivateQueue+1, f.in.now().Unix()); err != nil {
				return err
			}
			return setSequence(t.Context(), tx, n)
		}); err != nil {
			t.Fatal(err)
		}
	}
	add(2)
	resync := liveUntil(t, ws, "resync")
	if string(resync["generation"]) != "2" {
		t.Fatalf("resync %s", resync)
	}
	liveUntil(t, ws, "snapshot")
	add(3)
	fatal := liveUntil(t, ws, "fatal")
	if string(fatal["code"]) != `"unavailable"` {
		t.Fatalf("second overflow %s", fatal)
	}
}

// liveTitle is the title of the page id in a snapshot of the tree, and "" for
// any other frame.
func liveTitle(t *testing.T, frame map[string]json.RawMessage, id ID) string {
	t.Helper()
	var scope liveScope
	if liveType(frame) != "snapshot" || json.Unmarshal(frame["scope"], &scope) != nil || scope.Kind != "tree" {
		return ""
	}
	var data string
	if err := json.Unmarshal(frame["data"], &data); err != nil {
		t.Fatal(err)
	}
	var unit struct {
		Items []struct {
			ID    ID     `json:"id"`
			Ref   Ref    `json:"ref"`
			Title string `json:"title"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(data), &unit); err != nil {
		t.Fatal(err)
	}
	for _, item := range unit.Items {
		if item.ID == id || item.Ref.ID == id {
			return item.Title
		}
	}
	return ""
}

func TestLiveRollbackSendsEverythingAgain(t *testing.T) {
	for _, access := range []string{"private", "public"} {
		t.Run(access, func(t *testing.T) {
			f := newWriterFixture(t)
			target := historySource(t, f.in, 1)
			ws, _ := liveDial(t, f.in, access, nil)
			liveHelloSend(t, ws, "", f.page.ID)
			snapshots := func() {
				t.Helper()
				if got := liveTitle(t, liveUntil(t, ws, "snapshot"), f.page.ID); got != "First" {
					t.Fatalf("the tree has the title %q, want First", got)
				}
				liveUntil(t, ws, "snapshot") // the page
			}
			snapshots()
			for n := 1; n <= 2; n++ {
				a := writerAction(f.page, "Changed")
				a.N, a.ActionID = Sequence(n), fmt.Sprint(n)
				if _, err := f.in.SubmitAction(t.Context(), f.session.Token, uint64(n), a); err != nil {
					t.Fatal(err)
				}
				liveUntil(t, ws, "delta")
				result, err := f.in.Rollback(t.Context(), target, "Person")
				if err != nil {
					t.Fatal(err)
				}
				want := fmt.Sprintf(`{"generation":%d,"seq":"%d","type":"resync"}`, n+1, result.State.Seq)
				if got := string(mustLiveEnvelope("resync", liveUntil(t, ws, "resync"))); got != want {
					t.Fatalf("the tab was told %s, want %s", got, want)
				}
				snapshots()
			}
		})
	}
}

// A tab that lags gets one resync. A rollback is no lag, and it takes the
// place of the changes before it that the tab has not seen.
func TestLiveRollbackIsNoLag(t *testing.T) {
	f := newWriterFixture(t)
	target := historySource(t, f.in, 1)
	ws, _ := liveDial(t, f.in, "private", nil)
	liveHelloSend(t, ws, f.session.Token, f.page.ID)
	liveUntil(t, ws, "snapshot")
	jump := func(seq, reset, bytes Sequence) {
		t.Helper()
		if err := f.in.write(t.Context(), func(tx *sql.Tx) error {
			for _, q := range []struct {
				query string
				args  []any
			}{
				{`DELETE FROM deltas`, nil},
				{`INSERT INTO deltas(seq,effects,source,bytes,at) VALUES(?,'{"changes":[]}','',?,0)`, []any{sequenceString(seq), int64(bytes)}},
				{`UPDATE meta SET seq=?,reset_seq=?`, []any{sequenceString(seq), sequenceString(reset)}},
			} {
				if _, err := tx.ExecContext(t.Context(), q.query, q.args...); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	resync := func(generation string) {
		t.Helper()
		if got := liveUntil(t, ws, "resync"); string(got["generation"]) != generation {
			t.Fatalf("resync %s, want generation %s", mustLiveEnvelope("frame", got), generation)
		}
		liveUntil(t, ws, "snapshot")
	}
	jump(20, 19, 1) // a rollback and then a change, none of which the tab has seen
	if got := liveUntil(t, ws, "resync"); string(got["generation"]) != "2" || string(got["seq"]) != `"19"` {
		t.Fatalf("resync %s, want the one of the rollback", mustLiveEnvelope("frame", got))
	}
	if got := liveUntil(t, ws, "delta"); string(got["seq"]) != `"20"` {
		t.Fatalf("delta %s after the rollback, want 20", got["seq"])
	}
	liveUntil(t, ws, "snapshot")
	jump(21, 20, livePrivateQueue+1) // more than the tab can take
	resync("3")
	if _, err := f.in.Rollback(t.Context(), target, "Person"); err != nil {
		t.Fatal(err)
	}
	resync("4")
	jump(30, 22, livePrivateQueue+1)
	if fatal := liveUntil(t, ws, "fatal"); string(fatal["code"]) != `"unavailable"` {
		t.Fatalf("the second lag ended with %s", fatal)
	}
}

// beforeSend calls a function before each frame, because send asks a context
// for its error then. The goroutines of database/sql ask too, and those do not
// count.
type beforeSend struct {
	context.Context
	call func()
}

func (c beforeSend) Err() error {
	if pc, _, _, ok := runtime.Caller(1); ok && strings.HasSuffix(runtime.FuncForPC(pc).Name(), ".(*liveConn).send") {
		c.call()
	}
	return c.Context.Err()
}

// A rollback can also come while the connection sends the changes before it,
// which are then gone.
func TestLiveRollbackDuringTheChangesIsNoLag(t *testing.T) {
	f := newWriterFixture(t)
	target := historySource(t, f.in, 1)
	before := f.sequence(t)
	for n := 1; n <= 2; n++ {
		a := writerAction(f.page, fmt.Sprint("Changed ", n))
		a.N, a.ActionID = Sequence(n), fmt.Sprint(n)
		if _, err := f.in.SubmitAction(t.Context(), f.session.Token, uint64(n), a); err != nil {
			t.Fatal(err)
		}
	}
	sockets := make(chan *wsconn.Conn, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := wsconn.Upgrade(w, r, wsconn.Options{QueuedBytes: livePrivateQueue})
		if err != nil {
			t.Error(err)
			return
		}
		sockets <- ws
		<-ws.Done()
	}))
	defer server.Close()
	tab, err := liveConnect(t.Context(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close(1000, "")
	ctx, cancel := context.WithCancel(t.Context())
	var c *liveConn
	var rolledBack Sequence
	rollBack := func() {
		if c.seq != before || rolledBack != 0 {
			return
		}
		result, err := f.in.Rollback(t.Context(), target, "Person")
		if err != nil {
			t.Error(err)
		}
		rolledBack = result.State.Seq
	}
	c = &liveConn{in: f.in, ws: <-sockets, ctx: beforeSend{ctx, rollBack}, cancel: cancel, page: schemaVersion, seq: before, snapshots: make(chan liveSnapshot)}
	defer func() { cancel(); c.hydrationWG.Wait() }()
	if err := c.deliverDeltas(); err != nil {
		t.Fatal(err)
	}
	if first := liveReceive(t, tab); liveType(first) != "delta" || string(first["seq"]) != fmt.Sprintf("%q", fmt.Sprint(before+1)) {
		t.Fatalf("first came %s, want the change before the rollback", mustLiveEnvelope("frame", first))
	}
	if then := liveReceive(t, tab); liveType(then) != "resync" || string(then["seq"]) != fmt.Sprintf("%q", fmt.Sprint(rolledBack)) {
		t.Fatalf("then came %s, want the resync of the rollback at %d", mustLiveEnvelope("frame", then), rolledBack)
	}
	if c.resynced {
		t.Error("the rollback took the one attempt of a lagging connection")
	}
}

// loseMeasurement leaves the instance without a directory measurement until
// the returned function is called. Its own failing pass waits for one that
// still runs, so no earlier result can arrive later.
func (f writerFixture) loseMeasurement(t *testing.T) (measure func()) {
	t.Helper()
	f.b.measureErr.Store(true)
	if err := f.in.Remeasure(t.Context()); err == nil {
		t.Fatal("the measurement did not fail")
	}
	return func() {
		t.Helper()
		f.b.measureErr.Store(false)
		if err := f.in.Remeasure(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLiveSessionWithoutMeasurementCanConnectAgain(t *testing.T) {
	f := newWriterFixture(t)
	measure := f.loseMeasurement(t)
	refused, server := liveDial(t, f.in, "private", nil)
	liveHelloSend(t, refused, "", f.page.ID)
	if fatal := liveUntil(t, refused, "fatal"); string(fatal["code"]) != `"unavailable"` {
		t.Fatalf("a session without a measurement ended with %s, want unavailable", fatal)
	}
	measure()
	ws, err := liveConnect(t.Context(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close(1000, ""); <-ws.Done() })
	liveHelloSend(t, ws, "", f.page.ID)
	liveUntil(t, ws, "welcome")
}

func TestLiveRefusedActionKeepsTheConnection(t *testing.T) {
	f := newWriterFixture(t)
	ws, _ := liveDial(t, f.in, "private", nil)
	liveHelloSend(t, ws, f.session.Token, f.page.ID)
	liveUntil(t, ws, "welcome")
	measure := f.loseMeasurement(t)
	a := writerAction(f.page, "Sent twice")
	sendLiveAction(t, ws, a)
	reject := liveUntil(t, ws, "reject")
	var detail struct{ Reason string }
	if err := json.Unmarshal(reject["detail"], &detail); err != nil {
		t.Fatal(err)
	}
	if string(reject["n"]) != `"1"` || string(reject["code"]) != `"unavailable"` || string(reject["retry"]) != "true" || detail.Reason != "measurement" {
		t.Fatalf("the refused action was answered with %s", reject)
	}
	measure()
	sendLiveAction(t, ws, a)
	if ack := liveUntil(t, ws, "ack"); string(ack["n"]) != `"1"` {
		t.Fatalf("the same action was answered with %s", ack)
	}
}

func TestLiveOverTheQuotaReadsWithoutASession(t *testing.T) {
	f := newWriterFixture(t)
	stored := func() string {
		t.Helper()
		var seq string
		if err := f.in.readers.QueryRowContext(t.Context(), `SELECT seq FROM meta`).Scan(&seq); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("sessions %d, receipts %d, deltas %d, seq %s", writerCount(t, f.in, "sessions"), writerCount(t, f.in, "receipts"), writerCount(t, f.in, "deltas"), seq)
	}
	before := stored()
	f.b.quota.Store(1)
	ws, server := liveDial(t, f.in, "private", nil)
	liveSend(t, ws, map[string]any{"type": "hello", "version": 1, "pending": map[string]any{"count": 0}, "name": "Reader", "page": f.page.ID})
	welcome := liveUntil(t, ws, "welcome")
	if string(welcome["access"]) != `"private"` || string(welcome["read_only"]) != `"disk_quota"` || string(welcome["me"]) != `{"label":"Reader","verified":false}` {
		t.Fatalf("welcome over the quota: %s", mustLiveEnvelope("frame", welcome))
	}
	for _, field := range []string{"session", "session_id", "expires"} {
		if welcome[field] != nil {
			t.Fatalf("welcome over the quota has %s", field)
		}
	}
	for range 2 { // the tree and the page
		liveUntil(t, ws, "snapshot")
	}

	refused := func(n string) {
		t.Helper()
		reject := liveUntil(t, ws, "reject")
		var detail struct{ Reason string }
		if err := json.Unmarshal(reject["detail"], &detail); err != nil {
			t.Fatal(err)
		}
		if string(reject["n"]) != n || string(reject["code"]) != `"notebook_capacity"` || string(reject["retry"]) != "false" || detail.Reason != "disk_quota" {
			t.Fatalf("action %s over the quota was answered with %s", n, mustLiveEnvelope("frame", reject))
		}
	}
	sendLiveAction(t, ws, writerAction(f.page, "Refused"))
	refused(`"1"`)
	for part := range 3 {
		liveSend(t, ws, map[string]any{"type": "action_part", "n": "2", "part": part, "parts": 3, "data": "x"})
	}
	refused(`"2"`)
	last := writerAction(f.page, "Refused")
	last.N = 3
	sendLiveAction(t, ws, last)
	refused(`"3"`) // the later parts of action 2 got no answer of their own
	// The clock of the fixture stands still, so the rate gives out after 60 actions.
	for n := Sequence(4); n <= 61; n++ {
		last.N = n
		sendLiveAction(t, ws, last)
		if n <= 60 {
			refused(fmt.Sprintf("%q", sequenceString(n)))
		}
	}
	if limited := liveUntil(t, ws, "reject"); string(limited["code"]) != `"unavailable"` || string(limited["retry"]) != "true" {
		t.Fatalf("action 61 at once was answered with %s", mustLiveEnvelope("frame", limited))
	}
	if after := stored(); after != before {
		t.Fatalf("a tab over the quota changed what is stored from %s to %s", before, after)
	}

	f.b.quota.Store(0)
	editor, err := liveConnect(t.Context(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { editor.Close(1000, ""); <-editor.Done() })
	liveHelloSend(t, editor, "", f.page.ID)
	if welcome := liveUntil(t, editor, "welcome"); welcome["session"] == nil || welcome["read_only"] != nil {
		t.Fatalf("welcome with room: %s", mustLiveEnvelope("frame", welcome))
	}
	liveSend(t, ws, map[string]any{"type": "presence", "page": f.page.ID, "edit": nil})
	for {
		var editors []livePresence
		if err := json.Unmarshal(liveUntil(t, editor, "presence")["editors"], &editors); err != nil {
			t.Fatal(err)
		}
		if len(editors) > 0 {
			if editors[0].Label != "Reader" || editors[0].Verified || editors[0].Page != f.page.ID {
				t.Fatalf("presence of the reader: %+v", editors)
			}
			break
		}
	}
	sendLiveAction(t, editor, writerAction(f.page, "Seen by the reader"))
	liveUntil(t, editor, "ack")
	if delta := liveUntil(t, ws, "delta"); !strings.Contains(string(delta["tree"]), "Seen by the reader") {
		t.Fatalf("delta of the reader: %s", mustLiveEnvelope("frame", delta))
	}
}

func TestLiveSnapshotRefusedByABusyWriter(t *testing.T) {
	f := newWriterFixture(t)
	ws, _ := liveDial(t, f.in, "private", nil)
	liveHelloSend(t, ws, f.session.Token, f.page.ID)
	liveUntil(t, ws, "welcome")
	for range 2 { // the tree and the page
		liveUntil(t, ws, "snapshot")
	}
	entered, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(release) })
	queue := func(barrier func() error) {
		f.in.queue <- &writerWork{ctx: context.Background(), done: make(chan error, 1), barrier: barrier}
	}
	queue(func() error { close(entered); <-release; return nil })
	await(t, entered, "the writer did not start the work that blocks it")
	for range cap(f.in.queue) {
		queue(func() error { return nil })
	}
	liveSend(t, ws, liveWatch{Type: "watch", Generation: 2, Page: f.page.ID, Databases: []ID{}, Pending: []liveScope{}})
	if fatal := liveUntil(t, ws, "fatal"); string(fatal["code"]) != `"unavailable"` {
		t.Fatalf("a snapshot refused by a busy writer ended with %s, want unavailable", fatal)
	}
}

func TestLiveRefusedActionNamesTheExpiredSession(t *testing.T) {
	f := newWriterFixture(t)
	ws, _ := liveDial(t, f.in, "private", nil)
	liveHelloSend(t, ws, f.session.Token, f.page.ID)
	liveUntil(t, ws, "welcome")
	for range 2 { // the tree and the page, before the clock ends their capture
		liveUntil(t, ws, "snapshot")
	}
	f.clock.Add(24 * 3600)
	sendLiveAction(t, ws, writerAction(f.page, "A day later"))
	reject := liveUntil(t, ws, "reject")
	var detail struct{ Reason string }
	if err := json.Unmarshal(reject["detail"], &detail); err != nil {
		t.Fatal(err)
	}
	if string(reject["n"]) != `"1"` || string(reject["code"]) != `"conflict"` || string(reject["retry"]) != "false" || detail.Reason != "session_expired" {
		t.Fatalf("the refused action was answered with %s", mustLiveEnvelope("frame", reject))
	}
}

func TestLiveErrorCode(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{unavailable("measurement"), "unavailable"},
		{unavailable("writer_backpressure"), "unavailable"},
		{fmt.Errorf("resume: %w", unavailable("stopped")), "unavailable"},
		{unavailable(""), "unavailable"},
		{errors.New("disk I/O error"), "unavailable"},
		{&WriteError{Code: "conflict", Reason: "session_expired"}, "session_expired"},
		{&WriteError{Code: "notebook_capacity", Reason: "disk_quota"}, "disk_quota"},
		{&WriteError{Code: "forbidden"}, "forbidden"},
	} {
		if got := liveErrorCode(tc.err); got != tc.want {
			t.Errorf("liveErrorCode(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
