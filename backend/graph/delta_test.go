package graph

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/floatpane/matcha/backend"
	"github.com/floatpane/matcha/internal/graphapi"
)

func TestDeltaSync(t *testing.T) {
	f := newFake(t)
	deltaRounds := 0
	f.handle("GET /me/mailFolders/inbox/messages/delta", func(w http.ResponseWriter, r *http.Request) {
		deltaRounds++
		if !strings.Contains(r.Header.Get("Prefer"), "odata.maxpagesize=999") {
			t.Errorf("delta Prefer = %q", r.Header.Get("Prefer"))
		}
		switch r.URL.Query().Get("$deltatoken") {
		case "":
			// The first round only provides the link.
			writeJSON(w, map[string]any{"value": []any{map[string]any{"id": "a"}}, "@odata.deltaLink": f.srv.URL + "/v1.0/me/mailFolders/inbox/messages/delta?$deltatoken=1"})
		case "1":
			writeJSON(w, map[string]any{
				"value": []any{
					map[string]any{"id": "gone", "@removed": map[string]string{"reason": "deleted"}},
					map[string]any{"id": "a", "isRead": true}, // partial update
					map[string]any{"id": "new", "subject": "new"},
					map[string]any{"id": "new", "isRead": false}, // listed twice
					map[string]any{"id": "moved", "subject": "moved"},
					map[string]any{"id": "moved", "@removed": map[string]string{"reason": "changed"}},
				},
				"@odata.deltaLink": f.srv.URL + "/v1.0/me/mailFolders/inbox/messages/delta?$deltatoken=2",
			})
		case "expired":
			w.WriteHeader(http.StatusGone)
			writeJSON(w, map[string]any{"error": map[string]string{"code": "SyncStateNotFound", "message": "x"}})
		}
	})
	f.handle("GET /me/mailFolders/inbox/messages", func(w http.ResponseWriter, r *http.Request) {
		a := msgJSON("a", "subject a", "2026-01-02T00:00:00Z")
		a["singleValueExtendedProperties"] = []any{map[string]string{"id": "String 0x1042", "value": "<p@x>"}}
		writeJSON(w, page([]any{a, msgJSON("gone", "gone", "2026-01-01T00:00:00Z")}))
	})
	var batched []graphapi.BatchRequest
	f.handle("POST /$batch", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Requests []graphapi.BatchRequest }
		json.NewDecoder(r.Body).Decode(&req) //nolint:errcheck
		batched = append(batched, req.Requests...)
		var resp []map[string]any
		for _, q := range req.Requests {
			resp = append(resp, map[string]any{"id": q.ID, "status": 200, "body": msgJSON("new", "new mail", "2026-01-03T00:00:00Z")})
		}
		writeJSON(w, map[string]any{"responses": resp})
	})
	p := newProvider(t)
	ctx := context.Background()

	emails, link, full, err := p.SyncFolder(ctx, "INBOX", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if !full || !strings.HasSuffix(link, "$deltatoken=1") || len(emails) != 2 || emails[0].InReplyTo != "<p@x>" {
		t.Fatalf("first sync: full=%v link=%q emails=%+v", full, link, emails)
	}

	emails, link, full, err = p.SyncFolder(ctx, "INBOX", emails, link)
	if err != nil {
		t.Fatal(err)
	}
	if full || !strings.HasSuffix(link, "$deltatoken=2") {
		t.Fatalf("second sync: full=%v link=%q", full, link)
	}
	if len(emails) != 2 || emails[0].Subject != "new mail" || emails[1].UID != idToUID("a") {
		t.Fatalf("merged = %+v", emails)
	}
	a := emails[1]
	if !a.IsRead || a.Subject != "subject a" || a.From != "Ann <ann@example.com>" || a.InReplyTo != "<p@x>" {
		t.Errorf("partial update lost cached fields: %+v", a)
	}
	if len(batched) != 1 || !strings.HasPrefix(batched[0].URL, "/me/messages/new?") || !strings.Contains(batched[0].URL, "expand") {
		t.Errorf("new mail fetched with %+v", batched)
	}

	listings := f.count("GET /me/mailFolders/inbox/messages")
	_, link, full, err = p.SyncFolder(ctx, "INBOX", emails, f.srv.URL+"/v1.0/me/mailFolders/inbox/messages/delta?$deltatoken=expired")
	if err != nil {
		t.Fatal(err)
	}
	if !full || !strings.HasSuffix(link, "$deltatoken=1") || f.count("GET /me/mailFolders/inbox/messages") != listings+1 {
		t.Fatalf("expired link: full=%v link=%q", full, link)
	}
}

func TestDeltaNeverForStarred(t *testing.T) {
	f := newFake(t)
	f.handle("GET /me/mailFolders/inbox/messages", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, page([]any{msgJSON("s", "s", "2026-01-01T00:00:00Z")}))
	})
	emails, link, full, err := newProvider(t).SyncFolder(context.Background(), "Starred", []backend.Email{{UID: 1}}, "x")
	if err != nil || link != "" || !full || len(emails) != 1 {
		t.Fatalf("Starred sync = %v %q %v %v", emails, link, full, err)
	}
}
