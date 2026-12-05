package graph

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/floatpane/matcha/config"
	"github.com/floatpane/matcha/internal/graphapi"
)

// fake is a scripted Graph server. Handlers are keyed by "METHOD /path"
// (without /v1.0); every request is recorded.
type fake struct {
	t        *testing.T
	srv      *httptest.Server
	mu       sync.Mutex
	routes   map[string]http.HandlerFunc
	requests []*http.Request
	bodies   []string
}

func newFake(t *testing.T) *fake {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	f := &fake{t: t, routes: map[string]http.HandlerFunc{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	oldBase, oldToken := graphapi.BaseURL, graphapi.TokenFunc
	graphapi.BaseURL = f.srv.URL + "/v1.0"
	graphapi.TokenFunc = func(string, bool) (string, error) { return "tok", nil }
	graphapi.ResetTokens()
	resetState()
	t.Cleanup(func() {
		graphapi.BaseURL, graphapi.TokenFunc = oldBase, oldToken
		graphapi.ResetTokens()
		resetState()
	})
	return f
}

// resetState forgets per-process caches, as a fresh process would.
func resetState() {
	foldersMu.Lock()
	clear(foldersByAcc)
	foldersMu.Unlock()
	idsMu.Lock()
	clear(idsByAcct)
	idsMu.Unlock()
}

func (f *fake) handle(route string, h http.HandlerFunc) { f.routes[route] = h }

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(strings.NewReader(string(body)))
	f.mu.Lock()
	f.requests = append(f.requests, r)
	f.bodies = append(f.bodies, string(body))
	f.mu.Unlock()
	if !strings.Contains(r.Header.Get("Prefer"), graphapi.PreferImmutableID) {
		f.t.Errorf("%s %s without the immutable-ID Prefer header", r.Method, r.URL.Path)
	}
	path := strings.TrimPrefix(r.URL.Path, "/v1.0")
	if h, ok := f.routes[r.Method+" "+path]; ok {
		h(w, r)
		return
	}
	f.t.Errorf("unexpected request %s %s?%s", r.Method, path, r.URL.RawQuery)
	w.WriteHeader(http.StatusNotFound)
}

func (f *fake) count(route string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if r.Method+" "+strings.TrimPrefix(r.URL.Path, "/v1.0") == route {
			n++
		}
	}
	return n
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v) //nolint:errcheck
}

// wellKnown answers the folder probe batch with the given IDs; others 404.
func (f *fake) wellKnown(ids map[string]string) {
	f.handle("POST /$batch", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Requests []graphapi.BatchRequest }
		json.NewDecoder(r.Body).Decode(&req) //nolint:errcheck
		var resp struct {
			Responses []map[string]any `json:"responses"`
		}
		for _, q := range req.Requests {
			if id, ok := ids[q.ID]; ok {
				resp.Responses = append(resp.Responses, map[string]any{"id": q.ID, "status": 200, "body": map[string]string{"id": id}})
			} else {
				resp.Responses = append(resp.Responses, map[string]any{"id": q.ID, "status": 404, "body": map[string]any{"error": map[string]string{"code": "ErrorFolderNotFound"}}})
			}
		}
		writeJSON(w, resp)
	})
}

func folder(id, name string, children int, unread uint32) map[string]any {
	return map[string]any{"id": id, "displayName": name, "childFolderCount": children, "unreadItemCount": unread}
}

func page(value any) map[string]any { return map[string]any{"value": value} }

func testAccount() *config.Account {
	return &config.Account{ID: "work", Email: "me@example.com", Protocol: "graph", ServiceProvider: "outlook", AuthMethod: "oauth2"}
}

func newProvider(t *testing.T) *Provider {
	t.Helper()
	p, err := New(testAccount())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// norwegianMailbox serves a localized folder tree.
func (f *fake) norwegianMailbox() {
	f.wellKnown(map[string]string{"inbox": "I", "sentitems": "S", "drafts": "D", "deleteditems": "T", "junkemail": "J", "outbox": "O", "syncissues": "SI"})
	f.handle("GET /me/mailFolders", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, page([]any{
			folder("I", "Innboks", 1, 3),
			folder("D", "Utkast", 0, 0),
			folder("S", "Sendte elementer", 0, 0),
			folder("T", "Slettede elementer", 0, 0),
			folder("J", "Søppelpost", 0, 0),
			folder("O", "Utboks", 0, 0),
			folder("SI", "Synkroniseringsproblemer", 2, 0),
			folder("P", "Prosjekter", 1, 1),
			folder("X", "Sent", 0, 0),
		}))
	})
	f.handle("GET /me/mailFolders/I/childFolders", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, page([]any{folder("IV", "Viktig", 0, 0)}))
	})
	f.handle("GET /me/mailFolders/P/childFolders", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, page([]any{folder("P26", "2026", 0, 0)}))
	})
}

