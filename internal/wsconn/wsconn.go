// Package wsconn is a minimal RFC 6455 WebSocket implementation: text and
// binary messages (read as text), fragmentation, ping/pong and close. It
// has no extensions or subprotocols.
package wsconn

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// Frame opcodes.
const (
	OpCont   = 0x0
	OpText   = 0x1
	OpBinary = 0x2
	OpClose  = 0x8
	OpPing   = 0x9
	OpPong   = 0xA
)

const guid = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// Defaults that Upgrade applies to zero Options fields.
const (
	DefaultQueuedBytes = 4 << 20 // queued and in-flight outgoing bytes per connection

	// A peer that sends nothing, not even a pong, for DefaultReadIdleTimeout
	// is gone. The server pings every DefaultPingInterval so that idle but
	// live clients (browsers answer pings automatically) are not closed.
	DefaultReadIdleTimeout = 2 * time.Minute
	DefaultPingInterval    = 30 * time.Second

	// A message or ping that the peer does not take within
	// DefaultWriteTimeout closes the connection without a close frame (1006).
	DefaultWriteTimeout = 10 * time.Second
)

const (
	handshakeTimeout = 5 * time.Second
	// closeGrace bounds how long Close may keep the connection: sending the
	// queued messages and the close frame to a peer that stopped reading, and
	// waiting for the peer's close frame or end of stream after it.
	closeGrace = 2 * time.Second
	// waitReadMax bounds what Close's wait reads from the peer, frame
	// headers included: four times the largest message limit a caller
	// passes (1 MiB), so a peer can finish the message it was sending and
	// still send its close frame.
	waitReadMax = 4 << 20
)

// AcceptKey implements RFC 6455 section 4.2.2: SHA-1 of the public handshake
// nonce plus GUID, not credential hashing or authentication. Section 10.8
// explains why collision resistance is not required here. Keep SHA-1 for
// interoperability; see TestWSAcceptRFC6455 and docs/internal/websocket-handshake.md.
func AcceptKey(key string) string {
	h := sha1.Sum([]byte(key + guid))
	return base64.StdEncoding.EncodeToString(h[:])
}

func headerHasToken(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}

// IsUpgrade reports whether r asks for a WebSocket upgrade.
func IsUpgrade(r *http.Request) bool {
	return r.Method == http.MethodGet && headerHasToken(r.Header, "Connection", "upgrade") &&
		headerHasToken(r.Header, "Upgrade", "websocket")
}

// Options configures a server connection. Zero fields take the defaults.
type Options struct {
	// QueuedBytes caps this connection's queued and in-flight outgoing bytes.
	QueuedBytes int64
	// Shared, when set, is charged for the same bytes, across every
	// connection that shares it.
	Shared          *Budget
	ReadIdleTimeout time.Duration
	PingInterval    time.Duration
	// WriteTimeout bounds each frame write. Zero or a negative value takes
	// DefaultWriteTimeout. Unlike a negative ReadIdleTimeout or PingInterval,
	// a negative WriteTimeout does not turn its deadline off.
	WriteTimeout time.Duration
	// CloseGrace bounds a close: sending the queued messages and the close
	// frame, and waiting for the peer. Zero or a negative value takes 2
	// seconds. Tests lengthen it to tell a wait's other ends from the timer.
	CloseGrace time.Duration
}

// Conn is one WebSocket connection (server or client side).
type Conn struct {
	c      net.Conn
	br     *bufio.Reader
	client bool // client frames are masked
	// rsem is the read lock, a one-slot semaphore held by ReadMessage, and
	// by Close while it waits for the peer: one reader at a time. A
	// ReadMessage that waits for it gives up when Close is called.
	rsem            chan struct{}
	readBroken      bool          // a read failed other than by an idle timeout; written under rsem
	lost            bool          // the stream position is lost or the peer broke the protocol, so linger drains raw bytes; under rsem
	dmu             sync.Mutex    // orders the wait's deadline: waitUntil, lingering
	waitUntil       time.Time     // the earliest CloseBy deadline for the wait; zero: the grace alone
	lingering       bool          // linger has set the wait's read deadline; under dmu
	peerClosed      bool          // a close frame from the peer was read; under rsem
	cut             *cutFrame     // a frame Close's deadline cut, for linger; under rsem
	beforeReadLock  func()        // tests only: runs between ReadMessage's checks and its lock
	grace           time.Duration // closeGrace; tests lengthen or shorten it
	readIdleTimeout time.Duration // 0: no read deadline
	pingInterval    time.Duration // 0: the writer sends no pings
	writeTimeout    time.Duration // the deadline of each frame write

	qmu          sync.Mutex // serializes Send and Close; never held during socket writes
	budget       Budget
	sharedBudget *Budget
	wmu          sync.Mutex
	closed       atomic.Bool
	sendQ        chan string
	done         chan struct{}
	gone         chan struct{} // closed once Close has closed the connection
	writerDone   chan struct{} // queued data has been sent or released
	onceEnd      sync.Once
	endCode      int // close code this side sent (set once in Close)
	endWhy       string
}

