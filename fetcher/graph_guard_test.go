package fetcher

import (
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"github.com/floatpane/matcha/config"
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

// legacyEntryPoints are the fetcher's Sent/Trash/Archive wrappers that
// looked their mailbox up over IMAP before calling the generic function.
func legacyEntryPoints(acct *config.Account) map[string]func() error {
	const uid = 1
	return map[string]func() error{
		"FetchSentEmails":       func() error { _, err := FetchSentEmails(acct, 10, 0); return err },
		"FetchSentEmailBody":    func() error { _, _, _, err := FetchSentEmailBody(acct, uid); return err },
		"FetchSentAttachment":   func() error { _, err := FetchSentAttachment(acct, uid, "1", ""); return err },
		"DeleteSentEmail":       func() error { return DeleteSentEmail(acct, uid) },
		"ArchiveSentEmail":      func() error { return ArchiveSentEmail(acct, uid) },
		"FetchTrashEmails":      func() error { _, err := FetchTrashEmails(acct, 10, 0); return err },
		"FetchArchiveEmails":    func() error { _, err := FetchArchiveEmails(acct, 10, 0); return err },
		"FetchTrashEmailBody":   func() error { _, _, _, err := FetchTrashEmailBody(acct, uid); return err },
		"FetchArchiveEmailBody": func() error { _, _, _, err := FetchArchiveEmailBody(acct, uid); return err },
		"FetchTrashAttachment":  func() error { _, err := FetchTrashAttachment(acct, uid, "1", ""); return err },
		"FetchArchiveAttach":    func() error { _, err := FetchArchiveAttachment(acct, uid, "1", ""); return err },
		"DeleteTrashEmail":      func() error { return DeleteTrashEmail(acct, uid) },
		"DeleteArchiveEmail":    func() error { return DeleteArchiveEmail(acct, uid) },
		"AppendToSentMailbox":   func() error { return AppendToSentMailbox(acct, []byte("x")) },
	}
}

func TestGraphLegacyWrappersNeverDialIMAP(t *testing.T) {
	acct, dials := graphTrapAccount(t)
	startFakeGraph(t)
	for name, call := range legacyEntryPoints(acct) {
		if err := call(); errors.Is(err, ErrIMAPDisabled) {
			t.Errorf("%s reached the IMAP dial", name)
		}
	}
	if n := dials.Load(); n != 0 {
		t.Fatalf("IMAP dialed %d times", n)
	}
}
