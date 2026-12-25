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

	"github.com/cplieger/go/outbound/httpclient"
	"github.com/cplieger/go/outbound/rest"
)

// pageServer answers one page per request from the test's function and keeps
// each request's query.
type pageServer struct {
	mu      sync.Mutex
	queries []string
}

// pageReply is one page. A status replaces the body, noTotal and noOffset leave
// out the field, and offset, if named is set, replaces the start asked for.
// nameless rows have neither a ratingKey nor a historyKey.
type pageReply struct {
	keys              []int
	total, offset     int64
	status            int
	noTotal, noOffset bool
	named, nameless   bool
}

func (p *pageServer) recorded() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.queries)
}

func newPageServer(t *testing.T, page func(Page) pageReply) (*Client, *pageServer) {
	t.Helper()
	ps := &pageServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ps.mu.Lock()
		ps.queries = append(ps.queries, r.URL.RawQuery)
		ps.mu.Unlock()
		start, errStart := strconv.Atoi(r.URL.Query().Get("X-Plex-Container-Start"))
		size, errSize := strconv.Atoi(r.URL.Query().Get("X-Plex-Container-Size"))
		if errStart != nil || errSize != nil {
			t.Errorf("no page asked for in %q", r.URL.RawQuery)
		}
		reply := page(Page{Start: start, Size: size})
		if reply.status != 0 {
			w.WriteHeader(reply.status)
			return
		}
		rows := make([]string, len(reply.keys))
		for i, k := range reply.keys {
			name := fmt.Sprintf(`"ratingKey":"%d","historyKey":"/status/sessions/history/%d",`, k, k)
			if reply.nameless {
				name = ""
			}
			rows[i] = fmt.Sprintf(`{%s"viewedAt":%d}`, name, k)
		}
		counts := fmt.Sprintf(`"size":%d,`, len(rows))
		if !reply.noTotal {
			counts += fmt.Sprintf(`"totalSize":%d,`, reply.total)
		}
		switch {
		case reply.noOffset:
		case reply.named:
			counts += fmt.Sprintf(`"offset":%d,`, reply.offset)
		default:
			counts += fmt.Sprintf(`"offset":%d,`, start)
		}
		fmt.Fprintf(w, `{"MediaContainer":{%s"Metadata":[%s]}}`, counts, strings.Join(rows, ","))
	}))
	t.Cleanup(srv.Close)
	return newTestClient(t, srv, httpclient.WithMaxAttempts(1)), ps
}

// span is the rows p selects from a list of n, named 0 to n-1.
func span(p Page, n int) []int {
	var keys []int
	for k := p.Start; k-p.Start < p.Size && k < n; k++ {
		keys = append(keys, k)
	}
	return keys
}

func rows(from, to int) []int { return span(Page{Start: from, Size: to - from}, to) }

func list(n int) func(Page) pageReply {
	return func(p Page) pageReply { return pageReply{keys: span(p, n), total: int64(n)} }
}

func always(r pageReply) func(Page) pageReply { return func(Page) pageReply { return r } }

// then answers the page at 0 with first and any later one with next.
func then(first pageReply, next func(Page) pageReply) func(Page) pageReply {
	return func(p Page) pageReply {
		if p.Start == 0 {
			return first
		}
		return next(p)
	}
}

// capped is a server that sends at most two rows of n at once.
func capped(n int, noTotal, noOffset bool) func(Page) pageReply {
	return func(p Page) pageReply {
		return pageReply{keys: span(Page{Start: p.Start, Size: 2}, n), total: int64(n), noTotal: noTotal, noOffset: noOffset}
	}
}

type walkCase struct {
	name     string
	reply    func(Page) pageReply
	page     Page
	maxRows  int64
	want     []int // the rows yielded
	requests int
	// At most one of these: an incomplete read, or an answer that is refused.
	stop IncompleteReadError
	flaw flaw
}

