package notebook

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// refusesStore fails unless err refuses a notebook.db in the given state ("is
// missing" or "is empty") for a cursor at seq, and says what to restore.
func refusesStore(t *testing.T, err error, state string, seq int64) {
	t.Helper()
	if err == nil {
		t.Fatalf("a store that %s opened for a flat with a cursor", state)
	}
	for _, want := range []string{dbName, state, fmt.Sprintf("through %d", seq), "restore both from one backup"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q lacks %q", err, want)
		}
	}
}

// outboxRows counts the entries in the outbox of the notebook.db in dir.
func outboxRows(t *testing.T, dir string) int {
	t.Helper()
	s, _, err := openStore(filepath.Join(dir, dbName))
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM outbox`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestOpenRefusesMissingStoreWithImportCursor pins that Open creates no
// notebook.db for a flat that has an import cursor, and that the refusal
// changes nothing on disk: no store file appears, and a -wal beside the
// missing file keeps its bytes.
func TestOpenRefusesMissingStoreWithImportCursor(t *testing.T) {
	dir := t.TempDir()
	b := &writerBackend{}
	opts := Options{Slug: "notes", Title: "First"}
	in, created, err := Open(dir, b, opts)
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
		in, _, err := Open(dir, b, withCursor)
		if err == nil {
			in.Stop()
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
	in, created, err = Open(dir, b, opts)
	if err != nil || !created {
		t.Fatalf("create with no cursor: %v %v", created, err)
	}
	in.Stop()
}

// TestOpenRefusesEmptyStoreWithImportCursor pins that Open does not record
// the first page of a notebook.db that exists and holds nothing for a flat
// that has an import cursor, however often it is asked, and that the same
// file is initialized for a flat with no cursor.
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
		{"a store whose first page was never committed", func(t *testing.T, store string) {
			s, fresh, err := openStore(store)
			if err != nil || !fresh {
				t.Fatalf("openStore: %v %v", fresh, err)
			}
			if err := s.close(); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.make(t, filepath.Join(dir, dbName))
			b := &writerBackend{}
			opts := Options{Slug: "notes", Title: "First"}
			withCursor := opts
			withCursor.ImportStore, withCursor.ImportSeq = "the-store-that-is-gone", 3
			for range 3 {
				in, _, err := Open(dir, b, withCursor)
				if err == nil {
					in.Stop()
				}
				refusesStore(t, err, "is empty", 3)
				if n := outboxRows(t, dir); n != 0 {
					t.Fatalf("a refused open recorded %d outbox entries", n)
				}
			}
			in, created, err := Open(dir, b, opts)
			if err != nil || !created {
				t.Fatalf("create with no cursor: %v %v", created, err)
			}
			in.Stop()
		})
	}
}
