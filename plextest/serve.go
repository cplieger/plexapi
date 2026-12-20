package plextest

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cplieger/plexapi/v4"
)

// The captured bodies of Plex's own 404 and 401 (testdata/answers in
// plexapi: answer-route-missing.json, answer-held-key-no-token.json).
const (
	notFoundBody     = "<html><head><title>Not Found</title></head><body><h1>404 Not Found</h1></body></html>"
	unauthorizedBody = "<html><head><title>Unauthorized</title></head><body><h1>401 Unauthorized</h1></body></html>"
)

type routeKind int

const (
	unknownRoute routeKind = iota
	identityRoute
	sectionsRoute
	listingRoute
	metadataRoute
	refreshRoute
	sessionsRoute
	historyRoute
	scriptOnlyRoute
)

type route struct {
	// key is the section key, rating key or part id the path names.
	key string
	// template names a script-only route.
	template string
	kind     routeKind
	// part marks a key that is a part id.
	part bool
}

// The sort and filter fields the fake models.
const (
	addedAt   = "addedAt"
	updatedAt = "updatedAt"
	viewedAt  = "viewedAt"
)

var dataRoutes = map[string]routeKind{
	"GET /":                            identityRoute,
	"GET /library/sections":            sectionsRoute,
	"GET /status/sessions":             sessionsRoute,
	"GET /status/sessions/history/all": historyRoute,
}

var scriptOnly = map[string]bool{
	"GET /accounts":             true,
	"GET /media/providers":      true,
	"GET /statistics/resources": true,
	"GET /statistics/bandwidth": true,
	"GET /activities":           true,
	"GET /updater/status":       true,
	"GET /:/prefs":              true,
	"GET /identity":             true,
	"GET /library/all":          true,
}

// classify names the route a method and path take. The token check and
// dispatch share it, so a method plexapi never sends on a known path is an
// unknown route.
func classify(method, p string) route {
	if kind, ok := dataRoutes[method+" "+p]; ok {
		return route{kind: kind}
	}
	if scriptOnly[method+" "+p] {
		return route{kind: scriptOnlyRoute, template: method + " " + p}
	}
	if rest, ok := strings.CutPrefix(p, "/library/sections/"); ok {
		if key, ok := strings.CutSuffix(rest, "/all"); ok && method == http.MethodGet && single(key) {
			return route{kind: listingRoute, key: key}
		}
		return route{}
	}
	if id, ok := strings.CutPrefix(p, "/library/parts/"); ok {
		if method == http.MethodPut && single(id) {
			return route{kind: scriptOnlyRoute, key: id, part: true, template: "PUT /library/parts/<id>"}
		}
		return route{}
	}
	if rest, ok := strings.CutPrefix(p, "/library/metadata/"); ok {
		return classifyMetadata(method, rest)
	}
	return route{}
}

func single(segment string) bool {
	return segment != "" && !strings.Contains(segment, "/")
}

func classifyMetadata(method, rest string) route {
	key, sub, nested := strings.Cut(rest, "/")
	switch {
	case key == "" || strings.Contains(sub, "/"):
		return route{}
	case method == http.MethodGet && !nested:
		return route{kind: metadataRoute, key: key}
	case method == http.MethodPut && sub == "refresh":
		return route{kind: refreshRoute, key: key}
	case method == http.MethodGet && (sub == "children" || sub == "allLeaves"):
		return route{kind: scriptOnlyRoute, key: key, template: "GET /library/metadata/<k>/" + sub}
	}
	return route{}
}

// byKey reports whether the route names one object, whose absence Plex
// reports before the credential.
func (rt route) byKey() bool {
	return rt.key != "" && rt.kind != listingRoute
}

func own(code int, body string) Answer {
	return Answer{
		Status: code,
		Body:   body,
		Header: http.Header{"Content-Type": {"text/html"}, protocolHeader: {protocolVersion}},
	}
}

func status(code int) Answer {
	return Answer{Status: code, Header: http.Header{protocolHeader: {protocolVersion}}}
}

// refusal is Plex's answer to a bad token: a 404 for a key it does not
// hold or a route it does not serve, a 401 otherwise.
func (s *Server) refusal(rt route) Answer {
	if rt.kind == unknownRoute || rt.byKey() && !s.holds(rt) {
		return own(http.StatusNotFound, notFoundBody)
	}
	return own(http.StatusUnauthorized, unauthorizedBody)
}

// holds reports whether SetItems holds the object the route names.
// Sessions and scripts never make a key held.
func (s *Server) holds(rt route) bool {
	_, ok := s.item(rt)
	return ok
}

func (s *Server) item(rt route) (*plexapi.Item, bool) {
	for _, section := range slices.Sorted(maps.Keys(s.items)) {
		items := s.items[section]
		for i := range items {
			if !rt.part && items[i].RatingKey == rt.key || rt.part && holdsPart(&items[i], rt.key) {
				return &items[i], true
			}
		}
	}
	return nil, false
}

