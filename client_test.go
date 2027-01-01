package plexapi

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/httpclient/v2"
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

// A proxy that restarts takes the connection and closes it before the TLS handshake ends.
func TestAHangUpInTheHandshakeIsAskedAgain(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	var asked atomic.Int32
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			asked.Add(1)
			_, _ = c.Read(make([]byte, 4096)) // closing over unread bytes would send a reset
			_ = c.Close()
		}
	}()
	c, err := New("https://"+l.Addr().String(), masked.NewSecret("test-token"), WithMaxAttempts(3), WithBaseDelay(time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Identity(t.Context())
	if n := asked.Load(); err == nil || n != 3 {
		t.Errorf("asked %d times, err %v, want 3 times and an error", n, err)
	}
}

// A client of the app's own ends a call by its Timeout, and the call is worth another try.
func TestAnOwnClientsTimeoutIsWorthAnotherTry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(srv.Close)
	own := &http.Client{Timeout: 20 * time.Millisecond}
	c, err := New(srv.URL, masked.NewSecret("test-token"), WithHTTPClient(own))
	if err != nil {
		t.Fatal(err)
	}
	tv, err := NewTV(masked.NewSecret("test-token"), WithTVBaseURL(srv.URL), WithTVHTTPClient(own))
	if err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func(context.Context) error{
		"Plex":    func(ctx context.Context) error { _, err := c.Identity(ctx); return err },
		"plex.tv": func(ctx context.Context) error { _, err := tv.SharedServers(ctx, "m"); return err },
	} {
		if err := call(t.Context()); !httpclient.IsTransient(err) || !httpclient.IsAttemptTimeout(err) {
			t.Errorf("%s: %v, want an attempt's timeout worth another try", name, err)
		}
		late, stop := context.WithTimeout(t.Context(), 5*time.Millisecond)
		if err := call(late); httpclient.IsTransient(err) {
			t.Errorf("%s: %v after the caller's own deadline, want a final error", name, err)
		}
		stop()
	}
}

func TestNewValidation(t *testing.T) {
	tests := []struct {
		name    string
		url     string
		wantErr httpclient.BaseURLReason
	}{
		{name: "ftp scheme", url: "ftp://plex:32400", wantErr: httpclient.BaseURLScheme},
		{name: "no host", url: "http://", wantErr: httpclient.BaseURLMalformed},
		{name: "a port alone", url: "http://:32400", wantErr: httpclient.BaseURLHost},
		{name: "garbage", url: "http://plex:32400\x7f", wantErr: httpclient.BaseURLMalformed},
		{name: "a login", url: "http://user:secret@plex:32400", wantErr: httpclient.BaseURLUserInfo},
		{name: "a token in the address", url: "http://plex:32400/?X-Plex-Token=secret", wantErr: httpclient.BaseURLQuery},
		{name: "a fragment on another page", url: "http://plex:32400/web/other.html#secret", wantErr: httpclient.BaseURLQuery},
		{name: "a token behind a host called web", url: "http://web/?X-Plex-Token=secret", wantErr: httpclient.BaseURLQuery},
		{name: "a login before Plex's own page", url: "http://user:secret@plex:32400/web/index.html#!/", wantErr: httpclient.BaseURLUserInfo},
		{name: "valid http", url: "http://plex:32400"},
		{name: "valid host called web", url: "http://web"},
		{name: "valid container name", url: "http://media_plex_1:32400"},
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
			if e, ok := errors.AsType[*httpclient.BaseURLError](err); !ok || e.Reason != tt.wantErr || !errors.Is(err, ErrConfig) || strings.Contains(err.Error(), "secret") {
				t.Errorf("New(%q) error = %v, want the reason %q, ErrConfig and no part of the address", tt.url, err, tt.wantErr)
			}
		})
	}
}

func TestATokenThatCannotWorkIsRefused(t *testing.T) {
	for _, token := range []string{"", " ", "secret\n", "sec ret", "secr\u00e9t"} {
		_, err := New("http://plex:32400", masked.NewSecret(token))
		_, tvErr := NewTV(masked.NewSecret(token))
		for _, err := range []error{err, tvErr} {
			if !errors.Is(err, ErrConfig) || strings.Contains(err.Error(), "sec") {
				t.Errorf("token %q: err = %v, want a refusal that does not hold it", token, err)
			}
		}
	}
	if _, err := New("http://plex:32400", masked.NewSecret("!~")); err != nil {
		t.Errorf("New = %v, want the first and the last printable character taken", err)
	}
}

