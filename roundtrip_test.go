package plexapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cplieger/go/masked"
	"github.com/cplieger/plexapi/v4"
	"github.com/cplieger/plexapi/v4/plextest"
)

// client reaches s in process. WithHTTPClient replaces the retry
// transport, so each call sends one request.
func client(t *testing.T, s *plextest.Server) *plexapi.Client {
	t.Helper()
	c, err := plexapi.New("http://plex.test", masked.NewSecret(plextest.Token),
		plexapi.WithHTTPClient(&http.Client{Transport: s.Transport()}))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// captured is a recorded answer from testdata/answers as a script, headers
// and status included.
func captured(t *testing.T, name string) plextest.Answer {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "answers", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var rec struct {
		Headers map[string]string `json:"headers"`
		Body    string            `json:"body"`
		Status  int               `json:"status"`
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	h := http.Header{}
	for k, v := range rec.Headers {
		h.Set(k, v)
	}
	return plextest.Answer{Header: h, Body: rec.Body, Status: rec.Status}
}

func episode(k int, updated int64) plexapi.Item {
	return plexapi.Item{
		RatingKey: strconv.Itoa(k), Type: plexapi.TypeEpisode, AddedAt: 100 + int64(k), UpdatedAt: updated,
		Media: []plexapi.Media{{ID: plexapi.FlexInt(k), Part: []plexapi.Part{{ID: plexapi.FlexInt(1000 + k), File: "/tv/e" + strconv.Itoa(k) + ".mkv"}}}},
	}
}

// showServer holds a show section "2" of n episodes, keyed 0 to n-1.
func showServer(t *testing.T, n int) *plextest.Server {
	t.Helper()
	s := plextest.New(t)
	s.SetSections(plexapi.Section{Key: "2", Type: plexapi.SectionTypeShow, Title: "TV"})
	items := make([]plexapi.Item, n)
	for k := range items {
		items[k] = episode(k, 0)
	}
	s.SetItems("2", items...)
	return s
}

func wantLines(t *testing.T, s *plextest.Server, want ...string) {
	t.Helper()
	if got := s.Requests(); !slices.Equal(got, want) {
		t.Errorf("requests = %q, want %q", got, want)
	}
}

func ratingKeys(items []plexapi.Item) []string {
	var out []string
	for i := range items {
		out = append(out, items[i].RatingKey)
	}
	return out
}

func TestIdentityAndSectionsRoundTrip(t *testing.T) {
	s := plextest.New(t)
	scanned := plexapi.FlexInt64(1792200404)
	sections := []plexapi.Section{
		{Key: "1", Title: "Movies", Type: plexapi.SectionTypeMovie, ScannedAt: &scanned, Locations: []plexapi.Location{{Path: "/data/movies"}}},
		{Key: "2", Title: "TV", Type: plexapi.SectionTypeShow},
	}
	s.SetSections(sections...)
	id := plexapi.ServerIdentity{FriendlyName: "plex", MachineIdentifier: "machine-1", Version: "1.43.4", MyPlexSubscription: true, TranscoderActiveVideoSessions: 2}
	s.SetIdentity(&id)
	c := client(t, s)
	gotID, err := c.Identity(t.Context())
	if err != nil || *gotID != id {
		t.Errorf("Identity() = %+v, %v; want %+v", gotID, err, id)
	}
	got, err := c.Sections(t.Context())
	if err != nil || len(got) != 2 || got[0].Key != "1" || *got[0].ScannedAt != scanned || len(got[0].Locations) != 1 || got[0].Locations[0].Path != "/data/movies" || got[1].Type != plexapi.SectionTypeShow {
		t.Errorf("Sections() = %+v, %v; want the two seeded sections", got, err)
	}
	wantLines(t, s, "GET /", "GET /library/sections")
}

func TestSectionListingsRoundTrip(t *testing.T) {
	t.Run("whole section", func(t *testing.T) {
		s := showServer(t, 0)
		s.SetItems("2", plexapi.Item{RatingKey: "100", Type: "show", Year: 2020, GUIDs: []plexapi.GUID{{ID: "tvdb://81189"}, {ID: "imdb://tt0903747"}}})
		got, err := client(t, s).SectionItems(t.Context(), "2")
		if err != nil || len(got) != 1 || got[0].RatingKey != "100" || got[0].Year != 2020 || len(got[0].GUIDs) != 2 {
			t.Errorf("SectionItems() = %+v, %v; want the show with its two GUIDs", got, err)
		}
		wantLines(t, s, "GET /library/sections/2/all?X-Plex-Container-Size=1000&X-Plex-Container-Start=0&includeGuids=1")
	})
	t.Run("one page and its count", func(t *testing.T) {
		s := showServer(t, 6)
		got, total, err := client(t, s).SectionItemsPage(t.Context(), "2", plexapi.MetadataTypeEpisode, plexapi.Page{Start: 4, Size: 2})
		if err != nil || total != 6 || !slices.Equal(ratingKeys(got), []string{"4", "5"}) {
			t.Errorf("SectionItemsPage() = %q, %d, %v; want 4 and 5 of 6", ratingKeys(got), total, err)
		}
		wantLines(t, s, "GET /library/sections/2/all?X-Plex-Container-Size=2&X-Plex-Container-Start=4&includeGuids=1&type=4")
	})
	t.Run("count", func(t *testing.T) {
		s := plextest.New(t)
		s.SetSections(plexapi.Section{Key: "2", Type: plexapi.SectionTypeShow})
		s.SetItems("2", episode(1, 0), episode(2, 0), episode(3, 0), plexapi.Item{RatingKey: "50", Type: "show"})
		c := client(t, s)
		episodes, err := c.CountSectionItems(t.Context(), "2", plexapi.MetadataTypeEpisode)
		if err != nil || episodes != 3 {
			t.Errorf("CountSectionItems(episodes) = %d, %v; want 3", episodes, err)
		}
		shows, err := c.CountSectionItems(t.Context(), "2", 0)
		if err != nil || shows != 1 {
			t.Errorf("CountSectionItems(no type) = %d, %v; want the one show", shows, err)
		}
		wantLines(t, s,
			"GET /library/sections/2/all?X-Plex-Container-Size=1&X-Plex-Container-Start=0&type=4",
			"GET /library/sections/2/all?X-Plex-Container-Size=1&X-Plex-Container-Start=0")
	})
	t.Run("recently added", func(t *testing.T) {
		s := showServer(t, 4)
		got, err := client(t, s).RecentlyAdded(t.Context(), "2", plexapi.MetadataTypeEpisode, 102)
		if err != nil || !slices.Equal(ratingKeys(got), []string{"3", "2"}) {
			t.Errorf("RecentlyAdded() = %q, %v; want 3 then 2, newest first", ratingKeys(got), err)
		}
		wantLines(t, s, "GET /library/sections/2/all?type=4&sort=addedAt:desc&addedAt>=102&includeGuids=1")
	})
	t.Run("file search", func(t *testing.T) {
		s := showServer(t, 3)
		got, err := client(t, s).ItemsByFile(t.Context(), "2", plexapi.MetadataTypeEpisode, "/tv/e1.mkv")
		if err != nil || !slices.Equal(ratingKeys(got), []string{"1"}) {
			t.Errorf("ItemsByFile() = %q, %v; want the one episode holding the file", ratingKeys(got), err)
		}
		wantLines(t, s, "GET /library/sections/2/all?type=4&file=%2Ftv%2Fe1.mkv&X-Plex-Container-Start=0&X-Plex-Container-Size=100")
	})
}

func TestUpdatedSinceRoundTrip(t *testing.T) {
	s := plextest.New(t)
	s.SetSections(plexapi.Section{Key: "2", Type: plexapi.SectionTypeShow})
	s.SetItems("2", episode(1, 300), episode(2, 100), episode(3, 0), episode(4, 200))
	var keys []string
	for it, err := range client(t, s).UpdatedSince(t.Context(), "2", plexapi.MetadataTypeEpisode, 150, 50, nil) {
		if err != nil {
			t.Fatalf("UpdatedSince: %v", err)
		}
		keys = append(keys, it.RatingKey)
	}
	if !slices.Equal(keys, []string{"4", "1"}) {
		t.Errorf("UpdatedSince keys = %q, want 4 then 1, oldest update first", keys)
	}
	if got := s.Requests(); len(got) == 0 || got[0] != "GET /library/sections/2/all?type=4&sort=updatedAt:asc&updatedAt>=150&includeGuids=1&X-Plex-Container-Start=0&X-Plex-Container-Size=50" {
		t.Errorf("first request = %q", got)
	}
}

func TestWalkSectionItemsRoundTrip(t *testing.T) {
	t.Run("pages in order", func(t *testing.T) {
		s := showServer(t, 7)
		var keys []string
		for it, err := range client(t, s).WalkSectionItems(t.Context(), "2", plexapi.MetadataTypeEpisode, plexapi.Page{Size: 3}, nil) {
			if err != nil {
				t.Fatalf("WalkSectionItems: %v", err)
			}
			keys = append(keys, it.RatingKey)
		}
		if !slices.Equal(keys, []string{"0", "1", "2", "3", "4", "5", "6"}) {
			t.Errorf("keys = %q, want 0 to 6", keys)
		}
		wantLines(t, s,
			"GET /library/sections/2/all?X-Plex-Container-Size=3&X-Plex-Container-Start=0&includeGuids=1&type=4",
			"GET /library/sections/2/all?X-Plex-Container-Size=3&X-Plex-Container-Start=3&includeGuids=1&type=4",
			"GET /library/sections/2/all?X-Plex-Container-Size=3&X-Plex-Container-Start=6&includeGuids=1&type=4")
	})
	// A server capping every page below the request still has its whole
	// listing read: each request starts after the rows read.
	t.Run("short pages", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			n, cap   int
			size     int
			requests int
		}{
			{name: "two of three", n: 5, cap: 2, size: 3, requests: 3},
			{name: "300 of 500", n: 1500, cap: 300, size: 500, requests: 5},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := showServer(t, tc.n)
				s.SetPageCap(tc.cap)
				read := 0
				for _, err := range client(t, s).WalkSectionItems(t.Context(), "2", plexapi.MetadataTypeEpisode, plexapi.Page{Size: tc.size}, nil) {
					if err != nil {
						t.Fatalf("WalkSectionItems: %v", err)
					}
					read++
				}
				if read != tc.n || len(s.Requests()) != tc.requests {
					t.Errorf("read %d rows in %d requests, want %d in %d", read, len(s.Requests()), tc.n, tc.requests)
				}
			})
		}
	})
}

