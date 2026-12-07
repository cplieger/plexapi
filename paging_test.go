package plexapi

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// pageServer serves one page per request from the test's page function,
// recording each request's RawQuery.
type pageServer struct {
	mu      sync.Mutex
	queries []string
}

// pageReply is one served page; a nonzero status replaces the body, noTotal
// omits totalSize from the envelope, noOffset omits its offset, which
// otherwise echoes the start the request asked for, namedOffset replaces that
// echo with offset, historyKey keys each row the way the history route does,
// and noKeys serves rows that identify nothing.
type pageReply struct {
	keys        []int
	total       int64
	offset      int64
	status      int
	noTotal     bool
	noOffset    bool
	namedOffset bool
	historyKey  bool
	noKeys      bool
}

func (p *pageServer) recorded() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.queries...)
}

func newPageServer(t *testing.T, page func(Page) pageReply, opts ...Option) (*Client, *pageServer) {
	t.Helper()
	ps := &pageServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ps.mu.Lock()
		ps.queries = append(ps.queries, r.URL.RawQuery)
		ps.mu.Unlock()
		start, errStart := strconv.Atoi(r.URL.Query().Get("X-Plex-Container-Start"))
		size, errSize := strconv.Atoi(r.URL.Query().Get("X-Plex-Container-Size"))
		if errStart != nil || errSize != nil {
			http.Error(w, "missing paging parameters", http.StatusBadRequest)
			return
		}
		reply := page(Page{Start: start, Size: size})
		if reply.status != 0 {
			w.WriteHeader(reply.status)
			return
		}
		rows := make([]string, 0, len(reply.keys))
		for _, k := range reply.keys {
			switch {
			case reply.historyKey:
				rows = append(rows, fmt.Sprintf(`{"historyKey":"/status/sessions/history/%d","viewedAt":%d}`, k, 1700000000+k))
			case reply.noKeys:
				rows = append(rows, fmt.Sprintf(`{"viewedAt":%d}`, 1700000000+k))
			default:
				rows = append(rows, fmt.Sprintf(`{"ratingKey":"%d","viewedAt":%d}`, k, 1700000000+k))
			}
		}
		offset := fmt.Sprintf(`"offset":%d,`, start)
		switch {
		case reply.noOffset:
			offset = ""
		case reply.namedOffset:
			offset = fmt.Sprintf(`"offset":%d,`, reply.offset)
		}
		if reply.noTotal {
			fmt.Fprintf(w, `{"MediaContainer":{%s"size":%d,"Metadata":[%s]}}`, offset, len(reply.keys), strings.Join(rows, ","))
			return
		}
		fmt.Fprintf(w, `{"MediaContainer":{%s"totalSize":%d,"size":%d,"Metadata":[%s]}}`, offset, reply.total, len(reply.keys), strings.Join(rows, ","))
	}))
	t.Cleanup(srv.Close)
	return newTestClient(t, srv, append([]Option{WithMaxAttempts(1)}, opts...)...), ps
}

// window returns the keys page selects from a listing of n rows keyed 0..n-1.
func window(p Page, n int) []int {
	var keys []int
	for k := p.Start; k < p.Start+p.Size && k < n; k++ {
		keys = append(keys, k)
	}
	return keys
}

// listing serves pages of a fixed listing of n rows.
func listing(n int) func(Page) pageReply {
	return func(p Page) pageReply { return pageReply{keys: window(p, n), total: int64(n)} }
}

// collectItems drains a section walk into rating keys and errors.
func collectItems(seq func(func(Item, error) bool)) (keys []string, errs []error) {
	for it, err := range seq {
		if err != nil {
			errs = append(errs, err)
			continue
		}
		keys = append(keys, it.RatingKey)
	}
	return keys, errs
}

func TestWalkSectionItemsPagesInOrder(t *testing.T) {
	c, ps := newPageServer(t, listing(7))
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", MetadataTypeEpisode, Page{Size: 3}, nil))
	if len(errs) != 0 {
		t.Fatalf("WalkSectionItems errors = %v, want none", errs)
	}
	if got, want := strings.Join(keys, ","), "0,1,2,3,4,5,6"; got != want {
		t.Errorf("WalkSectionItems keys = %s, want %s", got, want)
	}
	wantQueries := []string{
		"X-Plex-Container-Size=3&X-Plex-Container-Start=0&includeGuids=1&type=4",
		"X-Plex-Container-Size=3&X-Plex-Container-Start=3&includeGuids=1&type=4",
		"X-Plex-Container-Size=3&X-Plex-Container-Start=6&includeGuids=1&type=4",
	}
	if got := ps.recorded(); strings.Join(got, "|") != strings.Join(wantQueries, "|") {
		t.Errorf("RawQuery per page = %q, want %q", got, wantQueries)
	}
}

func TestWalkMovieSectionType(t *testing.T) {
	c, ps := newPageServer(t, listing(2))
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "1", MetadataTypeMovie, Page{Size: 5}, nil))
	if len(errs) != 0 {
		t.Fatalf("WalkSectionItems errors = %v, want none", errs)
	}
	if got, want := strings.Join(keys, ","), "0,1"; got != want {
		t.Errorf("WalkSectionItems keys = %s, want %s", got, want)
	}
	if got, want := ps.recorded(), []string{"X-Plex-Container-Size=5&X-Plex-Container-Start=0&includeGuids=1&type=1"}; !slices.Equal(got, want) {
		t.Errorf("RawQuery per page = %q, want %q", got, want)
	}
}

// TestWalkSectionItemsOversizedFirstPageComplete pins that a first page
// holding more rows than asked, and at least its totalSize, ends the walk
// cleanly after one request.
func TestWalkSectionItemsOversizedFirstPageComplete(t *testing.T) {
	c, ps := newPageServer(t, func(Page) pageReply { return pageReply{keys: window(Page{Size: 7}, 7), total: 7} })
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
	if len(errs) != 0 || len(keys) != 7 {
		t.Errorf("WalkSectionItems over an oversized first page = %d keys, errors %v, want 7 keys and none", len(keys), errs)
	}
	if n := len(ps.recorded()); n != 1 {
		t.Errorf("requests = %d, want 1 (the walk ends after an oversized first page)", n)
	}
}

// TestWalkSectionItemsOversizedFirstPageFromStartComplete pins that an
// oversized first page is judged by the offset it reaches, not its length:
// from Start 3 of 7 rows, a page holding all four remaining rows completes
// the walk.
func TestWalkSectionItemsOversizedFirstPageFromStartComplete(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		return pageReply{keys: window(Page{Start: p.Start, Size: 100}, 7), total: 7}
	})
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Start: 3, Size: 2}, nil))
	if len(errs) != 0 {
		t.Errorf("WalkSectionItems(Start 3, Size 2) over a 4-row first page of 7 errors = %v, want none", errs)
	}
	if got, want := strings.Join(keys, ","), "3,4,5,6"; got != want {
		t.Errorf("WalkSectionItems(Start 3, Size 2) keys = %s, want %s", got, want)
	}
	if n := len(ps.recorded()); n != 1 {
		t.Errorf("requests = %d, want 1", n)
	}
}

// TestWalkSectionItemsOversizedFirstPageShortOfTotal pins the one ignored-
// paging shape the walk can detect: a first page holding more rows than
// asked. When that page still ends short of its totalSize, the walk ends
// with an error rather than re-reading rows from another offset.
func TestWalkSectionItemsOversizedFirstPageShortOfTotal(t *testing.T) {
	c, ps := newPageServer(t, func(Page) pageReply { return pageReply{keys: window(Page{Size: 5}, 5), total: 10} })
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
	if len(keys) != 5 || len(errs) != 1 {
		t.Errorf("WalkSectionItems = %d keys, errors %v, want 5 keys and one error", len(keys), errs)
	}
	if n := len(ps.recorded()); n != 1 {
		t.Errorf("requests = %d, want 1", n)
	}
}

// TestWalkSectionItemsOversizedPagePastTotalFromStart pins that a first page
// from a nonzero Start ending past its totalSize proves the server ignored
// the offset, so the walk yields one error and none of its rows.
func TestWalkSectionItemsOversizedPagePastTotalFromStart(t *testing.T) {
	tests := []struct {
		name  string
		page  Page
		reply pageReply
	}{
		{name: "full_listing", page: Page{Start: 3, Size: 2}, reply: pageReply{keys: window(Page{Size: 7}, 7), total: 7}},
		{name: "total_below_start", page: Page{Start: 5, Size: 2}, reply: pageReply{keys: window(Page{Size: 3}, 3), total: 3}},
		{name: "min_total", page: Page{Start: 1, Size: 1}, reply: pageReply{keys: window(Page{Size: 2}, 2), total: math.MinInt64}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, ps := newPageServer(t, func(Page) pageReply { return tt.reply })
			keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, tt.page, nil))
			if len(keys) != 0 || len(errs) != 1 {
				t.Errorf("WalkSectionItems(%+v) over %d rows of total %d = keys %v, errors %v, want no keys and one error", tt.page, len(tt.reply.keys), tt.reply.total, keys, errs)
			}
			if n := len(ps.recorded()); n != 1 {
				t.Errorf("requests = %d, want 1", n)
			}
		})
	}
}

// TestWalkSectionItemsLaterPageIgnoringOffset pins that the offset check
// covers a later page too, not only a walk's first: a second page carrying
// the full listing yields one error and none of its rows, after the first
// page's rows.
func TestWalkSectionItemsLaterPageIgnoringOffset(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		if p.Start == 0 {
			return pageReply{keys: window(p, 7), total: 7}
		}
		return pageReply{keys: window(Page{Size: 7}, 7), total: 7}
	})
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 2}, nil))
	if got := strings.Join(keys, ","); got != "0,1" || len(errs) != 1 {
		t.Errorf("WalkSectionItems(Size 2) with a full second page = keys %s, errors %v, want keys 0,1 and one error", got, errs)
	}
	if n := len(ps.recorded()); n != 2 {
		t.Errorf("requests = %d, want 2", n)
	}
}

// TestWalkSectionItemsLaterPageIgnoringPageSize pins that a page after the
// first holding more rows than asked ends the walk: its rows place nothing,
// and stepping past them would skip the rows the server never sent. The rows
// it did send are yielded before the stop, as every page's are.
func TestWalkSectionItemsLaterPageIgnoringPageSize(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		if p.Start == 0 {
			return pageReply{keys: window(p, 10), total: 10}
		}
		return pageReply{keys: window(Page{Size: 6}, 6), total: 10}
	})
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 2}, nil))
	if len(errs) != 1 {
		t.Fatalf("WalkSectionItems errors = %v, want exactly one", errs)
	}
	if got, want := errs[0].Error(), "plexapi: server ignored the page size and sent 6 rows for 2"; got != want {
		t.Errorf("error = %q, want %q", got, want)
	}
	if IsIncompleteRead(errs[0]) {
		t.Errorf("error = %v, want a plain wire fault rather than an incomplete read", errs[0])
	}
	if got, want := strings.Join(keys, ","), "0,1,0,1,2,3,4,5"; got != want {
		t.Errorf("keys = %s, want %s", got, want)
	}
	if n := len(ps.recorded()); n != 2 {
		t.Errorf("requests = %d, want 2", n)
	}
}

// TestWalkSectionItemsStartAtOrPastTheTotal pins the rule against the window
// the walk asked for: a walk starting at or past the advertised count has no
// row to read and is complete, while one below it that gets no row is not.
func TestWalkSectionItemsStartAtOrPastTheTotal(t *testing.T) {
	t.Run("start at the total reads complete", func(t *testing.T) {
		c, _ := newPageServer(t, listing(5))
		keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Start: 5, Size: 10}, nil))
		if len(keys) != 0 || len(errs) != 0 {
			t.Errorf("WalkSectionItems(Start 5) of 5 rows = keys %v, errors %v, want no key and no error", keys, errs)
		}
	})
	t.Run("no row below the total is incomplete", func(t *testing.T) {
		c, _ := newPageServer(t, func(Page) pageReply { return pageReply{total: 5} })
		keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Start: 2, Size: 10}, nil))
		if len(keys) != 0 || len(errs) != 1 {
			t.Fatalf("WalkSectionItems(Start 2) of 5 rows = keys %v, errors %v, want no key and one error", keys, errs)
		}
		iw, ok := errors.AsType[*IncompleteReadError](errs[0])
		if !ok {
			t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
		}
		if iw.Stop != StopBelowTotal || iw.Total != 5 || iw.Read != 0 {
			t.Errorf("Stop, Total, Read = %v, %d, %d, want %v, 5 and 0", iw.Stop, iw.Total, iw.Read, StopBelowTotal)
		}
	})
}

// TestWalkSectionItemsRowsPastTheTotalIsAWireFault pins the verdict the
// section listing walk gives one answer: a totalSize below the rows it
// delivered, a negative one included, is the server contradicting itself, so
// no row of it is yielded. The history route weighs no count, so it refuses
// none of these and reads on, its own rowless verdict pinned separately.
func TestWalkSectionItemsRowsPastTheTotalIsAWireFault(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rows  int
		total int64
	}{
		{name: "more rows than the count", rows: 8, total: 7},
		{name: "rows under a count of one", rows: 3, total: 1},
		{name: "no row under a negative count", rows: 0, total: -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, ps := newPageServer(t, func(Page) pageReply {
				return pageReply{keys: window(Page{Size: tc.rows}, tc.rows), total: tc.total}
			})
			keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
			if len(keys) != 0 || len(errs) != 1 {
				t.Fatalf("WalkSectionItems over %d rows of total %d = %d keys, errors %v, want no key and one error", tc.rows, tc.total, len(keys), errs)
			}
			if IsIncompleteRead(errs[0]) {
				t.Errorf("error = %v, want a plain wire fault rather than an incomplete read", errs[0])
			}
			if !strings.Contains(errs[0].Error(), "totalSize wrong") {
				t.Errorf("error = %v, want it to name the wrong totalSize", errs[0])
			}
			if n := len(ps.recorded()); n != 1 {
				t.Errorf("requests = %d, want 1", n)
			}
		})
	}
}

