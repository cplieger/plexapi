package plextest

import (
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cplieger/plexapi/v4"
)

// Token is the one token the fake accepts: an owner token, so every route
// reads.
const Token = "plextest-token"

const (
	protocolHeader  = "X-Plex-Protocol"
	protocolVersion = "1.0"
)

var errClosed = errors.New("plextest: server closed")

// Answer is a scripted answer. net/http frames it as any handler's answer
// (http.ResponseWriter): it may add Date, Content-Length and a sniffed
// Content-Type, and sends no body where HTTP allows none.
type Answer struct {
	// Header is copied with each name canonicalised, names that differ only
	// in case merging in sorted order. Blank X-Plex-Protocol values are
	// dropped, and X-Plex-Protocol: 1.0 is set when none is left.
	Header http.Header
	Body   string
	// Status 0 is 200.
	Status int
	// Unmarked sends no X-Plex-Protocol, even if Header sets it: an answer
	// a proxy or another site writes in Plex's place.
	Unmarked bool
}

// Server is a fake Plex Media Server, built by New. Its methods are safe
// for concurrent use.
type Server struct {
	tb  testing.TB
	mem *httptest.Server

	// done is set once by New and closed at cleanup; mu guards the rest.
	done     chan struct{}
	tr       *http.Transport
	sock     *httptest.Server
	items    map[string][]plexapi.Item
	answers  map[string]Answer
	queues   map[string]*queue
	hangs    map[string]*hang
	log      []string
	sections []plexapi.Section
	sessions []plexapi.Item
	history  []plexapi.HistoryEntry
	accounts []plexapi.Account
	identity plexapi.ServerIdentity
	pageCap  int
	mu       sync.Mutex
	shut     bool
}

type queue struct {
	answers []Answer
	next    int
}

type hang struct {
	ch   chan struct{}
	once sync.Once
}

// New builds the fake and registers its cleanup. It opens no socket: URL
// starts a loopback listener on its first call, and Transport serves the
// fake in process. A test in a testing/synctest bubble calls New inside
// the bubble with the bubble's t.
func New(tb testing.TB) *Server {
	tb.Helper()
	s := &Server{
		tb:       tb,
		done:     make(chan struct{}),
		identity: plexapi.ServerIdentity{MachineIdentifier: "plextest"},
		accounts: []plexapi.Account{{ID: 1, Name: "Administrator"}},
		items:    map[string][]plexapi.Item{},
		answers:  map[string]Answer{},
		queues:   map[string]*queue{},
		hangs:    map[string]*hang{},
	}
	// The in-memory server registers its Close first, so the fake's cleanup,
	// which releases every hang, runs before that Close waits for handlers.
	s.mem = httptest.NewTestServer(tb, http.HandlerFunc(s.serve))
	tb.Cleanup(s.close)
	return s
}

func (s *Server) close() {
	s.mu.Lock()
	s.shut = true
	close(s.done)
	tr, sock := s.tr, s.sock
	s.mu.Unlock()
	if tr != nil {
		tr.CloseIdleConnections()
	}
	if sock != nil {
		sock.Close()
	}
}

// URL returns the base URL of a loopback listener, started on the first
// call. After cleanup it starts nothing and returns the URL it opened, or
// "" if none.
func (s *Server) URL() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sock == nil && !s.shut {
		s.sock = httptest.NewServer(http.HandlerFunc(s.serve))
	}
	if s.sock == nil {
		return ""
	}
	return s.sock.URL
}

// Transport returns a transport that serves the fake in process, with no
// socket. After cleanup every request through it fails at once.
func (s *Server) Transport() http.RoundTripper {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tr != nil {
		return s.tr
	}
	if s.shut {
		return closedTransport{}
	}
	base, ok := s.mem.Client().Transport.(*http.Transport)
	if !ok {
		panic("plextest: httptest's in-memory client has no *http.Transport")
	}
	tr := base.Clone()
	tr.DialContext = s.gate(tr.DialContext)
	tr.DialTLSContext = s.gate(tr.DialTLSContext)
	s.tr = tr
	return tr
}

type dialFunc = func(ctx context.Context, network, addr string) (net.Conn, error)

// gate makes each in-memory dial under the fake's lock. The in-memory
// listener queues a connection even once its server is gone, so a dial
// after cleanup would wait for an answer forever.
func (s *Server) gate(dial dialFunc) dialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.shut {
			return nil, errClosed
		}
		return dial(ctx, network, addr)
	}
}

type closedTransport struct{}

func (closedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		_ = r.Body.Close()
	}
	return nil, errClosed
}

// Answer answers every request matching key with a. A second Answer on one
// key replaces the first.
//
// A key is "METHOD target". The target is exact unless its query is
// exactly "*": "GET /library/sections" matches only a queryless request,
// and "GET /library/sections?*" matches that path with any query or none.
// An exact key wins over the route key, and in each an Answer wins over a
// Queue.
func (s *Server) Answer(key string, a Answer) {
	s.tb.Helper()
	if !s.validKey(key) {
		return
	}
	a = prepare(a)
	s.mu.Lock()
	s.answers[key] = a
	s.mu.Unlock()
}

