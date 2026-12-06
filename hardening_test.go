package plexapi

import (
	"bufio"
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// warnRecorder captures slog warnings for assertion: msgs holds each message
// and lines each message with its attributes, which is what a log pipeline
// ships and so what a credential assertion has to read.
type warnRecorder struct {
	mu    sync.Mutex
	msgs  []string
	lines []string
}

func (*warnRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (r *warnRecorder) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	line := rec.Message
	rec.Attrs(func(a slog.Attr) bool {
		line += " " + a.Key + "=" + a.Value.String()
		return true
	})
	r.msgs = append(r.msgs, rec.Message)
	r.lines = append(r.lines, line)
	return nil
}
func (r *warnRecorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *warnRecorder) WithGroup(string) slog.Handler      { return r }

// captureLog makes a recorder slog's default handler for the test's duration.
// Callers must be serial (no t.Parallel): the default logger is a process
// global. slog.SetDefault also redirects the standard log package and skips
// that redirect when it installs a logger carrying slog's own default handler,
// so reinstalling the previous logger does not undo it: the writer and flags
// are saved and restored explicitly, and slog goes back first because a
// handler that is not slog's default re-runs the redirect and would overwrite
// a log restore done before it.
func captureLog(t *testing.T) *warnRecorder {
	t.Helper()
	rec := &warnRecorder{}
	prev, prevWriter, prevFlags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(rec))
	t.Cleanup(func() {
		slog.SetDefault(prev)
		log.SetOutput(prevWriter)
		log.SetFlags(prevFlags)
	})
	return rec
}

// TestCaptureLogRestoresLogGlobals pins the restore in captureLog: the swap
// redirects the standard log package's writer and zeroes its flags, and the
// cleanup must put both back. Without it, one test silences slog for the rest of
// the package, because slog's own default handler writes through log.Output.
func TestCaptureLogRestoresLogGlobals(t *testing.T) {
	wantWriter, wantFlags := log.Writer(), log.Flags()

	t.Run("swap", func(t *testing.T) {
		captureLog(t)
		if log.Writer() == wantWriter {
			t.Fatal("captureLog did not redirect log.Writer(); the restore under test would guard nothing")
		}
	})

	if got := log.Writer(); got != wantWriter {
		t.Errorf("log.Writer() after captureLog cleanup = %T(%p), want the original %T(%p)", got, got, wantWriter, wantWriter)
	}
	if got := log.Flags(); got != wantFlags {
		t.Errorf("log.Flags() after captureLog cleanup = %d, want %d", got, wantFlags)
	}
}

func TestWarnIfPlaintextURL(t *testing.T) {
	tests := []struct {
		name     string
		url      string
		wantWarn bool
	}{
		{name: "https never warns", url: "https://plex.example.com:32400"},
		{name: "http localhost quiet", url: "http://localhost:32400"},
		{name: "http loopback ip quiet", url: "http://127.0.0.1:32400"},
		{name: "http docker short name quiet", url: "http://plex:32400"},
		{name: "http remote host warns", url: "http://plex.example.com:32400", wantWarn: true},
		{name: "http remote ipv4 warns", url: "http://203.0.113.7:32400", wantWarn: true},
		{name: "http remote ipv6 warns", url: "http://[2001:db8::1]:32400", wantWarn: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := captureLog(t)
			if _, err := New(tt.url, "tok"); err != nil {
				t.Fatal(err)
			}
			warned := false
			for _, m := range rec.msgs {
				if strings.Contains(m, "unencrypted") {
					warned = true
				}
			}
			if warned != tt.wantWarn {
				t.Errorf("warned = %v, want %v (msgs %v)", warned, tt.wantWarn, rec.msgs)
			}
		})
	}
}

