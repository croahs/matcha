package graphapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// fakeGraph points the package at an httptest server and a fake token
// source, and clears the token cache around the test.
func fakeGraph(t *testing.T, h http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	oldBase, oldToken := BaseURL, TokenFunc
	t.Cleanup(func() { BaseURL, TokenFunc = oldBase, oldToken })
	BaseURL = srv.URL + "/v1.0"
	var fetches atomic.Int32
	TokenFunc = func(string, bool) (string, error) {
		n := fetches.Add(1)
		return fmt.Sprintf("tok%d", n), nil
	}
	ResetTokens()
	t.Cleanup(ResetTokens)
	return srv, &fetches
}

func TestHeadersAndPaging(t *testing.T) {
	var srv *httptest.Server
	srv, _ = fakeGraph(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer tok1" {
			t.Errorf("Authorization = %q", got)
		}
		prefer := r.Header.Get("Prefer")
		if !strings.Contains(prefer, `IdType="ImmutableId"`) || !strings.Contains(prefer, "odata.maxpagesize=2") {
			t.Errorf("Prefer = %q, want immutable ID and page size on every page", prefer)
		}
		switch r.URL.Query().Get("page") {
		case "":
			fmt.Fprintf(w, `{"value":[1,2],"@odata.nextLink":"%s/v1.0/me/x?page=2"}`, srv.URL)
		case "2":
			fmt.Fprint(w, `{"value":[3],"@odata.deltaLink":"`+srv.URL+`/v1.0/me/x?delta=1"}`)
		}
	})

	var got []int
	delta, err := New("me@example.com").EachPage(context.Background(), "/me/x", func(p Page) (bool, error) {
		var v []int
		if err := json.Unmarshal(p.Value, &v); err != nil {
			return false, err
		}
		got = append(got, v...)
		return true, nil
	}, "odata.maxpagesize=2")
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != "[1 2 3]" {
		t.Fatalf("pages = %v", got)
	}
	if !strings.HasSuffix(delta, "/me/x?delta=1") {
		t.Fatalf("delta link = %q", delta)
	}
}

func TestRetryAfter429(t *testing.T) {
	var calls atomic.Int32
	fakeGraph(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		fmt.Fprint(w, `{"ok":true}`)
	})
	var out struct{ OK bool }
	if err := New("me@example.com").JSON(context.Background(), http.MethodGet, "/me", nil, &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK || calls.Load() != 2 {
		t.Fatalf("ok=%v calls=%d, want a retry after the 429", out.OK, calls.Load())
	}
}

func TestUnauthorizedRetriesOnceWithFreshToken(t *testing.T) {
	_, fetches := fakeGraph(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer tok1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{}`)
	})
	c := New("me@example.com")
	if err := c.JSON(context.Background(), http.MethodGet, "/me", nil, nil); err != nil {
		t.Fatal(err)
	}
	if fetches.Load() != 2 {
		t.Fatalf("token fetches = %d, want 2", fetches.Load())
	}
	// The fresh token is cached.
	if err := c.JSON(context.Background(), http.MethodGet, "/me", nil, nil); err != nil || fetches.Load() != 2 {
		t.Fatalf("err=%v fetches=%d, want cached token", err, fetches.Load())
	}
}

func TestPersistentUnauthorized(t *testing.T) {
	fakeGraph(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	err := New("me@example.com").JSON(context.Background(), http.MethodGet, "/me", nil, nil)
	if !errors.Is(err, ErrUnauthorized) || !strings.Contains(err.Error(), "--provider outlook-graph") {
		t.Fatalf("err = %v, want ErrUnauthorized with re-auth hint", err)
	}
}

func TestNotFound(t *testing.T) {
	fakeGraph(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"error":{"code":"ErrorFolderNotFound","message":"nope"}}`)
	})
	err := New("me@example.com").JSON(context.Background(), http.MethodGet, "/me/mailFolders/archive", nil, nil)
	if !IsNotFound(err) || !strings.Contains(err.Error(), "ErrorFolderNotFound") {
		t.Fatalf("err = %v", err)
	}
}

