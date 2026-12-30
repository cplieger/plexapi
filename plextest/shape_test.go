package plextest_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/apptest/fixtures"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/plexapi/v4"
	"github.com/cplieger/plexapi/v4/plextest"
)

// The fake's own oracle: plexapi's recorded Plex answers. Each test seeds
// the fake with the recording decoded into plexapi's types, asks the
// recorded request, and compares every field plexapi models: a field the
// recording carries must come back with its kind and value, and a field it
// lacks may come back only as a zero named in zeroWritten.

// zeroWritten are the numeric fields plexapi's types write as a 0 the type
// cannot tell from absent, so the fake writes them where Plex leaves them
// out (docs/testing.md: a numeric zero is written).
var zeroWritten = []string{"channels", "index", "librarySectionID", "parentIndex", "year"}

// reads are the wire names plexapi's types model, by level, written out
// apart from the Go tags. Where a recording carries one, plexapi's model
// must hold it too: a tag that stops matching drops the field from the
// seed and the model alike, so the comparison would no longer see it.
var reads = map[string][]string{
	"row": {
		"lastViewedAt", "viewCount", "User", "TranscodeSession", "Session", "Player", "grandparentRatingKey", "key",
		"ratingKey", "grandparentKey", "title", "parentTitle", "grandparentTitle", "type", "guid", "librarySectionTitle",
		"sessionKey", "parentRatingKey", "Guid", "Media", "Label", "addedAt", "updatedAt", "viewedAt", "year", "index",
		"parentIndex", "librarySectionID", "accountID",
	},
	"Guid":  {"id"},
	"Label": {"tag"},
	"Media": {"videoResolution", "videoCodec", "Part", "id", "bitrate"},
	"Part":  {"size", "file", "decision", "Stream", "id"},
	"Stream": {
		"key", "languageCode", "languageTag", "displayTitle", "extendedDisplayTitle", "title", "codec",
		"audioChannelLayout", "id", "streamType", "channels", "selected", "default", "forced", "hearingImpaired",
		"visualImpaired", "file",
	},
	"User":    {"title", "id"},
	"Player":  {"device", "product", "state", "machineIdentifier", "local"},
	"Session": {"location", "bandwidth"},
	"TranscodeSession": {
		"transcodeHwRequested", "transcodeHwFullPipeline", "transcodeHwDecoding", "transcodeHwEncoding", "videoDecision",
		"audioDecision", "subtitleDecision", "sourceVideoCodec", "sourceAudioCodec", "videoCodec", "audioCodec",
	},
	"Directory": {"scannedAt", "key", "title", "type", "Location"},
	"Location":  {"path", "id"},
}

// holds checks, level by level, that m models every name reads lists that
// the recording w carries.
func holds(t *testing.T, path, level string, m, w any) {
	t.Helper()
	switch wt := w.(type) {
	case []any:
		ml, _ := m.([]any)
		for i := range min(len(ml), len(wt)) {
			holds(t, fmt.Sprintf("%s[%d]", path, i), level, ml[i], wt[i])
		}
	case map[string]any:
		mm, _ := m.(map[string]any)
		for _, k := range reads[level] {
			if _, recorded := wt[k]; !recorded {
				continue
			}
			if _, ok := mm[k]; !ok {
				t.Errorf("%s: plexapi's model has no %q, which the recording carries", path, k)
				continue
			}
			if _, nested := reads[k]; nested {
				holds(t, path+"."+k, k, mm[k], wt[k])
			}
		}
	}
}

func decodeNumbers(t *testing.T, b []byte, v any) {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(v); err != nil {
		t.Fatalf("Setup: decode: %v", err)
	}
}

type recording struct {
	line string
	body []byte
}

// readAnswer reads a testdata/answers file: its request line and body.
func readAnswer(t *testing.T, name string) recording {
	t.Helper()
	a := fixtures.Load(t, os.DirFS("../testdata/answers"), name)
	line, _, _ := strings.Cut(a.Request, ": ")
	line, _, _ = strings.Cut(line, ", ")
	return recording{line: line, body: a.Body}
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "testdata", name))
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	return b
}

