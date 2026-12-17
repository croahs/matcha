package graph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/floatpane/matcha/backend"
	"github.com/floatpane/matcha/internal/graphapi"
)

// batchRecorder answers $batch calls with status for every request and
// records the requests.
func (f *fake) batchRecorder(status func(graphapi.BatchRequest) int) *[]graphapi.BatchRequest {
	var got []graphapi.BatchRequest
	f.handle("POST /$batch", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Requests []graphapi.BatchRequest }
		json.NewDecoder(r.Body).Decode(&req) //nolint:errcheck
		var resp struct {
			Responses []map[string]any `json:"responses"`
		}
		for _, q := range req.Requests {
			got = append(got, q)
			st := status(q)
			body := any(map[string]string{"id": strings.Split(strings.TrimPrefix(q.URL, "/me/messages/"), "/")[0]})
			if st >= 400 {
				body = map[string]any{"error": map[string]string{"code": "ErrorFolderNotFound", "message": "x"}}
			}
			resp.Responses = append(resp.Responses, map[string]any{"id": q.ID, "status": st, "body": body})
		}
		writeJSON(w, resp)
	})
	return &got
}

func TestMarkReadAndUnread(t *testing.T) {
	f := newFake(t)
	rememberIDs("work", []string{"m1"})
	var bodies []string
	f.handle("PATCH /me/messages/m1", func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b) //nolint:errcheck
		bodies = append(bodies, fmt.Sprint(b))
		writeJSON(w, map[string]string{"id": "m1"})
	})
	p := newProvider(t)
	if err := p.MarkAsRead(context.Background(), "INBOX", []uint32{idToUID("m1")}); err != nil {
		t.Fatal(err)
	}
	if err := p.MarkAsUnread(context.Background(), "INBOX", []uint32{idToUID("m1")}); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(bodies) != "[map[isRead:true] map[isRead:false]]" {
		t.Fatalf("PATCH bodies = %v", bodies)
	}
}

func TestDeleteArchiveMoveUseBatch(t *testing.T) {
	f := newFake(t)
	f.norwegianMailbox() // also answers the well-known probe; replaced below
	var ids []string
	var uids []uint32
	for i := range 25 {
		id := fmt.Sprintf("m%d", i)
		ids = append(ids, id)
		uids = append(uids, idToUID(id))
	}
	rememberIDs("work", ids)
	p := newProvider(t)
	// Resolve folders before the batch handler takes over $batch.
	if _, _, err := p.resolveFolder(context.Background(), "Prosjekter/2026"); err != nil {
		t.Fatal(err)
	}
	got := f.batchRecorder(func(graphapi.BatchRequest) int { return 204 })

	if err := p.DeleteEmails(context.Background(), "INBOX", uids); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 25 || (*got)[0].Method != http.MethodDelete || (*got)[0].URL != "/me/messages/m0" {
		t.Fatalf("delete batch = %d requests, first %+v", len(*got), (*got)[0])
	}
	if n := f.count("POST /$batch"); n != 3 { // probe + 2 chunks
		t.Errorf("$batch calls = %d", n)
	}

	*got = nil
	if err := p.MoveEmails(context.Background(), uids[:2], "INBOX", "Prosjekter/2026"); err != nil {
		t.Fatal(err)
	}
	if b := fmt.Sprint((*got)[0].Body); (*got)[0].URL != "/me/messages/m0/move" || b != "map[destinationId:P26]" {
		t.Fatalf("move = %s %s", (*got)[0].URL, b)
	}
	*got = nil
	if err := p.MoveEmail(context.Background(), uids[0], "INBOX", "Sent"); err != nil {
		t.Fatal(err)
	}
	if b := fmt.Sprint((*got)[0].Body); b != "map[destinationId:sentitems]" {
		t.Fatalf("move to Sent = %s", b)
	}
	if err := p.MoveEmail(context.Background(), uids[0], "INBOX", "Starred"); err == nil {
		t.Error("moved mail into Starred")
	}

	*got = nil
	if err := p.ArchiveEmail(context.Background(), "INBOX", uids[0]); err != nil {
		t.Fatal(err)
	}
	if b := fmt.Sprint((*got)[0].Body); b != "map[destinationId:archive]" {
		t.Fatalf("archive = %s", b)
	}

	f.batchRecorder(func(graphapi.BatchRequest) int { return 404 })
	if err := p.ArchiveEmails(context.Background(), "INBOX", uids[:1]); !errors.Is(err, errNoArchive) {
		t.Fatalf("archive without Archive folder: %v", err)
	}
}

