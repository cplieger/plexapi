package plextest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/plexapi/v4"
	"github.com/cplieger/plexapi/v4/plextest"
)

// recorder is a testing.TB whose Errorf is recorded instead of failing the
// test, so a test can assert the fake's own failures.
type recorder struct {
	testing.TB
	mu   sync.Mutex
	errs []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

func (r *recorder) errors() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.errs)
}

type reply struct {
	status int
	header http.Header
	body   string
}

// send sends one request line through the fake's in-process door, with
// the fake's token unless token is false.
func send(ctx context.Context, s *plextest.Server, line string, token bool, header ...string) (reply, error) {
	method, target, _ := strings.Cut(line, " ")
	req, err := http.NewRequestWithContext(ctx, method, "http://plex.test"+target, nil)
	if err != nil {
		return reply{}, err
	}
	if token {
		req.Header.Set("X-Plex-Token", plextest.Token)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Add(header[i], header[i+1])
	}
	resp, err := s.Transport().RoundTrip(req)
	if err != nil {
		return reply{}, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return reply{status: resp.StatusCode, header: resp.Header, body: string(b)}, err
}

func do(t *testing.T, s *plextest.Server, line string, token bool, header ...string) reply {
	t.Helper()
	r, err := send(t.Context(), s, line, token, header...)
	if err != nil {
		t.Fatalf("%s: %v", line, err)
	}
	return r
}

// container decodes an answer's MediaContainer with UseNumber.
func container(t *testing.T, r reply) map[string]any {
	t.Helper()
	d := json.NewDecoder(strings.NewReader(r.body))
	d.UseNumber()
	var v struct{ MediaContainer map[string]any }
	if err := d.Decode(&v); err != nil {
		t.Fatalf("decode %q: %v", r.body, err)
	}
	return v.MediaContainer
}

func rows(t *testing.T, r reply) []map[string]any {
	t.Helper()
	var out []map[string]any
	list, _ := container(t, r)["Metadata"].([]any)
	for _, x := range list {
		out = append(out, x.(map[string]any))
	}
	return out
}

func keys(t *testing.T, r reply) []string {
	t.Helper()
	var out []string
	for _, row := range rows(t, r) {
		out = append(out, row["ratingKey"].(string))
	}
	return out
}

func movie(key string, added, updated int64, file string) plexapi.Item {
	return plexapi.Item{
		RatingKey: key, Type: "movie", Title: "Movie " + key, AddedAt: added, UpdatedAt: updated,
		Media: []plexapi.Media{{ID: 1, Part: []plexapi.Part{{ID: 10, File: file}}}},
	}
}

func movieServer(t testing.TB) *plextest.Server {
	s := plextest.New(t)
	s.SetSections(plexapi.Section{Key: "1", Type: "movie", Title: "Movies"}, plexapi.Section{Key: "2", Type: "show"}, plexapi.Section{Key: "3", Type: "artist"})
	s.SetItems("1",
		movie("11", 100, 300, "/m/Alpha.mkv"),
		movie("12", 200, 0, "/m/beta.MKV"),
		movie("13", 100, 200, "/m/Gamma.mkv"))
	return s
}

func TestTokenOrder(t *testing.T) {
	s := movieServer(t)
	s.SetSessions(plexapi.Item{RatingKey: "99", Type: "movie"})
	s.Queue("GET /library/metadata/77", plextest.Answer{Body: "scripted"})
	for _, tc := range []struct {
		line string
		want int
	}{
		{"GET /library/metadata/404", http.StatusNotFound},
		{"GET /library/metadata/11", http.StatusUnauthorized},
		{"PUT /library/metadata/404/refresh", http.StatusNotFound},
		{"PUT /library/parts/10?audioStreamID=1&allParts=1", http.StatusUnauthorized},
		{"GET /library/metadata/99", http.StatusNotFound},
		{"GET /library/metadata/77", http.StatusNotFound},
		{"GET /status/sessions", http.StatusUnauthorized},
		{"GET /no/such/route", http.StatusNotFound},
		{"POST /library/sections", http.StatusNotFound},
		{"GET /library/sections/1/all?bogus=1", http.StatusUnauthorized},
		{"GET /library/sections/1/all?file=%A9", http.StatusUnauthorized},
		{"GET /?x=1", http.StatusUnauthorized},
		{"GET /library/metadata/404?includePreferences=1", http.StatusNotFound},
		{"GET /library/metadata/11?includePreferences=1", http.StatusUnauthorized},
		{"GET /status/sessions/history/all?sort=x", http.StatusUnauthorized},
		// Routes the fake does not serve. Plex serves the first one.
		{"PUT /library/sections/1/all", http.StatusNotFound},
		{"GET /library/sections/1", http.StatusNotFound},
		{"GET /library/sections/1/2/all", http.StatusNotFound},
		{"GET /library/sections//all", http.StatusNotFound},
		{"GET /library/parts/10", http.StatusNotFound},
		{"PUT /library/parts/11", http.StatusNotFound}, // 11 is a film, its part is 10
		{"GET /library/metadata/10", http.StatusNotFound},
		{"GET /library/metadata/", http.StatusNotFound},
		{"PUT /library/metadata/11/children", http.StatusNotFound},
		{"GET /library/metadata/11/nosuch", http.StatusNotFound},
	} {
		for name, header := range map[string][]string{"no token": nil, "a wrong token": {"X-Plex-Token", "wrong"}} {
			t.Run(name+" "+strings.ReplaceAll(tc.line, "/", "_"), func(t *testing.T) {
				got := do(t, s, tc.line, false, header...)
				if got.status != tc.want || got.header.Get("X-Plex-Protocol") != "1.0" || got.header.Get("Content-Type") != "text/html" {
					t.Errorf("%s with %s = %d %v, want a marked text/html %d", tc.line, name, got.status, got.header, tc.want)
				}
			})
		}
	}
	if got := do(t, s, "GET /library/metadata/77", true); got.body != "scripted" {
		t.Errorf("queued answer after a refused request = %q, want the queue whole", got.body)
	}
}

func TestKeyGrammar(t *testing.T) {
	r := &recorder{TB: t}
	s := movieServer(r)
	s.Answer("GET /library/sections", plextest.Answer{Body: "bare"})
	s.Answer("GET /x?*", plextest.Answer{Body: "route"})
	s.Answer("GET /x?a=1", plextest.Answer{Body: "exact"})
	s.Queue("GET /x?b=2", plextest.Answer{Body: "q1"})
	s.Queue("GET /x?b=2", plextest.Answer{Body: "q2"})
	s.Answer("GET /y?", plextest.Answer{Body: "trailing"})
	s.Answer("GET /z?q=?*", plextest.Answer{Body: "literal"})
	s.Answer("GET /r", plextest.Answer{Body: "first"})
	s.Answer("GET /r", plextest.Answer{Body: "second"})
	s.Queue("GET /w", plextest.Answer{Body: "queued"})
	s.Answer("GET /w", plextest.Answer{Body: "answer"})
	for _, tc := range []struct{ line, want string }{
		{"GET /library/sections", "bare"},
		{"GET /x", "route"},
		{"GET /x?c=3", "route"},
		{"GET /x?a=1", "exact"},
		{"GET /x?b=2", "q1"},
		{"GET /x?b=2", "q2"},
		{"GET /y?", "trailing"},
		{"GET /z?q=?*", "literal"},
		{"GET /r", "second"},
		{"GET /w", "answer"},
	} {
		if got := do(t, s, tc.line, true); got.body != tc.want {
			t.Errorf("%s = %q, want %q", tc.line, got.body, tc.want)
		}
	}
	if got := do(t, s, "GET /x?b=2", true); got.status != http.StatusInternalServerError || got.header.Get("X-Plex-Protocol") != "1.0" {
		t.Errorf("an exhausted queue = %d %v, want a marked 500", got.status, got.header)
	}
	if got := do(t, s, "GET /library/sections?x=1", true); got.body == "bare" || got.status != http.StatusInternalServerError {
		t.Errorf("GET /library/sections?x=1 = %d %q; want the unmodelled term, not the queryless exact key", got.status, got.body)
	}
	if got := do(t, s, "GET /z?q=1", true); got.body == "literal" || got.status != http.StatusNotFound {
		t.Errorf(`GET /z?q=1 = %d %q; want the 404 of a route the fake does not serve, not "?q=?*" as a route key`, got.status, got.body)
	}
	if errs := r.errors(); len(errs) != 1 || !strings.Contains(errs[0], "query term 1 of GET /library/sections ") {
		t.Errorf("errors %q, want the one verdict of GET /library/sections?x=1", errs)
	}
}

func TestAnswerHeaders(t *testing.T) {
	s := plextest.New(t)
	s.Answer("GET /a", plextest.Answer{Header: http.Header{"x-plex-protocol": {"2.0"}, "content-type": {"text/plain"}}, Body: "a"})
	s.Answer("GET /b", plextest.Answer{Header: http.Header{"X-Plex-Protocol": {"1.0"}}, Unmarked: true, Status: http.StatusNotFound})
	if got := do(t, s, "GET /a", true); !slices.Equal(got.header.Values("X-Plex-Protocol"), []string{"2.0"}) || got.header.Get("Content-Type") != "text/plain" {
		t.Errorf("lower-case header names = %v, want them canonical and the given marker kept alone", got.header)
	}
	if got := do(t, s, "GET /b", true); got.status != http.StatusNotFound || got.header.Get("X-Plex-Protocol") != "" {
		t.Errorf("Unmarked = %d %v, want a 404 with no marker", got.status, got.header)
	}
	s.Answer("GET /c", plextest.Answer{Header: http.Header{"X-Plex-Protocol": nil}, Status: http.StatusNotFound})
	s.Answer("GET /d", plextest.Answer{Header: http.Header{"X-Plex-Protocol": {""}}, Status: http.StatusNotFound})
	s.Answer("GET /e", plextest.Answer{Header: http.Header{"X-Plex-Protocol": {" "}}, Status: http.StatusNotFound})
	s.Answer("GET /f", plextest.Answer{Status: http.StatusNotFound})
	for _, line := range []string{"GET /c", "GET /d", "GET /e", "GET /f"} {
		if got := do(t, s, line, true); !slices.Equal(got.header.Values("X-Plex-Protocol"), []string{"1.0"}) {
			t.Errorf("%s with an empty marker = %v, want X-Plex-Protocol 1.0", line, got.header)
		}
	}
	// Map order varies from one range to the next, so the merge is read many
	// times.
	for range 32 {
		s.Answer("GET /g", plextest.Answer{Header: http.Header{"x-plex-protocol": {"3.0"}, "X-Plex-Protocol": {"1.0", "", "2.0"}, "x-a": {"2"}, "X-A": {"1"}}})
		got := do(t, s, "GET /g", true)
		if !slices.Equal(got.header.Values("X-Plex-Protocol"), []string{"1.0", "2.0", "3.0"}) || !slices.Equal(got.header.Values("X-A"), []string{"1", "2"}) {
			t.Fatalf("names differing in case = %v, want them merged in sorted order with the blank marker dropped", got.header)
		}
	}
	log := s.Requests()
	log[0] = "changed"
	if s.Requests()[0] != "GET /a" {
		t.Error("Requests() returned the fake's own log, want a copy")
	}
}

func TestARequestKeyOfAnotherForm(t *testing.T) {
	for _, key := range []string{"GET", " /x", "GET x", "GET /a b"} {
		r := &recorder{TB: t}
		plextest.New(r).Answer(key, plextest.Answer{})
		if errs := r.errors(); len(errs) != 1 || !strings.Contains(errs[0], "is not \"METHOD /path\"") {
			t.Errorf("the key %q: errors %q, want one that says what a key is", key, errs)
		}
	}
}

func TestHang(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := plextest.New(t)
		s.Queue("GET /status/sessions", plextest.Answer{Body: "one"}, plextest.Answer{Body: "two"})
		release := s.Hang("GET /status/sessions?*")
		again := s.Hang("GET /status/sessions?*")
		got := make(chan reply, 1)
		go func() {
			r, _ := send(t.Context(), s, "GET /status/sessions", true)
			got <- r
		}()
		ctx, cancel := context.WithCancel(t.Context())
		cancelled := make(chan error, 1)
		go func() {
			_, err := send(ctx, s, "GET /status/sessions", true)
			cancelled <- err
		}()
		synctest.Wait()
		if n := len(s.Requests()); n != 2 {
			t.Fatalf("Requests() = %d lines while held, want 2", n)
		}
		cancel()
		if err := <-cancelled; err == nil {
			t.Error("a cancelled held request succeeded")
		}
		synctest.Wait()
		s.Queue("GET /status/sessions", plextest.Answer{Body: "three"})
		again()
		if r := <-got; r.body != "one" {
			t.Errorf("released request = %q, want the first queued answer (the cancelled one consumed nothing)", r.body)
		}
		release()
		if r := do(t, s, "GET /status/sessions", true); r.body != "two" {
			t.Errorf("a request after release = %q, want the next queued answer without waiting", r.body)
		}
		second := s.Hang("GET /status/sessions?*")
		release() // the first one's, which frees nothing any more
		go func() {
			r, _ := send(t.Context(), s, "GET /status/sessions", true)
			got <- r
		}()
		synctest.Wait()
		if len(got) != 0 {
			t.Error("a second hang on the key held nothing")
		}
		second()
		if r := <-got; r.body != "three" {
			t.Errorf("a request after the second release = %q, want the last queued answer", r.body)
		}
	})
}

