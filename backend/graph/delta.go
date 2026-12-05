package graph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/floatpane/matcha/backend"
	"github.com/floatpane/matcha/internal/graphapi"
)

// deltaSelect is what a delta round reports for a changed message. Graph
// keeps the $select of the first round in the delta link.
var deltaSelect = query("$select", "id,subject,from,toRecipients,ccRecipients,replyTo,receivedDateTime,isRead,internetMessageId")

const deltaPageSize = "odata.maxpagesize=999"

// SyncFolder implements backend.DeltaSyncer with Graph's delta query. A
// full sync lists the folder (with threading headers, which delta does not
// return) and runs a delta round only for its link. An incremental sync
// drops removed messages, updates changed ones with the fields Graph sent
// (an update may carry only isRead), and fetches new ones in full. Starred
// is a filter, which delta does not support, so it is always listed.
func (p *Provider) SyncFolder(ctx context.Context, folder string, known []backend.Email, state string) ([]backend.Email, string, bool, error) {
	target, starred, err := p.resolveFolder(ctx, folder)
	if err != nil {
		return nil, "", false, err
	}
	if starred {
		emails, err := p.FetchEmails(ctx, folder, 0, 0)
		return emails, "", true, err
	}
	if state != "" {
		emails, next, err := p.applyDelta(ctx, state, known)
		if err == nil {
			return emails, next, false, nil
		}
		if !syncStateExpired(err) {
			return nil, "", false, err
		}
	}

	// Take the link first: mail that arrives during the listing is then
	// reported again by the next round and merged, never missed.
	next, err := p.api.EachPage(ctx, folderPath(target)+"/messages/delta?"+deltaSelect,
		func(graphapi.Page) (bool, error) { return true, nil }, deltaPageSize)
	if err != nil {
		return nil, "", false, err
	}
	emails, err := p.FetchEmails(ctx, folder, 0, 0)
	if err != nil {
		return nil, "", false, err
	}
	return emails, next, true, nil
}

// syncStateExpired reports whether Graph no longer accepts a delta link.
func syncStateExpired(err error) bool {
	var e *graphapi.Error
	if !errors.As(err, &e) {
		return false
	}
	return e.Status == http.StatusGone || strings.Contains(strings.ToLower(e.Code), "syncstate")
}

func (p *Provider) applyDelta(ctx context.Context, link string, known []backend.Email) ([]backend.Email, string, error) {
	cur := make(map[uint32]backend.Email, len(known))
	for _, e := range known {
		cur[e.UID] = e
	}
	// fresh holds IDs new to the folder; a later item for the same ID wins,
	// so a repeat is not fetched twice and a removal cancels an addition.
	var fresh []string
	isFresh := map[string]bool{}
	var seen []string
	next, err := p.api.EachPage(ctx, link, func(pg graphapi.Page) (bool, error) {
		var items []json.RawMessage
		if err := json.Unmarshal(pg.Value, &items); err != nil {
			return false, err
		}
		for _, raw := range items {
			var m message
			var present map[string]json.RawMessage
			if err := json.Unmarshal(raw, &m); err != nil {
				return false, err
			}
			if err := json.Unmarshal(raw, &present); err != nil {
				return false, err
			}
			uid := idToUID(m.ID)
			if m.Removed != nil {
				delete(cur, uid)
				isFresh[m.ID] = false
				continue
			}
			seen = append(seen, m.ID)
			if e, ok := cur[uid]; ok {
				cur[uid] = mergeChanged(e, m, present)
			} else {
				if _, listed := isFresh[m.ID]; !listed {
					fresh = append(fresh, m.ID)
				}
				isFresh[m.ID] = true
			}
		}
		return true, nil
	}, deltaPageSize)
	if err != nil {
		return nil, "", err
	}
	rememberIDs(p.account.ID, seen)

	fresh = slices.DeleteFunc(fresh, func(id string) bool { return !isFresh[id] })
	added, err := p.fetchMessages(ctx, fresh)
	if err != nil {
		return nil, "", err
	}
	out := make([]backend.Email, 0, len(cur)+len(added))
	for _, e := range cur {
		out = append(out, e)
	}
	out = append(out, added...)
	sortNewestFirst(out)
	return out, next, nil
}

// mergeChanged applies the fields a delta item carries to a cached email.
func mergeChanged(e backend.Email, m message, present map[string]json.RawMessage) backend.Email {
	has := func(k string) bool { _, ok := present[k]; return ok }
	full := m.toBackend(e.AccountID)
	if has("subject") {
		e.Subject = full.Subject
	}
	if has("from") {
		e.From = full.From
	}
	if has("toRecipients") {
		e.To = full.To
	}
	if has("replyTo") {
		e.ReplyTo = full.ReplyTo
	}
	if has("receivedDateTime") {
		e.Date = full.Date
	}
	if has("isRead") {
		e.IsRead = full.IsRead
	}
	if has("internetMessageId") {
		e.MessageID = full.MessageID
	}
	return e
}

// fetchMessages gets messages by ID, as a listing returns them, with
// $batch. Messages gone since the delta round are skipped.
func (p *Provider) fetchMessages(ctx context.Context, ids []string) ([]backend.Email, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	reqs := make([]graphapi.BatchRequest, 0, len(ids))
	for i, id := range ids {
		reqs = append(reqs, graphapi.BatchRequest{ID: strconv.Itoa(i), Method: http.MethodGet, URL: messagePath(id) + "?" + messageSelect})
	}
	resps, err := p.api.Batch(ctx, reqs)
	if err != nil {
		return nil, err
	}
	var out []backend.Email
	for _, r := range reqs {
		resp, ok := resps[r.ID]
		if !ok {
			return nil, fmt.Errorf("graph: no answer for message %s", r.URL)
		}
		if resp.Status == http.StatusNotFound {
			continue
		}
		if err := resp.Err(); err != nil {
			return nil, err
		}
		var m message
		if err := json.Unmarshal(resp.Body, &m); err != nil {
			return nil, err
		}
		out = append(out, m.toBackend(p.account.ID))
	}
	return out, nil
}