// README.md names the first two. The other tests shorten these limits or never reach them.
func TestTheLimitsACallHasByDefault(t *testing.T) {
	_, base, err := newHTTPClient(&options{attempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	for name, limit := range map[string]struct{ got, want time.Duration }{
		"the response headers":       {base.ResponseHeaderTimeout, 15 * time.Second},
		"the next piece of the body": {bodyStallTimeout, 30 * time.Second},
		"a call to plex.tv":          {mustTV(t, masked.NewSecret("tok")).timeout, 30 * time.Second},
	} {
		if limit.got != limit.want {
			t.Errorf("%s: %v, want %v", name, limit.got, limit.want)
		}
	}
}

// Plex can be set to need no sign-in at home. A call without a token then counts as the
// owner's, so a user's missing token must not become one.
func TestAUsersMissingTokenSendsNothing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("sent %s %s without a token", r.Method, r.URL)
	}))
	defer srv.Close()
	err := newTestClient(t, srv).ForToken(masked.NewSecret("")).DisableSubtitles(t.Context(), 1)
	if !IsInputError(err) || errors.Is(err, ErrConfig) || KindOf(err) != KindUnknown {
		t.Errorf("err = %v, want an *InputError", err)
	}
}

// Go sends X-Plex-Token on to another server, so an app's own client follows none.
func TestACallersClientFollowsNoRedirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("the redirect was followed, with the token %q", r.Header.Get("X-Plex-Token"))
	}))
	defer other.Close()
	srv := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusFound))
	defer srv.Close()
	own := &http.Client{}
	c := newTestClient(t, srv, WithHTTPClient(own))
	_, err := c.Identity(t.Context())
	tv, tvErr := NewTV(masked.NewSecret("test-token"), WithTVHTTPClient(own), WithTVBaseURL(srv.URL))
	if tvErr != nil {
		t.Fatal(tvErr)
	}
	_, tvErr = tv.SharedServers(t.Context(), "m")
	for _, err := range []error{err, tvErr} {
		if KindOf(err) != KindRedirect || strings.Contains(err.Error(), other.URL) {
			t.Errorf("err = %v, want a refused redirect that does not say where to", err)
		}
	}
	if !strings.Contains(err.Error(), "check the address") || strings.Contains(tvErr.Error(), "check the address") {
		t.Errorf("err = %v, %v, want advice for the address a person can set, and none for plex.tv", err, tvErr)
	}
	if own.CheckRedirect != nil || own.Transport != nil {
		t.Error("the caller's client was changed")
	}
}

