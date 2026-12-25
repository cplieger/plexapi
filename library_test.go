package plexapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/outbound/rest"
)

// refusedAnswer checks that err is an AnswerError with f's words.
func refusedAnswer(t *testing.T, err error, f flaw) {
	t.Helper()
	if a, ok := errors.AsType[*rest.AnswerError](err); !ok || a.Error() != f.err().Error() || a.Field != f.field {
		t.Errorf("%v, want %v", err, f.err())
	}
}

func unsent(t *testing.T, s *seen, errs ...error) {
	t.Helper()
	for _, err := range errs {
		if !errors.Is(err, ErrArgument) {
			t.Errorf("%v, want ErrArgument", err)
		}
	}
	if len(s.requests()) != 0 {
		t.Errorf("sent %q, want nothing", s.requests())
	}
}

// TestABrokenFileNameCostsNoItem: Linux file names are bytes, and one that is
// no UTF-8 comes with the sign for that in its place.
func TestABrokenFileNameCostsNoItem(t *testing.T) {
	const body = `{"MediaContainer":{"size":1,"totalSize":1,"offset":0,"Metadata":[{"ratingKey":"7","type":"movie","title":"Caf\u00e9","Media":[{"Part":[{"file":"/m/Caf` + "\xe9" + `.mkv"}]}]}]}}`
	srv, _ := serve(t, answer(http.StatusOK, body))
	c := newTestClient(t, srv)
	one, err := c.Metadata(t.Context(), "7")
	if err != nil || one.Media[0].Part[0].File != "/m/Caf\ufffd.mkv" {
		t.Errorf("Metadata = %+v, %v", one, err)
	}
	all, err := c.SectionItems(t.Context(), "1")
	if err != nil || len(all) != 1 || all[0].Media[0].Part[0].File != "/m/Caf\ufffd.mkv" {
		t.Errorf("SectionItems = %+v, %v", all, err)
	}
}

func TestMetadataHoldsTheItemAskedFor(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		flaw flaw
	}{
		"empty container": {`{"MediaContainer":{}}`, otherItem},
		"no rows":         {`{"MediaContainer":{"Metadata":[]}}`, otherItem},
		"another key":     {`{"MediaContainer":{"Metadata":[{"ratingKey":"43"}]}}`, otherItem},
		"no key":          {`{"MediaContainer":{"Metadata":[{"title":"x"},null,{"ratingKey":42}]}}`, otherItem},
		"another type":    {`{"MediaContainer":{"Metadata":[{"ratingKey":"42","index":"x1"}]}}`, brokenItem},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _ := serve(t, answer(200, tc.body))
			item, err := newTestClient(t, srv).Metadata(t.Context(), "42")
			if item != nil {
				t.Errorf("item = %+v beside an error", item)
			}
			refusedAnswer(t, err, tc.flaw)
		})
	}
	t.Run("an own type beside other rows", func(t *testing.T) {
		srv, _ := serve(t, answer(200, `{"MediaContainer":{"Metadata":[{"ratingKey":"43","Label":5},{"ratingKey":"42","Label":[{"tag":"kids"}]}]}}`))
		show, err := newTestClient(t, srv).FetchMetadataByKey[struct {
			Label []struct {
				Tag string `json:"tag"`
			} `json:"Label"`
		}](t.Context(), "42")
		if err != nil || len(show.Label) != 1 || show.Label[0].Tag != "kids" {
			t.Errorf("%+v, %v; want the label of item 42", show, err)
		}
	})
}

func TestKeysAreCheckedBeforeSending(t *testing.T) {
	srv, s := serve(t, answer(200, ""))
	c := newTestClient(t, srv)
	for _, key := range []RatingKey{"", "abc", "show/42", "42/../1", "4 2", "-1", "+1", "0042", "0"} {
		_, errMeta := c.Metadata(t.Context(), key)
		_, errAll := c.SectionItems(t.Context(), key)
		_, errCount := c.CountSectionItems(t.Context(), key, 0)
		_, errFile := c.ItemsByFile(t.Context(), key, MetadataTypeMovie, "/a.mkv")
		_, errRecent := RecentlyAddedPath(key, MetadataTypeMovie, 0)
		_, errChildren := ChildrenPath(key)
		_, errLeaves := AllLeavesPath(key)
		unsent(t, s, key.Validate(), c.RefreshMetadata(t.Context(), key), errMeta, errAll, errCount, errFile, errRecent, errChildren, errLeaves)
	}
	_, errGUID := c.ShowForEpisodeGUID(t.Context(), "")
	unsent(t, s, errGUID)
	if _, err := c.FetchMetadata[Item](t.Context(), Path{}); err == nil || len(s.requests()) != 0 {
		t.Errorf("FetchMetadata of no path = %v after %q, want an error and nothing sent", err, s.requests())
	}
}

