package fetcher

import (
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"github.com/floatpane/matcha/backend"
	"github.com/floatpane/matcha/config"
	"github.com/floatpane/matcha/sender"
)

// legacyListener accepts TCP connections and counts them, so a test can
// prove that nothing dialed the IMAP or SMTP address it stands for.
func legacyListener(t *testing.T) (port int, dials *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() }) //nolint:errcheck
	dials = new(atomic.Int32)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			dials.Add(1)
			c.Close() //nolint:errcheck
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, dials
}

// graphTrapAccount is a graph account whose IMAP and SMTP settings point at
// counting listeners: any legacy dial shows up as a connection.
func graphTrapAccount(t *testing.T) (*config.Account, *atomic.Int32) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	port, dials := legacyListener(t)
	return &config.Account{
		ID:              "graph-acct",
		Email:           "me@example.com",
		Protocol:        "graph",
		ServiceProvider: config.ProviderCustom,
		AuthMethod:      "oauth2",
		IMAPServer:      "127.0.0.1",
		IMAPPort:        port,
		SMTPServer:      "127.0.0.1",
		SMTPPort:        port,
	}, dials
}

func TestHasBackendProviderGraph(t *testing.T) {
	if !hasBackendProvider(&config.Account{Protocol: "graph"}) {
		t.Fatal("graph accounts must use the backend provider")
	}
	if hasBackendProvider(&config.Account{Protocol: "imap"}) || hasBackendProvider(&config.Account{}) {
		t.Fatal("IMAP accounts must keep the IMAP path")
	}
}

func TestGraphConnectRefusesIMAP(t *testing.T) {
	acct, dials := graphTrapAccount(t)
	if _, err := connect(acct); !errors.Is(err, ErrIMAPDisabled) {
		t.Fatalf("connect: got %v, want ErrIMAPDisabled", err)
	}
	if n := dials.Load(); n != 0 {
		t.Fatalf("IMAP dialed %d times", n)
	}
}

