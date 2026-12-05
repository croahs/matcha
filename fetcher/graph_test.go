package fetcher

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/floatpane/matcha/config"
	"github.com/floatpane/matcha/internal/graphapi"
)

// fakeGraph is a minimal Graph mailbox with one message ("m1") in every
// folder, for driving the fetcher's entry points end to end.
type fakeGraph struct {
	mu       sync.Mutex
	requests []string // "METHOD /path?query"
}

const fakeRawMessage = "From: ann@example.com\r\nTo: me@example.com\r\nSubject: hi\r\n" +
	"Content-Type: multipart/mixed; boundary=b\r\n\r\n" +
	"--b\r\nContent-Type: text/plain\r\n\r\nhello\r\n" +
	"--b\r\nContent-Type: text/plain; name=a.txt\r\nContent-Disposition: attachment; filename=a.txt\r\n\r\nfile\r\n--b--\r\n"

func startFakeGraph(t *testing.T) *fakeGraph {
	t.Helper()
	f := &fakeGraph{}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	oldBase, oldToken := graphapi.BaseURL, graphapi.TokenFunc
	graphapi.BaseURL = srv.URL + "/v1.0"
	graphapi.TokenFunc = func(string, bool) (string, error) { return "tok", nil }
	graphapi.ResetTokens()
	t.Cleanup(func() {
		graphapi.BaseURL, graphapi.TokenFunc = oldBase, oldToken
		graphapi.ResetTokens()
	})
	return f
}

func (f *fakeGraph) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

func (f *fakeGraph) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	path := strings.TrimPrefix(r.URL.Path, "/v1.0")
	f.mu.Lock()
	f.requests = append(f.requests, r.Method+" "+path+"?"+r.URL.RawQuery)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	message := map[string]any{
		"id": "m1", "subject": "hi", "receivedDateTime": "2026-01-01T00:00:00Z", "isRead": false,
		"from": map[string]any{"emailAddress": map[string]string{"address": "ann@example.com"}},
	}
	switch {
	case r.Method == http.MethodPost && path == "/$batch":
		var req struct{ Requests []graphapi.BatchRequest }
		json.Unmarshal(body, &req) //nolint:errcheck,gosec
		var out []map[string]any
		for _, q := range req.Requests {
			status, resp := 204, any(nil)
			switch {
			case q.Method == http.MethodGet: // well-known folder probe
				wk := strings.TrimPrefix(strings.Split(q.URL, "?")[0], "/me/mailFolders/")
				status, resp = 200, map[string]string{"id": "id-" + wk}
			case strings.HasSuffix(q.URL, "/move"):
				status, resp = 201, map[string]string{"id": "m1"}
			}
			out = append(out, map[string]any{"id": q.ID, "status": status, "body": resp})
		}
		enc.Encode(map[string]any{"responses": out}) //nolint:errcheck,gosec
	case r.Method == http.MethodGet && path == "/me/mailFolders":
		enc.Encode(map[string]any{"value": []any{ //nolint:errcheck,gosec
			map[string]any{"id": "id-inbox", "displayName": "Innboks", "unreadItemCount": 1},
			map[string]any{"id": "id-sentitems", "displayName": "Sendte elementer"},
			map[string]any{"id": "id-archive", "displayName": "Arkiv"},
			map[string]any{"id": "id-deleteditems", "displayName": "Slettede elementer"},
			map[string]any{"id": "id-outbox", "displayName": "Utboks"},
		}})
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/messages"):
		enc.Encode(map[string]any{"value": []any{message}}) //nolint:errcheck,gosec
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/messages/delta"):
		enc.Encode(map[string]any{"value": []any{message}, "@odata.deltaLink": graphapi.BaseURL + path + "?$deltatoken=1"}) //nolint:errcheck,gosec
	case r.Method == http.MethodGet && path == "/me/messages/m1/$value":
		w.Header().Set("Content-Type", "message/rfc822")
		io.WriteString(w, fakeRawMessage) //nolint:errcheck,gosec
	case r.Method == http.MethodPatch && path == "/me/messages/m1":
		enc.Encode(message) //nolint:errcheck,gosec
	case r.Method == http.MethodPost && path == "/me/messages/m1/move":
		w.WriteHeader(http.StatusCreated)
		enc.Encode(message) //nolint:errcheck,gosec
	case r.Method == http.MethodDelete && path == "/me/messages/m1":
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && path == "/me/sendMail":
		w.WriteHeader(http.StatusAccepted)
	default:
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":{"code":"NotFound","message":"`+r.Method+" "+path+`"}}`) //nolint:errcheck,gosec
	}
}

func TestGraphFetchFoldersShowsRoleNames(t *testing.T) {
	acct, dials := graphTrapAccount(t)
	startFakeGraph(t)
	folders, err := FetchFolders(acct)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range folders {
		names = append(names, f.Name)
	}
	want := []string{"INBOX", "Sent", "Archive", "Trash", "Starred"}
	if !slices.Equal(names, want) {
		t.Fatalf("folders = %v, want %v", names, want)
	}
	if dials.Load() != 0 {
		t.Fatal("IMAP dialed")
	}
}

func TestGraphStarredUsesFlagFilter(t *testing.T) {
	acct, dials := graphTrapAccount(t)
	f := startFakeGraph(t)
	// A folder cache from the account's IMAP days maps Starred to INBOX.
	if err := config.SaveAccountFolders(acct.ID, []string{"INBOX", "Starred"}, nil, nil, map[string]string{"Starred": "INBOX"}); err != nil {
		t.Fatal(err)
	}
	emails, err := FetchMailboxEmails(acct, FolderStarred, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(emails) != 1 {
		t.Fatalf("got %d emails", len(emails))
	}
	reqs := f.seen()
	if len(reqs) != 1 || !strings.Contains(reqs[0], "flagStatus") || !strings.HasPrefix(reqs[0], "GET /me/mailFolders/inbox/messages?") {
		t.Fatalf("requests = %v, want one flag-filtered Inbox listing", reqs)
	}
	if dials.Load() != 0 {
		t.Fatal("IMAP dialed")
	}
}

func TestGraphSyncStoresAndUsesDeltaLink(t *testing.T) {
	acct, _ := graphTrapAccount(t)
	f := startFakeGraph(t)
	if _, err := SyncFolderEmails(acct, "INBOX"); err != nil {
		t.Fatal(err)
	}
	st, ok := config.LoadFolderSyncState("INBOX", acct.ID)
	if !ok || !strings.HasSuffix(st.DeltaLink, "$deltatoken=1") || st.FullAt.IsZero() {
		t.Fatalf("sync state = %+v, %v", st, ok)
	}
	before := len(f.seen())
	emails, err := SyncFolderEmails(acct, "INBOX")
	if err != nil || len(emails) != 1 {
		t.Fatalf("second sync: %v, %v", emails, err)
	}
	reqs := f.seen()[before:]
	if len(reqs) != 1 || !strings.Contains(reqs[0], "/messages/delta?") || !strings.Contains(reqs[0], "deltatoken=1") {
		t.Fatalf("second sync requests = %v, want one delta round", reqs)
	}
}
