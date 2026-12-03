package plexapi

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"math"
	"net/http"
)

// listedPage is one answered page of a walk: its rows, the row count its
// envelope advertised (nil when it carried no totalSize) and the request path
// that got it, which names the answer in an *IncompleteReadError. A fetch that
// fails still carries the path of the request it sent.
type listedPage[T any] struct {
	path  string
	total *int64
	rows  []T
}

// walkPages yields every row of an offset-paged listing from page.Start,
// page.Size rows per request, one in flight, calling a non-nil wait before
// each. advanceCounted and advanceUncounted own where it ends and whether
// that end is complete; a failed request or wait ends it plainly.
func walkPages[T any](ctx context.Context, page Page, wait func(context.Context) error, fetch func(ctx context.Context, page Page) (listedPage[T], error)) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		if err := page.validate(); err != nil {
			var zero T
			yield(zero, err)
			return
		}
		p := pager{next: page, wait: wait}
		for walkPage(ctx, &p, fetch, yield) {
		}
	}
}

func walkPage[T any](ctx context.Context, p *pager, fetch func(ctx context.Context, page Page) (listedPage[T], error), yield func(T, error) bool) bool {
	var zero T
	if p.wait != nil {
		if err := p.wait(ctx); err != nil {
			yield(zero, err)
			return false
		}
	}
	got, err := fetch(ctx, p.next)
	if got.path != "" {
		p.path = got.path
	}
	if err == nil {
		err = p.offsetIgnored(len(got.rows), got.total)
	}
	if err != nil {
		yield(zero, err)
		return false
	}
	for _, r := range got.rows {
		if !yield(r, nil) {
			return false
		}
	}
	done, err := p.advance(len(got.rows), got.total)
	if err != nil {
		yield(zero, err)
	}
	return !done
}

type pager struct {
	wait                 func(context.Context) error
	path                 string
	next                 Page
	pages, read, maxRows int64
	// lastTotal is the row count the walk's most recent answer carrying a
	// totalSize advertised, and sawTotal whether any answer carried one. An
	// answer that carries none is read against them, so a walk cannot end
	// complete below a count one of its own answers stated.
	lastTotal int64
	sawTotal  bool
}

// offsetIgnored reports a page from a nonzero offset that holds more rows than
// asked and ends past total: its rows are not the requested window. It
// compares against total-start so the sum cannot overflow, and judges nothing
// about an answer carrying no total, which advance ends the walk on.
func (p *pager) offsetIgnored(n int, total *int64) error {
	start := int64(p.next.Start)
	if total == nil || start == 0 || n <= p.next.Size {
		return nil
	}
	if *total < start || int64(n) > *total-start {
		return fmt.Errorf("plexapi: server ignored the page offset and sent %d rows from %d of %d", n, start, *total)
	}
	return nil
}

// advance reports whether the walk has ended after a page of n rows whose
// envelope advertised total rows, nil when it carried no totalSize; the error
// says why an ended walk is incomplete.
func (p *pager) advance(n int, total *int64) (bool, error) {
	if n > math.MaxInt-p.next.Start {
		return true, fmt.Errorf("plexapi: page offset overflows past %d", p.next.Start)
	}
	if total == nil {
		return p.advanceUncounted(n)
	}
	return p.advanceCounted(n, *total)
}

// advanceUncounted ends the walk after an answer that carried no totalSize.
func (p *pager) advanceUncounted(n int) (bool, error) {
	if p.sawTotal {
		// Such an answer places neither its own rows nor the rows an earlier
		// answer counted and did not deliver.
		if n > 0 {
			return true, &IncompleteReadError{Method: http.MethodGet, Path: p.path, Stop: StopNoTotal, Read: p.read + int64(n)}
		}
		if p.read < p.lastTotal {
			return true, &IncompleteReadError{Method: http.MethodGet, Path: p.path, Stop: StopBelowTotal, Total: p.lastTotal, Read: p.read}
		}
		return true, nil
	}
	// With no count to read its rows against, the walk pages on while an
	// answer fills the window asked for. An answer wider than the window ends
	// it plainly: a server ignoring the window would otherwise answer every
	// offset with the same rows forever.
	switch {
	case n > p.next.Size:
		return true, fmt.Errorf("plexapi: server ignored the page size and sent %d rows for %d", n, p.next.Size)
	case n < p.next.Size:
		return true, nil
	}
	p.step(n)
	return false, nil
}

