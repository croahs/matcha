// Package rawmime turns a raw RFC 5322 message into the body and attachments
// the app shows. Backends that hold whole messages (Maildir, Microsoft
// Graph) share it.
package rawmime

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"strconv"
	"strings"

	"github.com/emersion/go-message"
	gomail "github.com/emersion/go-message/mail"
	"golang.org/x/text/encoding/ianaindex"
	"golang.org/x/text/transform"

	"github.com/floatpane/matcha/backend"
)

// Parse extracts the body (the first text/html part, else the first
// text/plain one), its MIME type and the attachments of a raw message. Leaf
// parts are numbered from 1 in order; Part fetches one by that number.
// Attachments carry their decoded Data. A text/calendar part (or an .ics
// file) is an attachment with IsCalendarInvite set, so invitations offer
// RSVP. Text in charsets other than UTF-8 is converted to UTF-8.
func Parse(r io.Reader) (string, string, []backend.Attachment, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return "", "", nil, err
	}
	mr, err := gomail.CreateReader(bytes.NewReader(raw))
	if err != nil && !message.IsUnknownCharset(err) {
		return string(raw), "text/plain", nil, nil
	}
	// A single-part message reports its charset error here, not per part.
	topUndecoded := message.IsUnknownCharset(err)

	var plainBody, htmlBody string
	var attachments []backend.Attachment
	partIdx := 0
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) || part == nil {
			break
		}
		undecodedCharset := topUndecoded || message.IsUnknownCharset(err)
		if err != nil && !undecodedCharset {
			break
		}
		partIdx++

		contentType, ctParams, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
		if contentType == "" {
			contentType = "text/plain"
		}
		disposition, dParams, _ := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		filename := decodeWord(dParams["filename"])
		if filename == "" {
			filename = decodeWord(ctParams["name"])
		}
		contentID := strings.Trim(part.Header.Get("Content-ID"), "<> ")

		data, readErr := io.ReadAll(part.Body)
		if readErr != nil {
			continue
		}

		isText := strings.HasPrefix(contentType, "text/")
		isCalendar := contentType == "text/calendar" || strings.HasSuffix(strings.ToLower(filename), ".ics")
		isBody := (contentType == "text/html" || contentType == "text/plain") &&
			disposition != "attachment" && filename == ""

		switch {
		case isCalendar:
			attachments = append(attachments, backend.Attachment{
				Filename:         filename,
				PartID:           strconv.Itoa(partIdx),
				Data:             data,
				MIMEType:         contentType,
				IsCalendarInvite: true,
			})
		case isBody:
			if undecodedCharset {
				data = toUTF8(data, ctParams["charset"])
			}
			if contentType == "text/html" && htmlBody == "" {
				htmlBody = string(data)
			} else if contentType == "text/plain" && plainBody == "" {
				plainBody = string(data)
			}
		case disposition == "attachment" || filename != "" || contentID != "" || !isText:
			inline := disposition == "inline" || (contentID != "" && disposition != "attachment")
			if filename == "" {
				filename = fallbackName(contentType, inline, partIdx)
			}
			attachments = append(attachments, backend.Attachment{
				Filename:  filename,
				PartID:    strconv.Itoa(partIdx),
				Data:      data,
				MIMEType:  contentType,
				ContentID: contentID,
				Inline:    inline,
			})
		}
	}

	if htmlBody != "" {
		return htmlBody, "text/html", attachments, nil
	}
	return plainBody, "text/plain", attachments, nil
}

// Part returns the decoded bytes of the leaf part Parse numbered partID.
func Part(r io.Reader, partID string) ([]byte, error) {
	mr, err := gomail.CreateReader(r)
	if err != nil && !message.IsUnknownCharset(err) {
		return nil, fmt.Errorf("not a MIME message: %w", err)
	}
	partIdx := 0
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) || part == nil {
			break
		}
		if err != nil && !message.IsUnknownCharset(err) {
			break
		}
		partIdx++
		if strconv.Itoa(partIdx) == partID {
			return io.ReadAll(part.Body)
		}
	}
	return nil, fmt.Errorf("attachment part %s not found", partID)
}

// toUTF8 converts text in the named charset to UTF-8, leaving it unchanged
// when the charset is unknown.
func toUTF8(data []byte, charset string) []byte {
	enc, err := ianaindex.IANA.Encoding(charset)
	if err != nil || enc == nil {
		return data
	}
	out, _, err := transform.Bytes(enc.NewDecoder(), data)
	if err != nil {
		return data
	}
	return out
}

// decodeWord decodes an RFC 2047 encoded file name ("=?iso-8859-1?q?...?=").
func decodeWord(s string) string {
	if !strings.Contains(s, "=?") {
		return s
	}
	dec := mime.WordDecoder{CharsetReader: func(charset string, input io.Reader) (io.Reader, error) {
		enc, err := ianaindex.IANA.Encoding(charset)
		if err != nil || enc == nil {
			return nil, fmt.Errorf("unknown charset %q", charset)
		}
		return transform.NewReader(input, enc.NewDecoder()), nil
	}}
	if out, err := dec.DecodeHeader(s); err == nil {
		return out
	}
	return s
}

// fallbackName names a part that carries no file name.
func fallbackName(contentType string, inline bool, partIdx int) string {
	if inline && strings.HasPrefix(contentType, "image/") {
		return "inline"
	}
	if contentType == "message/rfc822" {
		return "message.eml"
	}
	return "part-" + strconv.Itoa(partIdx)
}
