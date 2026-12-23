package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver

	"github.com/gosuda/flats/internal/sqliteuri"
)

// snapshotDB copies the database rel as a snapshot made with VACUUM INTO from a
// read-only connection (rule 4), under the tries of rules 4 and 8. It does no
// more than the snapshot: the sync and the hash of a snapshot wait for
// sealDatabases.
func (c *copier) snapshotDB(rel, kind string) error {
	src, dst := c.src(rel), c.dst(rel)
	return c.tries(rel, kind, func() error {
		if err := vacuumInto(c.ctx, src, readOnly(c.busy), dst); err != nil {
			return err
		}
		return c.recordSnapshot(rel, kind, dst)
	})
}

// tries runs op on the database rel until it succeeds. When the file is gone it
// waits and looks again, and when op finds the database busy it runs op again,
// up to maxTries times each (rules 4 and 8). A preview that is gone is skipped
// instead, and op is not run again.
func (c *copier) tries(rel, kind string, op func() error) error {
	src := c.src(rel)
	gone, busy := 0, 0
	for {
		if err := c.ctx.Err(); err != nil {
			return err
		}
		if _, err := os.Stat(src); errors.Is(err, fs.ErrNotExist) {
			if kind == KindPreview {
				c.skipLocked(rel, "gone while it was copied")
				return nil
			}
			if gone++; gone >= maxTries {
				return &RerunError{fmt.Errorf("%s is gone", rel)}
			}
			time.Sleep(vanishPause)
			continue
		}
		err := op()
		switch {
		case err == nil:
			return nil
		case isBusy(err) && busy+1 < maxTries:
			busy++
			c.addRetry()
		case kind == KindPreview && !fileExists(src):
			c.skipLocked(rel, "gone while it was copied")
			return nil
		default:
			return snapshotError(rel, err)
		}
	}
}

// snapshotError is the failure of the snapshot of rel. A database that stays
// busy is a failure that a second run can clear (rule 30).
func snapshotError(rel string, err error) error {
	err = fmt.Errorf("snapshot %s: %w", rel, err)
	if isBusy(err) {
		return &RerunError{err}
	}
	return err
}

// recordSnapshot runs the sheet check on the snapshot dst of a sheet.db, then
// records the snapshot of rel for the manifest.
func (c *copier) recordSnapshot(rel, kind, dst string) error {
	var refusal string
	if kind == KindSheet {
		var err error
		if refusal, err = sheetRefusal(c.ctx, dst); err != nil {
			return err
		}
	}
	mp := manifestPath(rel)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dbs[mp] = kind
	if refusal != "" {
		c.refused[mp] = refusal
	} else {
		delete(c.refused, mp)
	}
	delete(c.files, mp) // sealDatabases hashes the snapshot once the last one is made
	if c.afterSnap != nil {
		c.afterSnap(rel)
	}
	return nil
}

func (c *copier) addRetry() {
	c.mu.Lock()
	c.retries++
	c.mu.Unlock()
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func isBusy(err error) bool {
	s := err.Error()
	return strings.Contains(s, "database is locked") || strings.Contains(s, "SQLITE_BUSY")
}

func (c *copier) skipLocked(rel, reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.skip(rel, reason)
}

// sheetRefusal runs the sheet check on the snapshot of a sheet.db and returns
// why it refuses it, or "" when it passes. A host refuses such a database as
// well, so the copy keeps it as it is, and no later step reads its rows
// (rule 4).
func sheetRefusal(ctx context.Context, path string) (string, error) {
	err := preflightSheet(ctx, path)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	if err != nil {
		return err.Error(), nil
	}
	return "", nil
}

// vacuumInto writes a snapshot of the database src to the new file dst, which it
// creates with mode 0600 first: VACUUM INTO accepts an empty file. query holds
// the parameters of the connection to src (readOnly, or immutable for the copy
// of a member of the group of rule 15).
func vacuumInto(ctx context.Context, src, query, dst string) error {
	// It does not register the collation of a notebook database: Run does that before it starts a goroutine,
	// because the driver's table of collations is not safe against a registration that overlaps an open.
	if err := createEmpty(dst); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", sqliteuri.File(src)+query)
	if err != nil {
		os.Remove(dst)
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, dst); err != nil {
		os.Remove(dst)
		return err
	}
	return nil
}

// readOnly is the query of a read-only connection that waits up to busy for a
// lock.
func readOnly(busy time.Duration) string {
	return "?mode=ro&_pragma=busy_timeout(" + strconv.FormatInt(busy.Milliseconds(), 10) + ")"
}

// createEmpty replaces the file at p by an empty one of mode 0600, creating its
// folder.
func createEmpty(p string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	return f.Close()
}

// sealDatabases makes every snapshot durable and records its size and hash. It
// runs after the last snapshot, so that its time does not lengthen the window
// between two snapshots.
func (c *copier) sealDatabases() error {
	mps := make([]string, 0, len(c.dbs))
	for mp := range c.dbs {
		mps = append(mps, mp)
	}
	sort.Strings(mps)
	for _, mp := range mps {
		p := filepath.Join(c.root, filepath.FromSlash(mp))
		out, err := os.OpenFile(p, os.O_RDWR, 0)
		if err != nil {
			return err
		}
		err = out.Sync()
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		f, err := hashFile(p)
		if err != nil {
			return err
		}
		f.Path = mp
		c.files[mp] = f
	}
	return nil
}
