// Package graphapi is a small Microsoft Graph v1.0 client for mail: OAuth2
// bearer tokens, throttling, paging, JSON $batch and sendMail. backend/graph
// uses it for every mail operation and sender for delivery, so neither has
// to import the other.
package graphapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/floatpane/matcha/config"
	"github.com/floatpane/matcha/internal/httpclient"
)

// Swappable for tests.
var (
	BaseURL   = "https://graph.microsoft.com/v1.0"
	TokenFunc = func(email string, force bool) (string, error) {
		return config.GetOAuth2TokenFor(email, "outlook-graph", force)
	}
	HTTPClient = httpclient.New(httpclient.GraphRequestTimeout)
)

const (
	// PreferImmutableID makes Graph return IDs that survive moves between
	// folders of the mailbox. The header only applies to the request it is
	// on, so every request (and every nextLink/deltaLink) carries it.
	PreferImmutableID = `IdType="ImmutableId"`

	// tokenTTL is how long an access token is reused before asking the OAuth
	// helper again. The helper refreshes tokens with less than 5 minutes left,
	// so a cached token is always valid for its whole TTL.
	tokenTTL = 4 * time.Minute

	// maxConcurrent bounds requests in flight per mailbox. Exchange Online
	// allows 4 concurrent requests per app and mailbox and answers more with
	// 429 MailboxConcurrency; one slot stays free for other processes.
	maxConcurrent = 3

	// maxRetries bounds retries of a throttled (429/503/504) request.
	maxRetries = 3

	// batchRetries bounds rounds of a $batch. Exchange runs about four
	// requests of a mailbox at once and throttles the rest of a 20-request
	// batch, so a bulk action needs more rounds than one request does.
	batchRetries = 8

	// maxBatch is the most requests one JSON $batch call may carry.
	maxBatch = 20
)

// ErrUnauthorized means Graph rejected the access token even after a fresh
// one was fetched: the token lacks the Graph scopes or was revoked. Retrying
// does not help; the account must be authorized again.
var ErrUnauthorized = errors.New("graph: access token rejected")

// Error is an error response from Graph.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("graph: HTTP %d", e.Status)
	}
	return fmt.Sprintf("graph: HTTP %d %s: %s", e.Status, e.Code, e.Message)
}

// StatusOf returns the HTTP status of a Graph error, or 0.
func StatusOf(err error) int {
	var e *Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// IsNotFound reports whether err is a Graph 404.
func IsNotFound(err error) bool { return StatusOf(err) == http.StatusNotFound }

func parseError(status int, body []byte) error {
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &env)
	return &Error{Status: status, Code: env.Error.Code, Message: env.Error.Message}
}

// Client makes Graph requests as one mailbox user. It is cheap to create;
// tokens and the concurrency limit are shared per email address.
type Client struct {
	email string
}

// New returns a client for the account with the given email address.
func New(email string) *Client {
	return &Client{email: email}
}

type cachedToken struct {
	token   string
	fetched time.Time
}

var (
	tokenMu sync.Mutex
	tokens  = map[string]cachedToken{}

	slotsMu sync.Mutex
	slots   = map[string]chan struct{}{}
)

// ResetTokens forgets every cached access token.
func ResetTokens() {
	tokenMu.Lock()
	defer tokenMu.Unlock()
	clear(tokens)
}

// token returns a cached access token, or a fresh one when fresh is set or
// the cached one is older than tokenTTL.
func (c *Client) token(fresh bool) (string, error) {
	tokenMu.Lock()
	defer tokenMu.Unlock()
	if t, ok := tokens[c.email]; ok && !fresh && time.Since(t.fetched) < tokenTTL {
		return t.token, nil
	}
	tok, err := TokenFunc(c.email, fresh)
	if errors.Is(err, config.ErrSignInRequired) {
		return "", fmt.Errorf("%w (%v); run `matcha oauth auth %s --provider outlook-graph`", ErrUnauthorized, err, c.email)
	}
	if err != nil {
		return "", err
	}
	tokens[c.email] = cachedToken{token: tok, fetched: time.Now()}
	return tok, nil
}

