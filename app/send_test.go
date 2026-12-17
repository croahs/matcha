package app

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/floatpane/matcha/config"
	"github.com/floatpane/matcha/daemonclient"
	"github.com/floatpane/matcha/tui"
)

func draftSaved(id string) bool {
	cache, err := config.LoadDraftsCache()
	return err == nil && slices.ContainsFunc(cache.Drafts, func(d config.Draft) bool { return d.ID == id })
}

// sendSavedDraft saves a draft, sends it from a composer and returns its ID
// once the send command has finished.
func sendSavedDraft(t *testing.T, m *Model, release func()) (draftID string) {
	t.Helper()
	composer := tui.NewComposerWithAccounts(m.config.Accounts, "acct", "you@example.com", "Hi", "Body", true)
	draft := composer.ToDraft()
	if err := config.SaveDraft(draft); err != nil {
		t.Fatal(err)
	}
	composer.SetDraftID(draft.ID)
	m.current = composer
	msgs := startCmds(updateQuickly(t, m, tui.SendEmailMsg{To: "you@example.com", Subject: "Hi", Body: "Body", AccountID: "acct"}))
	release()
	m.Update(awaitMsg[sendFinishedMsg](t, msgs, nil))
	return draft.ID
}

// In daemon mode the app is not told when the send succeeds, so it must not
// delete the draft when the undo window ends: the daemon does, after the
// email went out.
func TestDelayExpiryLeavesTheDraftToTheDaemon(t *testing.T) {
	useFreshHome(t)
	fake := newFakeService(true)
	release := useSlowService(t, fake)
	m := newConfiguredModel(t)
	draftID := sendSavedDraft(t, m, release)
	if m.pendingJobID != "job" {
		t.Fatalf("pendingJobID = %q, want the queued job", m.pendingJobID)
	}

	m.Update(tui.EmailDelayExpiredMsg{JobID: "job"})
	backgroundWrites.Wait()

	if !draftSaved(draftID) {
		t.Fatal("the draft was deleted when the undo window ended, before the daemon sent the email")
	}
	if got := fake.draftIDsQueued(); !slices.Equal(got, []string{draftID}) {
		t.Fatalf("the daemon was told draft %q, want %q", got, draftID)
	}
	if m.pendingDraftID != "" {
		t.Errorf("pendingDraftID = %q after the undo window, want it cleared", m.pendingDraftID)
	}
}

// With no daemon the email is sent before the app hears back (it reports no
// job), so its draft goes once the notice is over, as before.
func TestDirectSendDeletesTheDraftOnSuccess(t *testing.T) {
	useFreshHome(t)
	m := newConfiguredModel(t)
	composer := tui.NewComposerWithAccounts(m.config.Accounts, "acct", "you@example.com", "Hi", "Body", true)
	draft := composer.ToDraft()
	if err := config.SaveDraft(draft); err != nil {
		t.Fatal(err)
	}
	composer.SetDraftID(draft.ID)
	m.current = composer
	m.pendingDraftID = draft.ID
	m.previousModel = composer

	m.Update(tui.EmailQueuedMsg{JobID: "", DelaySeconds: 5})
	m.Update(tui.EmailDelayExpiredMsg{JobID: ""})
	backgroundWrites.Wait()

	if draftSaved(draft.ID) {
		t.Fatal("the draft of an email that was sent survived")
	}
	if m.current != composer {
		t.Fatal("the end of the notice moved the user away from what they were doing")
	}
}

// failingCancelService cannot cancel: the email has already left.
type failingCancelService struct{ daemonclient.Service }

func (failingCancelService) CancelEmail(string) error { return errors.New("job not found") }

// A failed undo means the email probably went out. It used to come back as a
// failed send, which restored the composer and invited a duplicate.
func TestFailedUndoDoesNotRestoreTheComposer(t *testing.T) {
	useFreshHome(t)
	m := newConfiguredModel(t)
	composer := tui.NewComposerWithAccounts(m.config.Accounts, "acct", "you@example.com", "Hi", "Body", true)
	m.previousModel = composer
	m.current = m.newHomeMenu()
	m.service = failingCancelService{}
	m.pendingJobID = "job"
	m.pendingDraftID = "draft-1"
	m.sendNotice = "Message sent (u to undo)"

	for _, msg := range runBatch(m.undoSendCmd()) {
		m.Update(msg)
	}

	if getCurrentComposer(m.current) != nil {
		t.Fatal("a failed undo brought the composer back")
	}
	if !m.showErrorNotif {
		t.Fatal("a failed undo showed no toast")
	}
	toast := m.errorToast.Message
	if strings.Contains(toast, "Failed to send") || !strings.Contains(toast, "may have already been sent") {
		t.Fatalf("toast = %q, want it to say the email may have already been sent", toast)
	}
	if m.sendNotice != "" || m.pendingDraftID != "" || m.previousModel != nil {
		t.Errorf("state left behind: notice %q, draft %q, previous model %T", m.sendNotice, m.pendingDraftID, m.previousModel)
	}
}

