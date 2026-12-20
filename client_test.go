package plexapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/httpclient/v2"
	"github.com/cplieger/go/masked"
)

// newTestClient builds a Client against srv with fast retries.
func newTestClient(t *testing.T, srv *httptest.Server, opts ...Option) *Client {
	t.Helper()
	opts = append([]Option{WithBaseDelay(time.Millisecond)}, opts...)
	c, err := New(srv.URL, masked.NewSecret("test-token"), opts...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNewValidation(t *testing.T) {
	tests := []struct {
		name    string
		url     string
		wantErr string
	}{
		{name: "ftp scheme", url: "ftp://plex:32400", wantErr: "http or https"},
		{name: "no host", url: "http://", wantErr: "host"},
		{name: "garbage", url: "http://plex:32400\x7f", wantErr: "invalid"},
		{name: "valid http", url: "http://plex:32400"},
		{name: "valid https with path", url: "https://plex.example.com/plex"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(tt.url, masked.NewSecret("tok"))
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("New(%q) error = %v", tt.url, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("New(%q) error = %v, want containing %q", tt.url, err, tt.wantErr)
			}
		})
	}
}

func TestNewRejectsEmptyCAPEM(t *testing.T) {
	for _, tc := range []struct {
		name string
		pem  []byte
	}{
		{name: "garbage", pem: []byte("not a pem")},
		{name: "empty", pem: []byte{}},
		{name: "nil", pem: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New("https://plex:32400", masked.NewSecret("tok"), WithCACertPEM(tc.pem)); err == nil {
				t.Errorf("New(WithCACertPEM(%q)) succeeded, want a construction error", tc.pem)
			}
		})
	}
}

// TestTokenTravelsInHeaderOnly pins the token-confidentiality contract:
// X-Plex-Token is a header, the URL never carries it.
func TestTokenTravelsInHeaderOnly(t *testing.T) {
	var gotToken, gotURI, gotAccept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get("X-Plex-Token")
		gotAccept = r.Header.Get("Accept")
		gotURI = r.RequestURI
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := newTestClient(t, srv)
	if err := c.Get(t.Context(), "/identity", nil); err != nil {
		t.Fatal(err)
	}
	if gotToken != "test-token" {
		t.Errorf("X-Plex-Token header = %q", gotToken)
	}
	if strings.Contains(gotURI, "test-token") {
		t.Errorf("token leaked into URI %q", gotURI)
	}
	if !strings.Contains(gotURI, "identity") {
		t.Errorf("unexpected URI %q", gotURI)
	}
	if gotAccept != "application/json" {
		t.Errorf("Accept header = %q, want application/json", gotAccept)
	}
}

// TestPathGuard pins the same-origin defense: absolute and scheme-relative
// references must be rejected before any request is sent.
func TestPathGuard(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("request escaped the path guard")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c := newTestClient(t, srv)

	for _, path := range []string{
		"https://evil.example.com/steal",
		"http://evil.example.com/steal",
		"//evil.example.com/steal",
	} {
		err := c.Get(t.Context(), path, nil)
		if err == nil || !strings.Contains(err.Error(), "must be relative") {
			t.Errorf("Get(%q) error = %v, want path-guard rejection", path, err)
		}
	}
}

// TestRedirectRefused pins the redirect policy: a 302 is surfaced as a
// StatusError, never followed (following would forward X-Plex-Token).
func TestRedirectRefused(t *testing.T) {
	var followed atomic.Bool
	evil := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		followed.Store(true)
	}))
	defer evil.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evil.URL, http.StatusFound)
	}))
	defer srv.Close()

	c := newTestClient(t, srv)
	err := c.Get(t.Context(), "/x", nil)
	se, ok := errors.AsType[*StatusError](err)
	if !ok || se.Code != http.StatusFound {
		t.Errorf("Get through 302 = %v, want StatusError 302", err)
	}
	if followed.Load() {
		t.Error("client followed the redirect")
	}
}

