package plexapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/httpclient/v2"
)

// Each case is one call against a server that answers this way.
func TestKindOf(t *testing.T) {
	read := func(c *Client) error { _, err := c.Metadata(t.Context(), "1"); return err }
	list := func(c *Client) error { _, err := c.SectionItems(t.Context(), "1"); return err }
	track := func(c *Client) error { return c.SetAudioStream(t.Context(), StreamSelection{PartID: 1, StreamID: 2}) }
	refresh := func(c *Client) error { return c.RefreshMetadata(t.Context(), "1") }
	route := func(c *Client) error { return c.Get(t.Context(), "/statistics", nil) }
	raw := func(c *Client) error { _, err := c.FetchMetadata[Item](t.Context(), RawPath("/x")); return err }
	guid := func(c *Client) error { _, err := c.ShowForEpisodeGUID(t.Context(), "plex://episode/1"); return err }
	for name, tc := range map[string]struct {
		call func(*Client) error
		body string
		code int
		plex bool // the answer has Plex's header
		want ErrorKind
	}{
		"200":                                      {read, `{"MediaContainer":{"Metadata":[{"ratingKey":"1"}]}}`, 200, true, KindUnknown},
		"401":                                      {read, "", 401, true, KindUnauthorized},
		"403":                                      {read, "", 403, true, KindForbidden},
		"429":                                      {read, "", 429, true, KindRateLimited},
		"503":                                      {read, "", 503, true, KindTransient},
		"400":                                      {read, "", 400, true, KindRefused},
		"300":                                      {read, "", 300, false, KindRedirect},
		"302":                                      {read, "", 302, false, KindRedirect},
		"304":                                      {read, "", 304, false, KindRefused},
		"Plex's 404 for an item":                   {read, "", 404, true, KindNotFound},
		"another server's 404":                     {read, "", 404, false, KindNotAPI},
		"Plex's 404 for a route":                   {route, "", 404, true, KindUnsupported},
		"Plex's 404 for a path of the caller":      {raw, "", 404, true, KindRefused},
		"a web page":                               {read, "<html>", 200, false, KindNotAPI},
		"JSON of another service":                  {read, `{"a":1}`, 200, false, KindNotAPI},
		"an answer without the asked key":          {read, `{"MediaContainer":{}}`, 200, true, KindBadAnswer},
		"JSON cut in the middle":                   {read, `{"MediaContainer":{"Meta`, 200, true, KindBadAnswer},
		"JSON damaged in the middle":               {read, `{"MediaContainer":{]}`, 200, true, KindBadAnswer},
		"a field of another type":                  {read, `{"MediaContainer":{"Metadata":[{"title":1}]}}`, 200, true, KindBadAnswer},
		"an answer over the cap":                   {read, strings.Repeat(" ", 2000), 200, true, KindBadAnswer},
		"a list that lacks its rows":               {list, `{"MediaContainer":{"totalSize":3}}`, 200, true, KindBadAnswer},
		"one episode in two shows":                 {guid, `{"MediaContainer":{"Metadata":[{"grandparentRatingKey":"1"},{"grandparentRatingKey":"2"}]}}`, 200, true, KindBadAnswer},
		"a track change with 401":                  {track, "", 401, true, KindUnauthorized},
		"a track change with 503":                  {track, "", 503, true, KindTransient},
		"a track change with a proxy's 502":        {track, "", 502, false, KindOutcomeUnknown},
		"a track change with a proxy's 504":        {track, "", 504, false, KindOutcomeUnknown},
		"a track change with a sign-in page":       {track, "<html>", 200, false, KindOutcomeUnknown},
		"a track change with 300":                  {track, "", 300, false, KindRedirect},
		"a refresh with a proxy's 524":             {refresh, "", 524, false, KindOutcomeUnknown},
		"a track change with Plex's 404":           {track, "", 404, true, KindNotFound},
		"a refresh with a proxy's 504":             {refresh, "", 504, false, KindOutcomeUnknown},
		"a track change that cannot exist":         {func(c *Client) error { return c.SetAudioStream(t.Context(), StreamSelection{}) }, "", 200, true, KindUnknown},
		"a read whose connection broke":            {read, "", 0, true, KindNoAnswer},
		"a track change whose connection broke":    {track, "", 0, true, KindOutcomeUnknown},
		"an answer whose connection broke halfway": {read, `{"MediaContainer":`, -1, true, KindNoAnswer},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.plex {
					w.Header().Set(plexProtocolHeader, "1.0")
				}
				switch tc.code {
				case 0:
					panic(http.ErrAbortHandler)
				case -1:
					w.Header().Set("Content-Length", "100")
				default:
					w.WriteHeader(tc.code)
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			c, err := New(srv.URL, masked.NewSecret("test-token"), WithMaxAttempts(1), WithMaxBodyBytes(1000))
			if err != nil {
				t.Fatal(err)
			}
			err = tc.call(c)
			if got := KindOf(err); got != tc.want {
				t.Errorf("KindOf(%v) = %v, want %v", err, got, tc.want)
			}
			if err != nil && !strings.HasPrefix(err.Error(), "plexapi: ") {
				t.Errorf("the text %q does not begin with plexapi", err)
			}
		})
	}
}