func (tc walkCase) check(t *testing.T, ps *pageServer, got []int, errs []error) {
	t.Helper()
	if !slices.Equal(got, tc.want) {
		t.Errorf("rows = %v, want %v", got, tc.want)
	}
	if n := len(ps.recorded()); n != tc.requests {
		t.Errorf("%d requests, want %d", n, tc.requests)
	}
	if tc.stop.Stop == 0 && tc.flaw == (flaw{}) {
		if len(errs) != 0 {
			t.Errorf("errors = %v, want none", errs)
		}
		return
	}
	if len(errs) != 1 {
		t.Fatalf("errors = %v, want one", errs)
	}
	stop, incomplete := errors.AsType[*IncompleteReadError](errs[0])
	answer, refused := errors.AsType[*rest.AnswerError](errs[0])
	switch {
	case tc.stop.Stop != 0 && (!incomplete || *stop != tc.stop):
		t.Errorf("error = %v, want %v", errs[0], &tc.stop)
	case tc.stop.Stop == 0 && (!refused || answer.Error() != tc.flaw.err().Error()):
		t.Errorf("error = %v, want %v", errs[0], tc.flaw.err())
	}
	if !strings.HasPrefix(errs[0].Error(), "GET /") || httpclient.IsTransient(errs[0]) {
		t.Errorf("error = %v, want it to name the route and to be final", errs[0])
	}
}

func stopped(s ReadStop, total, read int64) IncompleteReadError {
	return IncompleteReadError{Stop: s, Total: total, Read: read}
}

func collectItems(seq func(func(Item, error) bool)) (keys []int, errs []error) {
	for it, err := range seq {
		if err != nil {
			errs = append(errs, err)
			continue
		}
		k, err := strconv.Atoi(it.RatingKey)
		if err != nil {
			errs = append(errs, err)
		}
		keys = append(keys, k)
	}
	return keys, errs
}

func collectHistory(seq func(func(HistoryEntry, error) bool)) (keys []int, errs []error) {
	for e, err := range seq {
		if err != nil {
			errs = append(errs, err)
			continue
		}
		keys = append(keys, int(e.ViewedAt))
	}
	return keys, errs
}