// TestWalkSectionItemsShortPagesAdvanceByRowsRead pins that the next offset
// follows the rows actually returned, so a server that caps its page size
// below the request loses no rows.
func TestWalkSectionItemsShortPagesAdvanceByRowsRead(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		return pageReply{keys: window(Page{Start: p.Start, Size: 2}, 5), total: 5}
	})
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
	if len(errs) != 0 {
		t.Fatalf("WalkSectionItems errors = %v, want none", errs)
	}
	if got, want := strings.Join(keys, ","), "0,1,2,3,4"; got != want {
		t.Errorf("WalkSectionItems keys = %s, want %s", got, want)
	}
	if n := len(ps.recorded()); n != 3 {
		t.Errorf("requests = %d, want 3", n)
	}
}

// requestsBeforeEachWait returns a wait that records how many requests ps
// had received at each call.
func requestsBeforeEachWait(ps *pageServer, seen *[]int) func(context.Context) error {
	return func(context.Context) error {
		*seen = append(*seen, len(ps.recorded()))
		return nil
	}
}

// Short pages put request boundaries between multiples of page.Size, so
// only a wait at the real request boundary paces each one.
func TestWalkSectionItemsWaitsBeforeEveryRequest(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		return pageReply{keys: window(Page{Start: p.Start, Size: 2}, 5), total: 5}
	})
	var seen []int
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, requestsBeforeEachWait(ps, &seen)))
	if len(errs) != 0 || len(keys) != 5 {
		t.Fatalf("WalkSectionItems over 2-row pages = %d keys, errors %v, want 5 keys and none", len(keys), errs)
	}
	if got, want := fmt.Sprint(seen), "[0 1 2]"; got != want {
		t.Errorf("requests already sent at each wait = %s, want %s (one wait right before each of 3 requests)", got, want)
	}
}

func TestWalkHistoryWaitsBeforeEveryRequest(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		return pageReply{keys: window(Page{Start: p.Start, Size: 2}, 5), total: 5}
	})
	var seen []int
	rows, errs := collectHistory(c.WalkHistory(t.Context(), 0, Page{Size: 3}, requestsBeforeEachWait(ps, &seen)))
	if len(rows) != 5 {
		t.Errorf("WalkHistory over 2-row pages = %d rows, want 5", len(rows))
	}
	wantHistoryEnd(t, errs, 5)
	if got, want := fmt.Sprint(seen), "[0 1 2 3]"; got != want {
		t.Errorf("requests already sent at each wait = %s, want %s (one wait right before each of 4 requests, the last asking past the rows)", got, want)
	}
}

func TestWalkSectionItemsWaitErrorEndsWalkWithoutRequest(t *testing.T) {
	c, ps := newPageServer(t, listing(9))
	errStop := errors.New("budget closed")
	calls := 0
	wait := func(context.Context) error {
		calls++
		if calls == 2 {
			return errStop
		}
		return nil
	}
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, wait))
	if got := strings.Join(keys, ","); got != "0,1,2" || len(errs) != 1 || !errors.Is(errs[0], errStop) {
		t.Errorf("WalkSectionItems with a wait failing before page 2 = keys %s, errors %v, want keys 0,1,2 and the wait's error once", got, errs)
	}
	if n := len(ps.recorded()); n != 1 {
		t.Errorf("requests = %d, want 1 (none after the failed wait)", n)
	}
}

func TestWalkSectionItemsTotalGrowsMidWalk(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		if p.Start == 0 {
			return pageReply{keys: window(p, 6), total: 6}
		}
		return pageReply{keys: window(p, 8), total: 8}
	})
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
	if len(errs) != 0 {
		t.Fatalf("WalkSectionItems errors = %v, want none", errs)
	}
	if got, want := strings.Join(keys, ","), "0,1,2,3,4,5,6,7"; got != want {
		t.Errorf("WalkSectionItems keys = %s, want %s (rows added during the walk are read)", got, want)
	}
	if n := len(ps.recorded()); n != 3 {
		t.Errorf("requests = %d, want 3", n)
	}
}

// TestWalkSectionItemsZeroRowPage separates the two zero-row ends: an
// envelope listing none is a section holding none, and one still advertising
// rows is a walk that stopped before reading them.
func TestWalkSectionItemsZeroRowPage(t *testing.T) {
	t.Run("a listing of none ends complete", func(t *testing.T) {
		c, ps := newPageServer(t, func(Page) pageReply { return pageReply{total: 0} })
		keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
		if len(keys) != 0 || len(errs) != 0 {
			t.Errorf("WalkSectionItems over an envelope listing 0 of 0 = %d keys, errors %v, want neither", len(keys), errs)
		}
		if n := len(ps.recorded()); n != 1 {
			t.Errorf("requests = %d, want 1", n)
		}
	})

	t.Run("no row before the total is incomplete", func(t *testing.T) {
		c, ps := newPageServer(t, func(p Page) pageReply {
			if p.Start >= 3 {
				return pageReply{total: 10}
			}
			return pageReply{keys: window(p, 10), total: 10}
		})
		keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
		if len(keys) != 3 || len(errs) != 1 {
			t.Fatalf("WalkSectionItems = %d keys, errors %v, want 3 keys and one error", len(keys), errs)
		}
		iw, ok := errors.AsType[*IncompleteReadError](errs[0])
		if !ok {
			t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
		}
		if iw.Stop != StopBelowTotal || iw.Total != 10 || iw.Read != 3 {
			t.Errorf("Stop, Total, Read = %v, %d, %d, want %v, 10 and 3", iw.Stop, iw.Total, iw.Read, StopBelowTotal)
		}
		if iw.Path != "/library/sections/2/all" {
			t.Errorf("Path = %q, want the route with no query on it", iw.Path)
		}
		if n := len(ps.recorded()); n != 2 {
			t.Errorf("requests = %d, want 2 (none after the zero-row page)", n)
		}
	})
}

// A mid-walk answer counting nothing does not end a walk complete: a read is
// judged against the highest count its own answers gave, so an answer
// contradicting an earlier count of the same read stops it short.
func TestWalkSectionItemsZeroTotalAfterACountedAnswer(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		if p.Start >= 3 {
			return pageReply{total: 0}
		}
		return pageReply{keys: window(p, 6), total: 6}
	})
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
	if len(keys) != 3 || len(errs) != 1 {
		t.Fatalf("WalkSectionItems = %d keys, errors %v, want 3 keys and one error", len(keys), errs)
	}
	iw, ok := errors.AsType[*IncompleteReadError](errs[0])
	if !ok {
		t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
	}
	if iw.Stop != StopBelowTotal || iw.Total != 6 || iw.Read != 3 {
		t.Errorf("Stop, Total, Read = %v, %d, %d, want %v, 6 and 3: the first page counted 6",
			iw.Stop, iw.Total, iw.Read, StopBelowTotal)
	}
	if n := len(ps.recorded()); n != 2 {
		t.Errorf("requests = %d, want 2 (none after the answer counting nothing)", n)
	}
}

// A listing whose answers never carry a totalSize is read out page by page,
// and the end has to be the server's own: an answer listing no row. No count
// of that read ever placed a row, so the end rests on nothing the read
// measured and the walk reports it as unconfirmed with every row handed over.
// A page shorter than the window is a server capping it, read on from the
// advanced offset.
func TestWalkSectionItemsNoTotalEndsUnconfirmed(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply { return pageReply{keys: window(p, 10), noTotal: true} })
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
	if len(keys) != 10 || len(errs) != 1 {
		t.Fatalf("WalkSectionItems = %d keys, errors %v, want all 10 keys and one error", len(keys), errs)
	}
	iw, ok := errors.AsType[*IncompleteReadError](errs[0])
	if !ok {
		t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
	}
	if iw.Stop != StopEndUnconfirmed || iw.Total != 0 || iw.Read != 10 {
		t.Errorf("Stop, Total, Read = %v, %d, %d, want %v, 0 and 10", iw.Stop, iw.Total, iw.Read, StopEndUnconfirmed)
	}
	if n := len(ps.recorded()); n != 5 {
		t.Errorf("requests = %d, want 5 (the short page is read on from, and the rowless one ends it)", n)
	}
}

// A totalless server that caps every page below the window asked for is read
// on from: the cap is the server's page size, not the listing's end. Its
// rowless answer is what ends the read, which no count of the read places.
func TestWalkSectionItemsNoTotalShortPagesReadOn(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		return pageReply{keys: window(Page{Start: p.Start, Size: 2}, 6), noTotal: true}
	})
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 1000}, nil))
	if got := strings.Join(keys, ","); got != "0,1,2,3,4,5" || len(errs) != 1 {
		t.Fatalf("WalkSectionItems = keys %s, errors %v, want every row and one error", got, errs)
	}
	iw, ok := errors.AsType[*IncompleteReadError](errs[0])
	if !ok {
		t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
	}
	if iw.Stop != StopEndUnconfirmed || iw.Read != 6 {
		t.Errorf("Stop, Read = %v, %d, want %v and 6", iw.Stop, iw.Read, StopEndUnconfirmed)
	}
	if n := len(ps.recorded()); n != 4 {
		t.Errorf("requests = %d, want 4 (three capped pages and the rowless one)", n)
	}
}

// A totalless server answering every offset with the same window cannot be
// paged, and the read says so instead of asking for ever.
func TestWalkSectionItemsNoTotalRepeatedPageStops(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		return pageReply{keys: window(Page{Size: p.Size}, 3), noTotal: true}
	})
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
	if len(keys) != 6 || len(errs) != 1 {
		t.Fatalf("WalkSectionItems = %d keys, errors %v, want the two answers' rows and one error", len(keys), errs)
	}
	iw, ok := errors.AsType[*IncompleteReadError](errs[0])
	if !ok {
		t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
	}
	if iw.Stop != StopNoProgress || iw.Read != 6 {
		t.Errorf("Stop, Read = %v, %d, want %v and 6", iw.Stop, iw.Read, StopNoProgress)
	}
	if n := len(ps.recorded()); n != 2 {
		t.Errorf("requests = %d, want 2 (the repeat is recognised at once)", n)
	}
}

// A server answering every offset with the same window cannot be paged
// whatever its envelopes count, so a counted listing reports it too.
func TestWalkSectionItemsRepeatedCountedPageStops(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		return pageReply{keys: window(Page{Size: p.Size}, 3), total: 9}
	})
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
	if len(keys) != 6 || len(errs) != 1 {
		t.Fatalf("WalkSectionItems = %d keys, errors %v, want the two answers' rows and one error", len(keys), errs)
	}
	iw, ok := errors.AsType[*IncompleteReadError](errs[0])
	if !ok {
		t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
	}
	if iw.Stop != StopNoProgress || iw.Total != 9 || iw.Read != 6 {
		t.Errorf("Stop, Total, Read = %v, %d, %d, want %v, 9 and 6", iw.Stop, iw.Total, iw.Read, StopNoProgress)
	}
	msg := iw.Error()
	for _, want := range []string{"the rows of the page before it", "stopped after 6 rows", "never that the rows it did not reach are gone"} {
		if !strings.Contains(msg, want) {
			t.Errorf("Error() = %q, want it to say %q", msg, want)
		}
	}
	if n := len(ps.recorded()); n != 2 {
		t.Errorf("requests = %d, want 2 (the repeat is recognised at once)", n)
	}
}

// The count the repeating answer itself advertised is the count the stop
// reports: weighing it only after the repeat was judged would report what an
// earlier answer gave, and 0 where none had given one.
func TestWalkSectionItemsRepeatedPageReportsItsOwnTotal(t *testing.T) {
	tests := []struct {
		name  string
		first pageReply
		total int64
	}{
		{
			name:  "the repeating answer raises the count",
			first: pageReply{keys: []int{0, 1, 2}, total: 10},
			total: 20,
		},
		{
			name:  "no answer before it carried a count",
			first: pageReply{keys: []int{0, 1, 2}, noTotal: true},
			total: 500,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newPageServer(t, func(p Page) pageReply {
				if p.Start == 0 {
					return tt.first
				}
				return pageReply{keys: []int{0, 1, 2}, total: tt.total}
			})
			keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
			if len(keys) != 6 || len(errs) != 1 {
				t.Fatalf("WalkSectionItems = %d keys, errors %v, want both answers' rows and one error", len(keys), errs)
			}
			iw, ok := errors.AsType[*IncompleteReadError](errs[0])
			if !ok {
				t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
			}
			if iw.Stop != StopNoProgress || iw.Total != tt.total || iw.Read != 6 {
				t.Errorf("Stop, Total, Read = %v, %d, %d, want %v, %d and 6", iw.Stop, iw.Total, iw.Read, StopNoProgress, tt.total)
			}
		})
	}
}