func TestKindOfWithoutAnAnswer(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	c, err := New(srv.URL, masked.NewSecret("test-token"), WithMaxAttempts(1))
	if err != nil {
		t.Fatal(err)
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	late, cancel := context.WithTimeout(t.Context(), 0)
	defer cancel()
	for name, tc := range map[string]struct {
		call func() error
		want ErrorKind
	}{
		"a read that nobody accepts":         {func() error { _, err := c.Identity(t.Context()); return err }, KindNoAnswer},
		"a track change that nobody accepts": {func() error { return c.DisableSubtitles(t.Context(), 1) }, KindNotSent},
		"a track change to a server whose certificate nobody trusts": {func() error {
			srv := httptest.NewTLSServer(http.NotFoundHandler())
			defer srv.Close()
			c, err := New(srv.URL, masked.NewSecret("test-token"))
			if err != nil {
				return err
			}
			return c.DisableSubtitles(t.Context(), 1)
		}, KindNotSent},
		"a track change of an app's own client that nobody accepts": {func() error {
			c, err := New(srv.URL, masked.NewSecret("test-token"), WithHTTPClient(&http.Client{}))
			if err != nil {
				return err
			}
			return c.DisableSubtitles(t.Context(), 1)
		}, KindNotSent},
		"a canceled read":                {func() error { _, err := c.Identity(ended); return err }, KindCanceled},
		"a canceled track change":        {func() error { return c.DisableSubtitles(ended, 1) }, KindNotSent},
		"a read past its deadline":       {func() error { _, err := c.Identity(late); return err }, KindNoAnswer},
		"a context that ended by itself": {func() error { return context.Canceled }, KindCanceled},
		"a deadline of another package":  {func() error { return context.DeadlineExceeded }, KindNoAnswer},
		"an error of another package":    {func() error { return errors.New("other") }, KindUnknown},
		"a wrapped error":                {func() error { return fmt.Errorf("x: %w", &ResponseTooLargeError{}) }, KindBadAnswer},
	} {
		t.Run(name, func(t *testing.T) {
			if err := tc.call(); KindOf(err) != tc.want {
				t.Errorf("KindOf(%v) = %v, want %v", err, KindOf(err), tc.want)
			}
		})
	}
}

// A caller can end its context with another call's error, which net/http hands over as
// this call's own.
func TestKindOfACallEndedWithAnotherError(t *testing.T) {
	for name, tc := range map[string]struct {
		call func(context.Context, *Client) error
		want ErrorKind
	}{
		"a read":         {func(ctx context.Context, c *Client) error { _, err := c.Sections(ctx); return err }, KindCanceled},
		"a track change": {func(ctx context.Context, c *Client) error { return c.DisableSubtitles(ctx, 1) }, KindOutcomeUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, end := context.WithCancelCause(t.Context())
			srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				end(errors.Join(&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, &StatusError{Code: 401}, &json.UnmarshalTypeError{}))
				<-r.Context().Done()
			}))
			defer srv.Close()
			if err := tc.call(ctx, newTestClient(t, srv)); KindOf(err) != tc.want || !errors.Is(err, context.Canceled) || IsConfigError(err) {
				t.Errorf("KindOf(%v) = %v, want %v and context.Canceled alone", err, KindOf(err), tc.want)
			}
		})
	}
}

