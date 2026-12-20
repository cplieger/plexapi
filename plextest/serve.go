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

// span is the part of n matches the window and the page cap send.
func (s *Server) span(n int, w window) (start, end int) {
	start = min(w.start, n)
	end = n
	if w.sized {
		end = start + min(w.size, n-start)
	}
	if s.pageCap > 0 {
		end = start + min(end-start, s.pageCap)
	}
	return start, end
}

// page is the envelope of a window's rows out of n matches: with no window
// asked it carries only size, as Plex sends.
func page(rows []any, n int, w window) map[string]any {
	var env map[string]any
	if w.asked {
		env = map[string]any{"totalSize": n, "offset": w.start}
	}
	return container(rows, "Metadata", env)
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
// bad is the position of the first term the fake cannot read as one
// parameter: undecodable or repeated.
type query struct {
	values  map[string]string
	filters map[string]int64
	names   []string
	bad     int
}

var (
	filterToken = regexp.MustCompile(`^([A-Za-z]+)>=(-?\d+)$`)
	// An encoded or doubled comparator, which Plex ignores.
	ignoredFilter = regexp.MustCompile(`^[A-Za-z]+(>|%3[Ee])+(=|%3[Dd])-?\d+$`)
)

// The parameters each data route reads; any other is a query term the fake
// does not model.
var (
	windowParams  = []string{"X-Plex-Container-Start", "X-Plex-Container-Size"}
	listingParams = slices.Concat(windowParams, []string{"type", "sort", "file", "includeGuids"})
	historyParams = slices.Concat(windowParams, []string{"sort"})
)

// unknown is the position (from 1) of the first term no known parameter
// or modelled filter reads, 0 if none.
func (q query) unknown(known []string) int {
	if q.bad > 0 {
		return q.bad
	}
	for i, name := range q.names {
		if name != "" && !slices.Contains(known, name) {
			return i + 1
		}
	}
	return 0
}

func parseQuery(raw string) query {
	q := query{values: map[string]string{}, filters: map[string]int64{}}
	if raw == "" {
		return q
	}
	for tok := range strings.SplitSeq(raw, "&") {
		pos := len(q.names) + 1
		if m := filterToken.FindStringSubmatch(tok); m != nil {
			n, err := strconv.ParseInt(m[2], 10, 64)
			if _, seen := q.filters[m[1]]; seen || err != nil {
				q.flag(pos)
			}
			q.filters[m[1]] = n
			q.names = append(q.names, "")
			continue
		}
		if ignoredFilter.MatchString(tok) {
			q.names = append(q.names, "")
			continue
		}
		name, value, _ := strings.Cut(tok, "=")
		name, err1 := url.QueryUnescape(name)
		value, err2 := url.QueryUnescape(value)
		if _, seen := q.values[name]; seen || err1 != nil || err2 != nil || name == "" {
			q.flag(pos)
		}
		q.values[name] = value
		q.names = append(q.names, name)
	}
	return q
}

func (q *query) flag(pos int) {
	if q.bad == 0 {
		q.bad = pos
	}
}

var typeWords = map[string]string{"1": "movie", "2": "show", "3": "season", "4": plexapi.TypeEpisode}

func modelled(kind, typ string) bool {
	switch kind {
	case plexapi.SectionTypeMovie:
		return typ == "" || typ == "1"
	case plexapi.SectionTypeShow:
		return typ == "" || typ == "2" || typ == "3" || typ == "4"
	}
	return false
}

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
	w := readWindow(r, q)
	start, end := s.span(len(items), w)
	rows := make([]any, 0, end-start)
	for _, it := range items[start:end] {
		rows = append(rows, catalogRow(it, false, guids))
	}
	return s.encode(page(rows, len(items), w))
}

// checkListing answers a listing the fake does not serve from data: an
// unmodelled one fails the test, and a show section's file search with no
// type gets Plex's 500. A verdict names the parameter, never its value.
func (s *Server) checkListing(kind string, q query) (Answer, bool) {
	if pos := q.unknown(listingParams); pos > 0 {
		return s.unmodelled(fmt.Sprintf("query term %d of GET /library/sections/<key>/all", pos)), false
	}
	typ, typed := q.values["type"]
	if typed && typ == "" || !modelled(kind, typ) {
		return s.unmodelled(fmt.Sprintf("a listing of that type in a %q section", kind)), false
	}
	for name := range q.filters {
		if name != addedAt && name != updatedAt {
			return s.unmodelled("a listing filter other than addedAt>= or updatedAt>="), false
		}
	}
	if v, ok := q.values["sort"]; ok {
		if _, _, ok := sortKey(v, addedAt, updatedAt); !ok {
			return s.unmodelled("a listing sort other than one addedAt or updatedAt key"), false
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

// checkHistory answers a history read the fake does not model, and reads
// its sort.
func (s *Server) checkHistory(q query) (desc, sorted bool, a Answer, ok bool) {
	if pos := q.unknown(historyParams); pos > 0 {
		return false, false, s.unmodelled(fmt.Sprintf("query term %d of GET /status/sessions/history/all", pos)), false
	}
	for name := range q.filters {
		if name != viewedAt {
			return false, false, s.unmodelled("a history filter other than viewedAt>="), false
		}
	}
	v, given := q.values["sort"]
	if !given {
		return false, false, Answer{}, true
	}
	if _, desc, sorted = sortKey(v, viewedAt); !sorted {
		return false, false, s.unmodelled("a history sort other than one viewedAt key"), false
	}
	return desc, true, Answer{}, true
}

func (s *Server) historyPage(r *http.Request) Answer {
	q := parseQuery(r.URL.RawQuery)
	desc, sorted, a, ok := s.checkHistory(q)
	if !ok {
		return a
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
	w := readWindow(r, q)
	start, end := s.span(len(rows), w)
	out := make([]any, 0, end-start)
	for _, h := range rows[start:end] {
		out = append(out, historyRow(h))
	}
	return s.encode(page(out, len(rows), w))
}
