package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/floatpane/matcha/daemonrpc"
)

// fakeNotifier puts a notify-send on PATH that records each notification
// it is asked to show, and returns a func that reads them back. When
// queuedFile is set, a notification shown while that file exists is
// recorded as "still queued".
func fakeNotifier(t *testing.T, queuedFile string) func() []string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("notifications are checked through notify-send, which the daemon uses on Linux")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "notifications")
	script := "#!/bin/sh\nprintf '%s|%s\\n' \"$1\" \"$2\" >> '" + log + "'\n"
	if queuedFile != "" {
		script += "if [ -e '" + queuedFile + "' ]; then echo 'still queued' >> '" + log + "'; fi\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "notify-send"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	return func() []string {
		data, err := os.ReadFile(log)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	}
}

const failedSendNotification = "Matcha|Email to to@example.com was not sent. It is in Drafts in Matcha."

func TestOutbox_FailedEmailNotifiesWithAppClosed(t *testing.T) {
	isolateOutbox(t)
	shown := fakeNotifier(t, "")
	d := newOutboxDaemon(t)
	id := queueDraftEmail(t, d, 0, unsentDraft(t))
	stubDelivery(t, func(daemonrpc.SendEmailParams) error { return errors.New("550 rejected") })

	d.sendOutboxEntry(outboxEntry(d, id))

	got := shown()
	if len(got) != 1 || got[0] != failedSendNotification {
		t.Fatalf("notifications = %q, want one %q", got, failedSendNotification)
	}
	for _, private := range []string{"Hello", "the text he wrote"} {
		if strings.Contains(got[0], private) {
			t.Errorf("notification %q shows %q", got[0], private)
		}
	}
}

func TestOutbox_FailedEmailDoesNotNotifyWithAppOpen(t *testing.T) {
	isolateOutbox(t)
	shown := fakeNotifier(t, "")
	d := newOutboxDaemon(t)
	conn := serveDaemon(t, d)
	roundTrip(t, conn, &daemonrpc.Request{ID: 1, Method: daemonrpc.MethodPing})
	id := queueDraftEmail(t, d, 0, unsentDraft(t))
	stubDelivery(t, func(daemonrpc.SendEmailParams) error { return errors.New("550 rejected") })

	d.sendOutboxEntry(outboxEntry(d, id))

	if got := shown(); len(got) != 0 {
		t.Errorf("notifications with a Matcha window open = %q, want none", got)
	}
}

func TestOutbox_DeliveredEmailDoesNotNotify(t *testing.T) {
	isolateOutbox(t)
	shown := fakeNotifier(t, "")
	d := newOutboxDaemon(t)
	id := queueDraftEmail(t, d, 0, unsentDraft(t))
	stubDelivery(t, func(daemonrpc.SendEmailParams) error { return nil })

	d.sendOutboxEntry(outboxEntry(d, id))

	if got := shown(); len(got) != 0 {
		t.Errorf("notifications for a delivered email = %q, want none", got)
	}
}

// A step after delivery that panics is reported as a failure, but the email
// went out, so the desktop is not told it was not sent.
func TestOutbox_DeliveredEmailDoesNotNotifyWhenALaterStepPanics(t *testing.T) {
	isolateOutbox(t)
	shown := fakeNotifier(t, "")
	d := newOutboxDaemon(t)
	useDraftProvider(t, d)
	syncFolder = func(*Daemon, string, string) { panic("sync") }
	id := queueServerDraftEmail(t, d, 0)
	stubDelivery(t, func(daemonrpc.SendEmailParams) error { return nil })

	d.sendOutboxEntry(outboxEntry(d, id))

	if got := shown(); len(got) != 0 {
		t.Errorf("notifications for a delivered email = %q, want none", got)
	}
}

// An email queued before a restart and failing after it is notified once.
// The notification comes only after its outbox file is gone, so a stop at
// any point cannot make the next start send and notify it again.
func TestOutbox_FailedEmailNotifiesOnceAcrossRestarts(t *testing.T) {
	dir := isolateOutbox(t)
	id := queueDraftEmail(t, newOutboxDaemon(t), 0, unsentDraft(t))
	shown := fakeNotifier(t, filepath.Join(dir, id+".json"))
	stubDelivery(t, func(daemonrpc.SendEmailParams) error { return errors.New("550 rejected") })

	d := newOutboxDaemon(t)
	d.loadOutbox()
	d.sendOutboxEntry(outboxEntry(d, id))

	d = newOutboxDaemon(t)
	d.loadOutbox()
	if entry := outboxEntry(d, id); entry != nil {
		d.sendOutboxEntry(entry)
	}

	got := shown()
	if len(got) != 1 || got[0] != failedSendNotification {
		t.Fatalf("notifications across two restarts = %q, want one %q", got, failedSendNotification)
	}
}

// An email the daemon holds no draft for is not in Drafts, so the
// notification does not say it is.
func TestOutbox_FailedEmailWithoutDraftNotifiesWithoutDrafts(t *testing.T) {
	isolateOutbox(t)
	shown := fakeNotifier(t, "")
	d := newOutboxDaemon(t)
	id := queueEmail(t, d, 0, "")
	stubDelivery(t, func(daemonrpc.SendEmailParams) error { return errors.New("550 rejected") })

	d.sendOutboxEntry(outboxEntry(d, id))

	want := "Matcha|Email to to@example.com was not sent."
	if got := shown(); len(got) != 1 || got[0] != want {
		t.Fatalf("notifications = %q, want one %q", got, want)
	}
}

// An email with no To is named by its Cc, not its Bcc.
func TestOutbox_FailedEmailNamesCcNotBcc(t *testing.T) {
	isolateOutbox(t)
	shown := fakeNotifier(t, "")
	d := newOutboxDaemon(t)
	id := queueEmail(t, d, 0, "")
	entry := outboxEntry(d, id)
	entry.Params.To, entry.Params.Cc, entry.Params.Bcc = nil, []string{"cc@example.com"}, []string{"bcc@example.com"}
	stubDelivery(t, func(daemonrpc.SendEmailParams) error { return errors.New("550 rejected") })

	d.sendOutboxEntry(entry)

	want := "Matcha|Email to cc@example.com was not sent."
	if got := shown(); len(got) != 1 || got[0] != want {
		t.Fatalf("notifications = %q, want one %q", got, want)
	}
}

// DisableNotifications silences a failed send too, with the app closed.
func TestOutbox_FailedEmailDoesNotNotifyWithNotificationsDisabled(t *testing.T) {
	isolateOutbox(t)
	shown := fakeNotifier(t, "")
	d := newOutboxDaemon(t)
	d.config.DisableNotifications = true
	id := queueEmail(t, d, 0, "")
	stubDelivery(t, func(daemonrpc.SendEmailParams) error { return errors.New("550 rejected") })

	d.sendOutboxEntry(outboxEntry(d, id))

	if got := shown(); len(got) != 0 {
		t.Fatalf("notifications = %q, want none", got)
	}
}
