package plexapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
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
		plexapi.HistoryEntry{RatingKey: "55", ViewedAt: 1700000100, AccountID: 1 << 40},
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

func (r *recorder) unmodelled() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.ContainsFunc(r.errs, func(e string) bool { return strings.Contains(e, "is not modelled") })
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

// notRequests are the Client methods that send nothing to the server, and
// Get, which reads any path a caller names.
var notRequests = []string{"BaseTransport", "BaseURL", "ForToken", "Get", "RedirectPolicy", "Token"}

// Every request a typed Client method sends is either served from data or
// fails the test as unmodelled: none falls to the quiet 404 the fake gives
// a route plexapi does not read.
func TestEveryTypedCallIsModelledOrScripted(t *testing.T) {
	calls := map[string]func(context.Context, *plexapi.Client) error{
		"Accounts":     func(ctx context.Context, c *plexapi.Client) error { _, err := c.Accounts(ctx); return err },
		"Activities":   func(ctx context.Context, c *plexapi.Client) error { _, err := c.Activities(ctx); return err },
		"AdminAccount": func(ctx context.Context, c *plexapi.Client) error { _, err := c.AdminAccount(ctx); return err },
		"AllLeaves":    func(ctx context.Context, c *plexapi.Client) error { _, err := c.AllLeaves(ctx, "20"); return err },
		"Children":     func(ctx context.Context, c *plexapi.Client) error { _, err := c.Children(ctx, "20"); return err },
		"CountSectionItems": func(ctx context.Context, c *plexapi.Client) error {
			_, err := c.CountSectionItems(ctx, "1", plexapi.MetadataTypeMovie)
			return err
		},
		"DisableSubtitles": func(ctx context.Context, c *plexapi.Client) error { return c.DisableSubtitles(ctx, 11) },
		"History":          func(ctx context.Context, c *plexapi.Client) error { _, err := c.History(ctx, 0); return err },
		"Identity":         func(ctx context.Context, c *plexapi.Client) error { _, err := c.Identity(ctx); return err },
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
	ct := reflect.TypeFor[*plexapi.Client]()
	for m := range ct.Methods() {
		name := m.Name
		if _, ok := calls[name]; !ok && !slices.Contains(notRequests, name) {
			t.Errorf("Client.%s has no row here: say whether the fake serves its request from data or as unmodelled", name)
		}
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			rec := &recorder{TB: t}
			s := plextest.New(rec)
			s.SetSections(plexapi.Section{Key: "1", Type: plexapi.SectionTypeMovie})
			s.SetItems("1", plexapi.Item{
				RatingKey: "10", Type: "movie", AddedAt: 1, UpdatedAt: 1,
				Media: []plexapi.Media{{ID: 1, Part: []plexapi.Part{{ID: 11, File: "/m/a.mkv"}}}},
			})
			s.SetHistory(plexapi.HistoryEntry{RatingKey: "10", ViewedAt: 1, AccountID: 1})
			err := call(t.Context(), client(t, s))
			ir, walkEnd := errors.AsType[*plexapi.IncompleteReadError](err)
			if err != nil && !rec.unmodelled() && (!walkEnd || ir.Stop != plexapi.StopEndUnconfirmed) {
				t.Errorf("%s = %v with no unmodelled verdict: its request fell to the quiet 404 (requests %q)", name, err, s.Requests())
			}
		})
	}
}
