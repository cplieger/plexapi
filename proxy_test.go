package plexapi

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/cplieger/go/masked"
)

// recordingProxy is a forward proxy that records each request's method and
// target host. It answers a plain request with body and refuses a CONNECT,
// which is enough to show a TLS request reached it.
type recordingProxy struct {
	srv  *httptest.Server
	mu   sync.Mutex
	seen []string
}

func newRecordingProxy(t *testing.T, body string) *recordingProxy {
	t.Helper()
	p := &recordingProxy{}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.seen = append(p.seen, r.Method+" "+r.Host)
		p.mu.Unlock()
		if r.Method == http.MethodConnect {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *recordingProxy) url(t *testing.T) *url.URL {
	t.Helper()
	u, err := url.Parse(p.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func (p *recordingProxy) requests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.seen...)
}

// mustTV builds a plex.tv client, failing the test on a construction error.
func mustTV(t *testing.T, token masked.Secret, opts ...TVOption) *TV {
	t.Helper()
	tv, err := NewTV(token, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return tv
}

// setProxyEnv points every proxy variable net/http's environment reader
// consults at proxyURL.
func setProxyEnv(t *testing.T, proxyURL string) {
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		t.Setenv(k, proxyURL)
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
}

func TestWithProxySendsThroughTheProxy(t *testing.T) {
	t.Run("plain transport", func(t *testing.T) {
		p := newRecordingProxy(t, `{"MediaContainer":{"friendlyName":"proxied","machineIdentifier":"m"}}`)
		c, err := New("http://plex.invalid:32400", masked.NewSecret("tok"), WithProxy(http.ProxyURL(p.url(t))))
		if err != nil {
			t.Fatal(err)
		}
		id, err := c.Identity(t.Context())
		if err != nil {
			t.Fatalf("Identity through the proxy: %v", err)
		}
		if id.FriendlyName != "proxied" {
			t.Errorf("Identity = %+v, want the proxy's answer", id)
		}
		if got := p.requests(); len(got) != 1 || got[0] != "GET plex.invalid:32400" {
			t.Errorf("proxy saw %q, want one GET for plex.invalid:32400", got)
		}
	})
	t.Run("CA-pinned transport", func(t *testing.T) {
		tlsSrv := httptest.NewTLSServer(http.NotFoundHandler())
		t.Cleanup(tlsSrv.Close)
		pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw})
		p := newRecordingProxy(t, "")
		c, err := New("https://plex.invalid:32400", masked.NewSecret("tok"),
			WithCACertPEM(pemBytes), WithMaxAttempts(1), WithProxy(http.ProxyURL(p.url(t))))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Identity(t.Context()); err == nil || err.Error() != "plexapi: GET /: httpclient: proxy connect failed: proxy_refused" {
			t.Errorf("Identity through a proxy that refuses CONNECT: err = %v, want the refused tunnel and no lookup class", err)
		}
		if got := p.requests(); len(got) != 1 || got[0] != "CONNECT plex.invalid:32400" {
			t.Errorf("proxy saw %q, want one CONNECT for plex.invalid:32400", got)
		}
	})
	t.Run("BaseTransport keeps the proxy", func(t *testing.T) {
		p := newRecordingProxy(t, "")
		c, err := New("http://plex.invalid:32400", masked.NewSecret("tok"), WithProxy(http.ProxyURL(p.url(t))))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := (&http.Client{Transport: c.BaseTransport()}).Get("http://plex.invalid:32400/")
		if err != nil {
			t.Fatalf("GET over BaseTransport: %v", err)
		}
		resp.Body.Close()
		if got := p.requests(); len(got) != 1 {
			t.Errorf("proxy saw %q, want the one BaseTransport request", got)
		}
	})
	t.Run("plex.tv client", func(t *testing.T) {
		p := newRecordingProxy(t, `<MediaContainer><SharedServer userID="7" username="alice" accessToken="tok-a"/></MediaContainer>`)
		tv := mustTV(t, masked.NewSecret("admin-token"), WithTVBaseURL("http://127.0.0.1:1"), WithTVProxy(http.ProxyURL(p.url(t))))
		got, err := tv.SharedServers(t.Context(), "m")
		if err != nil {
			t.Fatalf("SharedServers through the proxy: %v", err)
		}
		if len(got) != 1 || got[0].Username != "alice" {
			t.Errorf("SharedServers = %+v, want the proxy's answer", got)
		}
		if seen := p.requests(); len(seen) != 1 || seen[0] != "GET 127.0.0.1:1" {
			t.Errorf("proxy saw %q, want one GET for the address in place of plex.tv", seen)
		}
	})
}

// TestNoProxyWithoutOption pins that the library reads no proxy from the
// environment. net/http caches its environment read once per process, so the
// transport's Proxy field is checked as well as the proxy's silence: an
// earlier test can have cached an empty environment.
func TestNoProxyWithoutOption(t *testing.T) {
	p := newRecordingProxy(t, `{"MediaContainer":{}}`)
	setProxyEnv(t, p.srv.URL)

	t.Run("server client", func(t *testing.T) {
		c, err := New("http://plex.invalid:32400", masked.NewSecret("tok"), WithMaxAttempts(1))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Identity(t.Context()); err == nil {
			t.Error("Identity succeeded against a host that does not resolve")
		}
		if c.BaseTransport().Proxy != nil {
			t.Error("BaseTransport().Proxy is set with no WithProxy")
		}
	})
	t.Run("CA-pinned server client", func(t *testing.T) {
		tlsSrv := httptest.NewTLSServer(http.NotFoundHandler())
		t.Cleanup(tlsSrv.Close)
		pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw})
		c, err := New("https://plex.invalid:32400", masked.NewSecret("tok"), WithCACertPEM(pemBytes), WithMaxAttempts(1))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Identity(t.Context()); err == nil {
			t.Error("Identity succeeded against a host that does not resolve")
		}
		if c.BaseTransport().Proxy != nil {
			t.Error("BaseTransport().Proxy is set with no WithProxy")
		}
	})
	t.Run("plex.tv client", func(t *testing.T) {
		tv := mustTV(t, masked.NewSecret("tok"), WithTVBaseURL("http://127.0.0.1:1"))
		if _, err := tv.SharedServers(t.Context(), "m"); err == nil {
			t.Error("SharedServers succeeded against a host that does not resolve")
		}
		tr, ok := tv.httpClient.Transport.(*http.Transport)
		if !ok {
			t.Fatalf("plex.tv transport = %T, want *http.Transport", tv.httpClient.Transport)
		}
		if tr.Proxy != nil {
			t.Error("plex.tv transport Proxy is set with no WithTVProxy")
		}
	})
	if got := p.requests(); len(got) != 0 {
		t.Errorf("proxy from the environment saw %q, want no request", got)
	}
}

func TestNilProxyBesideACallersClient(t *testing.T) {
	if _, err := New("http://plex:32400", masked.NewSecret("tok"), WithProxy(nil), WithHTTPClient(&http.Client{})); err != nil {
		t.Errorf("New refused a nil WithProxy beside WithHTTPClient: %v", err)
	}
	if _, err := NewTV(masked.NewSecret("tok"), WithTVProxy(nil), WithTVHTTPClient(&http.Client{})); err != nil {
		t.Errorf("NewTV refused a nil WithTVProxy beside WithTVHTTPClient: %v", err)
	}
}