type envelope struct {
	MediaContainer struct {
		Metadata  []plexapi.Item
		Directory []plexapi.Section
	}
}

// model is v as plexapi's type marshals it: the fields plexapi models.
func model(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	var m any
	decodeNumbers(t, b, &m)
	return m
}

// same compares got with the recording want over the fields of m.
func same(t *testing.T, path string, m, got, want any) {
	t.Helper()
	w, isMap := want.(map[string]any)
	switch mt := m.(type) {
	case map[string]any:
		if !isMap {
			// A decode-only type, such as plexapi.FlexBool, marshals as {}.
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s = %#v, recorded %#v", path, got, want)
			}
			return
		}
		g, _ := got.(map[string]any)
		for k, mv := range mt {
			gv, inGot := g[k]
			wv, inWant := w[k]
			switch {
			case inWant && !inGot:
				t.Errorf("%s.%s: absent, recorded %v", path, k, wv)
			case !inWant && inGot && (gv != json.Number("0") || !slices.Contains(zeroWritten, k)):
				t.Errorf("%s.%s = %v, recorded absent", path, k, gv)
			case inWant:
				same(t, path+"."+k, mv, gv, wv)
			}
		}
		for k := range g {
			if _, ok := mt[k]; !ok {
				t.Errorf("%s.%s: written, but plexapi models no such field", path, k)
			}
		}
	case []any:
		g, _ := got.([]any)
		w, _ := want.([]any)
		if len(g) != len(w) || len(mt) != len(w) {
			t.Errorf("%s: %d entries, recorded %d", path, len(g), len(w))
			return
		}
		for i := range w {
			same(t, fmt.Sprintf("%s[%d]", path, i), mt[i], g[i], w[i])
		}
	default:
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, recorded %#v", path, got, want)
		}
	}
}

// shape compares an answer with its recording: the envelope's counts and
// every row over plexapi's model of it.
func shape(t *testing.T, name string, got reply, want []byte, rowsKey string) {
	t.Helper()
	if got.status != http.StatusOK || got.header.Get("X-Plex-Protocol") != "1.0" {
		t.Fatalf("%s = %d %v, want a marked 200", name, got.status, got.header)
	}
	var g, w struct{ MediaContainer map[string]any }
	decodeNumbers(t, []byte(got.body), &g)
	decodeNumbers(t, want, &w)
	for _, k := range []string{"size", "totalSize", "offset"} {
		if gv, wv := g.MediaContainer[k], w.MediaContainer[k]; !reflect.DeepEqual(gv, wv) {
			t.Errorf("%s: MediaContainer.%s = %v, recorded %v", name, k, gv, wv)
		}
	}
	var typed envelope
	decodeNumbers(t, want, &typed)
	m, level := model(t, typed.MediaContainer.Metadata), "row"
	if rowsKey == "Directory" {
		m, level = model(t, typed.MediaContainer.Directory), "Directory"
	}
	holds(t, name, level, m, w.MediaContainer[rowsKey])
	same(t, name, m, g.MediaContainer[rowsKey], w.MediaContainer[rowsKey])
}

func TestShapeUpdatedSince(t *testing.T) {
	want := readFixture(t, "updated-since.json")
	var typed envelope
	decodeNumbers(t, want, &typed)
	s := plextest.New(t)
	s.SetSections(plexapi.Section{Key: "2", Type: "show"})
	s.SetItems("2", typed.MediaContainer.Metadata...)
	got := do(t, s, "GET /library/sections/2/all?type=4&sort=updatedAt:asc&updatedAt>=1792200404&X-Plex-Container-Start=0&X-Plex-Container-Size=50", true)
	shape(t, "updated-since", got, want, "Metadata")
}