func TestFetchFoldersUsesRoleNames(t *testing.T) {
	f := newFake(t)
	f.norwegianMailbox()
	p := newProvider(t)
	folders, err := p.FetchFolders(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	attrs := map[string][]string{}
	for _, fo := range folders {
		names = append(names, fo.Name)
		attrs[fo.Name] = fo.Attributes
		if fo.Name == "INBOX" && fo.Unread != 3 {
			t.Errorf("INBOX unread = %d", fo.Unread)
		}
	}
	want := []string{"INBOX", "INBOX/Viktig", "Drafts", "Sent", "Trash", "Junk", "Prosjekter", "Prosjekter/2026", "Sent (me@example.com)", "Starred"}
	if !slices.Equal(names, want) {
		t.Fatalf("folders = %v\nwant      %v", names, want)
	}
	if !slices.Equal(attrs["Sent"], []string{`\Sent`}) || !slices.Equal(attrs["Trash"], []string{`\Trash`}) {
		t.Errorf("role attributes = %v", attrs)
	}
	if f.count("GET /me/mailFolders/SI/childFolders") != 0 {
		t.Error("listed the children of a hidden folder")
	}

	// A second listing reuses the well-known IDs.
	if _, err := p.FetchFolders(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := f.count("POST /$batch"); n != 1 {
		t.Errorf("well-known probe ran %d times", n)
	}

	for in, want := range map[string]string{
		"INBOX": "inbox", "Inbox": "inbox", "Sent": "sentitems", "Archive": "archive",
		"Sendte elementer": "S", "INBOX/Viktig": "IV", "Innboks/Viktig": "IV",
		"Prosjekter/2026": "P26", "P26": "P26", "Sent (me@example.com)": "X",
	} {
		got, starred, err := p.resolveFolder(context.Background(), in)
		if err != nil || got != want || starred {
			t.Errorf("resolveFolder(%q) = %q, %v, %v; want %q", in, got, starred, err, want)
		}
	}
	if _, starred, _ := p.resolveFolder(context.Background(), "Starred"); !starred {
		t.Error("Starred is not the flagged view")
	}
	if _, _, err := p.resolveFolder(context.Background(), "Nope"); err == nil {
		t.Error("resolved a folder that does not exist")
	}
}

func msgJSON(id, subject, date string) map[string]any {
	return map[string]any{
		"id": id, "subject": subject, "receivedDateTime": date, "isRead": false,
		"from":         map[string]any{"emailAddress": map[string]string{"name": "Ann", "address": "ann@example.com"}},
		"toRecipients": []any{map[string]any{"emailAddress": map[string]string{"address": "me@example.com"}}},
	}
}

func TestFetchEmailsPagingAndConversion(t *testing.T) {
	f := newFake(t)
	var queries []url.Values
	f.handle("GET /me/mailFolders/inbox/messages", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		queries = append(queries, q)
		if q.Get("page") == "2" {
			writeJSON(w, page([]any{msgJSON("m3", "three", "2026-01-01T00:00:00Z")}))
			return
		}
		m1 := msgJSON("m1", "one", "2026-01-03T00:00:00Z")
		m1["ccRecipients"] = []any{map[string]any{"emailAddress": map[string]string{"address": "cc@example.com"}}}
		m1["singleValueExtendedProperties"] = []any{
			map[string]string{"id": "String 0x1042", "value": "<parent@x>"},
			map[string]string{"id": "String 0x1039", "value": "<root@x> <parent@x>"},
		}
		draft := msgJSON("m2", "draft", "2026-01-02T00:00:00Z")
		draft["from"] = nil
		writeJSON(w, map[string]any{
			"value":           []any{m1, draft},
			"@odata.nextLink": f.srv.URL + "/v1.0/me/mailFolders/inbox/messages?page=2",
		})
	})
	p := newProvider(t)

	emails, err := p.FetchEmails(context.Background(), "INBOX", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(emails) != 3 {
		t.Fatalf("got %d emails, want 3 across two pages", len(emails))
	}
	q := queries[0]
	if q.Get("$top") != "999" || q.Get("$orderby") != "receivedDateTime desc" || q.Get("$skip") != "" {
		t.Errorf("limit 0 query = %v", q)
	}
	if !strings.Contains(q.Get("$select"), "ccRecipients") || !strings.Contains(q.Get("$expand"), "String 0x1042") {
		t.Errorf("select/expand = %q / %q", q.Get("$select"), q.Get("$expand"))
	}
	e := emails[0]
	if e.From != "Ann <ann@example.com>" || !slices.Equal(e.To, []string{"me@example.com", "cc@example.com"}) {
		t.Errorf("from/to = %q %v", e.From, e.To)
	}
	if e.InReplyTo != "<parent@x>" || !slices.Equal(e.References, []string{"<root@x>", "<parent@x>"}) {
		t.Errorf("threading = %q %v", e.InReplyTo, e.References)
	}
	if emails[1].From != "" || e.UID != idToUID("m1") || e.AccountID != "work" {
		t.Errorf("draft from = %q, uid = %d, account = %q", emails[1].From, e.UID, e.AccountID)
	}

	queries = nil
	emails, err = p.FetchEmails(context.Background(), "INBOX", 2, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(emails) != 2 || len(queries) != 1 {
		t.Fatalf("limit 2: %d emails over %d requests", len(emails), len(queries))
	}
	if q := queries[0]; q.Get("$top") != "2" || q.Get("$skip") != "100" {
		t.Errorf("limit/offset query = %v", q)
	}
}

func TestStarredListsFlaggedInboxMail(t *testing.T) {
	f := newFake(t)
	f.handle("GET /me/mailFolders/inbox/messages", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("$filter") != "flag/flagStatus eq 'flagged'" || q.Get("$orderby") != "" {
			t.Errorf("Starred query = %v", q)
		}
		writeJSON(w, page([]any{msgJSON("old", "old", "2025-01-01T00:00:00Z"), msgJSON("new", "new", "2026-01-01T00:00:00Z")}))
	})
	emails, err := newProvider(t).FetchEmails(context.Background(), "Starred", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(emails) != 1 || emails[0].Subject != "new" {
		t.Fatalf("Starred = %+v, want the newest flagged mail", emails)
	}
}

const htmlWithAttachment = "From: ann@example.com\r\nTo: me@example.com\r\nSubject: hi\r\nMIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=b\r\n\r\n" +
	"--b\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<p>Hello</p>\r\n" +
	"--b\r\nContent-Type: application/pdf; name=a.pdf\r\nContent-Disposition: attachment; filename=a.pdf\r\nContent-Transfer-Encoding: base64\r\n\r\nJVBERi0=\r\n--b--\r\n"

func TestUnknownUIDResolvesThroughScanAndPersists(t *testing.T) {
	f := newFake(t)
	f.handle("GET /me/mailFolders/inbox/messages", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "" {
			if r.URL.Query().Get("$select") != "id" {
				t.Errorf("scan query = %v", r.URL.Query())
			}
			writeJSON(w, map[string]any{
				"value":           []any{map[string]string{"id": "a"}, map[string]string{"id": "b"}},
				"@odata.nextLink": f.srv.URL + "/v1.0/me/mailFolders/inbox/messages?page=2",
			})
			return
		}
		writeJSON(w, page([]any{map[string]string{"id": "target"}}))
	})
	f.handle("GET /me/messages/target/$value", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, htmlWithAttachment) //nolint:errcheck
	})

	body, mimeType, atts, err := newProvider(t).FetchEmailBody(context.Background(), "INBOX", idToUID("target"))
	if err != nil {
		t.Fatal(err)
	}
	if mimeType != "text/html" || !strings.Contains(body, "<p>Hello</p>") {
		t.Errorf("body = %q (%s)", body, mimeType)
	}
	if len(atts) != 1 || atts[0].Filename != "a.pdf" || atts[0].PartID != "2" || atts[0].Data != nil {
		t.Errorf("attachments = %+v", atts)
	}
	scans := f.count("GET /me/mailFolders/inbox/messages")
	if scans != 2 {
		t.Errorf("scan took %d pages, want 2", scans)
	}

	// Another process (fresh memory) finds the ID on disk without a scan.
	resetState()
	if _, err := newProvider(t).FetchRawMessage(context.Background(), "INBOX", idToUID("target")); err != nil {
		t.Fatal(err)
	}
	if n := f.count("GET /me/mailFolders/inbox/messages"); n != scans {
		t.Errorf("a fresh process scanned again (%d requests)", n-scans)
	}
	if _, err := newProvider(t).FetchAttachment(context.Background(), "INBOX", idToUID("target"), atts[0].PartID, ""); err != nil {
		t.Errorf("FetchAttachment: %v", err)
	}
}