func TestTVBaseURLIsThisMachineAlone(t *testing.T) {
	for base, ok := range map[string]bool{
		"https://plex.tv": true, "https://PLEX.tv:443/": true, "http://127.0.0.1:8080": true, "http://localhost:8080/": true, "http://[::1]:8080": true,
		"http://plex.tv": false, "https://plex.example": false, "http://192.168.1.2": false, "plex.tv": false, "": false,
	} {
		if _, err := NewTV(masked.NewSecret("test-token"), WithTVBaseURL(base)); (err == nil) != ok || !ok && !errors.Is(err, ErrConfig) {
			t.Errorf("WithTVBaseURL(%q): err = %v, want accepted %v", base, err, ok)
		}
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

func TestGetWithoutAResultIgnoresTheBody(t *testing.T) {
	c, err := New(rawServer(t, answer200("application/json", "not json")), masked.NewSecret("test-token"), WithMaxAttempts(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), "/do-something", nil); err != nil {
		t.Errorf("Get with a nil result = %v, want the body ignored", err)
	}
}

// An answer of plex.tv is read up to its cap, that byte included. It is XML, and
// plexapi asks for that. The filling is comments, since one token has a cap of its own.
func TestSharedServersReadsAnAnswerOfExactlyTheCap(t *testing.T) {
	const head, tail, comment = "<MediaContainer>", "</MediaContainer>", "<!---->"
	fill := DefaultMaxBodyBytes - len(head) - len(tail)
	const block = 4096
	filled := func(n int) string { return "<!--" + strings.Repeat("a", n-len(comment)) + "-->" }
	body := head + strings.Repeat(filled(block), fill/block-1) + filled(block+fill%block) + tail
	if len(body) != DefaultMaxBodyBytes {
		t.Fatalf("Setup: %d bytes, want %d", len(body), DefaultMaxBodyBytes)
	}
	var accept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accept = r.Header.Get("Accept")
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	servers, err := mustTV(t, masked.NewSecret("tok"), WithTVBaseURL(srv.URL)).SharedServers(t.Context(), "m")
	if err != nil || len(servers) != 0 {
		t.Errorf("SharedServers() = %v, %v; want none and no error", servers, err)
	}
	if accept != "application/xml" {
		t.Errorf("Accept = %q, want application/xml", accept)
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

// writes are the calls that change something in Plex and read nothing back, with the
// arguments testdata/answers was recorded with.
var writes = map[string]func(context.Context, *Client) error{
	"SetAudioStream": func(ctx context.Context, c *Client) error {
		return c.SetAudioStream(ctx, StreamSelection{PartID: 1, StreamID: 3})
	},
	"SetSubtitleStream": func(ctx context.Context, c *Client) error {
		return c.SetSubtitleStream(ctx, StreamSelection{PartID: 1, StreamID: 5})
	},
	"DisableSubtitles": func(ctx context.Context, c *Client) error { return c.DisableSubtitles(ctx, 1) },
	"RefreshMetadata":  func(ctx context.Context, c *Client) error { return c.RefreshMetadata(ctx, "1") },
}

// TestWriteReadsPlexsOwnAnswer replays what a Plex server answered to each write that
// worked, and to one naming a stream the part does not hold.
func TestWriteReadsPlexsOwnAnswer(t *testing.T) {
	replay := func(answer string) *Client {
		recorded := loadAnswer(t, answer)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if got := r.Method + " " + r.RequestURI; got != recorded.Request {
				t.Errorf("%s was asked %q, want the recorded %q", answer, got, recorded.Request)
			}
			writeAnswer(w, recorded)
		}))
		t.Cleanup(srv.Close)
		return newTestClient(t, srv)
	}
	for call, answer := range map[string]string{
		"SetAudioStream": "answer-write-audio", "SetSubtitleStream": "answer-write-subtitle",
		"DisableSubtitles": "answer-write-subtitle-off", "RefreshMetadata": "answer-write-refresh",
	} {
		if err := writes[call](t.Context(), replay(answer)); err != nil {
			t.Errorf("%s answered as Plex does = %v, want no error", call, err)
		}
	}
	err := replay("answer-write-audio-unknown-stream").SetAudioStream(t.Context(), StreamSelection{PartID: 1, StreamID: 999999})
	if se, ok := errors.AsType[*StatusError](err); !ok || se.Code != http.StatusBadRequest {
		t.Errorf("SetAudioStream of a stream the part lacks = %v, want *StatusError 400", err)
	}
}

// TestWriteAnsweredByAnotherProgram checks that a write answered 200 with content Plex
// did not mark is no success, whatever the content is.
func TestWriteAnsweredByAnotherProgram(t *testing.T) {
	tests := []struct {
		name, body, contentType string
		marked, refused         bool
	}{
		{name: "sign-in page", body: "<html><title>s3cr3t</title></html>", contentType: "text/html", refused: true},
		{name: "page after a line break", body: "\n<!DOCTYPE html><title>s3cr3t</title>", contentType: "text/html", refused: true},
		{name: "JSON of a sign-in service", body: `{"login":"s3cr3t"}`, contentType: "application/json", refused: true},
		{name: "content without a type", body: "s3cr3t", refused: true},
		{name: "content Plex marked", body: "s3cr3t", contentType: "text/html", marked: true},
		{name: "Plex behind a proxy that drops its header", contentType: "text/html"},
	}
	for _, tt := range tests {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if tt.marked {
				w.Header().Set(plexProtocolHeader, "1.0")
			}
			w.Header()["Content-Type"] = nil
			if tt.contentType != "" {
				w.Header().Set("Content-Type", tt.contentType)
			}
			_, _ = w.Write([]byte(tt.body))
		}))
		t.Cleanup(srv.Close)
		for call, write := range writes {
			t.Run(tt.name+" to "+call, func(t *testing.T) {
				err := write(t.Context(), newTestClient(t, srv))
				if !tt.refused {
					if err != nil {
						t.Errorf("err = %v, want none", err)
					}
					return
				}
				ua, ok := errors.AsType[*UnknownAnswerError](err)
				if !ok || ua.Code != http.StatusOK || ua.IsTransient() {
					t.Fatalf("err = %v, want a permanent *UnknownAnswerError with code 200", err)
				}
				if msg := err.Error(); !strings.Contains(msg, "nothing says that Plex made the change") || strings.Contains(msg, "s3cr3t") {
					t.Errorf("err = %q, want it to say so and to hold none of the content", msg)
				}
			})
		}
	}
}

