package plexapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A part or stream number that cannot exist is refused before anything is sent.
func TestImpossibleStreamSelectionSendsNothing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("sent %s %s", r.Method, r.URL)
	}))
	defer srv.Close()
	c := newTestClient(t, srv)
	for name, call := range map[string]func(context.Context) error{
		"audio of part 0": func(ctx context.Context) error { return c.SetAudioStream(ctx, StreamSelection{StreamID: 5}) },
		"audio stream 0":  func(ctx context.Context) error { return c.SetAudioStream(ctx, StreamSelection{PartID: 5}) },
		"audio stream -1": func(ctx context.Context) error {
			return c.SetAudioStream(ctx, StreamSelection{PartID: 5, StreamID: -1})
		},
		"subtitle of part -1": func(ctx context.Context) error {
			return c.SetSubtitleStream(ctx, StreamSelection{PartID: -1, StreamID: 5})
		},
		"subtitle stream -1": func(ctx context.Context) error {
			return c.SetSubtitleStream(ctx, StreamSelection{PartID: 5, StreamID: -1})
		},
		"no subtitles for a part 0": func(ctx context.Context) error { return c.DisableSubtitles(ctx, 0) },
	} {
		if _, ok := errors.AsType[*InputError](call(t.Context())); !ok {
			t.Errorf("%s: no *InputError", name)
		}
	}
}
