package usages

import (
	"context"
	"sync"
	"time"
)

// spendWatchPoll is how often the early commit looks at the throwaway credential
// copy while the refresh CLI is still running.
const spendWatchPoll = 250 * time.Millisecond

// spendWatcher commits the credentials a refresh CLI rotates while it is still
// running. The throwaway credential copy is the CLI's own config home, and the
// CLI rewrites it as soon as it rotates the login, long before the `-p` run
// exits; committing then, instead of after the exit, puts the new token on the
// live target while the CLI is still finishing its work.
//
// Every commit is the persist-first commit the post-exit path makes — rescue
// file, journal, store compare-and-swap, then the targets — so the journal
// phases, the store-before-target order and the recovery behaviour stay the ones
// the rest of the refresher already knows, and a crash between an early commit
// and the CLI's exit recovers to the rotated pair, never the old one.
type spendWatcher struct {
	r          *TargetRefresher
	p          StoredProfile
	start      []byte
	spentHash  string
	acct       *targetAccount
	runStarted time.Time
	tempDir    string
	keepTemp   *bool
	done       chan struct{}

	mu        sync.Mutex
	committed []byte   // the newest rotation fully committed; nil until the first succeeds
	tried     []byte   // the newest rotation a commit was attempted for, landed or not
	observed  []string // hashes of every rotation the run has observed, in first-seen order, deduped
}

func newSpendWatcher(r *TargetRefresher, p StoredProfile, start []byte, spentHash string, acct *targetAccount, runStarted time.Time, tempDir string, keepTemp *bool) *spendWatcher {
	return &spendWatcher{r: r, p: p, start: start, spentHash: spentHash, acct: acct, runStarted: runStarted, tempDir: tempDir, keepTemp: keepTemp, done: make(chan struct{})}
}

// watch polls the throwaway copy until the run's caller stops it. Each newer
// login it finds is committed from the run's start, against every rotation the
// run has observed, so the compare-and-swap advances every holder — whichever
// earlier rotation of this run it still carries. A failed commit is recorded and
// the watching goes on: the journal and the rescue file the failed commit left
// say how to finish the job without spending again, and the final commit after
// the run settles whatever is still behind.
func (w *spendWatcher) watch(ctx context.Context, tmpPath string) {
	defer close(w.done)
	ticker := time.NewTicker(spendWatchPoll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		rotated := readFileOrNil(tmpPath)
		if len(rotated) == 0 {
			continue
		}
		w.mu.Lock()
		// The first poll is gated on the run's start: before the CLI rotates, the
		// copy is the start with the access token's expiry forced stale (the run's
		// own preparation), and committing that would rewrite the holder with a
		// worse login. A later poll is gated on the newest tried rotation, so a
		// failed commit is not retried from here (settleFinal retries it).
		base := w.start
		if w.tried != nil {
			base = w.tried
		}
		advanced := credentialAdvanced(w.p.Tool, base, rotated)
		w.mu.Unlock()
		if !advanced {
			continue
		}
		hash, ok := rotationHash(w.p.Tool, rotated)
		if !ok {
			continue
		}
		w.mu.Lock()
		w.observe(hash)
		err := w.commitRun(rotated)
		if err != nil {
			w.tried = append([]byte(nil), rotated...)
		}
		w.mu.Unlock()
	}
}

// settleFinal commits the run's final rotation and says whether the spend may be
// called a success. It is the last commit of a run: the watcher may already have
// committed earlier rotations, and a commit of this very rotation may have been
// attempted and failed. Every commit — this one too — is made from the run's
// start against every rotation the run has observed, so each holder is advanced
// from whatever rotation of this run it still carries, and the run is a success
// only when this commit lands: a failed attempt is retried here, never silently
// swallowed, and its journal and rescue copy carry the retries after this one.
func (w *spendWatcher) settleFinal(rotated []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.committed != nil && !credentialAdvanced(w.p.Tool, w.committed, rotated) {
		return nil // every holder already holds the final rotation
	}
	if hash, ok := rotationHash(w.p.Tool, rotated); ok {
		w.observe(hash)
	}
	return w.commitRun(rotated)
}

// committedRotation returns the newest rotation the watcher fully committed, nil
// when it committed nothing.
func (w *spendWatcher) committedRotation() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.committed
}

// rotationHash is the refresh-token hash of a rotated credential copy, ok false
// when the copy cannot be read as a login of this tool.
func rotationHash(tool string, data []byte) (string, bool) {
	token, err := refreshToken(data, tool)
	if err != nil {
		return "", false
	}
	return tokenHash(tool, token), true
}

// observe records a rotation hash the run has observed. Every commit from now on
// searches for holders of it too, and the journal names it beside the spent
// token: a holder an earlier commit moved onto that rotation, or left on it, must
// be reached by the later commits of the same run and by recovery.
func (w *spendWatcher) observe(hash string) {
	for _, seen := range w.observed {
		if seen == hash {
			return
		}
	}
	w.observed = append(w.observed, hash)
}

// commitRun commits rotated credentials for the run: the persist-first commit
// from the run's start (rescue file, journal, store compare-and-swap, then the
// targets). The journal names the token the run spent and records every rotation
// the run has observed beside it, and the commit searches for holders of all of
// them, so every commit advances every holder — whichever earlier rotation of
// this run it still carries — and a crash or a failed commit is recoverable for
// every holder.
func (w *spendWatcher) commitRun(rotated []byte) error {
	if err := w.r.commitRotated(w.p, w.start, rotated, w.spentHash, w.observed, w.acct, w.runStarted, w.tempDir, w.keepTemp); err != nil {
		return err
	}
	w.note(rotated)
	return nil
}

func (w *spendWatcher) note(rotated []byte) {
	w.committed = append([]byte(nil), rotated...)
	w.tried = w.committed
}