// The ends of a walk through a section, whose rows have names and whose count
// is known to count them.
func TestWalkSectionItemsEnds(t *testing.T) {
	uncounted := func(n int) func(Page) pageReply {
		return func(p Page) pageReply { return pageReply{keys: span(p, n), noTotal: true} }
	}
	for _, tc := range []walkCase{
		{name: "pages in order", reply: list(7), page: Page{Size: 3}, want: rows(0, 7), requests: 3},
		{name: "from a start", reply: list(7), page: Page{Start: 3, Size: 2}, want: rows(3, 7), requests: 2},
		{name: "a server that caps its pages", reply: capped(5, false, false), page: Page{Size: 3}, want: rows(0, 5), requests: 3},
		{name: "rows added meanwhile", reply: then(pageReply{keys: rows(0, 3), total: 6}, list(8)), page: Page{Size: 3}, want: rows(0, 8), requests: 3},
		{name: "an empty section", reply: list(0), page: Page{Size: 3}, requests: 1},
		{name: "a start at the count", reply: list(5), page: Page{Start: 5, Size: 10}, requests: 1},

		// A page larger than asked for.
		{name: "all rows at once", reply: always(pageReply{keys: rows(0, 7), total: 7}), page: Page{Size: 3}, want: rows(0, 7), requests: 1},
		{name: "all rows from a start at once", reply: always(pageReply{keys: rows(3, 7), total: 7, offset: 3, named: true}), page: Page{Start: 3, Size: 2}, want: rows(3, 7), requests: 1},
		{name: "a first page too large and short of the count", reply: always(pageReply{keys: rows(0, 5), total: 10}), page: Page{Size: 3}, want: rows(0, 5), requests: 1, flaw: tooManyRows},
		{name: "a later page too large", reply: then(pageReply{keys: rows(0, 2), total: 10}, always(pageReply{keys: rows(0, 6), total: 10})), page: Page{Size: 2}, want: slices.Concat(rows(0, 2), rows(0, 6)), requests: 2, flaw: tooManyRows},
		{name: "a page too large without a count", reply: always(pageReply{keys: rows(0, 10), noTotal: true}), page: Page{Size: 3}, want: rows(0, 10), requests: 1, flaw: tooManyRows},

		// Rows from another offset: they end past the count.
		{name: "the whole list from a start", reply: always(pageReply{keys: rows(0, 7), total: 7}), page: Page{Start: 3, Size: 2}, requests: 1, flaw: otherRows},
		{name: "a count below the start", reply: always(pageReply{keys: rows(0, 3), total: 3}), page: Page{Start: 5, Size: 2}, requests: 1, flaw: otherRows},
		{name: "the whole list as the second page", reply: then(pageReply{keys: rows(0, 2), total: 7}, always(pageReply{keys: rows(0, 7), total: 7})), page: Page{Size: 2}, want: rows(0, 2), requests: 2, flaw: otherRows},

		// A count that contradicts the rows.
		{name: "more rows than counted", reply: always(pageReply{keys: rows(0, 8), total: 7}), page: Page{Size: 3}, requests: 1, flaw: wrongCount},
		{name: "a negative count without a row", reply: always(pageReply{total: -1}), page: Page{Size: 3}, requests: 1, flaw: wrongCount},
		{name: "the least count from a start", reply: always(pageReply{keys: rows(0, 2), total: math.MinInt64}), page: Page{Start: 1, Size: 1}, requests: 1, flaw: wrongCount},
		{name: "a row without a name", reply: always(pageReply{keys: rows(0, 3), total: 6, nameless: true}), page: Page{Size: 3}, requests: 1, flaw: namelessRow},

		// No row before the count is reached.
		{name: "no row from a start", reply: always(pageReply{total: 5}), page: Page{Start: 2, Size: 10}, requests: 1, stop: stopped(StopBelowTotal, 5, 0)},
		{name: "no row on the second page", reply: then(pageReply{keys: rows(0, 3), total: 10}, always(pageReply{total: 10})), page: Page{Size: 3}, want: rows(0, 3), requests: 2, stop: stopped(StopBelowTotal, 10, 3)},
		{name: "a later count of nothing", reply: then(pageReply{keys: rows(0, 3), total: 6}, always(pageReply{})), page: Page{Size: 3}, want: rows(0, 3), requests: 2, stop: stopped(StopBelowTotal, 6, 3)},
		{name: "a later empty answer without a count", reply: then(pageReply{keys: rows(0, 3), total: 6}, always(pageReply{noTotal: true})), page: Page{Size: 3}, want: rows(0, 3), requests: 2, stop: stopped(StopBelowTotal, 6, 3)},
		{name: "the largest count", reply: then(pageReply{keys: rows(0, 1), total: math.MaxInt64}, always(pageReply{total: math.MaxInt64})), page: Page{Size: 1}, maxRows: math.MaxInt64, want: rows(0, 1), requests: 2, stop: stopped(StopBelowTotal, math.MaxInt64, 1)},

		// No count at all, or not in every answer.
		{name: "no count", reply: uncounted(10), page: Page{Size: 3}, want: rows(0, 10), requests: 5, stop: stopped(StopEndUnconfirmed, 0, 10)},
		{name: "no count and short pages", reply: capped(6, true, false), page: Page{Size: 1000}, want: rows(0, 6), requests: 4, stop: stopped(StopEndUnconfirmed, 0, 6)},
		{name: "no count and no row", reply: uncounted(0), page: Page{Size: 3}, requests: 1, stop: stopped(StopEndUnconfirmed, 0, 0)},
		{name: "a count from the second page on", reply: then(pageReply{keys: rows(0, 10), noTotal: true}, list(100)), page: Page{Size: 10}, want: rows(0, 100), requests: 10},
		{name: "rows without a count after one", reply: then(pageReply{keys: rows(0, 3), total: 6}, always(pageReply{keys: rows(3, 5), noTotal: true})), page: Page{Size: 3}, want: rows(0, 5), requests: 2, stop: stopped(StopNoTotal, 6, 5)},
		{name: "rows without a count that reach it", reply: then(pageReply{keys: rows(0, 5), total: 10}, uncounted(10)), page: Page{Size: 5}, want: rows(0, 10), requests: 2},
		{name: "rows without a count that reach it, one twice", reply: then(pageReply{keys: rows(0, 5), total: 10}, always(pageReply{keys: []int{5, 6, 7, 8, 0}, noTotal: true})), page: Page{Size: 5}, want: []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 0}, requests: 2, stop: stopped(StopUnidentified, 10, 10)},

		// A page that repeats the one before it.
		{name: "the same page without a count", reply: always(pageReply{keys: rows(0, 3), noTotal: true}), page: Page{Size: 3}, want: []int{0, 1, 2, 0, 1, 2}, requests: 2, stop: stopped(StopNoProgress, 0, 6)},
		{name: "the same page", reply: always(pageReply{keys: rows(0, 3), total: 9}), page: Page{Size: 3}, want: []int{0, 1, 2, 0, 1, 2}, requests: 2, stop: stopped(StopNoProgress, 9, 6)},
		{name: "the same page with a higher count", reply: then(pageReply{keys: rows(0, 3), total: 10}, always(pageReply{keys: rows(0, 3), total: 20})), page: Page{Size: 3}, want: []int{0, 1, 2, 0, 1, 2}, requests: 2, stop: stopped(StopNoProgress, 20, 6)},
		{name: "the same page with the first count", reply: then(pageReply{keys: rows(0, 3), noTotal: true}, always(pageReply{keys: rows(0, 3), total: 500})), page: Page{Size: 3}, want: []int{0, 1, 2, 0, 1, 2}, requests: 2, stop: stopped(StopNoProgress, 500, 6)},

		// A row that comes twice: another one was skipped.
		{name: "a row twice", reply: then(pageReply{keys: rows(0, 3), total: 6}, always(pageReply{keys: rows(2, 5), total: 6})), page: Page{Size: 3}, want: []int{0, 1, 2, 2, 3, 4}, requests: 2, stop: stopped(StopUnidentified, 6, 6)},
		{name: "a row twice without a count", reply: then(pageReply{keys: rows(0, 3), noTotal: true}, always(pageReply{keys: rows(2, 5), noTotal: true})), page: Page{Size: 3}, want: []int{0, 1, 2, 2, 3, 4}, requests: 2, stop: stopped(StopUnidentified, 0, 6)},
		{name: "one page with a row twice, twice", reply: always(pageReply{keys: []int{7, 7}, total: 4}), page: Page{Size: 2}, want: []int{7, 7, 7, 7}, requests: 2, stop: stopped(StopUnidentified, 4, 4)},
		{name: "one page with a row twice without a count", reply: always(pageReply{keys: []int{7, 7}, noTotal: true}), page: Page{Size: 2}, want: []int{7, 7}, requests: 1, stop: stopped(StopUnidentified, 0, 2)},

		// A read that begins further on: the first answer has to name the offset.
		{name: "another offset named", reply: always(pageReply{keys: rows(0, 50), total: 100, named: true}), page: Page{Start: 50, Size: 50}, want: rows(0, 50), requests: 1, stop: stopped(StopWindowUnconfirmed, 100, 50)},
		{name: "no offset named", reply: always(pageReply{keys: rows(0, 50), total: 100, noOffset: true}), page: Page{Start: 50, Size: 50}, want: rows(0, 50), requests: 1, stop: stopped(StopWindowUnconfirmed, 100, 50)},
		{name: "no offset named and no row", reply: always(pageReply{total: 50, noOffset: true}), page: Page{Start: 50, Size: 50}, requests: 1, stop: stopped(StopWindowUnconfirmed, 50, 0)},
		{name: "the offset named only later", reply: func(p Page) pageReply {
			return pageReply{keys: span(p, 100), total: 100, offset: int64(p.Start), named: p.Start > 50, noOffset: p.Start == 50}
		}, page: Page{Start: 50, Size: 25}, want: rows(50, 100), requests: 2, stop: stopped(StopWindowUnconfirmed, 100, 50)},
		{name: "neither offset nor count", reply: always(pageReply{noTotal: true, noOffset: true}), page: Page{Start: 50, Size: 50}, requests: 1, stop: stopped(StopWindowUnconfirmed, 0, 0)},
		{name: "neither offset nor count, after rows", reply: capped(53, true, true), page: Page{Start: 50, Size: 2}, want: rows(50, 53), requests: 3, stop: stopped(StopWindowUnconfirmed, 0, 3)},
		{name: "the offset named but no count", reply: capped(53, true, false), page: Page{Start: 50, Size: 2}, want: rows(50, 53), requests: 3, stop: stopped(StopEndUnconfirmed, 0, 3)},
		{name: "no offset needed from 0", reply: func(p Page) pageReply { return pageReply{keys: span(p, 7), total: 7, noOffset: true} }, page: Page{Size: 3}, want: rows(0, 7), requests: 3},

		// The row limit, which stops only a read that would go on.
		{name: "a count past the limit", reply: list(50), page: Page{Size: 3}, maxRows: 10, want: rows(0, 3), requests: 1, stop: stopped(StopRowLimit, 50, 3)},
		{name: "rows past the limit", reply: uncounted(100), page: Page{Size: 3}, maxRows: 7, want: rows(0, 9), requests: 3, stop: stopped(StopRowLimit, 0, 9)},
		{name: "all rows at once past the limit", reply: always(pageReply{keys: rows(0, 50), total: 50}), page: Page{Size: 3}, maxRows: 10, want: rows(0, 50), requests: 1},
		{name: "one page past the limit", reply: list(51), page: Page{Size: 60}, maxRows: 50, want: rows(0, 51), requests: 1},
		{name: "the last rows within the limit", reply: list(100), page: Page{Start: 90, Size: 5}, maxRows: 10, want: rows(90, 100), requests: 2},

		// A list that grows as fast as it is read.
		{name: "growth in full pages", reply: then(pageReply{keys: rows(0, 3), total: 6}, func(p Page) pageReply {
			return pageReply{keys: span(p, p.Start+p.Size), total: int64(p.Start) + 100}
		}), page: Page{Size: 3}, want: rows(0, 9), requests: 3, flaw: endless},
		{name: "growth in short pages", reply: then(pageReply{keys: rows(0, 2), total: 6}, func(p Page) pageReply {
			return pageReply{keys: span(p, p.Start+2), total: int64(p.Start) + 100}
		}), page: Page{Size: 3}, want: rows(0, 10), requests: 5, flaw: endless},
		{name: "growth from a start", reply: func(p Page) pageReply {
			return pageReply{keys: span(p, p.Start+2), total: int64(p.Start) + 4}
		}, page: Page{Start: 6, Size: 2}, want: rows(6, 12), requests: 3, flaw: endless},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, ps := newPageServer(t, tc.reply)
			if tc.maxRows > 0 {
				c.MaxListRows = tc.maxRows
			}
			got, errs := collectItems(c.WalkSectionItems(t.Context(), "2", 0, tc.page))
			tc.check(t, ps, got, errs)
		})
	}
}

