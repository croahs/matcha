// Package graph implements backend.Provider on Microsoft Graph v1.0, for
// Microsoft 365 mailboxes that should not use IMAP or SMTP. Accounts opt in
// with "protocol": "graph" (service_provider "outlook", auth_method
// "oauth2"). Every request goes through internal/graphapi.
package graph

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/floatpane/matcha/backend"
	"github.com/floatpane/matcha/backend/rawmime"
	"github.com/floatpane/matcha/config"
	"github.com/floatpane/matcha/internal/graphapi"
)

func init() {
	backend.RegisterBackend("graph", func(account *config.Account) (backend.Provider, error) {
		return New(account)
	})
}

// Provider implements backend.Provider using Microsoft Graph.
type Provider struct {
	account *config.Account
	api     *graphapi.Client
}

// New creates a Graph provider. It makes no request: the daemon builds
// providers for every account at start, and tokens are fetched lazily.
func New(account *config.Account) (*Provider, error) {
	if account.Email == "" {
		return nil, fmt.Errorf("graph: account has no email address")
	}
	return &Provider{account: account, api: graphapi.New(account.Email)}, nil
}

// Close releases nothing; the HTTP client is shared.
func (p *Provider) Close() error { return nil }

// maxTop is the largest page Graph is asked for.
const maxTop = 999

// messageSelect is what a listing needs. ccRecipients are merged into To,
// as the IMAP path does, so Reply-All finds them. In-Reply-To and
// References come from their MAPI properties, which Graph has no field for.
var messageSelect = query(
	"$select", "id,subject,from,toRecipients,ccRecipients,replyTo,receivedDateTime,isRead,internetMessageId,flag",
	"$expand", "singleValueExtendedProperties($filter=id eq '"+propInReplyTo+"' or id eq '"+propReferences+"')",
)

const (
	propInReplyTo  = "String 0x1042"
	propReferences = "String 0x1039"
)

type recipient struct {
	EmailAddress struct {
		Name    string `json:"name"`
		Address string `json:"address"`
	} `json:"emailAddress"`
}

type message struct {
	ID               string      `json:"id"`
	Subject          string      `json:"subject"`
	From             *recipient  `json:"from"`
	ToRecipients     []recipient `json:"toRecipients"`
	CcRecipients     []recipient `json:"ccRecipients"`
	ReplyTo          []recipient `json:"replyTo"`
	ReceivedDateTime *time.Time  `json:"receivedDateTime"`
	IsRead           *bool       `json:"isRead"`
	InternetMsgID    string      `json:"internetMessageId"`
	Flag             *struct {
		FlagStatus string `json:"flagStatus"`
	} `json:"flag"`
	ExtendedProps []struct {
		ID    string `json:"id"`
		Value string `json:"value"`
	} `json:"singleValueExtendedProperties"`
	Removed *struct {
		Reason string `json:"reason"`
	} `json:"@removed"`
}

func (m message) flagged() bool {
	return m.Flag != nil && m.Flag.FlagStatus == "flagged"
}

var messageIDRE = regexp.MustCompile(`<[^>]+>`)

func (m message) toBackend(accountID string) backend.Email {
	e := backend.Email{
		UID:       idToUID(m.ID),
		Subject:   m.Subject,
		MessageID: m.InternetMsgID,
		AccountID: accountID,
	}
	if m.ReceivedDateTime != nil {
		e.Date = *m.ReceivedDateTime
	}
	if m.IsRead != nil {
		e.IsRead = *m.IsRead
	}
	// Drafts often have no sender yet.
	if m.From != nil {
		e.From = formatAddress(*m.From)
	}
	for _, r := range append(slices.Clone(m.ToRecipients), m.CcRecipients...) {
		e.To = append(e.To, r.EmailAddress.Address)
	}
	for _, r := range m.ReplyTo {
		e.ReplyTo = append(e.ReplyTo, r.EmailAddress.Address)
	}
	for _, prop := range m.ExtendedProps {
		switch {
		case strings.EqualFold(prop.ID, propInReplyTo):
			if ids := messageIDRE.FindAllString(prop.Value, -1); len(ids) > 0 {
				e.InReplyTo = ids[0]
			}
		case strings.EqualFold(prop.ID, propReferences):
			e.References = messageIDRE.FindAllString(prop.Value, -1)
		}
	}
	return e
}

func formatAddress(r recipient) string {
	if r.EmailAddress.Name != "" && r.EmailAddress.Name != r.EmailAddress.Address {
		return r.EmailAddress.Name + " <" + r.EmailAddress.Address + ">"
	}
	return r.EmailAddress.Address
}

// query joins OData query options. Values are escaped with %20 for spaces;
// keys keep their literal "$".
func query(pairs ...string) string {
	var b strings.Builder
	for i := 0; i+1 < len(pairs); i += 2 {
		if b.Len() > 0 {
			b.WriteByte('&')
		}
		b.WriteString(pairs[i] + "=" + strings.ReplaceAll(url.QueryEscape(pairs[i+1]), "+", "%20"))
	}
	return b.String()
}

// flaggedFilter selects Starred mail. Graph rejects $orderby with a $filter
// that does not start with the ordered property, so flagged mail is listed
// whole and sorted here; flagged sets are small.
const flaggedFilter = "flag/flagStatus eq 'flagged'"