func TestByKeyRoundTrip(t *testing.T) {
	s := showServer(t, 0)
	s.SetItems("2", plexapi.Item{
		RatingKey: "42", Type: plexapi.TypeEpisode, ParentIndex: 2, Index: 5,
		Media: []plexapi.Media{{ID: 1, Part: []plexapi.Part{{ID: 10, Stream: []plexapi.Stream{
			{ID: 100, StreamType: plexapi.StreamTypeAudio, LanguageCode: "eng", Selected: true},
			{ID: 101, StreamType: plexapi.StreamTypeSubtitle, LanguageCode: "fre", Forced: true},
		}}}}},
	})
	c := client(t, s)
	it, err := c.Metadata(t.Context(), "42")
	if err != nil {
		t.Fatal(err)
	}
	st := it.Media[0].Part[0].Stream
	if it.SeasonNum() != 2 || it.EpisodeNum() != 5 || len(st) != 2 || !st[0].Selected || st[0].Default || !st[1].Forced {
		t.Errorf("Metadata() = %+v, want S2E5 with its two streams", it)
	}
	if err := c.RefreshMetadata(t.Context(), "42"); err != nil {
		t.Errorf("RefreshMetadata(held key) = %v", err)
	}
	if _, err := c.Metadata(t.Context(), "43"); !plexapi.IsUnknownAnswer(err) {
		t.Errorf("Metadata(key not held) = %v, want *UnknownAnswerError", err)
	}
	if err := c.RefreshMetadata(t.Context(), "43"); !plexapi.IsUnknownAnswer(err) {
		t.Errorf("RefreshMetadata(key not held) = %v, want *UnknownAnswerError", err)
	}
	wantLines(t, s, "GET /library/metadata/42", "PUT /library/metadata/42/refresh", "GET /library/metadata/43", "PUT /library/metadata/43/refresh")

	t.Run("recorded answer", func(t *testing.T) {
		s := plextest.New(t)
		s.Answer("GET /library/metadata/677391", captured(t, "answer-item-present"))
		it, err := client(t, s).Metadata(t.Context(), "677391")
		if err != nil || it.RatingKey != "677391" || it.Title != "2 Fast 2 Furious" {
			t.Errorf("Metadata() = %+v, %v; want the recorded item", it, err)
		}
	})
}

