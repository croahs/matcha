package fetcher

import (
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/floatpane/matcha/config"
	"github.com/floatpane/matcha/internal/graphapi"
)

// Graph has no IDLE, and its change notifications need a public endpoint,
// so Graph accounts poll the folder's newest message instead. Variables for
// tests.
var (
	pollInterval = 60 * time.Second
	pollFetch    = FetchMailboxEmails
)

// IdleUpdate is sent when IDLE detects a mailbox change.
type IdleUpdate struct {
	AccountID  string
	FolderName string
}

// IdleWatcher manages IDLE connections for multiple accounts.
type IdleWatcher struct {
	mu       sync.Mutex
	wg       sync.WaitGroup
	watchers map[string]*accountIdle // key: account ID
	notify   chan<- IdleUpdate
}

// ErrStopTimeout is returned when IDLE watcher goroutines do not stop before the timeout.
var ErrStopTimeout = errors.New("idle watcher: stop timed out")

// idleInitialBackoff is the first reconnect delay; tests shorten it.
var idleInitialBackoff = 5 * time.Second

// accountIdle manages a single IDLE connection for one account.
type accountIdle struct {
	account *config.Account
	folder  string
	notify  chan<- IdleUpdate
	stop    chan struct{}
	done    chan struct{}

	// Polling state (Graph): the newest message seen so far.
	polled     bool
	newestUID  uint32
	newestDate time.Time
	// Mailbox counters, kept across reconnects so mail that arrives while
	// disconnected is noticed. The handlers run on the socket-reader
	// goroutine, so mu guards them.
	mu      sync.Mutex
	exists  uint32
	uidNext uint32 // 0 until the first SELECT reports one
	// uidValidity is the SELECT's UIDVALIDITY: UIDNEXT values only compare
	// within one.
	uidValidity uint32
}

// NewIdleWatcher creates a new IDLE watcher. Updates are sent to the notify channel.
func NewIdleWatcher(notify chan<- IdleUpdate) *IdleWatcher {
	return &IdleWatcher{
		watchers: make(map[string]*accountIdle),
		notify:   notify,
	}
}

