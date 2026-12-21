package plextest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
)

// These pin each of serve's two guards for a client that goes away, which
// the public doors cannot tell apart: either one alone keeps a request
// from claiming an answer after its client left.

func request(ctx context.Context) *http.Request {
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	r.Header.Set("X-Plex-Token", Token)
	return r
}

func TestHeldHandlerEndsWithItsClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(t)
		release := s.Hang("GET /")
		ctx, cancel := context.WithCancel(t.Context())
		exited := make(chan struct{})
		go func() {
			s.serve(httptest.NewRecorder(), request(ctx))
			close(exited)
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case <-exited:
		default:
			t.Error("a held handler outlived its client until release")
		}
		// Released before cleanup, so a handler still held ends on its
		// context, not in cleanup's abort outside net/http.
		release()
		<-exited
	})
}

func TestGoneClientClaimsNothing(t *testing.T) {
	s := New(t)
	s.Queue("GET /", Answer{Body: "kept"})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s.serve(httptest.NewRecorder(), request(ctx))
	rec := httptest.NewRecorder()
	s.serve(rec, request(t.Context()))
	if rec.Body.String() != "kept" {
		t.Errorf("after a gone client's request = %d %q, want the queued answer intact", rec.Code, rec.Body.String())
	}
}
