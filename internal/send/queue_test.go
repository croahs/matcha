package send

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/floatpane/matcha/config"
	"github.com/floatpane/matcha/daemonclient"
	"github.com/floatpane/matcha/tui"
)

type queueService struct {
	daemonclient.Service
	jobID   string
	draftID string
	draft   *config.Draft
}

func (s *queueService) QueueEmail(_ string, _, _, _ []string, _, _, _ string, _, _ map[string][]byte, _ string, _ []string, _, _, _, _ bool, _ int, _ []byte, draft *config.Draft, _ *tui.ServerDraftRef) (string, error) {
	s.draft = draft
	if draft != nil {
		s.draftID = draft.ID
	}
	return s.jobID, nil
}

func queueMessage(t *testing.T, svc *queueService) tea.Msg {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	deps := &Dependencies{
		Service: svc,
		Config:  &config.Config{Accounts: []config.Account{{ID: "a", Email: "a@example.com"}}},
	}
	return SendEmailCmd(deps, tui.SendEmailMsg{To: "b@example.com", Subject: "s", Body: "b", AccountID: "a", DraftID: "draft-1"})()
}

func TestSendEmailQueuedJobOpensUndoWindowAndCarriesDraft(t *testing.T) {
	svc := &queueService{jobID: "job-1"}
	msg := queueMessage(t, svc)
	queued, ok := msg.(tui.EmailQueuedMsg)
	if !ok || queued.JobID != "job-1" || queued.DelaySeconds != 5 {
		t.Fatalf("a queued send returned %#v, want EmailQueuedMsg for job-1 with the 5s default delay", msg)
	}
	if svc.draftID != "draft-1" {
		t.Errorf("service got draft %q, want draft-1", svc.draftID)
	}
}

// The daemon saves the draft it is handed if delivery fails, so it must be
// the whole email as written, under the composer's draft ID.
func TestSendEmailHandsTheDaemonTheWholeDraft(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	att := filepath.Join(t.TempDir(), "report.pdf")
	if err := os.WriteFile(att, []byte("%PDF"), 0o600); err != nil {
		t.Fatal(err)
	}
	fwd := &config.ForwardedMessage{HeaderText: "fwd", Text: "original"}
	svc := &queueService{jobID: "job-1"}
	deps := &Dependencies{
		Service: svc,
		Config:  &config.Config{Accounts: []config.Account{{ID: "a", Email: "a@example.com", CatchAll: true}}},
	}
	SendEmailCmd(deps, tui.SendEmailMsg{
		To: "b@example.com", Cc: "c@example.com", Bcc: "d@example.com",
		Subject: "s", Body: "typed", AttachmentPaths: []string{att},
		InReplyTo: "<p@x>", References: []string{"<r@x>", "<p@x>"},
		AccountID: "a", FromOverride: "alias@example.com", QuotedText: "> q",
		Forwarded: fwd, Signature: "-- sig",
		DraftID: "draft-1",
	})()

	want := &config.Draft{
		ID: "draft-1", To: "b@example.com", Cc: "c@example.com", Bcc: "d@example.com",
		Subject: "s", Body: "typed", AttachmentPaths: []string{att},
		AccountID: "a", FromOverride: "alias@example.com",
		InReplyTo: "<p@x>", References: []string{"<r@x>", "<p@x>"},
		QuotedText: "> q", Forwarded: fwd,
	}
	if !reflect.DeepEqual(svc.draft, want) {
		t.Errorf("draft handed to the daemon =\n%+v\nwant\n%+v", svc.draft, want)
	}
}