func newConn(c net.Conn, br *bufio.Reader, client bool) *Conn {
	ws := &Conn{c: c, br: br, client: client, sendQ: make(chan string, 256), done: make(chan struct{}), gone: make(chan struct{}), writerDone: make(chan struct{})}
	ws.budget.limit.Store(DefaultQueuedBytes)
	ws.writeTimeout = DefaultWriteTimeout
	ws.grace = closeGrace
	ws.rsem = make(chan struct{}, 1)
	return ws
}

// Upgrade completes the server handshake and starts the connection's writer.
// On a bad handshake it writes the HTTP error response itself.
func Upgrade(w http.ResponseWriter, r *http.Request, opts Options) (*Conn, error) {
	key := r.Header.Get("Sec-WebSocket-Key")
	if key == "" || r.Header.Get("Sec-WebSocket-Version") != "13" {
		http.Error(w, "bad WebSocket handshake", http.StatusBadRequest)
		return nil, errors.New("bad handshake")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "WebSocket not supported here", http.StatusInternalServerError)
		return nil, errors.New("not hijackable")
	}
	c, brw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	if err := c.SetDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		c.Close()
		return nil, err
	}
	resp := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + AcceptKey(key) + "\r\n\r\n"
	if _, err := c.Write([]byte(resp)); err != nil {
		c.Close()
		return nil, err
	}
	if err := c.SetDeadline(time.Time{}); err != nil {
		c.Close()
		return nil, err
	}
	ws := newConn(c, brw.Reader, false)
	ws.budget.limit.Store(cmp.Or(opts.QueuedBytes, DefaultQueuedBytes))
	ws.sharedBudget = opts.Shared
	ws.readIdleTimeout = cmp.Or(opts.ReadIdleTimeout, DefaultReadIdleTimeout)
	ws.pingInterval = cmp.Or(opts.PingInterval, DefaultPingInterval)
	ws.writeTimeout = cmp.Or(max(opts.WriteTimeout, 0), DefaultWriteTimeout)
	ws.grace = cmp.Or(max(opts.CloseGrace, 0), closeGrace)
	go ws.writer()
	return ws, nil
}

// NetConn returns the underlying connection, for deadlines. Closing it does
// not end the Conn by itself: call Close, or for a client let ReadMessage
// observe the failure, so the writer goroutine exits.
func (ws *Conn) NetConn() net.Conn { return ws.c }

// Budget returns this connection's own byte budget, for lowering it.
func (ws *Conn) Budget() *Budget { return &ws.budget }

// WriteFrame writes one final frame directly, bypassing the send queue. It
// is for test clients and probes; servers send with Send.
func (ws *Conn) WriteFrame(op byte, payload []byte) error {
	ws.wmu.Lock()
	defer ws.wmu.Unlock()
	var hdr [14]byte
	hdr[0] = 0x80 | op
	n := 2
	l := len(payload)
	var maskBit byte
	if ws.client {
		maskBit = 0x80
	}
	switch {
	case l < 126:
		hdr[1] = maskBit | byte(l)
	case l <= 0xFFFF:
		hdr[1] = maskBit | 126
		binary.BigEndian.PutUint16(hdr[2:], uint16(l))
		n = 4
	default:
		hdr[1] = maskBit | 127
		binary.BigEndian.PutUint64(hdr[2:], uint64(l))
		n = 10
	}
	if ws.client {
		var key [4]byte
		rand.Read(key[:])
		copy(hdr[n:], key[:])
		n += 4
		// The masked bytes are written and dropped inside this call, and
		// wmu serializes all writers, so the scratch can come from the pool.
		mbp, masked := getFrameBuf(l)
		for i := range payload {
			masked[i] = payload[i] ^ key[i&3]
		}
		payload = masked
		defer putFrameBuf(mbp)
	}
	ws.c.SetWriteDeadline(time.Now().Add(ws.writeTimeout))
	if _, err := ws.c.Write(hdr[:n]); err != nil {
		return err
	}
	_, err := ws.c.Write(payload)
	return err
}

