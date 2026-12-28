package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// holdWriteLock takes the write lock of the database at path through a
// connection of its own, as flats backup does, and returns the function that
// releases it. The test's cleanup releases it too.
func holdWriteLock(t *testing.T, path string) (release func()) {
	t.Helper()
	ctx := context.Background()
	db, err := sql.Open("sqlite", fileURI(path)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		conn.Close()
		db.Close()
		t.Fatal(err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			conn.ExecContext(ctx, `ROLLBACK`)
			conn.Close()
			db.Close()
		})
	}
	t.Cleanup(release)
	return release
}

// An import reads the state of the flat and then writes its cursor. While
// another connection holds the write lock, it waits for the lock and commits
// after the release; a transaction that began deferred would fail at its
// first write.
func TestContentTxWaitsForTheWriteLockOfAnotherConnection(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "f.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Now().UTC()
	if err := s.CreateFlat(ctx, Flat{Slug: "pad", Name: "pad", Visibility: Private, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.ContentTx(ctx, "pad", func(tx *ContentTx) error { return tx.InitReadyState(ctx, "board") }); err != nil {
		t.Fatal(err)
	}

	release := holdWriteLock(t, path)
	done := make(chan error, 1)
	go func() {
		done <- s.ContentTx(ctx, "pad", func(tx *ContentTx) error {
			if _, err := tx.State(ctx); err != nil {
				return err
			}
			return tx.SetImport(ctx, "board-store", 7)
		})
	}()
	select {
	case err := <-done:
		t.Fatalf("the import returned while another connection held the write lock: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	release()
	if err := <-done; err != nil {
		t.Fatalf("the import after the release: %v", err)
	}
	st, err := s.ContentState(ctx, "pad")
	if err != nil {
		t.Fatal(err)
	}
	if st.ImportStore != "board-store" || st.ImportSeq != 7 {
		t.Fatalf("cursor = %q/%d, want board-store/7", st.ImportStore, st.ImportSeq)
	}
}

// AutopilotSync only reads, so it does not wait for the write lock of another
// connection. The busy timeout ends a wait, so a store that waited fails here.
func TestAutopilotSyncReadsWhileAnotherConnectionHoldsTheWriteLock(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "f.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	release := holdWriteLock(t, path)
	defer release()
	if _, _, err := s.AutopilotSync(ctx); err != nil {
		t.Fatalf("AutopilotSync while another connection holds the write lock: %v", err)
	}
}