// Watch starts (or restarts) an IDLE connection for the given account and folder.
func (w *IdleWatcher) Watch(account *config.Account, folder string) {
	// IDLE is an IMAP-only concept; other backends (maildir, etc.) have no
	// remote socket to keep open. Skip silently rather than spinning the
	// reconnect loop forever. Graph accounts are polled instead.
	if account == nil || (account.Protocol != "" && account.Protocol != "imap" && account.Protocol != "graph") {
		return
	}
	// Keep a private copy: callers pass &cfg.Accounts[i], and the UI edits
	// that slice in place (deleting an account shifts it), which would
	// silently re-point this watcher at another account.
	acct := *account
	// Graph's Starred view lists flagged mail, whose newest item changes when
	// a message is flagged; polling it would report that as new mail.
	if acct.Protocol == "graph" && folder == FolderStarred {
		folder = "INBOX"
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	// Stop existing watcher for this account if any
	if existing, ok := w.watchers[acct.ID]; ok {
		close(existing.stop)
		delete(w.watchers, acct.ID)
		// Let old connection tear down in the background
	}

	a := &accountIdle{
		account: &acct,
		folder:  folder,
		notify:  w.notify,
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	w.watchers[acct.ID] = a
	w.wg.Go(func() {
		a.run()
	})
}

// Stop stops the IDLE watcher for a specific account.
func (w *IdleWatcher) Stop(accountID string) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if a, ok := w.watchers[accountID]; ok {
		close(a.stop)
		delete(w.watchers, accountID)
		// Let old connection tear down in the background
	}
}

// StopAll stops all IDLE watchers.
func (w *IdleWatcher) StopAll() {
	w.mu.Lock()
	defer w.mu.Unlock()

	for id, a := range w.watchers {
		close(a.stop)
		delete(w.watchers, id)
	}
}

// StopAllAndWait stops all IDLE watchers and waits for them to finish.
func (w *IdleWatcher) StopAllAndWait() {
	w.mu.Lock()
	pending := make([]chan struct{}, 0, len(w.watchers))
	for id, a := range w.watchers {
		close(a.stop)
		pending = append(pending, a.done)
		delete(w.watchers, id)
	}
	w.mu.Unlock()

	for _, done := range pending {
		<-done
	}
	w.wg.Wait()
}

// StopAllAndWaitTimeout stops all IDLE watchers and waits for them to finish up to d.
func (w *IdleWatcher) StopAllAndWaitTimeout(d time.Duration) error {
	w.mu.Lock()
	for id, a := range w.watchers {
		close(a.stop)
		delete(w.watchers, id)
	}
	w.mu.Unlock()

	done := make(chan struct{})
	go func() {
		w.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-time.After(d):
		return ErrStopTimeout
	}
}

func (a *accountIdle) run() {
	defer close(a.done)

	initialBackoff := idleInitialBackoff
	maxBackoff := 2 * time.Minute
	backoff := initialBackoff

	for {
		start := time.Now()
		var err error
		if a.account.Protocol == "graph" {
			err = a.pollOnce()
		} else {
			err = a.idleOnce()
		}
		if err == nil {
			// Clean exit (stop was closed)
			return
		}

		// Reset backoff if we had a successful IDLE session (ran for
		// longer than the current backoff period without error).
		if time.Since(start) > backoff {
			backoff = initialBackoff
		}

		// Check if we were told to stop
		select {
		case <-a.stop:
			return
		default:
		}

		// Don't retry on authentication errors — they won't resolve by retrying
		if strings.Contains(err.Error(), "authentication error") || strings.Contains(err.Error(), "XOAUTH2 authentication failed") {
			log.Printf("IDLE stopped for account %s: %v", a.account.ID, err)
			return
		}
		// A rejected Graph token is fixed by signing in, from this or another
		// process, so polling goes on at the slowest pace until it works.
		if errors.Is(err, graphapi.ErrUnauthorized) {
			backoff = maxBackoff
		}

		log.Printf("IDLE error for account %s: %v (reconnecting in %v)", a.account.ID, err, backoff)

		// Wait with backoff before reconnecting
		select {
		case <-a.stop:
			return
		case <-time.After(backoff):
		}

		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

// idleOnce connects, selects the mailbox, and runs IDLE until an error or stop.
// Returns nil if stopped cleanly.
func (a *accountIdle) idleOnce() error {
	// Capacity 1 coalesces bursts: every wake-up is just "new mail".
	newMail := make(chan struct{}, 1)
	wake := func() {
		select {
		case newMail <- struct{}{}:
		default:
		}
	}
	c, err := connectWithHandler(a.account, &imapclient.UnilateralDataHandler{
		Mailbox: func(data *imapclient.UnilateralDataMailbox) {
			if data.NumMessages == nil {
				return
			}
			if a.setExists(*data.NumMessages) {
				wake()
			}
		},
		// go-imap lowers its own message count on EXPUNGE without calling
		// the Mailbox handler, so track deletions here; otherwise the next
		// arrivals would look like they were already counted.
		Expunge: func(uint32) {
			a.mu.Lock()
			if a.exists > 0 {
				a.exists--
			}
			a.mu.Unlock()
		},
	})
	if err != nil {
		return err
	}
	defer c.Close() //nolint:errcheck

	// Select the mailbox in read-only mode
	selectData, err := c.Select(serverMailbox(a.account, a.folder), nil).Wait()
	if err != nil {
		return err
	}
	if a.resync(selectData.NumMessages, uint32(selectData.UIDNext), selectData.UIDValidity) {
		wake()
	}

	// Start IDLE
	idleCmd, err := c.Idle()
	if err != nil {
		return err
	}

	for {
		select {
		case <-a.stop:
			idleCmd.Close() //nolint:errcheck,gosec
			idleCmd.Wait()  //nolint:errcheck,gosec
			return nil

		case <-newMail:
			select {
			case a.notify <- IdleUpdate{
				AccountID:  a.account.ID,
				FolderName: a.folder,
			}:
			case <-a.stop:
				idleCmd.Close() //nolint:errcheck,gosec
				idleCmd.Wait()  //nolint:errcheck,gosec
				return nil
			}

		case <-c.Closed():
			if err := idleCmd.Close(); err != nil {
				return err
			}
			return idleCmd.Wait()
		}
	}
}

// pollOnce checks the folder's newest message every pollInterval until an
// error or stop, and reports new mail: a message newer than the newest one
// seen. Deleting, archiving or moving the newest message makes an older one
// the newest, which is not reported. Returns nil if stopped cleanly.
func (a *accountIdle) pollOnce() error {
	for {
		emails, err := pollFetch(a.account, a.folder, 1, 0)
		if err != nil {
			return err
		}
		if len(emails) > 0 {
			e := emails[0]
			isNew := a.polled && e.UID != a.newestUID && e.Date.After(a.newestDate)
			if !a.polled || isNew {
				a.newestUID, a.newestDate = e.UID, e.Date
			}
			if isNew {
				select {
				case a.notify <- IdleUpdate{AccountID: a.account.ID, FolderName: a.folder}:
				case <-a.stop:
					return nil
				}
			}
		}
		a.polled = true

		select {
		case <-a.stop:
			return nil
		case <-time.After(pollInterval):
		}
	}
}

// setExists records an EXISTS count and reports whether it exceeds the
// tracked one. UIDNEXT is advanced by the same amount: it is not resent
// during IDLE, and UIDs grow by at least one per message, so the estimate
// never exceeds the server's value and a reconnect does not miss mail.
func (a *accountIdle) setExists(n uint32) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	grew := n > a.exists
	if grew && a.uidNext != 0 {
		a.uidNext += n - a.exists
	}
	a.exists = n
	return grew
}

// resync adopts a fresh SELECT's counters and reports whether UIDNEXT moved
// past the previous session's, meaning mail arrived while disconnected.
func (a *accountIdle) resync(exists, uidNext, uidValidity uint32) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	grew := a.uidNext != 0 && uidValidity == a.uidValidity && uidNext > a.uidNext
	a.uidValidity = uidValidity
	a.exists = exists
	a.uidNext = uidNext
	return grew
}