func TestDoStatusMapping(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		marker bool
		check  func(t *testing.T, err error)
	}{
		{name: "404 on a route is ErrRouteNotServed", status: 404, marker: true, check: func(t *testing.T, err error) {
			t.Helper()
			if !errors.Is(err, ErrRouteNotServed) {
				t.Fatalf("err = %v, want ErrRouteNotServed", err)
			}
			if !strings.Contains(err.Error(), "GET /x") {
				t.Errorf("message %q does not name the call", err)
			}
		}},
		{name: "401 is StatusError", status: 401, check: func(t *testing.T, err error) {
			t.Helper()
			se, ok := errors.AsType[*StatusError](err)
			if !ok || se.Code != 401 {
				t.Errorf("err = %v, want StatusError 401", err)
			}
		}},
		{name: "empty body is fine", status: 200, body: "", check: func(t *testing.T, err error) {
			t.Helper()
			if err != nil {
				t.Errorf("err = %v", err)
			}
		}},
		{name: "malformed JSON errors", status: 200, body: "{truncated", check: func(t *testing.T, err error) {
			t.Helper()
			if err == nil || !strings.Contains(err.Error(), "decoding") {
				t.Errorf("err = %v, want decode error", err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tt.marker {
					w.Header().Set(plexProtocolHeader, "1.0")
				}
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			var out map[string]any
			err := newTestClient(t, srv, WithMaxAttempts(1)).Get(t.Context(), "/x", &out)
			tt.check(t, err)
		})
	}
}

func TestDoBodyCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		big := strings.Repeat("x", int(DefaultMaxBodyBytes)+10)
		_, _ = w.Write([]byte(`{"pad":"` + big + `"}`))
	}))
	defer srv.Close()
	var out map[string]any
	err := newTestClient(t, srv).Get(t.Context(), "/x", &out)
	tle, ok := errors.AsType[*ResponseTooLargeError](err)
	if !ok || tle.Limit != DefaultMaxBodyBytes {
		t.Errorf("err = %v, want ResponseTooLargeError with limit %d", err, DefaultMaxBodyBytes)
	}
	if !strings.Contains(err.Error(), "GET /x") {
		t.Errorf("message %q does not name the call that blew the cap", err)
	}
	if ok && tle.IsTransient() {
		t.Error("IsTransient() = true, want false: a retry reads the same body under the same cap")
	}
	if httpclient.IsTransient(fmt.Errorf("wrapped: %w", err)) {
		t.Error("httpclient.IsTransient(wrapped ResponseTooLargeError) = true, want false")
	}
}

// TestStreamDecodeEdges pins the streaming-decode contract of decodeBody:
// over-cap always wins as the typed error, exactly-at-cap decodes, and
// trailing non-whitespace stays an error like json.Unmarshal's.
func TestStreamDecodeEdges(t *testing.T) {
	serve := func(t *testing.T, payload string) *Client {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(payload))
		}))
		t.Cleanup(srv.Close)
		return newTestClient(t, srv, WithMaxBodyBytes(64))
	}
	var out map[string]any

	t.Run("over cap with valid JSON prefix is the typed error", func(t *testing.T) {
		c := serve(t, `{"pad":"`+strings.Repeat("x", 200)+`"}`)
		err := c.Get(t.Context(), "/x", &out)
		tle, ok := errors.AsType[*ResponseTooLargeError](err)
		if !ok || tle.Limit != 64 {
			t.Errorf("err = %v, want ResponseTooLargeError limit 64", err)
		}
	})
	t.Run("valid value with huge trailing content is over-cap not trailing", func(t *testing.T) {
		c := serve(t, `{}`+strings.Repeat(" ", 200))
		err := c.Get(t.Context(), "/x", &out)
		if _, ok := errors.AsType[*ResponseTooLargeError](err); !ok {
			t.Errorf("err = %v, want ResponseTooLargeError", err)
		}
	})
	t.Run("exactly at cap decodes", func(t *testing.T) {
		payload := `{"pad":"` + strings.Repeat("x", 64-10) + `"}`
		if int64(len(payload)) != 64 {
			t.Fatalf("fixture drifted: len = %d, want 64", len(payload))
		}
		c := serve(t, payload)
		if err := c.Get(t.Context(), "/x", &out); err != nil {
			t.Errorf("exactly-at-cap Get: %v", err)
		}
	})
	t.Run("trailing non-whitespace within cap is an unknown answer", func(t *testing.T) {
		c := serve(t, `{} garbage`)
		err := c.Get(t.Context(), "/x", &out)
		if !IsUnknownAnswer(err) {
			t.Errorf("err = %v (%T), want *UnknownAnswerError", err, err)
		}
	})
	t.Run("truncated JSON within cap is a decode error", func(t *testing.T) {
		c := serve(t, `{"pad":`)
		err := c.Get(t.Context(), "/x", &out)
		if err == nil || !strings.Contains(err.Error(), "decoding response") {
			t.Errorf("err = %v, want a decoding-response error", err)
		}
	})
	t.Run("trailing whitespace within cap decodes clean", func(t *testing.T) {
		c := serve(t, `{}   `)
		if err := c.Get(t.Context(), "/x", &out); err != nil {
			t.Errorf("trailing-whitespace Get: %v", err)
		}
	})
	// A body filling the cap exactly is inside the limit; a decode failure
	// on it must be a decode failure, not a cap error naming a cap the
	// response never exceeded.
	t.Run("exactly at cap with malformed JSON is a decode error", func(t *testing.T) {
		payload := `{"pad":"` + strings.Repeat("x", 56)
		if int64(len(payload)) != 64 {
			t.Fatalf("fixture drifted: len = %d, want 64", len(payload))
		}
		c := serve(t, payload)
		err := c.Get(t.Context(), "/x", &out)
		if tle, ok := errors.AsType[*ResponseTooLargeError](err); ok {
			t.Errorf("Get on a 64-byte body at a 64-byte cap = %v, want a decode error not a %d-byte over-cap error", err, tle.Limit)
		}
		if err == nil || !strings.Contains(err.Error(), "decoding response") {
			t.Errorf("Get on a 64-byte body at a 64-byte cap = %v, want a decoding-response error", err)
		}
	})
}