// advanceCounted ends the walk after an answer advertising total rows, against
// that count and the growth bound the first one set.
func (p *pager) advanceCounted(n int, total int64) (bool, error) {
	p.lastTotal, p.sawTotal = total, true
	end := p.next.Start + n
	if p.pages == 0 {
		if n > p.next.Size {
			if int64(end) < total {
				return true, fmt.Errorf("plexapi: server ignored paging and sent rows %d to %d of %d", p.next.Start, end, total)
			}
			return true, nil
		}
		p.maxRows = rowLimit(total, p.next.Size)
	}
	p.step(n)
	switch {
	case int64(end) >= total:
		return true, nil
	case n == 0:
		return true, &IncompleteReadError{Method: http.MethodGet, Path: p.path, Stop: StopBelowTotal, Total: total, Read: p.read}
	case p.read >= p.maxRows:
		return true, fmt.Errorf("plexapi: listing still growing after %d rows in %d pages (offset %d of %d)", p.read, p.pages, end, total)
	}
	return false, nil
}

// step moves the cursor past a page of n rows the walk has read.
func (p *pager) step(n int) {
	p.pages++
	p.read += int64(n)
	p.next.Start += n
}

// rowLimit ends a walk whose total keeps growing: total + size rows read,
// saturating at math.MaxInt64. It counts rows, not requests, so a server
// capping pages below size is still read in full; with full pages it allows
// ceil(total/size)+1 requests.
func rowLimit(total int64, size int) int64 {
	if total > math.MaxInt64-int64(size) {
		return math.MaxInt64
	}
	return total + int64(size)
}

// walkUpdated walks a listing that fetch filters to rows updated at or after
// a bound, ascending by UpdatedAt, reading every page from offset 0 with room
// for size new rows and yielding at most size of them. It never skips by
// offset: a row is new unless it sits at the bound with a key already yielded
// there, so a row that moves, goes or arrives mid-walk cannot hide an unread
// one. tieLimit caps the rows one bound may hold, since each of them grows the
// next request; a bound holding more ends the walk on *TieOverflowError.
func walkUpdated(ctx context.Context, sinceUnix int64, size int, tieLimit int64, wait func(context.Context) error, fetch func(ctx context.Context, since int64, size int) (listedPage[Item], error)) iter.Seq2[Item, error] {
	return func(yield func(Item, error) bool) {
		if size <= 0 {
			yield(Item{}, fmt.Errorf("invalid page size %d", size))
			return
		}
		w := updatedWalk{bound: sinceUnix, size: size, limit: tieLimit, seen: map[string]struct{}{}}
		for w.step(ctx, wait, fetch, yield) {
		}
	}
}

// updatedWalk is walkUpdated's cursor. Invariant: every row updated before
// bound has been yielded, and seen holds the keys yielded at bound itself;
// a seen key that leaves bound costs one row of room, never a skipped row.
// bound and seen come only from the consumed prefix of a page (take): taking
// them from rows past it would count an unyielded row as read.
type updatedWalk struct {
	seen          map[string]struct{}
	path          string
	bound         int64
	read, maxRows int64
	limit         int64
	size          int
	started       bool
}

func (w *updatedWalk) want() int {
	if w.size > math.MaxInt-len(w.seen) {
		return math.MaxInt
	}
	return len(w.seen) + w.size
}

func (w *updatedWalk) step(ctx context.Context, wait func(context.Context) error, fetch func(ctx context.Context, since int64, size int) (listedPage[Item], error), yield func(Item, error) bool) bool {
	if int64(len(w.seen)) > w.limit {
		yield(Item{}, w.tieOverflow(nil))
		return false
	}
	if wait != nil {
		if err := wait(ctx); err != nil {
			yield(Item{}, err)
			return false
		}
	}
	want := w.want()
	got, err := fetch(ctx, w.bound, want)
	if got.path != "" {
		w.path = got.path
	}
	if err == nil {
		err = w.check(got.rows, want, got.total)
	}
	if err != nil {
		yield(Item{}, w.inTie(err))
		return false
	}
	if got.total == nil {
		// check admits one totalless answer, the walk's first listing no row:
		// this server lists nothing at or after the bound.
		return false
	}
	total := *got.total
	used, fresh := w.take(got.rows)
	for i := range fresh {
		if !yield(fresh[i], nil) {
			return false
		}
	}
	if used == len(got.rows) && int64(used) >= total {
		return false
	}
	if err := w.advance(got.rows[:used], fresh, total); err != nil {
		yield(Item{}, err)
		return false
	}
	return true
}

