package graphapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/mail"
	"strings"
)

// MaxSendBytes is Graph's limit on a request body. sendMail takes the whole
// message base64-encoded, so the raw message must stay under about 3 MB, and
// attachments (base64 inside the MIME already) under about 2.2 MB.
const MaxSendBytes = 4 << 20

// SendMIME sends a complete RFC 5322 message with POST /me/sendMail. Graph
// takes the recipients from the headers, so any of allRecipients missing
// from To/Cc/Bcc (the Bcc recipients, which the message builder leaves out)
// is added in a Bcc header. Exchange saves the sent copy in Sent Items.
func SendMIME(ctx context.Context, email string, allRecipients []string, raw []byte) error {
	msg, err := withBcc(raw, allRecipients)
	if err != nil {
		return err
	}
	body := base64.StdEncoding.EncodeToString(msg)
	if len(body) > MaxSendBytes {
		return fmt.Errorf("message is too large to send through Graph (%.1f MB encoded, limit %d MB); send it from https://outlook.office.com/mail/ instead",
			float64(len(body))/(1<<20), MaxSendBytes>>20)
	}
	_, err = New(email).Do(ctx, http.MethodPost, "/me/sendMail", []byte(body), "text/plain")
	return err
}

// withBcc normalizes line endings to CRLF (git patches arrive with bare LF)
// and adds a Bcc header for recipients not named in To, Cc or Bcc.
func withBcc(raw []byte, allRecipients []string) ([]byte, error) {
	msg := bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	msg = bytes.ReplaceAll(msg, []byte("\n"), []byte("\r\n"))

	end := bytes.Index(msg, []byte("\r\n\r\n"))
	if end < 0 {
		return nil, fmt.Errorf("graph: message has no header/body separator")
	}
	parsed, err := mail.ReadMessage(bytes.NewReader(msg[:end+4]))
	if err != nil {
		return nil, fmt.Errorf("graph: parse message headers: %w", err)
	}
	named := map[string]bool{}
	for _, key := range []string{"To", "Cc", "Bcc"} {
		if parsed.Header.Get(key) == "" {
			continue
		}
		addrs, err := parsed.Header.AddressList(key)
		if err != nil {
			return nil, fmt.Errorf("graph: parse %s header: %w", key, err)
		}
		for _, a := range addrs {
			named[strings.ToLower(a.Address)] = true
		}
	}

	var missing []string
	for _, r := range allRecipients {
		a, err := mail.ParseAddress(r)
		if err != nil {
			return nil, fmt.Errorf("graph: bad recipient %q: %w", r, err)
		}
		key := strings.ToLower(a.Address)
		if named[key] {
			continue
		}
		named[key] = true
		missing = append(missing, (&mail.Address{Address: a.Address}).String())
	}
	if len(missing) == 0 {
		return msg, nil
	}

	var out bytes.Buffer
	out.Grow(len(msg) + 64)
	out.Write(msg[:end+2])
	out.WriteString("Bcc: " + strings.Join(missing, ", ") + "\r\n")
	out.Write(msg[end+2:])
	return out.Bytes(), nil
}
