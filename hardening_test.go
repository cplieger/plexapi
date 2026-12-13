package plexapi

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode"

	"github.com/cplieger/go/httpclient/v2"
	"github.com/cplieger/go/masked"
	"github.com/cplieger/go/masked/maskedtest"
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
			if _, err := New(tt.url, masked.NewSecret("tok")); err != nil {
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
		_, _ = w.Write([]byte(`{"MediaContainer":{"friendlyName":"pinned","machineIdentifier":"m-pinned"}}`))
	}))
	defer srv.Close()
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})

	t.Run("pinned CA verifies", func(t *testing.T) {
		c, err := New(srv.URL, masked.NewSecret("tok"), WithCACertPEM(pemBytes))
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
		c, err := New(srv.URL, masked.NewSecret("tok"), WithMaxAttempts(1))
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
	c, err := New("http://127.0.0.1:1", masked.NewSecret("tok"), WithMaxAttempts(1), WithHTTPClient(&http.Client{}))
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
	c, err := New("http://plex:32400/base", masked.NewSecret("tok"))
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
	bare, err := New("http://plex:32400", masked.NewSecret("tok"), WithHTTPClient(&http.Client{}))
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
	c, err := New(baseURL, masked.NewSecret("tok"))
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
		c, err := New("http://user:secret@"+host, masked.NewSecret("test-token"))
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
	c, err := New("http://plex.example.com:32400", masked.NewSecret("tok"), WithLogger(custom))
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
	c2, err := New(srv.URL, masked.NewSecret("tok"), WithLogger(custom), WithMaxBodyBytes(16))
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

			got, err := mustTV(t, masked.NewSecret("admin-token"), WithTVBaseURL(srv.URL)).SharedServers(t.Context(), "m")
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
	c, err := New(srv.URL, masked.NewSecret("tok"), WithMaxBodyBytes(math.MaxInt64))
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if start := r.URL.Query().Get("X-Plex-Container-Start"); start != "" && start != "0" {
			_, _ = w.Write(pastTheEnd(t, payload, start))
			return
		}
		_, _ = w.Write([]byte(payload))
	}))
	defer srv.Close()

	t.Run("raised list cap admits a big listing", func(t *testing.T) {
		c, err := New(srv.URL, masked.NewSecret("tok"), WithMaxBodyBytes(16), WithMaxListBodyBytes(1<<20))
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
		c, err := New(srv.URL, masked.NewSecret("tok"), WithMaxListBodyBytes(16))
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
		c, err := New(srv.URL, masked.NewSecret("tok"), WithMaxBodyBytes(0), WithMaxListBodyBytes(-5),
			WithMaxListRows(-5))
		if err != nil {
			t.Fatal(err)
		}
		if c.maxBody != DefaultMaxBodyBytes || c.maxListBody != DefaultMaxListBodyBytes {
			t.Errorf("caps = (%d,%d), want defaults", c.maxBody, c.maxListBody)
		}
		if c.maxListRows != DefaultMaxListRows {
			t.Errorf("row cap = %d, want the default %d", c.maxListRows, DefaultMaxListRows)
		}
	})
	t.Run("ForToken inherits caps and logger", func(t *testing.T) {
		c, err := New(srv.URL, masked.NewSecret("tok"), WithMaxListBodyBytes(1<<20))
		if err != nil {
			t.Fatal(err)
		}
		u := c.ForToken(masked.NewSecret("other"))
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
			c, err := New(tt.url, masked.NewSecret("tok"))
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
	if _, err := New("http://plex.example.com:32400?X-Plex-Token="+credentialToken, masked.NewSecret("tok")); err != nil {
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

// TestNoPrintingRendersTheToken prints the clients that hold the token, and a
// consumer's structs holding them, through fmt, slog and encoding/json.
func TestNoPrintingRendersTheToken(t *testing.T) {
	token := masked.NewSecret(credentialToken)
	c, err := New("http://plex:32400", token)
	if err != nil {
		t.Fatal(err)
	}
	tv := mustTV(t, token)
	type holder struct {
		Client *Client
		TV     *TV
		Token  masked.Secret
	}
	type hidden struct {
		client *Client
		tv     *TV
		token  masked.Secret
	}
	values := map[string]any{
		"client": c, "client value": *c, "per-user client": c.ForToken(token), "tv": tv, "tv value": *tv,
		"Token()": c.Token(), "holder": holder{c, tv, token},
		"unexported fields": hidden{c, tv, token}, "unexported fields pointer": &hidden{c, tv, token},
	}
	for name, v := range values {
		t.Run(name, func(t *testing.T) {
			var logs strings.Builder
			slog.New(slog.NewTextHandler(&logs, nil)).Info("m", "v", v)
			slog.New(slog.NewJSONHandler(&logs, nil)).Info("m", "v", v)
			for _, text := range []string{
				fmt.Sprint(v), fmt.Sprintf("%+v", v), fmt.Sprintf("%#v", v), fmt.Sprintf("%s", v),
				fmt.Sprintf("%q", v), fmt.Sprintf("%x", v), fmt.Sprintf("%d", v), logs.String(),
				mustJSON(t, v),
			} {
				if maskedtest.Leak(text, credentialToken) {
					t.Errorf("renders the token: %s", text)
				}
			}
		})
	}
}

// TestNoTokenHolderHasAFieldInClear walks the types that hold a token, so a
// field that could carry one in clear fails whether or not a test filled it.
func TestNoTokenHolderHasAFieldInClear(t *testing.T) {
	allow := maskedtest.Allow{
		Types: []reflect.Type{
			reflect.TypeFor[http.Client](), reflect.TypeFor[http.Transport](),
			reflect.TypeFor[slog.Logger](), reflect.TypeFor[url.URL](),
		},
		Fields: []maskedtest.Field{
			{In: reflect.TypeFor[TV](), Name: "base"},
			{In: reflect.TypeFor[SharedServer](), Name: "UserID"},
			{In: reflect.TypeFor[SharedServer](), Name: "Username"},
		},
	}
	for _, line := range maskedtest.Unmasked(allow,
		reflect.TypeFor[*Client](), reflect.TypeFor[*TV](), reflect.TypeFor[SharedServer]()) {
		t.Error(line)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestErrorPathsRenderNoCredential walks every error a request target reaches,
// built from a path carrying the credential as a query parameter, and the one
// log line a request writes. Each error names its route and never the query:
// Path holds whatever the request target held, and a consumer ships it to its
// log store. The last two entries are the errors a listing read builds, whose
// requests this package writes itself, so what they prove is that joining this
// surface put them on the same route rule.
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
		case "/library/sections/2/all": // rows under no totalSize: a read that cannot place them
			w.Header().Set(plexProtocolHeader, "1.0")
			_, _ = w.Write([]byte(`{"MediaContainer":{"Metadata":[{"ratingKey":"1"}]}}`))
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
	unreachable, err := New(deadURL, masked.NewSecret("tok"), WithMaxAttempts(1), WithBaseDelay(time.Millisecond))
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
		{name: "listing read stopped short", route: "/library/sections/2/all", call: func(t *testing.T) error {
			_, _, err := c.SectionItemsPage(t.Context(), "2", MetadataTypeEpisode, Page{Size: 2})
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
			tv := mustTV(t, masked.NewSecret("tok"), WithTVBaseURL("http://\x7f"))
			_, err := tv.SharedServers(t.Context(), credentialToken)
			return err
		}},
		{name: "transport error", call: func(t *testing.T) error {
			tv := mustTV(t, masked.NewSecret("tok"), WithTVBaseURL("http://127.0.0.1:1"))
			_, err := tv.SharedServers(t.Context(), credentialToken)
			return err
		}},
		{name: "status error", call: func(t *testing.T) error {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
			}))
			defer srv.Close()
			_, err := mustTV(t, masked.NewSecret("tok"), WithTVBaseURL(srv.URL)).SharedServers(t.Context(), credentialToken)
			return err
		}},
		{name: "over the read cap", call: func(t *testing.T) error {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(make([]byte, DefaultMaxBodyBytes+10))
			}))
			defer srv.Close()
			_, err := mustTV(t, masked.NewSecret("tok"), WithTVBaseURL(srv.URL)).SharedServers(t.Context(), credentialToken)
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

// requestCarriesCredential reports whether req, or the request its response
// points back to, holds credentialToken in a header, a trailer, its URL
// (userinfo and query included) or a basic-auth Authorization header.
func requestCarriesCredential(req *http.Request, resp *http.Response) bool {
	reqs := []*http.Request{req}
	if resp != nil {
		reqs = append(reqs, resp.Request)
	}
	for _, r := range reqs {
		if r == nil {
			continue
		}
		if strings.Contains(fmt.Sprint(r.Header, r.Trailer, r.URL.String()), credentialToken) {
			return true
		}
		if _, pass, ok := r.BasicAuth(); ok && pass == credentialToken {
			return true
		}
	}
	return false
}

// credentialServer drops the connection on its first drops attempts, answers
// the next fails attempts with a 502 and the rest with a 200 carrying body. It
// counts the attempts carrying credentialToken in the X-Plex-Token header, the
// X-Plex-Token query parameter and the basic-auth password.
type credentialServer struct {
	srv                         *httptest.Server
	body                        string
	drops, fails                int32
	calls, header, query, basic atomic.Int32
}

func (s *credentialServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Plex-Token") == credentialToken {
		s.header.Add(1)
	}
	if r.URL.Query().Get("X-Plex-Token") == credentialToken {
		s.query.Add(1)
	}
	if _, pass, ok := r.BasicAuth(); ok && pass == credentialToken {
		s.basic.Add(1)
	}
	n := s.calls.Add(1)
	if n <= s.drops {
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
		}
		return
	}
	if n <= s.drops+s.fails {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	_, _ = w.Write([]byte(s.body))
}

