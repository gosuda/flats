package notebook

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// quotaTrialCases have content that no revision has yet: small files, of which
// each page has two, and one large file for each size in KiB.
var quotaTrialCases = []struct {
	name     string
	recorded int
	small    int
	large    []int
}{
	{"nothing", 0, 0, nil},
	{"nothing new beside a revision", 400, 0, nil},
	{"two small files", 0, 2, nil},
	{"a small change beside a revision", 400, 4, nil},
	{"600 small files", 0, 600, nil},
	{"2000 small files", 0, 2000, nil},
	{"one of 100 KiB", 0, 0, []int{100}},
	{"one of 4 MiB", 0, 0, []int{4096}},
	{"one of 4 MiB beside a revision", 400, 2, []int{4096}},
	{"three", 0, 0, []int{1, 60, 3000}},
	{"twelve of 1 MiB", 0, 0, slices.Repeat([]int{1024}, 12)},
	{"both", 100, 500, slices.Repeat([]int{300}, 6)},
}

// skipUnderRace leaves out content that takes minutes with the race detector.
// The writer is one goroutine, and the run without the detector has it all.
func skipUnderRace(t *testing.T, small int, large []int) {
	t.Helper()
	size := small // in KiB, at most
	for _, kib := range large {
		size += kib
	}
	if raceEnabled && size > 600 {
		t.Skip("too large for the race detector")
	}
}

func quotaTrialFixture(t *testing.T, recorded, small int, large []int) writerFixture {
	t.Helper()
	f := newWriterFixture(t)
	f.addContent(t, func(tx *sql.Tx) error { return nil }, recorded, small, large)
	return f
}

// addContent records a revision with the recorded files and what first adds,
// and leaves the small and large files without one.
func (f writerFixture) addContent(t *testing.T, first func(*sql.Tx) error, recorded, small int, large []int) {
	t.Helper()
	next := uint64(0)
	put := func(tx *sql.Tx, kind Kind, data ItemData) (ID, error) {
		next++
		id := writerQuotaID(kind, next)
		return id, putItem(t.Context(), tx, Item{Ref: Ref{ID: id, Inc: 1}, Ver: 1, V: map[GroupKey]Version{}, Data: data})
	}
	pages := func(tx *sql.Tx, files, size int) error {
		for range files / 2 {
			page, err := put(tx, PageKind, Page{Title: "Page", Position: fmt.Sprintf("a%06d", next)})
			if err != nil {
				return err
			}
			if _, err := put(tx, BlockKind, Block{Page: page, Position: "a1", Content: editText(Paragraph, strings.Repeat("x", size))}); err != nil {
				return err
			}
		}
		return nil
	}
	if err := f.in.write(t.Context(), func(tx *sql.Tx) error {
		if err := errors.Join(first(tx), pages(tx, recorded, 20)); err != nil {
			return err
		}
		if err := syncContentFiles(t.Context(), tx, 2); err != nil {
			return err
		}
		if recorded > 0 {
			if _, err := recordOutbox(t.Context(), tx, "person", "", "", nil, f.in.now(), true); err != nil {
				return err
			}
		}
		if err := pages(tx, small, 20); err != nil {
			return err
		}
		for _, size := range large {
			if err := pages(tx, 2, size<<10); err != nil {
				return err
			}
		}
		return syncContentFiles(t.Context(), tx, 3)
	}); err != nil {
		t.Fatal(err)
	}
}

// probe runs fn in a transaction that is taken back, with an empty log file.
// The writer calls fn, so it returns its failures.
func (f writerFixture) probe(t *testing.T, fn func(*sql.Tx) error) {
	t.Helper()
	if err := f.in.execute(t.Context(), &writerWork{barrier: func() error {
		if err := f.in.truncateWAL(); err != nil {
			return err
		}
		tx, err := f.in.db.db.BeginTx(t.Context(), nil)
		if err != nil {
			return err
		}
		return errors.Join(fn(tx), tx.Rollback())
	}}); err != nil {
		t.Fatal(err)
	}
}

