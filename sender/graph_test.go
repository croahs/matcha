package sender

import (
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/floatpane/matcha/config"
	"github.com/floatpane/matcha/internal/graphapi"
)

// TestGraphSendsThroughSendMail sends with each entry point from a graph
// account whose SMTP settings point at a counting listener: each must make
// exactly one sendMail POST and never dial SMTP.
func TestGraphSendsThroughSendMail(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close() //nolint:errcheck
	var dials atomic.Int32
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

	var mu sync.Mutex
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1.0/me/sendMail" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		raw, err := base64.StdEncoding.DecodeString(string(body))
		if err != nil {
			t.Errorf("sendMail body is not base64: %v", err)
		}
		mu.Lock()
		sent = append(sent, string(raw))
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	oldBase, oldToken := graphapi.BaseURL, graphapi.TokenFunc
	defer func() { graphapi.BaseURL, graphapi.TokenFunc = oldBase, oldToken }()
	graphapi.BaseURL = srv.URL + "/v1.0"
	graphapi.TokenFunc = func(string, bool) (string, error) { return "tok", nil }
	graphapi.ResetTokens()

	acct := &config.Account{
		Email: "me@example.com", Protocol: "graph", AuthMethod: "oauth2",
		ServiceProvider: config.ProviderCustom, SMTPServer: "127.0.0.1",
		SMTPPort: ln.Addr().(*net.TCPAddr).Port,
	}
	last := func() string {
		mu.Lock()
		defer mu.Unlock()
		if len(sent) == 0 {
			return ""
		}
		return sent[len(sent)-1]
	}

	if _, err := SendEmail(acct, []string{"to@example.com"}, nil, []string{"hidden@example.com"}, "Hi", "plain body", "", nil, nil, "", nil, false, false, false, false); err != nil {
		t.Fatalf("SendEmail: %v", err)
	}
	if msg := last(); !strings.Contains(msg, "Bcc: <hidden@example.com>\r\n") || !strings.Contains(msg, "To: to@example.com\r\n") {
		t.Errorf("SendEmail message lacks recipients:\n%s", msg)
	}

	raw := []byte("From: me@example.com\nTo: a@example.com\nSubject: patch\n\ndiff\n")
	if err := DeliverRaw(acct, []string{"a@example.com"}, raw); err != nil {
		t.Fatalf("DeliverRaw: %v", err)
	}

	if _, err := SendCalendarReply(acct, []string{"org@example.com"}, "Accepted: x", "ok", []byte("BEGIN:VCALENDAR\r\nMETHOD:REPLY\r\nEND:VCALENDAR\r\n"), "", nil); err != nil {
		t.Fatalf("SendCalendarReply: %v", err)
	}
	if msg := last(); !strings.Contains(msg, "method=REPLY") {
		t.Errorf("calendar reply not sent:\n%s", msg)
	}

	if _, err := SendEmail(acct, nil, nil, []string{"only-bcc@example.com"}, "Bcc only", "x", "", nil, nil, "", nil, false, false, false, false); err != nil {
		t.Fatalf("Bcc-only SendEmail: %v", err)
	}
	if msg := last(); strings.Contains(msg, "To:") || !strings.Contains(msg, "Bcc: <only-bcc@example.com>") {
		t.Errorf("Bcc-only message:\n%s", msg)
	}

	if len(sent) != 4 {
		t.Fatalf("sendMail POSTs = %d, want one per send", len(sent))
	}
	if n := dials.Load(); n != 0 {
		t.Fatalf("SMTP dialed %d times", n)
	}
}