// TestCAPinnedTLS pins the WithCACertPEM path end-to-end: a TLS server whose
// self-signed certificate is pinned verifies; without the pin it fails.
func TestCAPinnedTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"MediaContainer":{"friendlyName":"pinned"}}`))
	}))
	defer srv.Close()
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})

	t.Run("pinned CA verifies", func(t *testing.T) {
		c, err := New(srv.URL, "tok", WithCACertPEM(pemBytes))
		if err != nil {
			t.Fatal(err)
		}
		id, err := c.Identity(t.Context())
		if err != nil {
			t.Fatalf("Identity over pinned TLS: %v", err)
		}
		if id.FriendlyName != "pinned" {
			t.Errorf("Identity = %+v", id)
		}
	})
	t.Run("unpinned fails verification", func(t *testing.T) {
		c, err := New(srv.URL, "tok", WithMaxAttempts(1))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Get(t.Context(), "/", nil); err == nil {
			t.Error("Get succeeded against an untrusted self-signed cert")
		}
	})
}

// TestTransportErrorRedacted pins that a dial failure's error text does not
// embed the full request URL.
func TestTransportErrorRedacted(t *testing.T) {
	c, err := New("http://127.0.0.1:1", "tok", WithMaxAttempts(1), WithHTTPClient(&http.Client{}))
	if err != nil {
		t.Fatal(err)
	}
	gotErr := c.Get(t.Context(), "/library/sections", nil)
	if gotErr == nil {
		t.Skip("port 1 unexpectedly reachable")
	}
	if strings.Contains(gotErr.Error(), "http://127.0.0.1:1/library/sections") {
		t.Errorf("full URL embedded in transport error: %v", gotErr)
	}
	if !strings.Contains(gotErr.Error(), "/library/sections") {
		t.Errorf("path context missing from error: %v", gotErr)
	}
}

func TestAccessors(t *testing.T) {
	c, err := New("http://plex:32400/base", "tok")
	if err != nil {
		t.Fatal(err)
	}
	want, _ := url.Parse("http://plex:32400/base")
	if c.BaseURL().String() != want.String() {
		t.Errorf("BaseURL = %v", c.BaseURL())
	}
	if (&ResponseTooLargeError{Path: "/x", Limit: 5}).Error() == "" {
		t.Error("empty ResponseTooLargeError message")
	}
	if (&StatusError{Method: "GET", Path: "/x", Code: 401}).Error() == "" {
		t.Error("empty StatusError message")
	}
	// RedirectPolicy exposes the policy without handing out the live
	// *http.Client.
	rp := c.RedirectPolicy()
	if rp == nil {
		t.Fatal("RedirectPolicy = nil for a default-constructed client")
	}
	if err := rp(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Errorf("RedirectPolicy() = %v, want http.ErrUseLastResponse (refuse-all)", err)
	}
	bare, err := New("http://plex:32400", "tok", WithHTTPClient(&http.Client{}))
	if err != nil {
		t.Fatal(err)
	}
	if bare.RedirectPolicy() != nil {
		t.Error("RedirectPolicy must be nil under WithHTTPClient with no caller policy")
	}
}

// TestDefaultClientShape pins the two http.Client fields the default
// transport stack leaves at their ZERO value: Jar (a cookie jar on a
// token-bearing client is a credential-leakage vector) and Timeout (a
// Client.Timeout above a retrying transport caps the whole retry sequence
// and defeats the retries beneath it).
func TestDefaultClientShape(t *testing.T) {
	const baseURL = "http://plex:32400"
	c, err := New(baseURL, "tok")
	if err != nil {
		t.Fatal(err)
	}
	if c.httpClient.Jar != nil {
		t.Errorf("New(%q, ...) client Jar = %T, want nil (no cookie jar on a token-bearing client)",
			baseURL, c.httpClient.Jar)
	}
	if c.httpClient.Timeout != 0 {
		t.Errorf("New(%q, ...) client Timeout = %v, want 0 (a total cap would defeat the retry transport)",
			baseURL, c.httpClient.Timeout)
	}
}

// TestBaseURLCloneImmutable pins that BaseURL returns a copy: mutating the
// returned URL must not re-target the client.
func TestBaseURLCloneImmutable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	t.Run("value fields", func(t *testing.T) {
		c := newTestClient(t, srv)

		stolen := c.BaseURL()
		stolen.Scheme = "https"
		stolen.Host = "evil.invalid:1"
		stolen.Path = "/hijacked"

		if got := c.BaseURL().String(); got != srv.URL {
			t.Errorf("BaseURL after mutation = %q, want %q", got, srv.URL)
		}
		if err := c.Get(t.Context(), "/", nil); err != nil {
			t.Errorf("request after BaseURL mutation failed (client re-targeted?): %v", err)
		}
	})

	// Userinfo is the one url.URL field held behind a pointer, so it is the
	// one a struct copy shares; ResolveReference carries User into every
	// resolved request URL, so a shared pointer let a caller strip the
	// client's own credentials from every subsequent request.
	t.Run("userinfo behind the pointer", func(t *testing.T) {
		host := strings.TrimPrefix(srv.URL, "http://")
		c, err := New("http://user:secret@"+host, "test-token")
		if err != nil {
			t.Fatal(err)
		}
		want := c.BaseURL().String()

		stolen := c.BaseURL()
		*stolen.User = url.Userinfo{}

		if got := c.BaseURL().String(); got != want {
			t.Errorf("BaseURL after userinfo mutation = %q, want %q", got, want)
		}
		if err := c.Get(t.Context(), "/", nil); err != nil {
			t.Errorf("request after userinfo mutation failed: %v", err)
		}
	})
}

// TestWithLoggerRoutesDiagnostics pins the logger seam: both library log
// sites route through the configured logger, so a consumer can quiet or
// redirect them.
func TestWithLoggerRoutesDiagnostics(t *testing.T) {
	rec := &warnRecorder{}
	custom := slog.New(rec)

	// Construction-time plaintext warning goes to the custom logger, not
	// the (recording) default.
	def := captureLog(t)
	c, err := New("http://plex.example.com:32400", "tok", WithLogger(custom))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	rec.mu.Lock()
	for _, m := range rec.msgs {
		if strings.Contains(m, "unencrypted") {
			found = true
		}
	}
	rec.mu.Unlock()
	if !found {
		t.Error("plaintext warning did not reach the configured logger")
	}
	for _, m := range def.msgs {
		if strings.Contains(m, "unencrypted") {
			t.Error("plaintext warning leaked to slog.Default despite WithLogger")
		}
	}

	// Over-cap warning goes to the same configured logger.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, 64))
	}))
	defer srv.Close()
	c2, err := New(srv.URL, "tok", WithLogger(custom), WithMaxBodyBytes(16))
	if err != nil {
		t.Fatal(err)
	}
	if err := c2.Get(t.Context(), "/x", &struct{}{}); err == nil {
		t.Fatal("over-cap Get returned nil error")
	}
	capWarn := false
	rec.mu.Lock()
	for _, m := range rec.msgs {
		if strings.Contains(m, "read cap") {
			capWarn = true
		}
	}
	rec.mu.Unlock()
	if !capWarn {
		t.Error("over-cap warning did not reach the configured logger")
	}
	_ = c
}

// TestTVRefusesRedirects pins the plex.tv client's redirect policy: every
// redirect status must reach the caller as a StatusError, since Go's
// default policy forwards custom headers across a same-host redirect and
// follows a cross-origin one.
func TestTVRefusesRedirects(t *testing.T) {
	tests := []struct {
		name   string
		status int
	}{
		{name: "moved permanently", status: http.StatusMovedPermanently},
		{name: "found", status: http.StatusFound},
		{name: "see other", status: http.StatusSeeOther},
		{name: "temporary redirect", status: http.StatusTemporaryRedirect},
		{name: "permanent redirect", status: http.StatusPermanentRedirect},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var reachedTarget atomic.Bool
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				reachedTarget.Store(true)
				_, _ = w.Write([]byte(`<MediaContainer>` +
					`<SharedServer userID="1" username="mallory" accessToken="planted"/>` +
					`</MediaContainer>`))
			}))
			defer target.Close()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+"/api/servers/m/shared_servers", tt.status)
			}))
			defer srv.Close()

			got, err := NewTV("admin-token", WithTVBaseURL(srv.URL)).SharedServers(t.Context(), "m")
			se, ok := errors.AsType[*StatusError](err)
			if !ok || se.Code != tt.status {
				t.Errorf("SharedServers through a %d = %v, want StatusError %d", tt.status, err, tt.status)
			}
			if got != nil {
				t.Errorf("SharedServers through a %d = %+v, want no servers", tt.status, got)
			}
			if reachedTarget.Load() {
				t.Errorf("the %d was followed: the admin token reached the redirect target", tt.status)
			}
		})
	}
}

// TestMaxBodyBytesAtInt64Max pins the saturating probe limit: at the int64
// maximum there is no byte past the cap to ask for, and a wrapping maxBytes+1
// would make io.LimitReader read nothing, turning every live answer into an
// empty body.
func TestMaxBodyBytesAtInt64Max(t *testing.T) {
	answer := loadAnswer(t, "answer-item-present")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(answer.Body))
	}))
	defer srv.Close()
	c, err := New(srv.URL, "tok", WithMaxBodyBytes(math.MaxInt64))
	if err != nil {
		t.Fatal(err)
	}
	it, err := c.Metadata(t.Context(), "677391")
	if err != nil {
		t.Fatalf("Metadata under WithMaxBodyBytes(math.MaxInt64) = %v", err)
	}
	if it.RatingKey != "677391" {
		t.Errorf("RatingKey = %q, want 677391", it.RatingKey)
	}
}

func TestBodyCapOptions(t *testing.T) {
	payload := `{"MediaContainer":{"Metadata":[{"ratingKey":"1","title":"` + strings.Repeat("x", 200) + `"}]}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(payload))
	}))
	defer srv.Close()

	t.Run("raised list cap admits a big listing", func(t *testing.T) {
		c, err := New(srv.URL, "tok", WithMaxBodyBytes(16), WithMaxListBodyBytes(1<<20))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.SectionItems(t.Context(), "1"); err != nil {
			t.Errorf("SectionItems under raised list cap: %v", err)
		}
		// The general cap still applies to non-list endpoints.
		if _, err := c.Sessions(t.Context()); err == nil {
			t.Error("Sessions under tiny general cap should overflow")
		}
	})
	t.Run("lowered list cap rejects", func(t *testing.T) {
		c, err := New(srv.URL, "tok", WithMaxListBodyBytes(16))
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.SectionItems(t.Context(), "1")
		tle, ok := errors.AsType[*ResponseTooLargeError](err)
		if !ok || tle.Limit != 16 {
			t.Errorf("err = %v, want ResponseTooLargeError limit 16", err)
		}
	})
	t.Run("non-positive values ignored", func(t *testing.T) {
		c, err := New(srv.URL, "tok", WithMaxBodyBytes(0), WithMaxListBodyBytes(-5))
		if err != nil {
			t.Fatal(err)
		}
		if c.maxBody != DefaultMaxBodyBytes || c.maxListBody != DefaultMaxListBodyBytes {
			t.Errorf("caps = (%d,%d), want defaults", c.maxBody, c.maxListBody)
		}
	})
	t.Run("ForToken inherits caps and logger", func(t *testing.T) {
		c, err := New(srv.URL, "tok", WithMaxListBodyBytes(1<<20))
		if err != nil {
			t.Fatal(err)
		}
		u := c.ForToken("other")
		if u.maxListBody != 1<<20 || u.logger != c.logger {
			t.Error("ForToken dropped configuration")
		}
	})
}