func TestShapeSections(t *testing.T) {
	want := readFixture(t, "sections.json")
	var typed envelope
	decodeNumbers(t, want, &typed)
	s := plextest.New(t)
	s.SetSections(typed.MediaContainer.Directory...)
	shape(t, "sections", do(t, s, "GET /library/sections", true), want, "Directory")
}

func TestShapeItemByKey(t *testing.T) {
	for _, name := range []string{"answer-item-present.json", "answer-subtitle-codec-sidecars.json"} {
		t.Run(name, func(t *testing.T) {
			rec := readAnswer(t, name)
			var typed envelope
			decodeNumbers(t, rec.body, &typed)
			s := plextest.New(t)
			s.SetSections(plexapi.Section{Key: "1", Type: "movie"})
			s.SetItems("1", typed.MediaContainer.Metadata...)
			shape(t, name, do(t, s, rec.line, true), rec.body, "Metadata")
		})
	}
}

// Each recorded file search, seeded with the by-key answers of the items
// it lists: the search answer has no streams, the by-key answers do.
func TestShapeFileSearches(t *testing.T) {
	for _, tc := range []struct {
		search, kind, section string
		items                 []string
	}{
		{"answer-file-search-movie-hit.json", "movie", "1", []string{"answer-file-search-movie-hit-item-3.json"}},
		{"answer-file-search-show-hit.json", "show", "2", []string{"answer-file-search-show-hit-item-9.json"}},
		{"answer-file-search-multipart.json", "movie", "1", []string{"answer-file-search-multipart-item-2.json"}},
		{"answer-file-search-two-episode-file.json", "show", "2", []string{"answer-file-search-two-episode-file-item-11.json", "answer-file-search-two-episode-file-item-12.json"}},
	} {
		t.Run(tc.search, func(t *testing.T) {
			s := plextest.New(t)
			s.SetSections(plexapi.Section{Key: tc.section, Type: tc.kind})
			var seeded []plexapi.Item
			var byKey []recording
			for _, name := range tc.items {
				rec := readAnswer(t, name)
				var typed envelope
				decodeNumbers(t, rec.body, &typed)
				seeded = append(seeded, typed.MediaContainer.Metadata...)
				byKey = append(byKey, rec)
			}
			s.SetItems(tc.section, seeded...)
			search := readAnswer(t, tc.search)
			shape(t, tc.search, do(t, s, search.line, true), search.body, "Metadata")
			for i, rec := range byKey {
				shape(t, tc.items[i], do(t, s, rec.line, true), rec.body, "Metadata")
			}
		})
	}
}

// The live-checked session graph (endpoints_test.go,
// TestSessionsDecodesSessionGraph), with the size every MediaContainer
// carries: the quoted ids and the session fields.
func TestShapeSession(t *testing.T) {
	want := []byte(`{"MediaContainer":{"size":2,"Metadata":[
		{"ratingKey":"1","sessionKey":"3","title":"Movie",
		 "User":{"id":"7","title":"alice"},
		 "Player":{"device":"TV","product":"Plex for LG","state":"playing","machineIdentifier":"m1","local":true},
		 "Session":{"location":"lan","bandwidth":20000},
		 "TranscodeSession":{"videoDecision":"transcode","audioDecision":"copy","transcodeHwRequested":true,"transcodeHwFullPipeline":false},
		 "Media":[{"id":"55","videoResolution":"1080","bitrate":8000,
			"Part":[{"id":"66","decision":"transcode","Stream":[
				{"id":"77","streamType":2,"languageCode":"eng","selected":true}]}]}]},
		{"ratingKey":"2","sessionKey":"4","title":"Other",
		 "TranscodeSession":{"transcodeHwRequested":false,"transcodeHwFullPipeline":true}}]}}`)
	var typed envelope
	decodeNumbers(t, want, &typed)
	s := plextest.New(t)
	s.SetSessions(typed.MediaContainer.Metadata...)
	shape(t, "session", do(t, s, "GET /status/sessions", true), want, "Metadata")
}