// CloseError is a close frame from the peer, or a protocol violation the
// reader detected (with the code to close with).
type CloseError struct {
	Code   int
	Reason string
}

func (e *CloseError) Error() string {
	return fmt.Sprintf("websocket closed: %d %s", e.Code, e.Reason)
}

// errReadBroken is returned by every read after a read error other than a
// timeout between messages: the reader's position in the stream is lost.
var errReadBroken = errors.New("websocket: an earlier read failed; the connection cannot continue")

// errClosed is returned by ReadMessage once Close has been called. It wraps
// nothing, so the deadline Close sets is never taken for an idle peer.
var errClosed = errors.New("websocket: closed by this side")

// frameBufs recycles frame payload buffers. Payloads never escape a
// ReadMessage call as owned memory: control frames are answered or
// summarized internally, fragments are appended into the message, and a
// final frame's bytes are copied out by the string conversion, so every
// buffer comes back to the pool once nothing aliases it. Buffers larger
// than maxPooledFrame are left to the garbage collector rather than pinned.
var frameBufs = sync.Pool{New: func() any { b := make([]byte, 0, 4096); return &b }}

const maxPooledFrame = 1 << 16

// getFrameBuf returns a pooled buffer of at least n bytes and its pool
// slot. The slot goes back through putFrameBuf once no live slice aliases
// the buffer; dropping a slot on an error path is always safe (the buffer
// is then just collected).
func getFrameBuf(n int) (*[]byte, []byte) {
	bp := frameBufs.Get().(*[]byte)
	if cap(*bp) < n {
		*bp = make([]byte, n)
	}
	return bp, (*bp)[:n]
}

// putFrameBuf recycles a slot whose buffer no live slice aliases.
func putFrameBuf(bp *[]byte) {
	if cap(*bp) > maxPooledFrame {
		return
	}
	frameBufs.Put(bp)
}

// readFrame reads one frame. started reports whether any byte of it was
// consumed, so the caller can tell a timeout between frames (nothing lost)
// from one inside a frame. The payload comes from the buffer pool; the
// caller owns returning bp once it stops aliasing payload.
//
// When the deadline that Close sets ends the read inside a frame, readFrame
// records what it read of the frame in ws.cut and returns errCut, so the
// owner hears of the close at once and linger finishes the frame.
func (ws *Conn) readFrame(max int) (fin bool, op byte, bp *[]byte, payload []byte, started bool, err error) {
	var h [14]byte // the header as read so far
	hn := 0
	// read fills p, the next part of the frame; isPayload tells whether p is
	// the payload rather than header bytes.
	read := func(p []byte, isPayload bool) error {
		n, err := ws.readFull(p)
		if err == errCut {
			c := &cutFrame{hdr: h, hn: hn}
			if isPayload {
				c.read = uint64(n)
				if op >= OpClose {
					c.cn = copy(c.ctrl[:], p[:n])
				}
			} else {
				c.hn += n
			}
			ws.cut = c
		}
		return err
	}
	if h[0], err = ws.br.ReadByte(); err != nil {
		return
	}
	started, hn = true, 1
	if err = read(h[1:2], false); err != nil {
		return
	}
	hn = 2
	fin = h[0]&0x80 != 0
	if h[0]&0x70 != 0 {
		return false, 0, nil, nil, true, &CloseError{1002, "reserved bits set"}
	}
	op = h[0] & 0x0F
	masked := h[1]&0x80 != 0
	if masked == ws.client {
		return false, 0, nil, nil, true, &CloseError{1002, "bad masking"}
	}
	l := uint64(h[1] & 0x7F)
	switch l {
	case 126:
		if err = read(h[2:4], false); err != nil {
			return
		}
		hn = 4
		l = uint64(binary.BigEndian.Uint16(h[2:4]))
	case 127:
		if err = read(h[2:10], false); err != nil {
			return
		}
		hn = 10
		l = binary.BigEndian.Uint64(h[2:10])
	}
	if op >= OpClose && (l > 125 || !fin) {
		return false, 0, nil, nil, true, &CloseError{1002, "bad control frame"}
	}
	if l > uint64(max) && !ws.closed.Load() {
		// The stream position stays known: Close's wait skips the payload.
		ws.cut = &cutFrame{hdr: h, hn: hn}
		return false, 0, nil, nil, true, &CloseError{1009, "message too big"}
	}
	var key [4]byte
	if masked {
		if err = read(h[hn:hn+4], false); err != nil {
			return
		}
		copy(key[:], h[hn:hn+4])
		hn += 4
	}
	if l > uint64(max) && op < OpClose {
		// After Close a data frame over the limit is discarded, not refused,
		// so the stream stays at a frame boundary for the wait. A control
		// frame is at most 125 bytes and is read whatever max is.
		d, err := ws.discard(l)
		if err == errCut {
			ws.cut = &cutFrame{hdr: h, hn: hn, read: d}
		}
		return fin, op, nil, nil, true, err
	}
	bp, payload = getFrameBuf(int(l))
	if err = read(payload, true); err != nil {
		return
	}
	if masked {
		for i := range payload {
			payload[i] ^= key[i&3]
		}
	}
	return
}

