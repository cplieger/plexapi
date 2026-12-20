package plexapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/httpclient/v2"
	"github.com/cplieger/go/masked"
	"github.com/cplieger/go/masked/maskedtest"
	"github.com/cplieger/go/xmlx"
)

// pastTheEnd is what the measured server answers a paged request whose start
// sits past the rows its route holds: the start echoed, no row, and the count
// of the listing (testdata/README.md, "A nonzero start's offset echo"). body
// is the window the same server answered at start 0.
func pastTheEnd(t *testing.T, body, start string) []byte {
	t.Helper()
	var env struct {
		MediaContainer struct {
			Metadata []json.RawMessage `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		t.Errorf("fixture body: %v", err)
	}
	return []byte(fmt.Sprintf(`{"MediaContainer":{"offset":%s,"size":0,"totalSize":%d,"Metadata":[]}}`,
		start, len(env.MediaContainer.Metadata)))
}

// fixtureServer serves canned JSON per path prefix and records requests. It
// sets X-Plex-Protocol on every answer, the 404 included, because the rule
// that reads it must be exercised against an answer a Plex server wrote.
func fixtureServer(t *testing.T, routes map[string]string) (*httptest.Server, *[]string) {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.RequestURI)
		w.Header().Set(plexProtocolHeader, "1.0")
		// Longest matching prefix wins: a bare "/" route would otherwise
		// shadow everything on random map order.
		best := ""
		for prefix := range routes {
			if strings.HasPrefix(r.URL.Path, prefix) && len(prefix) > len(best) {
				best = prefix
			}
		}
		if best == "" {
			http.NotFound(w, r)
			return
		}
		if start := r.URL.Query().Get("X-Plex-Container-Start"); start != "" && start != "0" {
			_, _ = w.Write(pastTheEnd(t, routes[best], start))
			return
		}
		_, _ = w.Write([]byte(routes[best]))
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func TestSections(t *testing.T) {
	srv, _ := fixtureServer(t, map[string]string{
		"/library/sections": `{"MediaContainer":{"Directory":[
			{"key":"1","title":"Movies","type":"movie"},
			{"key":"2","title":"TV","type":"show"}]}}`,
	})
	got, err := newTestClient(t, srv).Sections(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Key != "1" || got[1].Type != SectionTypeShow {
		t.Errorf("Sections = %+v", got)
	}
}

func TestSectionItems(t *testing.T) {
	srv, seen := fixtureServer(t, map[string]string{
		"/library/sections/2/all": `{"MediaContainer":{"Metadata":[
			{"ratingKey":"100","title":"Show A","year":2020,"guid":"plex://show/abc",
			 "Guid":[{"id":"tvdb://81189"},{"id":"imdb://tt0903747"}]}]}}`,
	})
	got, err := newTestClient(t, srv).SectionItems(t.Context(), "2")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].RatingKey != "100" || len(got[0].GUIDs) != 2 {
		t.Errorf("SectionItems = %+v", got)
	}
	if (*seen)[0] != "GET /library/sections/2/all?X-Plex-Container-Size=1000&X-Plex-Container-Start=0&includeGuids=1" {
		t.Errorf("request = %q", (*seen)[0])
	}
	// Invalid section key must be rejected before any request.
	if _, err := newTestClient(t, srv).SectionItems(t.Context(), "2; DROP"); err == nil {
		t.Error("non-numeric section key accepted")
	}

	t.Run("the recorded row's external GUIDs decode", func(t *testing.T) {
		items, err := newTestClient(t, recordedServer(t, "movie-two-sidecars.json")).SectionItems(t.Context(), "2")
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != 1 {
			t.Fatalf("items = %d, want the one recorded row", len(items))
		}
		var ids []string
		for _, g := range items[0].GUIDs {
			ids = append(ids, g.ID)
		}
		if want := []string{"imdb://tt0062622", "tmdb://62", "tvdb://242"}; !slices.Equal(ids, want) {
			t.Errorf("GUIDs = %q, want %q", ids, want)
		}
	})
}

// No capture covers includeGuids=1 on a section page, since the recorded
// listings predate the query, so the request is pinned against a fake server
// and the row shape it asks for against the by-key recording above.
func TestSectionItemsPageAsksForGuids(t *testing.T) {
	c, ps := newPageServer(t, listing(6))
	if _, _, err := c.SectionItemsPage(t.Context(), "2", MetadataTypeEpisode, Page{Start: 4, Size: 2}); err != nil {
		t.Fatal(err)
	}
	want := []string{"X-Plex-Container-Size=2&X-Plex-Container-Start=4&includeGuids=1&type=4"}
	if got := ps.recorded(); !slices.Equal(got, want) {
		t.Errorf("RawQuery = %q, want %q", got, want)
	}
}

func TestRecentlyAddedWireFilter(t *testing.T) {
	srv, seen := fixtureServer(t, map[string]string{
		"/library/sections/2/all": `{"MediaContainer":{"Metadata":[]}}`,
	})
	_, err := newTestClient(t, srv).RecentlyAdded(t.Context(), "2", MetadataTypeEpisode, 1700000000)
	if err != nil {
		t.Fatal(err)
	}
	// The literal single-char `>=` operator is a wire contract: Plex
	// silently ignores an encoded or doubled operator and returns the
	// unfiltered listing.
	if !strings.Contains((*seen)[0], "addedAt>=1700000000") {
		t.Errorf("request %q lacks literal addedAt>= filter", (*seen)[0])
	}
	if !strings.Contains((*seen)[0], "type=4") {
		t.Errorf("request %q lacks type filter", (*seen)[0])
	}
}

func TestHistoryWireFilter(t *testing.T) {
	srv, seen := fixtureServer(t, map[string]string{
		"/status/sessions/history/all": `{"MediaContainer":{"Metadata":[
			{"ratingKey":"55","type":"episode","accountID":"7","librarySectionID":3}]}}`,
	})
	got, err := newTestClient(t, srv).History(t.Context(), 1700000000)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || int(got[0].AccountID) != 7 || int(got[0].LibrarySectionID) != 3 {
		t.Errorf("History = %+v", got)
	}
	if !strings.Contains((*seen)[0], "viewedAt>=1700000000") {
		t.Errorf("request %q lacks literal viewedAt>= filter", (*seen)[0])
	}
}

func TestMetadataPolymorphic(t *testing.T) {
	srv, _ := fixtureServer(t, map[string]string{
		"/library/metadata/42": `{"MediaContainer":{"Metadata":[
			{"ratingKey":"42","type":"episode","title":"Ep","parentIndex":"2","index":5,
			 "grandparentTitle":"Show","Media":[{"id":1,"Part":[{"id":10,"Stream":[
				{"id":100,"streamType":2,"languageCode":"eng","selected":true},
				{"id":101,"streamType":3,"languageCode":"fre","forced":true},
				{"id":102,"streamType":3,"languageCode":"eng","default":true},
				{"id":103,"streamType":1}]}]}]}]}}`,
	})
	it, err := newTestClient(t, srv).Metadata(t.Context(), "42")
	if err != nil {
		t.Fatal(err)
	}
	if it.SeasonNum() != 2 || it.EpisodeNum() != 5 {
		t.Errorf("S%dE%d, want S2E5 (FlexInt string+number)", it.SeasonNum(), it.EpisodeNum())
	}
	streams := it.Media[0].Part[0].Stream
	if !streams[0].IsAudio() || !streams[1].IsSubtitle() || !streams[1].Forced || !streams[3].IsVideo() || streams[0].IsVideo() {
		t.Errorf("streams = %+v", streams)
	}
	if streams[0].Default || streams[1].Default || !streams[2].Default {
		t.Errorf("Default = %v, %v, %v; want false, false, true (Plex omits default when false)",
			streams[0].Default, streams[1].Default, streams[2].Default)
	}
}

func TestMetadataKeylessAnswerIsUnknown(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "empty body", body: ``},
		{name: "null", body: `null`},
		{name: "empty object", body: `{}`},
		{name: "empty container", body: `{"MediaContainer":{}}`},
		{name: "no rows", body: `{"MediaContainer":{"Metadata":[]}}`},
		{name: "another key", body: `{"MediaContainer":{"Metadata":[{"ratingKey":"43"}]}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _ := fixtureServer(t, map[string]string{"/library/metadata/42": tt.body})
			_, err := newTestClient(t, srv).Metadata(t.Context(), "42")
			if !IsUnknownAnswer(err) {
				t.Fatalf("err = %v, want *UnknownAnswerError", err)
			}
			ua, _ := errors.AsType[*UnknownAnswerError](err)
			if ua.Code != http.StatusOK {
				t.Errorf("Code = %d, want 200", ua.Code)
			}
			if !strings.Contains(err.Error(), "GET /library/metadata/42") {
				t.Errorf("message %q does not name the call", err)
			}
			if strings.Contains(err.Error(), "token") {
				t.Errorf("message %q blames a credential, which answers 404 and never this 200", err)
			}
		})
	}
}

func TestMetadataAnswersWithTheAskedKey(t *testing.T) {
	answer := loadAnswer(t, "answer-item-present")
	srv, _ := fixtureServer(t, map[string]string{"/library/metadata/677391": answer.Body})
	it, err := newTestClient(t, srv).Metadata(t.Context(), "677391")
	if err != nil {
		t.Fatal(err)
	}
	if it.RatingKey != "677391" || it.Title != "2 Fast 2 Furious" {
		t.Errorf("Metadata = %q %q, want the asked key's item", it.RatingKey, it.Title)
	}
}

func TestRefreshMetadataRequest(t *testing.T) {
	var method, uri, token string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		method, uri, token = r.Method, r.RequestURI, r.Header.Get("X-Plex-Token")
	}))
	defer srv.Close()
	if err := newTestClient(t, srv).RefreshMetadata(t.Context(), "42"); err != nil {
		t.Fatal(err)
	}
	if got := method + " " + uri; got != "PUT /library/metadata/42/refresh" {
		t.Errorf("request = %q, want PUT /library/metadata/42/refresh", got)
	}
	if token != "test-token" {
		t.Errorf("X-Plex-Token = %q, want test-token", token)
	}
}

func TestRefreshMetadataRejectsInvalidRatingKey(t *testing.T) {
	var uris []string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		uris = append(uris, r.RequestURI)
	}))
	defer srv.Close()
	c := newTestClient(t, srv)
	for _, tc := range []struct {
		name string
		key  RatingKey
	}{
		{"empty", ""},
		{"letters", "abc"},
		{"path segment", "show/42"},
		{"dot segment", "42/../1"},
		{"space", "4 2"},
		{"negative", "-1"},
		{"signed", "+1"},
		{"leading zero", "0042"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, want := metadataPath(tc.key)
			err := c.RefreshMetadata(t.Context(), tc.key)
			if want == nil || err == nil || err.Error() != want.Error() {
				t.Errorf("RefreshMetadata(%q) = %v, want the rating-key check's %v", tc.key, err, want)
			}
		})
	}
	if len(uris) != 0 {
		t.Fatalf("server received %q for invalid keys, want no request", uris)
	}
}