// collect pages through target until limit messages (0: all) are read and
// remembers their IDs.
func (p *Provider) collect(ctx context.Context, target string, limit uint32, keep func(message) bool, prefer ...string) ([]message, error) {
	var out []message
	var ids []string
	_, err := p.api.EachPage(ctx, target, func(pg graphapi.Page) (bool, error) {
		var v []message
		if err := json.Unmarshal(pg.Value, &v); err != nil {
			return false, err
		}
		for _, m := range v {
			ids = append(ids, m.ID)
			if keep == nil || keep(m) {
				out = append(out, m)
			}
		}
		return limit == 0 || uint32(len(out)) < limit, nil
	}, prefer...)
	rememberIDs(p.account.ID, ids)
	if err != nil {
		return nil, err
	}
	if limit > 0 && uint32(len(out)) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (p *Provider) toEmails(msgs []message) []backend.Email {
	out := make([]backend.Email, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, m.toBackend(p.account.ID))
	}
	return out
}

func sortNewestFirst(emails []backend.Email) {
	slices.SortStableFunc(emails, func(a, b backend.Email) int {
		if c := b.Date.Compare(a.Date); c != 0 {
			return c
		}
		if a.UID > b.UID {
			return -1
		}
		if a.UID < b.UID {
			return 1
		}
		return 0
	})
}

// FetchEmails lists a folder newest first. limit 0 lists every message, as
// for IMAP.
func (p *Provider) FetchEmails(ctx context.Context, folder string, limit, offset uint32) ([]backend.Email, error) {
	target, starred, err := p.resolveFolder(ctx, folder)
	if err != nil {
		return nil, err
	}
	if starred {
		msgs, err := p.collect(ctx, "/me/mailFolders/inbox/messages?"+query("$filter", flaggedFilter, "$top", fmt.Sprint(maxTop))+"&"+messageSelect, 0, nil)
		if err != nil {
			return nil, err
		}
		emails := p.toEmails(msgs)
		sortNewestFirst(emails)
		if offset >= uint32(len(emails)) {
			return nil, nil
		}
		emails = emails[offset:]
		if limit > 0 && uint32(len(emails)) > limit {
			emails = emails[:limit]
		}
		return emails, nil
	}

	top := uint32(maxTop)
	if limit > 0 && limit < top {
		top = limit
	}
	q := query("$orderby", "receivedDateTime desc", "$top", fmt.Sprint(top))
	if offset > 0 {
		q += "&" + query("$skip", fmt.Sprint(offset))
	}
	msgs, err := p.collect(ctx, folderPath(target)+"/messages?"+q+"&"+messageSelect, limit, nil)
	if err != nil {
		return nil, err
	}
	return p.toEmails(msgs), nil
}

// messageID finds the Graph ID for a UID: from the ID map, or else by
// paging through the folder newest first.
func (p *Provider) messageID(ctx context.Context, folder string, uid uint32) (string, error) {
	if id, err := lookupID(p.account.ID, uid); err != nil || id != "" {
		return id, err
	}
	target, starred, err := p.resolveFolder(ctx, folder)
	if err != nil {
		return "", err
	}
	q := query("$select", "id", "$top", fmt.Sprint(maxTop), "$orderby", "receivedDateTime desc")
	if starred {
		q = query("$select", "id", "$top", fmt.Sprint(maxTop), "$filter", flaggedFilter)
	}
	found := false
	_, err = p.api.EachPage(ctx, folderPath(target)+"/messages?"+q, func(pg graphapi.Page) (bool, error) {
		var v []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(pg.Value, &v); err != nil {
			return false, err
		}
		ids := make([]string, len(v))
		for i, m := range v {
			ids[i] = m.ID
			found = found || idToUID(m.ID) == uid
		}
		rememberIDs(p.account.ID, ids)
		return !found, nil
	})
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("graph: no message with UID %d in %q", uid, folder)
	}
	return lookupID(p.account.ID, uid)
}

func messagePath(id string) string {
	return "/me/messages/" + url.PathEscape(id)
}

// FetchRawMessage returns the message's MIME source.
func (p *Provider) FetchRawMessage(ctx context.Context, folder string, uid uint32) ([]byte, error) {
	id, err := p.messageID(ctx, folder, uid)
	if err != nil {
		return nil, err
	}
	return p.api.Do(ctx, http.MethodGet, messagePath(id)+"/$value", nil, "")
}

// FetchEmailBody parses the MIME source, which also carries calendar
// invitations that Graph's JSON body leaves out. Like IMAP, it keeps the
// data of the parts the body view shows and leaves file attachments to
// FetchAttachment, so a large one is not copied over the daemon RPC on
// every open.
func (p *Provider) FetchEmailBody(ctx context.Context, folder string, uid uint32) (string, string, []backend.Attachment, error) {
	raw, err := p.FetchRawMessage(ctx, folder, uid)
	if err != nil {
		return "", "", nil, err
	}
	text, html, atts, err := rawmime.Parse(bytes.NewReader(raw))
	for i := range atts {
		if !atts[i].Inline && !atts[i].IsCalendarInvite {
			atts[i].Data = nil
		}
	}
	return text, html, atts, err
}

// FetchAttachment returns one part of the MIME source, numbered as
// FetchEmailBody numbers them.
func (p *Provider) FetchAttachment(ctx context.Context, folder string, uid uint32, partID, _ string) ([]byte, error) {
	raw, err := p.FetchRawMessage(ctx, folder, uid)
	if err != nil {
		return nil, err
	}
	return rawmime.Part(bytes.NewReader(raw), partID)
}

// Watch is not supported: Graph change notifications need a public
// endpoint. The IdleWatcher polls Graph accounts instead.
func (p *Provider) Watch(context.Context, string) (<-chan backend.NotifyEvent, func(), error) {
	return nil, nil, backend.ErrNotSupported
}

// Verify interface compliance at compile time.
var _ backend.Provider = (*Provider)(nil)
