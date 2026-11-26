package rawmime

import (
	"strings"
	"testing"
)

func crlf(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }

func TestCalendarPartInAlternative(t *testing.T) {
	msg := crlf(`From: org@example.com
To: me@example.com
Subject: Invitation
MIME-Version: 1.0
Content-Type: multipart/alternative; boundary="b1"

--b1
Content-Type: text/plain; charset=utf-8

You are invited.
--b1
Content-Type: text/calendar; charset=utf-8; method=REQUEST
Content-Transfer-Encoding: base64

QkVHSU46VkNBTEVOREFSDQpNRVRIT0Q6UkVRVUVTVA0KRU5EOlZDQUxFTkRBUg0K
--b1--
`)
	body, mimeType, atts, err := Parse(strings.NewReader(msg))
	if err != nil {
		t.Fatal(err)
	}
	if mimeType != "text/plain" || !strings.Contains(body, "You are invited.") {
		t.Fatalf("body = %q (%s)", body, mimeType)
	}
	if len(atts) != 1 || !atts[0].IsCalendarInvite {
		t.Fatalf("attachments = %+v, want one calendar invite", atts)
	}
	if !strings.Contains(string(atts[0].Data), "METHOD:REQUEST") {
		t.Fatalf("calendar data = %q", atts[0].Data)
	}
	data, err := Part(strings.NewReader(msg), atts[0].PartID)
	if err != nil || !strings.Contains(string(data), "BEGIN:VCALENDAR") {
		t.Fatalf("Part(%s) = %q, %v", atts[0].PartID, data, err)
	}
}

func TestCharsetAndAttachmentsWithoutDisposition(t *testing.T) {
	// Latin-1 "blåbær" in quoted-printable, an image referenced by CID with
	// no Content-Disposition, a PDF with only a name parameter, and a second
	// HTML part (a forwarded message) that must not replace the first.
	msg := crlf(`From: a@example.com
To: me@example.com
Subject: test
MIME-Version: 1.0
Content-Type: multipart/mixed; boundary="m"

--m
Content-Type: multipart/related; boundary="r"

--r
Content-Type: text/html; charset=iso-8859-1
Content-Transfer-Encoding: quoted-printable

<p>bl=E5b=E6r <img src=3D"cid:logo@x"></p>
--r
Content-Type: image/png
Content-ID: <logo@x>
Content-Transfer-Encoding: base64

iVBORw0KGgo=
--r--
--m
Content-Type: application/pdf; name="report.pdf"
Content-Transfer-Encoding: base64

JVBERi0=
--m
Content-Type: text/html; charset=utf-8

<p>second</p>
--m--
`)
	body, mimeType, atts, err := Parse(strings.NewReader(msg))
	if err != nil {
		t.Fatal(err)
	}
	if mimeType != "text/html" || body != "<p>blåbær <img src=\"cid:logo@x\"></p>" {
		t.Fatalf("body = %q (%s)", body, mimeType)
	}
	if len(atts) != 2 {
		t.Fatalf("attachments = %+v, want image and pdf", atts)
	}
	img, pdf := atts[0], atts[1]
	if img.ContentID != "logo@x" || !img.Inline || img.MIMEType != "image/png" || len(img.Data) == 0 {
		t.Fatalf("inline image = %+v", img)
	}
	if pdf.Filename != "report.pdf" || pdf.Inline || string(pdf.Data) != "%PDF-" {
		t.Fatalf("pdf = %+v", pdf)
	}
}

func TestSinglePartLatin1Plain(t *testing.T) {
	msg := crlf("Subject: x\nContent-Type: text/plain; charset=windows-1252\nContent-Transfer-Encoding: 8bit\n\n") + "caf\xe9\r\n"
	body, mimeType, atts, err := Parse(strings.NewReader(msg))
	if err != nil {
		t.Fatal(err)
	}
	if mimeType != "text/plain" || body != "café\r\n" || len(atts) != 0 {
		t.Fatalf("body = %q (%s), atts = %v", body, mimeType, atts)
	}
}