func TestRefreshMetadataNeverRetried(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	err := newTestClient(t, srv).RefreshMetadata(t.Context(), "42")
	if se, ok := errors.AsType[*StatusError](err); !ok || se.Code != http.StatusServiceUnavailable {
		t.Errorf("RefreshMetadata on 503 = %v, want StatusError 503", err)
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("requests = %d, want 1", n)
	}
}

func TestRefreshMetadataRefusesRedirect(t *testing.T) {
	var followed atomic.Bool
	evil := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		followed.Store(true)
	}))
	defer evil.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evil.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	err := newTestClient(t, srv).RefreshMetadata(t.Context(), "42")
	if se, ok := errors.AsType[*StatusError](err); !ok || se.Code != http.StatusTemporaryRedirect {
		t.Errorf("RefreshMetadata through 307 = %v, want StatusError 307", err)
	}
	if followed.Load() {
		t.Error("client followed the redirect")
	}
}

func TestChildrenAndAllLeaves(t *testing.T) {
	srv, seen := fixtureServer(t, map[string]string{
		"/library/metadata/7/children":  `{"MediaContainer":{"Metadata":[{"ratingKey":"71"}]}}`,
		"/library/metadata/7/allLeaves": `{"MediaContainer":{"Metadata":[{"ratingKey":"72"},{"ratingKey":"73"}]}}`,
	})
	c := newTestClient(t, srv)
	kids, err := c.Children(t.Context(), "7")
	if err != nil || len(kids) != 1 {
		t.Errorf("Children = %v, %v", kids, err)
	}
	leaves, err := c.AllLeaves(t.Context(), "7")
	if err != nil || len(leaves) != 2 {
		t.Errorf("AllLeaves = %v, %v", leaves, err)
	}
	joined := strings.Join(*seen, " ")
	if !strings.Contains(joined, "/children") || !strings.Contains(joined, "/allLeaves") {
		t.Errorf("requests = %v", *seen)
	}
}

