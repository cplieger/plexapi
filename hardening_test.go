package plexapi

import (
	"context"
	"encoding/pem"
	"errors"
	"log"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// warnRecorder captures slog warnings for assertion.
type warnRecorder struct {
	mu   sync.Mutex
	msgs []string
}

func (*warnRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (r *warnRecorder) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, rec.Message)
	return nil
}
func (r *warnRecorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *warnRecorder) WithGroup(string) slog.Handler      { return r }

// captureLog makes a recorder slog's default handler for the test's duration.
// Callers must be serial (no t.Parallel): the default logger is a process
// global.
//
// slog.SetDefault also points the standard log package at the installed
// handler, and it skips that redirect when the logger being installed carries
// slog's own default handler. Reinstalling the previous logger therefore does
// not undo the redirect, so the writer and flags are saved and restored
// explicitly. slog goes back first: reinstalling a previous handler that is not
// slog's default re-runs the redirect and would overwrite a log restore done
// before it.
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
	if (&StatusError{Method: "GET", Path: "/x", Status: "401 Unauthorized", Code: 401}).Error() == "" {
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