func TestRefusesForeignLinks(t *testing.T) {
	fakeGraph(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"value":[],"@odata.nextLink":"https://evil.example/steal"}`)
	})
	_, err := New("me@example.com").EachPage(context.Background(), "/me/x", func(Page) (bool, error) { return true, nil })
	if err == nil {
		t.Fatal("followed a nextLink outside Graph")
	}
}

func TestBatchChunksAndRetriesThrottled(t *testing.T) {
	var posts atomic.Int32
	var throttledOnce atomic.Bool
	fakeGraph(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1.0/$batch" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		posts.Add(1)
		var req struct{ Requests []BatchRequest }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if len(req.Requests) > 20 {
			t.Errorf("batch of %d requests", len(req.Requests))
		}
		var resp struct {
			Responses []BatchResponse `json:"responses"`
		}
		for _, q := range req.Requests {
			if q.Headers["Prefer"] != PreferImmutableID {
				t.Errorf("request %s lacks the immutable-ID Prefer header", q.ID)
			}
			status := 204
			hdr := map[string]string{}
			if q.ID == "7" && throttledOnce.CompareAndSwap(false, true) {
				status = 429
				hdr["Retry-After"] = "0"
			}
			resp.Responses = append(resp.Responses, BatchResponse{ID: q.ID, Status: status, Headers: hdr})
		}
		json.NewEncoder(w).Encode(resp) //nolint:errcheck
	})
	var reqs []BatchRequest
	for i := range 25 {
		reqs = append(reqs, BatchRequest{ID: fmt.Sprint(i), Method: "DELETE", URL: fmt.Sprintf("/me/messages/%d", i)})
	}
	got, err := New("me@example.com").Batch(context.Background(), reqs)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 25 || got["7"].Status != 204 {
		t.Fatalf("responses = %d, #7 = %d", len(got), got["7"].Status)
	}
	if posts.Load() != 3 {
		t.Fatalf("posts = %d, want 2 chunks + 1 retry", posts.Load())
	}
}

func TestSendMIMEAddsBccAndNormalizesLineEndings(t *testing.T) {
	var posted []byte
	fakeGraph(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1.0/me/sendMail" || r.Header.Get("Content-Type") != "text/plain" {
			t.Errorf("unexpected %s %s (%s)", r.Method, r.URL.Path, r.Header.Get("Content-Type"))
		}
		body, _ := io.ReadAll(r.Body)
		var err error
		if posted, err = base64.StdEncoding.DecodeString(string(body)); err != nil {
			t.Errorf("body is not base64: %v", err)
		}
		w.WriteHeader(http.StatusAccepted)
	})
	raw := "From: me@example.com\nTo: \"Doe, Jane\" <jane@example.com>\nCc: Bob <BOB@example.com>\nSubject: hi\n\nbody\n"
	rcpts := []string{"jane@example.com", "bob@example.com", "secret@example.com", "Hidden <hidden@example.com>"}
	if err := SendMIME(context.Background(), "me@example.com", rcpts, []byte(raw)); err != nil {
		t.Fatal(err)
	}
	s := string(posted)
	if !strings.Contains(s, "Bcc: <secret@example.com>, <hidden@example.com>\r\n") {
		t.Fatalf("missing Bcc header:\n%s", s)
	}
	if strings.Contains(strings.ReplaceAll(s, "\r\n", ""), "\n") {
		t.Fatalf("bare LF left in message:\n%q", s)
	}
	if !strings.HasSuffix(s, "\r\n\r\nbody\r\n") {
		t.Fatalf("body changed: %q", s)
	}
}

func TestSendMIMENoBccWhenAllNamed(t *testing.T) {
	raw := []byte("To: a@example.com\r\nSubject: x\r\n\r\nb")
	got, err := withBcc(raw, []string{"A@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "Bcc:") {
		t.Fatalf("unexpected Bcc: %q", got)
	}
}

func TestSendMIMETooLarge(t *testing.T) {
	fakeGraph(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("an oversized message reached Graph")
	})
	raw := "To: a@example.com\r\n\r\n" + strings.Repeat("x", 3<<20+1)
	err := SendMIME(context.Background(), "me@example.com", []string{"a@example.com"}, []byte(raw))
	if err == nil || !strings.Contains(err.Error(), "too large to send through Graph") || !strings.Contains(err.Error(), "https://outlook.office.com/mail/") {
		t.Fatalf("err = %v", err)
	}
}