func TestShowForEpisodeGUID(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "single show", want: "9", body: `{"MediaContainer":{"Metadata":[
			{"grandparentRatingKey":"9"},{"grandparentRatingKey":"9"}]}}`},
		{name: "no matches yields empty", want: "", body: `{"MediaContainer":{"Metadata":[]}}`},
		// A GUID can name a movie or a show (ItemsByGUID's own example,
		// imdb://tt0903747, is such a GUID). Those rows carry no
		// grandparentRatingKey, and the honest answer is that the GUID named no
		// episode, not that the answer held a bad rating key.
		{name: "match that is no episode names no show", want: "", body: `{"MediaContainer":{"Metadata":[
			{"ratingKey":"7","type":"movie"}]}}`},
		{name: "episode beside a match that is no episode", want: "9", body: `{"MediaContainer":{"Metadata":[
			{"ratingKey":"7","type":"show"},{"grandparentRatingKey":"9"}]}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, seen := fixtureServer(t, map[string]string{"/library/all": tt.body})
			got, err := newTestClient(t, srv).ShowForEpisodeGUID(t.Context(), "plex://episode/abc")
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("show = %q, want %q", got, tt.want)
			}
			if !strings.Contains((*seen)[0], "guid=plex%3A%2F%2Fepisode%2Fabc") {
				t.Errorf("request = %q, want encoded guid param", (*seen)[0])
			}
		})
	}
	// An ambiguous GUID is its own signal: answering ("", nil) would read at a
	// caller exactly like "no show matched", which is a decision it must not
	// take from matches that disagree.
	t.Run("matches disagreeing on their show", func(t *testing.T) {
		body := `{"MediaContainer":{"Metadata":[
			{"grandparentRatingKey":"9"},{"grandparentRatingKey":"8"}]}}`
		srv, _ := fixtureServer(t, map[string]string{"/library/all": body})
		got, err := newTestClient(t, srv).ShowForEpisodeGUID(t.Context(), "plex://episode/abc")
		if !errors.Is(err, ErrAmbiguousGUID) {
			t.Fatalf("err = %v, want ErrAmbiguousGUID", err)
		}
		if got != "" {
			t.Errorf("show = %q with an error, want %q", got, "")
		}
		if !strings.Contains(err.Error(), "GET /library/all") {
			t.Errorf("message %q does not name the call", err)
		}
		if strings.Contains(err.Error(), "abc") {
			t.Errorf("message %q renders the GUID searched, a caller-supplied value", err)
		}
	})
	const invalidGrandparentMessage = "plex GET /library/all: Plex answered 200 with a grandparentRatingKey " +
		"that breaks the rating key rule (invalid rating key: a rating key must be a canonical decimal integer), " +
		"so the answer names no show a read can use: a Plex server writes every rating key that way, while a " +
		"wrong base URL, a non-Plex origin or a proxy answers whatever it holds"
	for _, gp := range []string{"nope", "0", "007", "-7", "9223372036854775808", "Bearer abc123def"} {
		t.Run("refused grandparent "+gp, func(t *testing.T) {
			body := `{"MediaContainer":{"Metadata":[{"grandparentRatingKey":"` + gp + `"}]}}`
			srv, _ := fixtureServer(t, map[string]string{"/library/all": body})
			got, err := newTestClient(t, srv).ShowForEpisodeGUID(t.Context(), "plex://episode/abc")
			if err == nil {
				t.Fatalf("show = %q, want an error for a key the library will not read", got)
			}
			if got != "" {
				t.Errorf("show = %q with an error, want %q", got, "")
			}
			// The exact text proves no part of the answer's key, nor the GUID
			// searched, reaches the message, whatever the key held.
			if got := fmt.Sprintf("%+v", err); got != invalidGrandparentMessage {
				t.Errorf("err = %q, want %q", got, invalidGrandparentMessage)
			}
			ua, ok := errors.AsType[*UnknownAnswerError](err)
			if !ok || ua.Method != http.MethodGet || ua.Path != "/library/all" || ua.Code != http.StatusOK {
				t.Fatalf("err = %#v, want *UnknownAnswerError GET /library/all 200", err)
			}
			if errors.Unwrap(err) != nil {
				t.Errorf("err wraps %v, want no cause that could render the key", errors.Unwrap(err))
			}
			if IsInputError(err) {
				t.Errorf("err = %v is an *InputError, but the refused key is the server's, not the caller's", err)
			}
			if ua.IsTransient() || httpclient.IsTransient(err) {
				t.Errorf("err = %v is transient, but the same origin answers the same key", err)
			}
		})
	}
	// An empty GUID names nothing to match, and no row set is an honest answer
	// to it: zero rows read at a caller exactly like a GUID the library holds
	// no item for, so an unset GUID field must not buy that answer.
	t.Run("empty guid is refused before any request", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			t.Errorf("an empty GUID reached the server: %s %s", r.Method, r.RequestURI)
		}))
		defer srv.Close()
		c := newTestClient(t, srv)
		items, err := c.ItemsByGUID(t.Context(), "")
		if err == nil || !strings.Contains(err.Error(), "invalid GUID") {
			t.Errorf("ItemsByGUID(\"\") = %v, %v, want an invalid-GUID rejection", items, err)
		}
		if items != nil {
			t.Errorf("ItemsByGUID(\"\") = %v with an error, want no rows", items)
		}
		show, err := c.ShowForEpisodeGUID(t.Context(), "")
		if err == nil || !strings.Contains(err.Error(), "invalid GUID") {
			t.Errorf("ShowForEpisodeGUID(\"\") = %q, %v, want an invalid-GUID rejection", show, err)
		}
		if show != "" {
			t.Errorf("ShowForEpisodeGUID(\"\") = %q with an error, want %q", show, "")
		}
	})
}

// An answer listing rows under no totalSize places them in no listing, so the
// page read refuses it instead of reporting a total of 0.
func TestSectionItemsPageMissingTotal(t *testing.T) {
	srv, _ := fixtureServer(t, map[string]string{
		"/library/sections/2/all": `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"7","title":"Movie"}]}}`,
	})
	items, total, err := newTestClient(t, srv).SectionItemsPage(t.Context(), "2", 0, Page{Size: 1})
	iw, ok := errors.AsType[*IncompleteReadError](err)
	if !ok {
		t.Fatalf("err = %v (%T), want *IncompleteReadError", err, err)
	}
	if iw.Stop != StopNoTotal || iw.Total != 0 {
		t.Errorf("Stop, Total = %v, %d, want %v and 0: the answer advertised none", iw.Stop, iw.Total, StopNoTotal)
	}
	if len(items) != 0 || total != 0 {
		t.Errorf("SectionItemsPage = %d items, total %d with an error, want no row and 0", len(items), total)
	}
}

// A count below the rows the answer listed, which every negative count is,
// contradicts the envelope's own numbers: the one-shot reads refuse it as the
// walks refuse it, rather than handing back a count no answer supports.
func TestOneShotReadsRefuseACountBelowTheirRows(t *testing.T) {
	const negative = `{"MediaContainer":{"totalSize":-1}}`

	t.Run("a page under a negative count", func(t *testing.T) {
		srv, _ := fixtureServer(t, map[string]string{"/library/sections/2/all": negative})
		items, total, err := newTestClient(t, srv).SectionItemsPage(t.Context(), "2", 0, Page{Size: 1})
		if err == nil || !strings.Contains(err.Error(), "server sent 0 rows of a listing of -1 (totalSize wrong)") {
			t.Fatalf("err = %v, want the wire fault naming 0 rows of -1", err)
		}
		if len(items) != 0 || total != 0 {
			t.Errorf("SectionItemsPage = %d items, total %d with an error, want no row and 0", len(items), total)
		}
	})
	t.Run("a page counting fewer rows than it listed", func(t *testing.T) {
		srv, _ := fixtureServer(t, map[string]string{
			"/library/sections/2/all": `{"MediaContainer":{"totalSize":1,"size":2,"Metadata":[{"ratingKey":"7"},{"ratingKey":"8"}]}}`,
		})
		items, total, err := newTestClient(t, srv).SectionItemsPage(t.Context(), "2", 0, Page{Size: 2})
		if err == nil || !strings.Contains(err.Error(), "server sent 2 rows of a listing of 1 (totalSize wrong)") {
			t.Fatalf("err = %v, want the wire fault naming 2 rows of 1", err)
		}
		if len(items) != 0 || total != 0 {
			t.Errorf("SectionItemsPage = %d items, total %d with an error, want no row and 0", len(items), total)
		}
	})
	t.Run("a count under a negative count", func(t *testing.T) {
		srv, _ := fixtureServer(t, map[string]string{"/library/sections/4/all": negative})
		got, err := newTestClient(t, srv).CountSectionItems(t.Context(), "4", 4)
		if err == nil || !strings.Contains(err.Error(), "server sent 0 rows of a listing of -1 (totalSize wrong)") {
			t.Fatalf("err = %v, want the wire fault naming 0 rows of -1", err)
		}
		if got != 0 {
			t.Errorf("count = %d with an error, want 0", got)
		}
	})
	t.Run("a count below the row it listed", func(t *testing.T) {
		srv, _ := fixtureServer(t, map[string]string{
			"/library/sections/4/all": `{"MediaContainer":{"totalSize":0,"size":1,"Metadata":[{"ratingKey":"7"}]}}`,
		})
		got, err := newTestClient(t, srv).CountSectionItems(t.Context(), "4", 4)
		if err == nil || !strings.Contains(err.Error(), "server sent 1 rows of a listing of 0 (totalSize wrong)") {
			t.Fatalf("err = %v, want the wire fault naming 1 row of 0", err)
		}
		if got != 0 {
			t.Errorf("count = %d with an error, want 0", got)
		}
	})
}

func TestCountSectionItems(t *testing.T) {
	srv, seen := fixtureServer(t, map[string]string{
		"/library/sections/2/all": `{"MediaContainer":{"totalSize":4360}}`,
	})
	got, err := newTestClient(t, srv).CountSectionItems(t.Context(), "2", 4)
	if err != nil {
		t.Fatal(err)
	}
	if got != 4360 {
		t.Errorf("totalSize = %d", got)
	}
	req := (*seen)[0]
	for _, want := range []string{"type=4", "X-Plex-Container-Start=0", "X-Plex-Container-Size=1"} {
		if !strings.Contains(req, want) {
			t.Errorf("request %q lacks %q", req, want)
		}
	}

	t.Run("unfiltered omits type param", func(t *testing.T) {
		srv2, seen2 := fixtureServer(t, map[string]string{
			"/library/sections/3/all": `{"MediaContainer":{"totalSize":12}}`,
		})
		got, err := newTestClient(t, srv2).CountSectionItems(t.Context(), "3", 0)
		if err != nil {
			t.Fatal(err)
		}
		if got != 12 {
			t.Errorf("totalSize = %d", got)
		}
		if strings.Contains((*seen2)[0], "type=") {
			t.Errorf("unfiltered request %q must not carry a type param", (*seen2)[0])
		}
	})
	t.Run("a row under no totalSize counts nothing", func(t *testing.T) {
		srv3, _ := fixtureServer(t, map[string]string{
			"/library/sections/4/all": `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"7"}]}}`,
		})
		got, err := newTestClient(t, srv3).CountSectionItems(t.Context(), "4", 4)
		if !IsIncompleteRead(err) {
			t.Fatalf("err = %v (%T), want *IncompleteReadError", err, err)
		}
		if got != 0 {
			t.Errorf("count = %d with an error, want 0", got)
		}
	})
	t.Run("invalid section key rejected before any request", func(t *testing.T) {
		c, _ := New("http://plex:32400", masked.NewSecret("tok"))
		if _, err := c.CountSectionItems(t.Context(), "3; DROP", 4); err == nil {
			t.Error("non-numeric section key accepted")
		}
	})
}

// TestSessionsDecodesSessionGraph pins the LIVE /status/sessions wire shape,
// quoted ids included (verified 2026-08-21 against Plex 1.43.3): Media.id,
// Part.id and Stream.id arrive as JSON strings here while the same fields
// on /library/metadata/<key> arrive as bare numbers (TestMetadataPolymorphic
// pins that side).
func TestSessionsDecodesSessionGraph(t *testing.T) {
	srv, _ := fixtureServer(t, map[string]string{
		"/status/sessions": `{"MediaContainer":{"Metadata":[
			{"ratingKey":"1","sessionKey":"3","title":"Movie",
			 "User":{"id":"7","title":"alice"},
			 "Player":{"device":"TV","product":"Plex for LG","state":"playing","machineIdentifier":"m1","local":true},
			 "Session":{"location":"lan","bandwidth":20000},
			 "TranscodeSession":{"videoDecision":"transcode","audioDecision":"copy"},
			 "Media":[{"id":"55","videoResolution":"1080","bitrate":8000,
				"Part":[{"id":"66","decision":"transcode","Stream":[
					{"id":"77","streamType":2,"languageCode":"eng","selected":true}]}]}]}]}}`,
	})
	got, err := newTestClient(t, srv).Sessions(t.Context())
	if err != nil {
		t.Fatalf("Sessions() = %v, want a decoded session", err)
	}
	if len(got) != 1 {
		t.Fatalf("Sessions() returned %d sessions, want 1", len(got))
	}
	s := got[0]
	if s.User == nil || s.User.Title != "alice" || int(s.User.ID) != 7 {
		t.Errorf("User = %+v", s.User)
	}
	if s.Player == nil || !s.Player.Local || s.Player.MachineIdentifier != "m1" || s.Player.State != PlayerPlaying {
		t.Errorf("Player = %+v", s.Player)
	}
	if s.TranscodeSession == nil || s.TranscodeSession.VideoDecision != "transcode" {
		t.Errorf("TranscodeSession = %+v", s.TranscodeSession)
	}
	if s.Media[0].VideoResolution != "1080" || s.Media[0].Part[0].Decision != "transcode" {
		t.Errorf("Media = %+v", s.Media)
	}
	if got, want := int(s.Media[0].ID), 55; got != want {
		t.Errorf("Media[0].ID = %d, want %d (quoted id on /status/sessions)", got, want)
	}
	if got, want := int(s.Media[0].Part[0].ID), 66; got != want {
		t.Errorf("Part[0].ID = %d, want %d (quoted id on /status/sessions)", got, want)
	}
	if got, want := int(s.Media[0].Part[0].Stream[0].ID), 77; got != want {
		t.Errorf("Stream[0].ID = %d, want %d (quoted id on /status/sessions)", got, want)
	}
}

// TestIdentityAndAdminAccount pins the real /accounts shape (verified live
// 2026-07 against Plex 1.43.3): the id-0 managed placeholder comes first,
// the owner is id 1, and shared users follow under their plex.tv global
// ids. The `seen` assertion pins that AdminAccount never consults
// /myplex/account.
func TestIdentityAndAdminAccount(t *testing.T) {
	srv, seen := fixtureServer(t, map[string]string{
		"/myplex/account": `{"MyPlex":{"username":"admin@example.com"}}`,
		"/accounts": `{"MediaContainer":{"Account":[
			{"id":0,"name":""},{"id":1,"name":"Owner"},{"id":19646554,"name":"kid"}]}}`,
		"/": `{"MediaContainer":{"friendlyName":"borg","machineIdentifier":"m-1",
			"version":"1.41.0","platform":"Linux","myPlexSubscription":true,
			"transcoderActiveVideoSessions":2}}`,
	})
	c := newTestClient(t, srv)

	id, err := c.Identity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if id.FriendlyName != "borg" || !id.MyPlexSubscription || id.TranscoderActiveVideoSessions != 2 {
		t.Errorf("Identity = %+v", id)
	}

	acct, err := c.AdminAccount(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if acct.ID != 1 || acct.Name != "Owner" {
		t.Errorf("AdminAccount = %+v, want ID=1 Name=Owner", acct)
	}
	for _, req := range *seen {
		if strings.Contains(req, "/myplex/account") {
			t.Errorf("AdminAccount consulted /myplex/account (%s); owner resolution must use /accounts id 1 only", req)
		}
	}
}

// TestIdentityRefusesAnEnvelopeNamingNoServer pins that an envelope whose
// machineIdentifier is missing or empty is an unknown answer: a caller pinning
// the server on first contact must not be able to remember "".
func TestIdentityRefusesAnEnvelopeNamingNoServer(t *testing.T) {
	for _, tt := range []struct{ name, body string }{
		{name: "no machineIdentifier", body: `{"MediaContainer":{"friendlyName":"borg","version":"1.41.0"}}`},
		{name: "empty machineIdentifier", body: `{"MediaContainer":{"friendlyName":"borg","machineIdentifier":""}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv, _ := fixtureServer(t, map[string]string{"/": tt.body})
			id, err := newTestClient(t, srv).Identity(t.Context())
			if id != nil {
				t.Errorf("Identity = %+v, want no identity", id)
			}
			ua, ok := errors.AsType[*UnknownAnswerError](err)
			if !ok || !IsUnknownAnswer(err) {
				t.Fatalf("err = %v (%T), want *UnknownAnswerError", err, err)
			}
			if ua.Code != http.StatusOK || ua.Method != http.MethodGet || ua.Path != "/" {
				t.Errorf("UnknownAnswerError = %+v, want GET / with Code 200", ua)
			}
			if httpclient.IsTransient(err) {
				t.Error("the same origin answers the same way, so this is not worth re-asking")
			}
			if msg := err.Error(); !strings.Contains(msg, "plex GET /: ") || !strings.Contains(msg, "no machineIdentifier") {
				t.Errorf("message %q does not name the call and the missing identifier", msg)
			}
		})
	}
}

// TestAdminAccountPlaceholderNeverMatches pins the exact production
// failure: an accounts list whose only empty-name entry is the id-0
// placeholder must never resolve as the admin when the owner is absent.
func TestAdminAccountPlaceholderNeverMatches(t *testing.T) {
	srv, _ := fixtureServer(t, map[string]string{
		"/accounts": `{"MediaContainer":{"Account":[{"id":0,"name":""},{"id":2,"name":"kid"}]}}`,
	})
	if _, err := newTestClient(t, srv).AdminAccount(t.Context()); err == nil ||
		!strings.Contains(err.Error(), "not found in system accounts") {
		t.Errorf("err = %v", err)
	}
}