func holdsPart(it *plexapi.Item, id string) bool {
	return slices.ContainsFunc(it.Media, func(m plexapi.Media) bool {
		return slices.ContainsFunc(m.Part, func(p plexapi.Part) bool { return strconv.Itoa(int(p.ID)) == id })
	})
}

func (s *Server) unmodelled(what string) Answer {
	s.tb.Errorf("plextest: %s is not modelled; script it with Answer or Queue", what)
	return status(http.StatusInternalServerError)
}

// data answers an authenticated request no script answers.
func (s *Server) data(rt route, r *http.Request) Answer {
	switch rt.kind {
	case identityRoute:
		return s.encode(map[string]any{"MediaContainer": project(s.identity)})
	case sectionsRoute:
		rows := make([]any, len(s.sections))
		for i, sec := range s.sections {
			rows[i] = project(sec)
		}
		return s.encode(container(rows, "Directory", nil))
	case listingRoute:
		return s.listing(rt.key, r)
	case metadataRoute:
		it, ok := s.item(rt)
		if !ok {
			return own(http.StatusNotFound, notFoundBody)
		}
		return s.encode(container([]any{catalogRow(it, true, true)}, "Metadata", nil))
	case refreshRoute:
		if !s.holds(rt) {
			return own(http.StatusNotFound, notFoundBody)
		}
		return status(http.StatusOK)
	case sessionsRoute:
		rows := make([]any, len(s.sessions))
		for i := range s.sessions {
			rows[i] = sessionRow(&s.sessions[i])
		}
		return s.encode(container(rows, "Metadata", nil))
	case historyRoute:
		return s.historyPage(r)
	case scriptOnlyRoute:
		return s.unmodelled(rt.template)
	}
	return own(http.StatusNotFound, notFoundBody)
}

// window is the page a request asks for. The query form wins over the
// header form when both are present.
type window struct {
	start, size  int
	asked, sized bool
}

func readWindow(r *http.Request, q query) window {
	var w window
	read := func(name string) (int, bool) {
		v, ok := q.values[name]
		if !ok {
			v, ok = r.Header.Get(name), r.Header.Get(name) != ""
		}
		n, err := strconv.Atoi(v)
		return n, ok && err == nil && n >= 0
	}
	if n, ok := read("X-Plex-Container-Start"); ok {
		w.asked, w.start = true, n
	}
	if n, ok := read("X-Plex-Container-Size"); ok {
		w.asked, w.size, w.sized = true, n, true
	}
	return w
}

// page cuts rows to the window and the page cap and returns the envelope:
// with no window asked it carries only size, as Plex sends.
func (s *Server) page(rows []any, w window, key string) map[string]any {
	start := min(w.start, len(rows))
	end := len(rows)
	if w.sized {
		end = start + min(w.size, len(rows)-start)
	}
	if s.pageCap > 0 {
		end = min(end, start+s.pageCap)
	}
	var env map[string]any
	if w.asked {
		env = map[string]any{"totalSize": len(rows), "offset": w.start}
	}
	return container(rows[start:end], key, env)
}

func container(rows []any, key string, env map[string]any) map[string]any {
	mc := map[string]any{"size": len(rows)}
	maps.Copy(mc, env)
	if len(rows) > 0 {
		mc[key] = rows
	}
	return map[string]any{"MediaContainer": mc}
}

// query is a request's query split into raw & tokens: a filter keeps its
// literal ">=" spelling, as Plex reads it; every other value is decoded.
type query struct {
	values  map[string]string
	filters map[string]int64
}

var filterToken = regexp.MustCompile(`^([A-Za-z]+)>=(-?\d+)$`)

func parseQuery(raw string) query {
	q := query{values: map[string]string{}, filters: map[string]int64{}}
	for tok := range strings.SplitSeq(raw, "&") {
		if m := filterToken.FindStringSubmatch(tok); m != nil {
			n, err := strconv.ParseInt(m[2], 10, 64)
			if err == nil {
				q.filters[m[1]] = n
			}
			continue
		}
		name, value, _ := strings.Cut(tok, "=")
		name, err1 := url.QueryUnescape(name)
		value, err2 := url.QueryUnescape(value)
		if err1 == nil && err2 == nil && name != "" {
			q.values[name] = value
		}
	}
	return q
}

var typeWords = map[string]string{"1": "movie", "2": "show", "3": "season", "4": plexapi.TypeEpisode}

// modelled reports whether a listing of this section kind and type is one
// the fake models: a movie section with no type or type 1, a show section
// with no type or type 2, 3 or 4.
func modelled(kind, typ string) bool {
	switch kind {
	case plexapi.SectionTypeMovie:
		return typ == "" || typ == "1"
	case plexapi.SectionTypeShow:
		return typ == "" || typ == "2" || typ == "3" || typ == "4"
	}
	return false
}