// acquire takes one of the mailbox's request slots.
func (c *Client) acquire(ctx context.Context) (release func(), err error) {
	slotsMu.Lock()
	ch, ok := slots[c.email]
	if !ok {
		ch = make(chan struct{}, maxConcurrent)
		slots[c.email] = ch
	}
	slotsMu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// resolve turns a path ("/me/messages") or a nextLink/deltaLink into a URL.
// Links must point back at BaseURL so the bearer token never leaves Graph.
func resolve(target string) (string, error) {
	if strings.HasPrefix(target, "/") {
		return BaseURL + target, nil
	}
	if strings.HasPrefix(target, BaseURL+"/") {
		return target, nil
	}
	return "", fmt.Errorf("graph: refusing to follow link outside %s", BaseURL)
}

// retryDelay is how long to wait before retrying a throttled request:
// Retry-After when Graph sends it, else 1s, 2s, 4s.
func retryDelay(h http.Header, attempt int) time.Duration {
	if s := h.Get("Retry-After"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n >= 0 {
			return time.Duration(n) * time.Second
		}
		if t, err := http.ParseTime(s); err == nil {
			return time.Until(t)
		}
	}
	return time.Second << attempt
}

// retryable reports whether a request that got status may be sent again.
// A 503 or 504 can come after Graph acted on the request, so a POST (a
// sendMail could go out twice) is only sent again after a 429.
func retryable(method string, status int) bool {
	if method == http.MethodPost {
		return status == http.StatusTooManyRequests
	}
	return throttled(status)
}

func throttled(status int) bool {
	return status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Do sends one request and returns the response body. body is sent as is
// with contentType; prefer adds Prefer values to the immutable-ID one.
// Throttled requests are retried, and a 401 is retried once with a fresh
// token before it becomes ErrUnauthorized.
func (c *Client) Do(ctx context.Context, method, target string, body []byte, contentType string, prefer ...string) ([]byte, error) {
	u, err := resolve(target)
	if err != nil {
		return nil, err
	}
	preferHeader := strings.Join(append([]string{PreferImmutableID}, prefer...), ", ")
	freshToken := false
	for attempt := 0; ; {
		tok, err := c.token(freshToken)
		if err != nil {
			return nil, err
		}
		var reqBody io.Reader
		if body != nil {
			reqBody = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, u, reqBody)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Prefer", preferHeader)
		if body != nil {
			req.Header.Set("Content-Type", contentType)
		}

		release, err := c.acquire(ctx)
		if err != nil {
			return nil, err
		}
		resp, err := HTTPClient.Do(req)
		if err != nil {
			release()
			return nil, fmt.Errorf("graph: %w", err)
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close() //nolint:errcheck,gosec
		release()
		if err != nil {
			return nil, fmt.Errorf("graph: %w", err)
		}

		switch {
		case resp.StatusCode == http.StatusUnauthorized && !freshToken:
			freshToken = true
			continue
		case resp.StatusCode == http.StatusUnauthorized:
			return nil, fmt.Errorf("%w (%v); run `matcha oauth auth %s --provider outlook-graph`", ErrUnauthorized, parseError(resp.StatusCode, data), c.email)
		case retryable(method, resp.StatusCode) && attempt < maxRetries:
			if err := sleep(ctx, retryDelay(resp.Header, attempt)); err != nil {
				return nil, err
			}
			attempt++
			continue
		case resp.StatusCode >= 400:
			return nil, parseError(resp.StatusCode, data)
		}
		return data, nil
	}
}

// JSON sends in (if non-nil) as JSON and decodes the response into out (if
// non-nil).
func (c *Client) JSON(ctx context.Context, method, target string, in, out any, prefer ...string) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	data, err := c.Do(ctx, method, target, body, "application/json", prefer...)
	if err != nil {
		return err
	}
	if out == nil || len(data) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("graph: decode %s: %w", method, err)
	}
	return nil
}

// Page is one page of a Graph collection.
type Page struct {
	Value     json.RawMessage `json:"value"`
	NextLink  string          `json:"@odata.nextLink"`
	DeltaLink string          `json:"@odata.deltaLink"`
}

// EachPage GETs target and then every @odata.nextLink, calling fn with each
// page until fn returns false or the collection ends. It returns the
// @odata.deltaLink of the last page, if any.
func (c *Client) EachPage(ctx context.Context, target string, fn func(Page) (bool, error), prefer ...string) (string, error) {
	for target != "" {
		var page Page
		if err := c.JSON(ctx, http.MethodGet, target, nil, &page, prefer...); err != nil {
			return "", err
		}
		more, err := fn(page)
		if err != nil {
			return "", err
		}
		if !more {
			return "", nil
		}
		if page.DeltaLink != "" {
			return page.DeltaLink, nil
		}
		target = page.NextLink
	}
	return "", nil
}

// BatchRequest is one request inside a JSON $batch call. URL is relative to
// the API version ("/me/messages/{id}").
type BatchRequest struct {
	ID      string            `json:"id"`
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Body    any               `json:"body,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// BatchResponse is the answer to one BatchRequest.
type BatchResponse struct {
	ID      string            `json:"id"`
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    json.RawMessage   `json:"body"`
}

// Err returns the response as an error, or nil for a success status.
func (r BatchResponse) Err() error {
	if r.Status < 400 {
		return nil
	}
	return parseError(r.Status, r.Body)
}

// Batch sends requests through POST /$batch, 20 per call, and returns the
// responses by request ID. Requests Graph throttles inside a batch are sent
// again after their Retry-After, at most batchRetries times; their last
// response is returned either way.
func (c *Client) Batch(ctx context.Context, reqs []BatchRequest) (map[string]BatchResponse, error) {
	out := make(map[string]BatchResponse, len(reqs))
	pending := reqs
	for attempt := 0; len(pending) > 0; attempt++ {
		var retry []BatchRequest
		var wait time.Duration
		for start := 0; start < len(pending); start += maxBatch {
			chunk := pending[start:min(start+maxBatch, len(pending))]
			for i := range chunk {
				if chunk[i].Headers == nil {
					chunk[i].Headers = map[string]string{}
				}
				chunk[i].Headers["Prefer"] = PreferImmutableID
				if chunk[i].Body != nil {
					chunk[i].Headers["Content-Type"] = "application/json"
				}
			}
			var resp struct {
				Responses []BatchResponse `json:"responses"`
			}
			if err := c.JSON(ctx, http.MethodPost, "/$batch", map[string]any{"requests": chunk}, &resp); err != nil {
				return nil, err
			}
			byID := make(map[string]BatchRequest, len(chunk))
			for _, r := range chunk {
				byID[r.ID] = r
			}
			for _, r := range resp.Responses {
				out[r.ID] = r
				if throttled(r.Status) && attempt < batchRetries {
					retry = append(retry, byID[r.ID])
					h := http.Header{}
					h.Set("Retry-After", r.Headers["Retry-After"])
					wait = max(wait, retryDelay(h, attempt))
				}
			}
		}
		if len(retry) > 0 {
			if err := sleep(ctx, wait); err != nil {
				return nil, err
			}
		}
		pending = retry
	}
	return out, nil
}