func TestProvidersAndStatistics(t *testing.T) {
	srv, seen := fixtureServer(t, map[string]string{
		"/media/providers": `{"MediaContainer":{"friendlyName":"borg","MediaProvider":[
			{"identifier":"com.plexapp.plugins.library","Feature":[
				{"type":"content","Directory":[
					{"title":"Movies","id":"1","type":"movie","durationTotal":1000,"storageTotal":2000}]}]}]}}`,
		"/statistics/resources": `{"MediaContainer":{"StatisticsResources":[
			{"hostCpuUtilization":12.5,"hostMemoryUtilization":40.0}]}}`,
		"/statistics/bandwidth": `{"MediaContainer":{"StatisticsBandwidth":[
			{"bytes":1024,"at":1700000000}]}}`,
	})
	c := newTestClient(t, srv)

	prov, err := c.Providers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	dir := prov.MediaProviders[0].Features[0].Directories[0]
	if dir.StorageTotal != 2000 {
		t.Errorf("Providers directory = %+v", dir)
	}
	if !strings.Contains((*seen)[0], "includeStorage=1") {
		t.Errorf("providers request = %q", (*seen)[0])
	}

	res, err := c.StatisticsResources(t.Context(), 6)
	if err != nil || len(res) != 1 || res[0].HostCPUUtilization != 12.5 {
		t.Errorf("StatisticsResources = %v, %v", res, err)
	}
	bw, err := c.StatisticsBandwidth(t.Context(), 6)
	if err != nil || len(bw) != 1 || bw[0].Bytes != 1024 {
		t.Errorf("StatisticsBandwidth = %v, %v", bw, err)
	}
	joined := strings.Join(*seen, " ")
	if !strings.Contains(joined, "timespan=6") {
		t.Errorf("requests = %v", *seen)
	}
}

// TestStatisticsWithoutPlexPass pins graceful degradation: the endpoints
// 404 without Plex Pass and surface as ErrRouteNotServed.
func TestStatisticsWithoutPlexPass(t *testing.T) {
	srv := answerServer(t, "answer-route-missing")
	_, err := newTestClient(t, srv).StatisticsResources(t.Context(), 6)
	if !errors.Is(err, ErrRouteNotServed) {
		t.Errorf("err = %v, want ErrRouteNotServed", err)
	}
}

func TestStreamSelectionPaths(t *testing.T) {
	srv, seen := fixtureServer(t, map[string]string{"/library/parts/": `{}`})
	c := newTestClient(t, srv)
	if err := c.SetAudioStream(t.Context(), StreamSelection{PartID: 10, StreamID: 100}); err != nil {
		t.Fatal(err)
	}
	if err := c.SetSubtitleStream(t.Context(), StreamSelection{PartID: 10, StreamID: 200}); err != nil {
		t.Fatal(err)
	}
	if err := c.DisableSubtitles(t.Context(), 10); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"PUT /library/parts/10?audioStreamID=100&allParts=1",
		"PUT /library/parts/10?subtitleStreamID=200&allParts=1",
		"PUT /library/parts/10?subtitleStreamID=0&allParts=1",
	}
	for i, w := range want {
		if (*seen)[i] != w {
			t.Errorf("request[%d] = %q, want %q", i, (*seen)[i], w)
		}
	}
}