func (f writerFixture) logBytes() (int64, error) {
	info, err := os.Stat(f.in.db.walPath())
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// noRoom passes on every error that is not a refusal for the disk quota.
func noRoom(err error) error {
	var refusal *WriteError
	if errors.As(err, &refusal) && refusal.Reason == "receipt_headroom" && refusal.Retry {
		return nil
	}
	return err
}

// quotaTrial is what recording a revision takes: pages in the database, and
// bytes that it leaves in the log file although it is taken back.
type quotaTrial struct {
	used, future, growth, log int64
	measure                   contentMeasure
}

func (f writerFixture) reservation(t *testing.T, tx *sql.Tx) (r quotaTrial, err error) {
	t.Helper()
	if r.measure, err = measureContent(t.Context(), tx); err != nil {
		return r, err
	}
	if r.used, err = quotaUsedPages(t.Context(), tx); err != nil {
		return r, err
	}
	r.future, err = quotaFuturePages(r.measure, f.in.db.pageSize)
	return r, err
}

func (f writerFixture) trial(t *testing.T, tx *sql.Tx) (quotaTrial, error) {
	t.Helper()
	r, err := f.reservation(t, tx)
	if err != nil {
		return r, err
	}
	before, err := f.logBytes()
	if err != nil {
		return r, err
	}
	if r.growth, err = f.in.quotaRecordedGrowth(t.Context(), tx, r.used); err != nil {
		return r, err
	}
	after, err := f.logBytes()
	r.log = after - before
	return r, err
}

// quotaFor is the smallest quota with room for so many more pages.
func (f writerFixture) quotaFor(t *testing.T, tx *sql.Tx, r quotaTrial, future int64) (int64, error) {
	t.Helper()
	wal, err := f.in.quotaPendingWAL(t.Context(), tx, future)
	if err != nil {
		return 0, err
	}
	return quotaUsage(r.measure, f.in.db.pageSize, r.used, future, 0, 0, wal)
}

// withoutTrial is the smallest quota with which receiptFootprint needs no trial.
func (f writerFixture) withoutTrial(t *testing.T, tx *sql.Tx) (int64, error) {
	t.Helper()
	r, err := f.reservation(t, tx)
	if err != nil {
		return 0, err
	}
	return f.quotaFor(t, tx, r, 2*r.future)
}

// Twice the reservation is enough for a trial, also with what it leaves in the
// log, so receiptFootprint needs none if that much fits.
func TestQuotaTrialBound(t *testing.T) {
	t.Parallel()
	for _, tc := range quotaTrialCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			skipUnderRace(t, tc.small, tc.large)
			f := quotaTrialFixture(t, tc.recorded, tc.small, tc.large)
			f.probe(t, func(tx *sql.Tx) error {
				r, err := f.trial(t, tx)
				if err != nil {
					return err
				}
				if want := tc.small + 2*len(tc.large); len(r.measure.DirtySizes) < want {
					return fmt.Errorf("%d files are dirty, want %d", len(r.measure.DirtySizes), want)
				}
				frame := f.in.db.pageSize + 24
				spilled := (r.log + frame - 1) / frame
				t.Logf("%d dirty files: reservation %d pages, recording %d, in the log %d", len(r.measure.DirtySizes), r.future, r.growth, spilled)
				if r.growth > r.future || 2*max(r.future-8, r.growth)+spilled > 4*r.future {
					return errors.New("recording takes more than the reservation")
				}
				return nil
			})
		})
	}
}

