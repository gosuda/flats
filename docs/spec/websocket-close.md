# WebSocket closing handshake

Status: implemented.

## Summary

Flats closes every WebSocket it serves with the RFC 6455 closing handshake:
the sockets of server flats, documents, boards, notebooks and sheets. When
Flats closes a socket with a status code, it sends its Close frame and keeps
the connection open until the peer answers or ends the connection, for at
most 2 seconds. A visitor behind a proxy, including the host's own proxy to a
server flat's worker, then receives the code and reason, because the
proxy's writes to Flats keep succeeding while the Close frame is on its way.

## Behavior

1. When Flats closes a WebSocket with a status code, it sends one Close frame
   with that code and reason after the messages it already accepted for
   sending. It sends no data message after the Close frame.
2. After its Close frame, Flats keeps reading the connection until the peer's
   Close frame arrives, the peer ends its stream, a read fails, or 2 seconds
   have passed since the close began. Then it closes the connection. It does
   not shut down its sending side before that. The wait also ends at once when
   the peer has sent more than 4 MiB during it, counting every frame with its
   header, or when a pong to the peer's ping cannot be written. When the Close
   frame cannot be written, because the write fails or times out, Flats closes
   the connection at once.
3. While it waits, Flats discards data frames, answers pings and ignores
   pongs. A frame that is arriving when the close begins is finished during
   the wait: discarded if it carries data, answered if it is a ping, and the
   end of the wait if it is the peer's Close frame. Flats does not keep the
   content type waiting for the rest of it. The same holds for a frame that
   Flats reads after the close began but before its wait started: a ping is
   answered, and the peer's Close frame ends the wait at once.
   Nothing Flats reads after the close began reaches the content type: a
   board, notebook or sheet does not apply it, and a server flat's
   `message` callback does not run for it. That includes the end of a
   message whose first part was read before the close began.
4. A message that Flats had already read from the connection when the close
   began can still reach the content type after it. In a server flat,
   `message` then runs with `readyState` 2 for a message that was waiting in
   the host's queue when the flat called `close()`. A message that had
   arrived but that Flats had not read yet is dropped like a later one.
5. When the peer sent its Close frame first, Flats answers with its own and
   closes the connection at once. After both Close frames, and when the 2
   seconds end, Flats closes the connection without first reading to the end
   of the peer's stream. If the peer sent bytes that Flats has not read,
   Flats's own system can answer them with a reset, and a peer that has not
   read everything Flats sent can then lose it.
6. When the close follows a protocol error by the peer (1002) or a failed
   read, Flats stops reading what arrives as frames (RFC 6455 section
   7.1.7): it discards it, a Close frame included, until the peer ends its
   stream, 4 MiB have arrived or the 2 seconds have passed. A protocol
   error that Flats reads after the close began but before its wait
   started does the same. A message over the size limit that Flats refused
   (1009), and a read that timed out between two frames of a message, leave
   the stream position known: Flats skips the rest of a refused frame and
   then reads frames as in item 3, so the peer's Close frame ends the wait.
   When the rest of a refused frame is longer than what the wait reads
   (item 2), the wait ends at once without reading it; when a refused
   message goes on in further frames, the wait reads them up to its limit
   and then ends. Either way Flats closes the connection with what the peer
   sent unread, and the peer can see the connection reset instead of the
   1009. In the wait itself Flats only finds where frames end: it does not
   check masking, reserved bits, opcodes or fragmentation. A frame that
   breaks those rules is handled as the kind its opcode names: a ping still
   gets its pong, a Close frame ends the wait, and any other frame is
   discarded. A control frame longer than 125 bytes during the wait ends the
   wait at once, without an answer.
7. Messages the content type sent before the close began go out before the
   Close frame, in their order, if the peer takes them within the 2 seconds.
   Messages the peer does not take in time are dropped with the connection.
   A send after the close began fails and sends nothing; in a server flat,
   `send()` after `close()` throws.
8. The 2 seconds cover the whole close: the queued messages, the Close
   frame and the wait. A connection counts toward its connection limit
   until its close has ended: the 256 connections per running version of a
   server flat, and the 64 Private and 256 Public connections of a board,
   a notebook or a sheet. A socket that Flats refuses after the upgrade,
   such as one whose first message is not a valid hello, keeps its place
   for up to 2 seconds.
9. A close without a status code (1006: a failed write, an aborted
   connection or a connection that already ended) closes the connection at
   once, with no Close frame and no wait. Aborting a connection also ends a
   wait in progress. When a notebook or a sheet loses its Public route or
   stops, Flats aborts its Public sockets, those still waiting for the peer
   included.
10. The owner learns of the close without waiting for the peer's answer. A
    server flat's `close` callback is queued at the latest when the Close
    frame has been sent, or when the connection closed because the Close
    frame could not be sent. `closeCode` and `closeReason` are the code and
    reason Flats sent, or the peer's when the peer's Close frame arrived
    first. One exception predates this spec: a Public connection of the
    built-in docs app (which keeps separate Public pools) whose reader is
    waiting for its rate limit when the close begins, and whose connection
    closes before that rate wait ends, gets its `close` callback only when
    the connection has closed, at most 2 seconds later, with `closeCode` 1006
    and no reason. When the rate wait ends first, the message it held is
    delivered (item 4) and the callback carries the code Flats sent.
11. The rules are the same on every platform. Where a Unix socket misses the
    end of its stream (Windows), the wait ends at the 2 seconds.
12. When a server flat's worker stops (a stop, a redeploy or the host's
    shutdown), it first lets the HTTP requests in flight finish, for at most
    2 seconds from the start of the stop. It then closes every WebSocket
    with 1001. The wait for each peer's Close frame ends at the latest when
    those 2 seconds end, also for a socket whose close began earlier; a
    socket whose Close frame goes out later closes right after it. Two
    things can still make a stop longer, as before this spec: a WebSocket
    callback that is still running, and a socket whose peer stopped reading
    while Flats still had messages for it, which can keep it for up to 2
    seconds more.

## Open questions

None.