func TestSharedServers(t *testing.T) {
	t.Run("parses users", func(t *testing.T) {
		var gotPath, gotToken string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath, gotToken = r.URL.Path, r.Header.Get("X-Plex-Token")
			_, _ = w.Write([]byte(`<MediaContainer>
				<SharedServer userID="7" username="alice" accessToken="tok-a"/>
				<SharedServer userID="8" username="bob" accessToken="tok-b"/>
			</MediaContainer>`))
		}))
		defer srv.Close()
		tv := mustTV(t, masked.NewSecret("admin-token"), WithTVBaseURL(srv.URL))
		got, err := tv.SharedServers(t.Context(), "machine-1")
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0].Username != "alice" || !got[1].AccessToken.Equal(masked.NewSecret("tok-b")) {
			t.Errorf("SharedServers = %+v", got)
		}
		if gotPath != "/api/servers/machine-1/shared_servers" || gotToken != "admin-token" {
			t.Errorf("path=%q token=%q", gotPath, gotToken)
		}
	})
	t.Run("no printing renders a user's token", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`<MediaContainer><SharedServer userID="7" username="alice" accessToken="` + credentialToken + `"/></MediaContainer>`))
		}))
		defer srv.Close()
		got, err := mustTV(t, masked.NewSecret("t"), WithTVBaseURL(srv.URL)).SharedServers(t.Context(), "m")
		if err != nil || len(got) != 1 {
			t.Fatalf("SharedServers = %+v, %v, want one user", got, err)
		}
		if got[0].AccessToken.Reveal() != credentialToken {
			t.Errorf("AccessToken reveals %q, want the decoded token", got[0].AccessToken.Reveal())
		}
		var logs strings.Builder
		slog.New(slog.NewJSONHandler(&logs, nil)).Info("m", "shared", got)
		for _, text := range []string{fmt.Sprintf("%+v", got), fmt.Sprintf("%#v", got), logs.String()} {
			if maskedtest.Leak(text, credentialToken) {
				t.Errorf("renders the token: %s", text)
			}
		}
	})
	t.Run("empty body is zero servers", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		defer srv.Close()
		got, err := mustTV(t, masked.NewSecret("t"), WithTVBaseURL(srv.URL)).SharedServers(t.Context(), "m")
		if err != nil || got != nil {
			t.Errorf("= %v, %v", got, err)
		}
	})
	t.Run("amplifying document rejected before the decode", func(t *testing.T) {
		// Well inside the wire cap, but its nesting would grow the
		// decoder's element stack one heap entry per three bytes; the
		// preflight refuses it without tokenizing.
		deep := strings.Repeat("<MediaContainer>", sharedServersLimits.MaxDepth+2)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(deep))
		}))
		defer srv.Close()
		got, err := mustTV(t, masked.NewSecret("t"), WithTVBaseURL(srv.URL)).SharedServers(t.Context(), "m")
		if got != nil {
			t.Errorf("SharedServers = %+v, want nil", got)
		}
		if !errors.Is(err, xmlx.ErrLimit) {
			t.Fatalf("err = %v, want an xmlx.ErrLimit", err)
		}
		le, ok := errors.AsType[*xmlx.LimitError](err)
		if !ok || le.Kind != xmlx.KindDepth {
			t.Errorf("err = %v, want KindDepth", err)
		}
	})
	t.Run("a real shared_servers document passes the preflight", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
			<MediaContainer friendlyName="srv" identifier="com.plexapp.plugins.library">
				<SharedServer id="1" username="alice" email="a@example.test" accessToken="tok-a" acceptedAt="1700000000">
					<Section id="9" key="1" title="Movies" type="movie" shared="1"/>
				</SharedServer>
			</MediaContainer>`))
		}))
		defer srv.Close()
		got, err := mustTV(t, masked.NewSecret("t"), WithTVBaseURL(srv.URL)).SharedServers(t.Context(), "m")
		if err != nil {
			t.Fatalf("SharedServers = %v, want the document accepted", err)
		}
		if len(got) != 1 || got[0].Username != "alice" {
			t.Errorf("SharedServers = %+v", got)
		}
	})
	t.Run("non-200 is StatusError", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()
		_, err := mustTV(t, masked.NewSecret("t"), WithTVBaseURL(srv.URL)).SharedServers(t.Context(), "m")
		se, ok := errors.AsType[*StatusError](err)
		if !ok || se.Code != 401 {
			t.Fatalf("err = %v, want 401 StatusError", err)
		}
		if se.Path != sharedServersRoute {
			t.Errorf("StatusError.Path = %q, want the endpoint's route", se.Path)
		}
	})
	t.Run("machine id is path-escaped", func(t *testing.T) {
		var gotURI string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotURI = r.RequestURI
			_, _ = w.Write([]byte(`<MediaContainer/>`))
		}))
		defer srv.Close()
		_, err := mustTV(t, masked.NewSecret("t"), WithTVBaseURL(srv.URL)).SharedServers(t.Context(), "m/../../evil")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(gotURI, "/../") {
			t.Errorf("traversal reached the wire: %q", gotURI)
		}
	})
}

// TestNewFieldsPreservePresence pins that the optional library fields stay
// nil when Plex omits them or sends null, so a consumer never reads an
// absent size as a zero-byte file or an absent scan time as 1970.
func TestNewFieldsPreservePresence(t *testing.T) {
	srv, _ := fixtureServer(t, map[string]string{
		"/library/sections/1/all": `{"MediaContainer":{"totalSize":5,"Metadata":[
			{"ratingKey":"1","Media":[{"videoCodec":"hevc","Part":[{"id":1}]}]},
			{"ratingKey":"2","Media":[{"Part":[{"id":2,"size":null}]}]},
			{"ratingKey":"3","Media":[{"Part":[{"id":3,"size":0}]}]},
			{"ratingKey":"4","viewCount":"2","lastViewedAt":"1700000000","Media":[{"Part":[{"id":4,"size":"5000000000"}]}]},
			{"ratingKey":"5","viewCount":0,"lastViewedAt":1600000000,"Media":[{"Part":[{"id":5,"size":5000000000}]}]}]}}`,
		"/library/sections": `{"MediaContainer":{"Directory":[
			{"key":"1","title":"Movies","type":"movie","scannedAt":1700000123},
			{"key":"2","title":"TV","type":"show"}]}}`,
	})
	c := newTestClient(t, srv)
	items, _, err := c.SectionItemsPage(t.Context(), "1", 0, Page{Size: 5})
	if err != nil {
		t.Fatalf("SectionItemsPage() = %v", err)
	}
	if len(items) != 5 {
		t.Fatalf("SectionItemsPage() returned %d items, want 5", len(items))
	}
	size := func(i int) *FlexInt64 { return items[i].Media[0].Part[0].Size }
	if size(0) != nil || size(1) != nil {
		t.Errorf("absent and null Part.size = %v, %v, want nil, nil", size(0), size(1))
	}
	for i, want := range map[int]int64{2: 0, 3: 5000000000, 4: 5000000000} {
		if size(i) == nil || int64(*size(i)) != want {
			t.Errorf("item %d Part.Size = %v, want non-nil %d", i, size(i), want)
		}
	}
	if items[0].Media[0].VideoCodec != "hevc" {
		t.Errorf("Media.VideoCodec = %q, want hevc", items[0].Media[0].VideoCodec)
	}
	if items[0].LastViewedAt != nil || items[0].ViewCount != nil {
		t.Errorf("absent lastViewedAt/viewCount = %v/%v, want nil/nil", items[0].LastViewedAt, items[0].ViewCount)
	}
	if lv, vc := items[3].LastViewedAt, items[3].ViewCount; lv == nil || int64(*lv) != 1700000000 || vc == nil || int(*vc) != 2 {
		t.Errorf("quoted lastViewedAt/viewCount = %v/%v, want 1700000000/2", lv, vc)
	}
	if vc := items[4].ViewCount; vc == nil || int(*vc) != 0 {
		t.Errorf("viewCount 0 = %v, want non-nil 0", vc)
	}

	sections, err := c.Sections(t.Context())
	if err != nil {
		t.Fatalf("Sections() = %v", err)
	}
	if s := sections[0].ScannedAt; s == nil || int64(*s) != 1700000123 {
		t.Errorf("Section.ScannedAt = %v, want 1700000123", s)
	}
	if sections[1].ScannedAt != nil {
		t.Errorf("absent scannedAt = %v, want nil", *sections[1].ScannedAt)
	}
}

// TestSessionsHardwareTranscodeFields pins the hardware-transcode fields in
// the python-plexapi TranscodeSession shape, and that a malformed flag
// leaves every other field of the payload decodable.
func TestSessionsHardwareTranscodeFields(t *testing.T) {
	srv, _ := fixtureServer(t, map[string]string{
		"/status/sessions": `{"MediaContainer":{"Metadata":[
			{"sessionKey":"1","TranscodeSession":{"videoDecision":"transcode","sourceVideoCodec":"hevc","videoCodec":"h264",
				"transcodeHwRequested":true,"transcodeHwFullPipeline":true,
				"transcodeHwDecoding":"vaapi","transcodeHwDecodingTitle":"Intel VAAPI",
				"transcodeHwEncoding":"vaapi","transcodeHwEncodingTitle":"Intel VAAPI"}},
			{"sessionKey":"2","TranscodeSession":{"videoDecision":"transcode",
				"transcodeHwRequested":true,"transcodeHwFullPipeline":false,"transcodeHwEncoding":"vaapi"}},
			{"sessionKey":"3","TranscodeSession":{"videoDecision":"transcode"}},
			{"sessionKey":"4","User":{"id":"9","title":"bob"},
			 "TranscodeSession":{"videoDecision":"transcode","transcodeHwRequested":"maybe","transcodeHwDecoding":"nvdec"},
			 "Media":[{"id":"8","Part":[{"id":"9","size":"700"}]}]}]}}`,
	})
	got, err := newTestClient(t, srv).Sessions(t.Context())
	if err != nil {
		t.Fatalf("Sessions() = %v, want a decoded payload despite one malformed flag", err)
	}
	if len(got) != 4 {
		t.Fatalf("Sessions() returned %d sessions, want 4", len(got))
	}
	flag := func(b *FlexBool) string {
		if b == nil {
			return "absent"
		}
		if !b.Valid() {
			return "invalid"
		}
		return strconv.FormatBool(b.Bool())
	}
	tests := []struct {
		name               string
		requested, full    string
		decoding, encoding string
	}{
		{name: "hardware decode and encode", requested: "true", full: "true", decoding: "vaapi", encoding: "vaapi"},
		{name: "requested, software decode", requested: "true", full: "false", encoding: "vaapi"},
		{name: "no hardware fields", requested: "absent", full: "absent"},
		{name: "malformed flag", requested: "invalid", full: "absent", decoding: "nvdec"},
	}
	for i, tt := range tests {
		ts := got[i].TranscodeSession
		if ts == nil {
			t.Errorf("%s: TranscodeSession = nil", tt.name)
			continue
		}
		if r, f := flag(ts.TranscodeHwRequested), flag(ts.TranscodeHwFullPipeline); r != tt.requested || f != tt.full {
			t.Errorf("%s: requested/full = %s/%s, want %s/%s", tt.name, r, f, tt.requested, tt.full)
		}
		if ts.TranscodeHwDecoding != tt.decoding || ts.TranscodeHwEncoding != tt.encoding {
			t.Errorf("%s: decoding/encoding = %q/%q, want %q/%q", tt.name, ts.TranscodeHwDecoding, ts.TranscodeHwEncoding, tt.decoding, tt.encoding)
		}
	}
	bad := got[3]
	if bad.User == nil || bad.User.Title != "bob" || int(bad.Media[0].ID) != 8 {
		t.Errorf("fields beside the malformed flag = %+v, want them decoded", bad)
	}
	if s := bad.Media[0].Part[0].Size; s == nil || int64(*s) != 700 {
		t.Errorf("Part.Size beside the malformed flag = %v, want 700", s)
	}
}

func TestActivities(t *testing.T) {
	srv, seen := fixtureServer(t, map[string]string{
		"/activities": `{"MediaContainer":{"size":6,"Activity":[
			{"uuid":"a1","type":"library.update.section","title":"Scanning Movies","subtitle":"x","progress":42.5,
			 "Context":{"librarySectionID":"3"}},
			{"uuid":"a2","type":"media.generate.credits","title":"Detecting Credits","progress":-1,
			 "Context":{"librarySectionID":4,"other":{"nested":true}}},
			{"uuid":"a3","type":"provider.epg.load","title":"Refreshing EPG"},
			{"uuid":"a4","type":"butler.task","progress":7,"Context":"not-an-object"},
			{"uuid":"a5","type":"x","Context":{"librarySectionID":null}},
			{"uuid":"a6","type":"x","Context":{"librarySectionID":"s-6"}}]}}`,
	})
	got, err := newTestClient(t, srv).Activities(t.Context())
	if err != nil {
		t.Fatalf("Activities() = %v", err)
	}
	if len(*seen) != 1 || (*seen)[0] != "GET /activities" {
		t.Errorf("requests = %v, want one GET /activities", *seen)
	}
	if len(got) != 6 {
		t.Fatalf("Activities() returned %d, want 6", len(got))
	}
	prog := func(p *float64) string {
		if p == nil {
			return "absent"
		}
		return strconv.FormatFloat(*p, 'f', -1, 64)
	}
	want := []struct{ uuid, typ, title, section, progress string }{
		{"a1", "library.update.section", "Scanning Movies", "3", "42.5"},
		{"a2", "media.generate.credits", "Detecting Credits", "4", "-1"},
		{"a3", "provider.epg.load", "Refreshing EPG", "", "absent"},
		{"a4", "butler.task", "", "", "7"},
		{"a5", "x", "", "", "absent"},
		{"a6", "x", "", "s-6", "absent"},
	}
	for i, w := range want {
		a := got[i]
		if a.UUID != w.uuid || a.Type != w.typ || a.Title != w.title || a.LibrarySectionID != w.section || prog(a.Progress) != w.progress {
			t.Errorf("Activities()[%d] = {%q %q %q section %q progress %s}, want {%q %q %q section %q progress %s}",
				i, a.UUID, a.Type, a.Title, a.LibrarySectionID, prog(a.Progress), w.uuid, w.typ, w.title, w.section, w.progress)
		}
	}
	if got[0].Subtitle != "x" {
		t.Errorf("Subtitle = %q, want x", got[0].Subtitle)
	}
}

func TestUpdateStatus(t *testing.T) {
	const secret = "secret-token-value"
	srv, seen := fixtureServer(t, map[string]string{
		"/updater/status": `{"MediaContainer":{"canInstall":false,"checkedAt":1715109491,
			"downloadURL":"https://plex.tv/downloads/latest/5?X-Plex-Token=` + secret + `","status":0,
			"Release":[{"key":"https://plex.tv/updater/releases/1","version":"1.43.4.1-abc","state":"available",
				"downloadURL":"https://plex.tv/d?X-Plex-Token=` + secret + `","added":"notes","fixed":"notes"}]}}`,
	})
	got, err := newTestClient(t, srv).UpdateStatus(t.Context())
	if err != nil {
		t.Fatalf("UpdateStatus() = %v", err)
	}
	if len(*seen) != 1 || (*seen)[0] != "GET /updater/status" {
		t.Errorf("requests = %v, want one GET /updater/status", *seen)
	}
	if got.CheckedAt == nil || int64(*got.CheckedAt) != 1715109491 || got.Status == nil || *got.Status != 0 {
		t.Errorf("UpdateStatus() = %+v, want checkedAt 1715109491 and status 0", got)
	}
	if len(got.Releases) != 1 || got.Releases[0].Version != "1.43.4.1-abc" || got.Releases[0].State != "available" {
		t.Errorf("Releases = %+v", got.Releases)
	}
	if dump := fmt.Sprintf("%+v %+v", *got, got.Releases); strings.Contains(dump, secret) {
		t.Errorf("decoded UpdateStatus carries the token: %s", dump)
	}
}

func TestUpdateStatusAbsentFields(t *testing.T) {
	srv, _ := fixtureServer(t, map[string]string{"/updater/status": `{"MediaContainer":{}}`})
	got, err := newTestClient(t, srv).UpdateStatus(t.Context())
	if err != nil {
		t.Fatalf("UpdateStatus() = %v", err)
	}
	if got.CheckedAt != nil || got.Status != nil || len(got.Releases) != 0 {
		t.Errorf("UpdateStatus() of an empty container = %+v, want nil fields", got)
	}
}

func TestUpdateStatusNotFound(t *testing.T) {
	srv, _ := fixtureServer(t, map[string]string{})
	if _, err := newTestClient(t, srv).UpdateStatus(t.Context()); !errors.Is(err, ErrRouteNotServed) {
		t.Errorf("UpdateStatus() on 404 = %v, want ErrRouteNotServed", err)
	}
}

// recordedFilterServer answers section listings from one recorded answer,
// keeping the rows Plex's updatedAt>= or addedAt>= filter would keep.
func recordedFilterServer(t *testing.T, name string) *httptest.Server {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		MediaContainer struct {
			Metadata []map[string]any `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		field, bound := "", ""
		for _, f := range []string{"updatedAt", "addedAt"} {
			if v := q.Get(f + ">"); v != "" {
				field, bound = f, v
			}
		}
		since, err := strconv.ParseInt(bound, 10, 64)
		if field == "" || err != nil {
			http.Error(w, "want one updatedAt>= or addedAt>= filter", http.StatusBadRequest)
			return
		}
		kept := []map[string]any{}
		for _, row := range doc.MediaContainer.Metadata {
			if v, ok := row[field].(float64); ok && int64(v) >= since {
				kept = append(kept, row)
			}
		}
		out, err := json.Marshal(map[string]any{"MediaContainer": map[string]any{"totalSize": len(kept), "size": len(kept), "Metadata": kept}})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(out)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func partFiles(it Item) []string {
	var files []string
	for _, m := range it.Media {
		for _, p := range m.Part {
			files = append(files, p.File)
		}
	}
	return files
}

func TestUpdatedSinceFindsUpgradedFile(t *testing.T) {
	before, err := newTestClient(t, recordedServer(t, "upgraded-file-before.json")).SectionItems(t.Context(), "2")
	if err != nil || len(before) != 1 {
		t.Fatalf("before answer = %d items, err %v, want 1", len(before), err)
	}
	since := before[0].UpdatedAt + 1
	c := newTestClient(t, recordedFilterServer(t, "upgraded-file-after.json"))

	var got []Item
	for it, err := range c.UpdatedSince(t.Context(), "2", MetadataTypeEpisode, since, 100, nil) {
		if err != nil {
			t.Fatalf("UpdatedSince(%d) error %v", since, err)
		}
		got = append(got, it)
	}
	if len(got) != 1 || got[0].RatingKey != before[0].RatingKey {
		t.Fatalf("UpdatedSince(%d) = %d items, want the upgraded episode %s", since, len(got), before[0].RatingKey)
	}
	const wantFile = "/media/tv/Grey's Anatomy (2005) {imdb-tt0413573}/Season 23/Greys Anatomy (2005) - S23E01 - Collide [DSNP][WEBDL-1080p][EAC3 5.1][h264]-NTb.mkv"
	if files := partFiles(got[0]); !slices.Equal(files, []string{wantFile}) || slices.Equal(files, partFiles(before[0])) {
		t.Errorf("upgraded part files = %q, want the new file %q", files, wantFile)
	}

	recent, err := c.RecentlyAdded(t.Context(), "2", MetadataTypeEpisode, since)
	if err != nil {
		t.Fatal(err)
	}
	if len(recent) != 0 {
		t.Errorf("RecentlyAdded(%d) = %d items, want none: an upgrade keeps addedAt", since, len(recent))
	}
}

// The recording is GET .../all?type=4&sort=updatedAt:asc&updatedAt>=1792200404
// with a 50-row page against Plex 1.43.4 (testdata/README.md).
func TestUpdatedSinceRecordedAnswer(t *testing.T) {
	const since = 1792200404
	var got []Item
	for it, err := range newTestClient(t, recordedServer(t, "updated-since.json")).UpdatedSince(t.Context(), "2", MetadataTypeEpisode, since, 50, nil) {
		if err != nil {
			t.Fatalf("UpdatedSince error %v", err)
		}
		got = append(got, it)
	}
	if len(got) != 9 {
		t.Fatalf("items = %d, want 9", len(got))
	}
	for i, it := range got {
		if it.UpdatedAt < since || (i > 0 && it.UpdatedAt < got[i-1].UpdatedAt) {
			t.Errorf("item %s updatedAt %d at %d, want at or after %d, ascending", it.RatingKey, it.UpdatedAt, i, since)
		}
	}
	if last := got[8]; last.RatingKey != "724218" || last.UpdatedAt != 1792289582 || last.AddedAt != 1792110060 {
		t.Errorf("last item = %s updated %d added %d, want the upgraded episode 724218 updated 1792289582 added 1792110060", last.RatingKey, last.UpdatedAt, last.AddedAt)
	}
}

type updatedRow struct {
	key     string
	updated int64
}

// updatedServer serves a section listing as Plex answers
// sort=updatedAt:asc&updatedAt>=N with paging: rows at or after N, ascending
// by updatedAt, ties in slice order, totalSize the filtered count. change
// runs before request n (from 0) and returns the rows that request sees; a
// positive pageCap sends at most that many rows per page.
type updatedServer struct {
	change  func(n int, rows []updatedRow) []updatedRow
	rows    []updatedRow
	queries []string
	pageCap int
	mu      sync.Mutex
}

func (s *updatedServer) recorded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.queries)
}

