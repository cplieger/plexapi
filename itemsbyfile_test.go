package plexapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestItemsByFilePath(t *testing.T) {
	t.Run("asks one page of the type with the file escaped as recorded", func(t *testing.T) {
		const file = "/data/plexmedia/movies/Probe Movie (2020)/Probe Movie (2020).mkv"
		p, err := itemsByFilePath("1", MetadataTypeMovie, file)
		if err != nil {
			t.Fatal(err)
		}
		// The file parameter is the one file-search-section-paged-0-1 sent.
		want := "/library/sections/1/all?type=1" +
			"&file=%2Fdata%2Fplexmedia%2Fmovies%2FProbe%20Movie%20%282020%29%2FProbe%20Movie%20%282020%29.mkv" +
			"&X-Plex-Container-Start=0&X-Plex-Container-Size=100"
		if p.String() != want {
			t.Errorf("path = %q, want %q", p.String(), want)
		}
		if p.kind != callByObject {
			t.Errorf("kind = %v, want callByObject: the path names a section", p.kind)
		}
	})
	t.Run("a plus and a query delimiter stay inside the file parameter", func(t *testing.T) {
		p, err := itemsByFilePath("2", MetadataTypeEpisode, "/tv/A+B & C #1?.mkv")
		if err != nil {
			t.Fatal(err)
		}
		if want := "&file=%2Ftv%2FA%2BB%20%26%20C%20%231%3F.mkv&"; !strings.Contains(p.String(), want) {
			t.Errorf("path = %q, want it to hold %q", p.String(), want)
		}
	})
	for _, file := range []string{"/", "/a.mkv", `C:\Media\a.mkv`, "d:/Media/a.mkv", `\\nas\share\a.mkv`} {
		t.Run("accepts an absolute server path "+strings.NewReplacer("/", "slash", `\`, "bslash").Replace(file), func(t *testing.T) {
			if _, err := itemsByFilePath("1", MetadataTypeMovie, file); err != nil {
				t.Errorf("itemsByFilePath(%q) = %v, want no error", file, err)
			}
		})
	}
}

func TestItemsByFilePathRefusesInput(t *testing.T) {
	const secret = "s3cr3t-file"
	tests := []struct {
		name    string
		section RatingKey
		file    string
		mtype   int
	}{
		{name: "an invalid section key", section: "01", mtype: MetadataTypeMovie, file: "/" + secret},
		{name: "an empty section key", section: "", mtype: MetadataTypeMovie, file: "/" + secret},
		{name: "no type", section: "1", mtype: 0, file: "/" + secret},
		{name: "the show type", section: "1", mtype: 2, file: "/" + secret},
		{name: "the season type", section: "1", mtype: 3, file: "/" + secret},
		{name: "an empty file", section: "1", mtype: MetadataTypeMovie, file: ""},
		{name: "a relative file", section: "1", mtype: MetadataTypeMovie, file: "movies/" + secret},
		{name: "a dot-relative file", section: "1", mtype: MetadataTypeEpisode, file: "./" + secret},
		{name: "a drive-relative file", section: "1", mtype: MetadataTypeMovie, file: "C:" + secret},
		{name: "a non-letter drive", section: "1", mtype: MetadataTypeMovie, file: `1:\` + secret},
		{name: "a single backslash root", section: "1", mtype: MetadataTypeMovie, file: `\` + secret},
		{name: "a bare UNC prefix", section: "1", mtype: MetadataTypeMovie, file: `\\`},
		{name: "a UNC host with no share", section: "1", mtype: MetadataTypeMovie, file: `\\` + secret + `\`},
		{name: "a UNC share with no host", section: "1", mtype: MetadataTypeMovie, file: `\\\` + secret},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := itemsByFilePath(tt.section, tt.mtype, tt.file)
			if !IsInputError(err) {
				t.Fatalf("err = %v, want *InputError", err)
			}
			if p != (Path{}) {
				t.Errorf("path = %q, want the zero Path", p.String())
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("error %q renders the caller's file", err)
			}
		})
	}
}

func TestSectionLocations(t *testing.T) {
	t.Run("recorded sections", func(t *testing.T) {
		sections, err := newTestClient(t, recordedServer(t, "sections.json")).Sections(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		got := map[string][]Location{}
		for _, s := range sections {
			got[s.Key] = s.Locations
		}
		if l := got["1"]; len(l) != 2 || l[0] != (Location{ID: 40, Path: "/media/animemovies"}) || l[1] != (Location{ID: 23, Path: "/media/movies"}) {
			t.Errorf("section 1 locations = %+v, want both folders in the listed order", l)
		}
		if l := got["2"]; len(l) != 1 || l[0] != (Location{ID: 24, Path: "/media/tv"}) {
			t.Errorf("section 2 locations = %+v, want /media/tv", l)
		}
	})
	for _, tt := range []struct{ name, row string }{
		{name: "no Location element", row: `{"key":"1"}`},
		{name: "a null Location", row: `{"key":"1","Location":null}`},
		{name: "an empty Location", row: `{"key":"1","Location":[]}`},
	} {
		t.Run(tt.name+" is empty and non-nil", func(t *testing.T) {
			body := `{"MediaContainer":{"Directory":[` + tt.row + `]}}`
			sections, err := newTestClient(t, keylessAnswerServer(body)(t)).Sections(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if len(sections) != 1 || sections[0].Locations == nil || len(sections[0].Locations) != 0 || sections[0].Key != "1" {
				t.Errorf("sections = %+v, want key 1 with an empty, non-nil Locations", sections)
			}
		})
	}
	t.Run("a quoted id decodes", func(t *testing.T) {
		var s Section
		if err := json.Unmarshal([]byte(`{"Location":[{"id":"7","path":"/m"}]}`), &s); err != nil {
			t.Fatal(err)
		}
		if len(s.Locations) != 1 || s.Locations[0] != (Location{ID: 7, Path: "/m"}) {
			t.Errorf("locations = %+v, want id 7 at /m", s.Locations)
		}
	})
	t.Run("a refused field decodes as the package's other fields do", func(t *testing.T) {
		_, err := newTestClient(t, keylessAnswerServer(`{"MediaContainer":{"Directory":[{"key":"1","Location":[{"id":"x1","path":"/m"}]}]}}`)(t)).Sections(t.Context())
		if err == nil || strings.Contains(err.Error(), "x1") {
			t.Errorf("err = %v, want a decode error that does not render the value", err)
		}
	})
	t.Run("a wrong-typed field keeps its path in the decode error", func(t *testing.T) {
		_, err := newTestClient(t, keylessAnswerServer(`{"MediaContainer":{"Directory":[{"key":"1","title":5}]}}`)(t)).Sections(t.Context())
		if err == nil || !strings.Contains(err.Error(), "MediaContainer.Directory.{index}.title") {
			t.Errorf("err = %v, want a decode error naming the field's path", err)
		}
	})
}

// probeMovie is the file testdata/file-search-paged-hit.json's one row holds.
const probeMovie = "/data/plexmedia/movies/Probe Movie (2020)/Probe Movie (2020).mkv"

// fileSearchServer answers every request with body, as Plex writes a 200,
// and returns the request URIs it was sent.
func fileSearchServer(t *testing.T, body string) (*httptest.Server, func() []string) {
	t.Helper()
	var (
		mu   sync.Mutex
		sent []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sent = append(sent, r.URL.RequestURI())
		mu.Unlock()
		w.Header().Set(plexProtocolHeader, "1.0")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(sent)
	}
}

func testdataBody(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// searchRow is a movie row whose one media's parts name files, in order.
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

func TestItemsByFile(t *testing.T) {
	t.Run("the recorded hit asks one page and answers its item", func(t *testing.T) {
		srv, sent := fileSearchServer(t, testdataBody(t, "file-search-paged-hit.json"))
		items, err := newTestClient(t, srv).ItemsByFile(t.Context(), "1", MetadataTypeMovie, probeMovie)
		if err != nil {
			t.Fatal(err)
		}
		if got := itemKeys(items); len(got) != 1 || got[0] != "1" {
			t.Errorf("keys = %v, want [1]", got)
		}
		want, _ := itemsByFilePath("1", MetadataTypeMovie, probeMovie)
		if got := sent(); len(got) != 1 || got[0] != want.String() {
			t.Errorf("sent %q, want exactly %q", got, want.String())
		}
	})
	// Plex answered the lowercased path with this same row, unpaged
	// (testdata/README.md, file-search-section-lowercase).
	t.Run("a case-only hit is no match", func(t *testing.T) {
		srv, _ := fileSearchServer(t, testdataBody(t, "file-search-paged-hit.json"))
		items, err := newTestClient(t, srv).ItemsByFile(t.Context(), "1", MetadataTypeMovie, strings.ToLower(probeMovie))
		if err != nil {
			t.Fatal(err)
		}
		if items == nil || len(items) != 0 {
			t.Errorf("items = %#v, want an empty, non-nil slice", items)
		}
	})
	t.Run("a counted zero is an empty, non-nil answer", func(t *testing.T) {
		srv, _ := fileSearchServer(t, `{"MediaContainer":{"size":0,"totalSize":0,"offset":0}}`)
		items, err := newTestClient(t, srv).ItemsByFile(t.Context(), "1", MetadataTypeMovie, probeMovie)
		if err != nil {
			t.Fatal(err)
		}
		if items == nil || len(items) != 0 {
			t.Errorf("items = %#v, want an empty, non-nil slice", items)
		}
	})
	t.Run("keeps every exact holder and drops substring hits", func(t *testing.T) {
		const file = "/tv/Show/S01E01-E02.mkv"
		body := searchAnswer(4, 4,
			searchRow("11", file),
			searchRow("12", "/tv/Show/S01E01-E02.mkv.bak"),
			searchRow("13", file),
			searchRow("14", "/TV/Show/S01E01-E02.mkv"))
		srv, _ := fileSearchServer(t, body)
		items, err := newTestClient(t, srv).ItemsByFile(t.Context(), "2", MetadataTypeEpisode, file)
		if err != nil {
			t.Fatal(err)
		}
		if got := itemKeys(items); len(got) != 2 || got[0] != "11" || got[1] != "13" {
			t.Errorf("keys = %v, want [11 13] in the answer's order", got)
		}
	})
	t.Run("a multipart item matches on its second part", func(t *testing.T) {
		const file = "/m/Film (2001)/Film - pt2.mkv"
		srv, _ := fileSearchServer(t, searchAnswer(1, 1, searchRow("21", "/m/Film (2001)/Film - pt1.mkv", file)))
		items, err := newTestClient(t, srv).ItemsByFile(t.Context(), "1", MetadataTypeMovie, file)
		if err != nil {
			t.Fatal(err)
		}
		if got := itemKeys(items); len(got) != 1 || got[0] != "21" {
			t.Errorf("keys = %v, want [21]", got)
		}
		if len(items[0].Media) != 1 || len(items[0].Media[0].Part) != 2 {
			t.Errorf("item = %+v, want both parts kept", items[0])
		}
	})
	t.Run("a refused input sends nothing", func(t *testing.T) {
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
		t.Cleanup(srv.Close)
		c := newTestClient(t, srv)
		for _, call := range []struct {
			section RatingKey
			file    string
			mtype   int
		}{
			{section: "x", mtype: MetadataTypeMovie, file: probeMovie},
			{section: "1", mtype: 2, file: probeMovie},
			{section: "1", mtype: MetadataTypeMovie, file: "movies/a.mkv"},
		} {
			if _, err := c.ItemsByFile(t.Context(), call.section, call.mtype, call.file); !IsInputError(err) {
				t.Errorf("ItemsByFile(%q, %d, %q) err = %v, want *InputError", call.section, call.mtype, call.file, err)
			}
		}
		if n := requests.Load(); n != 0 {
			t.Errorf("%d requests sent, want none", n)
		}
	})
	t.Run("a section the server does not hold is an unknown answer", func(t *testing.T) {
		_, err := newTestClient(t, answerServer(t, "answer-file-search-section-missing")).ItemsByFile(t.Context(), "99", MetadataTypeMovie, probeMovie)
		ua, ok := errors.AsType[*UnknownAnswerError](err)
		if !ok || ua.Code != http.StatusNotFound || !ua.IsTransient() {
			t.Errorf("err = %v, want a transient *UnknownAnswerError with code 404", err)
		}
	})
}

func TestItemsByFileRefusesAnswer(t *testing.T) {
	const file = "/m/" + "s3cr3t-file.mkv"
	hit := searchRow("1", file)
	tests := []struct {
		name, body, want string
	}{
		{name: "no envelope", body: `{}`, want: "no MediaContainer envelope"},
		{name: "the recorded unpaged miss", body: testdataBody(t, "file-search-unpaged-miss.json"), want: "no totalSize"},
		{name: "the recorded unpaged hit", body: testdataBody(t, "file-search-unpaged-hit.json"), want: "no totalSize"},
		{name: "no size", body: `{"MediaContainer":{"totalSize":1,"Metadata":[` + hit + `]}}`, want: "size that is missing"},
		{name: "a size above the rows", body: searchAnswer(2, 1, hit), want: "size that is missing or differs"},
		{name: "a size below the rows", body: searchAnswer(0, 1, hit), want: "size that is missing or differs"},
		{name: "the recorded page past the end", body: testdataBody(t, "file-search-paged-past-end.json"), want: "more matches than the rows"},
		{name: "more matches than one page", body: searchAnswer(1, 2, hit), want: "more matches than the rows"},
		{name: "a totalSize below the rows", body: searchAnswer(2, 1, hit, hit), want: "fewer matches than the rows"},
		{name: "a negative totalSize", body: searchAnswer(0, -1), want: "fewer matches than the rows"},
		{name: "a row with no media", body: searchAnswer(2, 2, hit, `{"ratingKey":"2","type":"movie"}`), want: "no media part that names a file"},
		{name: "a row whose part names no file", body: searchAnswer(1, 1, `{"ratingKey":"2","Media":[{"Part":[{"id":1}]}]}`), want: "no media part that names a file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _ := fileSearchServer(t, tt.body)
			items, err := newTestClient(t, srv).ItemsByFile(t.Context(), "1", MetadataTypeMovie, file)
			ua, ok := errors.AsType[*UnknownAnswerError](err)
			if !ok || ua.Code != http.StatusOK || ua.IsTransient() {
				t.Fatalf("err = %v, want a permanent *UnknownAnswerError with code 200", err)
			}
			if items != nil {
				t.Errorf("items = %+v, want nil beside the error", items)
			}
			if msg := err.Error(); !strings.Contains(msg, tt.want) || strings.Contains(msg, "s3cr3t") || ua.Path != "/library/sections/1/all" {
				t.Errorf("err = %q (path %q), want it to say %q on the bare route without the file", msg, ua.Path, tt.want)
			}
		})
	}
}