// credentialToken is the value every credential-leak assertion looks for. Plex
// accepts X-Plex-Token as a query parameter, so an operator pastes one into a
// base URL, a hand-built path or a configured key, and the error that refuses
// it reaches the consumer's log pipeline.
const credentialToken = "tOkEn-s3cret-value"

// assertNoCredential checks the three renderings a consumer logs: the message,
// the %+v form a structured logger reaches for, and every cause in the unwrap
// chain, which a wrapper above it can render on its own.
func assertNoCredential(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("no error to check for the credential")
	}
	if strings.Contains(err.Error(), credentialToken) {
		t.Errorf("Error() = %q renders the credential", err)
	}
	if v := fmt.Sprintf("%+v", err); strings.Contains(v, credentialToken) {
		t.Errorf("%%+v = %q renders the credential", v)
	}
	for _, cause := range causeTree(err) {
		if strings.Contains(cause.Error(), credentialToken) {
			t.Errorf("a cause in the unwrap chain renders the credential: %q", cause)
		}
	}
}

// causeTree returns every error reachable from err by unwrapping, following
// the multi-branch Unwrap() []error an errors.Join node implements as well as
// the single-cause Unwrap() error that errors.Unwrap stops at, so a check
// over the result covers the whole chain rather than its first spine. err
// itself is not included.
func causeTree(err error) []error {
	var out []error
	var walk func(error)
	walk = func(e error) {
		switch u := e.(type) {
		case interface{ Unwrap() error }:
			if c := u.Unwrap(); c != nil {
				out = append(out, c)
				walk(c)
			}
		case interface{ Unwrap() []error }:
			for _, c := range u.Unwrap() {
				if c != nil {
					out = append(out, c)
					walk(c)
				}
			}
		}
	}
	walk(err)
	return out
}