// Queue appends answers to key's queue. Each answers one request, in
// order; an exhausted queue answers every later match with a marked 500.
func (s *Server) Queue(key string, answers ...Answer) {
	s.tb.Helper()
	if !s.validKey(key) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.queues[key]
	if q == nil {
		q = &queue{}
		s.queues[key] = q
	}
	for _, a := range answers {
		q.answers = append(q.answers, prepare(a))
	}
}

// Hang holds every authenticated request matching key until release or
// cleanup. A second Hang on a key whose hang is active returns a release
// of the same hang. A request held at cleanup ends with a broken
// connection.
func (s *Server) Hang(key string) (release func()) {
	s.tb.Helper()
	if !s.validKey(key) {
		return func() {}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.hangs[key]
	if h == nil {
		h = &hang{ch: make(chan struct{})}
		s.hangs[key] = h
	}
	return func() {
		s.mu.Lock()
		if s.hangs[key] == h {
			delete(s.hangs, key)
		}
		s.mu.Unlock()
		h.once.Do(func() { close(h.ch) })
	}
}

// Requests returns every request line ("METHOD RequestURI") in the order
// requests arrived.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.log...)
}

func (s *Server) validKey(key string) bool {
	s.tb.Helper()
	method, target, ok := strings.Cut(key, " ")
	if !ok || method == "" || !strings.HasPrefix(target, "/") || strings.Contains(target, " ") {
		s.tb.Errorf("plextest: key %q is not \"METHOD /path\" with an optional query", key)
		return false
	}
	return true
}

func prepare(a Answer) Answer {
	h := http.Header{}
	for _, name := range slices.Sorted(maps.Keys(a.Header)) {
		key := http.CanonicalHeaderKey(name)
		h[key] = append(h[key], a.Header[name]...)
	}
	marker := slices.DeleteFunc(h[protocolHeader], func(v string) bool { return strings.TrimSpace(v) == "" })
	switch {
	case a.Unmarked:
		delete(h, protocolHeader)
	case len(marker) == 0:
		h[protocolHeader] = []string{protocolVersion}
	default:
		h[protocolHeader] = marker
	}
	a.Header = h
	return a
}

// serve runs each request through the log, the token check, a hang, then
// a scripted answer or the data. Claims follow the order requests take
// the lock after their hang, which can differ from the log's order. Every
// locked step unlocks on return, so a panic in one cannot wedge cleanup.
func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	line := r.Method + " " + r.URL.RequestURI()
	route := r.Method + " " + r.URL.EscapedPath() + "?*"
	rt := classify(r.Method, r.URL.Path)
	h, refusal, ok := s.admit(line, route, rt, r.Header.Get("X-Plex-Token") == Token)
	if !ok {
		write(w, refusal)
		return
	}
	if h != nil {
		select {
		case <-h.ch:
		case <-s.done:
		case <-r.Context().Done():
			return // the client is gone
		}
	}
	a, err := s.respond(line, route, rt, r)
	switch {
	case errors.Is(err, errClosed):
		panic(http.ErrAbortHandler)
	case err != nil:
		return // the client is gone
	}
	write(w, a)
}

// admit logs the request and returns its hang, or the refusal of a bad
// token.
func (s *Server) admit(line, route string, rt route, token bool) (*hang, Answer, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = append(s.log, line)
	if !token {
		return nil, s.refusal(rt), false
	}
	if h := s.hangs[line]; h != nil {
		return h, Answer{}, true
	}
	return s.hangs[route], Answer{}, true
}

// respond claims a script or builds the answer from the data. It rechecks
// shutdown and the request's context under the lock, so a request released
// as its client or the fake goes away consumes nothing.
func (s *Server) respond(line, route string, rt route, r *http.Request) (Answer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shut {
		return Answer{}, errClosed
	}
	if err := r.Context().Err(); err != nil {
		return Answer{}, err
	}
	if a, ok := s.claim(line, route); ok {
		return a, nil
	}
	return s.data(rt, r), nil
}

func (s *Server) claim(line, route string) (Answer, bool) {
	for _, k := range [2]string{line, route} {
		if a, ok := s.answers[k]; ok {
			return a, true
		}
		if q := s.queues[k]; q != nil {
			if q.next == len(q.answers) {
				return serverError(), true
			}
			q.next++
			return q.answers[q.next-1], true
		}
	}
	return Answer{}, false
}

func write(w http.ResponseWriter, a Answer) {
	for name, values := range a.Header {
		w.Header()[name] = append([]string(nil), values...)
	}
	code := a.Status
	if code == 0 {
		code = http.StatusOK
	}
	w.WriteHeader(code)
	// The answer is decided before the write, so its error changes nothing.
	_, _ = io.WriteString(w, a.Body)
}
