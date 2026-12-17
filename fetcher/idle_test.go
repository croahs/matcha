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

	w.wg.Go(func() {
		defer close(doneCh)
		<-stopCh
		exits.Add(1)
	})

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

	w.wg.Go(func() {
		defer close(doneCh)
		defer close(exited)
		<-release
	})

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

const idleTestTimeout = 3 * time.Second

func startIdleTestWatcher(t *testing.T, s *fakeIdleServer, account *config.Account) (*IdleWatcher, <-chan IdleUpdate) {
	t.Helper()
	prev := idleInitialBackoff
	idleInitialBackoff = 20 * time.Millisecond
	updates := make(chan IdleUpdate, 8)
	w := NewIdleWatcher(updates)
	t.Cleanup(func() {
		w.StopAllAndWait()
		idleInitialBackoff = prev
	})
	w.Watch(account, "INBOX")
	waitIdling(t, s)
	return w, updates
}

func waitIdling(t *testing.T, s *fakeIdleServer) {
	t.Helper()
	select {
	case <-s.idling:
	case <-time.After(idleTestTimeout):
		t.Fatal("watcher never entered IDLE")
	}
}

func expectIdleUpdate(t *testing.T, updates <-chan IdleUpdate) {
	t.Helper()
	select {
	case u := <-updates:
		if u.AccountID != "test-account" || u.FolderName != "INBOX" {
			t.Fatalf("unexpected update %+v", u)
		}
	case <-time.After(idleTestTimeout):
		t.Fatal("expected an IdleUpdate, got none")
	}
}

func expectNoIdleUpdate(t *testing.T, updates <-chan IdleUpdate) {
	t.Helper()
	select {
	case u := <-updates:
		t.Fatalf("unexpected IdleUpdate %+v", u)
	case <-time.After(150 * time.Millisecond):
	}
}

// TestIdleWatcher_ExpungeThenArrival: after a deletion the next EXISTS is new
// mail even though its count does not exceed the pre-deletion count.
func TestIdleWatcher_ExpungeThenArrival(t *testing.T) {
	s, account := startFakeIdleServer(t, 3, 4)
	_, updates := startIdleTestWatcher(t, s, account)

	s.push("* 3 EXPUNGE")
	expectNoIdleUpdate(t, updates)

	s.push("* 3 EXISTS")
	expectIdleUpdate(t, updates)
	expectNoIdleUpdate(t, updates)
}

// TestIdleWatcher_ReportsMailArrivedWhileDisconnected: a message that lands
// while the watcher reconnects is reported once the new session starts.
func TestIdleWatcher_ReportsMailArrivedWhileDisconnected(t *testing.T) {
	s, account := startFakeIdleServer(t, 3, 4)
	_, updates := startIdleTestWatcher(t, s, account)

	s.arrive()
	s.dropConn()
	waitIdling(t, s)

	expectIdleUpdate(t, updates)
	expectNoIdleUpdate(t, updates)
}

// TestIdleWatcher_ReconnectWithoutNewMail: mail reported during a session is
// not reported again after a reconnect.
func TestIdleWatcher_ReconnectWithoutNewMail(t *testing.T) {
	s, account := startFakeIdleServer(t, 3, 4)
	_, updates := startIdleTestWatcher(t, s, account)

	s.arrive()
	s.push("* 4 EXISTS")
	expectIdleUpdate(t, updates)

	s.dropConn()
	waitIdling(t, s)
	expectNoIdleUpdate(t, updates)
}

// TestIdleWatcher_FreshWatchDoesNotReport: starting a watcher, or restarting
// one (as on a folder switch), is not new mail.
func TestIdleWatcher_FreshWatchDoesNotReport(t *testing.T) {
	s, account := startFakeIdleServer(t, 3, 4)
	w, updates := startIdleTestWatcher(t, s, account)
	expectNoIdleUpdate(t, updates)

	w.StopAllAndWait()
	s.arrive()
	w.Watch(account, "INBOX")
	waitIdling(t, s)
	expectNoIdleUpdate(t, updates)
}

// TestAccountIdleResync: a reconnect reports mail only when UIDNEXT grew
// within the same UIDVALIDITY; a first session and a recreated folder do not.
func TestAccountIdleResync(t *testing.T) {
	a := &accountIdle{}
	if a.resync(3, 10, 1) {
		t.Error("the first session reported new mail")
	}
	if !a.resync(3, 12, 1) {
		t.Error("a larger UIDNEXT in the same UIDVALIDITY was not reported")
	}
	if a.resync(3, 12, 1) {
		t.Error("an unchanged UIDNEXT was reported")
	}
	if a.resync(3, 20, 2) {
		t.Error("a recreated folder (new UIDVALIDITY) was reported as new mail")
	}
}
