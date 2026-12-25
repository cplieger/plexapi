package plexapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/cplieger/go/core/masked"
)

// pacedServer answers fails times with a 503 and keeps how many waits were over
// when each request came.
func pacedServer(t *testing.T, fails int) (c *Client, waited *atomic.Int32, arrivals func() string) {
	t.Helper()
	waited = &atomic.Int32{}
	var came []int32
	srv, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		came = append(came, waited.Load())
		if len(came) <= fails {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"MediaContainer":{"size":0,"totalSize":0}}`))
	})
	return newTestClient(t, srv), waited, func() string { return fmt.Sprint(came) }
}

func TestPacedWaitsBeforeEveryTry(t *testing.T) {
	c, waited, arrivals := pacedServer(t, 2)
	if _, err := c.Sessions(Paced(t.Context(), func(context.Context) { waited.Add(1) })); err != nil {
		t.Fatal(err)
	}
	if got, want := arrivals(), "[1 2 3]"; got != want {
		t.Errorf("waits over at each arrival = %s, want %s", got, want)
	}
}

func TestPacedWaitsBeforeEveryPage(t *testing.T) {
	for name, walk := range map[string]func(context.Context, *Client) int{
		"section": func(ctx context.Context, c *Client) int {
			keys, _ := collectItems(c.WalkSectionItems(ctx, "2", 0, Page{Size: 3}))
			return len(keys)
		},
		"history": func(ctx context.Context, c *Client) int {
			keys, _ := collectHistory(c.WalkHistory(ctx, 0, Page{Size: 3}))
			return len(keys)
		},
	} {
		c, ps := newPageServer(t, capped(5, false, false))
		var sent []int
		n := walk(Paced(t.Context(), func(context.Context) { sent = append(sent, len(ps.recorded())) }), c)
		for i := range sent {
			if sent[i] != i {
				t.Errorf("%s: requests sent at each wait = %v, want one more each time", name, sent)
				break
			}
		}
		if n != 5 || len(sent) != len(ps.recorded()) {
			t.Errorf("%s: %d rows, %d waits for %d requests; want 5 and a wait for each", name, n, len(sent), len(ps.recorded()))
		}
	}
}

func TestPacedHeldWaitSendsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var sent atomic.Int32
		c, err := New("http://plex.test", masked.NewSecret("t"), &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			sent.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
		})})
		if err != nil {
			t.Fatal(err)
		}
		release, done := make(chan struct{}), make(chan error)
		go func() {
			done <- c.RefreshMetadata(Paced(t.Context(), func(context.Context) { <-release }), "1")
		}()
		synctest.Wait()
		if n := sent.Load(); n != 0 {
			t.Errorf("%d requests while the wait is held, want none", n)
		}
		close(release)
		if err := <-done; err != nil || sent.Load() != 1 {
			t.Errorf("%v after %d requests, want nil after 1", err, sent.Load())
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPacedContextEndingInTheWaitSendsNoMore(t *testing.T) {
	for _, tc := range []struct {
		fails int
		endAt int32
		want  string
	}{{0, 1, "[]"}, {1, 2, "[1]"}} {
		c, waited, arrivals := pacedServer(t, tc.fails)
		ctx, cancel := context.WithCancel(t.Context())
		_, err := c.Sessions(Paced(ctx, func(context.Context) {
			if waited.Add(1) == tc.endAt {
				cancel()
			}
		}))
		cancel()
		if !errors.Is(err, context.Canceled) || arrivals() != tc.want || waited.Load() != tc.endAt {
			t.Errorf("ended in wait %d: %v, arrivals %s after %d waits; want context.Canceled and %s", tc.endAt, err, arrivals(), waited.Load(), tc.want)
		}
	}
}

func TestPacedNearestWaitDecides(t *testing.T) {
	c, _, _ := pacedServer(t, 0)
	outer := Paced(t.Context(), func(context.Context) { t.Error("the outer wait ran under a nearer one") })
	inner := 0
	for _, ctx := range []context.Context{Paced(outer, nil), Paced(outer, func(context.Context) { inner++ })} {
		if _, err := c.Sessions(ctx); err != nil {
			t.Error(err)
		}
	}
	if inner != 1 {
		t.Errorf("the inner wait ran %d times, want once", inner)
	}
}