// receiptFootprint decides as if it always recorded a trial revision.
func TestQuotaTrialDecision(t *testing.T) {
	t.Parallel()
	for _, tc := range quotaTrialCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			skipUnderRace(t, tc.small, tc.large)
			f := quotaTrialFixture(t, tc.recorded, tc.small, tc.large)
			// The smallest quota with room for the edit, the log in it, and
			// the smallest quota that needs no trial.
			var enough, log, without int64
			f.probe(t, func(tx *sql.Tx) error {
				r, err := f.trial(t, tx)
				if err != nil {
					return err
				}
				needed := r.future - 8
				if len(r.measure.DirtySizes) > 0 {
					needed = max(needed, r.growth)
				}
				if enough, err = f.quotaFor(t, tx, r, needed); err != nil {
					return err
				}
				log, err = f.in.quotaWALBytes()
				return err
			})
			f.probe(t, func(tx *sql.Tx) (err error) {
				without, err = f.withoutTrial(t, tx)
				return err
			})
			page := f.in.db.pageSize
			quotas := []int64{enough / 2, enough - 1, enough, enough + 1, without - 1, without, without + 1, 2 * without}
			first, last, step := min(enough, without)-4*page, max(enough, without)+4*page, page
			// A trial of large files takes long, so there are at most 6 steps.
			step = max(step, (last-first)/6)
			for quota := first; quota <= last; quota += step {
				quotas = append(quotas, quota)
			}
			for _, quota := range quotas {
				f.b.quota.Store(quota)
				f.probe(t, func(tx *sql.Tx) error {
					err := f.in.receiptFootprint(t.Context(), tx, 0, 0)
					if other := noRoom(err); other != nil {
						return other
					}
					// The databases of a process share their page caches, so
					// one trial can leave less in the log than another. What
					// counts is what this one left. The log is empty before,
					// and stays empty without a trial. Then the decision has
					// to be the one of the trial above.
					need := enough
					left, logErr := f.logBytes()
					if logErr != nil {
						return logErr
					}
					if left > 0 {
						now, walErr := f.in.quotaWALBytes()
						if walErr != nil {
							return walErr
						}
						need += now - log
					}
					if quota >= without && left > 0 {
						t.Errorf("quota %d: a trial was made, but none is needed from %d on", quota, without)
					}
					if (err == nil) != (quota >= need) {
						t.Errorf("quota %d: %v, but a trial needs %d and none is made from %d on", quota, err, need, without)
					}
					return nil
				})
			}
			t.Logf("%d quotas around %d and %d", len(quotas), enough, without)
		})
	}
}

// Below the quota that needs no trial, receiptFootprint records one as before.
// Above it only an edit that is much larger than what no revision has yet can
// fail for the quota. There a trial would leave pages in the log, and pages in
// the cache that push others into the log, and the check after the edit counts
// the log. Without the trial the edit needs less, by no more than the trial
// leaves in the log and its reservation, and never more.
func TestQuotaTrialEdits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		small int
		large []int
		texts int // that the edit adds, each with 24 kB
	}{
		{"after small changes", 20, nil, 24},
		{"after 2 MiB", 0, []int{1024, 1024}, 48},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			skipUnderRace(t, tc.small, tc.large)
			f := quotaTrialFixture(t, 0, tc.small, tc.large)
			action := Action{N: 1, ActionID: "a"}
			for i := range tc.texts {
				id := writerQuotaID(BlockKind, uint64(1<<20+i))
				action.Ops = append(action.Ops, &CreateBlockOp{CreateFields: CreateFields{Ref: fmt.Sprint(i), ProposedID: &id}, Place: Placement{Page: editTarget(f.page)}, Content: editText(Paragraph, strings.Repeat("가", MaxRichTextCodePoints))})
			}
			var without, trialBytes int64
			var reason string
			accepted := func(quota int64, trial bool) (ok bool) {
				f.b.quota.Store(quota)
				f.probe(t, func(tx *sql.Tx) error {
					if trial {
						r, err := f.trial(t, tx)
						if err != nil {
							return err
						}
						trialBytes = r.log + r.future*(f.in.db.pageSize+24)
					}
					ack, err := f.in.applyAction(t.Context(), tx, &actionRequest{page: schemaVersion, session: contentHash([]byte(f.session.Token)), n: 1, action: action, hash: "h"})
					if ok = err == nil && ack.Summary.Applied == tc.texts; !ok && err == nil {
						reason = ack.Results[0].Reason
					}
					return noRoom(err)
				})
				return ok
			}
			f.probe(t, func(tx *sql.Tx) (err error) {
				without, err = f.withoutTrial(t, tx)
				return err
			})
			low, high, step := without, without+int64(tc.texts)<<18, 64*f.in.db.pageSize
			if !accepted(high, false) || accepted(low, false) || reason != "disk_quota" {
				t.Fatalf("no quota from %d to %d decides: %s", low, high, reason)
			}
			for high-low > step {
				if middle := (low + high) / 2; accepted(middle, false) {
					high = middle
				} else {
					low = middle
				}
			}
			if accepted(low, true) {
				t.Errorf("only a trial lets the edit through with %d", low)
			}
			if !accepted(high+trialBytes, true) {
				t.Errorf("a trial refuses the edit with %d, which is %d more than it needs", high+trialBytes, trialBytes)
			}
			t.Logf("no trial from %d on; the edit needs %d; a trial takes %d", without, high, trialBytes)
		})
	}
}