func newUpdatedServer(t *testing.T, s *updatedServer, opts ...Option) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		n := len(s.queries)
		s.queries = append(s.queries, r.URL.RawQuery)
		if s.change != nil {
			s.rows = s.change(n, s.rows)
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		since, errSince := strconv.ParseInt(q.Get("updatedAt>"), 10, 64)
		start, errStart := strconv.Atoi(q.Get("X-Plex-Container-Start"))
		size, errSize := strconv.Atoi(q.Get("X-Plex-Container-Size"))
		if errSince != nil || errStart != nil || errSize != nil || q.Get("sort") != "updatedAt:asc" {
			http.Error(w, "want sort=updatedAt:asc, updatedAt>= and paging", http.StatusBadRequest)
			return
		}
		var kept []updatedRow
		for _, row := range s.rows {
			if row.updated >= since {
				kept = append(kept, row)
			}
		}
		slices.SortStableFunc(kept, func(a, b updatedRow) int { return cmp.Compare(a.updated, b.updated) })
		if s.pageCap > 0 {
			size = min(size, s.pageCap)
		}
		page := kept[min(start, len(kept)):min(start+size, len(kept))]
		fmt.Fprintf(w, `{"MediaContainer":{"totalSize":%d,"size":%d,"Metadata":[%s]}}`, len(kept), len(page), updatedRowsJSON(page))
	}))
	t.Cleanup(srv.Close)
	return newTestClient(t, srv, append([]Option{WithMaxAttempts(1)}, opts...)...)
}

func updatedRowsJSON(rows []updatedRow) string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, fmt.Sprintf(`{"ratingKey":%q,"updatedAt":%d}`, r.key, r.updated))
	}
	return strings.Join(out, ",")
}

func distinctRows(n int) []updatedRow {
	rows := make([]updatedRow, n)
	for i := range rows {
		rows[i] = updatedRow{key: strconv.Itoa(i), updated: 1000 + int64(i)}
	}
	return rows
}

// touch moves the row keyed key to updatedAt at, as a Plex update does:
// it now sorts after every row updated earlier.
func touch(rows []updatedRow, key string, at int64) []updatedRow {
	i := slices.IndexFunc(rows, func(r updatedRow) bool { return r.key == key })
	row := rows[i]
	row.updated = at
	return append(slices.Delete(rows, i, i+1), row)
}

func drop(rows []updatedRow, key string) []updatedRow {
	return slices.DeleteFunc(rows, func(r updatedRow) bool { return r.key == key })
}

func insertBefore(rows []updatedRow, before string, row updatedRow) []updatedRow {
	i := slices.IndexFunc(rows, func(r updatedRow) bool { return r.key == before })
	return slices.Insert(rows, i, row)
}

func tiedRows(at int64, keys ...string) []updatedRow {
	rows := make([]updatedRow, len(keys))
	for i, k := range keys {
		rows[i] = updatedRow{key: k, updated: at}
	}
	return rows
}

func TestUpdatedSincePages(t *testing.T) {
	t.Run("two full pages then a short one", func(t *testing.T) {
		s := &updatedServer{rows: distinctRows(8)}
		c := newUpdatedServer(t, s)
		var sentAtWait []int
		wait := func(context.Context) error {
			sentAtWait = append(sentAtWait, len(s.recorded()))
			return nil
		}
		keys, errs := collectItems(c.UpdatedSince(t.Context(), "2", MetadataTypeEpisode, 1000, 3, wait))
		if len(errs) != 0 {
			t.Fatalf("UpdatedSince errors = %v, want none", errs)
		}
		if got, want := strings.Join(keys, ","), "0,1,2,3,4,5,6,7"; got != want {
			t.Errorf("keys = %s, want %s", got, want)
		}
		wantQueries := []string{
			"type=4&sort=updatedAt:asc&updatedAt>=1000&includeGuids=1&X-Plex-Container-Start=0&X-Plex-Container-Size=3",
			"type=4&sort=updatedAt:asc&updatedAt>=1002&includeGuids=1&X-Plex-Container-Start=0&X-Plex-Container-Size=4",
			"type=4&sort=updatedAt:asc&updatedAt>=1005&includeGuids=1&X-Plex-Container-Start=0&X-Plex-Container-Size=4",
		}
		if got := s.recorded(); !slices.Equal(got, wantQueries) {
			t.Errorf("RawQuery per page = %q, want %q", got, wantQueries)
		}
		if got, want := fmt.Sprint(sentAtWait), "[0 1 2]"; got != want {
			t.Errorf("requests sent at each wait = %s, want %s (one wait right before each request)", got, want)
		}
	})

	t.Run("a failed wait ends the walk", func(t *testing.T) {
		s := &updatedServer{rows: distinctRows(8)}
		c := newUpdatedServer(t, s)
		errStop := errors.New("budget closed")
		calls := 0
		wait := func(context.Context) error {
			if calls++; calls == 2 {
				return errStop
			}
			return nil
		}
		keys, errs := collectItems(c.UpdatedSince(t.Context(), "2", MetadataTypeEpisode, 1000, 3, wait))
		if got := strings.Join(keys, ","); got != "0,1,2" || len(errs) != 1 || !errors.Is(errs[0], errStop) {
			t.Errorf("keys %s, errors %v, want keys 0,1,2 and the wait's error once", got, errs)
		}
		if n := len(s.recorded()); n != 1 {
			t.Errorf("requests = %d, want 1 (none after the failed wait)", n)
		}
	})

	t.Run("a failed request ends the walk", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		}))
		t.Cleanup(srv.Close)
		keys, errs := collectItems(newTestClient(t, srv, WithMaxAttempts(1)).UpdatedSince(t.Context(), "2", MetadataTypeEpisode, 1000, 3, nil))
		if se, ok := errors.AsType[*StatusError](errors.Join(errs...)); len(keys) != 0 || len(errs) != 1 || !ok || se.Code != http.StatusBadGateway {
			t.Errorf("keys %q, errors %v, want one *StatusError 502", keys, errs)
		}
	})

	t.Run("a consumer break sends no more requests", func(t *testing.T) {
		s := &updatedServer{rows: distinctRows(8)}
		c := newUpdatedServer(t, s)
		for range c.UpdatedSince(t.Context(), "2", MetadataTypeEpisode, 1000, 3, nil) {
			break
		}
		if n := len(s.recorded()); n != 1 {
			t.Errorf("requests after a break = %d, want 1", n)
		}
	})

	t.Run("a listing emptied mid-walk ends it", func(t *testing.T) {
		s := &updatedServer{rows: distinctRows(6), change: func(n int, rows []updatedRow) []updatedRow {
			if n == 1 {
				return rows[:2]
			}
			return rows
		}}
		keys, errs := collectItems(newUpdatedServer(t, s).UpdatedSince(t.Context(), "2", MetadataTypeEpisode, 1000, 3, nil))
		if got := strings.Join(keys, ","); got != "0,1,2" || len(errs) != 0 {
			t.Errorf("keys %s, errors %v, want 0,1,2 and none", got, errs)
		}
	})

	t.Run("a server capping its pages is read in full", func(t *testing.T) {
		s := &updatedServer{rows: distinctRows(8), pageCap: 3}
		keys, errs := collectItems(newUpdatedServer(t, s).UpdatedSince(t.Context(), "2", MetadataTypeEpisode, 1000, math.MaxInt, nil))
		if got, want := strings.Join(keys, ","), "0,1,2,3,4,5,6,7"; got != want || len(errs) != 0 {
			t.Errorf("keys %s, errors %v, want %s and none", got, errs, want)
		}
		size := "X-Plex-Container-Size=" + strconv.Itoa(math.MaxInt)
		for i, q := range s.recorded() {
			if !strings.HasSuffix(q, size) {
				t.Errorf("request %d = %q, want the size saturated at %s", i, q, size)
			}
		}
	})

	t.Run("rejects a size below one without a request", func(t *testing.T) {
		s := &updatedServer{rows: distinctRows(5)}
		c := newUpdatedServer(t, s)
		for _, size := range []int{0, -1, math.MinInt} {
			if keys, errs := collectItems(c.UpdatedSince(t.Context(), "2", MetadataTypeEpisode, 1000, size, nil)); len(keys) != 0 || len(errs) != 1 {
				t.Errorf("UpdatedSince(size %d) = keys %q, errors %v, want one error", size, keys, errs)
			}
		}
		if n := len(s.recorded()); n != 0 {
			t.Errorf("requests = %d, want 0", n)
		}
	})
}