// The ends of a walk through the history: neither its count nor a name is
// trusted, so it reads on until an answer has no row.
func TestWalkHistoryEnds(t *testing.T) {
	stuck := func(nameless bool) func(Page) pageReply {
		return always(pageReply{keys: rows(0, 3), total: 9, nameless: nameless})
	}
	for _, tc := range []walkCase{
		{name: "rows and a count", reply: list(5), page: Page{Size: 2}, want: rows(0, 5), requests: 4, stop: stopped(StopEndUnconfirmed, 0, 5)},
		{name: "rows without a count", reply: func(p Page) pageReply { return pageReply{keys: span(p, 6), noTotal: true} }, page: Page{Size: 2}, want: rows(0, 6), requests: 4, stop: stopped(StopEndUnconfirmed, 0, 6)},
		{name: "rows without a name", reply: func(p Page) pageReply { return pageReply{keys: span(p, 6), total: 6, nameless: true} }, page: Page{Size: 3}, want: rows(0, 6), requests: 3, stop: stopped(StopEndUnconfirmed, 0, 6)},
		{name: "a count far above the rows", reply: then(pageReply{keys: rows(0, 2), total: 5000}, always(pageReply{total: 5000})), page: Page{Size: 2}, want: rows(0, 2), requests: 2, stop: stopped(StopEndUnconfirmed, 0, 2)},
		{name: "a count of each page", reply: func(p Page) pageReply { return pageReply{keys: span(p, 4), total: int64(len(span(p, 4)))} }, page: Page{Size: 2}, want: rows(0, 4), requests: 3, stop: stopped(StopEndUnconfirmed, 0, 4)},
		{name: "an empty answer without a count after rows", reply: then(pageReply{keys: rows(0, 2), total: 6}, always(pageReply{noTotal: true})), page: Page{Size: 2}, want: rows(0, 2), requests: 2, stop: stopped(StopEndUnconfirmed, 0, 2)},

		// Equal rows prove nothing here.
		{name: "the same page", reply: stuck(false), page: Page{Size: 3}, maxRows: 8, want: []int{0, 1, 2, 0, 1, 2, 0, 1, 2}, requests: 3, stop: stopped(StopRowLimit, 0, 9)},
		{name: "the same page without names", reply: stuck(true), page: Page{Size: 3}, maxRows: 8, want: []int{0, 1, 2, 0, 1, 2, 0, 1, 2}, requests: 3, stop: stopped(StopRowLimit, 0, 9)},
		{name: "a row on two pages", reply: then(pageReply{keys: []int{7, 8}, noTotal: true}, func(p Page) pageReply {
			if p.Start == 2 {
				return pageReply{keys: []int{7, 9}, noTotal: true}
			}
			return pageReply{noTotal: true}
		}), page: Page{Size: 2}, want: []int{7, 8, 7, 9}, requests: 3, stop: stopped(StopEndUnconfirmed, 0, 4)},
		{name: "equal pages before others", reply: func(p Page) pageReply {
			all := []int{7, 7, 8, 9}
			if p.Start >= len(all) {
				return pageReply{total: 4}
			}
			return pageReply{keys: all[p.Start : p.Start+1], total: 4}
		}, page: Page{Size: 1}, want: []int{7, 7, 8, 9}, requests: 5, stop: stopped(StopEndUnconfirmed, 0, 4)},

		// A first answer without a row ends well only if it says that it counted.
		{name: "nothing played", reply: list(0), page: Page{Size: 2}, requests: 1},
		{name: "nothing played in a longer history", reply: always(pageReply{total: 5}), page: Page{Size: 2}, requests: 1},
		{name: "no row and no count", reply: always(pageReply{noTotal: true}), page: Page{Size: 2}, requests: 1, stop: stopped(StopEndUnconfirmed, 0, 0)},
		{name: "no row and a negative count", reply: always(pageReply{total: -1}), page: Page{Size: 2}, requests: 1, stop: stopped(StopEndUnconfirmed, 0, 0)},
		{name: "a start that is named", reply: always(pageReply{total: 6, offset: 6, named: true}), page: Page{Start: 6, Size: 2}, requests: 1},
		{name: "a start that is not named", reply: always(pageReply{total: 6, noOffset: true}), page: Page{Start: 6, Size: 2}, requests: 1, stop: stopped(StopWindowUnconfirmed, 0, 0)},
		{name: "neither start nor count", reply: always(pageReply{noTotal: true, noOffset: true}), page: Page{Start: 6, Size: 2}, requests: 1, stop: stopped(StopWindowUnconfirmed, 0, 0)},
		{name: "neither start nor count, after rows", reply: capped(9, true, true), page: Page{Start: 6, Size: 2}, want: rows(6, 9), requests: 3, stop: stopped(StopWindowUnconfirmed, 0, 3)},

		// The next offset would not fit.
		{name: "the largest start", reply: always(pageReply{keys: []int{0}, total: math.MaxInt64}), page: Page{Start: math.MaxInt, Size: 1}, want: []int{0}, requests: 1, flaw: otherRows},
		{name: "the largest start without a count", reply: always(pageReply{keys: []int{0}, noTotal: true}), page: Page{Start: math.MaxInt, Size: 1}, want: []int{0}, requests: 1, flaw: otherRows},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, ps := newPageServer(t, tc.reply)
			if tc.maxRows > 0 {
				c.MaxListRows = tc.maxRows
			}
			got, errs := collectHistory(c.WalkHistory(t.Context(), 1700000000, tc.page))
			tc.check(t, ps, got, errs)
		})
	}
}