// TestWriteAnswerBreaksOff checks that a write is no success when the content its unmarked
// 200 promised never comes.
func TestWriteAnswerBreaksOff(t *testing.T) {
	for name, end := range map[string]func(*http.Request){
		"connection closed": func(*http.Request) { panic(http.ErrAbortHandler) },
		"nothing more sent": func(r *http.Request) { <-r.Context().Done() },
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusOK)
			_ = http.NewResponseController(w).Flush()
			end(r)
		}))
		t.Cleanup(srv.Close)
		for call, write := range writes {
			t.Run(name+" on "+call, func(t *testing.T) {
				t.Parallel()
				err := write(t.Context(), newTestClient(t, srv, WithTimeout(2*time.Second)))
				if err == nil || !strings.Contains(err.Error(), "reading body") || httpclient.IsTransient(err) != (call == "RefreshMetadata") {
					t.Errorf("err = %v, want the failed read, worth sending again for a refresh alone", err)
				}
			})
		}
	}
}

// Plex may have made a track change whose answer was lost, and sent again it could undo a
// newer one. A refresh can be asked for twice.
func TestWhichFailedWriteIsWorthAnotherTry(t *testing.T) {
	silent := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(silent.Close)
	broken := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	t.Cleanup(broken.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusGatewayTimeout) }))
	t.Cleanup(proxy.Close)
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	for name, srv := range map[string]*httptest.Server{
		"no answer before WithTimeout": silent,
		"a connection closed":          broken,
		"a proxy's 504":                proxy,
		"no connection":                gone,
	} {
		for call, write := range writes {
			t.Run(name+" on "+call, func(t *testing.T) {
				err := write(t.Context(), newTestClient(t, srv, WithTimeout(100*time.Millisecond)))
				if want := call == "RefreshMetadata"; err == nil || httpclient.IsTransient(err) != want {
					t.Errorf("err = %v, want one that is transient: %v", err, want)
				}
			})
		}
	}
}

// stalledBody is a transport whose answer sends the start of an envelope and then
// nothing until the request's context ends.
type stalledBody struct{ stalled func() }

func (s stalledBody) RoundTrip(r *http.Request) (*http.Response, error) {
	body := io.MultiReader(strings.NewReader(`{"MediaContainer":`), readerFunc(func([]byte) (int, error) {
		s.stalled()
		<-r.Context().Done()
		return 0, r.Context().Err()
	}))
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(body), Request: r}, nil
}

// Once the caller's time is over, no answer is worth another try, not even the 404 that
// otherwise is.
func TestNothingIsTransientOnceTheCallerIsGone(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		cancel()
		return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{plexProtocolHeader: {"1.0"}}, Body: http.NoBody, Request: r}, nil
	})
	c, err := New("https://plex.example", masked.NewSecret("t"), WithHTTPClient(&http.Client{Transport: rt}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Metadata(ctx, "7"); !IsUnknownAnswer(err) || httpclient.IsTransient(err) {
		t.Errorf("err = %v, want an unknown answer that is not transient", err)
	}
}

// A failure of another cause that comes back after WithTimeout's ceiling is no timeout.
func TestALateFailureIsNoTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, x509.UnknownAuthorityError{}
		})
		c, err := New("https://plex.example", masked.NewSecret("t"), WithHTTPClient(&http.Client{Transport: rt}), WithTimeout(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Get(t.Context(), "/x", new(any)); err == nil || httpclient.IsTransient(err) {
			t.Errorf("err = %v, want the certificate failure, not transient", err)
		}
	})
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// A read whose body stops coming is worth another try when WithTimeout ended it, and
// final when the caller did.
func TestAReadStalledInItsBody(t *testing.T) {
	for name, tc := range map[string]struct {
		caller    time.Duration // the caller's deadline, 0 for none
		cancel    bool
		transient bool
	}{
		"WithTimeout":           {transient: true},
		"the caller's deadline": {caller: time.Second},
		"the caller's cancel":   {cancel: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tc.caller > 0 {
					ctx, cancel = context.WithTimeout(ctx, tc.caller)
					defer cancel()
				}
				rt := stalledBody{stalled: func() {
					if tc.cancel {
						cancel()
					}
				}}
				c, err := New("https://plex.example", masked.NewSecret("t"), WithHTTPClient(&http.Client{Transport: rt}), WithTimeout(time.Minute))
				if err != nil {
					t.Fatal(err)
				}
				err = c.Get(ctx, "/x", new(any))
				if err == nil || !strings.Contains(err.Error(), "reading body") || httpclient.IsTransient(err) != tc.transient {
					t.Errorf("err = %v, want a failed read that is transient: %v", err, tc.transient)
				}
			})
		})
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