// graphEntryPoints are every fetcher and sender entry point that takes an
// account, called for message "m1" of the fake Graph mailbox.
func graphEntryPoints(acct *config.Account, uid uint32) map[string]func() error {
	uids := []uint32{uid}
	return map[string]func() error{
		"SearchMailbox":              func() error { _, err := SearchMailbox(acct, "INBOX", backend.ParseSearchQuery("from:ann")); return err },
		"FetchMailboxEmails":         func() error { _, err := FetchMailboxEmails(acct, "INBOX", 10, 0); return err },
		"FetchMailboxEmails Starred": func() error { _, err := FetchMailboxEmails(acct, FolderStarred, 10, 0); return err },
		"FetchEmailBodyFromMailbox":  func() error { _, _, _, err := FetchEmailBodyFromMailbox(acct, "INBOX", uid); return err },
		"FetchAttachmentFromMailbox": func() error { _, err := FetchAttachmentFromMailbox(acct, "INBOX", uid, "2", ""); return err },
		"MarkEmailAsReadInMailbox":   func() error { return MarkEmailAsReadInMailbox(acct, "INBOX", uid) },
		"MarkEmailAsUnreadInMailbox": func() error { return MarkEmailAsUnreadInMailbox(acct, "INBOX", uid) },
		"DeleteEmailFromMailbox":     func() error { return DeleteEmailFromMailbox(acct, "INBOX", uid) },
		"ArchiveEmailFromMailbox":    func() error { return ArchiveEmailFromMailbox(acct, "INBOX", uid) },
		"DeleteEmailsFromMailbox":    func() error { return DeleteEmailsFromMailbox(acct, "INBOX", uids) },
		"ArchiveEmailsFromMailbox":   func() error { return ArchiveEmailsFromMailbox(acct, "INBOX", uids) },
		"MoveEmailsToFolder":         func() error { return MoveEmailsToFolder(acct, uids, "INBOX", FolderSent) },
		"MoveEmailToFolder":          func() error { return MoveEmailToFolder(acct, uid, "INBOX", FolderTrash) },
		"FetchEmails":                func() error { _, err := FetchEmails(acct, 10, 0); return err },
		"FetchEmailBody":             func() error { _, _, _, err := FetchEmailBody(acct, uid); return err },
		"FetchAttachment":            func() error { _, err := FetchAttachment(acct, uid, "2", ""); return err },
		"DeleteEmail":                func() error { return DeleteEmail(acct, uid) },
		"ArchiveEmail":               func() error { return ArchiveEmail(acct, uid) },
		"FetchSentEmails":            func() error { _, err := FetchSentEmails(acct, 10, 0); return err },
		"FetchSentEmailBody":         func() error { _, _, _, err := FetchSentEmailBody(acct, uid); return err },
		"FetchSentAttachment":        func() error { _, err := FetchSentAttachment(acct, uid, "2", ""); return err },
		"DeleteSentEmail":            func() error { return DeleteSentEmail(acct, uid) },
		"ArchiveSentEmail":           func() error { return ArchiveSentEmail(acct, uid) },
		"AppendToSentMailbox":        func() error { return AppendToSentMailbox(acct, []byte("x")) },
		"FetchTrashEmails":           func() error { _, err := FetchTrashEmails(acct, 10, 0); return err },
		"FetchArchiveEmails":         func() error { _, err := FetchArchiveEmails(acct, 10, 0); return err },
		"FetchTrashEmailBody":        func() error { _, _, _, err := FetchTrashEmailBody(acct, uid); return err },
		"FetchArchiveEmailBody":      func() error { _, _, _, err := FetchArchiveEmailBody(acct, uid); return err },
		"FetchTrashAttachment":       func() error { _, err := FetchTrashAttachment(acct, uid, "2", ""); return err },
		"FetchArchiveAttachment":     func() error { _, err := FetchArchiveAttachment(acct, uid, "2", ""); return err },
		"DeleteTrashEmail":           func() error { return DeleteTrashEmail(acct, uid) },
		"DeleteArchiveEmail":         func() error { return DeleteArchiveEmail(acct, uid) },
		"FetchFolders":               func() error { _, err := FetchFolders(acct); return err },
		"FetchFolderEmails":          func() error { _, err := FetchFolderEmails(acct, FolderArchive, 10, 0); return err },
		"FetchFolderEmailBody":       func() error { _, _, _, err := FetchFolderEmailBody(acct, FolderArchive, uid); return err },
		"FetchFolderAttachment":      func() error { _, err := FetchFolderAttachment(acct, FolderArchive, uid, "2", ""); return err },
		"FetchRawMessageFromMailbox": func() error { _, err := FetchRawMessageFromMailbox(acct, "INBOX", uid); return err },
		"DeleteFolderEmail":          func() error { return DeleteFolderEmail(acct, FolderSent, uid) },
		"ArchiveFolderEmail":         func() error { return ArchiveFolderEmail(acct, FolderSent, uid) },
		"SyncFolderEmails":           func() error { _, err := SyncFolderEmails(acct, "INBOX"); return err },
		"SyncFolderEmails Starred":   func() error { _, err := SyncFolderEmails(acct, FolderStarred); return err },
		"sender.SendEmail": func() error {
			_, err := sender.SendEmail(acct, []string{"a@example.com"}, nil, []string{"b@example.com"}, "s", "body", "", nil, nil, "", nil, false, false, false, false)
			return err
		},
		"sender.DeliverRaw": func() error {
			return sender.DeliverRaw(acct, []string{"a@example.com"}, []byte("To: a@example.com\r\nSubject: s\r\n\r\nbody"))
		},
		"sender.SendCalendarReply": func() error {
			_, err := sender.SendCalendarReply(acct, []string{"a@example.com"}, "s", "body", []byte("BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n"), "", nil)
			return err
		},
	}
}

// TestGraphNeverDialsIMAPOrSMTP drives every fetcher and sender entry point
// for a graph account against a fake Graph server. Each must succeed, and
// the IMAP/SMTP listener the account names must see no connection.
func TestGraphNeverDialsIMAPOrSMTP(t *testing.T) {
	acct, dials := graphTrapAccount(t)
	startFakeGraph(t)
	emails, err := FetchMailboxEmails(acct, "INBOX", 10, 0)
	if err != nil || len(emails) != 1 {
		t.Fatalf("listing: %v, %v", emails, err)
	}
	for name, call := range graphEntryPoints(acct, emails[0].UID) {
		if err := call(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := dials.Load(); n != 0 {
		t.Fatalf("legacy protocol dialed %d times", n)
	}
}
