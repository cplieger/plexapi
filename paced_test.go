package plexapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/masked"
)

type pacedServer struct {
	waitsDone atomic.Int32
	mu        sync.Mutex
	seen      []int32
}

func (s *pacedServer) arrivals() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fmt.Sprint(s.seen)
}

func newPacedServer(t *testing.T, codes ...int) (*pacedServer, string) {
	t.Helper()
	s := &pacedServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.seen = append(s.seen, s.waitsDone.Load())
		i := len(s.seen) - 1
		s.mu.Unlock()
		switch {
		case i < len(codes):
			w.WriteHeader(codes[i])
		case r.URL.Path == "/moved":
			http.Redirect(w, r, "/identity", http.StatusFound)
		default:
			_, _ = w.Write([]byte(`{"MediaContainer":{"size":0}}`))
		}
	}))
	t.Cleanup(srv.Close)
	return s, srv.URL
}

func newPacedClient(t *testing.T, url string, opts ...Option) *Client {
	t.Helper()
	c, err := New(url, masked.NewSecret("tok"), append([]Option{WithBaseDelay(time.Millisecond)}, opts...)...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestPacedWaitsBeforeEveryAttempt(t *testing.T) {
	s, url := newPacedServer(t, http.StatusServiceUnavailable, http.StatusServiceUnavailable)
	c := newPacedClient(t, url)
	if err := c.Get(Paced(t.Context(), func(context.Context) { s.waitsDone.Add(1) }), "/identity", nil); err != nil {
		t.Fatalf("Get after two 503s = %v, want nil", err)
	}
	if got, want := s.arrivals(), "[1 2 3]"; got != want {
		t.Errorf("waits returned at each attempt's arrival = %s, want %s (each of three attempts after its own wait)", got, want)
	}
}

func TestPacedHeldWaitSendsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var sends atomic.Int32
		hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			sends.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
		})}
		c := newPacedClient(t, "http://127.0.0.1:32400", WithHTTPClient(hc))
		entered, release := make(chan struct{}), make(chan struct{})
		done := make(chan error, 1)
		go func() {
			done <- c.Get(Paced(t.Context(), func(context.Context) { close(entered); <-release }), "/identity", nil)
		}()
		synctest.Wait()
		select {
		case <-entered:
		default:
			t.Error("the wait was not entered")
		}
		if n := sends.Load(); n != 0 {
			t.Errorf("sends while the wait is held = %d, want 0", n)
		}
		close(release)
		if err := <-done; err != nil || sends.Load() != 1 {
			t.Errorf("Get once the wait returned = %v after %d sends, want nil after 1", err, sends.Load())
		}
	})
}

// TestPacedNoTransportIsAnError swaps http.DefaultTransport, so it must never
// call t.Parallel.
func TestPacedNoTransportIsAnError(t *testing.T) {
	s, url := newPacedServer(t)
	c := newPacedClient(t, url, WithHTTPClient(&http.Client{}))
	saved := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = saved })
	http.DefaultTransport = nil
	err := c.Get(t.Context(), "/identity", nil)
	http.DefaultTransport = saved
	if want := "plexapi: GET /identity: " + errNoTransport.Error(); err == nil || err.Error() != want || !errors.Is(err, errNoTransport) {
		t.Fatalf("Get with no Transport and a nil http.DefaultTransport = %v, want %q", err, want)
	}
	if got := s.arrivals(); got != "[]" {
		t.Errorf("arrivals = %s, want none", got)
	}
	if err := c.Get(t.Context(), "/identity", nil); err != nil || s.arrivals() != "[0]" {
		t.Errorf("Get once http.DefaultTransport is back = %v with arrivals %s, want nil and [0] (the default is read at each call)", err, s.arrivals())
	}

	waits := 0
	body := &closeRecorder{}
	req, err := http.NewRequestWithContext(Paced(t.Context(), func(context.Context) { waits++ }), http.MethodPut, url, body)
	if err != nil {
		t.Fatal(err)
	}
	http.DefaultTransport = nil
	resp, err := pacedTransport{}.RoundTrip(req)
	http.DefaultTransport = saved
	if resp != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, errNoTransport) || waits != 0 || !body.closed {
		t.Errorf("RoundTrip with no transport = %v after %d waits, body closed %v; want errNoTransport, no wait and the body closed", err, waits, body.closed)
	}
}

type closeRecorder struct{ closed bool }

func (*closeRecorder) Read([]byte) (int, error) { return 0, io.EOF }

func (b *closeRecorder) Close() error { b.closed = true; return nil }

