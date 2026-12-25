package plexapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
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

func TestSectionItems(t *testing.T) {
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
	if s.Player == nil || !s.Player.Local || s.Player.MachineIdentifier != "m1" || s.Player.State != "playing" {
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

func partFiles(it Item) []string {
	var files []string
	for _, m := range it.Media {
		for _, p := range m.Part {
			files = append(files, p.File)
		}
	}
	return files
}