// A history server answering every offset with the same window is read on
// past the repeat, its rows naming nothing an end of this route is read
// from, so the row cap is what ends such a read, whichever identity those
// rows carry.
func TestWalkHistoryStuckAtOneWindowStopsAtTheRowCap(t *testing.T) {
	tests := []struct {
		name  string
		reply func(Page) pageReply
	}{
		{
			name: "rows keyed by historyKey",
			reply: func(p Page) pageReply {
				return pageReply{keys: window(Page{Size: p.Size}, 3), total: 9, historyKey: true}
			},
		},
		{
			name: "rows keyed by the view they name",
			reply: func(p Page) pageReply {
				return pageReply{keys: window(Page{Size: p.Size}, 3), total: 9}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, ps := newPageServer(t, tt.reply, WithMaxListRows(8))
			entries, errs := collectHistory(c.WalkHistory(t.Context(), 0, Page{Size: 3}, nil))
			if len(entries) != 9 || len(errs) != 1 {
				t.Fatalf("WalkHistory = %d entries, errors %v, want the cap-crossing page's rows and one error", len(entries), errs)
			}
			iw, ok := errors.AsType[*IncompleteReadError](errs[0])
			if !ok {
				t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
			}
			if iw.Stop != StopRowLimit || iw.Read != 9 || iw.Limit != 8 {
				t.Errorf("Stop, Read, Limit = %v, %d, %d, want %v, 9 and 8", iw.Stop, iw.Read, iw.Limit, StopRowLimit)
			}
			if n := len(ps.recorded()); n != 3 {
				t.Errorf("requests = %d, want 3 (the cap ends the read, not a repeat)", n)
			}
		})
	}
}

// A page holding a row that identifies nothing cannot be compared with the
// page before it. On the section route a row with no ratingKey is a wire
// fault and the walk refuses the page; on the history route, where whether a
// row carries a historyKey is unmeasured, the rows are handed over and the
// read goes on to the answer that lists none.
func TestWalkPageHoldingAnUnidentifiedRow(t *testing.T) {
	unidentified := func(p Page) pageReply {
		return pageReply{keys: window(p, 6), total: 6, noKeys: true}
	}
	t.Run("section listing", func(t *testing.T) {
		c, ps := newPageServer(t, unidentified)
		keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
		if len(keys) != 0 || len(errs) != 1 {
			t.Fatalf("WalkSectionItems = %d keys, errors %v, want no row and one error", len(keys), errs)
		}
		if want := "plexapi: server sent a row with no identity at offset 0"; errs[0].Error() != want {
			t.Errorf("error = %q, want %q", errs[0], want)
		}
		if IsIncompleteRead(errs[0]) {
			t.Errorf("error = %v, want a plain error: a row the server could not name is a wire fault", errs[0])
		}
		if n := len(ps.recorded()); n != 1 {
			t.Errorf("requests = %d, want 1", n)
		}
	})
	t.Run("history", func(t *testing.T) {
		c, ps := newPageServer(t, unidentified)
		entries, errs := collectHistory(c.WalkHistory(t.Context(), 0, Page{Size: 3}, nil))
		if len(entries) != 6 {
			t.Fatalf("WalkHistory = %d entries, want the 6 rows", len(entries))
		}
		wantHistoryEnd(t, errs, 6)
		if n := len(ps.recorded()); n != 3 {
			t.Errorf("requests = %d, want 3 (the rows are read, and the rowless answer ends it)", n)
		}
	})
}

// A count above the row cap ends the read on its first answer: the rows past
// the cap are never asked for, so an origin advertising millions of them does
// not decide how much one read holds.
func TestWalkSectionItemsAdvertisedTotalPastTheRowCap(t *testing.T) {
	c, ps := newPageServer(t, listing(50), WithMaxListRows(10))
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
	if len(keys) != 3 || len(errs) != 1 {
		t.Fatalf("WalkSectionItems = %d keys, errors %v, want the first page and one error", len(keys), errs)
	}
	iw, ok := errors.AsType[*IncompleteReadError](errs[0])
	if !ok {
		t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
	}
	if iw.Stop != StopRowLimit || iw.Total != 50 || iw.Read != 3 || iw.Limit != 10 {
		t.Errorf("Stop, Total, Read, Limit = %v, %d, %d, %d, want %v, 50, 3 and 10", iw.Stop, iw.Total, iw.Read, iw.Limit, StopRowLimit)
	}
	if msg := iw.Error(); !strings.Contains(msg, "WithMaxListRows") {
		t.Errorf("Error() = %q, want it to name the lever that raises the cap", msg)
	} else if strings.Contains(msg, "WalkSectionItems") {
		t.Errorf("Error() = %q, want it not to offer the walk, which the same cap bounds", msg)
	}
	if n := len(ps.recorded()); n != 1 {
		t.Errorf("requests = %d, want 1 (the count is read before the next request)", n)
	}
}

// A server that ignores paging and answers the listing whole has nothing left
// to accumulate, so the row cap does not judge it: a read that delivered every
// advertised row ends clean however far that count sits above the cap.
func TestWalkSectionItemsWholeListingPastTheRowCapEndsClean(t *testing.T) {
	t.Run("server ignored the page size", func(t *testing.T) {
		c, ps := newPageServer(t, func(Page) pageReply {
			return pageReply{keys: window(Page{Size: 50}, 50), total: 50}
		}, WithMaxListRows(10))
		keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
		if len(keys) != 50 || len(errs) != 0 {
			t.Fatalf("WalkSectionItems = %d keys, errors %v, want all 50 rows and no error", len(keys), errs)
		}
		if n := len(ps.recorded()); n != 1 {
			t.Errorf("requests = %d, want 1", n)
		}
	})
	t.Run("window wider than the listing", func(t *testing.T) {
		c, ps := newPageServer(t, listing(51), WithMaxListRows(50))
		keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 60}, nil))
		if len(keys) != 51 || len(errs) != 0 {
			t.Fatalf("WalkSectionItems = %d keys, errors %v, want all 51 rows and no error", len(keys), errs)
		}
		if n := len(ps.recorded()); n != 1 {
			t.Errorf("requests = %d, want 1", n)
		}
	})
}

// The row cap bounds the rows a read owes from its own offset, not the listing
// it was cut from, so a resumed window inside the cap is read out whether one
// answer or two cover it.
func TestWalkSectionItemsResumedWindowUnderTheRowCap(t *testing.T) {
	t.Run("one answer covers the window", func(t *testing.T) {
		c, ps := newPageServer(t, listing(100), WithMaxListRows(10))
		keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Start: 90, Size: 10}, nil))
		if len(keys) != 10 || len(errs) != 0 {
			t.Fatalf("WalkSectionItems = %d keys, errors %v, want the ten rows at or past 90 and no error", len(keys), errs)
		}
		if n := len(ps.recorded()); n != 1 {
			t.Errorf("requests = %d, want 1", n)
		}
	})
	t.Run("two answers cover the window", func(t *testing.T) {
		c, ps := newPageServer(t, listing(100), WithMaxListRows(10))
		keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Start: 90, Size: 5}, nil))
		if got := strings.Join(keys, ","); got != "90,91,92,93,94,95,96,97,98,99" || len(errs) != 0 {
			t.Fatalf("WalkSectionItems = keys %s, errors %v, want the ten rows at or past 90 and no error", got, errs)
		}
		if n := len(ps.recorded()); n != 2 {
			t.Errorf("requests = %d, want 2 (the window fits the cap, so the second page is asked for)", n)
		}
	})
}

// The growth bound a counted read sets weighs the window it resumed at, the
// count its answers advertise less its own start, so a read resumed deep into
// a listing that keeps growing is not allowed the rows before its offset
// before the bound ends it.
func TestWalkSectionItemsResumedWindowGrowthBound(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		return pageReply{keys: window(p, p.Start+2), total: int64(p.Start) + 4}
	})
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Start: 6, Size: 2}, nil))
	if got, want := strings.Join(keys, ","), "6,7,8,9,10,11"; got != want {
		t.Fatalf("WalkSectionItems = keys %s, errors %v, want %s: six rows is the window's count plus one page", got, errs, want)
	}
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "listing still growing after 6 rows") {
		t.Fatalf("errors = %v, want one naming the growth bound at 6 rows", errs)
	}
	if IsIncompleteRead(errs[0]) {
		t.Errorf("error = %v, want a plain error: a listing that never ends is no stop of the read's", errs[0])
	}
	if n := len(ps.recorded()); n != 3 {
		t.Errorf("requests = %d, want 3", n)
	}
}

// A totalless listing with no end to it stops at the row cap, reported as the
// incomplete read it is: the backstop under which no dialect pages for ever.
func TestWalkSectionItemsNoTotalStopsAtTheRowCap(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		keys := make([]int, 0, p.Size)
		for k := p.Start; k < p.Start+p.Size; k++ {
			keys = append(keys, k)
		}
		return pageReply{keys: keys, noTotal: true}
	}, WithMaxListRows(7))
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
	if len(keys) != 9 || len(errs) != 1 {
		t.Fatalf("WalkSectionItems = %d keys, errors %v, want the capped rows and one error", len(keys), errs)
	}
	iw, ok := errors.AsType[*IncompleteReadError](errs[0])
	if !ok {
		t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
	}
	if iw.Stop != StopRowLimit || iw.Read != 9 || iw.Limit != 7 {
		t.Errorf("Stop, Read, Limit = %v, %d, %d, want %v, 9 and 7", iw.Stop, iw.Read, iw.Limit, StopRowLimit)
	}
	if n := len(ps.recorded()); n != 3 {
		t.Errorf("requests = %d, want 3 (the cap ends the read, it does not page on)", n)
	}
}

// A totalless answer followed by a counted one is read out whole: the growth
// bound belongs to the first answer that carries a count, whichever page that
// is, so a walk that starts on a totalless page raises no false alarm.
func TestWalkSectionItemsNoTotalThenCountedReadsComplete(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		if p.Start == 0 {
			return pageReply{keys: window(p, 100), noTotal: true}
		}
		return pageReply{keys: window(p, 100), total: 100}
	})
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 10}, nil))
	if len(keys) != 100 || len(errs) != 0 {
		t.Fatalf("WalkSectionItems = %d keys, errors %v, want all 100 rows and no error", len(keys), errs)
	}
	if n := len(ps.recorded()); n != 10 {
		t.Errorf("requests = %d, want 10", n)
	}
}

// A totalless answer holding more rows than asked ends the walk: the server
// answered something other than the window, and reading its rows as the
// listing would ask the same offset for the same rows without end.
func TestWalkSectionItemsNoTotalOversizedPageEndsWalk(t *testing.T) {
	c, ps := newPageServer(t, func(Page) pageReply {
		return pageReply{keys: window(Page{Size: 10}, 10), noTotal: true}
	})
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
	if len(keys) != 10 || len(errs) != 1 {
		t.Fatalf("WalkSectionItems = %d keys, errors %v, want the page's rows and one error", len(keys), errs)
	}
	if IsIncompleteRead(errs[0]) {
		t.Errorf("error = %v, want a plain error: the answer was not a page of the listing", errs[0])
	}
	if !strings.Contains(errs[0].Error(), "ignored the page size") {
		t.Errorf("error = %v, want it to name the ignored page size", errs[0])
	}
	if n := len(ps.recorded()); n != 1 {
		t.Errorf("requests = %d, want 1 (no page after an answer outside the window)", n)
	}
}

// A page listing no row and carrying no totalSize ends a walk complete only
// where no answer of that walk counted rows it has not read.
func TestWalkSectionItemsTotallessEmptyPageAfterATotal(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		if p.Start >= 3 {
			return pageReply{noTotal: true}
		}
		return pageReply{keys: window(p, 6), total: 6}
	})
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
	if len(keys) != 3 || len(errs) != 1 {
		t.Fatalf("WalkSectionItems = %d keys, errors %v, want 3 keys and one error", len(keys), errs)
	}
	iw, ok := errors.AsType[*IncompleteReadError](errs[0])
	if !ok {
		t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
	}
	if iw.Stop != StopBelowTotal || iw.Total != 6 || iw.Read != 3 {
		t.Errorf("Stop, Total, Read = %v, %d, %d, want %v, 6 and 3: the first page counted 6",
			iw.Stop, iw.Total, iw.Read, StopBelowTotal)
	}
	if n := len(ps.recorded()); n != 2 {
		t.Errorf("requests = %d, want 2 (none after the bare envelope)", n)
	}
}

// A history answer's count judges no end of that walk, so a rowless answer
// ends it with no error however many rows an earlier envelope counted: what
// that route's totalSize counts under a viewedAt filter is unmeasured
// (testdata/README.md), and a stop read from it would be read from a number
// nobody measured.
func TestWalkHistoryRowlessPageAfterATotalEndsTheWalk(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		if p.Start >= 2 {
			return pageReply{noTotal: true}
		}
		return pageReply{keys: window(p, 6), total: 6}
	})
	keys, errs := collectHistory(c.WalkHistory(t.Context(), 0, Page{Size: 2}, nil))
	if len(keys) != 2 {
		t.Fatalf("WalkHistory = %d rows, want 2", len(keys))
	}
	wantHistoryEnd(t, errs, 2)
	if n := len(ps.recorded()); n != 2 {
		t.Errorf("requests = %d, want 2 (the rowless answer ended it)", n)
	}
}

