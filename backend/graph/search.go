package graph

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/floatpane/matcha/backend"
)

// defaultSearchLimit matches the fetcher's IMAP search limit.
const defaultSearchLimit = 100

// unreadFilter lists unread mail newest first. Graph only allows $orderby
// with a $filter that names the ordered property first, hence the
// always-true date clause.
const unreadFilter = "receivedDateTime ge 1900-01-01T00:00:00Z and isRead eq false"

// Search searches a folder. Text criteria become a KQL $search, which Graph
// does not combine with $filter, $orderby or $skip, so unread-only and
// Starred are applied to its results here. Graph returns at most 1,000
// $search results.
func (p *Provider) Search(ctx context.Context, folder string, q backend.SearchQuery) ([]backend.Email, error) {
	target, starred, err := p.resolveFolder(ctx, folder)
	if err != nil {
		return nil, err
	}
	limit := q.Limit
	if limit == 0 {
		limit = defaultSearchLimit
	}
	top := strconv.Itoa(int(min(limit, maxTop)))
	keep := func(m message) bool {
		return (!q.Unread || m.IsRead == nil || !*m.IsRead) && (!starred || m.flagged())
	}

	var msgs []message
	switch kql := buildKQL(q); {
	case kql != "":
		msgs, err = p.collect(ctx, folderPath(target)+"/messages?"+query("$search", odataString(kql), "$top", top)+"&"+messageSelect, limit, keep)
	case starred:
		msgs, err = p.collect(ctx, folderPath(target)+"/messages?"+query("$filter", flaggedFilter, "$top", strconv.Itoa(maxTop))+"&"+messageSelect, 0, keep)
	case q.Unread:
		msgs, err = p.collect(ctx, folderPath(target)+"/messages?"+query("$filter", unreadFilter, "$orderby", "receivedDateTime desc", "$top", top)+"&"+messageSelect, limit, nil)
	default:
		return p.FetchEmails(ctx, folder, limit, 0)
	}
	if err != nil {
		return nil, err
	}
	emails := p.toEmails(msgs)
	sortNewestFirst(emails)
	if uint32(len(emails)) > limit {
		emails = emails[:limit]
	}
	return emails, nil
}

// buildKQL turns the query's text criteria into KQL. A bare search term
// (no "body:" in the query) searches Graph's default fields: sender,
// subject and body.
func buildKQL(q backend.SearchQuery) string {
	var terms []string
	add := func(prop, value string) {
		if value != "" {
			terms = append(terms, prop+":"+kqlPhrase(value))
		}
	}
	add("from", q.From)
	add("to", q.To)
	add("subject", q.Subject)
	if q.Body != "" {
		if strings.Contains(strings.ToLower(q.Raw), "body:") {
			add("body", q.Body)
		} else {
			terms = append(terms, kqlPhrase(q.Body))
		}
	}
	if !q.Since.IsZero() {
		terms = append(terms, "received>="+q.Since.Format("2006-01-02"))
	}
	if !q.Before.IsZero() {
		terms = append(terms, "received<"+q.Before.Format("2006-01-02"))
	}
	if q.LargerThan > 0 {
		terms = append(terms, fmt.Sprintf("size>%d", q.LargerThan))
	}
	return strings.Join(terms, " AND ")
}

// kqlPhrase quotes a value, so values with spaces stay one term.
func kqlPhrase(v string) string {
	return `"` + strings.ReplaceAll(v, `"`, "") + `"`
}

// odataString wraps a KQL query in the double-quoted string $search takes,
// escaping the quotes inside it.
func odataString(kql string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(kql, `\`, `\\`), `"`, `\"`) + `"`
}
