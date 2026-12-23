package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	"modernc.org/sqlite"

	"github.com/gosuda/flats/internal/sqliteuri"
)

// maxHold bounds how long one try of rule 15 holds the write lock of flats.db
// before it ends. maxTries holds of maxHold must stay a second below the busy
// timeout of the host's own transactions (store.BusyTimeout), so that a write of
// the host that waits through all of them does not fail.
const maxHold = time.Second

// pagesPerStep is how many pages one step of the backup API copies between two
// checks for an interrupt (rule 15, step 5).
const pagesPerStep = 256

// pinnedSuffix names the temporary file that holds the copy of a member of the
// group until its snapshot is made (rule 4).
const pinnedSuffix = ".pinned"

// groupHooks are the test hooks of the group of rule 15. They are zero in
// production.
type groupHooks struct {
	afterLock    func()                          // after step 2 took the write lock
	afterPin     func(rel string)                // after the read transaction of rel started, inside the hold
	afterRelease func()                          // after step 4 of a try that pinned the group
	afterEnd     func()                          // after a try that ended was released
	inCopy       func(rel string, remaining int) // after each page step of step 5, with the pages left to copy
	now          func() time.Time                // the clock of the hold
	pagesPerStep int32                           // the pages of one step of the backup API
}

func (h *groupHooks) clock() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

func (h *groupHooks) stepPages() int32 {
	if h.pagesPerStep > 0 {
		return h.pagesPerStep
	}
	return pagesPerStep
}

// member is a database of the group of rule 15 with its read-only connection.
type member struct {
	rel, kind string
	db        *sql.DB
	conn      *sql.Conn
	inTx      bool // a transaction is open on conn
}

// tryEnd is why a try of rule 15 ended before every read transaction started:
// a member that was busy, the write lock that step 2 could not take, or the
// bound of the hold. The backup fails with it, and the rerun advice, when the
// third try ends this way.
type tryEnd struct {
	busy *member // the member that was busy, or nil
	err  error
}

func (e *tryEnd) Error() string { return e.err.Error() }

var errHold = errors.New("snapshot flats.db: the snapshots of flats.db and its outbox databases did not start within one second of taking its write lock")

// snapshotGroup snapshots flats.db and the outbox databases in items so that no
// import happens between them (rule 15). Their read transactions start while the
// command holds the write lock of flats.db, each member is copied from its read
// transaction into a temporary file, and the snapshot is made from that file.
// With no outbox database there is nothing to pair, and flats.db is snapshotted
// as any other database.
func (c *copier) snapshotGroup(items []dbEntry) error {
	if len(items) == 0 {
		return c.snapshotDB(nameFlatsDB, KindFlats)
	}
	// SQLite opens a file that the process may not write read-only, and BEGIN IMMEDIATE of step 2 then holds
	// no lock (rule 15). The preflight checked this too; the permission can change during the copy. The check
	// runs while the command has no connection to flats.db open (rule 11): on Unix, closing a file drops every
	// lock that the process holds on it, including the shared lock of a reader of step 1. A flats.db that is
	// gone is looked for as rule 8 says.
	if err := c.tries(nameFlatsDB, KindFlats, func() error { return checkWritable(c.src(nameFlatsDB)) }); err != nil {
		return err
	}
	ms := make([]*member, 0, len(items)+1)
	defer func() {
		for _, m := range ms {
			m.close()
		}
	}()
	// Step 1. flats.db first: its connection, which has read, stays open until the lock connection is
	// closed, so that the close does not checkpoint the flats.db of a stopped host (rule 11).
	for _, d := range append([]dbEntry{{nameFlatsDB, KindFlats}}, items...) {
		m, err := c.openMember(d)
		if err != nil {
			return err
		}
		ms = append(ms, m)
	}
	if err := c.pinGroup(ms); err != nil {
		return err
	}
	if err := c.copyGroup(ms); err != nil {
		return err
	}
	for _, m := range ms {
		if err := c.snapshotFromCopy(m.rel, m.kind); err != nil {
			return err
		}
	}
	return nil
}