func TestACallWithoutADeadlineEndsAfterTwoMinutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		silent := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		c, err := New("https://plex.example", masked.NewSecret("t"), WithHTTPClient(&http.Client{Transport: silent}))
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		_, err = c.Identity(t.Context())
		if took := time.Since(start); err == nil || took != 2*time.Minute {
			t.Errorf("Identity = %v after %v, want an error after 2 min", err, took)
		}
	})
}

// An option of 0 keeps the default.
func TestALimitOf0KeepsTheDefault(t *testing.T) {
	srv := answerServer(t, "answer-identity")
	c := newTestClient(t, srv, WithMaxBodyBytes(0), WithMaxListBodyBytes(0), WithMaxListRows(0))
	if _, err := c.Identity(t.Context()); err != nil {
		t.Errorf("Identity = %v, want the answer", err)
	}
	if c.maxListBody != DefaultMaxListBodyBytes || c.maxListRows != DefaultMaxListRows {
		t.Errorf("caps = %d bytes, %d rows, want the defaults", c.maxListBody, c.maxListRows)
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
	} else if !httpclient.IsTransient(err) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want a deadline worth another try: the caller set none", err)
	}
	// The caller's own deadline: final.
	short, stop := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer stop()
	if err := c.Get(short, "/", nil); err == nil || httpclient.IsTransient(err) {
		t.Errorf("err = %v, want the caller's own deadline to be final", err)
	}
	// Generous caller deadline: never undercut by the 30ms default.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := c.Get(ctx, "/", nil); err != nil {
		t.Errorf("caller deadline was undercut by the smaller default: %v", err)
	}
}

func TestIsConfigError(t *testing.T) {
	for _, code := range statusCodes() {
		want := code >= 400 && code < 500 && !httpclient.IsRetryableStatus(code)
		if got := IsConfigError(fmt.Errorf("wrapped: %w", &StatusError{Code: code})); got != want {
			t.Errorf("HTTP %d: IsConfigError = %v, want %v", code, got, want)
		}
	}
	for name, err := range map[string]error{
		"nil":                  nil,
		"a nil *StatusError":   (*StatusError)(nil),
		"a transport failure":  errors.New("dial tcp: refused"),
		"a wrapped nil status": fmt.Errorf("wrapped: %w", (*StatusError)(nil)),
	} {
		if IsConfigError(err) {
			t.Errorf("%s: IsConfigError = true", name)
		}
	}
	if !IsConfigError(errors.Join(errors.New("ctx"), &StatusError{Code: 400})) {
		t.Error("IsConfigError = false for a joined 400")
	}
}

// A slice of options built by conditional appends can hold a nil.
func TestANilOptionIsSkipped(t *testing.T) {
	if _, err := New("https://plex.example", masked.NewSecret("t"), nil, WithTimeout(time.Second), nil); err != nil {
		t.Errorf("New = %v", err)
	}
	if _, err := NewTV(masked.NewSecret("t"), nil); err != nil {
		t.Errorf("NewTV = %v", err)
	}
}

// An app that sets its default logger after it built the client still gets the warning
// there. No t.Parallel: it swaps the process's default.
func TestTheDefaultLoggerIsAskedForWhenLogging(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(make([]byte, 64)) }))
	defer srv.Close()
	c := newTestClient(t, srv, WithMaxBodyBytes(8))
	saved := slog.Default()
	t.Cleanup(func() { slog.SetDefault(saved) })
	var log strings.Builder
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	if err := c.Get(t.Context(), "/x", new(any)); err == nil {
		t.Fatal("an answer over the cap was taken")
	}
	if !strings.Contains(log.String(), "plexapi.response.too_large") {
		t.Errorf("the default logger set after New got %q", log.String())
	}
}

// An answer that stops halfway ends long before the caller's deadline, which would be
// final, and is worth another try.
func TestAnAnswerThatStopsHalfway(t *testing.T) {
	saved := bodyStallTimeout
	bodyStallTimeout = 50 * time.Millisecond
	t.Cleanup(func() { bodyStallTimeout = saved })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"MediaContainer":`))
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, err := newTestClient(t, srv).Identity(ctx)
	if !httpclient.IsTransient(err) || httpclient.CauseOf(err) != httpclient.CauseTimeout {
		t.Errorf("err = %v, want a timeout worth another try", err)
	}
}