// TestShapeBelowAShow holds the seasons and episodes the fake finds by their parents'
// keys to what a Plex server with two shows answered (testdata/README.md).
func TestShapeBelowAShow(t *testing.T) {
	s := plextest.New(t)
	s.SetSections(plexapi.Section{Key: "1", Type: plexapi.SectionTypeShow})
	items := []plexapi.Item{{RatingKey: "1", Type: "show"}, {RatingKey: "10", Type: "show"}}
	for _, name := range []string{"children-show.json", "children-one-season.json", "leaves-show.json"} {
		var typed envelope
		decodeNumbers(t, readFixture(t, name), &typed)
		items = append(items, typed.MediaContainer.Metadata...)
	}
	s.SetItems("1", items...)
	const window = "?X-Plex-Container-Start="
	for name, line := range map[string]string{
		"children-show.json":        "GET /library/metadata/1/children",
		"children-one-season.json":  "GET /library/metadata/10/children",
		"children-season.json":      "GET /library/metadata/2/children",
		"children-show-window.json": "GET /library/metadata/1/children" + window + "0&X-Plex-Container-Size=1",
		"leaves-show.json":          "GET /library/metadata/1/allLeaves",
		"leaves-show-window.json":   "GET /library/metadata/1/allLeaves" + window + "2&X-Plex-Container-Size=2",
		"leaves-season.json":        "GET /library/metadata/2/allLeaves",
	} {
		t.Run(name, func(t *testing.T) { shape(t, name, do(t, s, line, true), readFixture(t, name), "Metadata") })
	}
	for line, status := range map[string]int{
		"GET /library/metadata/3/children":  http.StatusBadRequest,
		"GET /library/metadata/99/children": http.StatusNotFound,
	} {
		if got := do(t, s, line, true); got.status != status || got.header.Get("X-Plex-Protocol") != "1.0" {
			t.Errorf("%s = %d %v, want a marked %d", line, got.status, got.header, status)
		}
	}
	c, err := plexapi.New("http://plex.test", masked.NewSecret(plextest.Token), plexapi.WithHTTPClient(&http.Client{Transport: s.Transport()}))
	if err != nil {
		t.Fatal(err)
	}
	if seasons, err := c.Children(t.Context(), "1"); err != nil || len(seasons) != 2 {
		t.Errorf("Children() = %d seasons, %v; want 2", len(seasons), err)
	}
	if episodes, err := c.AllLeaves(t.Context(), "1"); err != nil || len(episodes) != 6 {
		t.Errorf("AllLeaves() = %d episodes, %v; want 6", len(episodes), err)
	}
	s.SetPageCap(1)
	var capped struct{ MediaContainer map[string]any }
	decodeNumbers(t, []byte(do(t, s, "GET /library/metadata/1/children", true).body), &capped)
	if got := capped.MediaContainer; got["size"] != json.Number("1") || got["Directory"] != nil {
		t.Errorf("a page capped at 1 = %v, want one season and no other entry", got)
	}
}

func TestAccounts(t *testing.T) {
	s := plextest.New(t)
	c, err := plexapi.New("http://plex.test", masked.NewSecret(plextest.Token), plexapi.WithHTTPClient(&http.Client{Transport: s.Transport()}))
	if err != nil {
		t.Fatal(err)
	}
	var recorded struct {
		MediaContainer struct{ Account []plexapi.Account }
	}
	decodeNumbers(t, readFixture(t, "accounts.json"), &recorded)
	if got, err := c.Accounts(t.Context()); err != nil || !slices.Equal(got, recorded.MediaContainer.Account) {
		t.Errorf("Accounts() of a new server = %v, %v; want the recorded %v", got, err, recorded.MediaContainer.Account)
	}
	want := []plexapi.Account{{ID: 1, Name: "alice"}, {ID: 7, Name: "bob"}}
	s.SetAccounts(want...)
	if got, err := c.Accounts(t.Context()); err != nil || !slices.Equal(got, want) {
		t.Errorf("Accounts() = %v, %v; want %v", got, err, want)
	}
}

