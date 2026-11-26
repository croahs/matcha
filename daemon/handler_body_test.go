package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/floatpane/matcha/backend/maildir" // register maildir backend
	"github.com/floatpane/matcha/config"
	"github.com/floatpane/matcha/daemonrpc"
)

// The body RPC must carry what RSVP and inline images need: the calendar
// flag and data, and the inline attachments' Content-ID and data.
func TestFetchEmailBodyKeepsCalendarAndInlineFields(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	for _, sub := range []string{"cur", "new", "tmp"} {
		if err := os.MkdirAll(filepath.Join(root, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	msg := strings.ReplaceAll(`From: org@example.com
To: me@example.com
Subject: Invitation
Message-ID: <inv@example.com>
MIME-Version: 1.0
Content-Type: multipart/mixed; boundary="m"

--m
Content-Type: text/html; charset=utf-8

<p>hi <img src="cid:logo"></p>
--m
Content-Type: image/png
Content-ID: <logo>
Content-Transfer-Encoding: base64

iVBORw0KGgo=
--m
Content-Type: text/calendar; method=REQUEST

BEGIN:VCALENDAR
END:VCALENDAR
--m--
`, "\n", "\r\n")
	if err := os.WriteFile(filepath.Join(root, "new", "1.local"), []byte(msg), 0o644); err != nil {
		t.Fatal(err)
	}

	d := New(&config.Config{Accounts: []config.Account{{ID: "md", Protocol: "maildir", MaildirPath: root}}})
	p, err := d.getProvider("md")
	if err != nil {
		t.Fatal(err)
	}
	emails, err := p.FetchEmails(context.Background(), "INBOX", 10, 0)
	if err != nil || len(emails) != 1 {
		t.Fatalf("FetchEmails = %v, %v", emails, err)
	}
	params, _ := json.Marshal(daemonrpc.FetchEmailBodyParams{AccountID: "md", Folder: "INBOX", UID: emails[0].UID})
	res, err := d.handleFetchEmailBody(context.Background(), nil, params)
	if err != nil {
		t.Fatal(err)
	}
	// Round-trip through JSON, as the wire does.
	wire, _ := json.Marshal(res)
	var got daemonrpc.FetchEmailBodyResult
	if err := json.Unmarshal(wire, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Attachments) != 2 {
		t.Fatalf("attachments = %+v", got.Attachments)
	}
	img, cal := got.Attachments[0], got.Attachments[1]
	if img.ContentID != "logo" || !img.Inline || len(img.Data) == 0 {
		t.Errorf("inline image lost fields: %+v", img)
	}
	if !cal.IsCalendarInvite || !strings.Contains(string(cal.CalendarData), "BEGIN:VCALENDAR") {
		t.Errorf("calendar invite lost fields: %+v", cal)
	}
}