// errWaitLimit ends Close's wait: the peer sent more than it reads.
var errWaitLimit = errors.New("websocket: the peer sent more than Close's wait reads")

// errCut reports that the deadline Close sets ended a read inside a frame;
// ws.cut then holds what was read of the frame.
var errCut = errors.New("websocket: Close ended a read inside a frame")

// cutFrame is the part of a frame read before Close's deadline ended the
// read: the header bytes, the payload bytes already consumed and, for a
// control frame, those bytes still masked.
type cutFrame struct {
	hdr  [14]byte
	hn   int
	read uint64
	ctrl [125]byte
	cn   int
}

// readFull fills p from the stream and returns how much it read. A timeout
// after Close is errCut; the caller records the frame for linger.
func (ws *Conn) readFull(p []byte) (int, error) {
	got := 0
	for got < len(p) {
		n, err := ws.br.Read(p[got:])
		got += n
		if err != nil && got < len(p) {
			return got, ws.cutOr(err)
		}
	}
	return got, nil
}

// discard skips n bytes of the stream and returns how many it skipped,
// stopping like readFull.
func (ws *Conn) discard(n uint64) (uint64, error) {
	var skipped uint64
	for skipped < n {
		d, err := ws.br.Discard(int(min(n-skipped, 1<<30)))
		skipped += uint64(d)
		if err != nil && skipped < n {
			return skipped, ws.cutOr(err)
		}
	}
	return skipped, nil
}

// cutOr returns errCut for a timeout after Close, and err otherwise.
func (ws *Conn) cutOr(err error) error {
	if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() && ws.closed.Load() {
		return errCut
	}
	return err
}

// readEnd is where a failed read left the stream.
type readEnd int

const (
	readOn   readEnd = iota // a timeout between messages, or Close at a frame boundary: reading can go on
	readStop                // the connection cannot go on, but the stream is at a frame boundary or the rest of the frame is in ws.cut
	readLost                // the stream position is lost, or the peer broke the protocol (RFC 6455 section 7.1.7)
)