// An answer set while a request is held is the one it gets on release.
func TestHangClaimsAtRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := plextest.New(t)
		s.Answer("GET /", plextest.Answer{Body: "before"})
		release := s.Hang("GET /")
		got := make(chan reply, 1)
		go func() {
			r, _ := send(t.Context(), s, "GET /", true)
			got <- r
		}()
		synctest.Wait()
		s.Answer("GET /", plextest.Answer{Body: "during"})
		release()
		if r := <-got; r.body != "during" {
			t.Errorf("released request = %q, want the answer set while it was held", r.body)
		}
	})
}

func TestHeldRequestDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := plextest.New(t)
		s.Hang("GET /")
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		errc := make(chan error, 1)
		go func() {
			_, err := send(ctx, s, "GET /", true)
			errc <- err
		}()
		release := s.Hang("GET /")
		s.Queue("GET /", plextest.Answer{Body: "kept"})
		synctest.Wait()
		time.Sleep(time.Minute)
		if err := <-errc; !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("held request = %v, want its deadline", err)
		}
		synctest.Wait()
		release()
		synctest.Wait()
		if r := do(t, s, "GET /", true); r.body != "kept" {
			t.Errorf("after the timed-out request's release = %q, want the queue whole", r.body)
		}
	})
}

// A request held when its fake's test ends, on a connection kept alive by
// an earlier request, ends with an error: the client's retry fails at the
// closed dial instead of waiting for a server that is gone.
func TestCleanupEndsHeldAndLaterRequests(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	errc := make(chan error, 1)
	var tr http.RoundTripper
	var late, never *plextest.Server
	var addr string
	t.Run("owner", func(t *testing.T) {
		s := plextest.New(t)
		late, never = plextest.New(t), plextest.New(t)
		addr = strings.TrimPrefix(never.URL(), "http://")
		tr = s.Transport()
		c := &http.Client{Transport: tr}
		get := func(ctx context.Context, path string) (*http.Response, error) {
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://plex.test"+path, nil)
			req.Header.Set("X-Plex-Token", plextest.Token)
			return c.Do(req)
		}
		resp, err := get(ctx, "/")
		if err != nil {
			t.Fatalf("Setup: first request: %v", err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		s.Hang("GET /status/sessions")
		reused := make(chan bool, 2)
		trace := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
			reused <- info.Reused
		}})
		go func() {
			resp, err := get(trace, "/status/sessions")
			if err == nil {
				resp.Body.Close()
			}
			errc <- err
		}()
		for !slices.Contains(s.Requests(), "GET /status/sessions") {
			select {
			case <-ctx.Done():
				t.Fatal("Setup: the request never reached the fake")
			case <-time.After(time.Millisecond):
			}
		}
		if !<-reused {
			t.Fatal("Setup: the held request did not reuse the first request's connection")
		}
	})
	if err := <-errc; err == nil || !strings.Contains(err.Error(), "plextest: server closed") || ctx.Err() != nil {
		t.Errorf("held request at cleanup = %v (deadline %v), want its retry to fail at the closed dial", err, ctx.Err())
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://plex.test/", nil)
	for name, rt := range map[string]http.RoundTripper{"a retained transport": tr, "a first Transport()": late.Transport()} {
		resp, err := rt.RoundTrip(req.Clone(ctx))
		if err == nil {
			resp.Body.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "plextest: server closed") {
			t.Errorf("%s after cleanup = %v, want the closed error", name, err)
		}
	}
	if got := late.URL(); got != "" {
		t.Errorf("URL() after cleanup with none opened = %q, want empty", got)
	}
	if got := never.URL(); got != "http://"+addr {
		t.Errorf("URL() after cleanup = %q, want the URL it opened (%q)", got, addr)
	}
	if conn, err := net.DialTimeout("tcp", addr, 2*time.Second); err == nil {
		conn.Close()
		t.Errorf("the socket %s accepted a connection after cleanup, want it closed", addr)
	}
}