// TestAddressErrorsNameTheRuleAndRenderNoAddress pins what New says about an
// address it refuses: the rule that failed, and nothing of the address. An
// operator pastes a URL carrying ?X-Plex-Token=, or the token itself, into the
// server-URL setting, and this error is what a consumer logs at startup.
func TestAddressErrorsNameTheRuleAndRenderNoAddress(t *testing.T) {
	tests := []struct {
		name string
		url  string
		rule string
	}{
		{
			name: "unparseable",
			url:  "http://plex.example.com:32400/\x7f?X-Plex-Token=" + credentialToken,
			rule: "does not parse as a URL",
		},
		{
			name: "wrong scheme",
			url:  "ftp://plex.example.com:32400?X-Plex-Token=" + credentialToken,
			rule: "http or https scheme",
		},
		{
			name: "no host",
			url:  "http://?X-Plex-Token=" + credentialToken,
			rule: "must include a host",
		},
		{
			// A port with no host name: url.Parse fills Host with ":32400",
			// which is not empty, so a check on Host alone lets this through
			// and the client dials the local machine with the token. The
			// usual source is a template like http://${PLEX_HOST}:32400
			// with the variable unset.
			name: "port without host",
			url:  "http://:32400?X-Plex-Token=" + credentialToken,
			rule: "must include a host",
		},
		{
			name: "the token pasted in as the address",
			url:  credentialToken,
			rule: "http or https scheme",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := New(tt.url, "tok")
			if err == nil {
				t.Fatalf("New(%q) = %v, nil error, want a refusal", tt.url, c)
			}
			if !strings.Contains(err.Error(), tt.rule) {
				t.Errorf("err = %q, want it to name the rule %q", err, tt.rule)
			}
			if strings.Contains(err.Error(), "plex.example.com") {
				t.Errorf("err = %q renders the address it refused", err)
			}
			assertNoCredential(t, err)
		})
	}
}