// TestKindOfAnEndedWithTimeout: the transport has the write when the limit ends it.
func TestKindOfAnEndedWithTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		waits := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			<-req.Context().Done()
			return nil, req.Context().Err()
		})
		c, err := New("http://plex.test:32400", masked.NewSecret("test-token"), WithTimeout(20*time.Millisecond), WithHTTPClient(&http.Client{Transport: waits}))
		if err != nil {
			t.Fatal(err)
		}
		err = c.RefreshMetadata(t.Context(), "1")
		if KindOf(err) != KindOutcomeUnknown || !strings.HasPrefix(err.Error(), "plexapi: PUT ") || !httpclient.IsAttemptTimeout(err) {
			t.Errorf("err = %v, kind %v, attempt timeout %v", err, KindOf(err), httpclient.IsAttemptTimeout(err))
		}
	})
}

// TestKindOfAWriteEndedInTheWait: nothing left, over a transport of one's own too.
func TestKindOfAWriteEndedInTheWait(t *testing.T) {
	sent := roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Error("the write reached the transport")
		return nil, errors.New("sent")
	})
	for name, opts := range map[string][]Option{"built-in transport": nil, "own transport": {WithHTTPClient(&http.Client{Transport: sent})}} {
		t.Run(name, func(t *testing.T) {
			c, err := New("http://127.0.0.1:1", masked.NewSecret("test-token"), opts...)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			err = c.DisableSubtitles(Paced(ctx, func(context.Context) { cancel() }), 1)
			if KindOf(err) != KindNotSent || !errors.Is(err, context.Canceled) {
				t.Errorf("err = %v, kind %v, want %v and context.Canceled", err, KindOf(err), KindNotSent)
			}
		})
	}
}

func TestKindOfPlexTV(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		code int
		want ErrorKind
	}{
		"404":           {"", 404, KindRefused},
		"401":           {"", 401, KindUnauthorized},
		"a broken page": {"<MediaContainer", 200, KindBadAnswer},
		"another page":  {"<html/>", 200, KindBadAnswer},
		"a broken line": {"", 0, KindNoAnswer},
		"too large":     {strings.Repeat(" ", DefaultMaxBodyBytes+1), 200, KindBadAnswer},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.code == 0 {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			tv, err := NewTV(masked.NewSecret("test-token"), WithTVBaseURL(srv.URL))
			if err != nil {
				t.Fatal(err)
			}
			_, err = tv.SharedServers(t.Context(), "abc")
			if KindOf(err) != tc.want || !strings.HasPrefix(err.Error(), "plexapi: ") {
				t.Errorf("KindOf(%v) = %v, want %v", err, KindOf(err), tc.want)
			}
		})
	}
}

func TestErrorKindString(t *testing.T) {
	seen := map[string]bool{}
	for k := KindUnknown; k <= KindNoAnswer; k++ {
		if w := k.String(); w == "" || seen[w] {
			t.Errorf("kind %d has the word %q, want one of its own", int(k), w)
		} else {
			seen[w] = true
		}
	}
	for k, want := range map[ErrorKind]string{KindUnknown: "unknown", -1: "ErrorKind(-1)", ErrorKind(len(kindWords)): fmt.Sprintf("ErrorKind(%d)", len(kindWords))} {
		if got := k.String(); got != want {
			t.Errorf("String() = %q, want %q", got, want)
		}
	}
	if got := ErrorKind(99).String(); got != "ErrorKind(99)" {
		t.Errorf("ErrorKind(99) = %q", got)
	}
}

func TestErrConfigIsNewsAlone(t *testing.T) {
	token := masked.NewSecret("test-token")
	for name, build := range map[string]func() error{
		"the address": func() error { _, err := New("plex", token); return err },
		"the CA":      func() error { _, err := New("https://plex.example", token, WithCACertPEM([]byte("x"))); return err },
		"plex.tv": func() error {
			_, err := NewTV(token, WithTVHTTPClient(http.DefaultClient), WithTVProxy(http.ProxyFromEnvironment))
			return err
		},
	} {
		if err := build(); !errors.Is(err, ErrConfig) || !IsInputError(err) {
			t.Errorf("%s: %v does not match ErrConfig", name, err)
		}
	}
	c, err := New("https://plex.example", token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Metadata(t.Context(), "no key"); !IsInputError(err) || errors.Is(err, ErrConfig) {
		t.Errorf("a refused key = %v, want an *InputError that is not New's", err)
	}
}
