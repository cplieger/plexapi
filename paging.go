package plexapi

import (
	"context"
	"iter"
	"math"
	"slices"

	"github.com/cplieger/go/outbound/rest"
)

// Page is where a paged read starts and how much it asks for at once: Start is
// the offset of the first row and Size the rows per request, more than 0.
type Page struct {
	Start int
	Size  int
}

func (p Page) check() error {
	if p.Start < 0 || p.Size <= 0 {
		return refuse("the page", "must start at 0 or above and have a size above 0")
	}
	return nil
}

// answered is one page. total and offset are nil where the answer had none.
type answered[T any] struct {
	total, offset *int64
	rows          []T
	keys          []string // each row's own name, in the order of rows
}

// walk is one paged list.
type walk[T any] struct {
	fetch   func(context.Context, Page) (answered[T], error)
	request rest.Request // what its errors name
	page    Page
	maxRows int64
	// keyed is a list whose rows each have a name of their own and whose count
	// is known to count them. Without it neither is trusted.
	keyed bool
}

// all yields every row from the page's start, with one request at a time.
func (w walk[T]) all(ctx context.Context) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		p := pager{next: w.page, start: int64(w.page.Start), maxRows: w.maxRows, keyed: w.keyed}
		done, err := false, w.page.check()
		for !done && err == nil {
			done, err = w.next(ctx, &p, yield)
		}
		if err != nil {
			var none T
			yield(none, err)
		}
	}
}

// next reads one page. It is done, too, when the reader stops.
func (w walk[T]) next(ctx context.Context, p *pager, yield func(T, error) bool) (done bool, err error) {
	got, err := w.fetch(ctx, p.next)
	if err != nil {
		return true, err
	}
	n, total := len(got.rows), p.look(got.total, got.offset)
	if err = p.check(n, got.keys, total); err != nil {
		return true, at(w.request, err)
	}
	for _, row := range got.rows {
		if !yield(row, nil) {
			return true, nil
		}
	}
	if done, err = p.advance(n, got.keys, total); err != nil {
		return true, at(w.request, err)
	}
	return done, nil
}

// pager decides after each page whether the read goes on, is complete, or may
// lack rows (docs/walks.md).
type pager struct {
	seen map[string]struct{} // the keys yielded
	last []string            // the keys of the page before
	next Page
	// counted is the highest count any answer gave, so no later answer ends the
	// read below it.
	counted            int64
	start, maxRows     int64
	pages, read, bound int64
	keyed              bool
	// Of the first answer: it named the offset asked for, and it had a count.
	// A later one cannot settle either.
	named, sized bool
}

// look notes what the first answer says of itself and returns the count to judge
// by, nil where there is none to trust.
func (p *pager) look(total, offset *int64) *int64 {
	if p.pages == 0 {
		p.named = offset != nil && *offset == p.start
		p.sized = total != nil && *total >= 0
	}
	if !p.keyed {
		return nil
	}
	return total
}

// check refuses a page that contradicts itself, before a row of it is yielded.
func (p *pager) check(n int, keys []string, total *int64) error {
	switch {
	case slices.Contains(keys, ""):
		return namelessRow.err()
	case total == nil:
		return nil
	case int64(n) > *total:
		return wrongCount.err()
	case p.next.Start > 0 && n > 0 && int64(n) > *total-int64(p.next.Start):
		return otherRows.err() // they end past the count
	}
	return nil
}

func (p *pager) advance(n int, keys []string, total *int64) (done bool, err error) {
	if n > math.MaxInt-p.next.Start {
		return true, otherRows.err()
	}
	if p.pages > 0 && n > p.next.Size {
		return true, tooManyRows.err()
	}
	if total != nil {
		p.counted = max(p.counted, *total)
	}
	if len(keys) > 0 && slices.Equal(keys, p.last) && distinct(keys) {
		p.read += int64(n)
		return true, p.stop(StopNoProgress)
	}
	p.last = keys
	twice := p.remember(keys)
	if total == nil {
		return p.uncounted(n, twice)
	}
	return p.weighed(n)
}

func distinct(keys []string) bool {
	return len(slices.Compact(slices.Sorted(slices.Values(keys)))) == len(keys)
}

// remember reports whether one of keys came before.
func (p *pager) remember(keys []string) (twice bool) {
	if p.seen == nil {
		p.seen = make(map[string]struct{}, len(keys))
	}
	before := len(p.seen)
	for _, k := range keys {
		p.seen[k] = struct{}{}
	}
	return len(p.seen)-before < len(keys)
}

// weighed goes on after an answer with a count.
func (p *pager) weighed(n int) (bool, error) {
	end := int64(p.next.Start + n)
	if n > p.next.Size && end < p.counted {
		return true, tooManyRows.err()
	}
	if p.bound == 0 {
		// A list that grows as it is read ends one page after its first count.
		p.bound = p.counted - p.start + min(int64(p.next.Size), math.MaxInt64-p.counted)
	}
	p.step(n)
	switch {
	case end >= p.counted:
		return true, p.complete()
	case n == 0:
		return true, p.stop(StopBelowTotal)
	case p.read >= p.bound:
		return true, endless.err()
	}
	return p.capped()
}

// uncounted goes on after an answer without one. A short page is then a server
// that caps its pages, and only an answer without rows is an end.
func (p *pager) uncounted(n int, twice bool) (bool, error) {
	end := int64(p.next.Start + n)
	switch {
	case p.counted > 0 && end >= p.counted: // an earlier count is reached
		p.step(n)
		return true, p.complete()
	case p.counted > 0 && n > 0:
		p.read += int64(n)
		return true, p.stop(StopNoTotal)
	case p.counted > 0:
		return true, p.stop(StopBelowTotal)
	case n > p.next.Size:
		return true, tooManyRows.err()
	case n == 0:
		return true, p.empty()
	}
	p.step(n)
	if twice {
		return true, p.stop(StopUnidentified)
	}
	return p.capped()
}

func (p *pager) step(n int) {
	p.pages++
	p.read += int64(n)
	p.next.Start += n
}

// complete is a read that reached the count. If a row came twice on the way,
// another one was skipped.
func (p *pager) complete() error {
	if int64(len(p.seen)) < p.counted-p.start {
		return p.stop(StopUnidentified)
	}
	return p.window()
}

// empty is an answer without rows and without a count to weigh: the end only if
// it is the first and says itself that it counted.
func (p *pager) empty() error {
	if err := p.window(); err != nil {
		return err
	}
	if p.pages > 0 || !p.sized {
		return p.stop(StopEndUnconfirmed)
	}
	return nil
}

// window doubts a read that began further on when nothing says that the server
// began there too.
func (p *pager) window() error {
	if p.start > 0 && !p.named {
		return p.stop(StopWindowUnconfirmed)
	}
	return nil
}

// capped goes on unless the read has, or is told to expect, too many rows.
func (p *pager) capped() (bool, error) {
	if p.read > p.maxRows || p.counted-p.start > p.maxRows {
		return true, p.stop(StopRowLimit)
	}
	return false, nil
}

func (p *pager) stop(s ReadStop) error {
	return &IncompleteReadError{Stop: s, Total: p.counted, Read: p.read}
}