func TestWalkQueries(t *testing.T) {
	c, ps := newPageServer(t, list(3))
	collectItems(c.WalkSectionItems(t.Context(), "2", MetadataTypeEpisode, Page{Start: 1, Size: 1}))
	collectHistory(c.WalkHistory(t.Context(), 1700000000, Page{Start: 2, Size: 2}))
	want := []string{
		"X-Plex-Container-Size=1&X-Plex-Container-Start=1&includeGuids=1&type=4",
		"X-Plex-Container-Size=1&X-Plex-Container-Start=2&includeGuids=1&type=4",
		// One sort key, since Plex answers 400 to two here, and the filter's
		// comparator as it is, since Plex ignores an escaped one.
		"sort=viewedAt:asc&viewedAt>=1700000000&X-Plex-Container-Start=2&X-Plex-Container-Size=2",
		"sort=viewedAt:asc&viewedAt>=1700000000&X-Plex-Container-Start=3&X-Plex-Container-Size=2",
	}
	if got := ps.recorded(); !slices.Equal(got, want) {
		t.Errorf("queries = %q, want %q", got, want)
	}
}

func TestWalkYieldsAFailedRequestOnce(t *testing.T) {
	c, ps := newPageServer(t, func(p Page) pageReply {
		if p.Start == 6 {
			return pageReply{status: http.StatusBadGateway}
		}
		return pageReply{keys: span(p, 12), total: 12}
	})
	for name, walk := range map[string]func() ([]int, []error){
		"section": func() ([]int, []error) {
			return collectItems(c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}))
		},
		"history": func() ([]int, []error) { return collectHistory(c.WalkHistory(t.Context(), 0, Page{Size: 3})) },
	} {
		before := len(ps.recorded())
		keys, errs := walk()
		if len(keys) != 6 || len(errs) != 1 || statusOf(errs[0]) != http.StatusBadGateway || len(ps.recorded())-before != 3 {
			t.Errorf("%s: rows %v, errors %v; want 6 rows, one 502 and no request after it", name, keys, errs)
		}
	}
}

