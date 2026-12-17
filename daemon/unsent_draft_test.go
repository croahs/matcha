package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/floatpane/matcha/config"
	"github.com/floatpane/matcha/daemonrpc"
)

// unsentDraft is an email as the composer hands it to the daemon: every
// draft field set, a file attachment and a forwarded attachment.
func unsentDraft(t *testing.T) config.Draft {
	t.Helper()
	att := filepath.Join(t.TempDir(), "report.pdf")
	if err := os.WriteFile(att, []byte("%PDF report"), 0o600); err != nil {
		t.Fatal(err)
	}
	return config.Draft{
		ID:              "draft-1",
		To:              "to@example.com",
		Cc:              "cc@example.com",
		Bcc:             "bcc@example.com",
		Subject:         "Hello",
		Body:            "the text he wrote",
		AttachmentPaths: []string{att},
		AccountID:       outboxAccountID,
		FromOverride:    "alias@example.com",
		InReplyTo:       "<parent@example.com>",
		References:      []string{"<root@example.com>", "<parent@example.com>"},
		QuotedText:      "> earlier",
		SignPGP:         true,
		Forwarded: &config.ForwardedMessage{
			HeaderText: "---------- Forwarded message ---------",
			Text:       "original",
			Attachments: []config.ForwardedAttachment{
				{Filename: "photo.jpg", MIMEType: "image/jpeg", Data: []byte{0xff, 0xd8, 0x01}},
			},
		},
	}
}

func queueDraftEmail(t *testing.T, d *Daemon, delaySeconds int, draft config.Draft) string {
	t.Helper()
	raw, err := json.Marshal(daemonrpc.QueueEmailParams{
		Email: daemonrpc.SendEmailParams{
			AccountID:   outboxAccountID,
			To:          []string{"to@example.com"},
			Subject:     draft.Subject,
			Body:        "the text he wrote",
			Attachments: map[string][]byte{"report.pdf": []byte("%PDF report"), "photo.jpg": {0xff, 0xd8, 0x01}},
			DraftID:     draft.ID,
			Draft:       &draft,
		},
		DelaySeconds: delaySeconds,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := d.handleQueueEmail(context.Background(), nil, raw)
	if err != nil {
		t.Fatalf("handleQueueEmail: %v", err)
	}
	return res.(daemonrpc.QueueEmailResult).JobID
}

// checkKeptDraft fails unless the local drafts hold want, whole, as the
// only draft.
func checkKeptDraft(t *testing.T, want config.Draft) {
	t.Helper()
	all := config.GetAllDrafts()
	if len(all) != 1 {
		t.Fatalf("local drafts after the failed send = %d, want 1", len(all))
	}
	got := all[0]
	got.CreatedAt, got.UpdatedAt = want.CreatedAt, want.UpdatedAt
	if !reflect.DeepEqual(got, want) {
		t.Errorf("kept draft =\n%+v\nwant\n%+v", got, want)
	}
}

func TestOutbox_FailedEmailKeptAsDraftWithAppOpen(t *testing.T) {
	isolateOutbox(t)
	d := newOutboxDaemon(t)
	conn := serveDaemon(t, d)
	roundTrip(t, conn, &daemonrpc.Request{ID: 1, Method: daemonrpc.MethodPing})
	want := unsentDraft(t)
	id := queueDraftEmail(t, d, 0, want)
	stubDelivery(t, func(daemonrpc.SendEmailParams) error { return errors.New("550 rejected") })

	d.sendOutboxEntry(outboxEntry(d, id))

	checkKeptDraft(t, want)
	msg, err := conn.ReceiveMessage()
	if err != nil {
		t.Fatal(err)
	}
	if msg.Event == nil || msg.Event.Type != daemonrpc.EventSendFailed {
		t.Fatalf("event = %+v, want SendFailed", msg.Event)
	}
	var ev daemonrpc.SendFailedEvent
	if err := json.Unmarshal(msg.Event.Data, &ev); err != nil {
		t.Fatal(err)
	}
	if !ev.DraftSaved || ev.JobID != id {
		t.Errorf("SendFailed event = %+v, want DraftSaved for job %s", ev, id)
	}
}

// With no client connected nobody is told, but the email is still kept;
// an older copy of the same draft is replaced by what was sent.
func TestOutbox_FailedEmailKeptAsDraftWithAppClosed(t *testing.T) {
	isolateOutbox(t)
	if err := config.SaveDraft(config.Draft{ID: "draft-1", Subject: "Hello", Body: "an older version"}); err != nil {
		t.Fatal(err)
	}
	d := newOutboxDaemon(t)
	want := unsentDraft(t)
	id := queueDraftEmail(t, d, 0, want)
	stubDelivery(t, func(daemonrpc.SendEmailParams) error { return errors.New("dial tcp: i/o timeout") })

	d.sendOutboxEntry(outboxEntry(d, id))

	checkKeptDraft(t, want)
}

func TestOutbox_FailedEmailKeptAsDraftAfterRestart(t *testing.T) {
	isolateOutbox(t)
	want := unsentDraft(t)
	id := queueDraftEmail(t, newOutboxDaemon(t), 0, want)

	d := newOutboxDaemon(t)
	d.loadOutbox()
	entry := outboxEntry(d, id)
	if entry == nil {
		t.Fatal("queued email was not restored after the daemon restarted")
	}
	stubDelivery(t, func(daemonrpc.SendEmailParams) error { return errors.New("550 rejected") })

	d.sendOutboxEntry(entry)

	checkKeptDraft(t, want)
}

func TestOutbox_FailedEmailDraftKeepsAttachments(t *testing.T) {
	isolateOutbox(t)
	id := queueDraftEmail(t, newOutboxDaemon(t), 0, unsentDraft(t))
	d := newOutboxDaemon(t)
	d.loadOutbox()
	stubDelivery(t, func(daemonrpc.SendEmailParams) error { return errors.New("550 rejected") })

	d.sendOutboxEntry(outboxEntry(d, id))

	kept := config.GetDraft("draft-1")
	if kept == nil {
		t.Fatal("no draft kept")
	}
	if len(kept.AttachmentPaths) != 1 {
		t.Fatalf("attachment paths = %v, want the one file", kept.AttachmentPaths)
	}
	if data, err := os.ReadFile(kept.AttachmentPaths[0]); err != nil || string(data) != "%PDF report" {
		t.Errorf("file attachment of the kept draft = %q, %v", data, err)
	}
	if kept.Forwarded == nil || len(kept.Forwarded.Attachments) != 1 ||
		!bytes.Equal(kept.Forwarded.Attachments[0].Data, []byte{0xff, 0xd8, 0x01}) {
		t.Errorf("forwarded attachment of the kept draft = %+v", kept.Forwarded)
	}
}

// A delivered email leaves no draft, nor the copy it was opened from.
func TestOutbox_DeliveredEmailLeavesNoDraft(t *testing.T) {
	isolateOutbox(t)
	saveTestDraft(t, "draft-1")
	d := newOutboxDaemon(t)
	id := queueDraftEmail(t, d, 0, unsentDraft(t))
	stubDelivery(t, func(daemonrpc.SendEmailParams) error { return nil })

	d.sendOutboxEntry(outboxEntry(d, id))

	if all := config.GetAllDrafts(); len(all) != 0 {
		t.Errorf("local drafts after delivery = %d, want none", len(all))
	}
}