func TestURLStartsOnce(t *testing.T) {
	s := movieServer(t)
	var wg sync.WaitGroup
	urls := make([]string, 8)
	for i := range urls {
		wg.Go(func() { urls[i] = s.URL() })
	}
	wg.Wait()
	for _, u := range urls {
		if u != urls[0] || !strings.HasPrefix(u, "http://127.0.0.1:") {
			t.Fatalf("URL() = %q, want one loopback URL for every call (%q)", u, urls)
		}
	}
	c, err := plexapi.New(s.URL(), masked.NewSecret(plextest.Token))
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	got, err := c.Sections(t.Context())
	if err != nil || len(got) != 3 {
		t.Errorf("Sections() over the socket = %v, %v; want 3 sections", got, err)
	}
}

func TestUnmodelled(t *testing.T) {
	for _, tc := range []struct {
		line    string
		header  []string
		verdict string
	}{
		{"GET /library/all?file=x", nil, "GET /library/all"},
		{"GET /library/all?guid=plex%3A%2F%2Fmovie%2F1", nil, "GET /library/all"},
		{"GET /library/metadata/11/children?includeGuids=1", nil, "query term 1 of GET /library/metadata/<k>/children"},
		{"GET /library/metadata/11/allLeaves?sort=index:asc", nil, "query term 1 of GET /library/metadata/<k>/allLeaves"},
		{"GET /library/metadata/50/children", nil, "a show with an episode whose season SetItems does not hold"},
		{"PUT /library/parts/10?subtitleStreamID=1&allParts=1", nil, "PUT /library/parts/<id>"},
		{"GET /statistics/resources?timespan=6", nil, "GET /statistics/resources"},
		{"GET /library/sections/3/all", nil, "a listing of a \"artist\" section"},
		{"GET /library/sections/1/all?type=4", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=4&bogus=1", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/9/all?id=1", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=1&type=1", nil, "query term 2 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?viewedAt%3E=5", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?bogus%3E=abc&bogus=1", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /status/sessions/history/all?addedAt%3E=5", nil, "query term 1 of GET /status/sessions/history/all"},
		{"GET /?x=1", nil, "query term 1 of GET /"},
		{"GET /library/sections?type=1", nil, "query term 1 of GET /library/sections"},
		{"GET /library/metadata/11?includePreferences=1", nil, "query term 1 of GET /library/metadata/<k>"},
		{"PUT /library/metadata/11/refresh?force=1", nil, "query term 1 of PUT /library/metadata/<k>/refresh"},
		{"GET /status/sessions?accountID=7", nil, "query term 1 of GET /status/sessions"},
		{"GET /library/sections/2/all?type=1", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/2/all?type=9", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?sort=updatedAt:asc,id:asc", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?sort=notafield:asc", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?viewedAt>=5", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=1&id=11,12", nil, "query term 2 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /status/sessions/history/all?sort=viewedAt:asc,id:asc", nil, "query term 1 of GET /status/sessions/history/all"},
		{"GET /status/sessions/history/all?accountID=7", nil, "query term 1 of GET /status/sessions/history/all"},
		{"GET /status/sessions/history/all?addedAt>=5", nil, "query term 1 of GET /status/sessions/history/all"},
		{"GET /library/sections/1/all?sort=secretvalue:asc", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=&type=1", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=1&sort=%ZZ", nil, "query term 2 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?bogus=1&sort=%ZZ", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=1&odd>=x", nil, "query term 2 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=1&", nil, "query term 2 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?X-Plex-Container-Start=", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?X-Plex-Container-Size=-1", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?X-Plex-Container-Start=x", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?X-Plex-Container-Size=99999999999999999999", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?X-Plex-Container-Start=%2B1", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?X-Plex-Container-Start=x", []string{"X-Plex-Container-Start", "1"}, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all", []string{"X-Plex-Container-Start", ""}, "the X-Plex-Container-Start header of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all", []string{"X-Plex-Container-Size", "-1"}, "the X-Plex-Container-Size header of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all", []string{"X-Plex-Container-Start", "1", "X-Plex-Container-Start", "2"}, "the X-Plex-Container-Start header of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?file=", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=1&file", nil, "query term 2 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=1&file=%A9.mkv", nil, "query term 2 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?file=%FF&type=1", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=1&file=%2Fm%2Fsecretvalue%A9.mkv", nil, "query term 2 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=1&addedAt%3E=5&bogus=1", nil, "query term 3 of GET /library/sections/<key>/all"},
		{"GET /status/sessions/history/all?viewedAt%3E=5&x=1", nil, "query term 2 of GET /status/sessions/history/all"},
		{"GET /library/sections/1/all?includeGuids=2", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?includeGuids=0", nil, "query term 1 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=1&addedAt>=%32", nil, "query term 2 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=1&addedAt>=99999999999999999999", nil, "query term 2 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=1&addedAt>=+5", nil, "query term 2 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=1&addedAt%3E=%ZZ", nil, "query term 2 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=1&addedAt%3E=abc", nil, "query term 2 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=1&addedAt>>=200", nil, "query term 2 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=1&addedAt%3E%3E=200", nil, "query term 2 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=1&addedAt>%3D200", nil, "query term 2 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=1&addedAt%3E%3D200", nil, "query term 2 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?type=1&addedAt<=200", nil, "query term 2 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?addedAt>=1&addedAt%3E=2", nil, "query term 2 of GET /library/sections/<key>/all"},
		{"GET /library/sections/1/all?addedAt>=1&addedAt>=2", nil, "query term 2 of GET /library/sections/<key>/all"},
		{"GET /status/sessions/history/all?X-Plex-Container-Size=x", nil, "query term 1 of GET /status/sessions/history/all"},
		{"GET /status/sessions/history/all", []string{"X-Plex-Container-Size", "x"}, "the X-Plex-Container-Size header of GET /status/sessions/history/all"},
	} {
		t.Run(strings.ReplaceAll(tc.line, "/", "_")+strings.Join(tc.header, "_"), func(t *testing.T) {
			r := &recorder{TB: t}
			s := movieServer(r)
			s.SetItems("lost", plexapi.Item{RatingKey: "50", Type: "show"}, plexapi.Item{RatingKey: "52", Type: "episode", ParentRatingKey: "51", GrandparentRatingKey: "50"})
			got := do(t, s, tc.line, true, tc.header...)
			errs := r.errors()
			if len(errs) != 1 || !strings.Contains(errs[0], tc.verdict+" is not modelled") || got.status != http.StatusInternalServerError || got.header.Get("X-Plex-Protocol") != "1.0" {
				t.Errorf("%s %v = %d %v, errors %q; want a marked 500 and one failure naming %s", tc.line, tc.header, got.status, got.header, errs, tc.verdict)
			}
			if len(errs) == 1 && strings.Contains(errs[0], "secretvalue") {
				t.Errorf("the verdict %q echoes a query value", errs[0])
			}
		})
	}
	r := &recorder{TB: t}
	s := movieServer(r)
	s.Answer("GET /library/sections/1/all?includeGuids=2", plextest.Answer{Body: "scripted"})
	if got := do(t, s, "GET /library/sections/1/all?includeGuids=2", true); got.body != "scripted" || len(r.errors()) != 0 {
		t.Errorf("a scripted listing with an unmodelled value = %q, errors %q; want the script", got.body, r.errors())
	}
	s.Answer("GET /library/sections/1/all?type=1&file=%A9", plextest.Answer{Body: "scripted"})
	if got := do(t, s, "GET /library/sections/1/all?type=1&file=%A9", true); got.body != "scripted" || len(r.errors()) != 0 {
		t.Errorf("a scripted file search that is not UTF-8 = %q, errors %q; want the script", got.body, r.errors())
	}
	s.Answer("GET /statistics/resources?*", plextest.Answer{Status: http.StatusNotFound, Body: "no Plex Pass"})
	if got := do(t, s, "GET /statistics/resources?timespan=6", true); got.status != http.StatusNotFound || len(r.errors()) != 0 {
		t.Errorf("a scripted script-only route = %d, errors %q; want the script", got.status, r.errors())
	}
	if got := do(t, s, "GET /no/such/route", true); got.status != http.StatusNotFound || got.header.Get("X-Plex-Protocol") != "1.0" || len(r.errors()) != 0 {
		t.Errorf("an unknown route = %d, errors %q; want the marked 404 and no failure", got.status, r.errors())
	}
}

// Plex lists the season of every episode, so the fake answers only when it holds them all.
func TestSeasonsOfAShow(t *testing.T) {
	season := func(key string) plexapi.Item {
		return plexapi.Item{RatingKey: key, Type: "season", ParentRatingKey: "50"}
	}
	episode := func(key, of string) plexapi.Item {
		return plexapi.Item{RatingKey: key, Type: "episode", ParentRatingKey: of, GrandparentRatingKey: "50"}
	}
	show := plexapi.Item{RatingKey: "50", Type: "show"}
	s := plextest.New(t)
	s.SetItems("1", show, season("51"), episode("60", "51"))
	if got := keys(t, do(t, s, "GET /library/metadata/50/children", true)); !slices.Equal(got, []string{"51"}) {
		t.Errorf("the seasons of a show with one = %v, want 51", got)
	}
	r := &recorder{TB: t}
	s = plextest.New(r)
	s.SetItems("1", show, season("51"), season("52"), episode("60", "51"), episode("61", "53"))
	if got := do(t, s, "GET /library/metadata/50/children", true); got.status != http.StatusInternalServerError || len(r.errors()) != 1 {
		t.Errorf("the seasons of a show that lacks one = %d %s, errors %q, want a 500 and one error", got.status, got.body, r.errors())
	}
}

// A populated section of a kind the fake does not model cannot walk as
// complete and empty.
func TestUnmodelledSectionCannotWalkEmpty(t *testing.T) {
	r := &recorder{TB: t}
	s := movieServer(r)
	s.SetItems("3", plexapi.Item{RatingKey: "31", Type: "artist"})
	c, err := plexapi.New("http://plex.test", masked.NewSecret(plextest.Token), plexapi.WithHTTPClient(&http.Client{Transport: s.Transport()}))
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	got, err := c.SectionItems(t.Context(), "3")
	if err == nil || len(r.errors()) == 0 {
		t.Errorf("SectionItems of an artist section = %d items, %v (errors %q); want an error and a test failure", len(got), err, r.errors())
	}
}

func TestListingRules(t *testing.T) {
	s := movieServer(t)
	for _, tc := range []struct {
		line string
		want []string
	}{
		{"GET /library/sections/1/all?type=1", []string{"11", "12", "13"}},
		{"GET /library/sections/1/all?type=1&addedAt>=200", []string{"12"}},
		{"GET /library/sections/1/all?type=1&addedAt%3E=200", []string{"12"}},
		{"GET /library/sections/1/all?type=1&addedAt%3e=200", []string{"12"}},
		{"GET /library/sections/1/all?type=1&updatedAt>=200", []string{"11", "13"}},
		{"GET /library/sections/1/all?type=1&updatedAt%3E=200", []string{"11", "13"}},
		{"GET /library/sections/1/all?type=1&updatedAt>=0", []string{"11", "13"}},
		{"GET /library/sections/1/all?type=1&sort=addedAt:asc", []string{"11", "13", "12"}},
		{"GET /library/sections/1/all?type=1&sort=addedAt:desc", []string{"12", "11", "13"}},
		{"GET /library/sections/1/all?type=1&sort=updatedAt%3Aasc", []string{"12", "13", "11"}},
		{"GET /library/sections/1/all?type=1&file=%2Fm%2FBETA", []string{"12"}},
	} {
		t.Run(strings.ReplaceAll(tc.line, "/", "_"), func(t *testing.T) {
			if got := keys(t, do(t, s, tc.line, true)); !slices.Equal(got, tc.want) {
				t.Errorf("%s = %v, want %v", tc.line, got, tc.want)
			}
		})
	}
	if got := do(t, s, "GET /library/sections/2/all?file=x", true); got.status != http.StatusInternalServerError {
		t.Errorf("a show section's file search with no type = %d, want 500", got.status)
	}
	for _, line := range []string{"GET /library/sections/9/all", "GET /library/sections/9/all?type=1&file=x"} {
		if got := do(t, s, line, true); got.status != http.StatusNotFound || got.header.Get("X-Plex-Protocol") != "1.0" {
			t.Errorf("%s = %d, want the marked 404 of a key no section has", line, got.status)
		}
	}
}

func TestAbsentTimestamps(t *testing.T) {
	s := plextest.New(t)
	s.SetSections(plexapi.Section{Key: "1", Type: "movie"})
	s.SetItems("1", movie("32", 0, -5, "/b.mkv"), movie("31", -1, 0, "/a.mkv"), movie("33", 5, 5, "/c.mkv"))
	for _, tc := range []struct {
		line string
		want []string
	}{
		{"GET /library/sections/1/all?type=1&addedAt>=0", []string{"32", "31", "33"}},
		{"GET /library/sections/1/all?type=1&sort=addedAt:asc", []string{"32", "31", "33"}},
		{"GET /library/sections/1/all?type=1&sort=updatedAt:desc", []string{"33", "32", "31"}},
	} {
		t.Run(strings.ReplaceAll(tc.line, "/", "_"), func(t *testing.T) {
			if got := keys(t, do(t, s, tc.line, true)); !slices.Equal(got, tc.want) {
				t.Errorf("%s = %v, want %v: a timestamp at 0 or less reads as 0, ties in the order set", tc.line, got, tc.want)
			}
		})
	}
}

func TestQuerySyntax(t *testing.T) {
	s := plextest.New(t)
	s.SetSections(plexapi.Section{Key: "1", Type: "movie"})
	s.SetItems("1", movie("11", 1, 1, "/m/Two Words.mkv"), movie("12", 1, 1, "/m/Two+Words.mkv"),
		movie("13", 1, 1, "/m/Café.mkv"), movie("14", 1, 1, "/m/\uFFFD.mkv"))
	for _, tc := range []struct {
		line string
		want []string
	}{
		{"GET /library/sections/1/all?", []string{"11", "12", "13", "14"}},
		{"GET /library/sections/1/all?type=1&file=Two+Words", []string{"11"}},
		{"GET /library/sections/1/all?type=1&file=Two%20Words", []string{"11"}},
		{"GET /library/sections/1/all?type=1&file=Two%2BWords", []string{"12"}},
		{"GET /library/sections/1/all?type=1&file=CAF%C3%89", []string{"13"}},
		{"GET /library/sections/1/all?type=1&file=%EF%BF%BD", []string{"14"}},
	} {
		t.Run(strings.ReplaceAll(tc.line, "/", "_"), func(t *testing.T) {
			if got := keys(t, do(t, s, tc.line, true)); !slices.Equal(got, tc.want) {
				t.Errorf("%s = %v, want %v", tc.line, got, tc.want)
			}
		})
	}
}

func TestWindow(t *testing.T) {
	s := movieServer(t)
	envelope := func(r reply) string {
		mc := container(t, r)
		return fmt.Sprint(mc["size"], " ", mc["totalSize"], " ", mc["offset"])
	}
	for _, tc := range []struct {
		line   string
		header []string
		want   string
		keys   []string
	}{
		{"GET /library/sections/1/all", nil, "3 <nil> <nil>", []string{"11", "12", "13"}},
		{"GET /library/sections/1/all?X-Plex-Container-Start=1&X-Plex-Container-Size=1", nil, "1 3 1", []string{"12"}},
		{"GET /library/sections/1/all", []string{"X-Plex-Container-Start", "2", "X-Plex-Container-Size", "5"}, "1 3 2", []string{"13"}},
		{"GET /library/sections/1/all?X-Plex-Container-Start=0", []string{"X-Plex-Container-Start", "2"}, "3 3 0", []string{"11", "12", "13"}},
		{"GET /library/sections/1/all?X-Plex-Container-Start=1&X-Plex-Container-Size=1", []string{"X-Plex-Container-Start", "x", "X-Plex-Container-Start", ""}, "1 3 1", []string{"12"}},
		{"GET /library/sections/1/all?X-Plex-Container-Size=2", nil, "2 3 0", []string{"11", "12"}},
		{"GET /library/sections/1/all?X-Plex-Container-Start=9&X-Plex-Container-Size=2", nil, "0 3 9", nil},
	} {
		t.Run(strings.ReplaceAll(tc.line, "/", "_")+strings.Join(tc.header, "_"), func(t *testing.T) {
			got := do(t, s, tc.line, true, tc.header...)
			if e := envelope(got); e != tc.want || !slices.Equal(keys(t, got), tc.keys) {
				t.Errorf("%s %v = envelope %s rows %v, want %s rows %v", tc.line, tc.header, e, keys(t, got), tc.want, tc.keys)
			}
		})
	}
	s.SetPageCap(math.MaxInt)
	if got := do(t, s, "GET /library/sections/1/all?X-Plex-Container-Start=1", true); envelope(got) != "2 3 1" {
		t.Errorf("a start under the largest cap = %s, want the rows after it", envelope(got))
	}
	s.SetPageCap(2)
	if got := do(t, s, "GET /library/sections/1/all", true); envelope(got) != "2 <nil> <nil>" {
		t.Errorf("an unwindowed read under a cap = %s, want 2 rows and no count", envelope(got))
	}
	page := `{"MediaContainer":{"size":3,"Metadata":[{"ratingKey":"1"},{"ratingKey":"1"},{"ratingKey":"2"}]}}`
	s.Answer("GET /library/sections/1/all?type=1", plextest.Answer{Body: page})
	if got := do(t, s, "GET /library/sections/1/all?type=1", true); got.body != page {
		t.Errorf("a scripted page under a cap = %s, want it as given", got.body)
	}
}

func TestHistory(t *testing.T) {
	s := plextest.New(t)
	s.SetHistory(
		plexapi.HistoryEntry{ViewedAt: 20, AccountID: 1<<40 + 1, RatingKey: "5"},
		plexapi.HistoryEntry{ViewedAt: 10, AccountID: 2, HistoryKey: "/status/sessions/history/9"},
		plexapi.HistoryEntry{ViewedAt: 30, AccountID: 3},
		plexapi.HistoryEntry{ViewedAt: 20, AccountID: 4},
	)
	got := container(t, do(t, s, "GET /status/sessions/history/all?sort=viewedAt:asc&viewedAt>=15&X-Plex-Container-Start=0&X-Plex-Container-Size=10", true))
	want := map[string]any{"size": json.Number("3"), "totalSize": json.Number("3"), "offset": json.Number("0"), "Metadata": []any{
		map[string]any{"accountID": json.Number("1099511627777"), "ratingKey": "5", "viewedAt": json.Number("20")},
		map[string]any{"accountID": json.Number("4"), "viewedAt": json.Number("20")},
		map[string]any{"accountID": json.Number("3"), "viewedAt": json.Number("30")},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("history page = %v, want %v", got, want)
	}
	if n := len(rows(t, do(t, s, "GET /status/sessions/history/all?viewedAt%3E=20", true))); n != 3 {
		t.Errorf("an encoded > gives %d rows, want the 3 at or after 20", n)
	}
	for _, tc := range []struct {
		sort string
		want []string
	}{
		{"viewedAt:asc", []string{"2", "1099511627777", "4", "3"}},
		{"viewedAt:desc", []string{"3", "1099511627777", "4", "2"}},
	} {
		t.Run(tc.sort, func(t *testing.T) {
			var got []string
			for _, row := range rows(t, do(t, s, "GET /status/sessions/history/all?sort="+tc.sort, true)) {
				got = append(got, fmt.Sprint(row["accountID"]))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("sort=%s accounts = %v, want %v: ties keep the order set", tc.sort, got, tc.want)
			}
		})
	}
	if got := do(t, s, "GET /status/sessions/history/all", true); !strings.Contains(got.body, `"historyKey":"/status/sessions/history/9"`) {
		t.Errorf("history = %s, want the play's historyKey", got.body)
	}
}

func TestByKeyAndRefresh(t *testing.T) {
	s := movieServer(t)
	s.SetSessions(plexapi.Item{RatingKey: "99", Type: "movie"})
	if got := rows(t, do(t, s, "GET /library/metadata/12", true)); len(got) != 1 || got[0]["ratingKey"] != "12" {
		t.Errorf("by key = %v, want item 12", got)
	}
	for _, tc := range []struct {
		line string
		want int
	}{
		{"GET /library/metadata/99", http.StatusNotFound},
		{"PUT /library/metadata/11/refresh", http.StatusOK},
		{"PUT /library/metadata/99/refresh", http.StatusNotFound},
	} {
		if got := do(t, s, tc.line, true); got.status != tc.want || got.header.Get("X-Plex-Protocol") != "1.0" {
			t.Errorf("%s = %d %v, want a marked %d", tc.line, got.status, got.header, tc.want)
		}
	}
	if got := do(t, s, "PUT /library/metadata/11/refresh", true); got.body != "" || got.header.Get("Content-Type") != "text/html" {
		t.Errorf("refresh = %q %v, want an empty text/html answer", got.body, got.header)
	}
}

// A playing item seeded as both catalog and session reads its session
// fields only from the sessions route, and every number keeps its digits.
func TestProjections(t *testing.T) {
	size := plexapi.FlexInt64(1<<62 + 1)
	on := new(plexapi.FlexBool)
	if err := on.UnmarshalJSON([]byte("true")); err != nil {
		t.Fatal(err)
	}
	part := plexapi.Part{
		ID: 2, Size: &size, Decision: "transcode", File: "/f.mkv",
		Stream: []plexapi.Stream{{ID: 3, StreamType: plexapi.StreamTypeAudio, Selected: true}},
	}
	it := plexapi.Item{
		RatingKey: "5", Type: "movie", SessionKey: "8", AddedAt: 1, AccountID: 4, ViewedAt: 3,
		Label:            []plexapi.Label{{Tag: "kids"}},
		User:             &plexapi.SessionUser{ID: 7, Title: "u"},
		Player:           &plexapi.Player{State: "playing"},
		Session:          &plexapi.SessionBandwidth{Location: "lan"},
		TranscodeSession: &plexapi.TranscodeSession{VideoDecision: "transcode", TranscodeHwRequested: on},
		Media:            []plexapi.Media{{ID: 1, Part: []plexapi.Part{part}}},
	}
	s := plextest.New(t)
	s.SetSections(plexapi.Section{Key: "1", Type: "movie"})
	s.SetItems("1", it)
	s.SetSessions(it)
	listing := do(t, s, "GET /library/sections/1/all?X-Plex-Container-Start=0&X-Plex-Container-Size=5", true)
	byKey := do(t, s, "GET /library/metadata/5", true)
	session := do(t, s, "GET /status/sessions", true)
	for name, r := range map[string]reply{"listing": listing, "by key": byKey} {
		for _, f := range []string{"User", "Player", "Session", "TranscodeSession", "sessionKey", "decision", "viewedAt", "accountID"} {
			if strings.Contains(r.body, `"`+f+`"`) {
				t.Errorf("%s carries %q: %s", name, f, r.body)
			}
		}
		if !strings.Contains(r.body, `"size":4611686018427387905`) {
			t.Errorf("%s lost the part size's digits: %s", name, r.body)
		}
	}
	for _, f := range []string{`"Stream"`, `"Label"`} {
		if strings.Contains(listing.body, f) || !strings.Contains(byKey.body, f) {
			t.Errorf("%s: listing %s, by key %s; want it by key only", f, listing.body, byKey.body)
		}
	}
	for _, f := range []string{`"User":{"id":"7"`, `"Player"`, `"Session"`, `"sessionKey":"8"`, `"decision":"transcode"`, `"transcodeHwRequested":true`, `"id":"1"`, `"id":"2"`, `"id":"3"`, `"size":4611686018427387905`, `"selected":true`} {
		if !strings.Contains(session.body, f) {
			t.Errorf("session answer lacks %s: %s", f, session.body)
		}
	}
	if strings.Contains(session.body, `"accountID"`) || strings.Contains(session.body, `"viewedAt"`) {
		t.Errorf("session answer carries a history field: %s", session.body)
	}
	c, err := plexapi.New("http://plex.test", masked.NewSecret(plextest.Token), plexapi.WithHTTPClient(&http.Client{Transport: s.Transport()}))
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	got, err := c.Sessions(t.Context())
	if err != nil || len(got) != 1 || got[0].User == nil || got[0].User.ID != 7 || *got[0].Media[0].Part[0].Size != size {
		t.Errorf("Sessions() = %+v, %v; want the seeded session back", got, err)
	}
}

// A setter that panics on a nil argument holds no lock, so the fake still
// serves and its cleanup still runs.
func TestSetterPanicLeavesTheFakeUsable(t *testing.T) {
	s := movieServer(t)
	func() {
		defer func() { _ = recover() }()
		s.SetIdentity(nil)
	}()
	if got := do(t, s, "GET /library/sections", true); got.status != http.StatusOK {
		t.Errorf("after a setter panic = %d, want the sections", got.status)
	}
}

func TestInvalidFlagIsASetupError(t *testing.T) {
	bad := new(plexapi.FlexBool)
	if err := bad.UnmarshalJSON([]byte(`"maybe"`)); err != nil {
		t.Fatal(err)
	}
	r := &recorder{TB: t}
	s := plextest.New(r)
	s.SetSessions(plexapi.Item{RatingKey: "1", TranscodeSession: &plexapi.TranscodeSession{TranscodeHwRequested: bad}})
	if len(r.errors()) != 1 || strings.Contains(do(t, s, "GET /status/sessions", true).body, "transcodeHwRequested") {
		t.Errorf("an invalid flag: errors %q; want one setup error and no flag sent", r.errors())
	}
}

func TestFilePathsAreUTF8(t *testing.T) {
	bad := movie("21", 1, 1, "/m/ok.mkv")
	bad.Media = append(bad.Media, plexapi.Media{ID: 2, Part: []plexapi.Part{{ID: 12, File: "/m/two.mkv"}, {ID: 13, File: "/m/secretvalue\xa9.mkv"}}})
	for name, tc := range map[string]struct {
		set  func(*plextest.Server)
		line string
	}{
		"SetItems":    {func(s *plextest.Server) { s.SetItems("1", bad) }, "GET /library/metadata/21"},
		"SetSessions": {func(s *plextest.Server) { s.SetSessions(bad) }, "GET /status/sessions"},
	} {
		t.Run(name, func(t *testing.T) {
			r := &recorder{TB: t}
			s := plextest.New(r)
			tc.set(s)
			errs := r.errors()
			if len(errs) != 1 || !strings.Contains(errs[0], `item "21", media 1, part 1: Part.File is not UTF-8`) || strings.Contains(errs[0], "secretvalue") {
				t.Errorf("a Part.File that is not UTF-8: errors %q, want one setup error naming the part and not its path", errs)
			}
			var files [][]string
			for _, row := range rows(t, do(t, s, tc.line, true)) {
				for _, m := range row["Media"].([]any) {
					var parts []string
					for _, p := range m.(map[string]any)["Part"].([]any) {
						f, ok := p.(map[string]any)["file"].(string)
						if !ok {
							f = "(none)"
						}
						parts = append(parts, f)
					}
					files = append(files, parts)
				}
			}
			if want := [][]string{{"/m/ok.mkv"}, {"/m/two.mkv", "(none)"}}; !reflect.DeepEqual(files, want) {
				t.Errorf("%s part files = %q, want %q: the bad part stored with no file, every other part kept", tc.line, files, want)
			}
		})
	}
	s := plextest.New(t)
	s.SetSections(plexapi.Section{Key: "1", Type: "movie"})
	s.SetItems("1", movie("11", 1, 1, "/m/Café.mkv"))
	c, err := plexapi.New("http://plex.test", masked.NewSecret(plextest.Token), plexapi.WithMaxAttempts(1), plexapi.WithHTTPClient(&http.Client{Transport: s.Transport()}))
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if got, err := c.ItemsByFile(t.Context(), "1", plexapi.MetadataTypeMovie, "/m/Café.mkv"); err != nil || len(got) != 1 || got[0].RatingKey != "11" {
		t.Errorf("ItemsByFile of a UTF-8 path = %+v, %v; want item 11", got, err)
	}
}

func TestIdentityAndSections(t *testing.T) {
	s := plextest.New(t)
	if got := do(t, s, "GET /", true).body; got != `{"MediaContainer":{"machineIdentifier":"plextest","myPlexSubscription":false,"transcoderActiveVideoSessions":0}}` {
		t.Errorf("default identity = %s", got)
	}
	s.SetIdentity(&plexapi.ServerIdentity{FriendlyName: "f", MachineIdentifier: "m", Version: "1.43"})
	s.SetSections(plexapi.Section{Key: "1", Type: "movie", Title: "Movies", Locations: []plexapi.Location{{Path: "/m", ID: 3}}})
	c, err := plexapi.New("http://plex.test", masked.NewSecret(plextest.Token), plexapi.WithHTTPClient(&http.Client{Transport: s.Transport()}))
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	id, err := c.Identity(t.Context())
	if err != nil || id.MachineIdentifier != "m" || id.Version != "1.43" {
		t.Errorf("Identity() = %+v, %v", id, err)
	}
	secs, err := c.Sections(t.Context())
	want := []plexapi.Section{{Key: "1", Type: "movie", Title: "Movies", Locations: []plexapi.Location{{Path: "/m", ID: 3}}}}
	if err != nil || !reflect.DeepEqual(secs, want) {
		t.Errorf("Sections() = %+v, %v; want %+v", secs, err, want)
	}
}

func TestSettersCopy(t *testing.T) {
	s := plextest.New(t)
	s.SetSections(plexapi.Section{Key: "1", Type: "movie"})
	items := []plexapi.Item{movie("1", 1, 1, "/a.mkv")}
	s.SetItems("1", items...)
	items[0].Media[0].Part[0].File = "/changed.mkv"
	if got := do(t, s, "GET /library/metadata/1", true).body; !bytes.Contains([]byte(got), []byte("/a.mkv")) {
		t.Errorf("by key after the caller changed its slice = %s, want the copy set", got)
	}
}