// Plex reads a filter only with its comparator as it is and ignores any other.
func TestPathsAsPlexReadsThem(t *testing.T) {
	srv, s := serve(t, answer(200, `{"MediaContainer":{"Metadata":[{"ratingKey":"7"}]}}`))
	c := newTestClient(t, srv)
	for want, do := range map[string]call{
		"GET /status/sessions": path(SessionsPath(), nil),
		"GET /status/sessions/history/all?sort=viewedAt:desc&viewedAt>=1700000000":                path(HistoryPath(1700000000), nil),
		"GET /status/sessions/history/all?sort=viewedAt:desc&viewedAt>=-5":                        path(HistoryPath(-5), nil),
		"GET /library/sections/2/all?type=4&sort=addedAt:desc&addedAt>=1700000000&includeGuids=1": path(RecentlyAddedPath("2", MetadataTypeEpisode, 1700000000)),
		"GET /library/metadata/7/children":                                                        path(ChildrenPath("7")),
		"GET /library/metadata/7/allLeaves":                                                       path(AllLeavesPath("7")),
		"PUT /library/metadata/42/refresh":                                                        func(_ context.Context, c *Client) error { return c.RefreshMetadata(t.Context(), "42") },
		"PUT /library/parts/10?allParts=1&audioStreamID=100": func(_ context.Context, c *Client) error {
			return c.SetAudioStream(t.Context(), StreamSelection{PartID: 10, StreamID: 100})
		},
		"PUT /library/parts/10?allParts=1&subtitleStreamID=0": func(_ context.Context, c *Client) error {
			return c.SetSubtitleStream(t.Context(), StreamSelection{PartID: 10})
		},
	} {
		if err := do(t.Context(), c); err != nil {
			t.Errorf("%s: %v", want, err)
		}
		if got := s.requests(); got[len(got)-1] != want {
			t.Errorf("asked %q, want %q", got[len(got)-1], want)
		}
	}
}

func TestCountSectionItems(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want int64
		flaw flaw
	}{
		"a count":                {body: `{"MediaContainer":{"totalSize":4360}}`, want: 4360},
		"a count of nothing":     {body: `{"MediaContainer":{"totalSize":0,"size":0}}`},
		"no count":               {body: `{"MediaContainer":{"size":0}}`, flaw: noCount},
		"a row but no count":     {body: `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"7"}]}}`, flaw: noCount},
		"a negative count":       {body: `{"MediaContainer":{"totalSize":-1}}`, flaw: wrongCount},
		"a count below the rows": {body: `{"MediaContainer":{"totalSize":0,"size":1,"Metadata":[{"ratingKey":"7"}]}}`, flaw: wrongCount},
	} {
		t.Run(name, func(t *testing.T) {
			srv, s := serve(t, answer(200, tc.body))
			n, err := newTestClient(t, srv).CountSectionItems(t.Context(), "4", MetadataTypeEpisode)
			if n != tc.want {
				t.Errorf("count = %d, want %d", n, tc.want)
			}
			if tc.flaw != (flaw{}) {
				refusedAnswer(t, err, tc.flaw)
			} else if err != nil {
				t.Error(err)
			}
			if want := "GET /library/sections/4/all?X-Plex-Container-Size=1&X-Plex-Container-Start=0&type=4"; s.requests()[0] != want {
				t.Errorf("asked %q, want %q", s.requests()[0], want)
			}
		})
	}
}