func TestSessionsAndHistoryRoundTrip(t *testing.T) {
	s := plextest.New(t)
	s.SetSessions(plexapi.Item{
		RatingKey: "1", SessionKey: "3", User: &plexapi.SessionUser{ID: 7, Title: "alice"},
		Player: &plexapi.Player{State: plexapi.PlayerPlaying, Local: true},
		Media:  []plexapi.Media{{ID: 55, Part: []plexapi.Part{{ID: 66, Decision: "transcode", Stream: []plexapi.Stream{{ID: 77, StreamType: plexapi.StreamTypeAudio}}}}}},
	})
	s.SetHistory(
		plexapi.HistoryEntry{RatingKey: "55", ViewedAt: 1700000100, AccountID: 7},
		plexapi.HistoryEntry{RatingKey: "54", ViewedAt: 1699999999, AccountID: 1},
	)
	c := client(t, s)
	sessions, err := c.Sessions(t.Context())
	if err != nil || len(sessions) != 1 || sessions[0].User.ID != 7 || !sessions[0].Player.Local || sessions[0].Media[0].Part[0].Stream[0].ID != 77 || sessions[0].Media[0].Part[0].Decision != "transcode" {
		t.Errorf("Sessions() = %+v, %v; want the seeded session", sessions, err)
	}
	history, err := c.History(t.Context(), 1700000000)
	if err != nil || len(history) != 1 || history[0].RatingKey != "55" || history[0].ViewedAt != 1700000100 {
		t.Errorf("History() = %+v, %v; want the one play at or after the bound", history, err)
	}
	wantLines(t, s, "GET /status/sessions", "GET /status/sessions/history/all?sort=viewedAt:desc&viewedAt>=1700000000")

	// Literal answers keep the client's own decoding pinned: a quoted
	// accountID, and a count with no rows.
	t.Run("quoted history fields", func(t *testing.T) {
		s := plextest.New(t)
		s.Answer("GET /status/sessions/history/all?sort=viewedAt:desc&viewedAt>=1700000000", plextest.Answer{
			Body: `{"MediaContainer":{"Metadata":[{"ratingKey":"55","type":"episode","accountID":"7","librarySectionID":3}]}}`,
		})
		got, err := client(t, s).History(t.Context(), 1700000000)
		if err != nil || len(got) != 1 || got[0].AccountID != 7 || got[0].LibrarySectionID != 3 {
			t.Errorf("History() = %+v, %v; want account 7 in section 3", got, err)
		}
	})
	t.Run("a count with no rows", func(t *testing.T) {
		s := plextest.New(t)
		s.Answer("GET /library/sections/2/all?X-Plex-Container-Size=1&X-Plex-Container-Start=0&type=4", plextest.Answer{Body: `{"MediaContainer":{"totalSize":4360}}`})
		s.Answer("GET /library/sections/4/all?X-Plex-Container-Size=1&X-Plex-Container-Start=0&type=4", plextest.Answer{Body: `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"7"}]}}`})
		c := client(t, s)
		if n, err := c.CountSectionItems(t.Context(), "2", plexapi.MetadataTypeEpisode); err != nil || n != 4360 {
			t.Errorf("CountSectionItems() of a count-only answer = %d, %v; want 4360", n, err)
		}
		if n, err := c.CountSectionItems(t.Context(), "4", plexapi.MetadataTypeEpisode); !plexapi.IsIncompleteRead(err) || n != 0 {
			t.Errorf("CountSectionItems() of a row under no count = %d, %v; want 0 and *IncompleteReadError", n, err)
		}
	})
}

