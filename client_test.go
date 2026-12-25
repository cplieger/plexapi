package plexapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/outbound/httpclient"
	"github.com/cplieger/go/outbound/rest"
)

const testToken = "tok-4242-secret"

func newTestClient(t *testing.T, srv *httptest.Server, opts ...httpclient.Option) *Client {
	t.Helper()
	c, err := New(srv.URL, masked.NewSecret(testToken), srv.Client(), append([]httpclient.Option{httpclient.WithBaseDelay(1)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// seen is what a server was asked.
type seen struct {
	mu     sync.Mutex
	lines  []string
	tokens []string
}

func (s *seen) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.lines)
}

// serve answers every request with h and keeps what was asked.
func serve(t *testing.T, h http.HandlerFunc) (*httptest.Server, *seen) {
	t.Helper()
	s := &seen{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.lines = append(s.lines, r.Method+" "+r.RequestURI)
		s.tokens = append(s.tokens, r.Header.Get("X-Plex-Token"))
		s.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, s
}

func answer(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

// statusOf is the status err holds, 0 if none.
func statusOf(err error) int {
	if se, ok := errors.AsType[*httpclient.StatusError](err); ok {
		return se.Code
	}
	return 0
}

type call func(context.Context, *Client) error

// path is a FetchMetadata of what a path builder gave.
func path(p Path, err error) call {
	return func(ctx context.Context, c *Client) error {
		if err != nil {
			return err
		}
		_, err := c.FetchMetadata[Item](ctx, p)
		return err
	}
}

func drain[T any](seq func(func(T, error) bool)) error {
	for _, err := range seq {
		if err != nil {
			return err
		}
	}
	return nil
}

// The reads by what they ask for: a route, which a server may not serve, or an
// item or a section, which it may not hold.
var (
	routeReads = map[string]call{
		"Identity":            func(ctx context.Context, c *Client) error { _, err := c.Identity(ctx); return err },
		"AdminAccount":        func(ctx context.Context, c *Client) error { _, err := c.AdminAccount(ctx); return err },
		"Providers":           func(ctx context.Context, c *Client) error { _, err := c.Providers(ctx); return err },
		"StatisticsResources": func(ctx context.Context, c *Client) error { _, err := c.StatisticsResources(ctx, 6); return err },
		"StatisticsBandwidth": func(ctx context.Context, c *Client) error { _, err := c.StatisticsBandwidth(ctx, 6); return err },
		"Activities":          func(ctx context.Context, c *Client) error { _, err := c.Activities(ctx); return err },
		"UpdateStatus":        func(ctx context.Context, c *Client) error { _, err := c.UpdateStatus(ctx); return err },
		"Sections":            func(ctx context.Context, c *Client) error { _, err := c.Sections(ctx); return err },
		"Sessions":            func(ctx context.Context, c *Client) error { _, err := c.Sessions(ctx); return err },
		"WalkHistory":         func(ctx context.Context, c *Client) error { return drain(c.WalkHistory(ctx, 5, Page{Size: 2})) },
		"ShowForEpisodeGUID": func(ctx context.Context, c *Client) error {
			_, err := c.ShowForEpisodeGUID(ctx, "plex://episode/guid-4242")
			return err
		},
		"GetInto": func(ctx context.Context, c *Client) error {
			var out MC[struct{}]
			return c.GetInto(ctx, "/:/prefs", &out)
		},
		"HistoryPath":  path(HistoryPath(5), nil),
		"SessionsPath": path(SessionsPath(), nil),
	}
	objectReads = map[string]call{
		"Metadata":     func(ctx context.Context, c *Client) error { _, err := c.Metadata(ctx, "4242"); return err },
		"SectionItems": func(ctx context.Context, c *Client) error { _, err := c.SectionItems(ctx, "4242"); return err },
		"WalkSectionItems": func(ctx context.Context, c *Client) error {
			return drain(c.WalkSectionItems(ctx, "4242", 0, Page{Size: 2}))
		},
		"CountSectionItems": func(ctx context.Context, c *Client) error { _, err := c.CountSectionItems(ctx, "4242", 1); return err },
		"ItemsByFile": func(ctx context.Context, c *Client) error {
			_, err := c.ItemsByFile(ctx, "4242", MetadataTypeMovie, "/movies/file-4242.mkv")
			return err
		},
		"RecentlyAddedPath": path(RecentlyAddedPath("4242", MetadataTypeEpisode, 5)),
		"ChildrenPath":      path(ChildrenPath("4242")),
		"AllLeavesPath":     path(AllLeavesPath("4242")),
	}
	writes = map[string]call{
		"RefreshMetadata": func(ctx context.Context, c *Client) error { return c.RefreshMetadata(ctx, "4242") },
		"SetAudioStream": func(ctx context.Context, c *Client) error {
			return c.SetAudioStream(ctx, StreamSelection{PartID: 4242, StreamID: 1})
		},
		"SetSubtitleStream": func(ctx context.Context, c *Client) error {
			return c.SetSubtitleStream(ctx, StreamSelection{PartID: 4242, StreamID: 1})
		},
	}
)

// each runs fn for every call of the groups.
func each(t *testing.T, fn func(*testing.T, string, call), groups ...map[string]call) {
	t.Helper()
	for _, g := range groups {
		for name, c := range g {
			t.Run(name, func(t *testing.T) { fn(t, name, c) })
		}
	}
}

func TestNewRefuses(t *testing.T) {
	good := masked.NewSecret(testToken)
	for _, address := range []string{"", "plex:32400", "ftp://plex.example", "http://", "http://user:pass-4242@plex.example", "http://plex.example/?X-Plex-Token=t-4242"} {
		if c, err := New(address, good, http.DefaultClient); c != nil || !errors.Is(err, rest.ErrAddress) || strings.Contains(err.Error(), "4242") {
			t.Errorf("New(%q) = %v, want ErrAddress without the address", address, err)
		}
	}
	c, err := New("http://plex.example", good, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"", "t-4242 ", "t-4242\n", "t-4242\x7f", "t-4242\u00e9"} {
		secret := masked.NewSecret(token)
		_, errNew := New("http://plex.example", secret, http.DefaultClient)
		_, errUser := c.ForToken(secret)
		_, errTV := NewTV(secret, http.DefaultClient)
		for _, err := range []error{errNew, errUser, errTV} {
			if !errors.Is(err, ErrKey) || strings.Contains(err.Error(), "4242") {
				t.Errorf("token %q: %v, want ErrKey without the token", token, err)
			}
		}
	}
}

func TestUnencrypted(t *testing.T) {
	for address, want := range map[string]bool{"http://plex.example": true, "http://plex:32400": false, "https://plex.example": false} {
		if c, err := New(address, masked.NewSecret("t"), http.DefaultClient); err != nil || c.Unencrypted() != want {
			t.Errorf("%s: Unencrypted is not %v, %v", address, want, err)
		}
	}
}

// Every call goes below the address, with the token in the header alone.
func TestTokenTravelsInTheHeaderAlone(t *testing.T) {
	each(t, func(t *testing.T, _ string, do call) {
		srv, s := serve(t, answer(200, `{"MediaContainer":{}}`))
		c, err := New(srv.URL+"/plex/", masked.NewSecret(testToken), srv.Client())
		if err != nil {
			t.Fatal(err)
		}
		_ = do(t.Context(), c)
		if len(s.lines) != 1 || s.tokens[0] != testToken {
			t.Fatalf("requests %q with tokens %q, want one with the token", s.lines, s.tokens)
		}
		if _, target, _ := strings.Cut(s.lines[0], " "); !strings.HasPrefix(target, "/plex/") || strings.Contains(target, testToken) {
			t.Errorf("asked %q, want it below /plex/ and without the token", target)
		}
	}, routeReads, objectReads, writes)
}

func TestForToken(t *testing.T) {
	srv, s := serve(t, answer(200, ""))
	c := newTestClient(t, srv)
	c.MaxListRows = 7
	user, err := c.ForToken(masked.NewSecret("user-token"))
	if err != nil {
		t.Fatal(err)
	}
	for _, client := range []*Client{user, c} {
		if err := client.SetAudioStream(t.Context(), StreamSelection{PartID: 1, StreamID: 2}); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"user-token", testToken}; !slices.Equal(s.tokens, want) {
		t.Errorf("tokens = %q, want %q", s.tokens, want)
	}
	if user.MaxListRows != 7 || !user.Token().Equal(masked.NewSecret("user-token")) || !c.Token().Equal(masked.NewSecret(testToken)) {
		t.Error("the new Client lacks the row limit or its own token, or changed the first one")
	}
}

// Plex answers a changed or unknown thing with a 404 of its own. It says that a
// route is not served only where the route names nothing the server may lack.
func TestNotFound(t *testing.T) {
	for _, tc := range []struct {
		name, answer string
		own          bool
	}{
		{"Plex's own", "answer-route-missing", true},
		{"Plex's own through a proxy", "answer-proxy-route-missing", true},
		{"another site's", "answer-wrong-base", false},
		{"another site's with Plex's header", "answer-proxy-added-marker", false},
	} {
		check := func(served bool) func(*testing.T, string, call) {
			return func(t *testing.T, _ string, do call) {
				err := do(t.Context(), newTestClient(t, answerServer(t, tc.answer)))
				if statusOf(err) != http.StatusNotFound || errors.Is(err, ErrRouteNotServed) != served {
					t.Errorf("%v, want a 404 and ErrRouteNotServed %v", err, served)
				}
			}
		}
		t.Run(tc.name, func(t *testing.T) {
			each(t, check(tc.own), routeReads)
			each(t, check(false), objectReads, writes)
		})
	}
}

func TestRefusedTokenIsNoMissingRoute(t *testing.T) {
	each(t, func(t *testing.T, _ string, do call) {
		err := do(t.Context(), newTestClient(t, answerServer(t, "answer-route-no-token")))
		if !errors.Is(err, httpclient.ErrUnauthorized) || errors.Is(err, ErrRouteNotServed) {
			t.Errorf("%v, want a 401 alone", err)
		}
	}, routeReads, objectReads)
}

// An answer without the envelope is none of Plex, so no read may take it for an
// empty list.
func TestNoReadTakesAnotherAnswerForAnEmptyOne(t *testing.T) {
	for _, body := range []string{``, ` `, `null`, `{}`, `{"MediaContainer":null}`, `[]`, `<html>`, `{"MediaContainer":{}} {}`, `{"MediaContainer":{"Metadata":[]}`} {
		t.Run(body, func(t *testing.T) {
			srv, _ := serve(t, answer(200, body))
			each(t, func(t *testing.T, _ string, do call) {
				err := do(t.Context(), newTestClient(t, srv))
				if _, ok := errors.AsType[*rest.AnswerError](err); !ok {
					t.Errorf("%v, want an AnswerError", err)
				}
			}, routeReads, objectReads)
		})
	}
}

func TestReadsAreTriedAgainAndWritesAreNot(t *testing.T) {
	check := func(want int) func(*testing.T, string, call) {
		return func(t *testing.T, _ string, do call) {
			srv, s := serve(t, answer(http.StatusServiceUnavailable, ""))
			if err := do(t.Context(), newTestClient(t, srv)); statusOf(err) != http.StatusServiceUnavailable || len(s.requests()) != want {
				t.Errorf("%v after %d requests, want a 503 after %d", err, len(s.requests()), want)
			}
		}
	}
	each(t, check(3), routeReads, objectReads)
	each(t, check(1), writes)
	each(t, func(t *testing.T, _ string, do call) {
		srv, s := serve(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
		})
		if err := do(t.Context(), newTestClient(t, srv)); statusOf(err) != http.StatusTemporaryRedirect || len(s.requests()) != 1 {
			t.Errorf("%v after %q, want a 307 that is not followed", err, s.requests())
		}
	}, writes)
}

func TestGetInto(t *testing.T) {
	srv, s := serve(t, answer(200, `{"MediaContainer":{"Setting":[{"id":"a"}]}}`))
	c := newTestClient(t, srv)
	var out MC[struct{ Setting []struct{ ID string } }]
	if err := c.GetInto(t.Context(), "/:/prefs", &out); err != nil || len(out.MediaContainer.Setting) != 1 || out.MediaContainer.Setting[0].ID != "a" {
		t.Errorf("GetInto = %+v, %v; want the setting", out, err)
	}
	var id MC[ServerIdentity]
	if err := newTestClient(t, answerServer(t, "answer-identity")).GetInto(t.Context(), "/identity", &id); err != nil || id.MediaContainer.MachineIdentifier == "" {
		t.Errorf("GetInto of the recorded identity = %+v, %v", id, err)
	}
	for _, route := range []string{"", ":/prefs", "http://elsewhere.example/", "/x?X-Plex-Token=t-4242", "/x/{key}"} {
		if err := c.GetInto(t.Context(), route, &out); err == nil || strings.Contains(err.Error(), "4242") {
			t.Errorf("GetInto(%q) = %v, want a refusal without the query", route, err)
		}
	}
	if want := []string{"GET /:/prefs"}; !slices.Equal(s.requests(), want) {
		t.Errorf("requests = %q, want %q", s.requests(), want)
	}
}

// A section list may be longer than any other answer. The history may not: if
// Plex ignored its filter, that is an error.
func TestOnlySectionListsMayBeLong(t *testing.T) {
	long := `{"MediaContainer":{"totalSize":1,"size":1,"filler":"` + strings.Repeat("x", 10<<20) + `","Metadata":[{"ratingKey":"1"}]}}`
	srv, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if start := r.URL.Query().Get("X-Plex-Container-Start"); start != "" && start != "0" {
			t.Errorf("a second page was asked for: %s", r.RequestURI)
		}
		_, _ = w.Write([]byte(long))
	})
	for name, want := range map[string]bool{"SectionItems": true, "WalkSectionItems": true, "RecentlyAddedPath": true, "Metadata": false, "ChildrenPath": false, "CountSectionItems": false} {
		_, tooLong := errors.AsType[*httpclient.ResponseTooLargeError](objectReads[name](t.Context(), newTestClient(t, srv)))
		if tooLong == want {
			t.Errorf("%s: too long %v, want %v", name, tooLong, !want)
		}
	}
	for _, name := range []string{"WalkHistory", "HistoryPath", "Sessions"} {
		if _, tooLong := errors.AsType[*httpclient.ResponseTooLargeError](routeReads[name](t.Context(), newTestClient(t, srv))); !tooLong {
			t.Errorf("%s took more than 10 MiB", name)
		}
	}
}

// No error, nor one inside it, shows the token, the address or a value. What the
// JSON reader said is excepted: rest documents that it can quote the answer.
func TestNoErrorRendersWhatItWasGiven(t *testing.T) {
	servers := map[string]*httptest.Server{"no server": nil}
	for name, a := range map[string]http.HandlerFunc{
		"404":          answer(404, notFoundPage),
		"500":          answer(500, "echo "+testToken),
		"page":         answer(200, "<html>"+testToken),
		"no envelope":  answer(200, `{"`+testToken+`":1}`),
		"other type":   answer(200, `{"MediaContainer":{"machineIdentifier":["`+testToken+`"],"Metadata":["`+testToken+`"],"Directory":"`+testToken+`"}}`),
		"other item":   answer(200, `{"MediaContainer":{"totalSize":1,"size":1,"Metadata":[{"ratingKey":"`+testToken+`","index":"`+testToken+`"}]}}`),
		"broken item":  answer(200, `{"MediaContainer":{"totalSize":1,"size":1,"Metadata":[{"ratingKey":"4242","index":"`+testToken+`","year":"`+testToken+`"}]}}`),
		"other show":   answer(200, `{"MediaContainer":{"Metadata":[{"grandparentRatingKey":"`+testToken+`"}]}}`),
		"nothing at 0": answer(200, `{"MediaContainer":{"totalSize":3}}`),
	} {
		servers[name], _ = serve(t, a)
	}
	for name, srv := range servers {
		address, client := "http://127.0.0.1:1", http.DefaultClient
		if srv != nil {
			address, client = srv.URL, srv.Client()
		}
		c, err := New(address+"/base-4242", masked.NewSecret(testToken), client, httpclient.WithMaxAttempts(1))
		if err != nil {
			t.Fatal(err)
		}
		c.MaxListRows = 3 // these servers never end a list
		each(t, func(t *testing.T, _ string, do call) {
			err := do(t.Context(), c)
			for e := err; e != nil; e = errors.Unwrap(e) {
				text := fmt.Sprintf("%v %+v", e, e)
				if strings.Contains(text, "4242") || strings.Contains(text, "127.0.0.1") {
					t.Errorf("%s: %T shows a value: %s", name, e, text)
				}
				if _, ok := e.(*rest.AnswerError); ok {
					break
				}
			}
		}, routeReads, objectReads, writes)
	}
}

func TestNoPrintingRendersTheToken(t *testing.T) {
	c, err := New("http://plex.example", masked.NewSecret(testToken), http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	tv, err := NewTV(masked.NewSecret(testToken), http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	shared := SharedServer{AccessToken: masked.NewSecret(testToken)}
	for name, v := range map[string]any{"client": c, "client value": *c, "token": c.Token(), "tv": tv, "shared": shared} {
		var logs strings.Builder
		slog.New(slog.NewTextHandler(&logs, nil)).Info("m", "v", v)
		slog.New(slog.NewJSONHandler(&logs, nil)).Info("m", "v", v)
		b, _ := json.Marshal(shared)
		for _, text := range []string{fmt.Sprintf("%v %+v %#v %s %q %x", v, v, v, v, v, v), logs.String(), string(b)} {
			if strings.Contains(text, testToken) {
				t.Errorf("%s shows the token: %s", name, text)
			}
		}
	}
}

// A page of another program is no change made, whatever its status.
func TestAPageIsNoChange(t *testing.T) {
	for _, body := range []string{"<html><body>Sign in</body></html>", "\n<!DOCTYPE html><title>x</title>"} {
		each(t, func(t *testing.T, _ string, do call) {
			srv, _ := serve(t, answer(http.StatusOK, body))
			err := do(t.Context(), newTestClient(t, srv))
			if _, ok := errors.AsType[*rest.AnswerError](err); !ok {
				t.Errorf("%v, want an AnswerError", err)
			}
		}, writes)
	}
}

// Only a 404 with Plex's page says that Plex does not serve a route.
func TestPlexsPageWithAnotherStatusIsNoMissingRoute(t *testing.T) {
	each(t, func(t *testing.T, _ string, do call) {
		srv, _ := serve(t, answer(http.StatusForbidden, notFoundPage))
		if err := do(t.Context(), newTestClient(t, srv)); statusOf(err) != http.StatusForbidden || errors.Is(err, ErrRouteNotServed) {
			t.Errorf("%v, want a 403 alone", err)
		}
	}, routeReads)
}