// ReadMessage returns the next data message of at most max bytes (max must
// be positive), answering pings. A close frame, or a message or frame over
// max (code 1009), is returned as *CloseError. Only one goroutine may read.
//
// Once Close has been called, ReadMessage returns no message. A call in
// progress returns errClosed when the close frame has been sent, or at the
// next data or close frame, whichever comes first, and later calls return it
// at once.
//
// A read deadline that expires between messages loses nothing: no byte of a
// data frame has been read, and any control frames before it were handled
// completely. The timeout error is returned and a later ReadMessage
// continues normally. A deadline that expires inside a frame, or between the
// frames of a fragmented message, loses the part already read, so the
// message can never be completed. The error still wraps the timeout (the
// peer did go quiet), but the connection cannot continue: every later
// ReadMessage fails at once with a non-timeout error. Any other read error
// leaves the connection unusable too.
//
// A server's owner closes the connection with a code chosen from the error.
// A client (Dial) has no such owner, so it closes its connection here (Close
// with 1006) on every read error except a timeout between messages: the
// socket failed, the peer closed or sent a close frame, the frames were
// invalid, or a timeout cut a frame or message short. A timeout between
// messages leaves the connection open for the caller to retry or Close.
func (ws *Conn) ReadMessage(max int) (string, error) {
	if ws.readBroken {
		return "", errReadBroken
	}
	if ws.closed.Load() {
		return "", errClosed
	}
	if ws.beforeReadLock != nil {
		ws.beforeReadLock()
	}
	select {
	case ws.rsem <- struct{}{}:
		defer func() { <-ws.rsem }()
	case <-ws.done: // Close began; its wait may hold the lock for the grace
		return "", errClosed
	}
	msg, end, err := ws.readMessage(max)
	if err != nil && end != readOn {
		ws.readBroken = true
		ws.lost = end == readLost
		if ws.client {
			ws.Close(1006, "")
		}
	}
	return msg, err
}

// readMessage reports where a failed read left the stream. readOn: a timeout
// between messages, or errClosed after Close when no frame was left part way
// or the part read is in ws.cut. readStop: the connection cannot go on, but
// the stream is at a frame boundary (the peer's close frame, a message over
// max, a timeout between the frames of a message) or the rest of a refused
// frame is in ws.cut. readLost: the position is lost, or the peer broke the
// protocol (1002), and Close's wait must not read frames from it.
//
// Frame buffers come from the pool and every payload is consumed here, so
// each slot returns to the pool: control frames immediately, fragment
// payloads once their bytes are appended, and a first frame's buffer after
// the string conversion. Whether append grew the message in place inside
// that buffer or moved it to a fresh one, the slot's array is unaliased by
// the time string(msg) has copied the bytes out, so one put at the end
// covers both. Growth is append's amortized doubling, so assembly copies
// O(total message length) overall.
func (ws *Conn) readMessage(max int) (string, readEnd, error) {
	var msg []byte     // message under assembly; starts as the first frame's pooled buffer
	var msgBuf *[]byte // that buffer's pool slot, returned once msg is copied out
	inMsg := false
	closed := func(end readEnd) (string, readEnd, error) {
		if msgBuf != nil {
			putFrameBuf(msgBuf)
		}
		return "", end, errClosed
	}
	for {
		if ws.closed.Load() {
			return closed(readOn)
		}
		// Re-arm after each completed frame, including ping/pong keepalives.
		// A stalled or partial frame still has one finite read deadline.
		if ws.readIdleTimeout > 0 {
			if err := ws.c.SetReadDeadline(time.Now().Add(ws.readIdleTimeout)); err != nil {
				return "", readLost, err
			}
			if ws.closed.Load() { // Close's deadline may have come before this one
				return closed(readOn)
			}
		}
		fin, op, bp, p, started, err := ws.readFrame(max)
		if err != nil {
			if bp != nil { // a payload read that failed
				putFrameBuf(bp)
			}
			if ws.closed.Load() {
				if !started || err == errCut {
					return closed(readOn)
				}
				return closed(readLost)
			}
			if ce, ok := err.(*CloseError); ok {
				if ce.Code == 1009 { // readFrame recorded the frame in ws.cut
					return "", readStop, err
				}
				return "", readLost, err
			}
			if ne, ok := errors.AsType[net.Error](err); !ok || !ne.Timeout() {
				return "", readLost, err
			}
			if started {
				return "", readLost, fmt.Errorf("websocket: read timed out inside a message, which is lost: %w", err)
			}
			if inMsg {
				return "", readStop, fmt.Errorf("websocket: read timed out inside a message, which is lost: %w", err)
			}
			return "", readOn, err
		}
		switch op {
		case OpPing:
			ws.WriteFrame(OpPong, p)
			putFrameBuf(bp)
			continue
		case OpPong:
			putFrameBuf(bp)
			continue
		case OpClose:
			code, reason := 1005, ""
			if len(p) >= 2 {
				code = int(binary.BigEndian.Uint16(p))
				reason = string(p[2:])
			}
			putFrameBuf(bp)
			ws.peerClosed = true
			if ws.closed.Load() {
				return closed(readOn)
			}
			return "", readStop, &CloseError{code, reason}
		}
		if ws.closed.Load() { // a data frame that arrived after Close is discarded
			if bp != nil {
				putFrameBuf(bp)
			}
			return closed(readOn)
		}
		switch op {
		case OpText, OpBinary:
			if inMsg {
				return "", readLost, &CloseError{1002, "unexpected data frame"}
			}
			inMsg = true
			msg, msgBuf = p, bp
		case OpCont:
			if !inMsg {
				return "", readLost, &CloseError{1002, "unexpected continuation"}
			}
			msg = append(msg, p...)
			putFrameBuf(bp)
		default:
			return "", readLost, &CloseError{1002, "unknown opcode"}
		}
		if len(msg) > max {
			putFrameBuf(msgBuf)
			return "", readStop, &CloseError{1009, "message too big"}
		}
		if fin {
			s := string(msg)
			putFrameBuf(msgBuf)
			return s, readOn, nil
		}
	}
}