func TestShowForEpisodeGUID(t *testing.T) {
	for name, tc := range map[string]struct {
		rows, want string
		flaw       flaw
	}{
		"one show":                       {rows: `{"grandparentRatingKey":"9"},{"grandparentRatingKey":"9"}`, want: "9"},
		"no match":                       {},
		"a movie":                        {rows: `{"ratingKey":"7","type":"movie"}`},
		"an episode beside a show":       {rows: `{"ratingKey":"7","type":"show"},{"grandparentRatingKey":"9"}`, want: "9"},
		"two shows":                      {rows: `{"grandparentRatingKey":"9"},{"grandparentRatingKey":"8"}`, flaw: twoShows},
		"a word as key":                  {rows: `{"grandparentRatingKey":"nope"}`, flaw: badShow},
		"0 as key":                       {rows: `{"grandparentRatingKey":"0"}`, flaw: badShow},
		"a leading zero":                 {rows: `{"grandparentRatingKey":"007"}`, flaw: badShow},
		"a key past int64 beside a show": {rows: `{"grandparentRatingKey":"9"},{"grandparentRatingKey":"9223372036854775808"}`, flaw: badShow},
	} {
		t.Run(name, func(t *testing.T) {
			srv, s := serve(t, answer(200, `{"MediaContainer":{"Metadata":[`+tc.rows+`]}}`))
			show, err := newTestClient(t, srv).ShowForEpisodeGUID(t.Context(), "plex://episode/abc")
			if show != tc.want {
				t.Errorf("show = %q, want %q", show, tc.want)
			}
			if tc.flaw != (flaw{}) {
				refusedAnswer(t, err, tc.flaw)
			} else if err != nil {
				t.Error(err)
			}
			if want := "GET /library/all?guid=plex%3A%2F%2Fepisode%2Fabc"; s.requests()[0] != want {
				t.Errorf("asked %q, want %q", s.requests()[0], want)
			}
		})
	}
}

func TestSectionLocations(t *testing.T) {
	sections, err := newTestClient(t, recordedServer(t, "sections.json")).Sections(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]Location{}
	for _, s := range sections {
		got[s.Key] = s.Locations
	}
	if want := []Location{{ID: 40, Path: "/media/animemovies"}, {ID: 23, Path: "/media/movies"}}; !slices.Equal(got["1"], want) {
		t.Errorf("section 1 = %+v, want %+v", got["1"], want)
	}
	srv, _ := serve(t, answer(200, `{"MediaContainer":{"Directory":[{"key":"1"},{"key":"2","Location":null},{"key":"3","Location":[]},{"key":"4","Location":[{"id":"7","path":"/m"}]}]}}`))
	sections, err = newTestClient(t, srv).Sections(t.Context())
	if err != nil || len(sections) != 4 {
		t.Fatalf("%+v, %v; want 4 sections", sections, err)
	}
	for _, s := range sections[:3] {
		if s.Locations == nil || len(s.Locations) != 0 {
			t.Errorf("section %s: %#v, want an empty, non-nil list", s.Key, s.Locations)
		}
	}
	if want := []Location{{ID: 7, Path: "/m"}}; !slices.Equal(sections[3].Locations, want) {
		t.Errorf("a quoted id = %+v, want %+v", sections[3].Locations, want)
	}
}

func TestAnAnswerOfAnotherTypeNamesItsPlace(t *testing.T) {
	for body, field := range map[string]string{
		`{"MediaContainer":{"Directory":[{"key":"1","title":5}]}}`:                   "/MediaContainer/Directory/[]/title",
		`{"MediaContainer":{"Directory":[{"key":"1","Location":[{"id":"x4242"}]}]}}`: "/MediaContainer/Directory/[]/Location/[]/id",
	} {
		srv, _ := serve(t, answer(200, body))
		_, err := newTestClient(t, srv).Sections(t.Context())
		if a, ok := errors.AsType[*rest.AnswerError](err); !ok || a.Field != field || strings.Contains(err.Error(), "4242") {
			t.Errorf("%v, want an AnswerError at %s without the value", err, field)
		}
	}
}