func TestWalkSectionItemsYieldsFirstErrorOnce(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		if p.Start == 6 {
			return pageReply{status: http.StatusBadGateway}
		}
		return pageReply{keys: window(p, 12), total: 12}
	})
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
	if len(keys) != 6 {
		t.Errorf("keys before the failing page = %d, want 6", len(keys))
	}
	if len(errs) != 1 {
		t.Fatalf("errors = %v, want exactly one", errs)
	}
	var se *StatusError
	if !errors.As(errs[0], &se) || se.Code != http.StatusBadGateway {
		t.Errorf("error = %v, want a *StatusError 502", errs[0])
	}
	if n := len(ps.recorded()); n != 3 {
		t.Errorf("requests = %d, want 3 (no page after the error)", n)
	}
}

func TestWalkSectionItemsChecksContextBetweenPages(t *testing.T) {
	c, ps := newPageServer(t, listing(9))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var keys []string
	var errs []error
	for it, err := range c.WalkSectionItems(ctx, "2", 0, Page{Size: 3}, nil) {
		if err != nil {
			errs = append(errs, err)
			continue
		}
		keys = append(keys, it.RatingKey)
		if len(keys) == 3 {
			cancel()
		}
	}
	if len(keys) != 3 || len(errs) != 1 || !errors.Is(errs[0], context.Canceled) {
		t.Errorf("walk cancelled after page 0 = %d keys, errors %v, want 3 keys and one context.Canceled", len(keys), errs)
	}
	if n := len(ps.recorded()); n != 1 {
		t.Errorf("requests = %d, want 1 (no request after cancellation)", n)
	}
}

// shortPages serves a stable listing of n rows, capping each page at cap
// rows whatever size was asked.
func shortPages(n, cap int) func(Page) pageReply {
	return func(p Page) pageReply {
		return pageReply{keys: window(Page{Start: p.Start, Size: cap}, n), total: int64(n)}
	}
}

// A server capping every page below the request still has its whole
// listing read: the growth bound counts rows, not requests.
func TestWalkSectionItemsStableTotalShortPagesReadInFull(t *testing.T) {
	c, ps := newPageServer(t, shortPages(1500, 300))
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 500}, nil))
	if len(keys) != 1500 || len(errs) != 0 {
		t.Errorf("WalkSectionItems(Size 500) over 300-row pages of 1500 = %d keys, errors %v, want 1500 keys and none", len(keys), errs)
	}
	if n := len(ps.recorded()); n != 5 {
		t.Errorf("requests = %d, want 5", n)
	}
}

// The same server read through the history walk needs one request more: no
// count ends that read, so the rowless answer past the listing does.
func TestWalkHistoryStableTotalShortPagesReadInFull(t *testing.T) {
	c, ps := newPageServer(t, shortPages(1500, 300))
	keys, errs := collectHistory(c.WalkHistory(t.Context(), 0, Page{Size: 500}, nil))
	if len(keys) != 1500 {
		t.Errorf("WalkHistory(Size 500) over 300-row pages of 1500 = %d rows, want 1500", len(keys))
	}
	wantHistoryEnd(t, errs, 1500)
	if n := len(ps.recorded()); n != 6 {
		t.Errorf("requests = %d, want 6", n)
	}
}

// TestWalkSectionItemsHardRowLimitShortPages pins that the growth bound
// still ends a walk whose short pages chase a totalSize that keeps growing:
// page.Size rows past the first total (6+3), reached on the fifth 2-row page.
func TestWalkSectionItemsHardRowLimitShortPages(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		if p.Start == 0 {
			return pageReply{keys: window(Page{Size: 2}, 6), total: 6}
		}
		return pageReply{keys: window(Page{Start: p.Start, Size: 2}, p.Start+2), total: int64(p.Start) + 100}
	})
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
	if n := len(ps.recorded()); n != 5 {
		t.Errorf("requests = %d, want 5 (10 rows read reaches the 9-row bound)", n)
	}
	if len(keys) != 10 || len(errs) != 1 {
		t.Errorf("WalkSectionItems = %d keys, errors %v, want 10 keys and one growth-limit error", len(keys), errs)
	}
}

// TestWalkSectionItemsHardPageLimit pins the bound against a server whose
// totalSize keeps growing: with full pages, page.Size rows past the first
// total is ceil(6/3)+1 requests, then an error, because the walk is
// incomplete.
func TestWalkSectionItemsHardPageLimit(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		if p.Start == 0 {
			return pageReply{keys: window(p, 6), total: 6}
		}
		return pageReply{keys: window(p, p.Start+p.Size), total: int64(p.Start) + 100}
	})
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
	if n := len(ps.recorded()); n != 3 {
		t.Errorf("requests = %d, want 3 (ceil(6/3)+1)", n)
	}
	if len(keys) != 9 || len(errs) != 1 {
		t.Errorf("WalkSectionItems = %d keys, errors %v, want 9 keys and one page-limit error", len(keys), errs)
	}
}

// TestWalkSectionItemsPageLimitAtMaxTotal pins that the page budget saturates
// rather than wrapping when the first page reports totalSize MaxInt64 with a
// page size of 1: the walk reads page 1, finds it empty, and ends there,
// reporting the rows it read against a total it never reached.
func TestWalkSectionItemsPageLimitAtMaxTotal(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		if p.Start == 0 {
			return pageReply{keys: []int{0}, total: math.MaxInt64}
		}
		return pageReply{total: math.MaxInt64}
	}, WithMaxListRows(math.MaxInt64))
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 1}, nil))
	if len(keys) != 1 || len(errs) != 1 {
		t.Fatalf("WalkSectionItems(totalSize MaxInt64, size 1) = %d keys, errors %v, want 1 key and one error", len(keys), errs)
	}
	iw, ok := errors.AsType[*IncompleteReadError](errs[0])
	if !ok {
		t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
	}
	if iw.Stop != StopBelowTotal || iw.Total != math.MaxInt64 || iw.Read != 1 {
		t.Errorf("Stop, Total, Read = %v, %d, %d, want %v, %d and 1", iw.Stop, iw.Total, iw.Read, StopBelowTotal, int64(math.MaxInt64))
	}
	if n := len(ps.recorded()); n != 2 {
		t.Errorf("requests = %d, want 2 (the budget saturates instead of wrapping)", n)
	}
}

// collectHistory drains a history walk into rating keys and errors.
func collectHistory(seq func(func(HistoryEntry, error) bool)) (keys []string, errs []error) {
	for e, err := range seq {
		if err != nil {
			errs = append(errs, err)
			continue
		}
		keys = append(keys, e.RatingKey)
	}
	return keys, errs
}

// wantHistoryEnd asserts the end a history read reports where no count of
// its own placed the rows: that route's count judges no end of it, so the
// answer listing no row cannot be told from a server that stopped.
func wantHistoryEnd(t *testing.T, errs []error, read int64) {
	t.Helper()
	if len(errs) != 1 {
		t.Fatalf("errors = %v, want one: a later answer listing no row stops a history read", errs)
	}
	ir, ok := errors.AsType[*IncompleteReadError](errs[0])
	if !ok {
		t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
	}
	if ir.Stop != StopEndUnconfirmed || ir.Total != 0 || ir.Read != read {
		t.Errorf("Stop, Total, Read = %v, %d, %d, want %v, 0 and %d", ir.Stop, ir.Total, ir.Read, StopEndUnconfirmed, read)
	}
}

// The history walk reads through the same pager, so a history dialect that
// counts nothing is paged out too, and the answer listing no row stops it
// where that route's count cannot say the listing was read out.
func TestWalkHistoryNoTotalPagesOutAndStopsUnconfirmed(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply { return pageReply{keys: window(p, 6), noTotal: true} })
	keys, errs := collectHistory(c.WalkHistory(t.Context(), 0, Page{Size: 2}, nil))
	if len(keys) != 6 {
		t.Fatalf("WalkHistory = %d rows, want all 6", len(keys))
	}
	wantHistoryEnd(t, errs, 6)
	if n := len(ps.recorded()); n != 4 {
		t.Errorf("requests = %d, want 4 (three full pages and the empty one that ended it)", n)
	}
}

// A zero-row answer under a count stops a history walk the same way: that
// route's count judges none of its ends, so the stop reads no count and
// Total stays 0.
func TestWalkHistoryEmptyPageUnderATotalEndsTheWalk(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		if p.Start >= 2 {
			return pageReply{total: 6}
		}
		return pageReply{keys: window(p, 6), total: 6}
	})
	keys, errs := collectHistory(c.WalkHistory(t.Context(), 0, Page{Size: 2}, nil))
	if len(keys) != 2 {
		t.Fatalf("WalkHistory = %d rows, want 2", len(keys))
	}
	wantHistoryEnd(t, errs, 2)
	if n := len(ps.recorded()); n != 2 {
		t.Errorf("requests = %d, want 2 (the zero-row answer ended it)", n)
	}
}

// A walk whose first answer lists no row read a listing holding nothing only
// where that answer carried a totalSize counting zero rows or more: the field
// is what measures the emptiness, a count no row can be placed against
// measures none of it, and the history route weighs no count yet still tells
// a counted answer from one carrying none.
func TestWalkHistoryFirstRowlessAnswerNeedsTheCountField(t *testing.T) {
	t.Run("a counted answer reads a window holding nothing out", func(t *testing.T) {
		c, ps := newPageServer(t, func(Page) pageReply { return pageReply{total: 0} })
		keys, errs := collectHistory(c.WalkHistory(t.Context(), 0, Page{Size: 2}, nil))
		if len(keys) != 0 || len(errs) != 0 {
			t.Fatalf("WalkHistory = %d rows, errors %v, want no row and no error", len(keys), errs)
		}
		if n := len(ps.recorded()); n != 1 {
			t.Errorf("requests = %d, want 1", n)
		}
	})

	t.Run("an answer carrying no count leaves that end unmeasured", func(t *testing.T) {
		c, ps := newPageServer(t, func(Page) pageReply { return pageReply{noTotal: true} })
		keys, errs := collectHistory(c.WalkHistory(t.Context(), 0, Page{Size: 2}, nil))
		if len(keys) != 0 {
			t.Fatalf("WalkHistory = %d rows, want none", len(keys))
		}
		wantHistoryEnd(t, errs, 0)
		if n := len(ps.recorded()); n != 1 {
			t.Errorf("requests = %d, want 1", n)
		}
	})

	t.Run("a count below zero leaves it unmeasured as well", func(t *testing.T) {
		c, ps := newPageServer(t, func(Page) pageReply { return pageReply{total: -1} })
		keys, errs := collectHistory(c.WalkHistory(t.Context(), 0, Page{Size: 2}, nil))
		if len(keys) != 0 {
			t.Fatalf("WalkHistory = %d rows, want none", len(keys))
		}
		wantHistoryEnd(t, errs, 0)
		if n := len(ps.recorded()); n != 1 {
			t.Errorf("requests = %d, want 1", n)
		}
	})
}

// The history route's rows carry no identity the walk reads, so a read
// resumed at a nonzero start rests on the envelope's offset alone: an answer
// listing no row from an offset it does not name leaves the window unagreed.
// That doubt belongs to the read and outranks an unmeasured end, being the one
// a resuming caller acts on, so an answer carrying no count still reports the
// window, and so does a rowless answer that rows came before.
func TestWalkHistoryResumedRowlessAnswerNeedsTheOffset(t *testing.T) {
	t.Run("the offset echoed reads the resumed window out", func(t *testing.T) {
		c, ps := newPageServer(t, func(Page) pageReply { return pageReply{total: 6} })
		keys, errs := collectHistory(c.WalkHistory(t.Context(), 0, Page{Start: 6, Size: 2}, nil))
		if len(keys) != 0 || len(errs) != 0 {
			t.Fatalf("WalkHistory(Start 6) = %d rows, errors %v, want no row and no error", len(keys), errs)
		}
		if n := len(ps.recorded()); n != 1 {
			t.Errorf("requests = %d, want 1", n)
		}
	})

	t.Run("no offset named leaves the window unconfirmed", func(t *testing.T) {
		c, _ := newPageServer(t, func(Page) pageReply { return pageReply{total: 6, noOffset: true} })
		keys, errs := collectHistory(c.WalkHistory(t.Context(), 0, Page{Start: 6, Size: 2}, nil))
		if len(keys) != 0 || len(errs) != 1 {
			t.Fatalf("WalkHistory(Start 6) = %d rows, errors %v, want no row and one error", len(keys), errs)
		}
		inc, ok := errors.AsType[*IncompleteReadError](errs[0])
		if !ok {
			t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
		}
		if inc.Stop != StopWindowUnconfirmed || inc.Total != 0 || inc.Read != 0 {
			t.Errorf("Stop, Total, Read = %v, %d, %d, want %v, 0 and 0", inc.Stop, inc.Total, inc.Read, StopWindowUnconfirmed)
		}
	})

	t.Run("no offset named under no count reports the window still", func(t *testing.T) {
		c, _ := newPageServer(t, func(Page) pageReply { return pageReply{noTotal: true, noOffset: true} })
		keys, errs := collectHistory(c.WalkHistory(t.Context(), 0, Page{Start: 6, Size: 2}, nil))
		if len(keys) != 0 || len(errs) != 1 {
			t.Fatalf("WalkHistory(Start 6) = %d rows, errors %v, want no row and one error", len(keys), errs)
		}
		inc, ok := errors.AsType[*IncompleteReadError](errs[0])
		if !ok {
			t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
		}
		if inc.Stop != StopWindowUnconfirmed || inc.Total != 0 || inc.Read != 0 {
			t.Errorf("Stop, Total, Read = %v, %d, %d, want %v, 0 and 0", inc.Stop, inc.Total, inc.Read, StopWindowUnconfirmed)
		}
	})

	t.Run("rows before the rowless answer report the window too", func(t *testing.T) {
		c, ps := newPageServer(t, func(p Page) pageReply {
			return pageReply{keys: window(Page{Start: p.Start, Size: 2}, 9), noTotal: true, noOffset: true}
		})
		rows, errs := collectHistory(c.WalkHistory(t.Context(), 0, Page{Start: 6, Size: 2}, nil))
		if len(rows) != 3 || len(errs) != 1 {
			t.Fatalf("WalkHistory(Start 6) = %d rows, errors %v, want 3 rows and one error", len(rows), errs)
		}
		inc, ok := errors.AsType[*IncompleteReadError](errs[0])
		if !ok {
			t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
		}
		if inc.Stop != StopWindowUnconfirmed || inc.Total != 0 || inc.Read != 3 {
			t.Errorf("Stop, Total, Read = %v, %d, %d, want %v, 0 and 3", inc.Stop, inc.Total, inc.Read, StopWindowUnconfirmed)
		}
		if n := len(ps.recorded()); n != 3 {
			t.Errorf("requests = %d, want 3 (two windows of rows and the rowless one)", n)
		}
	})
}