// Budget accounts for queued and in-flight outgoing text payloads. The zero
// value has no byte ceiling until Lower sets one.
type Budget struct {
	used  atomic.Int64
	limit atomic.Int64
}

func (b *Budget) reserve(n int64) bool {
	for {
		old := b.used.Load()
		limit := b.limit.Load()
		if limit > 0 && (n > limit || old > limit-n) {
			return false
		}
		if b.used.CompareAndSwap(old, old+n) {
			return true
		}
	}
}

// Lower sets the ceiling to n (positive) unless it is already at or below n.
func (b *Budget) Lower(n int64) {
	for {
		old := b.limit.Load()
		if old > 0 && old <= n {
			return
		}
		if b.limit.CompareAndSwap(old, n) {
			return
		}
	}
}

// Used returns the bytes currently charged.
func (b *Budget) Used() int64 { return b.used.Load() }

// Limit returns the ceiling; 0 means none.
func (b *Budget) Limit() int64 { return b.limit.Load() }

func (ws *Conn) release(n int64) {
	ws.budget.used.Add(-n)
	if ws.sharedBudget != nil {
		ws.sharedBudget.used.Add(-n)
	}
}

// writer drains the send queue; bytes remain charged until the socket write
// completes, including a stalled in-flight frame.
func (ws *Conn) writer() {
	defer close(ws.writerDone)
	defer func() {
		ws.qmu.Lock()
		defer ws.qmu.Unlock()
		for {
			select {
			case m := <-ws.sendQ:
				ws.release(int64(len(m)))
			default:
				return
			}
		}
	}()
	var ping <-chan time.Time
	if ws.pingInterval > 0 {
		t := time.NewTicker(ws.pingInterval)
		defer t.Stop()
		ping = t.C
	}
	for {
		select {
		case m := <-ws.sendQ:
			// Send queued the string unconverted; the one unavoidable
			// string-to-bytes copy happens here, into a pooled buffer.
			bp, b := getFrameBuf(len(m))
			copy(b, m)
			err := ws.WriteFrame(OpText, b)
			putFrameBuf(bp)
			ws.release(int64(len(m)))
			if err != nil {
				ws.Close(1006, "")
				return
			}
		case <-ping:
			if err := ws.WriteFrame(OpPing, nil); err != nil {
				ws.Close(1006, "")
				return
			}
		case <-ws.done:
			// Send and Close share qmu, so no more messages can arrive.
			// Drain accepted messages before Close writes the close frame.
			for {
				select {
				case m := <-ws.sendQ:
					bp, b := getFrameBuf(len(m))
					copy(b, m)
					err := ws.WriteFrame(OpText, b)
					putFrameBuf(bp)
					ws.release(int64(len(m)))
					if err != nil {
						return
					}
				default:
					return
				}
			}
		}
	}
}

// Send queues a text message without blocking. Over a byte budget or with
// a full queue it closes the connection (code 1008) and returns an error.
func (ws *Conn) Send(text string) error {
	ws.qmu.Lock()
	if ws.closed.Load() {
		ws.qmu.Unlock()
		return errors.New("WebSocket is closed")
	}
	n := int64(len(text))
	if !ws.budget.reserve(n) {
		ws.qmu.Unlock()
		ws.Close(1008, "send byte limit")
		return errors.New("WebSocket send byte limit exceeded")
	}
	if ws.sharedBudget != nil && !ws.sharedBudget.reserve(n) {
		ws.budget.used.Add(-n)
		ws.qmu.Unlock()
		ws.Close(1008, "flat send byte limit")
		return errors.New("WebSocket flat send byte limit exceeded")
	}
	select {
	case ws.sendQ <- text:
		ws.qmu.Unlock()
		return nil
	default:
		ws.release(n)
		ws.qmu.Unlock()
		ws.Close(1008, "send queue full")
		return errors.New("WebSocket send queue is full; the connection was closed")
	}
}