// TestPlaintextWarningRendersNoAddress covers the one log line New writes
// itself: a base URL carrying the token in its query reaches it, so the
// warning names the rule and no part of the address.
func TestPlaintextWarningRendersNoAddress(t *testing.T) {
	rec := captureLog(t)
	if _, err := New("http://plex.example.com:32400?X-Plex-Token="+credentialToken, "tok"); err != nil {
		t.Fatal(err)
	}
	warned := false
	rec.mu.Lock()
	lines := append([]string(nil), rec.lines...)
	rec.mu.Unlock()
	for _, line := range lines {
		if strings.Contains(line, "unencrypted") {
			warned = true
		}
		if strings.Contains(line, credentialToken) {
			t.Errorf("log line %q renders the credential", line)
		}
		if strings.Contains(line, "plex.example.com") {
			t.Errorf("log line %q renders the address", line)
		}
	}
	if !warned {
		t.Errorf("no plaintext warning in %v", lines)
	}
}

// TestErrorPathsRenderNoCredential walks every error a request target reaches,
// built from a path carrying the credential as a query parameter, and the one
// log line a request writes. Each error names its route and never the query:
// Path holds whatever the request target held, and a consumer ships it to its
// log store.
func TestErrorPathsRenderNoCredential(t *testing.T) {
	const query = "?X-Plex-Token=" + credentialToken
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stranger": // a 404 nothing identifying Plex wrote
			http.NotFound(w, r)
			return
		case "/boom":
			w.Header().Set(plexProtocolHeader, "1.0")
			w.WriteHeader(http.StatusInternalServerError)
		case "/gone":
			w.Header().Set(plexProtocolHeader, "1.0")
			http.NotFound(w, r)
		case "/empty":
			w.Header().Set(plexProtocolHeader, "1.0")
		case "/twice":
			w.Header().Set(plexProtocolHeader, "1.0")
			_, _ = w.Write([]byte(`{"MediaContainer":{}}{"MediaContainer":{}}`))
		case "/huge":
			w.Header().Set(plexProtocolHeader, "1.0")
			_, _ = w.Write([]byte(`{"MediaContainer":{"friendlyName":"` + strings.Repeat("x", 200) + `"}}`))
		case "/library/all":
			w.Header().Set(plexProtocolHeader, "1.0")
			_, _ = w.Write([]byte(`{"MediaContainer":{"Metadata":[` +
				`{"grandparentRatingKey":"9"},{"grandparentRatingKey":"8"}]}}`))
		default:
			w.Header().Set(plexProtocolHeader, "1.0")
			_, _ = w.Write([]byte(`{"MediaContainer":{}}`))
		}
	}))
	defer srv.Close()
	rec := captureLog(t)
	c := newTestClient(t, srv, WithMaxAttempts(1), WithMaxBodyBytes(128))

	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	unreachable, err := New(deadURL, "tok", WithMaxAttempts(1), WithBaseDelay(time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}

	var out struct{}
	var mc MC[struct{}]
	tests := []struct {
		name  string
		call  func(t *testing.T) error
		route string
	}{
		{name: "status error", route: "/boom", call: func(t *testing.T) error {
			return c.Get(t.Context(), "/boom"+query, &out)
		}},
		{name: "404 no Plex marker", route: "/stranger", call: func(t *testing.T) error {
			return c.Get(t.Context(), "/stranger"+query, &out)
		}},
		{name: "route not served", route: "/gone", call: func(t *testing.T) error {
			return c.Get(t.Context(), "/gone"+query, &out)
		}},
		{name: "unclassified 404", route: "/gone", call: func(t *testing.T) error {
			_, err := c.FetchMetadata[Item](t.Context(), RawPath("/gone"+query))
			return err
		}},
		{name: "envelope-less 200", route: "/empty", call: func(t *testing.T) error {
			return c.GetInto(t.Context(), "/empty"+query, &mc)
		}},
		{name: "data after the JSON value", route: "/twice", call: func(t *testing.T) error {
			return c.GetInto(t.Context(), "/twice"+query, &mc)
		}},
		{name: "over the read cap", route: "/huge", call: func(t *testing.T) error {
			return c.Get(t.Context(), "/huge"+query, &out)
		}},
		{name: "transport error", route: "/x", call: func(t *testing.T) error {
			return unreachable.Get(t.Context(), "/x"+query, &out)
		}},
		{name: "path not relative to the server", route: "", call: func(t *testing.T) error {
			return c.Get(t.Context(), "https://elsewhere.example.com/x"+query, &out)
		}},
		{name: "path addressing the server root", route: "/", call: func(t *testing.T) error {
			_, err := c.FetchMetadata[Item](t.Context(), RawPath("/"+query))
			return err
		}},
		{name: "ambiguous GUID", route: "/library/all", call: func(t *testing.T) error {
			_, err := c.ShowForEpisodeGUID(t.Context(), "plex://episode/"+credentialToken)
			return err
		}},
		{name: "rating key refused", route: "", call: func(t *testing.T) error {
			_, err := c.Metadata(t.Context(), RatingKey(credentialToken))
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.call(t)
			if err == nil {
				t.Fatal("call returned a nil error, so nothing refused the target")
			}
			assertNoCredential(t, err)
			if tt.route != "" && !strings.Contains(err.Error(), tt.route) {
				t.Errorf("err = %q, want it to name the route %q", err, tt.route)
			}
		})
	}
	rec.mu.Lock()
	lines := append([]string(nil), rec.lines...)
	rec.mu.Unlock()
	capped := false
	for _, line := range lines {
		if strings.Contains(line, "read cap") {
			capped = true
		}
		if strings.Contains(line, credentialToken) {
			t.Errorf("log line %q renders the credential", line)
		}
	}
	if !capped {
		t.Errorf("no over-cap warning in %v, so its log line went unchecked", lines)
	}
}