// A section key that is not a number is refused before any request.
func TestInvalidSectionKeySendsNothing(t *testing.T) {
	s := showServer(t, 1)
	c := client(t, s)
	if _, err := c.SectionItems(t.Context(), "2; DROP"); !plexapi.IsInputError(err) {
		t.Errorf("SectionItems() = %v, want *InputError", err)
	}
	if _, err := c.CountSectionItems(t.Context(), "2; DROP", plexapi.MetadataTypeEpisode); !plexapi.IsInputError(err) {
		t.Errorf("CountSectionItems() = %v, want *InputError", err)
	}
	wantLines(t, s)
}

// The history route's count places no row, so a walk ends on the answer
// that lists none, and each page starts after the rows read.
func TestWalkHistoryRoundTrip(t *testing.T) {
	const line = "GET /status/sessions/history/all?sort=viewedAt:asc&viewedAt>=1700000000&X-Plex-Container-Start="
	for _, tc := range []struct {
		name   string
		lines  []string
		n, cap int
		size   int
	}{
		{name: "two of three", n: 5, cap: 2, size: 3, lines: []string{line + "0&X-Plex-Container-Size=3", line + "2&X-Plex-Container-Size=3", line + "4&X-Plex-Container-Size=3", line + "5&X-Plex-Container-Size=3"}},
		{name: "300 of 500", n: 1500, cap: 300, size: 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := plextest.New(t)
			rows := make([]plexapi.HistoryEntry, tc.n)
			for i := range rows {
				rows[i] = plexapi.HistoryEntry{RatingKey: strconv.Itoa(i), ViewedAt: 1700000000 + int64(i), AccountID: 1 << 40}
			}
			s.SetHistory(rows...)
			s.SetPageCap(tc.cap)
			var got []plexapi.HistoryEntry
			var errs []error
			for e, err := range client(t, s).WalkHistory(t.Context(), 1700000000, plexapi.Page{Size: tc.size}, nil) {
				if err != nil {
					errs = append(errs, err)
					continue
				}
				got = append(got, e)
			}
			if !slices.Equal(got, rows) {
				t.Errorf("WalkHistory read %d rows, want every seeded row in order, account ids whole", len(got))
			}
			ir, ok := errors.AsType[*plexapi.IncompleteReadError](errors.Join(errs...))
			if len(errs) != 1 || !ok || ir.Stop != plexapi.StopEndUnconfirmed || ir.Read != int64(tc.n) {
				t.Errorf("errors = %v, want one StopEndUnconfirmed after %d rows", errs, tc.n)
			}
			if tc.lines != nil {
				wantLines(t, s, tc.lines...)
			}
			if got, want := len(s.Requests()), (tc.n+tc.cap-1)/tc.cap+1; got != want {
				t.Errorf("requests = %d, want %d: one per capped page and the rowless answer", got, want)
			}
		})
	}
}