// TestMaxAttemptsBelowOneMakesOneAttempt pins the documented floor of
// WithMaxAttempts: a non-positive count still means exactly one attempt.
func TestMaxAttemptsBelowOneMakesOneAttempt(t *testing.T) {
	tests := []struct {
		name     string
		attempts int
	}{
		{name: "zero", attempts: 0},
		{name: "negative", attempts: -3},
		{name: "one", attempts: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer srv.Close()

			err := newTestClient(t, srv, WithMaxAttempts(tt.attempts)).Get(t.Context(), "/x", nil)
			se, ok := errors.AsType[*StatusError](err)
			if !ok || se.Code != http.StatusServiceUnavailable {
				t.Errorf("Get under WithMaxAttempts(%d) = %v, want StatusError 503", tt.attempts, err)
			}
			if got := calls.Load(); got != 1 {
				t.Errorf("WithMaxAttempts(%d): server saw %d requests, want 1", tt.attempts, got)
			}
		})
	}
}

// TestGetRetriesTransient pins transparent retry: a 503 then 200 sequence
// succeeds without caller involvement.
func TestGetRetriesTransient(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"MediaContainer":{}}`))
	}))
	defer srv.Close()
	var out MC[map[string]any]
	if err := newTestClient(t, srv).Get(t.Context(), "/x", &out); err != nil {
		t.Fatalf("Get = %v after transient 503", err)
	}
	if calls.Load() != 2 {
		t.Errorf("server saw %d calls, want 2", calls.Load())
	}
}

// A GET is retried exactly on the statuses httpclient's one rule accepts, and
// a PUT is sent once whatever it answers.
func TestRetriesFollowTheSharedStatusRule(t *testing.T) {
	for _, tc := range []struct {
		status int
		calls  int32
	}{
		{http.StatusRequestTimeout, 3},
		{http.StatusTooManyRequests, 3},
		{http.StatusInternalServerError, 3},
		{http.StatusInsufficientStorage, 3},
		{599, 3},
		{http.StatusBadRequest, 1},
		{http.StatusNotImplemented, 1},
		{http.StatusHTTPVersionNotSupported, 1},
		{http.StatusVariantAlsoNegotiates, 1},
		{http.StatusLoopDetected, 1},
		{http.StatusNotExtended, 1},
		{http.StatusNetworkAuthenticationRequired, 1},
	} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()
			var out MC[map[string]any]
			_ = newTestClient(t, srv, WithMaxAttempts(3)).Get(t.Context(), "/x", &out)
			if got := calls.Load(); got != tc.calls {
				t.Errorf("GET answered %d drew %d calls, want %d", tc.status, got, tc.calls)
			}
		})
	}
	t.Run("PUT 408", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusRequestTimeout)
		}))
		defer srv.Close()
		_ = newTestClient(t, srv, WithMaxAttempts(3)).SetAudioStream(t.Context(), StreamSelection{PartID: 1, StreamID: 2})
		if got := calls.Load(); got != 1 {
			t.Errorf("PUT answered 408 drew %d calls, want 1", got)
		}
	})
}

// TestPutNeverRetried pins the mutation contract: a PUT that answers 503 is
// NOT retried (at-most-once application).
func TestPutNeverRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	c := newTestClient(t, srv)
	err := c.SetAudioStream(t.Context(), StreamSelection{PartID: 1, StreamID: 2})
	se, ok := errors.AsType[*StatusError](err)
	if !ok || se.Code != 503 {
		t.Fatalf("err = %v, want StatusError 503", err)
	}
	if calls.Load() != 1 {
		t.Errorf("PUT was attempted %d times, want exactly 1", calls.Load())
	}
}

func TestObserverCountsRetries(t *testing.T) {
	var calls atomic.Int32
	var retries atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithObserver(httpclient.Observer{Attempt: func(a httpclient.Attempt) {
		if a.Wait > 0 {
			retries.Add(1)
		}
	}}))
	if err := c.Get(t.Context(), "/x", nil); err != nil {
		t.Fatal(err)
	}
	if retries.Load() != 2 {
		t.Errorf("observer counted %d retries, want 2", retries.Load())
	}
}

func TestForToken(t *testing.T) {
	var gotToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get("X-Plex-Token")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c := newTestClient(t, srv)
	u := c.ForToken(masked.NewSecret("user-token"))
	if err := u.Get(t.Context(), "/x", nil); err != nil {
		t.Fatal(err)
	}
	if gotToken != "user-token" {
		t.Errorf("token = %q, want user-token", gotToken)
	}
	if u.httpClient != c.httpClient {
		t.Error("ForToken did not share the transport")
	}
	if !c.Token().Equal(masked.NewSecret("test-token")) {
		t.Error("original client token mutated")
	}
}

// TestWithTimeoutDefaultOnlyWithoutCallerDeadline pins the request-timeout
// wiring end-to-end: the WithTimeout default bounds a request only when
// the caller brought no deadline, and a caller deadline is never undercut.
func TestWithTimeoutDefaultOnlyWithoutCallerDeadline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(150 * time.Millisecond):
			_, _ = w.Write([]byte(`{}`))
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithTimeout(30*time.Millisecond), WithMaxAttempts(1))

	// No caller deadline: the 30ms default applies and the slow response
	// exceeds it.
	if err := c.Get(t.Context(), "/", nil); err == nil {
		t.Error("expected the WithTimeout default to bound the request")
	}
	// Generous caller deadline: never undercut by the 30ms default.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := c.Get(ctx, "/", nil); err != nil {
		t.Errorf("caller deadline was undercut by the smaller default: %v", err)
	}
}

func TestIsConfigErrorFollowsTheSharedStatusRule(t *testing.T) {
	for code := range statusCodes() {
		want := code >= 400 && code < 500 && !httpclient.IsRetryableStatus(code)
		if got := IsConfigError(fmt.Errorf("wrapped: %w", &StatusError{Code: code})); got != want {
			t.Errorf("HTTP %d: IsConfigError = %v, want %v", code, got, want)
		}
	}
}

func TestIsConfigError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "401 fatal", err: &StatusError{Code: 401}, want: true},
		{name: "403 fatal", err: &StatusError{Code: 403}, want: true},
		{name: "404 fatal", err: &StatusError{Code: 404}, want: true},
		{name: "408 transient", err: &StatusError{Code: 408}, want: false},
		{name: "429 rate limited", err: &StatusError{Code: 429}, want: false},
		{name: "500 transient", err: &StatusError{Code: 500}, want: false},
		{name: "503 transient", err: &StatusError{Code: 503}, want: false},
		{name: "transport transient", err: errors.New("dial tcp: refused"), want: false},
		{name: "nil", err: nil, want: false},
		{name: "wrapped fatal", err: errors.Join(errors.New("ctx"), &StatusError{Code: 400}), want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsConfigError(tt.err); got != tt.want {
				t.Errorf("IsConfigError = %v, want %v", got, tt.want)
			}
		})
	}
}
