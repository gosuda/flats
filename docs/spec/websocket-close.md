# WebSocket closing handshake

Status: implemented.

## Summary

Flats closes every WebSocket it serves with the RFC 6455 closing handshake:
the sockets of server flats, documents, boards and notebooks. When Flats
closes a socket with a status code, it sends its Close frame and keeps the
connection open until the peer answers or ends the connection, for at most
2 seconds. A visitor behind a proxy, including the host's own proxy to a
server flat's worker, then receives the code and reason, because the
proxy's writes to Flats keep succeeding while the Close frame is on its way.

## Behavior

1. When Flats closes a WebSocket with a status code, it sends one Close frame
   with that code and reason after the messages it already accepted for
   sending. It sends no data message after the Close frame.
2. After its Close frame, Flats keeps reading the connection until the peer's
   Close frame arrives, the peer ends its stream, a read fails, or 2 seconds
   have passed since the close began. Then it closes the connection. It does
   not shut down its sending side before that. When the Close frame cannot be
   written, because the write fails or times out, Flats closes the
   connection at once.
3. While it waits, Flats discards data frames, answers pings and ignores
   pongs. A frame that is arriving when the close begins is finished during
   the wait: discarded if it carries data, answered if it is a ping, and the
   end of the wait if it is the peer's Close frame. Flats does not keep the
   content type waiting for the rest of it. The same holds for a frame that
   Flats reads after the close began but before its wait started: a ping is
   answered, and the peer's Close frame ends the wait at once.
   Nothing Flats reads after the close began reaches the content type: a
   board or notebook does not apply it, and a server flat's `message`
   callback does not run for it. That includes the end of a message whose
   first part was read before the close began.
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
6. When the close follows a protocol error by the peer, a failed read, or a
   message over the size limit that Flats refused (1009), the stream position
   is lost: Flats discards what arrives without reading it as frames, a
   Close frame included, until the peer ends its stream or the 2 seconds have
   passed. A protocol error that Flats reads after the close began but before
   its wait started does the same. In the wait itself Flats only finds where
   frames end: it does not check masking, reserved bits, opcodes or
   fragmentation. A frame that breaks those rules is handled as the kind its
   opcode names: a ping still gets its pong, a Close frame ends the wait, and
   any other frame is discarded. A control frame longer than 125 bytes during
   the wait ends the wait at once, without an answer.
7. Messages the content type sent before the close began go out before the
   Close frame, in their order, if the peer takes them within the 2 seconds.
   Messages the peer does not take in time are dropped with the connection.
   A send after the close began fails and sends nothing; in a server flat,
   `send()` after `close()` throws.
8. The 2 seconds cover the whole close: the queued messages, the Close frame
   and the wait. A closing connection still counts toward the limits that
   count closing sockets, such as the 256 connections per running version of
   a server flat.
9. A close without a status code (1006: a failed write, an aborted
   connection or a connection that already ended) closes the connection at
   once, with no Close frame and no wait. Aborting a connection also ends a
   wait in progress.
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

## Open questions

None.