// Each 404 class reads as its own error: Plex's marked 404 for a route it
// does not serve, its marked 404 for a key it does not hold, and a 404
// with no X-Plex-Protocol, which something other than Plex wrote.
func TestNotFoundClassesRoundTrip(t *testing.T) {
	s := plextest.New(t)
	s.Answer("GET /statistics/resources?*", captured(t, "answer-route-missing"))
	s.Answer("GET /updater/status", captured(t, "answer-route-missing"))
	s.Answer("GET /library/metadata/9", plextest.Answer{Status: http.StatusNotFound, Unmarked: true})
	c := client(t, s)
	if _, err := c.StatisticsResources(t.Context(), 6); !errors.Is(err, plexapi.ErrRouteNotServed) {
		t.Errorf("StatisticsResources() without Plex Pass = %v, want ErrRouteNotServed", err)
	}
	if _, err := c.UpdateStatus(t.Context()); !errors.Is(err, plexapi.ErrRouteNotServed) {
		t.Errorf("UpdateStatus() on a marked 404 = %v, want ErrRouteNotServed", err)
	}
	if _, err := c.Metadata(t.Context(), "8"); !plexapi.IsUnknownAnswer(err) {
		t.Errorf("Metadata(key not held) = %v, want *UnknownAnswerError", err)
	}
	_, err := c.Metadata(t.Context(), "9")
	if se, ok := errors.AsType[*plexapi.StatusError](err); !ok || se.Code != http.StatusNotFound || !plexapi.IsConfigError(err) {
		t.Errorf("Metadata() on an unmarked 404 = %v, want a *StatusError 404 that IsConfigError reports", err)
	}
}

// recorder is a testing.TB that records Errorf instead of failing, so a
// test can read the fake's own verdicts.
type recorder struct {
	testing.TB
	errs []string
	mu   sync.Mutex
}

func (r *recorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

func (r *recorder) unmodelled() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, e := range r.errs {
		if strings.Contains(e, "is not modelled") {
			n++
		}
	}
	return n
}

// exchanges checks each answer as it passes: none may be the quiet 404,
// every one carries the marker, and a 500 comes with its own unmodelled
// verdict. A walk's requests run one at a time, so the verdict count read
// around one round trip is that exchange's.
type exchanges struct {
	t   *testing.T
	rt  http.RoundTripper
	rec *recorder
}

func (x exchanges) RoundTrip(r *http.Request) (*http.Response, error) {
	before := x.rec.unmodelled()
	resp, err := x.rt.RoundTrip(r)
	if err != nil {
		return resp, err
	}
	line := r.Method + " " + r.URL.RequestURI()
	verdicts := x.rec.unmodelled() - before
	switch {
	case resp.StatusCode == http.StatusNotFound:
		x.t.Errorf("%s fell to the quiet 404", line)
	case resp.Header.Get("X-Plex-Protocol") != "1.0":
		x.t.Errorf("%s = %d with no marker", line, resp.StatusCode)
	case resp.StatusCode == http.StatusInternalServerError && verdicts != 1:
		x.t.Errorf("%s = 500 with %d unmodelled verdicts, want 1", line, verdicts)
	case resp.StatusCode != http.StatusInternalServerError && verdicts != 0:
		x.t.Errorf("%s = %d with %d unmodelled verdicts, want none", line, resp.StatusCode, verdicts)
	}
	return resp, nil
}