// The history route's envelope count is unmeasured under its viewedAt filter
// (testdata/README.md), so a server counting the window it answered rather
// than the whole history is read rather than refused: every page after the
// first would otherwise end the walk on a wire fault the count cannot
// support.
func TestWalkHistoryAnswerCountingItsOwnWindowIsRead(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		keys := window(p, 4)
		return pageReply{keys: keys, total: int64(len(keys))}
	})
	keys, errs := collectHistory(c.WalkHistory(t.Context(), 0, Page{Size: 2}, nil))
	if got, want := strings.Join(keys, ","), "0,1,2,3"; got != want {
		t.Fatalf("WalkHistory keys = %s, errors %v, want %s", got, errs, want)
	}
	wantHistoryEnd(t, errs, 4)
	if n := len(ps.recorded()); n != 3 {
		t.Errorf("requests = %d, want 3 (both windows and the empty answer)", n)
	}
}

// TestWalkHistoryOffsetOverflowSendsNoNegativeStart pins that a walk whose
// next offset would pass math.MaxInt ends with one error instead of
// wrapping into a negative X-Plex-Container-Start. The answer's own count
// changes nothing on this route, whose count no end is judged against, so
// the overflow bound ends either walk after the row it delivered.
func TestWalkHistoryOffsetOverflowSendsNoNegativeStart(t *testing.T) {
	tests := []struct {
		name  string
		reply pageReply
	}{
		{name: "counted", reply: pageReply{keys: []int{0}, total: math.MaxInt64}},
		{name: "totalless", reply: pageReply{keys: []int{0}, noTotal: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, ps := newPageServer(t, func(p Page) pageReply {
				if p.Start < 0 {
					return pageReply{status: http.StatusBadRequest}
				}
				return tt.reply
			})
			rows, errs := collectHistory(c.WalkHistory(t.Context(), 0, Page{Start: math.MaxInt, Size: 1}, nil))
			const want = "page offset overflows"
			if len(rows) != 1 || len(errs) != 1 || !strings.Contains(errs[0].Error(), want) {
				t.Errorf("WalkHistory(Start MaxInt) = %d rows, errors %v, want 1 row and one error naming %q",
					len(rows), errs, want)
			}
			got := ps.recorded()
			if len(got) != 1 || strings.Contains(strings.Join(got, "|"), "X-Plex-Container-Start=-") {
				t.Errorf("WalkHistory(Start MaxInt) RawQuery per page = %q, want one request and no negative start", got)
			}
		})
	}
}

func TestWalkSectionItemsConsumerBreak(t *testing.T) {
	c, ps := newPageServer(t, listing(9))
	n := 0
	for _, err := range c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil) {
		if err != nil {
			t.Fatalf("unexpected error %v", err)
		}
		n++
		if n == 2 {
			break
		}
	}
	if got := len(ps.recorded()); got != 1 {
		t.Errorf("requests after a break on page 0 = %d, want 1", got)
	}
}

func TestWalkSectionItemsRejectsBadArgumentsWithoutRequest(t *testing.T) {
	c, ps := newPageServer(t, listing(3))
	for _, tc := range []struct {
		name    string
		section RatingKey
		page    Page
		want    []string
	}{
		{name: "zero page size", section: "2", page: Page{Size: 0}, want: []string{"plexapi: invalid page", "/library/sections/2/all"}},
		{name: "negative start", section: "2", page: Page{Start: -1, Size: 3}, want: []string{"plexapi: invalid page", "/library/sections/2/all"}},
		{name: "invalid section", section: "../2", page: Page{Size: 3}, want: []string{"invalid rating key"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keys, errs := collectItems(c.WalkSectionItems(t.Context(), tc.section, 0, tc.page, nil))
			if len(keys) != 0 || len(errs) != 1 {
				t.Fatalf("WalkSectionItems(%q, %+v) = %d keys, errors %v, want one error", tc.section, tc.page, len(keys), errs)
			}
			for _, want := range tc.want {
				if !strings.Contains(errs[0].Error(), want) {
					t.Errorf("WalkSectionItems(%q, %+v) error = %v, want it to name %q", tc.section, tc.page, errs[0], want)
				}
			}
		})
	}
	for _, page := range []Page{{Size: 0}, {Start: -1, Size: 2}} {
		t.Run(fmt.Sprintf("history start %d size %d", page.Start, page.Size), func(t *testing.T) {
			n, errs := 0, []error(nil)
			for _, err := range c.WalkHistory(t.Context(), 0, page, nil) {
				if err != nil {
					errs = append(errs, err)
					continue
				}
				n++
			}
			if n != 0 || len(errs) != 1 {
				t.Fatalf("WalkHistory(%+v) = %d rows, errors %v, want no row and one error", page, n, errs)
			}
			for _, want := range []string{"plexapi: invalid page", "/status/sessions/history/all"} {
				if !strings.Contains(errs[0].Error(), want) {
					t.Errorf("WalkHistory(%+v) error = %v, want it to name %q", page, errs[0], want)
				}
			}
		})
	}
	if n := len(ps.recorded()); n != 0 {
		t.Errorf("requests = %d, want 0", n)
	}
}

// TestWalkSectionItemsStartsAtPageStart pins that a walk begins at
// Page.Start and advances by the rows read from there.
func TestWalkSectionItemsStartsAtPageStart(t *testing.T) {
	c, ps := newPageServer(t, listing(7))
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Start: 3, Size: 2}, nil))
	if len(errs) != 0 {
		t.Fatalf("WalkSectionItems(Start 3) errors = %v, want none", errs)
	}
	if got, want := strings.Join(keys, ","), "3,4,5,6"; got != want {
		t.Errorf("WalkSectionItems(Start 3) keys = %s, want %s", got, want)
	}
	wantQueries := []string{
		"X-Plex-Container-Size=2&X-Plex-Container-Start=3&includeGuids=1",
		"X-Plex-Container-Size=2&X-Plex-Container-Start=5&includeGuids=1",
	}
	if got := ps.recorded(); strings.Join(got, "|") != strings.Join(wantQueries, "|") {
		t.Errorf("RawQuery per page = %q, want %q", got, wantQueries)
	}
}

// A history walk filtered by sinceUnix reads its whole window out even where
// the envelope counts far more rows than the window holds: whether that
// count counts the filtered rows or the whole history is unmeasured
// (testdata/README.md), so no end is judged against it.
func TestWalkHistoryFilteredWindowUnderALargerCount(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		if p.Start > 0 {
			return pageReply{total: 5000}
		}
		return pageReply{keys: window(Page{Size: 2}, 2), total: 5000}
	})
	keys, errs := collectHistory(c.WalkHistory(t.Context(), 1700000000, Page{Size: 2}, nil))
	if len(keys) != 2 {
		t.Fatalf("WalkHistory = %d rows, want the 2 rows of the window", len(keys))
	}
	wantHistoryEnd(t, errs, 2)
	if n := len(ps.recorded()); n != 2 {
		t.Errorf("requests = %d, want 2", n)
	}
}

func TestSectionItemsPageReturnsTotal(t *testing.T) {
	c, _ := newPageServer(t, listing(7))
	items, total, err := c.SectionItemsPage(t.Context(), "2", 0, Page{Start: 6, Size: 3})
	if err != nil || total != 7 || len(items) != 1 || items[0].RatingKey != "6" {
		t.Errorf("SectionItemsPage(start 6) = %d items, total %d, err %v, want 1 item (key 6), total 7", len(items), total, err)
	}
}

func TestWalkHistoryPagesOldestFirst(t *testing.T) {
	c, ps := newPageServer(t, listing(5))
	var keys []string
	var errs []error
	for e, err := range c.WalkHistory(t.Context(), 1700000000, Page{Size: 2}, nil) {
		if err != nil {
			errs = append(errs, err)
			continue
		}
		keys = append(keys, e.RatingKey)
		if want := 1700000000 + int64(len(keys)-1); e.ViewedAt != want {
			t.Errorf("entry %s ViewedAt = %d, want %d", e.RatingKey, e.ViewedAt, want)
		}
	}
	if got, want := strings.Join(keys, ","), "0,1,2,3,4"; got != want {
		t.Errorf("WalkHistory keys = %s, want %s", got, want)
	}
	wantHistoryEnd(t, errs, 5)
	wantQueries := []string{
		"sort=viewedAt:asc&viewedAt>=1700000000&X-Plex-Container-Start=0&X-Plex-Container-Size=2",
		"sort=viewedAt:asc&viewedAt>=1700000000&X-Plex-Container-Start=2&X-Plex-Container-Size=2",
		"sort=viewedAt:asc&viewedAt>=1700000000&X-Plex-Container-Start=4&X-Plex-Container-Size=2",
		"sort=viewedAt:asc&viewedAt>=1700000000&X-Plex-Container-Start=5&X-Plex-Container-Size=2",
	}
	if got := ps.recorded(); strings.Join(got, "|") != strings.Join(wantQueries, "|") {
		t.Errorf("RawQuery per page = %q, want %q", got, wantQueries)
	}
}

// TestHistoryWalkSendsNoCompoundSort pins the single sort key the history
// route takes: a comma-bearing sort answers 400 there. That measurement is the
// library owner's capture against Plex Media Server 1.43.7.11114 and is not in
// this repo's testdata, so the refusal is pinned by a server imitating it
// rather than by a recording.
func TestHistoryWalkSendsNoCompoundSort(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("sort"), ",") {
			http.Error(w, "this route takes one sort key", http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("X-Plex-Container-Start") != "0" {
			fmt.Fprint(w, `{"MediaContainer":{"totalSize":1,"size":0,"Metadata":[]}}`)
			return
		}
		fmt.Fprint(w, `{"MediaContainer":{"totalSize":1,"size":1,"Metadata":[{"ratingKey":"4","viewedAt":1700000000}]}}`)
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, WithMaxAttempts(1))
	keys, errs := collectHistory(c.WalkHistory(t.Context(), 0, Page{Size: 1}, nil))
	if len(keys) != 1 {
		t.Fatalf("WalkHistory = %d rows, errors %v, want 1 row", len(keys), errs)
	}
	wantHistoryEnd(t, errs, 1)
}

func TestWalkHistoryYieldsFirstErrorOnce(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		if p.Start == 2 {
			return pageReply{status: http.StatusInternalServerError}
		}
		return pageReply{keys: window(p, 6), total: 6}
	})
	n, errs := 0, 0
	for _, err := range c.WalkHistory(t.Context(), 0, Page{Size: 2}, nil) {
		if err != nil {
			errs++
			continue
		}
		n++
	}
	if n != 2 || errs != 1 || len(ps.recorded()) != 2 {
		t.Errorf("WalkHistory = %d rows, %d errors, %d requests, want 2, 1, 2", n, errs, len(ps.recorded()))
	}
}

