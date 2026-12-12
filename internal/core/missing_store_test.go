package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// removeStoreFiles removes the store at path with its -wal and -shm.
func removeStoreFiles(t *testing.T, path string) {
	t.Helper()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
}

// missingStoreCases returns the cases of olderStoreCases whose packages
// refuse a missing or empty store for a flat with an import cursor: the board
// and the notebook. A sheet does not refuse one yet, so its case stays out.
func missingStoreCases(t *testing.T) []olderStoreCase {
	t.Helper()
	var cases []olderStoreCase
	for _, tc := range olderStoreCases() {
		if tc.name == "board" || tc.name == "notebook" {
			cases = append(cases, tc)
		}
	}
	if len(cases) != 2 {
		t.Fatalf("olderStoreCases holds %d of the board and notebook cases, want 2", len(cases))
	}
	return cases
}

// TestMissingStoreDoesNotStart restarts a host whose flats.db holds an import
// cursor for a store that is gone or holds nothing. The flat stays down with
// its reason in the log, a sibling starts, no store is created in its place,
// a -wal beside the missing file is left as it is, more restarts change
// nothing, and the matching store brings the flat back with no revision lost.
// The matching store is the store file with its own -wal, or the store file
// alone when its own -wal was left in place.
func TestMissingStoreDoesNotStart(t *testing.T) {
	ctx := context.Background()
	for _, tc := range missingStoreCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			_, current, top := olderStoreImages(t, tc)
			for _, v := range []struct {
				name    string
				state   string // what the refusal says about the store
				damage  func(t *testing.T, path string)
				gone    bool // no store file exists after a refused start
				wal     bool // a -wal is beside the missing store, and a refused start leaves its bytes
				ownFile bool // the store file alone comes back, beside its own -wal that was left
			}{
				{"removed beside a wal", "is missing", func(t *testing.T, path string) {
					removeStoreFiles(t, path)
					if err := os.WriteFile(path+"-wal", []byte("commits of another store"), 0o600); err != nil {
						t.Fatal(err)
					}
				}, true, true, false},
				{"removed beside its own wal", "is missing", func(t *testing.T, path string) {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}, true, true, true},
				{"removed with its wal", "is missing", removeStoreFiles, true, false, false},
				{"truncated", "is empty", func(t *testing.T, path string) {
					removeStoreFiles(t, path)
					if err := os.WriteFile(path, nil, 0o600); err != nil {
						t.Fatal(err)
					}
				}, false, false, false},
			} {
				t.Run(v.name, func(t *testing.T) {
					image := crashImage(t, current)
					v.damage(t, filepath.Join(image, tc.rel))
					var left []byte
					if v.wal {
						var err error
						if left, err = os.ReadFile(filepath.Join(image, tc.rel) + "-wal"); err != nil {
							t.Fatal(err)
						}
					}

					refused := func(r *Service, dir string, restarts int) {
						t.Helper()
						if tc.live(r) {
							t.Fatalf("restart %d started a flat whose store %s", restarts, v.state)
						}
						events, err := r.st.ListEvents(ctx, tc.slug, "restore", 0, 10)
						if err != nil || len(events) != restarts {
							t.Fatalf("restore events after restart %d = %v, %v", restarts, events, err)
						}
						st, err := r.st.ContentState(ctx, tc.slug)
						if err != nil {
							t.Fatal(err)
						}
						for _, event := range events {
							for _, want := range []string{filepath.Base(tc.rel), v.state, fmt.Sprintf("through %d", st.ImportSeq), "restore both from one backup"} {
								if !strings.Contains(event.Message, want) {
									t.Errorf("event %q lacks %q", event.Message, want)
								}
							}
						}
						path := filepath.Join(dir, tc.rel)
						if v.gone {
							if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
								t.Fatalf("restart %d left a store file: %v", restarts, err)
							}
						}
						if v.wal {
							if got, err := os.ReadFile(path + "-wal"); err != nil || !bytes.Equal(got, left) {
								t.Fatalf("restart %d changed the -wal beside the missing store: %q %v", restarts, got, err)
							}
						}
					}

					r := restartFrom(t, image)
					refused(r, image, 1)
					if r.liveBoard("other") == nil {
						t.Fatal("the sibling board did not start")
					}
					if err := tc.write(r, 6); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "not running") {
						t.Fatalf("write on the refused flat: %v", err)
					}
					if got := storedRevisions(t, r, tc.slug); got[0] != top {
						t.Fatalf("revisions = %v, want newest %d", got, top)
					}

					again := crashImage(t, image)
					refused(restartFrom(t, again), again, 2)

					restored := crashImage(t, again)
					if v.ownFile {
						data, err := os.ReadFile(filepath.Join(current, tc.rel))
						if err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(filepath.Join(restored, tc.rel), data, 0o600); err != nil {
							t.Fatal(err)
						}
					} else {
						// An image holds no empty directory, so the directory of a
						// store that was removed with all its files is gone too.
						if err := os.MkdirAll(filepath.Dir(filepath.Join(restored, tc.rel)), 0o700); err != nil {
							t.Fatal(err)
						}
						swapStore(t, current, restored, tc.rel)
					}
					r3 := restartFrom(t, restored)
					if !tc.live(r3) {
						t.Fatal("the matching store did not start")
					}
					if err := tc.write(r3, 7); err != nil {
						t.Fatal(err)
					}
					if got := storedRevisions(t, r3, tc.slug); got[0] != top+1 {
						t.Fatalf("revisions after the restore = %v, want newest %d", got, top+1)
					}
				})
			}
		})
	}
}

// TestMissingStoreDuringInit covers a notebook whose creation stopped in phase
// init: writes reach it through a second open path, which must refuse as
// well, or the first write would create an empty notebook in place of the
// store that is gone.
func TestMissingStoreDuringInit(t *testing.T) {
	var tc olderStoreCase
	for _, c := range olderStoreCases() {
		if c.name == "notebook" {
			tc = c
		}
	}
	_, current, _ := olderStoreImages(t, tc)
	image := crashImage(t, current)
	path := filepath.Join(image, tc.rel)
	removeStoreFiles(t, path)
	boardExecDB(t, filepath.Join(image, "flats.db"), `UPDATE content_state SET phase='init' WHERE flat='notes'`)

	r := restartFrom(t, image)
	err := tc.write(r, 6)
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("write in phase init: %v", err)
	}
	for _, want := range []string{"notebook.db is missing", "restore both from one backup"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q lacks %q", err, want)
		}
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused write left a store file: %v", err)
	}
}