func TestUpdatedSinceStaticListingEverySize(t *testing.T) {
	rows := slices.Concat(
		tiedRows(1000, "a"),
		tiedRows(1005, "b", "c", "d", "e", "f", "g"),
		tiedRows(1006, "h"),
		tiedRows(1007, "i"),
		tiedRows(1009, "j", "k"),
	)
	want := "a,b,c,d,e,f,g,h,i,j,k"
	for size := 1; size <= len(rows)+1; size++ {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			keys, errs := collectItems(newUpdatedServer(t, &updatedServer{rows: slices.Clone(rows)}).UpdatedSince(t.Context(), "2", MetadataTypeEpisode, 1000, size, nil))
			if got := strings.Join(keys, ","); got != want || len(errs) != 0 {
				t.Errorf("keys %s, errors %v, want %s and none", got, errs, want)
			}
		})
	}
}

func TestUpdatedSinceTiesSpanPages(t *testing.T) {
	rows := distinctRows(9)
	for i := range 7 {
		rows[i].updated = 1000
	}
	s := &updatedServer{rows: rows}
	keys, errs := collectItems(newUpdatedServer(t, s).UpdatedSince(t.Context(), "2", MetadataTypeMovie, 1000, 3, nil))
	if got, want := strings.Join(keys, ","), "0,1,2,3,4,5,6,7,8"; got != want || len(errs) != 0 {
		t.Errorf("keys %s, errors %v, want %s and none", got, errs, want)
	}
	wantQueries := []string{
		"type=1&sort=updatedAt:asc&updatedAt>=1000&includeGuids=1&X-Plex-Container-Start=0&X-Plex-Container-Size=3",
		"type=1&sort=updatedAt:asc&updatedAt>=1000&includeGuids=1&X-Plex-Container-Start=0&X-Plex-Container-Size=6",
		"type=1&sort=updatedAt:asc&updatedAt>=1000&includeGuids=1&X-Plex-Container-Start=0&X-Plex-Container-Size=9",
	}
	if got := s.recorded(); !slices.Equal(got, wantQueries) {
		t.Errorf("RawQuery per page = %q, want %q", got, wantQueries)
	}
}

// A row read earlier that Plex updates or removes mid-walk shifts every
// later offset of the listing the walk started with; no unread row may be
// lost to that shift.
func TestUpdatedSinceChangeBehindWalkSkipsNothing(t *testing.T) {
	tests := []struct {
		name   string
		change func([]updatedRow) []updatedRow
		want   string
	}{
		{name: "update", change: func(r []updatedRow) []updatedRow { return touch(r, "0", 2000) }, want: "0,1,2,3,4,5,6,7,0"},
		{name: "removal", change: func(r []updatedRow) []updatedRow { return drop(r, "1") }, want: "0,1,2,3,4,5,6,7"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &updatedServer{rows: distinctRows(8), change: func(n int, rows []updatedRow) []updatedRow {
				if n == 1 {
					return tt.change(rows)
				}
				return rows
			}}
			keys, errs := collectItems(newUpdatedServer(t, s).UpdatedSince(t.Context(), "2", MetadataTypeEpisode, 1000, 3, nil))
			if got := strings.Join(keys, ","); got != tt.want || len(errs) != 0 {
				t.Errorf("keys %s, errors %v, want %s and none", got, errs, tt.want)
			}
		})
	}
}

// Rows of the second being read that move, go or arrive between requests,
// a read row leaving while an unseen one enters ahead of the rest included,
// lose no row that stays in the listing.
func TestUpdatedSinceTieChangeSkipsNothing(t *testing.T) {
	x := updatedRow{key: "x", updated: 1000}
	tests := []struct {
		name   string
		change func([]updatedRow) []updatedRow
		want   string
	}{
		{name: "read row updated", change: func(r []updatedRow) []updatedRow { return touch(r, "a", 2000) }, want: "a,b,c,d,e,f,a"},
		{name: "read row removed", change: func(r []updatedRow) []updatedRow { return drop(r, "b") }, want: "a,b,c,d,e,f"},
		{name: "unseen row arrives", change: func(r []updatedRow) []updatedRow { return insertBefore(r, "b", x) }, want: "a,b,c,x,d,e,f"},
		{
			name:   "read row removed as an unseen one arrives",
			change: func(r []updatedRow) []updatedRow { return insertBefore(drop(r, "a"), "c", x) },
			want:   "a,b,c,x,d,e,f",
		},
		{
			name:   "read row updated as an unseen one arrives",
			change: func(r []updatedRow) []updatedRow { return insertBefore(touch(r, "a", 2000), "c", x) },
			want:   "a,b,c,x,d,e,f,a",
		},
		{name: "read rows reordered", change: func(r []updatedRow) []updatedRow { return slices.Concat(r[2:3], r[:2], r[3:]) }, want: "a,b,c,d,e,f"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &updatedServer{rows: tiedRows(1000, "a", "b", "c", "d", "e", "f"), change: func(n int, rows []updatedRow) []updatedRow {
				if n == 1 {
					return tt.change(rows)
				}
				return rows
			}}
			keys, errs := collectItems(newUpdatedServer(t, s).UpdatedSince(t.Context(), "2", MetadataTypeEpisode, 1000, 3, nil))
			if got := strings.Join(keys, ","); got != tt.want || len(errs) != 0 {
				t.Errorf("keys %s, errors %v, want %s and none", got, errs, tt.want)
			}
		})
	}
}

// Read rows that leave the second being read free their room in the next
// request; the walk still yields at most size items per request and loses
// no row behind the ones it yields.
func TestUpdatedSinceYieldsAtMostSizePerRequest(t *testing.T) {
	const size = 3
	touchABC := func(r []updatedRow) []updatedRow { return touch(touch(touch(r, "a", 2000), "b", 2000), "c", 2000) }
	tests := []struct {
		name   string
		rows   []updatedRow
		change func([]updatedRow) []updatedRow
		want   string
	}{
		{
			name:   "read row removed inside a tie",
			rows:   tiedRows(1000, "a", "b", "c", "d", "e", "f", "g", "h", "i", "j"),
			change: func(r []updatedRow) []updatedRow { return drop(r, "a") },
			want:   "a,b,c,d,e,f,g,h,i,j",
		},
		{
			name:   "read rows updated inside a tie",
			rows:   tiedRows(1000, "a", "b", "c", "d", "e", "f", "g", "h"),
			change: touchABC,
			want:   "a,b,c,d,e,f,g,h,a,b,c",
		},
		{
			name:   "read rows updated ahead of a later unread second",
			rows:   append(tiedRows(1000, "a", "b", "c", "d", "e", "f", "g", "h"), updatedRow{key: "i", updated: 1500}),
			change: touchABC,
			want:   "a,b,c,d,e,f,g,h,i,a,b,c",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &updatedServer{rows: tt.rows, change: func(n int, rows []updatedRow) []updatedRow {
				if n == 1 {
					return tt.change(rows)
				}
				return rows
			}}
			var keys []string
			var errs []error
			yieldedAtWait := []int{}
			wait := func(context.Context) error {
				yieldedAtWait = append(yieldedAtWait, len(keys))
				return nil
			}
			for it, err := range newUpdatedServer(t, s).UpdatedSince(t.Context(), "2", MetadataTypeEpisode, 1000, size, wait) {
				if err != nil {
					errs = append(errs, err)
					continue
				}
				keys = append(keys, it.RatingKey)
			}
			if got := strings.Join(keys, ","); got != tt.want || len(errs) != 0 {
				t.Errorf("keys %s, errors %v, want %s and none", got, errs, tt.want)
			}
			yieldedAtWait = append(yieldedAtWait, len(keys))
			perRequest := make([]int, len(yieldedAtWait)-1)
			for i := range perRequest {
				perRequest[i] = yieldedAtWait[i+1] - yieldedAtWait[i]
			}
			if slices.Max(perRequest) > size {
				t.Errorf("items per request = %v, want at most %d each", perRequest, size)
			}
		})
	}
}

// Each answer the walk cannot trust ends it with one error before any of
// that answer's rows is yielded. Every message naming a server-chosen
// ratingKey renders it quoted, so a key carrying a newline cannot write a
// log line of the consumer's.
func TestUpdatedSinceRefusesUntrustedAnswer(t *testing.T) {
	page := func(total int, rows ...updatedRow) string {
		return fmt.Sprintf(`{"MediaContainer":{"totalSize":%d,"Metadata":[%s]}}`, total, updatedRowsJSON(rows))
	}
	countless := func(rows ...updatedRow) string {
		return fmt.Sprintf(`{"MediaContainer":{"Metadata":[%s]}}`, updatedRowsJSON(rows))
	}
	r := func(key string, at int64) updatedRow { return updatedRow{key: key, updated: at} }
	// answerKey is a rating key the server chose, which no message renders:
	// an answer's string field can carry whatever a server or proxy wrote.
	const answerKey = "abc123def"
	tests := []struct {
		name    string
		answers []string
		want    string
		keys    string
	}{
		{name: "row below the bound", answers: []string{page(2, r(answerKey, 999), r("b", 1001))}, want: "below"},
		{name: "rows out of order", answers: []string{page(3, r("a", 1002), r(answerKey, 1001))}, want: "order"},
		{name: "page larger than asked", answers: []string{page(4, r("a", 1000), r("b", 1001), r("c", 1002), r("d", 1003))}, want: "page size"},
		{name: "totalSize missing", answers: []string{page(0, r("a", 1000), r("b", 1001), r("c", 1002))}, want: "totalSize"},
		{name: "row without a ratingKey", answers: []string{page(2, r("a", 1000), r("", 1000))}, want: "no ratingKey"},
		{name: "ratingKey repeated in a tie", answers: []string{page(3, r(answerKey, 1000), r(answerKey, 1000), r("b", 1000))}, want: "ratingKey twice"},
		{name: "ratingKey repeated across seconds", answers: []string{page(3, r(answerKey, 1000), r("b", 1001), r(answerKey, 1002))}, want: "ratingKey twice"},
		{name: "empty first page below totalSize", answers: []string{page(3)}, want: "empty page"},
		{
			name:    "empty later page below totalSize",
			answers: []string{page(6, r("a", 1000), r("b", 1001), r("c", 1002)), page(4)},
			want:    "empty page", keys: "a,b,c",
		},
		{name: "rows under no totalSize", answers: []string{countless(r("a", 1000))}, want: "under no totalSize"},
		{
			name:    "no row and no totalSize after an answer that counted rows",
			answers: []string{page(6, r("a", 1000), r("b", 1001), r("c", 1002)), countless()},
			want:    "under no totalSize", keys: "a,b,c",
		},
		{
			name:    "no row past the rows already read",
			answers: []string{page(6, r("a", 1000), r("b", 1001), r("c", 1002)), page(4, r("c", 1002))},
			want:    "no unread row", keys: "a,b,c",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				n := int(requests.Add(1)) - 1
				if n >= len(tt.answers) {
					http.Error(w, "no more answers", http.StatusTeapot)
					return
				}
				_, _ = w.Write([]byte(tt.answers[n]))
			}))
			t.Cleanup(srv.Close)
			keys, errs := collectItems(newTestClient(t, srv).UpdatedSince(t.Context(), "2", MetadataTypeEpisode, 1000, 3, nil))
			if got := strings.Join(keys, ","); got != tt.keys || len(errs) != 1 || !strings.Contains(errs[0].Error(), tt.want) {
				t.Errorf("keys %q, errors %v, want keys %q and one error naming %q", got, errs, tt.keys, tt.want)
			}
			if len(errs) == 1 && strings.Contains(fmt.Sprintf("%+v", errs[0]), answerKey) {
				t.Errorf("error %q renders the answer's ratingKey", errs[0])
			}
			if n := int(requests.Load()); n != len(tt.answers) {
				t.Errorf("requests = %d, want %d", n, len(tt.answers))
			}
		})
	}
}