// TestWalkHistoryEntryFields pins the row contract: every decoded row is
// yielded, empty rating keys and shared viewedAt seconds included, and the
// history key is kept verbatim up to 512 bytes.
func TestWalkHistoryEntryFields(t *testing.T) {
	long512 := "/status/sessions/history/" + strings.Repeat("9", 512-len("/status/sessions/history/"))
	long513 := long512 + "9"
	srv, _ := fixtureServer(t, map[string]string{
		"/status/sessions/history/all": `{"MediaContainer":{"totalSize":7,"Metadata":[
			{"historyKey":"/status/sessions/history/12","ratingKey":"10","accountID":1,"viewedAt":1700000000},
			{"historyKey":"abc-12","ratingKey":"11","accountID":"7","viewedAt":1700000000},
			{"historyKey":"` + long512 + `","ratingKey":"12","accountID":"5000000000","viewedAt":1700000001},
			{"historyKey":"` + long513 + `","ratingKey":"13","viewedAt":1700000002},
			{"ratingKey":"14","viewedAt":1700000003},
			{"historyKey":"h6","accountID":1,"viewedAt":1700000004},
			{"historyKey":"h7","ratingKey":"15"}]}}`,
	})
	var got []HistoryEntry
	var errs []error
	for e, err := range newTestClient(t, srv).WalkHistory(t.Context(), 0, Page{Size: 10}, nil) {
		if err != nil {
			errs = append(errs, err)
			continue
		}
		got = append(got, e)
	}
	want := []HistoryEntry{
		{RatingKey: "10", HistoryKey: "/status/sessions/history/12", AccountID: 1, ViewedAt: 1700000000},
		{RatingKey: "11", HistoryKey: "abc-12", AccountID: 7, ViewedAt: 1700000000},
		{RatingKey: "12", HistoryKey: long512, AccountID: 5000000000, ViewedAt: 1700000001},
		{RatingKey: "13", ViewedAt: 1700000002},
		{RatingKey: "14", ViewedAt: 1700000003},
		{HistoryKey: "h6", AccountID: 1, ViewedAt: 1700000004},
		{RatingKey: "15", HistoryKey: "h7"},
	}
	if len(got) != len(want) {
		t.Fatalf("WalkHistory yielded %d rows, want %d: %+v", len(got), len(want), got)
	}
	wantHistoryEnd(t, errs, int64(len(want)))
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// A play of a deleted item arrives with no ratingKey and with fields the
// row type does not model (titles, indexes, a date string, a device id).
// It decodes to its history key, play time and account, as live servers
// send it.
func TestWalkHistoryDeletedItemRow(t *testing.T) {
	srv, _ := fixtureServer(t, map[string]string{
		"/status/sessions/history/all": `{"MediaContainer":{"size":2,"totalSize":2,"offset":0,"Metadata":[
			{"historyKey":"/status/sessions/history/105","librarySectionID":"3","title":"Track 1","grandparentTitle":"Artist A","parentTitle":"Album A","type":"track","index":1,"parentIndex":1,"viewedAt":1700000300,"accountID":1,"deviceID":3},
			{"historyKey":"/status/sessions/history/108","librarySectionID":"1","title":"Movie 12","type":"movie","originallyAvailableAt":"1999-09-09","viewedAt":1700000500,"accountID":2,"deviceID":4}]}}`,
	})
	var got []HistoryEntry
	var errs []error
	for e, err := range newTestClient(t, srv).WalkHistory(t.Context(), 0, Page{Size: 10}, nil) {
		if err != nil {
			errs = append(errs, err)
			continue
		}
		got = append(got, e)
	}
	want := []HistoryEntry{
		{HistoryKey: "/status/sessions/history/105", ViewedAt: 1700000300, AccountID: 1},
		{HistoryKey: "/status/sessions/history/108", ViewedAt: 1700000500, AccountID: 2},
	}
	if !slices.Equal(got, want) {
		t.Errorf("WalkHistory rows = %+v, want %+v", got, want)
	}
	wantHistoryEnd(t, errs, int64(len(want)))
}

// SectionItems reads the section out through the same pager, so a page that
// stops short of the total it advertised reports the stop rather than handing
// back a short slice. The two cases subflux filed read the same way here: a
// zero-row page under a live total, and a count that never arrives.
func TestSectionItemsReportsAnIncompleteRead(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		if p.Start > 0 {
			return pageReply{total: 6}
		}
		return pageReply{keys: window(Page{Size: 3}, 3), total: 6}
	})
	items, err := c.SectionItems(t.Context(), "2")
	if items != nil {
		t.Errorf("SectionItems = %d rows with an error, want none", len(items))
	}
	iw, ok := errors.AsType[*IncompleteReadError](err)
	if !ok {
		t.Fatalf("err = %v (%T), want *IncompleteReadError", err, err)
	}
	if iw.Stop != StopBelowTotal || iw.Total != 6 || iw.Read != 3 {
		t.Errorf("Stop, Total, Read = %v, %d, %d, want %v, 6 and 3", iw.Stop, iw.Total, iw.Read, StopBelowTotal)
	}
	if n := len(ps.recorded()); n != 2 {
		t.Errorf("requests = %d, want 2", n)
	}
}

// A section listing whose answers carry no count is read out by pages, and
// its rowless end rests on nothing the read measured, so SectionItems hands
// back that stop rather than a slice no count of its own places.
func TestSectionItemsNoTotalEndsUnconfirmed(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		return pageReply{keys: window(p, listingPageRows+500), noTotal: true}
	})
	items, err := c.SectionItems(t.Context(), "2")
	iw, ok := errors.AsType[*IncompleteReadError](err)
	if !ok {
		t.Fatalf("SectionItems = %d rows, err %v (%T), want *IncompleteReadError", len(items), err, err)
	}
	if iw.Stop != StopEndUnconfirmed || iw.Read != int64(listingPageRows+500) {
		t.Errorf("Stop, Read = %v, %d, want %v and %d", iw.Stop, iw.Read, StopEndUnconfirmed, listingPageRows+500)
	}
	if len(items) != 0 {
		t.Errorf("SectionItems = %d rows, want none beside an error", len(items))
	}
	if n := len(ps.recorded()); n != 3 {
		t.Errorf("requests = %d, want 3 (a full page, the capped one and the rowless one)", n)
	}
}

// RecentlyAdded sends no window and reports no completeness, because no
// capture measures an order its offsets would compose under. The request
// string is the sort the capture was taken with, so a later page of this
// route cannot be added without measuring one.
func TestRecentlyAddedReadsOneAnswerWithNoWindow(t *testing.T) {
	srv, seen := fixtureServer(t, map[string]string{
		"/library/sections/2/all": `{"MediaContainer":{"size":2,"Metadata":[
			{"ratingKey":"7"},{"ratingKey":"8"}]}}`,
	})
	items, err := newTestClient(t, srv).RecentlyAdded(t.Context(), "2", MetadataTypeEpisode, 1700000000)
	if err != nil {
		t.Fatalf("RecentlyAdded = %v, want the window and no error", err)
	}
	if len(items) != 2 {
		t.Errorf("RecentlyAdded = %d rows, want 2", len(items))
	}
	want := []string{"GET /library/sections/2/all?type=4&sort=addedAt:desc&addedAt>=1700000000&includeGuids=1"}
	if got := *seen; !slices.Equal(got, want) {
		t.Errorf("requests = %q, want %q", got, want)
	}
}

// An answer listing rows under no totalSize, after an answer of the same walk
// carried one, places neither its own rows nor the rows that count promised.
func TestWalkSectionItemsTotallessRowsAfterATotal(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		if p.Start >= 3 {
			return pageReply{keys: window(Page{Start: p.Start, Size: 2}, 6), noTotal: true}
		}
		return pageReply{keys: window(p, 6), total: 6}
	})
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
	if len(keys) != 5 || len(errs) != 1 {
		t.Fatalf("WalkSectionItems = %d keys, errors %v, want 5 keys and one error", len(keys), errs)
	}
	iw, ok := errors.AsType[*IncompleteReadError](errs[0])
	if !ok {
		t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
	}
	if iw.Stop != StopNoTotal || iw.Total != 6 || iw.Read != 5 {
		t.Errorf("Stop, Total, Read = %v, %d, %d, want %v, 6 and 5", iw.Stop, iw.Total, iw.Read, StopNoTotal)
	}
	if n := len(ps.recorded()); n != 2 {
		t.Errorf("requests = %d, want 2 (no page after an answer it cannot place)", n)
	}
}

// An answer carrying no totalSize whose rows reach a count an earlier answer
// of the same read advertised is that count's end: every row the read was
// told to expect came over, so the missing number places nothing that is
// still outstanding.
func TestWalkSectionItemsTotallessPageReachesTheCount(t *testing.T) {
	t.Run("the rows reach the count and the read is complete", func(t *testing.T) {
		c, ps := newPageServer(t, func(p Page) pageReply {
			if p.Start == 0 {
				return pageReply{keys: window(p, 10), total: 10}
			}
			return pageReply{keys: window(p, 10), noTotal: true}
		})
		keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 5}, nil))
		if got, want := strings.Join(keys, ","), "0,1,2,3,4,5,6,7,8,9"; got != want || len(errs) != 0 {
			t.Fatalf("WalkSectionItems = %s, errors %v, want %s and no error", got, errs, want)
		}
		if n := len(ps.recorded()); n != 2 {
			t.Errorf("requests = %d, want 2", n)
		}
	})

	t.Run("a row handed over twice on the way is still unidentified", func(t *testing.T) {
		c, _ := newPageServer(t, func(p Page) pageReply {
			if p.Start == 0 {
				return pageReply{keys: window(p, 10), total: 10}
			}
			return pageReply{keys: []int{5, 6, 7, 8, 0}, noTotal: true}
		})
		keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 5}, nil))
		if len(keys) != 10 || len(errs) != 1 {
			t.Fatalf("WalkSectionItems = %d keys, errors %v, want 10 keys and one error", len(keys), errs)
		}
		iw, ok := errors.AsType[*IncompleteReadError](errs[0])
		if !ok {
			t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
		}
		if iw.Stop != StopUnidentified || iw.Total != 10 || iw.Read != 10 {
			t.Errorf("Stop, Total, Read = %v, %d, %d, want %v, 10 and 10", iw.Stop, iw.Total, iw.Read, StopUnidentified)
		}
	})
}

// A listing answer carries the offset it was answered from, and whether Plex
// echoes a nonzero start is unmeasured (testdata/README.md). So a read
// resumed at a nonzero start claims completeness only where its first answer
// named that offset: every row of that answer is new, and no identity
// contradicts a server that answered the listing's head instead.
func TestWalkSectionItemsResumedWindowUnconfirmed(t *testing.T) {
	firstWindow := func(reply pageReply) func(Page) pageReply {
		return func(Page) pageReply { return reply }
	}
	unconfirmed := func(t *testing.T, errs []error, read int64) {
		t.Helper()
		if len(errs) != 1 {
			t.Fatalf("errors = %v, want one", errs)
		}
		inc, ok := errors.AsType[*IncompleteReadError](errs[0])
		if !ok {
			t.Fatalf("error = %v, want *IncompleteReadError", errs[0])
		}
		if inc.Stop != StopWindowUnconfirmed || inc.Read != read {
			t.Errorf("Stop, Read = %v, %d, want %v and %d", inc.Stop, inc.Read, StopWindowUnconfirmed, read)
		}
	}

	t.Run("an answer naming another offset hands its rows over unconfirmed", func(t *testing.T) {
		c, ps := newPageServer(t, firstWindow(pageReply{keys: window(Page{Size: 50}, 100), total: 100, namedOffset: true}))
		keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Start: 50, Size: 50}, nil))
		if len(keys) != 50 {
			t.Errorf("WalkSectionItems(Start 50) = %d keys, want the 50 rows handed over", len(keys))
		}
		unconfirmed(t, errs, 50)
		if n := len(ps.recorded()); n != 1 {
			t.Errorf("requests = %d, want 1", n)
		}
	})

	t.Run("an answer naming no offset leaves the window unconfirmed too", func(t *testing.T) {
		c, _ := newPageServer(t, firstWindow(pageReply{keys: window(Page{Size: 50}, 100), total: 100, noOffset: true}))
		keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Start: 50, Size: 50}, nil))
		if len(keys) != 50 {
			t.Errorf("WalkSectionItems(Start 50) = %d keys, want the 50 rows handed over", len(keys))
		}
		unconfirmed(t, errs, 50)
	})

	t.Run("a rowless answer naming no offset is unconfirmed as well", func(t *testing.T) {
		c, _ := newPageServer(t, firstWindow(pageReply{total: 50, noOffset: true}))
		keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Start: 50, Size: 50}, nil))
		if len(keys) != 0 {
			t.Errorf("WalkSectionItems(Start 50) = %d keys, want none", len(keys))
		}
		unconfirmed(t, errs, 0)
	})

	t.Run("a later answer cannot confirm the window", func(t *testing.T) {
		c, _ := newPageServer(t, func(p Page) pageReply {
			reply := pageReply{keys: window(p, 100), total: 100}
			if p.Start == 50 {
				reply.namedOffset = true // the head's offset, under the window asked for
			}
			return reply
		})
		keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Start: 50, Size: 25}, nil))
		if len(keys) != 50 {
			t.Errorf("WalkSectionItems(Start 50) = %d keys, want the 50 rows handed over", len(keys))
		}
		unconfirmed(t, errs, 50)
	})

	t.Run("a totalless listing resumed at a nonzero start is unconfirmed too", func(t *testing.T) {
		c, _ := newPageServer(t, firstWindow(pageReply{noTotal: true, noOffset: true}))
		keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Start: 50, Size: 50}, nil))
		if len(keys) != 0 {
			t.Errorf("WalkSectionItems(Start 50) = %d keys, want none", len(keys))
		}
		// The window outranks the end here: rows possibly skipped is what a
		// resuming caller acts on, and the count's absence is the weaker gap.
		unconfirmed(t, errs, 0)
	})

	t.Run("a totalless listing whose rows come before its rowless answer is too", func(t *testing.T) {
		c, ps := newPageServer(t, func(p Page) pageReply {
			return pageReply{keys: window(Page{Start: p.Start, Size: 2}, 53), noTotal: true, noOffset: true}
		})
		keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Start: 50, Size: 2}, nil))
		if len(keys) != 3 {
			t.Errorf("WalkSectionItems(Start 50) = %d keys, want the 3 rows handed over", len(keys))
		}
		// The doubt is the read's, not that answer's: a window never confirmed
		// is reported however many answers came before the rowless one.
		unconfirmed(t, errs, 3)
		if n := len(ps.recorded()); n != 3 {
			t.Errorf("requests = %d, want 3 (two windows of rows and the rowless one)", n)
		}
	})

	t.Run("the offset named reports the unconfirmed end instead", func(t *testing.T) {
		c, _ := newPageServer(t, func(p Page) pageReply {
			return pageReply{keys: window(Page{Start: p.Start, Size: 2}, 53), noTotal: true}
		})
		keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Start: 50, Size: 2}, nil))
		if len(keys) != 3 {
			t.Fatalf("WalkSectionItems(Start 50) = %d keys, want the 3 rows handed over", len(keys))
		}
		if len(errs) != 1 {
			t.Fatalf("errors = %v, want one", errs)
		}
		inc, ok := errors.AsType[*IncompleteReadError](errs[0])
		if !ok {
			t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
		}
		if inc.Stop != StopEndUnconfirmed || inc.Read != 3 {
			t.Errorf("Stop, Read = %v, %d, want %v and 3", inc.Stop, inc.Read, StopEndUnconfirmed)
		}
	})

	t.Run("the offset asked for is read on from and ends complete", func(t *testing.T) {
		c, _ := newPageServer(t, listing(100))
		keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Start: 50, Size: 50}, nil))
		if len(keys) != 50 || len(errs) != 0 {
			t.Errorf("WalkSectionItems(Start 50) = %d keys, errors %v, want 50 keys and no error", len(keys), errs)
		}
	})

	t.Run("a read from offset zero needs no such agreement", func(t *testing.T) {
		c, _ := newPageServer(t, func(p Page) pageReply {
			return pageReply{keys: window(p, 7), total: 7, noOffset: true}
		})
		keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
		if len(keys) != 7 || len(errs) != 0 {
			t.Errorf("WalkSectionItems = %d keys, errors %v, want 7 keys and no error", len(keys), errs)
		}
	})
}