func TestWalkEndsWithItsContextOrReader(t *testing.T) {
	t.Run("the context ends between pages", func(t *testing.T) {
		c, ps := newPageServer(t, list(9))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		n := 0
		var errs []error
		for _, err := range c.WalkSectionItems(ctx, "2", 0, Page{Size: 3}) {
			if err != nil {
				errs = append(errs, err)
			} else if n++; n == 3 {
				cancel()
			}
		}
		if n != 3 || len(errs) != 1 || !errors.Is(errs[0], context.Canceled) || len(ps.recorded()) != 1 {
			t.Errorf("%d rows, errors %v, %d requests; want 3, context.Canceled and 1", n, errs, len(ps.recorded()))
		}
	})
	t.Run("the reader stops", func(t *testing.T) {
		c, ps := newPageServer(t, list(9))
		for range c.WalkSectionItems(t.Context(), "2", 0, Page{Size: 3}) {
			break
		}
		if n := len(ps.recorded()); n != 1 {
			t.Errorf("%d requests, want 1", n)
		}
	})
}

func TestWalkRefusesArgumentsUnsent(t *testing.T) {
	c, ps := newPageServer(t, list(3))
	for _, page := range []Page{{}, {Start: -1, Size: 3}, {Size: -1}} {
		_, items := collectItems(c.WalkSectionItems(t.Context(), "2", 0, page))
		_, plays := collectHistory(c.WalkHistory(t.Context(), 0, page))
		for _, errs := range [][]error{items, plays} {
			if len(errs) != 1 || !errors.Is(errs[0], ErrArgument) {
				t.Errorf("page %+v: %v, want ErrArgument once", page, errs)
			}
		}
	}
	if _, errs := collectItems(c.WalkSectionItems(t.Context(), "../2", 0, Page{Size: 3})); len(errs) != 1 || !errors.Is(errs[0], ErrArgument) {
		t.Errorf("section ../2: %v, want ErrArgument once", errs)
	}
	if n := len(ps.recorded()); n != 0 {
		t.Errorf("%d requests, want none", n)
	}
}