func (w *updatedWalk) check(rows []Item, want int, total *int64) error {
	n := len(rows)
	if total == nil {
		// Only the walk's own first answer can list no row under no totalSize
		// and mean it: later ones carry updatedAt>= a bound a yielded row set,
		// so that row is itself at or after the bound.
		if n == 0 && !w.started {
			return nil
		}
		return &IncompleteReadError{Method: http.MethodGet, Path: w.path, Stop: StopNoTotal, Read: w.read}
	}
	switch {
	case n > want:
		return fmt.Errorf("plexapi: server ignored the page size and sent %d rows for %d", n, want)
	case int64(n) > *total:
		return fmt.Errorf("plexapi: server sent %d rows of a listing of %d (totalSize wrong)", n, *total)
	case n == 0 && *total > 0:
		return &IncompleteReadError{Method: http.MethodGet, Path: w.path, Stop: StopBelowTotal, Total: *total, Read: w.read}
	}
	keys := make(map[string]struct{}, n)
	prev := w.bound
	for i := range rows {
		it := &rows[i]
		if it.RatingKey == "" {
			return fmt.Errorf("plexapi: server sent an item updated at %d with no ratingKey", it.UpdatedAt)
		}
		if _, dup := keys[it.RatingKey]; dup {
			return fmt.Errorf("plexapi: server sent ratingKey %s twice in one answer", it.RatingKey)
		}
		keys[it.RatingKey] = struct{}{}
		switch u := it.UpdatedAt; {
		case i == 0 && u < prev:
			return fmt.Errorf("plexapi: server ignored the updatedAt filter: item %s updated at %d is below %d", it.RatingKey, u, prev)
		case u < prev:
			return fmt.Errorf("plexapi: server ignored the updatedAt sort: item %s updated at %d follows %d, out of order", it.RatingKey, u, prev)
		default:
			prev = u
		}
	}
	return nil
}

// inTie reports an over-cap answer read inside a tie as the tie error: the
// request that got it grew by every row already read at the bound, so what
// the answer outgrew is that second and not the listing. Outside a tie the
// class stands, since the caller's lever there is the read cap.
func (w *updatedWalk) inTie(err error) error {
	if len(w.seen) == 0 {
		return err
	}
	if _, ok := errors.AsType[*ResponseTooLargeError](err); !ok {
		return err
	}
	return w.tieOverflow(err)
}

// tieOverflow builds the tie error, carrying cause when an answer the read cap
// refused is what stopped the walk rather than the row limit itself.
func (w *updatedWalk) tieOverflow(cause error) *TieOverflowError {
	return &TieOverflowError{
		Method: http.MethodGet,
		Path:   w.path,
		Bound:  w.bound,
		Rows:   int64(len(w.seen)),
		Limit:  w.limit,
		Cause:  cause,
	}
}

func (w *updatedWalk) take(rows []Item) (used int, fresh []Item) {
	fresh = make([]Item, 0, min(len(rows), w.size))
	for i := range rows {
		if _, ok := w.seen[rows[i].RatingKey]; ok && rows[i].UpdatedAt == w.bound {
			continue
		}
		if fresh = append(fresh, rows[i]); len(fresh) == w.size {
			return i + 1, fresh
		}
	}
	return len(rows), fresh
}

func (w *updatedWalk) advance(consumed, fresh []Item, total int64) error {
	if !w.started {
		w.maxRows = rowLimit(total, w.size)
		w.started = true
	}
	w.read += int64(len(fresh))
	switch {
	case len(fresh) == 0:
		return fmt.Errorf("plexapi: server sent no unread row updated at or after %d (%d rows of %d, all read)", w.bound, len(consumed), total)
	case w.read >= w.maxRows:
		return fmt.Errorf("plexapi: updated-since listing still growing after %d rows (%d at or after %d)", w.read, total, w.bound)
	}
	if last := consumed[len(consumed)-1].UpdatedAt; last != w.bound {
		w.bound = last
		clear(w.seen)
	}
	for i := range fresh {
		if fresh[i].UpdatedAt == w.bound {
			w.seen[fresh[i].RatingKey] = struct{}{}
		}
	}
	return nil
}