// collidingIDs finds two IDs with the same UID.
func collidingIDs(t *testing.T) (string, string) {
	t.Helper()
	seen := map[uint32]string{}
	for i := 0; i < 1<<22; i++ {
		id := fmt.Sprintf("id-%d", i)
		uid := idToUID(id)
		if other, ok := seen[uid]; ok {
			return other, id
		}
		seen[uid] = id
	}
	t.Fatal("no collision found")
	return "", ""
}

func TestUIDCollisionIsRefused(t *testing.T) {
	f := newFake(t)
	a, b := collidingIDs(t)
	rememberIDs("work", []string{a, b})
	_, err := newProvider(t).FetchRawMessage(context.Background(), "INBOX", idToUID(a))
	if err == nil || !strings.Contains(err.Error(), "more than one message") {
		t.Fatalf("err = %v, want an ambiguity error", err)
	}
	if len(f.requests) != 0 {
		t.Errorf("made %d requests for an ambiguous UID", len(f.requests))
	}

	// The ambiguity survives a restart and a listing that sees only one ID.
	resetState()
	rememberIDs("work", []string{a})
	if _, err := lookupID("work", idToUID(a)); err == nil {
		t.Error("ambiguous UID became usable again")
	}
	path, _ := idsPath("work")
	if _, err := os.Stat(path); err != nil {
		t.Errorf("ID map not on disk: %v", err)
	}
}