// sortKey reads a one-key sort on one of the named fields; ok is false
// for any other sort.
func sortKey(v string, fields ...string) (field string, desc, ok bool) {
	field, dir, found := strings.Cut(v, ":")
	if !found || !slices.Contains(fields, field) || dir != "asc" && dir != "desc" {
		return "", false, false
	}
	return field, dir == "desc", true
}

func (s *Server) listing(key string, r *http.Request) Answer {
	i := slices.IndexFunc(s.sections, func(sec plexapi.Section) bool { return sec.Key == key })
	if i < 0 {
		return own(http.StatusNotFound, notFoundBody)
	}
	kind := s.sections[i].Type
	q := parseQuery(r.URL.RawQuery)
	if a, ok := s.checkListing(kind, q); !ok {
		return a
	}
	word := kind
	if typ := q.values["type"]; typ != "" {
		word = typeWords[typ]
	}
	items := s.selectItems(key, word, q)
	if v, ok := q.values["sort"]; ok {
		sortItems(items, v)
	}
	guids := q.values["includeGuids"] == "1"
	rows := make([]any, len(items))
	for i, it := range items {
		rows[i] = catalogRow(it, false, guids)
	}
	return s.encode(s.page(rows, readWindow(r, q), "Metadata"))
}

// checkListing answers a listing the fake does not serve from data: an
// unmodelled one fails the test, and a show section's file search with no
// type gets Plex's 500.
func (s *Server) checkListing(kind string, q query) (Answer, bool) {
	typ := q.values["type"]
	if !modelled(kind, typ) {
		return s.unmodelled(fmt.Sprintf("a listing of type %q in a %q section", typ, kind)), false
	}
	for name := range q.filters {
		if name != addedAt && name != updatedAt {
			return s.unmodelled("the listing filter " + name + ">="), false
		}
	}
	if v, ok := q.values["sort"]; ok {
		if _, _, ok := sortKey(v, addedAt, updatedAt); !ok {
			return s.unmodelled("the listing sort " + strconv.Quote(v)), false
		}
	}
	if _, search := q.values["file"]; search && typ == "" && kind == plexapi.SectionTypeShow {
		return status(http.StatusInternalServerError), false
	}
	return Answer{}, true
}

// sortItems orders by a modelled one-key sort, ties in fixture order.
func sortItems(items []*plexapi.Item, v string) {
	field, desc, _ := sortKey(v, addedAt, updatedAt)
	slices.SortStableFunc(items, func(a, b *plexapi.Item) int {
		x, y := a.AddedAt, b.AddedAt
		if field == updatedAt {
			x, y = a.UpdatedAt, b.UpdatedAt
		}
		if desc {
			x, y = y, x
		}
		return cmp.Compare(x, y)
	})
}

// selectItems lists the section's items of one type that pass the query's
// file search and filters, in fixture order.
func (s *Server) selectItems(key, word string, q query) []*plexapi.Item {
	file, search := q.values["file"]
	var out []*plexapi.Item
	items := s.items[key]
	for i := range items {
		it := &items[i]
		if it.Type != word || search && !holdsFile(it, file) {
			continue
		}
		if n, ok := q.filters[addedAt]; ok && it.AddedAt < n {
			continue
		}
		if n, ok := q.filters[updatedAt]; ok && (it.UpdatedAt <= 0 || it.UpdatedAt < n) {
			continue
		}
		out = append(out, it)
	}
	return out
}

func holdsFile(it *plexapi.Item, file string) bool {
	f := strings.ToLower(file)
	for _, m := range it.Media {
		for _, p := range m.Part {
			if strings.Contains(strings.ToLower(p.File), f) {
				return true
			}
		}
	}
	return false
}

func (s *Server) historyPage(r *http.Request) Answer {
	q := parseQuery(r.URL.RawQuery)
	for name := range q.filters {
		if name != viewedAt {
			return s.unmodelled("the history filter " + name + ">=")
		}
	}
	desc, sorted := false, false
	if v, ok := q.values["sort"]; ok {
		if _, desc, sorted = sortKey(v, viewedAt); !sorted {
			return s.unmodelled("the history sort " + strconv.Quote(v))
		}
	}
	var rows []plexapi.HistoryEntry
	for _, h := range s.history {
		if n, ok := q.filters["viewedAt"]; ok && h.ViewedAt < n {
			continue
		}
		rows = append(rows, h)
	}
	if sorted {
		slices.SortStableFunc(rows, func(a, b plexapi.HistoryEntry) int {
			if desc {
				return cmp.Compare(b.ViewedAt, a.ViewedAt)
			}
			return cmp.Compare(a.ViewedAt, b.ViewedAt)
		})
	}
	out := make([]any, len(rows))
	for i, h := range rows {
		out[i] = historyRow(h)
	}
	return s.encode(s.page(out, readWindow(r, q), "Metadata"))
}