func TestPacedContextEndingInTheWaitSendsNothingMore(t *testing.T) {
	for _, tc := range []struct {
		name  string
		codes []int
		endAt int
		want  string
	}{
		{"at the first wait", nil, 1, "[]"},
		{"at the wait after a retry backoff", []int{http.StatusServiceUnavailable}, 2, "[0]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, url := newPacedServer(t, tc.codes...)
			c := newPacedClient(t, url)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stop := make(chan struct{})
			t.Cleanup(func() { close(stop) })
			entered := make(chan struct{})
			var calls atomic.Int32
			wait := func(ctx context.Context) {
				if calls.Add(1) == int32(tc.endAt) {
					close(entered)
					select {
					case <-ctx.Done():
					case <-stop:
					}
				}
			}
			done := make(chan error, 1)
			go func() { done <- c.Get(Paced(ctx, wait), "/identity", nil) }()
			select {
			case <-entered:
			case err := <-done:
				t.Fatalf("Get = %v without reaching wait %d", err, tc.endAt)
			case <-time.After(10 * time.Second):
				t.Fatalf("Get reached no wait %d within 10s", tc.endAt)
			}
			cancel()
			var err error
			select {
			case err = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("Get did not return within 10s after its context ended in the wait")
			}
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Get whose context ended in wait %d = %v, want context.Canceled", tc.endAt, err)
			}
			if got := s.arrivals(); got != tc.want {
				t.Errorf("arrivals = %s, want %s (none after the context ended)", got, tc.want)
			}
			if n := calls.Load(); n != int32(tc.endAt) {
				t.Errorf("waits = %d, want %d (no attempt after the context ended)", n, tc.endAt)
			}
		})
	}
}

func TestPacedNearestWaitDecides(t *testing.T) {
	s, url := newPacedServer(t)
	c := newPacedClient(t, url)
	outer := func(context.Context) { t.Error("the outer wait ran under a nearer Paced") }
	inner := 0
	cases := []struct {
		name      string
		pace      func(context.Context) context.Context
		wantInner int
	}{
		{"no Paced", func(ctx context.Context) context.Context { return ctx }, 0},
		{"Paced with nil", func(ctx context.Context) context.Context { return Paced(ctx, nil) }, 0},
		{"nil replaces an outer wait", func(ctx context.Context) context.Context { return Paced(Paced(ctx, outer), nil) }, 0},
		{"the inner wait alone runs", func(ctx context.Context) context.Context {
			return Paced(Paced(ctx, outer), func(context.Context) { inner++ })
		}, 1},
	}
	for _, tc := range cases {
		inner = 0
		if err := c.Get(tc.pace(t.Context()), "/identity", nil); err != nil {
			t.Errorf("%s: Get = %v, want nil", tc.name, err)
		}
		if inner != tc.wantInner {
			t.Errorf("%s: inner waits = %d, want %d", tc.name, inner, tc.wantInner)
		}
	}
	if got, want := s.arrivals(), "[0 0 0 0]"; got != want {
		t.Errorf("arrivals = %s, want %s (each sent once)", got, want)
	}
}

func TestPacedWithHTTPClientPacesEachHopOfACopy(t *testing.T) {
	hc := &http.Client{}
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/identity", "[1]"},
		{"/moved", "[1 2]"},
	} {
		s, url := newPacedServer(t)
		c := newPacedClient(t, url, WithHTTPClient(hc))
		if err := c.Get(Paced(t.Context(), func(context.Context) { s.waitsDone.Add(1) }), tc.path, nil); err != nil {
			t.Fatalf("Get %s = %v, want nil", tc.path, err)
		}
		if got := s.arrivals(); got != tc.want {
			t.Errorf("Get %s: waits returned at each hop's arrival = %s, want %s (each hop after its own wait)", tc.path, got, tc.want)
		}
		if c.RedirectPolicy() != nil {
			t.Error("RedirectPolicy() = a policy, want the supplied client's nil CheckRedirect")
		}
	}
	if hc.Transport != nil || hc.CheckRedirect != nil {
		t.Errorf("the supplied client changed: Transport %v, CheckRedirect set %v", hc.Transport, hc.CheckRedirect != nil)
	}
}

// net/http's own transport checks the context before it sends, which would
// hide a wrapper that forgot its check, so this transport never reads it.
func TestPacedEndedContextNeverReachesTheTransport(t *testing.T) {
	var calls atomic.Int32
	hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
	})}
	c := newPacedClient(t, "http://127.0.0.1:32400", WithHTTPClient(hc))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := c.Get(Paced(ctx, func(context.Context) { cancel() }), "/identity", nil)
	if !errors.Is(err, context.Canceled) || calls.Load() != 0 {
		t.Errorf("Get whose context ended in the wait = %v after %d transport calls, want context.Canceled after none", err, calls.Load())
	}
}