// first is a walk's first error, nil when it yields none.
func first[T any](seq func(func(T, error) bool)) error {
	for _, err := range seq {
		if err != nil {
			return err
		}
	}
	return nil
}

// exported lists, from the package's own source, the exported Client
// methods (generic ones included) and the exported functions that return
// a Path or a ListPath.
func exported(t *testing.T) (methods, builders []string) {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || !fd.Name.IsExported() {
				continue
			}
			if fd.Recv != nil {
				recv := fd.Recv.List[0].Type
				if star, ok := recv.(*ast.StarExpr); ok {
					recv = star.X
				}
				if id, ok := recv.(*ast.Ident); ok && id.Name == "Client" {
					methods = append(methods, fd.Name.Name)
				}
				continue
			}
			if fd.Type.Results == nil {
				continue
			}
			for _, r := range fd.Type.Results.List {
				if id, ok := r.Type.(*ast.Ident); ok && (id.Name == "Path" || id.Name == "ListPath") {
					builders = append(builders, fd.Name.Name)
				}
			}
		}
	}
	return methods, builders
}

// notRequests send nothing or read any path a caller names. A row outside
// scriptOnlyRows is served from data.
var (
	notRequests    = []string{"BaseTransport", "BaseURL", "ForToken", "Get", "GetInto", "RedirectPolicy", "Token"}
	rawBuilders    = []string{"RawListPath", "RawPath"}
	scriptOnlyRows = []string{
		"Accounts", "Activities", "AdminAccount", "AllLeaves", "Children", "DisableSubtitles", "ItemsByGUID", "Providers",
		"SetAudioStream", "SetSubtitleStream", "ShowForEpisodeGUID", "StatisticsBandwidth", "StatisticsResources",
		"UpdateStatus", "path AllLeavesPath", "path ChildrenPath",
	}
)

type call = func(context.Context, *plexapi.Client) error

func must[P any](p P, err error) P {
	if err != nil {
		panic(err)
	}
	return p
}