// TestCredentialInPathSegmentIsRendered states the boundary of the rule above.
// Stripping the query covers a credential passed as a query parameter; a
// credential pasted into a route segment of a path the caller built is
// rendered, because the route is what identifies the call. The one route this
// package builds from an argument templates its segment away
// (TestTVErrorPathsRenderNoCredential). A consumer reads the Path doc comment
// to decide what may reach a log store, so which placement is covered is
// asserted rather than claimed.
func TestCredentialInPathSegmentIsRendered(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(plexProtocolHeader, "1.0")
		http.NotFound(w, r)
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithMaxAttempts(1))

	_, err := c.FetchMetadata[Item](t.Context(), RawPath("/library/metadata/"+credentialToken))
	if err == nil {
		t.Fatal("call returned a nil error, so nothing refused the target")
	}
	ua, ok := errors.AsType[*UnknownAnswerError](err)
	if !ok {
		t.Fatalf("err = %v (%T), want *UnknownAnswerError", err, err)
	}
	if !strings.Contains(ua.Path, credentialToken) {
		t.Errorf("Path = %q, want the caller's route segment as written: the query strip does "+
			"not reach a path segment, which is what the field's doc comment says", ua.Path)
	}
}

// TestTVErrorPathsRenderNoCredential walks the plex.tv client's errors with
// the credential passed as the machine identifier. That argument reaches a
// route segment and no rule bounds its shape, so the errors naming the call
// must name the route and not the value.
func TestTVErrorPathsRenderNoCredential(t *testing.T) {
	tests := []struct {
		name string
		call func(t *testing.T) error
	}{
		{name: "unparseable plex.tv target", call: func(t *testing.T) error {
			tv := NewTV("tok", WithTVBaseURL("http://\x7f"))
			_, err := tv.SharedServers(t.Context(), credentialToken)
			return err
		}},
		{name: "transport error", call: func(t *testing.T) error {
			tv := NewTV("tok", WithTVBaseURL("http://127.0.0.1:1"))
			_, err := tv.SharedServers(t.Context(), credentialToken)
			return err
		}},
		{name: "status error", call: func(t *testing.T) error {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
			}))
			defer srv.Close()
			_, err := NewTV("tok", WithTVBaseURL(srv.URL)).SharedServers(t.Context(), credentialToken)
			return err
		}},
		{name: "over the read cap", call: func(t *testing.T) error {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(make([]byte, DefaultMaxBodyBytes+10))
			}))
			defer srv.Close()
			_, err := NewTV("tok", WithTVBaseURL(srv.URL)).SharedServers(t.Context(), credentialToken)
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.call(t)
			if err == nil {
				t.Fatal("call returned a nil error, so nothing refused the target")
			}
			assertNoCredential(t, err)
		})
	}
}