func TestBuildKQL(t *testing.T) {
	day := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		raw  string
		q    backend.SearchQuery
		want string
	}{
		{raw: "from:ann", want: `from:"ann"`},
		{raw: `subject:"quarterly report"`, want: `subject:"quarterly report"`},
		{raw: "budget", want: `"budget"`},
		{raw: "body:budget", want: `body:"budget"`},
		{raw: "to:bob since:2026-03-04 larger:1000", want: `to:"bob" AND received>=2026-03-04 AND size>1000`},
		{q: backend.SearchQuery{Before: day, Raw: "x"}, want: `received<2026-03-04`},
		{raw: "is:unread", want: ``},
	} {
		q := tc.q
		if tc.raw != "" {
			q = backend.ParseSearchQuery(tc.raw)
		}
		if got := buildKQL(q); got != tc.want {
			t.Errorf("buildKQL(%q) = %s, want %s", tc.raw, got, tc.want)
		}
	}
	if got := odataString(`subject:"a b"`); got != `"subject:\"a b\""` {
		t.Errorf("odataString = %s", got)
	}
}

func TestSearchRequests(t *testing.T) {
	f := newFake(t)
	var last url.Values
	f.handle("GET /me/mailFolders/inbox/messages", func(w http.ResponseWriter, r *http.Request) {
		last = r.URL.Query()
		read := msgJSON("read", "read", "2026-01-02T00:00:00Z")
		read["isRead"] = true
		read["flag"] = map[string]string{"flagStatus": "flagged"}
		unread := msgJSON("unread", "unread", "2026-01-01T00:00:00Z")
		unread["flag"] = map[string]string{"flagStatus": "notFlagged"}
		writeJSON(w, page([]any{read, unread}))
	})
	p := newProvider(t)

	emails, err := p.Search(context.Background(), "INBOX", backend.ParseSearchQuery(`subject:"a b" is:unread`))
	if err != nil {
		t.Fatal(err)
	}
	if last.Get("$search") != `"subject:\"a b\""` {
		t.Errorf("$search = %q", last.Get("$search"))
	}
	for _, k := range []string{"$filter", "$orderby", "$skip"} {
		if last.Has(k) {
			t.Errorf("$search combined with %s", k)
		}
	}
	if len(emails) != 1 || emails[0].Subject != "unread" {
		t.Errorf("unread text search = %+v", emails)
	}

	if _, err := p.Search(context.Background(), "INBOX", backend.SearchQuery{Unread: true}); err != nil {
		t.Fatal(err)
	}
	if last.Get("$filter") != unreadFilter || last.Get("$orderby") != "receivedDateTime desc" || last.Get("$top") != "100" {
		t.Errorf("unread-only query = %v", last)
	}

	emails, err = p.Search(context.Background(), "Starred", backend.ParseSearchQuery("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if len(emails) != 1 || emails[0].Subject != "read" {
		t.Errorf("Starred text search = %+v, want only flagged mail", emails)
	}
	emails, err = p.Search(context.Background(), "Starred", backend.SearchQuery{Unread: true})
	if err != nil {
		t.Fatal(err)
	}
	if last.Get("$filter") != flaggedFilter || len(emails) != 0 {
		t.Errorf("Starred unread = %+v (query %v)", emails, last)
	}
}