func TestSectionItemsGivesAllOrNone(t *testing.T) {
	c, _ := newPageServer(t, list(listingRows+1))
	if items, err := c.SectionItems(t.Context(), "2"); err != nil || len(items) != listingRows+1 {
		t.Errorf("SectionItems = %d items, %v; want both pages", len(items), err)
	}
	c, _ = newPageServer(t, then(pageReply{keys: rows(0, 3), total: 6}, always(pageReply{total: 6})))
	items, err := c.SectionItems(t.Context(), "2")
	if stop, ok := errors.AsType[*IncompleteReadError](err); items != nil || !ok || *stop != stopped(StopBelowTotal, 6, 3) {
		t.Errorf("SectionItems = %d items, %v; want none and StopBelowTotal", len(items), err)
	}
}

func TestReadStopNamesEveryStop(t *testing.T) {
	texts := map[string]bool{ReadStop(0).String(): true}
	for s := StopNoTotal; s <= StopEndUnconfirmed; s++ {
		if texts[s.String()] {
			t.Errorf("stop %d has no text of its own: %s", int(s), s)
		}
		texts[s.String()] = true
	}
	err := stopped(StopRowLimit, 50, 3)
	if got, want := err.Error(), "the list may lack rows: it has more rows than MaxListRows (3 read, 50 counted)"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}