// Close sends a close frame after the queued messages (best effort), waits
// for the peer's close frame or end of stream, and closes the connection,
// once; code 1006 closes at once without a close frame. It never blocks.
// The whole close takes at most closeGrace. Done is closed when the
// connection is closed.
func (ws *Conn) Close(code int, reason string) { ws.CloseBy(code, reason, time.Time{}) }

// CloseBy is Close whose wait for the peer ends at the latest at deadline;
// the close frame is still sent first. A zero deadline is Close. On a
// connection that is already closing, whoever closed it, CloseBy keeps the
// first code and moves the end of the wait to deadline if that is earlier.
func (ws *Conn) CloseBy(code int, reason string, deadline time.Time) {
	if len(reason) > 123 {
		end := 123
		for end > 0 && !utf8.RuneStart(reason[end]) {
			end--
		}
		reason = reason[:end]
	}
	ws.waitBy(deadline)
	ws.onceEnd.Do(func() {
		ws.qmu.Lock()
		ws.endCode, ws.endWhy = code, reason
		ws.closed.Store(true)
		close(ws.done)
		ws.qmu.Unlock()
		go func() {
			defer close(ws.gone)
			if code != 1006 {
				t := time.AfterFunc(ws.grace, func() { ws.c.Close() }) // unblocks a stuck writer or a silent peer
				defer t.Stop()
				<-ws.writerDone
				p := make([]byte, 2, 125)
				binary.BigEndian.PutUint16(p, uint16(code))
				p = append(p, reason...)
				if ws.WriteFrame(OpClose, p) == nil {
					ws.linger()
				}
			}
			ws.c.Close()
		}()
	})
}

// waitBy moves the end of Close's wait to deadline if that is earlier; a
// wait already running takes it at once. A zero deadline changes nothing.
func (ws *Conn) waitBy(deadline time.Time) {
	if deadline.IsZero() {
		return
	}
	ws.dmu.Lock()
	defer ws.dmu.Unlock()
	if !ws.waitUntil.IsZero() && !deadline.Before(ws.waitUntil) {
		return
	}
	ws.waitUntil = deadline
	if ws.lingering {
		ws.c.SetReadDeadline(deadline)
	}
}

// linger waits, after this side's close frame, for the peer's close frame
// or the end of its stream (RFC 6455 sections 1.4, 5.5.1 and 7.1.1). It
// discards data frames and pongs and answers pings; the close grace timer
// bounds it, and so does CloseBy's deadline. It also ends once the peer has
// sent more than waitReadMax bytes, or when a pong cannot be written. Both directions stay open
// meanwhile, so a relay between the peers can still deliver its writes and
// the close frame. It returns at once when the owner's reader already read
// the peer's close frame. When the stream position is lost, or the peer
// broke the protocol (lost), it discards bytes without reading them as
// frames until the end of the stream (section 7.1.7).
func (ws *Conn) linger() {
	ws.c.SetReadDeadline(time.Now()) // a ReadMessage in progress returns
	ws.rsem <- struct{}{}
	defer func() { <-ws.rsem }()
	if ws.peerClosed {
		return
	}
	ws.dmu.Lock()
	ws.lingering = true
	ws.c.SetReadDeadline(ws.waitUntil) // zero: the close grace bounds the rest
	ws.dmu.Unlock()
	if ws.lost {
		io.Copy(io.Discard, io.LimitReader(ws.br, waitReadMax))
		return
	}
	cut := ws.cut // a frame the owner's read left part way
	ws.cut = nil
	left := int64(waitReadMax)
	for {
		op, bp, p, err := ws.skipFrame(cut, &left)
		cut = nil
		if err == nil && op == OpPing {
			err = ws.WriteFrame(OpPong, p) // a pong that cannot go out ends the wait
		}
		if bp != nil {
			putFrameBuf(bp)
		}
		if err != nil || op == OpClose {
			return
		}
	}
}