// A listing Plex keeps updating ahead of the walk ends it with an error
// once it has read the first totalSize plus size rows.
// A size this walk cannot ask for is refused before any request, and the
// error names the call it refused, as every stop of this walk does: it is the
// one error here that no answer produced.
func TestUpdatedSinceRefusesASizeAndNamesTheCall(t *testing.T) {
	srv, seen := fixtureServer(t, map[string]string{
		"/library/sections/2/all": `{"MediaContainer":{"size":0,"totalSize":0,"Metadata":[]}}`,
	})
	var errs []error
	for _, err := range newTestClient(t, srv).UpdatedSince(t.Context(), "2", MetadataTypeEpisode, 1700000000, 0, nil) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) != 1 {
		t.Fatalf("errors = %v, want one", errs)
	}
	for _, want := range []string{"plexapi: invalid page size 0", "/library/sections/2/all"} {
		if !strings.Contains(errs[0].Error(), want) {
			t.Errorf("error = %v, want it to name %q", errs[0], want)
		}
	}
	if n := len(*seen); n != 0 {
		t.Errorf("requests = %d, want none", n)
	}
}

func TestUpdatedSinceGrowthBound(t *testing.T) {
	next := int64(2000)
	s := &updatedServer{rows: distinctRows(6), change: func(n int, rows []updatedRow) []updatedRow {
		if n == 0 {
			return rows
		}
		for range 3 {
			rows = append(rows, updatedRow{key: "new" + strconv.FormatInt(next, 10), updated: next})
			next++
		}
		return rows
	}}
	keys, errs := collectItems(newUpdatedServer(t, s).UpdatedSince(t.Context(), "2", MetadataTypeEpisode, 1000, 3, nil))
	if len(keys) != 9 || len(errs) != 1 || !strings.Contains(errs[0].Error(), "still growing") {
		t.Errorf("%d keys, errors %v, want 9 keys (6+3) and one growth error", len(keys), errs)
	}
	if n := len(s.recorded()); n != 3 {
		t.Errorf("requests = %d, want 3", n)
	}
}

// The caller's row cap binds the incremental read as it binds the paged ones:
// no count the answering server chose decides how many rows one read holds.
func TestUpdatedSinceStopsAtTheRowCap(t *testing.T) {
	t.Run("a count above the cap", func(t *testing.T) {
		s := &updatedServer{rows: distinctRows(8)}
		c := newUpdatedServer(t, s, WithMaxListRows(4))
		keys, errs := collectItems(c.UpdatedSince(t.Context(), "2", MetadataTypeEpisode, 1000, 3, nil))
		if got, want := strings.Join(keys, ","), "0,1,2"; got != want || len(errs) != 1 {
			t.Fatalf("UpdatedSince = %s, errors %v, want %s and one error", got, errs, want)
		}
		iw, ok := errors.AsType[*IncompleteReadError](errs[0])
		if !ok {
			t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
		}
		if iw.Stop != StopRowLimit || iw.Total != 8 || iw.Read != 3 || iw.Limit != 4 {
			t.Errorf("Stop, Total, Read, Limit = %v, %d, %d, %d, want %v, 8, 3 and 4",
				iw.Stop, iw.Total, iw.Read, iw.Limit, StopRowLimit)
		}
		if got, want := iw.Path, "/library/sections/2/all"; got != want {
			t.Errorf("Path = %q, want %q", got, want)
		}
		if n := len(s.recorded()); n != 1 {
			t.Errorf("requests = %d, want 1 (the rows past the cap are never asked for)", n)
		}
	})

	t.Run("rows read past the cap under a count inside it", func(t *testing.T) {
		s := &updatedServer{rows: distinctRows(5), change: func(n int, rows []updatedRow) []updatedRow {
			if n == 1 {
				return append(rows, updatedRow{key: "a", updated: 1005}, updatedRow{key: "b", updated: 1006})
			}
			return rows
		}}
		c := newUpdatedServer(t, s, WithMaxListRows(5))
		keys, errs := collectItems(c.UpdatedSince(t.Context(), "2", MetadataTypeEpisode, 1000, 3, nil))
		if got, want := strings.Join(keys, ","), "0,1,2,3,4,a"; got != want || len(errs) != 1 {
			t.Fatalf("UpdatedSince = %s, errors %v, want %s and one error", got, errs, want)
		}
		iw, ok := errors.AsType[*IncompleteReadError](errs[0])
		if !ok {
			t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
		}
		if iw.Stop != StopRowLimit || iw.Total != 5 || iw.Read != 6 || iw.Limit != 5 {
			t.Errorf("Stop, Total, Read, Limit = %v, %d, %d, %d, want %v, 5, 6 and 5",
				iw.Stop, iw.Total, iw.Read, iw.Limit, StopRowLimit)
		}
	})
}

// The rows already read at the bound ride in every further request of an
// UpdatedSince walk, so an answer over the list body cap there has two
// remedies and the walk names both: a smaller size, which still moves the
// bound where size is the larger term, and a larger cap where those rows
// alone outgrow it.
func TestUpdatedSinceWedgedBoundNamesTheBodyCap(t *testing.T) {
	wide := strings.Repeat("7", 300)
	wedged := func(rows int, at int64) string {
		return fmt.Sprintf("plexapi: the %d rows updated at %d already read ride in every further request of "+
			"this walk, so no size shrinks its window below them: ask for a smaller size, or raise "+
			"WithMaxListBodyBytes where those rows alone outgrow it: ", rows, at)
	}

	t.Run("a bound the rows already read cannot move", func(t *testing.T) {
		s := &updatedServer{rows: tiedRows(1000, wide+"1", wide+"2", wide+"3")}
		c := newUpdatedServer(t, s, WithMaxListBodyBytes(420))
		keys, errs := collectItems(c.UpdatedSince(t.Context(), "2", MetadataTypeEpisode, 1000, 1, nil))
		if len(keys) != 1 || len(errs) != 1 {
			t.Fatalf("UpdatedSince = %d keys, errors %v, want 1 key and one error", len(keys), errs)
		}
		if got := errs[0].Error(); !strings.HasPrefix(got, wedged(1, 1000)) {
			t.Errorf("error = %q, want it to begin %q", got, wedged(1, 1000))
		}
		tle, ok := errors.AsType[*ResponseTooLargeError](errs[0])
		if !ok {
			t.Fatalf("error = %v (%T), want the read cap's own error wrapped", errs[0], errs[0])
		}
		if tle.Limit != 420 {
			t.Errorf("Limit = %d, want 420", tle.Limit)
		}
	})

	t.Run("a first answer over the cap is the cap's own error", func(t *testing.T) {
		s := &updatedServer{rows: tiedRows(1000, wide+wide)}
		c := newUpdatedServer(t, s, WithMaxListBodyBytes(420))
		keys, errs := collectItems(c.UpdatedSince(t.Context(), "2", MetadataTypeEpisode, 1000, 1, nil))
		if len(keys) != 0 || len(errs) != 1 {
			t.Fatalf("UpdatedSince = %d keys, errors %v, want no key and one error", len(keys), errs)
		}
		if _, ok := errors.AsType[*ResponseTooLargeError](errs[0]); !ok {
			t.Fatalf("error = %v (%T), want *ResponseTooLargeError", errs[0], errs[0])
		}
		if got := errs[0].Error(); strings.Contains(got, "already read ride in every further request") {
			t.Errorf("error = %q, want the cap's plain error: no row of this second has been read, so a smaller size does help", got)
		}
	})

	// A bound holding one row under a size of three asks for four rows, so
	// size is the larger term and the rows it pulls in past the bound are
	// what overruns the cap. The same server read at size one walks out.
	t.Run("a size above the rows read is a window the caller can shrink", func(t *testing.T) {
		staircase := func() []updatedRow {
			return []updatedRow{
				{key: "a", updated: 1000},
				{key: "b", updated: 1000},
				{key: wide + "c", updated: 1001},
				{key: wide + "d", updated: 1002},
				{key: wide + "e", updated: 1003},
			}
		}
		c := newUpdatedServer(t, &updatedServer{rows: staircase()}, WithMaxListBodyBytes(800))
		keys, errs := collectItems(c.UpdatedSince(t.Context(), "2", MetadataTypeEpisode, 1000, 3, nil))
		if len(keys) != 3 || len(errs) != 1 {
			t.Fatalf("UpdatedSince(size 3) = %d keys, errors %v, want 3 keys and one error", len(keys), errs)
		}
		if got := errs[0].Error(); !strings.HasPrefix(got, wedged(1, 1001)) {
			t.Errorf("error = %q, want it to begin %q", got, wedged(1, 1001))
		}

		small := newUpdatedServer(t, &updatedServer{rows: staircase()}, WithMaxListBodyBytes(800))
		keys, errs = collectItems(small.UpdatedSince(t.Context(), "2", MetadataTypeEpisode, 1000, 1, nil))
		if len(keys) != 5 || len(errs) != 0 {
			t.Errorf("UpdatedSince(size 1) = %d keys, errors %v, want all 5 keys and no error: a smaller size moved the bound", len(keys), errs)
		}
	})
}