// Every request a typed Client call or an exported path builder sends is
// served from data or, on a script-only route, fails the test as
// unmodelled: none falls to the quiet 404 the fake gives a route plexapi
// does not read.
func TestEveryTypedCallIsModelledOrScripted(t *testing.T) {
	methods := map[string]call{
		"Accounts":     func(ctx context.Context, c *plexapi.Client) error { _, err := c.Accounts(ctx); return err },
		"Activities":   func(ctx context.Context, c *plexapi.Client) error { _, err := c.Activities(ctx); return err },
		"AdminAccount": func(ctx context.Context, c *plexapi.Client) error { _, err := c.AdminAccount(ctx); return err },
		"AllLeaves":    func(ctx context.Context, c *plexapi.Client) error { _, err := c.AllLeaves(ctx, "20"); return err },
		"Children":     func(ctx context.Context, c *plexapi.Client) error { _, err := c.Children(ctx, "20"); return err },
		"CountSectionItems": func(ctx context.Context, c *plexapi.Client) error {
			_, err := c.CountSectionItems(ctx, "1", plexapi.MetadataTypeMovie)
			return err
		},
		"CountSectionItems with no type": func(ctx context.Context, c *plexapi.Client) error {
			_, err := c.CountSectionItems(ctx, "1", 0)
			return err
		},
		"DisableSubtitles": func(ctx context.Context, c *plexapi.Client) error { return c.DisableSubtitles(ctx, 11) },
		"FetchDirectory": func(ctx context.Context, c *plexapi.Client) error {
			_, err := c.FetchDirectory[plexapi.Section](ctx, plexapi.SectionsPath())
			return err
		},
		"FetchMetadata": func(ctx context.Context, c *plexapi.Client) error {
			_, err := c.FetchMetadata[plexapi.Item](ctx, plexapi.SessionsPath())
			return err
		},
		"FetchMetadataByKey": func(ctx context.Context, c *plexapi.Client) error {
			_, err := c.FetchMetadataByKey[plexapi.Item](ctx, "10")
			return err
		},
		"FetchMetadataList": func(ctx context.Context, c *plexapi.Client) error {
			_, err := c.FetchMetadataList[plexapi.Item](ctx, must(plexapi.SectionItemsPath("1")))
			return err
		},
		"History":  func(ctx context.Context, c *plexapi.Client) error { _, err := c.History(ctx, 0); return err },
		"Identity": func(ctx context.Context, c *plexapi.Client) error { _, err := c.Identity(ctx); return err },
		"ItemsByFile": func(ctx context.Context, c *plexapi.Client) error {
			_, err := c.ItemsByFile(ctx, "1", plexapi.MetadataTypeMovie, "/m/a.mkv")
			return err
		},
		"ItemsByGUID": func(ctx context.Context, c *plexapi.Client) error {
			_, err := c.ItemsByGUID(ctx, "imdb://tt1")
			return err
		},
		"Metadata":  func(ctx context.Context, c *plexapi.Client) error { _, err := c.Metadata(ctx, "10"); return err },
		"Providers": func(ctx context.Context, c *plexapi.Client) error { _, err := c.Providers(ctx); return err },
		"RecentlyAdded": func(ctx context.Context, c *plexapi.Client) error {
			_, err := c.RecentlyAdded(ctx, "1", plexapi.MetadataTypeMovie, 0)
			return err
		},
		"RefreshMetadata": func(ctx context.Context, c *plexapi.Client) error { return c.RefreshMetadata(ctx, "10") },
		"SectionItems":    func(ctx context.Context, c *plexapi.Client) error { _, err := c.SectionItems(ctx, "1"); return err },
		"SectionItemsPage": func(ctx context.Context, c *plexapi.Client) error {
			_, _, err := c.SectionItemsPage(ctx, "1", plexapi.MetadataTypeMovie, plexapi.Page{Size: 5})
			return err
		},
		"SectionItemsPage with no type from row 1": func(ctx context.Context, c *plexapi.Client) error {
			_, _, err := c.SectionItemsPage(ctx, "1", 0, plexapi.Page{Start: 1, Size: 5})
			return err
		},
		"Sections": func(ctx context.Context, c *plexapi.Client) error { _, err := c.Sections(ctx); return err },
		"Sessions": func(ctx context.Context, c *plexapi.Client) error { _, err := c.Sessions(ctx); return err },
		"SetAudioStream": func(ctx context.Context, c *plexapi.Client) error {
			return c.SetAudioStream(ctx, plexapi.StreamSelection{PartID: 11, StreamID: 12})
		},
		"SetSubtitleStream": func(ctx context.Context, c *plexapi.Client) error {
			return c.SetSubtitleStream(ctx, plexapi.StreamSelection{PartID: 11, StreamID: 13})
		},
		"ShowForEpisodeGUID": func(ctx context.Context, c *plexapi.Client) error {
			_, err := c.ShowForEpisodeGUID(ctx, "plex://episode/1")
			return err
		},
		"StatisticsBandwidth": func(ctx context.Context, c *plexapi.Client) error {
			_, err := c.StatisticsBandwidth(ctx, 6)
			return err
		},
		"StatisticsResources": func(ctx context.Context, c *plexapi.Client) error {
			_, err := c.StatisticsResources(ctx, 6)
			return err
		},
		"UpdateStatus": func(ctx context.Context, c *plexapi.Client) error { _, err := c.UpdateStatus(ctx); return err },
		"UpdatedSince": func(ctx context.Context, c *plexapi.Client) error {
			return first(c.UpdatedSince(ctx, "1", plexapi.MetadataTypeMovie, 0, 5, nil))
		},
		"WalkHistory": func(ctx context.Context, c *plexapi.Client) error {
			return first(c.WalkHistory(ctx, 0, plexapi.Page{Size: 5}, nil))
		},
		"WalkSectionItems": func(ctx context.Context, c *plexapi.Client) error {
			return first(c.WalkSectionItems(ctx, "1", plexapi.MetadataTypeMovie, plexapi.Page{Size: 5}, nil))
		},
	}
	list := func(p plexapi.ListPath, err error) call {
		return func(ctx context.Context, c *plexapi.Client) error {
			_, ferr := c.FetchMetadataList[plexapi.Item](ctx, must(p, err))
			return ferr
		}
	}
	meta := func(p plexapi.Path, err error) call {
		return func(ctx context.Context, c *plexapi.Client) error {
			_, ferr := c.FetchMetadata[plexapi.Item](ctx, must(p, err))
			return ferr
		}
	}
	builders := map[string]call{
		"AllLeavesPath":        meta(plexapi.AllLeavesPath("20")),
		"ChildrenPath":         meta(plexapi.ChildrenPath("20")),
		"HistoryPagePath":      meta(plexapi.HistoryPagePath(0, plexapi.Page{Size: 5})),
		"HistoryPath":          meta(plexapi.HistoryPath(0), nil),
		"RecentlyAddedPath":    list(plexapi.RecentlyAddedPath("1", plexapi.MetadataTypeMovie, 0)),
		"SectionItemsPagePath": list(plexapi.SectionItemsPagePath("1", plexapi.MetadataTypeMovie, plexapi.Page{Size: 5})),
		"SectionItemsPagePath with no type from row 1": list(plexapi.SectionItemsPagePath("1", 0, plexapi.Page{Start: 1, Size: 5})),
		"SectionItemsPath": list(plexapi.SectionItemsPath("1")),
		"SessionsPath":     meta(plexapi.SessionsPath(), nil),
		"SectionsPath": func(ctx context.Context, c *plexapi.Client) error {
			_, err := c.FetchDirectory[plexapi.Section](ctx, plexapi.SectionsPath())
			return err
		},
		"UpdatedSincePath": list(plexapi.UpdatedSincePath("1", plexapi.MetadataTypeMovie, 0)),
	}
	gotMethods, gotBuilders := exported(t)
	for _, name := range gotMethods {
		if _, ok := methods[name]; !ok && !slices.Contains(notRequests, name) {
			t.Errorf("Client.%s has no row here: say whether the fake serves its request from data or as unmodelled", name)
		}
	}
	for _, name := range gotBuilders {
		if _, ok := builders[name]; !ok && !slices.Contains(rawBuilders, name) {
			t.Errorf("%s has no row here: say whether the fake serves its path from data or as unmodelled", name)
		}
	}
	rows := maps.Clone(methods)
	for name, c := range builders {
		rows["path "+name] = c
	}
	for _, name := range scriptOnlyRows {
		if _, ok := rows[name]; !ok {
			t.Errorf("scriptOnlyRows names %s, which has no row", name)
		}
	}
	for name, call := range rows {
		t.Run(name, func(t *testing.T) {
			rec := &recorder{TB: t}
			s := plextest.New(rec)
			// Six items and six plays under a page cap of 5, so every call
			// that pages reads a second page.
			s.SetPageCap(5)
			s.SetSections(plexapi.Section{Key: "1", Type: plexapi.SectionTypeMovie})
			items := make([]plexapi.Item, 6)
			plays := make([]plexapi.HistoryEntry, 6)
			for i := range items {
				items[i] = plexapi.Item{
					RatingKey: strconv.Itoa(10 + i), Type: "movie", AddedAt: int64(1 + i), UpdatedAt: int64(1 + i),
					Media: []plexapi.Media{{ID: plexapi.FlexInt(1 + i), Part: []plexapi.Part{{ID: plexapi.FlexInt(11 + i), File: fmt.Sprintf("/m/%c.mkv", 'a'+i)}}}},
				}
				plays[i] = plexapi.HistoryEntry{RatingKey: items[i].RatingKey, ViewedAt: int64(1 + i), AccountID: 1}
			}
			s.SetItems("1", items...)
			s.SetHistory(plays...)
			c, err := plexapi.New("http://plex.test", masked.NewSecret(plextest.Token),
				plexapi.WithHTTPClient(&http.Client{Transport: exchanges{t: t, rt: s.Transport(), rec: rec}}))
			if err != nil {
				t.Fatal(err)
			}
			err = call(t.Context(), c)
			if len(s.Requests()) == 0 {
				t.Fatal("the call sent nothing")
			}
			// No recorded answer measures a rowless page's count, so a history
			// walk ends unconfirmed (testdata/README.md).
			ir, walkEnd := errors.AsType[*plexapi.IncompleteReadError](err)
			served := err == nil && name != "WalkHistory" || name == "WalkHistory" && walkEnd && ir.Stop == plexapi.StopEndUnconfirmed
			if want := !slices.Contains(scriptOnlyRows, name); served != want || served == (rec.unmodelled() > 0) {
				t.Errorf("err = %v with %d unmodelled verdicts, want served from data %t (requests %q)", err, rec.unmodelled(), want, s.Requests())
			}
		})
	}
}