func TestItemsByFileRefusesArguments(t *testing.T) {
	srv, s := serve(t, answer(200, ""))
	c := newTestClient(t, srv)
	const secret = "s3cr3t-file"
	for _, tt := range []struct {
		file  string
		mtype int
	}{
		{"/" + secret, 0},
		{"/" + secret, 2},
		{"/" + secret, 3},
		{"", MetadataTypeMovie},
		{"movies/" + secret, MetadataTypeMovie},
		{"./" + secret, MetadataTypeEpisode},
		{"C:" + secret, MetadataTypeMovie},
		{`1:\` + secret, MetadataTypeMovie},
		{`\` + secret, MetadataTypeMovie},
		{`\\`, MetadataTypeMovie},
		{`\\` + secret + `\`, MetadataTypeMovie},
		{`\\\` + secret, MetadataTypeMovie},
		{"/" + secret + "\xa9.mkv", MetadataTypeMovie},
	} {
		items, err := c.ItemsByFile(t.Context(), "1", tt.mtype, tt.file)
		unsent(t, s, err)
		if items != nil || strings.Contains(err.Error(), secret) {
			t.Errorf("ItemsByFile(%d, %q) = %v, %v; want no item and no path in the error", tt.mtype, tt.file, items, err)
		}
	}
}

func TestItemsByFileTakesEveryWholePath(t *testing.T) {
	var asked atomic.Value
	srv, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		asked.Store(r.URL.Query().Get("file"))
		_, _ = w.Write([]byte(searchAnswer(0, 0)))
	})
	c := newTestClient(t, srv)
	for _, file := range []string{"/", "/a.mkv", `C:\Media\a.mkv`, "d:/Media/a.mkv", `\\nas\share\a.mkv`, "/tv/A+B & C #1?=%.mkv"} {
		items, err := c.ItemsByFile(t.Context(), "1", MetadataTypeMovie, file)
		if err != nil || items == nil || len(items) != 0 || asked.Load() != file {
			t.Errorf("ItemsByFile(%q) = %v, %v, asked for %q; want an empty, non-nil list for that file", file, items, err, asked.Load())
		}
	}
}

// probeMovie is the movie file the recorded searches ask for, held by item 3.
const probeMovie = "/data/plexmedia/movies/Probe Movie (2020)/Probe Movie (2020).mkv"

// recordedRequestServer replays testdata/answers/<name>.json only to the request
// it was recorded under: an answer measures only what was asked. The order of
// the parameters is free, but each has to be written as it was.
func recordedRequestServer(t *testing.T, name string) (*httptest.Server, *seen) {
	t.Helper()
	a := loadAnswer(t, name)
	line, _, _ := strings.Cut(a.Request, ": ")
	return serve(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Method + " " + r.URL.RequestURI(); inOrder(got) != inOrder(line) {
			t.Errorf("asked %q, want the recorded %q", got, line)
			w.WriteHeader(http.StatusTeapot)
			return
		}
		a.write(w)
	})
}

func inOrder(line string) string {
	target, query, _ := strings.Cut(line, "?")
	terms := strings.Split(query, "&")
	slices.Sort(terms)
	return target + "?" + strings.Join(terms, "&")
}

func testdataBody(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// searchRow is a movie whose one media has these files as its parts.
func searchRow(key string, files ...string) string {
	parts := make([]map[string]any, len(files))
	for i, f := range files {
		parts[i] = map[string]any{"id": i + 1, "file": f}
	}
	row, _ := json.Marshal(map[string]any{"ratingKey": key, "type": "movie", "Media": []any{map[string]any{"id": 1, "Part": parts}}})
	return string(row)
}

func searchAnswer(size, total int, rows ...string) string {
	return `{"MediaContainer":{"size":` + strconv.Itoa(size) + `,"totalSize":` + strconv.Itoa(total) +
		`,"offset":0,"Metadata":[` + strings.Join(rows, ",") + `]}}`
}

func itemKeys(items []Item) []string {
	keys := make([]string, len(items))
	for i := range items {
		keys[i] = items[i].RatingKey
	}
	return keys
}

func partFiles(it *Item) []string {
	var files []string
	for _, m := range it.Media {
		for _, p := range m.Part {
			files = append(files, p.File)
		}
	}
	return files
}

// TestItemsByFileRecorded replays the file searches testdata/README.md lists
// from Plex Media Server 1.43.7.11114, each beside the by-key answer of every
// item it returns.
func TestItemsByFileRecorded(t *testing.T) {
	const (
		movies = "/data/plexmedia/movies/"
		season = "/data/plexmedia/tv/Probe Show/Season 01/"
	)
	for _, tt := range []struct {
		name, answer string
		section      RatingKey
		file         string
		want         []string
		mtype        int
	}{
		{"a counted zero is no match", "counted-zero", "1", movies + "No Such Movie (1999)/No Such Movie (1999).mkv", []string{}, MetadataTypeMovie},
		{"a movie", "movie-hit", "1", probeMovie, []string{"3"}, MetadataTypeMovie},
		{"an episode", "show-hit", "2", season + "Probe Show - S01E01.mkv", []string{"9"}, MetadataTypeEpisode},
		{"two episodes in one file", "two-episode-file", "2", season + "Probe Show - S01E03-E04.mkv", []string{"11", "12"}, MetadataTypeEpisode},
		{"a movie by its second part", "multipart", "1", movies + "Part Film (2020)/Part Film (2020) - pt2.mkv", []string{"2"}, MetadataTypeMovie},
		// Plex lists item 3 for the lowercased path, and item 3's part is the
		// mixed-case file.
		{"another letter case is no match", "case-only", "1", strings.ToLower(probeMovie), []string{}, MetadataTypeMovie},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv, s := recordedRequestServer(t, "answer-file-search-"+tt.answer)
			items, err := newTestClient(t, srv).ItemsByFile(t.Context(), tt.section, tt.mtype, tt.file)
			if err != nil {
				t.Fatal(err)
			}
			if n := len(s.requests()); n != 1 {
				t.Errorf("%d requests, want 1", n)
			}
			if got := itemKeys(items); items == nil || !slices.Equal(got, tt.want) {
				t.Fatalf("items = %v, want %v in the answer's order", got, tt.want)
			}
			for i := range items {
				if !slices.Contains(partFiles(&items[i]), tt.file) {
					t.Errorf("item %s has the files %q, want %q among them", items[i].RatingKey, partFiles(&items[i]), tt.file)
				}
				byKeySrv, _ := recordedRequestServer(t, "answer-file-search-"+tt.answer+"-item-"+items[i].RatingKey)
				byKey, err := newTestClient(t, byKeySrv).Metadata(t.Context(), RatingKey(items[i].RatingKey))
				if err != nil {
					t.Fatal(err)
				}
				if got, want := partFiles(&items[i]), partFiles(byKey); !slices.Equal(got, want) {
					t.Errorf("item %s has the files %q, want all its by-key answer has, %q", items[i].RatingKey, got, want)
				}
			}
		})
	}
}

// No recording has another path beside the file asked for, so this one is made.
func TestItemsByFileDropsOtherFiles(t *testing.T) {
	const file = "/tv/Show/S01E01-E02.mkv"
	srv, _ := serve(t, answer(200, searchAnswer(4, 4,
		searchRow("11", file), searchRow("12", file+".bak"), searchRow("13", file), searchRow("14", "/TV/Show/S01E01-E02.mkv"))))
	items, err := newTestClient(t, srv).ItemsByFile(t.Context(), "2", MetadataTypeEpisode, file)
	if got := itemKeys(items); err != nil || !slices.Equal(got, []string{"11", "13"}) {
		t.Errorf("items = %v, %v; want 11 and 13", got, err)
	}
}

// Most of these no server wrote, so all but the three recorded ones are made.
func TestItemsByFileRefusesAnAnswerThatMayLackAMatch(t *testing.T) {
	const file = "/m/s3cr3t-file.mkv"
	hit := searchRow("1", file)
	for name, tt := range map[string]struct {
		body string
		flaw flaw
	}{
		"no page asked, no match":          {testdataBody(t, "file-search-unpaged-miss.json"), noCount},
		"no page asked, a match":           {testdataBody(t, "file-search-unpaged-hit.json"), noCount},
		"no size":                          {`{"MediaContainer":{"totalSize":1,"Metadata":[` + hit + `]}}`, missized},
		"a size above the rows":            {searchAnswer(2, 1, hit), missized},
		"a size below the rows":            {searchAnswer(0, 1, hit), missized},
		"a page past the end":              {testdataBody(t, "file-search-paged-past-end.json"), cutShort},
		"more matches than one page":       {searchAnswer(1, 2, hit), cutShort},
		"a count below the rows":           {searchAnswer(2, 1, hit, hit), cutShort},
		"a negative count":                 {searchAnswer(0, -1), cutShort},
		"a row without media":              {searchAnswer(2, 2, hit, `{"ratingKey":"2","type":"movie"}`), fileless},
		"another file and a nameless part": {searchAnswer(1, 1, `{"ratingKey":"2","Media":[{"Part":[{"id":1,"file":"/other.mkv"},{"id":2}]}]}`), fileless},
		"a row whose part names no file":   {searchAnswer(1, 1, `{"ratingKey":"2","Media":[{"Part":[{"id":1}]}]}`), fileless},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _ := serve(t, answer(200, tt.body))
			items, err := newTestClient(t, srv).ItemsByFile(t.Context(), "1", MetadataTypeMovie, file)
			refusedAnswer(t, err, tt.flaw)
			if items != nil || strings.Contains(err.Error(), "s3cr3t") {
				t.Errorf("%v, %v; want no item and no file in the error", items, err)
			}
		})
	}
}