func TestListingGUIDsOnlyWhenAsked(t *testing.T) {
	s := plextest.New(t)
	s.SetSections(plexapi.Section{Key: "1", Type: "movie"})
	s.SetItems("1", plexapi.Item{RatingKey: "1", Type: "movie", GUIDs: []plexapi.GUID{{ID: "imdb://tt1"}}})
	if got := do(t, s, "GET /library/sections/1/all?type=1", true).body; strings.Contains(got, "imdb://tt1") {
		t.Errorf("a listing without includeGuids = %s, want no Guid", got)
	}
	if got := do(t, s, "GET /library/sections/1/all?type=1&includeGuids=1", true).body; !strings.Contains(got, `"Guid":[{"id":"imdb://tt1"}]`) {
		t.Errorf("a listing with includeGuids=1 = %s, want the Guid array", got)
	}
}

// TestWindowsAsRecorded holds the fake to what a Plex server with ten plays answered
// (testdata/README.md): the count follows the filter, a page names its start, and a
// page of no row counts all the same.
func TestWindowsAsRecorded(t *testing.T) {
	type container struct {
		Offset, TotalSize, Size *int64
		Metadata                []plexapi.HistoryEntry
	}
	decode := func(b []byte) container {
		var a struct{ MediaContainer container }
		if err := json.Unmarshal(b, &a); err != nil {
			t.Fatalf("Setup: %v", err)
		}
		return a.MediaContainer
	}
	s := plextest.New(t)
	s.SetHistory(decode(readFixture(t, "history-all.json")).Metadata...)
	s.SetSections(plexapi.Section{Key: "1", Type: plexapi.SectionTypeMovie}, plexapi.Section{Key: "2", Type: plexapi.SectionTypeMovie})
	s.SetItems("1", plexapi.Item{RatingKey: "1", Type: "movie", UpdatedAt: 1798366524})
	const history = "GET /status/sessions/history/all?"
	for name, line := range map[string]string{
		"history-filtered.json":        history + "viewedAt>=1798366818",
		"history-filtered-window.json": history + "viewedAt>=1798366818&sort=viewedAt:asc&X-Plex-Container-Start=0&X-Plex-Container-Size=2",
		"history-resumed-window.json":  history + "sort=viewedAt:asc&X-Plex-Container-Start=3&X-Plex-Container-Size=2",
		"history-past-end.json":        history + "sort=viewedAt:asc&X-Plex-Container-Start=50&X-Plex-Container-Size=10",
		"history-no-match.json":        history + "viewedAt>=1798466829&X-Plex-Container-Start=0&X-Plex-Container-Size=10",
		"listing-empty-section.json":   "GET /library/sections/2/all?type=1&X-Plex-Container-Start=0&X-Plex-Container-Size=10",
		"listing-no-match.json":        "GET /library/sections/1/all?type=1&updatedAt>=1798456580&X-Plex-Container-Start=0&X-Plex-Container-Size=10",
	} {
		answer := do(t, s, line, true)
		if got, want := decode([]byte(answer.body)), decode(readFixture(t, name)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %+v, want the recorded %+v", line, got, want)
		}
		if answer.status != http.StatusOK || answer.header.Get("X-Plex-Protocol") != "1.0" {
			t.Errorf("%s = %d %v, want a marked 200", line, answer.status, answer.header)
		}
	}
	c, err := plexapi.New("http://plex.test", masked.NewSecret(plextest.Token), plexapi.WithHTTPClient(&http.Client{Transport: s.Transport()}))
	if err != nil {
		t.Fatal(err)
	}
	var plays []plexapi.HistoryEntry
	for e, err := range c.WalkHistory(t.Context(), 1798366818, plexapi.Page{Size: 2}) {
		if err != nil {
			t.Fatalf("WalkHistory: %v", err)
		}
		plays = append(plays, e)
	}
	if want := decode(readFixture(t, "history-filtered.json")).Metadata; !slices.Equal(plays, want) {
		t.Errorf("WalkHistory read %+v, want the recorded plays %+v", plays, want)
	}
}
