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
	"unicode/utf8"

	"github.com/cplieger/plexapi/v4"
)

// The captured bodies of Plex's own 404 and 401 (testdata/answers in
// plexapi: answer-route-missing.json, answer-held-key-no-token.json).
const (
	notFoundBody     = "<html><head><title>Not Found</title></head><body><h1>404 Not Found</h1></body></html>"
	badRequestBody   = "<html><head><title>Bad Request</title></head><body><h1>400 Bad Request</h1></body></html>"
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
	childrenRoute
	leavesRoute
	accountsRoute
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
	"GET /accounts":                    accountsRoute,
	"GET /status/sessions":             sessionsRoute,
	"GET /status/sessions/history/all": historyRoute,
}

var scriptOnly = map[string]bool{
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
	case method == http.MethodGet && sub == "children":
		return route{kind: childrenRoute, key: key}
	case method == http.MethodGet && sub == "allLeaves":
		return route{kind: leavesRoute, key: key}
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

func serverError() Answer {
	return Answer{Status: http.StatusInternalServerError, Header: http.Header{protocolHeader: {protocolVersion}}}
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
	return serverError()
}

var queryless = map[routeKind]string{
	identityRoute: "GET /",
	sectionsRoute: "GET /library/sections",
	metadataRoute: "GET /library/metadata/<k>",
	refreshRoute:  "PUT /library/metadata/<k>/refresh",
	accountsRoute: "GET /accounts",
	sessionsRoute: "GET /status/sessions",
}

func (s *Server) data(rt route, r *http.Request) Answer {
	if template, ok := queryless[rt.kind]; ok && r.URL.RawQuery != "" {
		return s.unmodelled("query term 1 of " + template)
	}
	switch rt.kind {
	case identityRoute:
		return s.encode(map[string]any{"MediaContainer": project(s.identity)})
	case sectionsRoute:
		return s.encode(container(rowsOf(s.sections, func(v *plexapi.Section) map[string]any { return project(*v) }), "Directory", nil))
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
		return own(http.StatusOK, "")
	case childrenRoute, leavesRoute:
		return s.below(rt, r)
	case accountsRoute:
		return s.encode(container(rowsOf(s.accounts, func(v *plexapi.Account) map[string]any { return project(*v) }), "Account", nil))
	case sessionsRoute:
		return s.encode(container(rowsOf(s.sessions, sessionRow), "Metadata", nil))
	case historyRoute:
		return s.historyPage(r)
	case scriptOnlyRoute:
		return s.unmodelled(rt.template)
	}
	return own(http.StatusNotFound, notFoundBody)
}

func rowsOf[T any](list []T, row func(*T) map[string]any) []any {
	rows := make([]any, len(list))
	for i := range list {
		rows[i] = row(&list[i])
	}
	return rows
}

type window struct {
	start, size  int
	asked, sized bool
}

const (
	startParam = "X-Plex-Container-Start"
	sizeParam  = "X-Plex-Container-Size"
)

// readWindow reads the page a request asks for, the query form winning
// over the header form. bad names a window parameter sent twice or holding
// no row count.
func readWindow(r *http.Request, q query) (w window, bad string) {
	for _, name := range [2]string{startParam, sizeParam} {
		v, ok := q.values[name]
		if !ok {
			vs := r.Header.Values(name)
			if len(vs) == 0 {
				continue
			}
			if len(vs) > 1 {
				return window{}, name
			}
			v = vs[0]
		}
		n, ok := rowCount(v)
		if !ok {
			return window{}, name
		}
		w.asked = true
		if name == startParam {
			w.start = n
		} else {
			w.size, w.sized = n, true
		}
	}
	return w, ""
}

// rowCount takes decimal digits only, where strconv.Atoi alone takes a sign.
func rowCount(v string) (int, bool) {
	if strings.Trim(v, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.Atoi(v)
	return n, err == nil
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

type query struct {
	values  map[string]string
	filters map[string]int64
	terms   []term
}

type term struct {
	name, value string
	bound       int64
	filter, bad bool
}

var (
	filterTerm = regexp.MustCompile(`^([A-Za-z]+)(?:>|%3[Ee])=(.*)$`)
	integer    = regexp.MustCompile(`^-?\d+$`)
)

func parseQuery(raw string) query {
	q := query{values: map[string]string{}, filters: map[string]int64{}}
	if raw == "" {
		return q
	}
	for tok := range strings.SplitSeq(raw, "&") {
		t := readTerm(tok)
		switch {
		case t.filter:
			_, seen := q.filters[t.name]
			t.bad = t.bad || seen
			q.filters[t.name] = t.bound
		case t.name != "":
			_, seen := q.values[t.name]
			t.bad = t.bad || seen
			q.values[t.name] = t.value
		}
		q.terms = append(q.terms, t)
	}
	return q
}

// readTerm reads a filter in the raw query, where Plex takes the ">" of its ">="
// plain or encoded. Its other comparisons, and the 400 it answers an encoded "=",
// are not modelled (testdata/README.md, "Filter signs").
func readTerm(tok string) term {
	if m := filterTerm.FindStringSubmatch(tok); m != nil {
		n, err := strconv.ParseInt(m[2], 10, 64)
		return term{name: m[1], bound: n, filter: true, bad: err != nil || !integer.MatchString(m[2])}
	}
	name, value, _ := strings.Cut(tok, "=")
	name, err1 := url.QueryUnescape(name)
	value, err2 := url.QueryUnescape(value)
	return term{name: name, value: value, bad: err1 != nil || err2 != nil}
}

type rules struct {
	params   map[string]func(string) bool
	template string
	filters  []string
}

func (rl rules) models(t term) bool {
	switch {
	case t.bad:
		return false
	case t.filter:
		return slices.Contains(rl.filters, t.name)
	}
	valid, known := rl.params[t.name]
	return known && valid(t.value)
}

func isRowCount(v string) bool {
	_, ok := rowCount(v)
	return ok
}

func sortOf(fields ...string) func(string) bool {
	return func(v string) bool {
		_, _, ok := sortKey(v, fields...)
		return ok
	}
}

// A key no section has (held false) takes any type plexapi names, since
// its answer is the 404.
func listingRules(kind string, held bool) rules {
	return rules{
		template: "GET /library/sections/<key>/all",
		params: map[string]func(string) bool{
			startParam:     isRowCount,
			sizeParam:      isRowCount,
			"type":         func(v string) bool { return typeWords[v] != "" && (!held || listable(kind, v)) },
			"sort":         sortOf(addedAt, updatedAt),
			"file":         func(v string) bool { return v != "" && utf8.ValidString(v) },
			"includeGuids": func(v string) bool { return v == "1" },
		},
		filters: []string{addedAt, updatedAt},
	}
}

var historyRules = rules{
	template: "GET /status/sessions/history/all",
	params:   map[string]func(string) bool{startParam: isRowCount, sizeParam: isRowCount, "sort": sortOf(viewedAt)},
	filters:  []string{viewedAt},
}

// check fails the test on the first query term rl does not model, then on
// a window header the fake does not model. A verdict names the term's
// position or the header, never a value.
func (s *Server) check(r *http.Request, q query, rl rules) (window, Answer, bool) {
	for i, t := range q.terms {
		if !rl.models(t) {
			return window{}, s.unmodelled(fmt.Sprintf("query term %d of %s", i+1, rl.template)), false
		}
	}
	// The walk has refused a query window value, so bad names a header.
	w, bad := readWindow(r, q)
	if bad != "" {
		return window{}, s.unmodelled(fmt.Sprintf("the %s header of %s", bad, rl.template)), false
	}
	return w, Answer{}, true
}

var typeWords = map[string]string{"1": "movie", "2": "show", "3": "season", "4": plexapi.TypeEpisode}

func listable(kind, typ string) bool {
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
	var kind string
	if i >= 0 {
		kind = s.sections[i].Type
	}
	q := parseQuery(r.URL.RawQuery)
	w, a, ok := s.checkListing(r, q, kind, i >= 0)
	if !ok {
		return a
	}
	word := kind
	if typ, typed := q.values["type"]; typed {
		word = typeWords[typ]
	}
	items := s.selectItems(key, word, q)
	if v, ok := q.values["sort"]; ok {
		sortItems(items, v)
	}
	_, guids := q.values["includeGuids"]
	start, end := s.span(len(items), w)
	rows := make([]any, 0, end-start)
	for _, it := range items[start:end] {
		rows = append(rows, catalogRow(it, false, guids))
	}
	return s.encode(page(rows, len(items), w))
}

// below answers /children and /allLeaves from the parents' keys the items carry.
func (s *Server) below(rt route, r *http.Request) Answer {
	template := "GET /library/metadata/<k>/children"
	if rt.kind == leavesRoute {
		template = "GET /library/metadata/<k>/allLeaves"
	}
	w, a, ok := s.check(r, parseQuery(r.URL.RawQuery), rules{
		template: template, params: map[string]func(string) bool{startParam: isRowCount, sizeParam: isRowCount},
	})
	if !ok {
		return a
	}
	of, ok := s.item(rt)
	if !ok {
		return own(http.StatusNotFound, notFoundBody)
	}
	var items []*plexapi.Item
	seasons := false
	switch {
	case rt.kind == leavesRoute:
		items = s.where(func(it *plexapi.Item) bool {
			return it.Type == plexapi.TypeEpisode && it.GrandparentRatingKey == rt.key
		})
	case of.Type == typeWords["3"]:
		items = s.where(func(it *plexapi.Item) bool { return it.Type == plexapi.TypeEpisode && it.ParentRatingKey == rt.key })
	case of.Type == typeWords["2"]:
		var whole bool
		if items, whole = s.seasons(rt.key); !whole {
			return s.unmodelled("a show with an episode whose season SetItems does not hold")
		}
		seasons = true
	default:
		return own(http.StatusBadRequest, badRequestBody)
	}
	start, end := s.span(len(items), w)
	rows := make([]any, 0, end-start)
	for _, it := range items[start:end] {
		rows = append(rows, catalogRow(it, false, false))
	}
	if seasons && len(items) > 1 && !w.asked && len(rows) == len(items) {
		// Measured: beside several seasons Plex lists and counts an entry for all episodes.
		all := map[string]any{"key": "/library/metadata/" + rt.key + "/allLeaves", "title": "All episodes"}
		return s.encode(container(rows, "Metadata", map[string]any{"size": len(rows) + 1, "Directory": []any{all}}))
	}
	return s.encode(page(rows, len(items), w))
}

// seasons reports whether they hold every episode of the show.
func (s *Server) seasons(show string) (seasons []*plexapi.Item, whole bool) {
	seasons = s.where(func(it *plexapi.Item) bool { return it.Type == typeWords["3"] && it.ParentRatingKey == show })
	stray := s.where(func(it *plexapi.Item) bool {
		return it.GrandparentRatingKey == show && !slices.ContainsFunc(seasons, func(season *plexapi.Item) bool {
			return season.RatingKey == it.ParentRatingKey
		})
	})
	return seasons, len(stray) == 0
}

func (s *Server) where(is func(*plexapi.Item) bool) []*plexapi.Item {
	var out []*plexapi.Item
	for _, section := range slices.Sorted(maps.Keys(s.items)) {
		for i := range s.items[section] {
			if it := &s.items[section][i]; is(it) {
				out = append(out, it)
			}
		}
	}
	return out
}

func (s *Server) checkListing(r *http.Request, q query, kind string, held bool) (window, Answer, bool) {
	w, a, ok := s.check(r, q, listingRules(kind, held))
	if !ok {
		return w, a, false
	}
	if !held {
		return w, own(http.StatusNotFound, notFoundBody), false
	}
	_, typed := q.values["type"]
	if !typed && !listable(kind, "") {
		return w, s.unmodelled(fmt.Sprintf("a listing of a %q section", kind)), false
	}
	// Measured: a show section answers a file search with no type with a 500
	// (testdata/README.md, "File search answers").
	if _, search := q.values["file"]; search && !typed && kind == plexapi.SectionTypeShow {
		return w, serverError(), false
	}
	return w, Answer{}, true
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

func (s *Server) historyPage(r *http.Request) Answer {
	q := parseQuery(r.URL.RawQuery)
	w, a, ok := s.check(r, q, historyRules)
	if !ok {
		return a
	}
	var rows []plexapi.HistoryEntry
	for _, h := range s.history {
		if n, ok := q.filters[viewedAt]; ok && h.ViewedAt < n {
			continue
		}
		rows = append(rows, h)
	}
	if v, ok := q.values["sort"]; ok {
		_, desc, _ := sortKey(v, viewedAt)
		slices.SortStableFunc(rows, func(a, b plexapi.HistoryEntry) int {
			if desc {
				return cmp.Compare(b.ViewedAt, a.ViewedAt)
			}
			return cmp.Compare(a.ViewedAt, b.ViewedAt)
		})
	}
	start, end := s.span(len(rows), w)
	out := make([]any, 0, end-start)
	for _, h := range rows[start:end] {
		out = append(out, historyRow(h))
	}
	return s.encode(page(out, len(rows), w))
}
