package fetcher

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/floatpane/matcha/config"
	"github.com/floatpane/matcha/internal/graphapi"
)

func TestIdleWatcher_StopAllAndWait_TracksReplacedGoroutines(t *testing.T) {
	w := NewIdleWatcher(make(chan IdleUpdate))
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	var exits atomic.Int64

	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		defer close(doneCh)
		<-stopCh
		exits.Add(1)
	}()

	w.watchers["acct"] = &accountIdle{
		account: &config.Account{ID: "acct"},
		stop:    stopCh,
		done:    doneCh,
	}

	if err := w.StopAllAndWaitTimeout(time.Second); err != nil {
		t.Fatalf("StopAllAndWaitTimeout returned error: %v", err)
	}
	if got := exits.Load(); got != 1 {
		t.Fatalf("expected synthetic watcher to exit once, got %d", got)
	}
}

func TestIdleWatcher_StopAllAndWaitTimeout_ReturnsOnSlowExit(t *testing.T) {
	w := NewIdleWatcher(make(chan IdleUpdate))
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	release := make(chan struct{})
	exited := make(chan struct{})

	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		defer close(doneCh)
		defer close(exited)
		<-release
	}()

	w.watchers["acct"] = &accountIdle{
		account: &config.Account{ID: "acct"},
		stop:    stopCh,
		done:    doneCh,
	}

	err := w.StopAllAndWaitTimeout(50 * time.Millisecond)
	if !errors.Is(err, ErrStopTimeout) {
		t.Fatalf("expected ErrStopTimeout, got %v", err)
	}

	close(release)
	select {
	case <-exited:
	case <-time.After(time.Second):
		t.Fatal("synthetic watcher did not exit during cleanup")
	}
}

// pollScript makes pollFetch return the given newest message per poll
// (the last one repeats), with a 10 ms interval.
func pollScript(t *testing.T, steps []func() ([]Email, error)) {
	t.Helper()
	oldInterval, oldFetch := pollInterval, pollFetch
	t.Cleanup(func() { pollInterval, pollFetch = oldInterval, oldFetch })
	pollInterval = 10 * time.Millisecond
	var n atomic.Int32
	pollFetch = func(*config.Account, string, uint32, uint32) ([]Email, error) {
		i := int(n.Add(1)) - 1
		return steps[min(i, len(steps)-1)]()
	}
}

func newest(uid uint32, day int) func() ([]Email, error) {
	return func() ([]Email, error) {
		return []Email{{UID: uid, Date: time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC)}}, nil
	}
}

func TestGraphPollReportsOnlyNewerMail(t *testing.T) {
	pollScript(t, []func() ([]Email, error){
		newest(1, 10), // baseline
		newest(1, 10),
		newest(2, 9), // the newest was deleted or archived
		newest(1, 10),
		newest(3, 11), // new mail
	})
	updates := make(chan IdleUpdate, 8)
	w := NewIdleWatcher(updates)
	w.Watch(&config.Account{ID: "g", Protocol: "graph"}, "INBOX")
	time.Sleep(200 * time.Millisecond)
	if err := w.StopAllAndWaitTimeout(time.Second); err != nil {
		t.Fatal(err)
	}
	close(updates)
	var got []IdleUpdate
	for u := range updates {
		got = append(got, u)
	}
	if len(got) != 1 || got[0] != (IdleUpdate{AccountID: "g", FolderName: "INBOX"}) {
		t.Fatalf("updates = %+v, want exactly one", got)
	}
}

func TestGraphPollBacksOffOnAuthFailure(t *testing.T) {
	var polls atomic.Int32
	pollScript(t, []func() ([]Email, error){
		func() ([]Email, error) {
			polls.Add(1)
			return nil, fmt.Errorf("wrapped: %w", graphapi.ErrUnauthorized)
		},
	})
	w := NewIdleWatcher(make(chan IdleUpdate))
	w.Watch(&config.Account{ID: "g", Protocol: "graph"}, "INBOX")
	w.mu.Lock()
	a := w.watchers["g"]
	w.mu.Unlock()
	select {
	case <-a.done:
		t.Fatal("polling stopped for good on a rejected token; a later sign-in could not revive it")
	case <-time.After(300 * time.Millisecond):
	}
	if n := polls.Load(); n != 1 {
		t.Errorf("polled %d times in 300ms, want 1 (slowest backoff)", n)
	}
	if err := w.StopAllAndWaitTimeout(time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestGraphStarredPollsInbox(t *testing.T) {
	pollScript(t, []func() ([]Email, error){newest(1, 10)})
	w := NewIdleWatcher(make(chan IdleUpdate))
	w.Watch(&config.Account{ID: "g", Protocol: "graph"}, FolderStarred)
	w.mu.Lock()
	folder := w.watchers["g"].folder
	w.mu.Unlock()
	if folder != "INBOX" {
		t.Errorf("Starred watch polls %q, want INBOX", folder)
	}
	if err := w.StopAllAndWaitTimeout(time.Second); err != nil {
		t.Fatal(err)
	}
}