// SectionItemsPage hands one window to a caller that asked for it, so no
// answer of it is refused on the offset field either. What still refuses an
// answer is the walks' own check: rows from a nonzero offset ending past the
// count are not the window that offset asked for.
func TestSectionItemsPageResumedWindow(t *testing.T) {
	t.Run("an answer naming another offset is handed over", func(t *testing.T) {
		c, _ := newPageServer(t, func(Page) pageReply {
			return pageReply{keys: window(Page{Size: 3}, 7), total: 7, namedOffset: true}
		})
		items, total, err := c.SectionItemsPage(t.Context(), "2", 0, Page{Start: 4, Size: 3})
		if len(items) != 3 || total != 7 || err != nil {
			t.Fatalf("SectionItemsPage(Start 4) = %d items, total %d, err %v, want 3 items, 7 and no error", len(items), total, err)
		}
	})

	t.Run("rows from a nonzero offset ending past the count are refused", func(t *testing.T) {
		c, _ := newPageServer(t, func(Page) pageReply {
			return pageReply{keys: window(Page{Size: 3}, 7), total: 7}
		})
		items, total, err := c.SectionItemsPage(t.Context(), "2", 0, Page{Start: 5, Size: 3})
		if len(items) != 0 || total != 0 || err == nil {
			t.Fatalf("SectionItemsPage(Start 5) = %d items, total %d, err %v, want no item, 0 and an error", len(items), total, err)
		}
		if got, want := err.Error(), "plexapi: server ignored the page offset and sent 3 rows from 5 of 7"; got != want {
			t.Errorf("error = %q, want %q", got, want)
		}
	})
}

// A page holding more rows than the window asked for places none of them: a
// caller stepping by its own Size would re-read the rows past that window,
// which is why the walks refuse such an answer on this route too.
func TestSectionItemsPageOversizeAnswer(t *testing.T) {
	c, _ := newPageServer(t, func(Page) pageReply {
		return pageReply{keys: window(Page{Size: 3}, 100), total: 100}
	})
	items, total, err := c.SectionItemsPage(t.Context(), "2", 0, Page{Size: 1})
	if len(items) != 0 || total != 0 || err == nil {
		t.Fatalf("SectionItemsPage(Size 1) = %d items, total %d, err %v, want no item, 0 and an error", len(items), total, err)
	}
	if got, want := err.Error(), "plexapi: server ignored the page size and sent 3 rows for 1"; got != want {
		t.Errorf("error = %q, want %q", got, want)
	}
}

// One answer that finishes the listing leaves nothing to accumulate, so the
// row cap does not judge it; a listing that needs a second answer is held to
// the cap before that answer is asked for.
func TestSectionItemsAgainstTheRowCap(t *testing.T) {
	t.Run("one answer finishes the listing", func(t *testing.T) {
		c, ps := newPageServer(t, listing(50), WithMaxListRows(10))
		items, err := c.SectionItems(t.Context(), "2")
		if err != nil || len(items) != 50 {
			t.Fatalf("SectionItems = %d rows, err %v, want all 50 rows and no error", len(items), err)
		}
		if n := len(ps.recorded()); n != 1 {
			t.Errorf("requests = %d, want 1", n)
		}
	})
	t.Run("the listing needs a second answer", func(t *testing.T) {
		c, ps := newPageServer(t, func(p Page) pageReply {
			return pageReply{keys: window(Page{Start: p.Start, Size: 20}, 50), total: 50}
		}, WithMaxListRows(10))
		items, err := c.SectionItems(t.Context(), "2")
		if items != nil {
			t.Errorf("SectionItems = %d rows with an error, want none", len(items))
		}
		iw, ok := errors.AsType[*IncompleteReadError](err)
		if !ok {
			t.Fatalf("err = %v (%T), want *IncompleteReadError", err, err)
		}
		if iw.Stop != StopRowLimit || iw.Total != 50 || iw.Read != 20 || iw.Limit != 10 {
			t.Errorf("Stop, Total, Read, Limit = %v, %d, %d, %d, want %v, 50, 20 and 10",
				iw.Stop, iw.Total, iw.Read, iw.Limit, StopRowLimit)
		}
		if n := len(ps.recorded()); n != 1 {
			t.Errorf("requests = %d, want 1 (the cap ends the read before the next window)", n)
		}
	})
}

// StopNoTotal reaches a one-answer read, which has no earlier answer, and a
// walk that has one. The message states only the count it holds, and names
// rows only where the read handed some over.
func TestStopNoTotalMessageClaimsOnlyTheCountItHas(t *testing.T) {
	tests := []struct {
		name     string
		absent   string
		err      IncompleteReadError
		wantRows string
	}{
		{
			name:     "no earlier answer and no row",
			err:      IncompleteReadError{Method: "GET", Path: "/library/sections/2/all", Stop: StopNoTotal},
			wantRows: "a 0 there would say the section holds no item",
			absent:   "an earlier answer",
		},
		{
			name:     "no earlier answer, rows handed over",
			err:      IncompleteReadError{Method: "GET", Path: "/library/sections/2/all", Stop: StopNoTotal, Read: 2},
			wantRows: "its rows cannot be placed in a listing",
			absent:   "an earlier answer",
		},
		{
			name:     "an earlier answer counted rows",
			err:      IncompleteReadError{Method: "GET", Path: "/library/sections/2/all", Stop: StopNoTotal, Total: 6, Read: 2},
			wantRows: "the 6 rows an earlier answer counted",
			absent:   "the 0 rows",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := tt.err.Error()
			if !strings.Contains(msg, tt.wantRows) {
				t.Errorf("Error() = %q, want it to name %q", msg, tt.wantRows)
			}
			if strings.Contains(msg, tt.absent) {
				t.Errorf("Error() = %q, want it not to claim %q", msg, tt.absent)
			}
		})
	}
}

// StopBelowTotal's count can be an earlier answer's, so the message credits
// the read rather than the envelope that answered with no row.
func TestStopBelowTotalMessageCreditsTheReadNotTheAnswer(t *testing.T) {
	err := IncompleteReadError{Method: "GET", Path: "/library/sections/2/all", Stop: StopBelowTotal, Total: 6, Read: 3}
	msg := err.Error()
	if !strings.Contains(msg, "an answer of this read advertised 6") {
		t.Errorf("Error() = %q, want it to credit the read with the count 6", msg)
	}
	if strings.Contains(msg, "its envelope advertised") {
		t.Errorf("Error() = %q, want it not to credit the answering envelope", msg)
	}
}

// The row cap stops a read on the rows it held or on a count alone, and an
// advertised count delivered no row, so the message says which happened.
func TestStopRowLimitMessageSaysWhetherTheRowsArrived(t *testing.T) {
	tests := []struct {
		name   string
		absent string
		want   string
		err    IncompleteReadError
	}{
		{
			name:   "a count alone passed the cap",
			err:    IncompleteReadError{Method: "GET", Path: "/library/sections/2/all", Stop: StopRowLimit, Total: 50, Read: 3, Limit: 10},
			want:   "answers advertised more rows",
			absent: "held more rows",
		},
		{
			name:   "the rows read passed the cap",
			err:    IncompleteReadError{Method: "GET", Path: "/library/sections/2/all", Stop: StopRowLimit, Total: 9, Read: 4, Limit: 3},
			want:   "answers held more rows",
			absent: "advertised more rows",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := tt.err.Error()
			if !strings.Contains(msg, tt.want) {
				t.Errorf("Error() = %q, want it to say %q", msg, tt.want)
			}
			if strings.Contains(msg, tt.absent) {
				t.Errorf("Error() = %q, want it not to say %q", msg, tt.absent)
			}
		})
	}
}

// The unconfirmed window is the one stop that says nothing about the rows: a
// read that got them all cannot place them, so the message says which answer
// left the window unagreed and claims nothing about the listing. A first
// answer listing no row reaches the same stop with no row to place, so its
// message reports that nothing came over instead.
func TestStopWindowUnconfirmedMessageClaimsNothingAboutTheListing(t *testing.T) {
	t.Run("rows handed over", func(t *testing.T) {
		err := IncompleteReadError{Method: "GET", Path: "/library/sections/2/all", Stop: StopWindowUnconfirmed, Total: 100, Read: 50}
		msg := err.Error()
		for _, want := range []string{"first answer", "did not name the offset it asked for", "50 rows this read handed over", "never that the listing holds nothing more"} {
			if !strings.Contains(msg, want) {
				t.Errorf("Error() = %q, want it to say %q", msg, want)
			}
		}
	})
	t.Run("no row handed over", func(t *testing.T) {
		err := IncompleteReadError{Method: "GET", Path: "/status/sessions/history/all", Stop: StopWindowUnconfirmed}
		msg := err.Error()
		for _, want := range []string{"did not name the offset it asked for and listed no row", "no row came over", "no answer agreed which window the read was given", "never that the listing holds nothing more"} {
			if !strings.Contains(msg, want) {
				t.Errorf("Error() = %q, want it to say %q", msg, want)
			}
		}
		for _, unwanted := range []string{"rows this read handed over", "advertised"} {
			if strings.Contains(msg, unwanted) {
				t.Errorf("Error() = %q, want no %q: this read handed no row over", msg, unwanted)
			}
		}
	})
}

// An IncompleteReadError a consumer built itself carries no stop, and its
// message then renders the counts in the order the fields name them: rows got
// through, then rows expected. A stop this package has not named yet renders
// the same way, so adding one without its own arm is visible here.
func TestIncompleteReadErrorWithNoStopRendersBothCounts(t *testing.T) {
	tests := []struct {
		name string
		stop ReadStop
	}{
		{name: "no stop", stop: 0},
		{name: "past the last named stop", stop: ReadStop(8)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := &IncompleteReadError{Method: http.MethodGet, Path: "/library/sections/2/all", Stop: tt.stop, Read: 7, Total: 9}
			want := "plex GET /library/sections/2/all: the read stopped after 7 rows of 9"
			if got := err.Error(); got != want {
				t.Errorf("Error() = %q, want %q", got, want)
			}
		})
	}
}

// A consumer told to match Stop logs it too, so each stop renders its name
// and a value this package did not produce renders its number. The row at 8,
// the first value past the last named stop, is what makes an eighth stop
// added to the vocabulary visible here.
func TestReadStopStringNamesEveryStop(t *testing.T) {
	tests := []struct {
		stop ReadStop
		want string
	}{
		{stop: StopNoTotal, want: "StopNoTotal"},
		{stop: StopBelowTotal, want: "StopBelowTotal"},
		{stop: StopRowLimit, want: "StopRowLimit"},
		{stop: StopNoProgress, want: "StopNoProgress"},
		{stop: StopUnidentified, want: "StopUnidentified"},
		{stop: StopWindowUnconfirmed, want: "StopWindowUnconfirmed"},
		{stop: StopEndUnconfirmed, want: "StopEndUnconfirmed"},
		{stop: ReadStop(0), want: "ReadStop(0)"},
		{stop: ReadStop(8), want: "ReadStop(8)"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			if got := tt.stop.String(); got != tt.want {
				t.Errorf("ReadStop(%d).String() = %q, want %q", int(tt.stop), got, tt.want)
			}
		})
	}
}