// sendServerDraft sends a composer opened from the server draft ref and
// returns once the send command has finished.
func sendServerDraft(t *testing.T, m *Model, release func(), ref tui.ServerDraftRef) {
	t.Helper()
	composer := tui.NewComposerWithAccounts(m.config.Accounts, "acct", "you@example.com", "Hi", "Body", true)
	composer.SetServerDraft(&ref)
	m.current = composer
	msgs := startCmds(updateQuickly(t, m, tui.SendEmailMsg{To: "you@example.com", Subject: "Hi", Body: "Body", AccountID: "acct"}))
	release()
	m.Update(awaitMsg[sendFinishedMsg](t, msgs, nil))
	if m.pendingJobID != "job" {
		t.Fatalf("pendingJobID = %q, want the queued job", m.pendingJobID)
	}
}

func (f *fakeService) deletes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.deleted...)
}

// assertServerDraftLeftToDaemon checks that the app deleted nothing on the
// server and handed the server draft to the daemon with the email.
func assertServerDraftLeftToDaemon(t *testing.T, fake *fakeService, ref tui.ServerDraftRef, when string) {
	t.Helper()
	// The app used to delete in a goroutine of its own: give one time to run.
	for deadline := time.Now().Add(200 * time.Millisecond); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if got := fake.deletes(); len(got) != 0 {
			t.Fatalf("the server draft was deleted %s, before the daemon delivered the email: %v", when, got)
		}
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.serverDrafts) != 1 || fake.serverDrafts[0] == nil || *fake.serverDrafts[0] != ref {
		t.Fatalf("the daemon was told server draft %v, want %v", fake.serverDrafts, ref)
	}
}

var testServerDraft = tui.ServerDraftRef{AccountID: "acct", Folder: "Drafts", UID: 7}

// The daemon deletes the server copy of an edited draft once the email is
// delivered; the end of the undo window says nothing about delivery.
func TestDelayExpiryLeavesTheServerDraftToTheDaemon(t *testing.T) {
	useFreshHome(t)
	fake := newFakeService(true)
	release := useSlowService(t, fake)
	m := newConfiguredModel(t)
	sendServerDraft(t, m, release, testServerDraft)

	m.Update(tui.EmailDelayExpiredMsg{JobID: "job"})
	backgroundWrites.Wait()

	assertServerDraftLeftToDaemon(t, fake, testServerDraft, "when the undo window ended")
}

// Quitting while the daemon still holds the email must not delete the
// server draft: the delivery can still fail.
func TestQuitBeforeDeliveryLeavesTheServerDraftToTheDaemon(t *testing.T) {
	useFreshHome(t)
	fake := newFakeService(true)
	release := useSlowService(t, fake)
	m := newConfiguredModel(t)
	sendServerDraft(t, m, release, testServerDraft)

	m.quit()
	backgroundWrites.Wait()

	assertServerDraftLeftToDaemon(t, fake, testServerDraft, "on quit")
}

// An undone send keeps the server draft, and the composer that comes back
// still knows it, so a later send hands it to the daemon again.
func TestUndoKeepsTheServerDraft(t *testing.T) {
	useFreshHome(t)
	fake := newFakeService(true)
	release := useSlowService(t, fake)
	m := newConfiguredModel(t)
	sendServerDraft(t, m, release, testServerDraft)

	m.Update(m.undoSendCmd()())
	m.Update(tui.EmailDelayExpiredMsg{JobID: "job"})
	backgroundWrites.Wait()

	assertServerDraftLeftToDaemon(t, fake, testServerDraft, "after an undo")
	composer := getCurrentComposer(m.current)
	if composer == nil || composer.ServerDraft() == nil || *composer.ServerDraft() != testServerDraft {
		t.Fatal("the composer that came back lost its server draft")
	}
}