// skipFrame reads one frame, or the rest of the frame cut describes, and
// discards a data frame's payload. A control frame's payload (at most 125
// bytes, unmasked) comes back in a pooled buffer for a pong; the caller
// returns bp. Every byte it reads is charged to left, headers and control
// frames included; it fails with errWaitLimit before reading past it. It
// checks only a control frame's length: it only finds where frames end, so a
// frame that breaks the masking, reserved-bit or fragmentation rules is
// still handled as the kind its opcode names.
func (ws *Conn) skipFrame(cut *cutFrame, left *int64) (op byte, bp *[]byte, payload []byte, err error) {
	var h [14]byte
	hn, read, prefix := 0, uint64(0), []byte(nil)
	if cut != nil {
		h, hn, read, prefix = cut.hdr, cut.hn, cut.read, cut.ctrl[:cut.cn]
	}
	need := func(n int) error {
		if hn >= n {
			return nil
		}
		if *left -= int64(n - hn); *left < 0 {
			return errWaitLimit
		}
		_, err := io.ReadFull(ws.br, h[hn:n])
		hn = n
		return err
	}
	if err = need(2); err != nil {
		return
	}
	op = h[0] & 0x0F
	l, off := uint64(h[1]&0x7F), 2
	switch l {
	case 126:
		if err = need(4); err != nil {
			return
		}
		l, off = uint64(binary.BigEndian.Uint16(h[2:4])), 4
	case 127:
		if err = need(10); err != nil {
			return
		}
		l, off = binary.BigEndian.Uint64(h[2:10]), 10
	}
	masked := h[1]&0x80 != 0
	if masked {
		if err = need(off + 4); err != nil {
			return
		}
	}
	if op >= OpClose {
		if l > 125 {
			return op, nil, nil, errors.New("websocket: bad control frame")
		}
		if *left -= int64(int(l) - len(prefix)); *left < 0 {
			return op, nil, nil, errWaitLimit
		}
		bp, payload = getFrameBuf(int(l))
		copy(payload, prefix)
		if _, err = io.ReadFull(ws.br, payload[len(prefix):]); err != nil {
			return
		}
		if masked {
			for i := range payload {
				payload[i] ^= h[off+(i&3)]
			}
		}
		return
	}
	if l -= read; l > uint64(*left) {
		return op, nil, nil, errWaitLimit
	}
	for *left -= int64(l); l > 0; {
		n := int(min(l, 1<<30))
		if _, err = ws.br.Discard(n); err != nil {
			return
		}
		l -= uint64(n)
	}
	return
}

// Abort closes the transport immediately, discarding queued messages. Unlike
// Close it also interrupts a graceful close already in progress.
func (ws *Conn) Abort() {
	ws.c.Close()
	ws.Close(1006, "")
}

// CloseStatus returns the code and reason this side closed with; code 0
// means Close has not been called.
func (ws *Conn) CloseStatus() (code int, reason string) {
	ws.qmu.Lock()
	defer ws.qmu.Unlock()
	return ws.endCode, ws.endWhy
}

// Done is closed once Close has closed the connection.
func (ws *Conn) Done() <-chan struct{} { return ws.gone }

// Dial is a minimal client for tests and probes. dial opens the transport;
// the client has no read deadline and sends no pings. Its writer goroutine
// runs until Close, or until ReadMessage returns any error other than a
// timeout between messages.
func Dial(ctx context.Context, dial func(ctx context.Context) (net.Conn, error), host, path string) (*Conn, error) {
	c, err := dial(ctx)
	if err != nil {
		return nil, err
	}
	var k [16]byte
	rand.Read(k[:])
	key := base64.StdEncoding.EncodeToString(k[:])
	req := "GET " + path + " HTTP/1.1\r\nHost: " + host + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: " + key + "\r\nSec-WebSocket-Version: 13\r\n\r\n"
	if _, err := c.Write([]byte(req)); err != nil {
		c.Close()
		return nil, err
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		c.Close()
		return nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("Sec-WebSocket-Accept") != AcceptKey(key) {
		c.Close()
		return nil, fmt.Errorf("websocket handshake failed: %s", resp.Status)
	}
	ws := newConn(c, br, true)
	go ws.writer()
	return ws, nil
}