// The history route names no row, so a page of it is evidence of no repeat
// whatever its rows hold: the walk reads past a run of rows no reader could
// tell apart, to the answer that lists no row, rather than calling it a
// server stuck at one window and dropping the rest. It claims no count
// there either, this route's totalSize judging none of its ends.
func TestHistoryWalkReadsPastRowsCollidingInOnePage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, _ := strconv.Atoi(r.URL.Query().Get("X-Plex-Container-Start"))
		rows := []string{}
		for k := start; k < start+2 && k < 5; k++ {
			if k < 4 { // one item, one account, one second, four plays
				rows = append(rows, `{"ratingKey":"7","accountID":1,"viewedAt":1700000000}`)
				continue
			}
			rows = append(rows, `{"ratingKey":"8","accountID":1,"viewedAt":1700000009}`)
		}
		fmt.Fprintf(w, `{"MediaContainer":{"totalSize":5,"size":%d,"Metadata":[%s]}}`, len(rows), strings.Join(rows, ","))
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, WithMaxAttempts(1))
	keys, errs := collectHistory(c.WalkHistory(t.Context(), 0, Page{Size: 2}, nil))
	if len(keys) != 5 {
		t.Fatalf("WalkHistory = %d entries, errors %v, want all 5 rows", len(keys), errs)
	}
	wantHistoryEnd(t, errs, 5)
}

// A listing that reshuffles between two requests can hand one row over twice
// and leave another unread while the offsets still reach the advertised
// count, and these pages send no sort. Reaching the count is therefore not
// enough: the read reports what it could not tell apart.
func TestWalkReachingTheCountWithARowTwiceIsIncomplete(t *testing.T) {
	pages := [][]string{{"a", "b", "c"}, {"c", "d", "e"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, _ := strconv.Atoi(r.URL.Query().Get("X-Plex-Container-Start"))
		rows := []string{}
		if i := start / 3; i < len(pages) {
			for _, k := range pages[i] {
				rows = append(rows, fmt.Sprintf(`{"ratingKey":"%s"}`, k))
			}
		}
		fmt.Fprintf(w, `{"MediaContainer":{"totalSize":6,"size":%d,"Metadata":[%s]}}`, len(rows), strings.Join(rows, ","))
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, WithMaxAttempts(1))
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
	if got, want := strings.Join(keys, ","), "a,b,c,c,d,e"; got != want || len(errs) != 1 {
		t.Fatalf("WalkSectionItems = %s, errors %v, want %s and one error", got, errs, want)
	}
	iw, ok := errors.AsType[*IncompleteReadError](errs[0])
	if !ok {
		t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
	}
	if iw.Stop != StopUnidentified || iw.Total != 6 || iw.Read != 6 {
		t.Errorf("Stop, Total, Read = %v, %d, %d, want %v, 6 and 6", iw.Stop, iw.Total, iw.Read, StopUnidentified)
	}
}

// A page repeating the one before it is evidence of a stuck server only where
// the read can tell that page's own rows apart. A server answering every
// window with two rows of one item repeats nothing it could prove, so the
// read reports the row it saw twice instead of a repeat it cannot stand on.
func TestWalkRepeatingAPageItCannotTellApartReportsUnidentified(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"MediaContainer":{"totalSize":4,"size":2,"Metadata":[{"ratingKey":"7"},{"ratingKey":"7"}]}}`)
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, WithMaxAttempts(1))
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 2}, nil))
	if got, want := strings.Join(keys, ","), "7,7,7,7"; got != want || len(errs) != 1 {
		t.Fatalf("WalkSectionItems = %s, errors %v, want %s and one error", got, errs, want)
	}
	iw, ok := errors.AsType[*IncompleteReadError](errs[0])
	if !ok {
		t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
	}
	if iw.Stop != StopUnidentified || iw.Total != 4 || iw.Read != 4 {
		t.Errorf("Stop, Total, Read = %v, %d, %d, want %v, 4 and 4", iw.Stop, iw.Total, iw.Read, StopUnidentified)
	}
}

// A listing no answer of which counts rows is read out page by page, and a
// row handed over twice there is the same evidence it is under a count: the
// server reshuffled its rows between two windows, so one row it holds was
// never handed over. The rule is one rule on both dialects.
func TestWalkUncountedWithARowTwiceIsIncomplete(t *testing.T) {
	pages := [][]string{{"a", "b", "c"}, {"c", "d", "e"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, _ := strconv.Atoi(r.URL.Query().Get("X-Plex-Container-Start"))
		rows := []string{}
		if i := start / 3; i < len(pages) {
			for _, k := range pages[i] {
				rows = append(rows, fmt.Sprintf(`{"ratingKey":%q}`, k))
			}
		}
		fmt.Fprintf(w, `{"MediaContainer":{"size":%d,"Metadata":[%s]}}`, len(rows), strings.Join(rows, ","))
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, WithMaxAttempts(1))
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}, nil))
	if got, want := strings.Join(keys, ","), "a,b,c,c,d,e"; got != want || len(errs) != 1 {
		t.Fatalf("WalkSectionItems = %s, errors %v, want %s and one error", got, errs, want)
	}
	iw, ok := errors.AsType[*IncompleteReadError](errs[0])
	if !ok {
		t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
	}
	if iw.Stop != StopUnidentified || iw.Total != 0 || iw.Read != 6 {
		t.Errorf("Stop, Total, Read = %v, %d, %d, want %v, 0 and 6: no answer counted rows", iw.Stop, iw.Total, iw.Read, StopUnidentified)
	}
}

// One answer holding an identity twice is that same evidence inside one
// window, so an uncounted read ends there rather than at the row it never
// got.
func TestWalkUncountedPageHoldingOneIdentityTwice(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"MediaContainer":{"size":2,"Metadata":[{"ratingKey":"a"},{"ratingKey":"a"}]}}`)
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, WithMaxAttempts(1))
	keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 2}, nil))
	if got, want := strings.Join(keys, ","), "a,a"; got != want || len(errs) != 1 {
		t.Fatalf("WalkSectionItems = %s, errors %v, want %s and one error", got, errs, want)
	}
	iw, ok := errors.AsType[*IncompleteReadError](errs[0])
	if !ok {
		t.Fatalf("error = %v (%T), want *IncompleteReadError", errs[0], errs[0])
	}
	if iw.Stop != StopUnidentified || iw.Read != 2 {
		t.Errorf("Stop, Read = %v, %d, want %v and 2", iw.Stop, iw.Read, StopUnidentified)
	}
}

// One identity arriving on two pages of a history read is evidence of
// nothing, those two pages differing elsewhere, so that walk reads on.
func TestWalkHistoryReadsOnWhenTwoPagesShareAnIdentity(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, _ := strconv.Atoi(r.URL.Query().Get("X-Plex-Container-Start"))
		switch start {
		case 0:
			fmt.Fprint(w, `{"MediaContainer":{"size":2,"Metadata":[{"ratingKey":"7","accountID":1,"viewedAt":1700000000},{"ratingKey":"8","accountID":1,"viewedAt":1700000001}]}}`)
		case 2:
			fmt.Fprint(w, `{"MediaContainer":{"size":2,"Metadata":[{"ratingKey":"7","accountID":1,"viewedAt":1700000000},{"ratingKey":"9","accountID":1,"viewedAt":1700000002}]}}`)
		default:
			fmt.Fprint(w, `{"MediaContainer":{"size":0,"Metadata":[]}}`)
		}
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, WithMaxAttempts(1))
	keys, errs := collectHistory(c.WalkHistory(t.Context(), 0, Page{Size: 2}, nil))
	if len(keys) != 4 {
		t.Fatalf("WalkHistory = %d rows, errors %v, want 4 rows", len(keys), errs)
	}
	wantHistoryEnd(t, errs, 4)
}

// No end of the history route is read from an identity, so a one-row window
// over two adjacent rows sharing one identity is read out in full: those two
// pages compare equal while the server is making progress through the
// listing, and a stop there would drop the rest of it.
func TestWalkHistoryReportsNoRepeatedPageStop(t *testing.T) {
	rows := []string{
		`{"ratingKey":"7","accountID":1,"viewedAt":1700000000}`,
		`{"ratingKey":"7","accountID":1,"viewedAt":1700000000}`,
		`{"ratingKey":"8","accountID":1,"viewedAt":1700000001}`,
		`{"ratingKey":"9","accountID":1,"viewedAt":1700000002}`,
		`{"ratingKey":"10","accountID":1,"viewedAt":1700000003}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, _ := strconv.Atoi(r.URL.Query().Get("X-Plex-Container-Start"))
		size, _ := strconv.Atoi(r.URL.Query().Get("X-Plex-Container-Size"))
		var window []string
		for k := start; k < start+size && k < len(rows); k++ {
			window = append(window, rows[k])
		}
		fmt.Fprintf(w, `{"MediaContainer":{"totalSize":%d,"size":%d,"Metadata":[%s]}}`, len(rows), len(window), strings.Join(window, ","))
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, WithMaxAttempts(1))
	keys, errs := collectHistory(c.WalkHistory(t.Context(), 0, Page{Size: 1}, nil))
	if len(keys) != len(rows) {
		t.Fatalf("WalkHistory = %d rows, errors %v, want all %d rows", len(keys), errs, len(rows))
	}
	wantHistoryEnd(t, errs, int64(len(rows)))
}

// The one message that points a reader at a row saturates its offset as the
// walk's own offset guard does, rather than naming a wrapped one or the
// page's own start, either of which points at another row.
func TestWalkNamesASaturatedOffsetForAnUnidentifiedRow(t *testing.T) {
	tests := []struct {
		name string
		bad  int
		want int
	}{
		{name: "offset placed", bad: 5, want: math.MaxInt - 5},
		{name: "offset saturated", bad: 15, want: math.MaxInt},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				rows := make([]string, 16)
				for i := range rows {
					rows[i] = fmt.Sprintf(`{"ratingKey":"%d"}`, i+1)
					if i == tt.bad {
						rows[i] = `{"viewedAt":1700000000}`
					}
				}
				fmt.Fprintf(w, `{"MediaContainer":{"totalSize":9223372036854775807,"size":%d,"Metadata":[%s]}}`, len(rows), strings.Join(rows, ","))
			}))
			t.Cleanup(srv.Close)
			c := newTestClient(t, srv, WithMaxAttempts(1))
			keys, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Start: math.MaxInt - 10, Size: 20}, nil))
			if len(keys) != 0 || len(errs) != 1 {
				t.Fatalf("WalkSectionItems = %d keys, errors %v, want no row and one error", len(keys), errs)
			}
			if want := fmt.Sprintf("plexapi: server sent a row with no identity at offset %d", tt.want); errs[0].Error() != want {
				t.Errorf("error = %q, want %q", errs[0], want)
			}
		})
	}
}

// StopUnidentified's message says what the read could not establish: the rows
// came over, the account of them did not, and no row is reported gone.
// The stop fires on a counted read that reached its count and on an
// uncounted one that handed a row over twice, so the message claims a count
// only where an answer gave one.
func TestStopUnidentifiedMessageReportsTheReadNotAnAbsence(t *testing.T) {
	tests := []struct {
		name string
		err  IncompleteReadError
		want []string
	}{
		{
			name: "counted",
			err:  IncompleteReadError{Method: "GET", Path: "/library/sections/2/all", Stop: StopUnidentified, Total: 6, Read: 6},
			want: []string{"reached the 6 rows they advertised", "6 rows handed over", "never that a row is gone"},
		},
		{
			name: "uncounted",
			err:  IncompleteReadError{Method: "GET", Path: "/library/sections/2/all", Stop: StopUnidentified, Read: 6},
			want: []string{"one of this read's 6 rows over twice", "never that a row is gone"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := tt.err.Error()
			for _, want := range tt.want {
				if !strings.Contains(msg, want) {
					t.Errorf("Error() = %q, want it to say %q", msg, want)
				}
			}
			if tt.err.Total == 0 && strings.Contains(msg, "advertised") {
				t.Errorf("Error() = %q, want no advertised count: no answer of that read gave one", msg)
			}
		})
	}
}

// The stop that ends a read whose route measures no count reports the rows it
// handed over and claims no advertised number, there being none to claim. A
// first answer reaches the same stop having handed none over, so its message
// names the absent field instead.
func TestStopEndUnconfirmedMessageClaimsNoCount(t *testing.T) {
	t.Run("after rows", func(t *testing.T) {
		err := IncompleteReadError{Method: "GET", Path: "/status/sessions/history/all", Stop: StopEndUnconfirmed, Read: 6}
		msg := err.Error()
		for _, want := range []string{"answered no row", "already handed rows over", "after 6 rows", "never that the rows it did not reach are gone"} {
			if !strings.Contains(msg, want) {
				t.Errorf("Error() = %q, want it to say %q", msg, want)
			}
		}
		for _, unwanted := range []string{"advertised", "totalSize"} {
			if strings.Contains(msg, unwanted) {
				t.Errorf("Error() = %q, want no %q: this read weighed no count", msg, unwanted)
			}
		}
	})
	t.Run("first answer", func(t *testing.T) {
		err := IncompleteReadError{Method: "GET", Path: "/library/sections/2/all", Stop: StopEndUnconfirmed}
		msg := err.Error()
		for _, want := range []string{"answered no row and no totalSize placing a row came with it", "the field absent or counting below zero", "nothing measured whether that listing holds nothing", "never that the listing is empty"} {
			if !strings.Contains(msg, want) {
				t.Errorf("Error() = %q, want it to say %q", msg, want)
			}
		}
		for _, unwanted := range []string{"already handed rows over", "advertised"} {
			if strings.Contains(msg, unwanted) {
				t.Errorf("Error() = %q, want no %q: this read handed no row over", msg, unwanted)
			}
		}
	})
}