// startCredentialServer starts s with start, httptest.NewServer or
// httptest.NewTLSServer, and closes it when the test ends.
func startCredentialServer(t *testing.T, s *credentialServer, start func(http.Handler) *httptest.Server) *credentialServer {
	t.Helper()
	s.srv = start(s)
	t.Cleanup(s.srv.Close)
	return s
}

func newCredentialServer(t *testing.T, fails int32, body string) *credentialServer {
	t.Helper()
	return startCredentialServer(t, &credentialServer{fails: fails, body: body}, httptest.NewServer)
}

// wantEveryAttemptCarried fails the test unless each of the want attempts s
// received carried the credential in the header, the query and basic auth.
func (s *credentialServer) wantEveryAttemptCarried(t *testing.T, want int32) {
	t.Helper()
	for name, n := range map[string]int32{"header": s.header.Load(), "query": s.query.Load(), "basic auth": s.basic.Load()} {
		if n != want {
			t.Errorf("%d of %d attempts carried the %s credential, want %d", n, want, name, want)
		}
	}
}

// TestCallerHooksSeeNoCredential pins that a caller's function handed a
// request, the retry hook and the proxy function, never sees the credential
// in it, while every attempt the server receives still carries it.
func TestCallerHooksSeeNoCredential(t *testing.T) {
	const credentialPath = "/x?X-Plex-Token=" + credentialToken
	withLogin := func(srv *httptest.Server) string {
		u, err := url.Parse(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		u.User = url.UserPassword("user", credentialToken)
		return u.String()
	}
	proxyChecker := func(t *testing.T) func(*http.Request) (*url.URL, error) {
		return func(req *http.Request) (*url.URL, error) {
			if requestCarriesCredential(req, nil) {
				t.Errorf("proxy function saw the credential: %v %v", req.Header, req.URL)
			}
			return nil, nil
		}
	}

	t.Run("retry hook", func(t *testing.T) {
		s := newCredentialServer(t, 2, `{}`)
		var hookCalls atomic.Int32
		c, err := New(withLogin(s.srv), masked.NewSecret(credentialToken), WithBaseDelay(time.Millisecond),
			WithOnRetry(func(_ int, req *http.Request, resp *http.Response, _ error) {
				hookCalls.Add(1)
				if requestCarriesCredential(req, resp) {
					t.Errorf("retry hook saw the credential: %v %v", req.Header, req.URL)
				}
			}))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Get(t.Context(), credentialPath, nil); err != nil {
			t.Fatal(err)
		}
		if hookCalls.Load() != 2 {
			t.Errorf("retry hook fired %d times, want 2", hookCalls.Load())
		}
		s.wantEveryAttemptCarried(t, 3)
	})

	t.Run("retry hook after a transport error", func(t *testing.T) {
		s := startCredentialServer(t, &credentialServer{drops: 1, body: `{}`}, httptest.NewServer)
		var hookCalls atomic.Int32
		c, err := New(withLogin(s.srv), masked.NewSecret(credentialToken), WithBaseDelay(time.Millisecond),
			WithOnRetry(func(_ int, req *http.Request, resp *http.Response, hookErr error) {
				hookCalls.Add(1)
				if resp != nil || hookErr == nil {
					t.Errorf("retry hook got resp %v, err %v, want a nil resp and an error", resp, hookErr)
				}
				if requestCarriesCredential(req, resp) {
					t.Errorf("retry hook saw the credential: %v %v", req.Header, req.URL)
				}
			}))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Get(t.Context(), credentialPath, nil); err != nil {
			t.Fatal(err)
		}
		if hookCalls.Load() != 1 {
			t.Errorf("retry hook fired %d times, want 1", hookCalls.Load())
		}
		s.wantEveryAttemptCarried(t, 2)
	})

	t.Run("server proxy", func(t *testing.T) {
		s := newCredentialServer(t, 0, `{}`)
		c, err := New(withLogin(s.srv), masked.NewSecret(credentialToken), WithProxy(proxyChecker(t)))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Get(t.Context(), credentialPath, nil); err != nil {
			t.Fatal(err)
		}
		s.wantEveryAttemptCarried(t, 1)
	})

	t.Run("server proxy, CA pinned", func(t *testing.T) {
		s := startCredentialServer(t, &credentialServer{body: `{}`}, httptest.NewTLSServer)
		pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.srv.Certificate().Raw})
		c, err := New(withLogin(s.srv), masked.NewSecret(credentialToken),
			WithCACertPEM(pemBytes), WithProxy(proxyChecker(t)))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Get(t.Context(), credentialPath, nil); err != nil {
			t.Fatal(err)
		}
		s.wantEveryAttemptCarried(t, 1)
	})

	t.Run("plex.tv proxy", func(t *testing.T) {
		s := newCredentialServer(t, 0, `<MediaContainer/>`)
		tv := mustTV(t, masked.NewSecret(credentialToken), WithTVBaseURL(s.srv.URL), WithTVProxy(proxyChecker(t)))
		if _, err := tv.SharedServers(t.Context(), "machine"); err != nil {
			t.Fatal(err)
		}
		if s.header.Load() != 1 {
			t.Errorf("%d requests carried the token header, want 1", s.header.Load())
		}
	})
}

