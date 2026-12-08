package board

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/sqliteuri"
)

// refusesStore fails unless err refuses a board.db in the given state ("is
// missing" or "is empty") for a cursor at seq, and says what to restore.
func refusesStore(t *testing.T, err error, state string, seq int64) {
	t.Helper()
	var be *Error
	if !errors.As(err, &be) || be.Category != CategoryUnavailable {
		t.Fatalf("refusal = %v", err)
	}
	for _, want := range []string{dbName, state, fmt.Sprintf("through %d", seq), "restore both from one backup"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q lacks %q", err, want)
		}
	}
}

// outboxRows counts the entries in the outbox of the board.db in dir.
func outboxRows(t *testing.T, dir string) int {
	t.Helper()
	db, err := sql.Open("sqlite", sqliteuri.File(filepath.Join(dir, dbName)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM outbox`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestOpenRefusesMissingStoreWithImportCursor pins that Open creates no
// board.db for a flat that has an import cursor, and that the refusal changes
// nothing on disk: no store file appears, and a -wal beside the missing file
// keeps its bytes.
func TestOpenRefusesMissingStoreWithImportCursor(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "board")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	core := newFakeCore(filepath.Dir(dir))
	opts := Options{Slug: "plan", Title: "Plan", tickEvery: time.Hour}
	in, created, err := Open(dir, core, opts)
	if err != nil || !created {
		t.Fatalf("create: %v %v", created, err)
	}
	id := in.StoreID()
	in.Stop()

	store := filepath.Join(dir, dbName)
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(store + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	left := []byte("commits of the store that is gone")
	if err := os.WriteFile(store+"-wal", left, 0o600); err != nil {
		t.Fatal(err)
	}
	withCursor := opts
	withCursor.ImportStore, withCursor.ImportSeq = id, 1
	for range 3 {
		in, _, err := Open(dir, core, withCursor)
		if err == nil {
			in.Stop()
			t.Fatal("a missing store opened for a flat with a cursor")
		}
		refusesStore(t, err, "is missing", 1)
		if _, err := os.Stat(store); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the refusal left a store file: %v", err)
		}
		if got, err := os.ReadFile(store + "-wal"); err != nil || !bytes.Equal(got, left) {
			t.Fatalf("the refusal changed the -wal beside the missing store: %q %v", got, err)
		}
	}

	if err := os.Remove(store + "-wal"); err != nil {
		t.Fatal(err)
	}
	in, created, err = Open(dir, core, opts)
	if err != nil || !created {
		t.Fatalf("create with no cursor: %v %v", created, err)
	}
	in.Stop()
}

// TestOpenRefusesEmptyStoreWithImportCursor pins that Open does not
// initialize a board.db that exists and holds nothing for a flat that has an
// import cursor, however often it is asked, and that the same file is
// initialized for a flat with no cursor.
func TestOpenRefusesEmptyStoreWithImportCursor(t *testing.T) {
	for _, tc := range []struct {
		name string
		make func(t *testing.T, store string)
	}{
		{"a file of zero bytes", func(t *testing.T, store string) {
			if err := os.WriteFile(store, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"a schema with no store id", func(t *testing.T, store string) {
			db, created, err := openStore(store)
			if err != nil || !created {
				t.Fatalf("openStore: %v %v", created, err)
			}
			db.close()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "board")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			tc.make(t, filepath.Join(dir, dbName))
			core := newFakeCore(filepath.Dir(dir))
			opts := Options{Slug: "plan", Title: "Plan", tickEvery: time.Hour}
			withCursor := opts
			withCursor.ImportStore, withCursor.ImportSeq = "the-store-that-is-gone", 3
			for range 3 {
				in, _, err := Open(dir, core, withCursor)
				if err == nil {
					in.Stop()
					t.Fatal("an empty store opened for a flat with a cursor")
				}
				refusesStore(t, err, "is empty", 3)
				if n := outboxRows(t, dir); n != 0 {
					t.Fatalf("a refused open recorded %d outbox entries", n)
				}
			}
			in, created, err := Open(dir, core, opts)
			if err != nil || !created {
				t.Fatalf("create with no cursor: %v %v", created, err)
			}
			in.Stop()
		})
	}
}