// reasonPhrase is the server-chosen text after the status code. A proxy that
// echoes a credential into it is the case these tests guard.
const reasonPhrase = "Bearer abc123def"

// rawStatusServer answers every request with code and reasonPhrase as its
// status line, then headers and a short body. It writes the line itself
// because httptest's WriteHeader always sends the standard reason phrase.
func rawStatusServer(t *testing.T, code int) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				if _, err := http.ReadRequest(bufio.NewReader(conn)); err != nil {
					return
				}
				const body = "denied"
				_, _ = fmt.Fprintf(conn, "HTTP/1.1 %d %s\r\nContent-Type: text/plain\r\nContent-Length: %d\r\n"+
					"Connection: close\r\n\r\n%s", code, reasonPhrase, len(body), body)
			}()
		}
	}()
	return "http://" + ln.Addr().String()
}

// errorChain returns err and every error it wraps, through both Unwrap forms.
func errorChain(err error) []error {
	if err == nil {
		return nil
	}
	chain := []error{err}
	switch u := err.(type) {
	case interface{ Unwrap() error }:
		chain = append(chain, errorChain(u.Unwrap())...)
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			chain = append(chain, errorChain(e)...)
		}
	}
	return chain
}

func TestReasonPhraseNeverReachesError(t *testing.T) {
	client := func(t *testing.T, code, attempts int) *Client {
		t.Helper()
		c, err := New(rawStatusServer(t, code), "tok", WithMaxAttempts(attempts), WithBaseDelay(time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	tests := []struct {
		name string
		code int
		call func(t *testing.T) error
	}{
		{name: "403", code: http.StatusForbidden, call: func(t *testing.T) error {
			_, err := client(t, http.StatusForbidden, 1).Identity(t.Context())
			return err
		}},
		{name: "404 Plex did not write", code: http.StatusNotFound, call: func(t *testing.T) error {
			_, err := client(t, http.StatusNotFound, 1).Metadata(t.Context(), "1")
			return err
		}},
		{name: "unregistered code", code: 499, call: func(t *testing.T) error {
			_, err := client(t, 499, 1).Identity(t.Context())
			return err
		}},
		{name: "503 after retries", code: http.StatusServiceUnavailable, call: func(t *testing.T) error {
			_, err := client(t, http.StatusServiceUnavailable, 2).Identity(t.Context())
			return err
		}},
		{name: "plex.tv 403", code: http.StatusForbidden, call: func(t *testing.T) error {
			_, err := NewTV("tok", WithTVBaseURL(rawStatusServer(t, http.StatusForbidden))).SharedServers(t.Context(), "m")
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := captureLog(t)
			err := tt.call(t)
			se, ok := errors.AsType[*StatusError](err)
			if !ok || se.Code != tt.code {
				t.Fatalf("err = %v, want a *StatusError with code %d", err, tt.code)
			}
			if !strings.Contains(err.Error(), strconv.Itoa(tt.code)) {
				t.Errorf("Error() = %q, want it to name code %d", err.Error(), tt.code)
			}
			var rendered []string
			for _, e := range errorChain(err) {
				rendered = append(rendered, e.Error(), fmt.Sprintf("%+v", e), fmt.Sprintf("%#v", e))
			}
			rec.mu.Lock()
			rendered = append(rendered, rec.lines...)
			rec.mu.Unlock()
			for _, r := range rendered {
				for _, word := range strings.Fields(reasonPhrase) {
					if strings.Contains(r, word) {
						t.Errorf("%q renders the reason phrase's %q", r, word)
					}
				}
			}
		})
	}
}