// rawServer answers every request with response, written byte for byte, so a
// case controls the status line, the headers and the framing that httptest
// always writes itself.
func rawServer(t *testing.T, response string) string {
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
				_, _ = io.WriteString(conn, response)
			}()
		}
	}()
	return "http://" + ln.Addr().String()
}

// answer200 is a complete 200 carrying body under contentType.
func answer200(contentType, body string) string {
	return fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		contentType, len(body), body)
}

// hostnameMismatchServer is a TLS server whose certificate names only a host
// holding credentialToken, and that certificate's PEM, so a client pinning it
// and dialling localhost fails hostname verification.
func hostnameMismatchServer(t *testing.T) (base string, pemBytes []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: credentialToken + ".example"},
		DNSNames:     []string{credentialToken + ".example"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return strings.Replace(srv.URL, "127.0.0.1", "localhost", 1), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// TestReasonPhraseNeverReachesError plants credentialToken in each place a
// hostile server, a proxy or a man in the middle writes into an answer, then
// asserts that no rendering a consumer logs carries it: the message, %+v and
// %#v of every error in the chain, and every slog line the call wrote. The
// transport shapes this package has not closed are the tripwire's below.
func TestReasonPhraseNeverReachesError(t *testing.T) {
	const tok = credentialToken
	client := func(t *testing.T, base string, opts ...Option) *Client {
		t.Helper()
		c, err := New(base, masked.NewSecret("tok"), append([]Option{WithMaxAttempts(1), WithBaseDelay(time.Millisecond)}, opts...)...)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	identity := func(response string) func(t *testing.T) error {
		return func(t *testing.T) error {
			_, err := client(t, rawServer(t, response)).Identity(t.Context())
			return err
		}
	}
	sharedServers := func(body string) func(t *testing.T) error {
		return func(t *testing.T) error {
			_, err := mustTV(t, masked.NewSecret("tok"), WithTVBaseURL(rawServer(t, answer200("application/xml", body)))).
				SharedServers(t.Context(), "m")
			return err
		}
	}
	metadata := func(field string) func(t *testing.T) error {
		return func(t *testing.T) error {
			body := `{"MediaContainer":{"Metadata":[{"ratingKey":"1",` + field + `}]}}`
			_, err := client(t, rawServer(t, answer200("application/json", body))).Metadata(t.Context(), "1")
			return err
		}
	}
	reason := func(code int) string {
		return fmt.Sprintf("HTTP/1.1 %d Bearer %s\r\nContent-Type: text/plain\r\nContent-Length: 6\r\n"+
			"Connection: close\r\n\r\ndenied", code, tok)
	}
	tests := []struct {
		name string
		call func(t *testing.T) error
		// wantStatus is the whole message of the *StatusError a status case
		// answers, empty for a case that answers another error.
		wantStatus string
		decodes    bool
		// causeUnbounded marks a case whose Unwrap deliberately exposes a
		// cause this package cannot bound, a field type's own unmarshaler
		// among them. The check then covers the renderings a consumer logs,
		// the message, %+v, %#v and the slog lines, and not the cause a
		// caller reaches for on purpose.
		causeUnbounded bool
	}{
		{
			name: "reason phrase 403", call: identity(reason(http.StatusForbidden)),
			wantStatus: "plex API GET /: 403 Forbidden",
		},
		{name: "reason phrase 404 Plex did not write", call: func(t *testing.T) error {
			_, err := client(t, rawServer(t, reason(http.StatusNotFound))).Metadata(t.Context(), "1")
			return err
		}, wantStatus: "plex API GET /library/metadata/1: 404 Not Found"},
		{
			name: "reason phrase unregistered code", call: identity(reason(499)),
			wantStatus: "plex API GET /: 499",
		},
		{name: "reason phrase 503 after a retry", call: func(t *testing.T) error {
			c := client(t, rawServer(t, reason(http.StatusServiceUnavailable)), WithMaxAttempts(2))
			_, err := c.Identity(t.Context())
			return err
		}, wantStatus: "plex API GET /: 503 Service Unavailable"},
		{name: "reason phrase plex.tv 403", call: func(t *testing.T) error {
			_, err := mustTV(t, masked.NewSecret("tok"), WithTVBaseURL(rawServer(t, reason(http.StatusForbidden)))).SharedServers(t.Context(), "m")
			return err
		}, wantStatus: "plex API GET " + sharedServersRoute + ": 403 Forbidden"},

		// net/http names no byte of the body in a chunk-length parse error, so
		// this shape has nothing to reduce. The transport shapes that do
		// render the answer's bytes are
		// TestTransportRefusalsRenderNoServerBytes's.
		{
			name: "transport bad chunked body",
			call: identity("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n" + tok + "\r\n"),
		},

		{name: "XML element name", call: sharedServers("<MediaContainer><" + tok + "></MediaContainer>")},
		{name: "XML entity", call: sharedServers(`<MediaContainer><SharedServer username="&` + tok + `;"/></MediaContainer>`)},
		{name: "XML mismatched close", call: sharedServers("<MediaContainer><SharedServer></" + tok + "></MediaContainer>")},
		// SharedServer holds no numeric attribute, so this answer decodes.
		{
			name: "XML non-numeric attribute", decodes: true,
			call: sharedServers(`<MediaContainer><SharedServer userID="` + tok + `"/></MediaContainer>`),
		},
		{name: "XML wrong root", call: sharedServers("<" + tok + "/>")},

		{name: "JSON FlexInt", call: metadata(`"viewCount":"` + tok + `"`)},
		{name: "JSON FlexInt64", call: metadata(`"lastViewedAt":"` + tok + `"`)},
		{name: "JSON integer map key", call: func(t *testing.T) error {
			var out MC[map[int]any]
			c := client(t, rawServer(t, answer200("application/json", `{"MediaContainer":{"`+tok+`":1}}`)))
			err := c.GetInto(t.Context(), "/x", &out)
			if ute, ok := errors.AsType[*json.UnmarshalTypeError](err); !ok || ute.Type != reflect.TypeFor[int]() {
				t.Errorf("err = %v, want a *json.UnmarshalTypeError for type int", err)
			}
			return err
		}},
		{name: "JSON time.Time field", causeUnbounded: true, call: func(t *testing.T) error {
			var out struct {
				When time.Time `json:"when"`
			}
			c := client(t, rawServer(t, answer200("application/json", `{"when":"`+tok+`"}`)))
			err := c.Get(t.Context(), "/x", &out)
			if _, ok := errors.AsType[*time.ParseError](err); !ok {
				t.Errorf("err = %v, want the field type's own *time.ParseError in the chain", err)
			}
			return err
		}},
		{name: "JSON netip.Addr field", causeUnbounded: true, call: func(t *testing.T) error {
			body := `{"MediaContainer":{"Metadata":[{"ratingKey":"1","addr":"` + tok + `"}]}}`
			c := client(t, rawServer(t, answer200("application/json", body)))
			_, err := c.FetchMetadataByKey[struct {
				Addr netip.Addr `json:"addr"`
			}](t.Context(), "1")
			if !causeQuotes(err, tok) {
				t.Errorf("err = %v, want the field type's own error in the chain", err)
			}
			return err
		}},
		{name: "JSON field type wrapping a syntax error", causeUnbounded: true, call: func(t *testing.T) error {
			var out MC[struct {
				Field embeddingField `json:"field"`
			}]
			c := client(t, rawServer(t, answer200("application/json", `{"MediaContainer":{"field":"`+tok+` not json"}}`)))
			err := c.GetInto(t.Context(), "/x", &out)
			if _, ok := errors.AsType[*json.SyntaxError](err); !ok {
				t.Errorf("err = %v, want the wrapped *json.SyntaxError in the chain", err)
			}
			return err
		}},
		{name: "JSON field type wrapping an unexpected EOF", causeUnbounded: true, call: func(t *testing.T) error {
			var out struct {
				Field embeddingField `json:"field"`
			}
			c := client(t, rawServer(t, answer200("application/json", `{"field":"{\"a\":\"`+tok+`\""}`)))
			err := c.Get(t.Context(), "/x", &out)
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Errorf("err = %v, want the wrapped io.ErrUnexpectedEOF in the chain", err)
			}
			return err
		}},
		{name: "JSON caller type quoting its input", causeUnbounded: true, call: func(t *testing.T) error {
			var out MC[struct {
				Field quotingField `json:"field"`
			}]
			c := client(t, rawServer(t, answer200("application/json", `{"MediaContainer":{"field":"`+tok+`"}}`)))
			err := c.GetInto(t.Context(), "/x", &out)
			if !errors.Is(err, errQuotingField) {
				t.Errorf("err = %v, want the caller type's own error in the chain", err)
			}
			return err
		}},
		{name: "JSON field type returning its own type error", call: func(t *testing.T) error {
			var out MC[struct {
				Field typeErrorField `json:"field"`
			}]
			c := client(t, rawServer(t, answer200("application/json", `{"MediaContainer":{"field":"`+tok+`"}}`)))
			err := c.GetInto(t.Context(), "/x", &out)
			if ute, ok := errors.AsType[*json.UnmarshalTypeError](err); !ok {
				t.Errorf("err = %v, want a *json.UnmarshalTypeError", err)
			} else if ute.Value != "" || ute.Struct != "" {
				t.Errorf("got Value %q Struct %q, want both dropped", ute.Value, ute.Struct)
			}
			return err
		}},
		{name: "JSON field type naming a type of its own", call: func(t *testing.T) error {
			var out MC[struct {
				Field overrideTypeField `json:"field"`
			}]
			c := client(t, rawServer(t, answer200("application/json", `{"MediaContainer":{"field":"`+tok+`"}}`)))
			err := c.GetInto(t.Context(), "/x", &out)
			ute, ok := errors.AsType[*json.UnmarshalTypeError](err)
			if !ok {
				t.Fatalf("err = %v, want a *json.UnmarshalTypeError", err)
			}
			if _, built := ute.Type.(answerNamedType); built {
				t.Errorf("got Type %v, want one this package can establish as its own", ute.Type)
			}
			return err
		}},
		{name: "JSON field type building a type from the answer", call: func(t *testing.T) error {
			var out MC[struct {
				Field structOfTypeField `json:"field"`
			}]
			c := client(t, rawServer(t, answer200("application/json", `{"MediaContainer":{"field":"`+tok+`"}}`)))
			err := c.GetInto(t.Context(), "/x", &out)
			if err == nil {
				t.Fatal("nil error for a hostile answer")
			}
			ident := goIdentifier(tok)
			for _, r := range renderings(err) {
				if strings.Contains(r, ident) {
					t.Errorf("%q renders the identifier the answer built", r)
				}
			}
			return err
		}},
		{name: "JSON field type leaving its type nil", call: func(t *testing.T) error {
			var out MC[struct {
				Field nilTypeField `json:"field"`
			}]
			c := client(t, rawServer(t, answer200("application/json", `{"MediaContainer":{"field":"`+tok+`"}}`)))
			err := c.GetInto(t.Context(), "/x", &out)
			ute, ok := errors.AsType[*json.UnmarshalTypeError](err)
			if !ok {
				t.Fatalf("err = %v, want a *json.UnmarshalTypeError", err)
			}
			if ute.Type == nil {
				t.Error("the error a caller reaches holds a nil Type, which its own Error dereferences")
			}
			return err
		}},
		{name: "JSON field type returning the decoder's own target error", causeUnbounded: true, call: func(t *testing.T) error {
			var out struct {
				Field invalidTargetField `json:"field"`
			}
			c := client(t, rawServer(t, answer200("application/json", `{"field":"`+tok+`"}`)))
			err := c.Get(t.Context(), "/x", &out)
			if _, ok := errors.AsType[*json.InvalidUnmarshalError](err); !ok {
				t.Errorf("err = %v, want the field type's own error in the chain", err)
			}
			return err
		}},
		{name: "JSON slice element naming an index of its own", call: func(t *testing.T) error {
			const digits = "40000000112233"
			var out []digitFieldElem
			c := client(t, rawServer(t, answer200("application/json", `["`+digits+`"]`)))
			err := c.Get(t.Context(), "/x", &out)
			ute, ok := errors.AsType[*json.UnmarshalTypeError](err)
			if !ok {
				t.Fatalf("err = %v, want a *json.UnmarshalTypeError", err)
			}
			if ute.Field != "{index}" {
				t.Errorf("got Field %q, want %q", ute.Field, "{index}")
			}
			for _, r := range renderings(err) {
				if strings.Contains(r, digits) {
					t.Errorf("%q renders the digits the answer sent", r)
				}
			}
			return err
		}},
		{name: "JSON field type wrapping a connection reset", causeUnbounded: true, call: func(t *testing.T) error {
			var out struct {
				Field resetWrappingField `json:"field"`
			}
			c := client(t, rawServer(t, answer200("application/json", `{"field":"`+tok+`"}`)))
			err := c.Get(t.Context(), "/x", &out)
			if !errors.Is(err, syscall.ECONNRESET) {
				t.Errorf("err = %v, want the field type's wrapped reset in the chain", err)
			}
			if httpclient.IsTransient(err) {
				t.Errorf("err = %v reports a value a field refused as worth another attempt", err)
			}
			return err
		}},
		{name: "JSON field type returning an attempt timeout", causeUnbounded: true, call: func(t *testing.T) error {
			var out struct {
				Field timeoutMarkingField `json:"field"`
			}
			c := client(t, rawServer(t, answer200("application/json", `{"field":"`+tok+`"}`)))
			err := c.Get(t.Context(), "/x", &out)
			if !httpclient.IsAttemptTimeout(err) {
				t.Errorf("err = %v, want the field type's own retry mark in the chain", err)
			}
			if httpclient.IsTransient(err) {
				t.Errorf("err = %v reports a value a field refused as worth another attempt", err)
			}
			if httpclient.IsTransient(fmt.Errorf("listing a section: %w", err)) {
				t.Errorf("err = %v reports retryable under a caller's own wrap", err)
			}
			if ade, ok := errors.AsType[*answerDecodeError](err); !ok {
				t.Errorf("err = %v, want this package's decode error in the chain", err)
			} else if ade.IsTransient() {
				t.Error("answerDecodeError.IsTransient() = true, want false")
			}
			return err
		}},
		{name: "JSON field type wrapping the body's EOF", causeUnbounded: true, call: func(t *testing.T) error {
			var out struct {
				Field eofQuotingField `json:"field"`
			}
			c := client(t, rawServer(t, answer200("application/json", `{"field":"`+tok+`"}`)))
			err := c.Get(t.Context(), "/x", &out)
			if !errors.Is(err, io.EOF) {
				t.Errorf("err = %v, want the field type's wrapped io.EOF in the chain", err)
			}
			if strings.Contains(err.Error(), "reading body") {
				t.Errorf("err = %q reports a value a field refused as a failed transfer", err)
			}
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := captureLog(t)
			err := tt.call(t)
			switch {
			case tt.decodes && err != nil:
				t.Fatalf("err = %v, want the answer decoded", err)
			case tt.decodes:
				return
			case err == nil:
				t.Fatal("nil error for a hostile answer")
			}
			if tt.wantStatus != "" {
				if _, ok := errors.AsType[*StatusError](err); !ok || err.Error() != tt.wantStatus {
					t.Errorf("err = %q, want the *StatusError %q", err, tt.wantStatus)
				}
			}
			chain := []error{err}
			if !tt.causeUnbounded {
				chain = append(chain, causeTree(err)...)
			}
			var rendered []string
			for _, e := range chain {
				rendered = append(rendered, e.Error(), fmt.Sprintf("%+v", e), fmt.Sprintf("%#v", e))
			}
			rec.mu.Lock()
			rendered = append(rendered, rec.lines...)
			rec.mu.Unlock()
			for _, r := range rendered {
				if strings.Contains(strings.ToLower(r), strings.ToLower(tok)) {
					t.Errorf("%q renders the planted token", r)
				}
			}
		})
	}
}

// errQuotingField and quotingField are a caller-owned field type whose
// unmarshaler quotes the bytes it refused, which a caller's own type is free
// to do and which is why no part of such an error reaches what this package
// renders.
var errQuotingField = errors.New("the field refused its value")

type quotingField struct{}

func (*quotingField) UnmarshalJSON(b []byte) error {
	return fmt.Errorf("%w: %s", errQuotingField, b)
}

// typeErrorField is a caller-owned field type whose unmarshaler returns a
// *json.UnmarshalTypeError it built itself, the idiom FlexInt uses, with the
// bytes it refused in every string encoding/json would have written. Its Value
// names no JSON kind, which is the shape a reduction keeping Value's first
// word renders whole.
type typeErrorField struct{}

func (*typeErrorField) UnmarshalJSON(b []byte) error {
	var value string
	if err := json.Unmarshal(b, &value); err != nil {
		return err
	}
	return &json.UnmarshalTypeError{
		Value:  value,
		Type:   reflect.TypeFor[typeErrorField](),
		Struct: value,
		Field:  value,
	}
}

// eofQuotingField is a caller-owned field type whose unmarshaler quotes the
// bytes it refused and wraps io.EOF, the error net/http's body reader leaves
// standing once a complete answer has been read, so a decode path telling a
// failed transfer from a refused value by that error's chain renders this
// one's text as the HTTP client's.
type eofQuotingField struct{}

func (*eofQuotingField) UnmarshalJSON(b []byte) error {
	return fmt.Errorf("refusing %s: %w", b, io.EOF)
}

// embeddingField is a caller-owned field type whose unmarshaler parses an
// embedded payload out of its string value and quotes that payload when the
// parse fails, the commonest shape of a hand-written UnmarshalJSON. It wraps
// encoding/json's own error, which is how a *json.SyntaxError or an
// io.ErrUnexpectedEOF reaches this package's decode path carrying text this
// package did not write.
type embeddingField struct{}

func (*embeddingField) UnmarshalJSON(b []byte) error {
	var payload string
	if err := json.Unmarshal(b, &payload); err != nil {
		return err
	}
	var out any
	if err := json.NewDecoder(strings.NewReader(payload)).Decode(&out); err != nil {
		return fmt.Errorf("decoding embedded payload %q: %w", payload, err)
	}
	return nil
}

// overrideTypeField is a caller-owned field type whose unmarshaler returns a
// *json.UnmarshalTypeError whose Type is a reflect.Type of its own, built by
// embedding one and overriding String with the bytes it refused: reflect.Type
// is an interface, so a type name is no more this package's than any other
// string in that error.
type overrideTypeField struct{}

func (*overrideTypeField) UnmarshalJSON(b []byte) error {
	var value string
	if err := json.Unmarshal(b, &value); err != nil {
		return err
	}
	return &json.UnmarshalTypeError{
		Value: jsonKindString,
		Type:  answerNamedType{Type: reflect.TypeFor[overrideTypeField](), name: value},
	}
}

// answerNamedType is a reflect.Type whose String is the answer's own bytes.
type answerNamedType struct {
	reflect.Type
	name string
}

func (t answerNamedType) String() string { return t.name }

// structOfTypeField is a caller-owned field type whose unmarshaler returns a
// *json.UnmarshalTypeError whose Type is a genuine runtime type, built with
// reflect.StructOf out of an identifier taken from the bytes it refused, so
// no test of the value's authenticity tells it from a declared type.
type structOfTypeField struct{}

func (*structOfTypeField) UnmarshalJSON(b []byte) error {
	var value string
	if err := json.Unmarshal(b, &value); err != nil {
		return err
	}
	return &json.UnmarshalTypeError{
		Value: jsonKindString,
		Type: reflect.StructOf([]reflect.StructField{{
			Name: goIdentifier(value),
			Type: reflect.TypeFor[string](),
		}}),
	}
}

// goIdentifier returns value as the exported Go identifier structOfTypeField
// builds its type from: the letters and digits of the value after a leading
// capital, which is every byte reflect.StructOf accepts in a field name.
func goIdentifier(value string) string {
	var b strings.Builder
	b.WriteString("X")
	for _, r := range value {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// nilTypeField is a caller-owned field type whose unmarshaler returns a
// *json.UnmarshalTypeError with no Type at all, which encoding/json's own
// Error dereferences, so keeping that nil would panic the caller who reads
// the error this package hands back.
type nilTypeField struct{}

func (*nilTypeField) UnmarshalJSON(b []byte) error {
	var value string
	if err := json.Unmarshal(b, &value); err != nil {
		return err
	}
	return &json.UnmarshalTypeError{Value: value, Field: value}
}

// digitFieldElem is a caller-owned element type whose unmarshaler puts the
// digits it refused in Field, where encoding/json writes a slice index, so a
// path keeping a segment because it is all digits renders a value the answer
// chose.
type digitFieldElem struct{}

func (*digitFieldElem) UnmarshalJSON(b []byte) error {
	var value string
	if err := json.Unmarshal(b, &value); err != nil {
		return err
	}
	return &json.UnmarshalTypeError{Value: value, Type: reflect.TypeFor[digitFieldElem](), Field: value}
}

// invalidTargetField is a caller-owned field type whose unmarshaler returns
// encoding/json's own *json.InvalidUnmarshalError, the type that reports the
// caller handing the decoder a target it cannot write to, with a type of its
// own in it: that error renders only where its type is the value this package
// handed to Decode.
type invalidTargetField struct{}

func (*invalidTargetField) UnmarshalJSON(b []byte) error {
	var value string
	if err := json.Unmarshal(b, &value); err != nil {
		return err
	}
	return &json.InvalidUnmarshalError{Type: answerNamedType{Type: reflect.TypeFor[invalidTargetField](), name: value}}
}

// resetWrappingField is a caller-owned field type whose unmarshaler wraps a
// connection reset, one of the causes httpclient.CauseOf reads as worth
// another attempt, so a decode error that let the predicate reach its cause
// would have a consumer re-send a request whose answer cannot change.
type resetWrappingField struct{}

func (*resetWrappingField) UnmarshalJSON(b []byte) error {
	return fmt.Errorf("refusing %s: %w", b, syscall.ECONNRESET)
}

// timeoutMarkingField is a caller-owned field type whose unmarshaler returns
// an error marked httpclient.AttemptTimeout, which httpclient's predicate
// reads ahead of any IsTransient method, so a decode error carrying no
// permanent mark reports a refused answer as worth another attempt.
type timeoutMarkingField struct{}

func (*timeoutMarkingField) UnmarshalJSON(b []byte) error {
	return httpclient.AttemptTimeout(fmt.Errorf("refusing %s", b))
}

// renderings returns the strings a consumer logs for err: its message, the
// %+v and %#v forms a structured logger reaches for, and the same three for
// every cause in its chain, the sanitised error an errors.As lands on among
// them.
func renderings(err error) []string {
	out := []string{err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)}
	for _, e := range causeTree(err) {
		out = append(out, e.Error(), fmt.Sprintf("%+v", e), fmt.Sprintf("%#v", e))
	}
	return out
}

// causeQuotes reports whether an error beneath err renders tok, which is the
// reachability a field type that exports no error type leaves to assert on.
func causeQuotes(err error, tok string) bool {
	for _, e := range causeTree(err) {
		if strings.Contains(e.Error(), tok) {
			return true
		}
	}
	return false
}

// TestTransportRefusalsRenderNoServerBytes pins the transport half of the
// token-confidentiality contract: net/http quotes the bytes it refused in a
// protocol parse error and the hosts a certificate names, so a credential a
// peer echoes into one of them must not reach the rendered error. These six
// shapes are the ones that carry such an operand, and the reduction that
// holds them is the pinned httpclient's, so this is the residual check a pin
// bump that stops covering one of them goes red on.
func TestTransportRefusalsRenderNoServerBytes(t *testing.T) {
	const tok = credentialToken
	client := func(t *testing.T, base string, opts ...Option) *Client {
		t.Helper()
		c, err := New(base, masked.NewSecret("tok"), append([]Option{WithMaxAttempts(1), WithBaseDelay(time.Millisecond)}, opts...)...)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	identity := func(response string) func(t *testing.T) error {
		return func(t *testing.T) error {
			_, err := client(t, rawServer(t, response)).Identity(t.Context())
			return err
		}
	}
	tests := []struct {
		name string
		call func(t *testing.T) error
	}{
		{
			name: "malformed status code",
			call: identity("HTTP/1.1 " + tok + " OK\r\nContent-Length: 0\r\n\r\n"),
		},
		{
			name: "malformed version",
			call: identity(tok + " 200 OK\r\nContent-Length: 0\r\n\r\n"),
		},
		{
			name: "malformed header line",
			call: identity("HTTP/1.1 200 OK\r\n" + tok + "\r\nContent-Length: 0\r\n\r\n"),
		},
		{
			name: "bad Content-Length",
			call: identity("HTTP/1.1 200 OK\r\nContent-Length: " + tok + "\r\n\r\n"),
		},
		{
			name: "bad trailer key",
			call: identity("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n" +
				"2\r\n{}\r\n0\r\n" + tok + "\r\n\r\n"),
		},
		{name: "x509 hostname", call: func(t *testing.T) error {
			base, pemBytes := hostnameMismatchServer(t)
			_, err := client(t, base, WithCACertPEM(pemBytes)).Identity(t.Context())
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.call(t)
			if err == nil {
				t.Fatal("nil error for a hostile answer")
			}
			if strings.Contains(err.Error(), tok) {
				t.Errorf("err = %q renders the planted credential", err)
			}
		})
	}
}

// TestDNSLookupFailureNamesTheHost pins what a name that does not resolve
// tells an operator: the host handed to New and the fact that it did not
// resolve, so the failure is not the one opaque class httpclient renders over
// a refused connection, a TLS fault and this alike. The host comes from
// baseURL, so no text a resolver chose reaches the message, and a proxy's own
// failed lookup borrows neither the host nor the claim.
func TestDNSLookupFailureNamesTheHost(t *testing.T) {
	const host = credentialToken + ".invalid"
	c, err := New("http://"+host, masked.NewSecret("tok"), WithMaxAttempts(1), WithBaseDelay(time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	_, lookupErr := c.Identity(t.Context())
	if lookupErr == nil {
		t.Fatal("nil error for a host that does not resolve")
	}
	if !strings.Contains(lookupErr.Error(), host) {
		t.Errorf("err = %q does not name the host it was configured with", lookupErr)
	}
	if !strings.Contains(lookupErr.Error(), "did not resolve") {
		t.Errorf("err = %q does not say the name did not resolve", lookupErr)
	}
	for _, resolverText := range []string{"lookup", "no such host", "server misbehaving"} {
		if strings.Contains(lookupErr.Error(), resolverText) {
			t.Errorf("err = %q renders the resolver's own text %q", lookupErr, resolverText)
		}
	}
	t.Run("through WithProxy", func(t *testing.T) {
		proxied, err := New("http://"+host, masked.NewSecret("tok"), WithMaxAttempts(1),
			WithProxy(http.ProxyURL(&url.URL{Scheme: "http", Host: "proxy.example.invalid:3128"})))
		if err != nil {
			t.Fatal(err)
		}
		_, proxyErr := proxied.Identity(t.Context())
		if proxyErr == nil || strings.Contains(proxyErr.Error(), host) ||
			!strings.Contains(proxyErr.Error(), "the proxy name did not resolve") {
			t.Errorf("err = %v, want the proxy name's failed lookup without the configured host", proxyErr)
		}
	})
	proxyChain := &url.Error{Op: "Get", URL: "http://" + host + "/identity", Err: &net.OpError{
		Op:  "proxyconnect",
		Net: "tcp",
		Err: &net.DNSError{Err: "no such host", Name: "proxy.example.invalid", IsNotFound: true},
	}}
	// The second case is the chain httpclient's own Do hands back, which boxes
	// the cause. proxyDialFailure reads it through errors.As, so a release that
	// stopped forwarding As to the boxed cause would make every proxy dial
	// borrow the configured host, and only this case would notice.
	boxed := func(t *testing.T) error {
		t.Helper()
		rt := httpclient.NewRetry(roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, proxyChain
		}), httpclient.RefuseAllRedirects, httpclient.TransportConfig{MaxAttempts: -1})
		req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+host+"/identity", nil)
		if reqErr != nil {
			t.Fatal(reqErr)
		}
		resp, doErr := rt.Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		if doErr == nil {
			t.Fatal("nil error from a round tripper that refused")
		}
		return doErr
	}
	for name, chain := range map[string]error{"as built": proxyChain, "as httpclient hands it back": boxed(t)} {
		t.Run(name, func(t *testing.T) {
			proxyErr := c.transportError(chain)
			if strings.Contains(proxyErr.Error(), host) {
				t.Errorf("err = %q names the configured host for a proxy's own failed lookup", proxyErr)
			}
			if !strings.Contains(proxyErr.Error(), "the proxy name did not resolve") {
				t.Errorf("err = %q does not say the proxy name is the one that did not resolve", proxyErr)
			}
		})
	}
	// A dialer passed through WithHTTPClient can look up a name other than
	// the configured host, so the host is named only when the lookup was of it.
	dialChain := func(name string) error {
		return &url.Error{Op: "Get", URL: "http://" + host + "/identity", Err: &net.OpError{
			Op:  "dial",
			Net: "tcp",
			Err: &net.DNSError{Err: "no such host", Name: name, IsNotFound: true},
		}}
	}
	t.Run("another name", func(t *testing.T) {
		const other = "sidecar-relay.invalid"
		otherErr := c.transportError(dialChain(other))
		for _, name := range []string{host, other} {
			if strings.Contains(otherErr.Error(), name) {
				t.Errorf("err = %q names %q for a lookup of another name", otherErr, name)
			}
		}
		if !strings.Contains(otherErr.Error(), "a name did not resolve") {
			t.Errorf("err = %q does not say a name did not resolve", otherErr)
		}
	})
	t.Run("the host in another case", func(t *testing.T) {
		foldErr := c.transportError(dialChain(strings.ToLower(host)))
		if !strings.Contains(foldErr.Error(), host+" did not resolve") {
			t.Errorf("err = %q does not name the configured host for a lookup of it", foldErr)
		}
	})
}

// roundTripFunc is a http.RoundTripper built from a function, so a test can
// hand httpclient a transport that fails the way a real proxy dial does.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
