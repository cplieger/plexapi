package plexapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/masked"
)

// newStatusServer answers each request with the next status of codes, then
// 200, and counts the requests it received.
func newStatusServer(t *testing.T, codes ...int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if i := int(n.Add(1)) - 1; i < len(codes) {
			w.WriteHeader(codes[i])
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"MediaContainer":{"size":0}}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &n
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
	srv, sent := newStatusServer(t, http.StatusServiceUnavailable, http.StatusServiceUnavailable)
	c := newPacedClient(t, srv.URL)
	var sentAtWait []int32
	wait := func(context.Context) { sentAtWait = append(sentAtWait, sent.Load()) }
	if err := c.Get(Paced(t.Context(), wait), "/identity", nil); err != nil {
		t.Fatalf("Get after two 503s = %v, want nil", err)
	}
	if got, want := len(sentAtWait), 3; got != want {
		t.Fatalf("waits = %d, want %d (one per attempt of a request sent three times)", got, want)
	}
	for i, n := range sentAtWait {
		if n != int32(i) {
			t.Errorf("requests already sent at wait %d = %d, want %d (each wait right before its attempt)", i, n, i)
		}
	}
}

func TestPacedContextEndingInTheWaitSendsNothingMore(t *testing.T) {
	for _, tc := range []struct {
		name     string
		codes    []int
		endAt    int
		wantSent int32
	}{
		{"at the first wait", nil, 1, 0},
		{"at the wait after a retry backoff", []int{http.StatusServiceUnavailable}, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, sent := newStatusServer(t, tc.codes...)
			c := newPacedClient(t, srv.URL)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			entered := make(chan struct{})
			calls := 0
			wait := func(ctx context.Context) {
				if calls++; calls == tc.endAt {
					entered <- struct{}{}
					<-ctx.Done()
				}
			}
			done := make(chan error, 1)
			go func() { done <- c.Get(Paced(ctx, wait), "/identity", nil) }()
			select {
			case <-entered:
			case err := <-done:
				t.Fatalf("Get = %v without reaching wait %d", err, tc.endAt)
			}
			cancel()
			err := <-done
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Get whose context ended in wait %d = %v, want context.Canceled", tc.endAt, err)
			}
			if n := sent.Load(); n != tc.wantSent {
				t.Errorf("requests sent = %d, want %d (none after the context ended)", n, tc.wantSent)
			}
			if calls != tc.endAt {
				t.Errorf("waits = %d, want %d (no attempt after the context ended)", calls, tc.endAt)
			}
		})
	}
}

func TestPacedNearestWaitDecides(t *testing.T) {
	srv, sent := newStatusServer(t)
	c := newPacedClient(t, srv.URL)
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
	if n := sent.Load(); n != int32(len(cases)) {
		t.Errorf("requests sent = %d, want %d (each sent once)", n, len(cases))
	}
}

// A supplied client is paced on each call to its transport, a redirect hop
// included, through a copy: the caller's client keeps its own fields.
func TestPacedWithHTTPClientPacesEachHopOfACopy(t *testing.T) {
	var hops atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops.Add(1)
		if r.URL.Path == "/moved" {
			http.Redirect(w, r, "/identity", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte(`{"MediaContainer":{"size":0}}`))
	}))
	t.Cleanup(srv.Close)
	hc := &http.Client{}
	c := newPacedClient(t, srv.URL, WithHTTPClient(hc))
	for _, tc := range []struct {
		path      string
		wantWaits int
	}{
		{"/identity", 1},
		{"/moved", 2},
	} {
		hops.Store(0)
		waits := 0
		if err := c.Get(Paced(t.Context(), func(context.Context) { waits++ }), tc.path, nil); err != nil {
			t.Fatalf("Get %s = %v, want nil", tc.path, err)
		}
		if waits != tc.wantWaits || hops.Load() != int32(tc.wantWaits) {
			t.Errorf("Get %s: waits %d over %d hops, want %d of each", tc.path, waits, hops.Load(), tc.wantWaits)
		}
	}
	if hc.Transport != nil || hc.CheckRedirect != nil {
		t.Errorf("the supplied client changed: Transport %v, CheckRedirect set %v", hc.Transport, hc.CheckRedirect != nil)
	}
	if c.RedirectPolicy() != nil {
		t.Error("RedirectPolicy() = a policy, want the supplied client's nil CheckRedirect")
	}
}

// A supplied transport that never reads the context is not called once the
// context ended in the wait.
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