// openMember opens a read-only connection to the database of d and reads its
// schema, under the tries of rules 4 and 8 (rule 15, step 1). The connection
// then waits for no lock, so that a read transaction of step 3 starts at once
// or not at all.
func (c *copier) openMember(d dbEntry) (*member, error) {
	var m *member
	err := c.tries(d.rel, d.kind, func() error {
		db, err := sql.Open("sqlite", sqliteuri.File(c.src(d.rel))+readOnly(c.busy))
		if err != nil {
			return err
		}
		db.SetMaxOpenConns(1)
		conn, err := db.Conn(c.ctx)
		if err != nil {
			db.Close()
			return err
		}
		next := &member{rel: d.rel, kind: d.kind, db: db, conn: conn}
		if err = next.read(c.ctx); err == nil {
			_, err = conn.ExecContext(c.ctx, `PRAGMA busy_timeout = 0`)
		}
		if err != nil {
			next.close()
			return err
		}
		m = next
		return nil
	})
	return m, err
}

// read reads the schema of the member. Outside a transaction the read ends at
// once; inside one it starts the read transaction.
func (m *member) read(ctx context.Context) error {
	var n int
	return m.conn.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema`).Scan(&n)
}

// pin starts the read transaction of the member (rule 15, step 3).
func (m *member) pin(ctx context.Context) error {
	if _, err := m.conn.ExecContext(ctx, `BEGIN`); err != nil {
		return err
	}
	m.inTx = true
	return m.read(ctx)
}

// end ends the transaction of the member, if one is open. It runs after an
// interrupt too, so it does not use the context of the run.
func (m *member) end() {
	if m.inTx {
		m.conn.ExecContext(context.Background(), `ROLLBACK`)
		m.inTx = false
	}
}

func (m *member) close() {
	if m.conn != nil {
		m.end()
		m.conn.Close()
		m.conn = nil
	}
	if m.db != nil {
		m.db.Close()
		m.db = nil
	}
}

// readAgain reads a member that was busy, outside the lock and with the busy
// timeout, so that its read transaction can start at once in the next try. A
// member that is still busy ends that try.
func (c *copier) readAgain(m *member) error {
	wait := strconv.FormatInt(c.busy.Milliseconds(), 10)
	_, err := m.conn.ExecContext(c.ctx, `PRAGMA busy_timeout = `+wait)
	if err == nil {
		err = m.read(c.ctx)
	}
	if _, rerr := m.conn.ExecContext(context.Background(), `PRAGMA busy_timeout = 0`); err == nil {
		err = rerr
	}
	if err == nil {
		return nil
	}
	err = fmt.Errorf("snapshot %s: %w", m.rel, err)
	if isBusy(err) {
		return &tryEnd{busy: m, err: err}
	}
	return err
}

// pinGroup starts the read transaction of every member while the command holds
// the write lock of flats.db (rule 15, steps 2 to 4), in up to maxTries tries.
// When a try ends, it releases the lock and ends every read transaction before
// anything else. An interrupt ends the backup without another try.
func (c *copier) pinGroup(ms []*member) error {
	var busy *member
	for try := 1; ; try++ {
		var err error
		if busy != nil {
			err = c.readAgain(busy)
		}
		if err == nil {
			err = c.pinOnce(ms)
		}
		if err == nil {
			if c.afterRelease != nil {
				c.afterRelease()
			}
			return nil
		}
		for _, m := range ms {
			m.end()
		}
		if c.afterEnd != nil {
			c.afterEnd()
		}
		if ctxErr := c.ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		var end *tryEnd
		if !errors.As(err, &end) {
			return err
		}
		if try == maxTries {
			return &RerunError{end.err}
		}
		c.addRetry()
		busy = end.busy
	}
}

// pinOnce is one try of steps 2 to 4. It waits for nothing while it holds the
// lock: a read transaction that cannot start at once, and a hold that reaches
// maxHold, end the try. The lock is released when it returns.
func (c *copier) pinOnce(ms []*member) error {
	lock, err := lockForWrites(c.ctx, c.src(nameFlatsDB), c.busy)
	if err != nil {
		err = fmt.Errorf("snapshot %s: the write lock of %s: %w", nameFlatsDB, nameFlatsDB, err)
		if isBusy(err) {
			return &tryEnd{err: err}
		}
		return err
	}
	defer lock.release()
	locked := c.clock()
	if c.afterLock != nil {
		c.afterLock()
	}
	for _, m := range ms {
		if err := c.ctx.Err(); err != nil {
			return err
		}
		if c.clock().Sub(locked) >= maxHold {
			return &tryEnd{err: errHold}
		}
		if err := m.pin(c.ctx); err != nil {
			err = fmt.Errorf("snapshot %s: %w", m.rel, err)
			if isBusy(err) {
				return &tryEnd{busy: m, err: err}
			}
			return err
		}
		if c.afterPin != nil {
			c.afterPin(m.rel)
		}
	}
	return nil
}

// checkWritable reports whether the process may open the file at path for
// writing.
func checkWritable(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return f.Close()
}

// writeLock is the write lock of flats.db that a try of rule 15 holds, on a
// read-write connection of its own.
type writeLock struct {
	db   *sql.DB
	conn *sql.Conn
}

// lockForWrites takes the write lock of the database at path, waiting up to
// busy for it.
func lockForWrites(ctx context.Context, path string, busy time.Duration) (*writeLock, error) {
	db, err := sql.Open("sqlite", sqliteuri.File(path)+"?mode=rw&_pragma=busy_timeout("+strconv.FormatInt(busy.Milliseconds(), 10)+")")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err == nil {
		if _, err = conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
			conn.Close()
		}
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return &writeLock{db: db, conn: conn}, nil
}

// release ends the lock without a write and closes its connection (rule 15,
// step 4). It runs after an interrupt too, so it does not use the context of
// the run.
func (l *writeLock) release() {
	l.conn.ExecContext(context.Background(), `ROLLBACK`)
	l.conn.Close()
	l.db.Close()
}

// copyGroup copies every member at once from its read transaction into its
// temporary file, and ends each read transaction when its copy is done (rule
// 15, step 5). The first failure stops the other copies.
func (c *copier) copyGroup(ms []*member) error {
	ctx, cancel := context.WithCancel(c.ctx)
	defer cancel()
	errs := make([]error, len(ms))
	var wg sync.WaitGroup
	for i, m := range ms {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if errs[i] = c.copyPinned(ctx, m); errs[i] != nil {
				cancel()
			}
		}()
	}
	wg.Wait()
	if err := c.ctx.Err(); err != nil {
		return err
	}
	for _, err := range errs { // a copy that the first failure stopped reports the cancel
		if err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
	}
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// copyPinned copies the pinned state of m with SQLite's backup API into its
// temporary file, which it writes without a sync and without a journal, because
// nothing reads it after a crash. It then ends the read transaction and closes
// the connection of m.
func (c *copier) copyPinned(ctx context.Context, m *member) error {
	defer m.close()
	tmp := c.dst(m.rel) + pinnedSuffix
	if err := createEmpty(tmp); err != nil { // the backup API would create it with the default mode
		return fmt.Errorf("snapshot %s: %w", m.rel, err)
	}
	err := m.conn.Raw(func(dc any) error {
		src, ok := dc.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("the SQLite driver has no backup API")
		}
		b, err := src.NewBackup(sqliteuri.File(tmp) + "?_pragma=synchronous(OFF)&_pragma=journal_mode(OFF)")
		if err != nil {
			return err
		}
		for {
			more, err := b.Step(c.stepPages())
			if err != nil {
				b.Finish()
				return err
			}
			if c.inCopy != nil {
				c.inCopy(m.rel, b.Remaining())
			}
			if !more {
				return b.Finish()
			}
			if err := ctx.Err(); err != nil {
				b.Finish()
				return err
			}
		}
	})
	if err != nil {
		os.Remove(tmp)
		return fmt.Errorf("snapshot %s: %w", m.rel, err)
	}
	return nil
}

// snapshotFromCopy makes the snapshot of rel from its temporary file, which it
// opens immutable, so that no -wal or -shm appears beside it, and removes the
// file (rules 4 and 15, step 5).
func (c *copier) snapshotFromCopy(rel, kind string) error {
	tmp, dst := c.dst(rel)+pinnedSuffix, c.dst(rel)
	defer os.Remove(tmp)
	if err := vacuumInto(c.ctx, tmp, "?mode=ro&immutable=1", dst); err != nil {
		return fmt.Errorf("snapshot %s: %w", rel, err)
	}
	if err := c.recordSnapshot(rel, kind, dst); err != nil {
		return fmt.Errorf("snapshot %s: %w", rel, err)
	}
	return nil
}
