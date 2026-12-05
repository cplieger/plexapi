package plexapi

import (
	"context"
	"fmt"
	"iter"
	"math"
	"net/http"
	"slices"
)

// listedPage is one answered page of a walk: its rows, the row count its
// envelope advertised (nil when it carried no totalSize) and the route the
// request went to, which names the answer in an *IncompleteReadError.
// requestRoute strips the query, so every request of one walk carries the
// same route.
type listedPage[T any] struct {
	route string
	total *int64
	rows  []T
}

// listWalk is one offset-paged read: where it starts and how wide its
// requests are (page), the rows one read may hold (rowCap), the row identity
// that lets a repeated page be recognised (key), a wait called before each
// request and the fetch that sends it.
type listWalk[T any] struct {
	key    func(T) string
	wait   func(context.Context) error
	fetch  func(ctx context.Context, page Page) (listedPage[T], error)
	page   Page
	rowCap int64
}

// walkPages yields every row of an offset-paged listing from page.Start,
// page.Size rows per request, one in flight, calling a non-nil wait before
// each. advanceCounted and advanceUncounted own where it ends and whether
// that end is complete; a failed request or wait ends it plainly.
func walkPages[T any](ctx context.Context, w listWalk[T]) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		if err := w.page.validate(); err != nil {
			var zero T
			yield(zero, err)
			return
		}
		p := pager{next: w.page, wait: w.wait, start: int64(w.page.Start), rowCap: w.rowCap}
		for walkPage(ctx, &p, w, yield) {
		}
	}
}

func walkPage[T any](ctx context.Context, p *pager, w listWalk[T], yield func(T, error) bool) bool {
	var zero T
	if p.wait != nil {
		if err := p.wait(ctx); err != nil {
			yield(zero, err)
			return false
		}
	}
	got, err := w.fetch(ctx, p.next)
	p.route = got.route
	keys := rowKeys(got.rows, w.key)
	if err == nil {
		err = p.checkAnswer(keys, got.total)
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
	done, err := p.advance(len(got.rows), got.total, keys)
	if err != nil {
		yield(zero, err)
	}
	return !done
}

// rowKeys is the page's rows by identity, nil for a page holding no row:
// slices.Equal(nil, nil) is true, so a page with no row must not be compared
// with the page before it. checkAnswer refuses a page whose rows are not all
// identified, so every key a compared page holds names a row.
func rowKeys[T any](rows []T, key func(T) string) []string {
	if len(rows) == 0 {
		return nil
	}
	keys := make([]string, 0, len(rows))
	for i := range rows {
		keys = append(keys, key(rows[i]))
	}
	return keys
}

type pager struct {
	wait                 func(context.Context) error
	route                string
	prevKeys             []string
	next                 Page
	pages, read, maxRows int64
	// lastTotal is the highest row count any answer of the walk advertised,
	// and sawTotal whether any answer carried one. Every end is judged
	// against it, so no later answer, counting fewer rows or none, can end a
	// walk complete below a count one of its own answers stated.
	lastTotal int64
	// start is the origin page's offset, the rows before the read's own
	// window, which capped subtracts from a count covering the whole listing.
	start    int64
	rowCap   int64
	sawTotal bool
}

// checkAnswer refuses an answer whose own numbers contradict the listing it
// says it is part of, or whose rows cannot all be identified, before any of
// its rows is yielded. The repeated-page stop rests on the identity half, a
// page holding an unnamed row being one no comparison can recognise.
func (p *pager) checkAnswer(keys []string, total *int64) error {
	if i := slices.Index(keys, ""); i >= 0 {
		return fmt.Errorf("plexapi: server sent a row with no identity at offset %d", p.next.Start+i)
	}
	if total == nil {
		return nil
	}
	n := len(keys)
	if int64(n) > *total {
		return rowsPastTotal(n, *total)
	}
	return p.offsetIgnored(n, *total)
}

// rowsPastTotal is the wire fault of an answer listing more rows than the
// count its envelope carries, which every negative count is: the two numbers
// contradict each other, so neither can place the rows. The paged reads and
// the one-shot ones share it, the fault being one class.
func rowsPastTotal(n int, total int64) error {
	return fmt.Errorf("plexapi: server sent %d rows of a listing of %d (totalSize wrong)", n, total)
}

// offsetIgnored reports a page from a nonzero offset whose rows end past
// total: they are not the window that offset asked for, whether or not the
// page holds more rows than asked. A rowless answer is exempt, being how a
// listing that shrank below the offset answers. It compares against
// total-start so the sum cannot overflow.
func (p *pager) offsetIgnored(n int, total int64) error {
	start := int64(p.next.Start)
	if start == 0 || n == 0 {
		return nil
	}
	if int64(n) > total-start {
		return fmt.Errorf("plexapi: server ignored the page offset and sent %d rows from %d of %d", n, start, total)
	}
	return nil
}

// advance reports whether the walk has ended after a page of n rows whose
// envelope advertised total rows, nil when it carried no totalSize; keys is
// that page's rows by identity, nil for a page holding no row. A page
// repeating the page before it is a server whose rest cannot be paged to,
// whatever its envelope counted. The error says why an ended walk is
// incomplete.
func (p *pager) advance(n int, total *int64, keys []string) (bool, error) {
	if n > math.MaxInt-p.next.Start {
		return true, fmt.Errorf("plexapi: page offset overflows past %d", p.next.Start)
	}
	// A page after the first holding more rows than asked places none of
	// them: stepping past its rows would skip the rows it never sent, which
	// the first page's own arms refuse below for the same reason.
	if p.pages > 0 && n > p.next.Size {
		return true, fmt.Errorf("plexapi: server ignored the page size and sent %d rows for %d", n, p.next.Size)
	}
	// The answering envelope's count is folded in here, before any end is
	// judged, so a stop reports the count this answer gave and not only what
	// an answer before it gave.
	if total != nil {
		p.lastTotal, p.sawTotal = max(p.lastTotal, *total), true
	}
	if keys != nil && slices.Equal(keys, p.prevKeys) {
		return true, p.incomplete(StopNoProgress, p.read+int64(n))
	}
	p.prevKeys = keys
	if total == nil {
		return p.advanceUncounted(n)
	}
	return p.advanceCounted(n)
}

// advanceUncounted ends the walk after an answer that carried no totalSize.
// With no count to read the rows against, the end has to come from the
// server's own stopping behaviour: a rowless answer is the listing's end and a
// short answer is the server capping the window and not its end.
func (p *pager) advanceUncounted(n int) (bool, error) {
	if p.sawTotal {
		// Such an answer places neither its own rows nor the rows an earlier
		// answer counted and did not deliver.
		if n > 0 {
			return true, p.incomplete(StopNoTotal, p.read+int64(n))
		}
		return true, p.incomplete(StopBelowTotal, p.read)
	}
	switch {
	case n > p.next.Size:
		return true, fmt.Errorf("plexapi: server ignored the page size and sent %d rows for %d", n, p.next.Size)
	case n == 0:
		return true, nil
	}
	p.step(n)
	return p.capped()
}

// advanceCounted ends the walk after an answer that advertised a count, which
// advance has folded into lastTotal, against the highest count the walk has
// seen and the growth bound the first counted answer set. An answer that
// reached that count has nothing left to accumulate, so the row cap does not
// judge it; capped holds every arm from which a further request goes out.
func (p *pager) advanceCounted(n int) (bool, error) {
	end := p.next.Start + n
	if p.pages == 0 && n > p.next.Size {
		if int64(end) < p.lastTotal {
			return true, fmt.Errorf("plexapi: server ignored paging and sent rows %d to %d of %d", p.next.Start, end, p.lastTotal)
		}
		p.step(n)
		return true, nil
	}
	if p.maxRows == 0 {
		p.maxRows = rowLimit(p.lastTotal, p.next.Size)
	}
	p.step(n)
	switch {
	case int64(end) >= p.lastTotal:
		return true, nil
	case n == 0:
		return true, p.incomplete(StopBelowTotal, p.read)
	case p.read >= p.maxRows:
		return true, fmt.Errorf("plexapi: listing still growing after %d rows in %d pages (offset %d of %d)", p.read, p.pages, end, p.lastTotal)
	}
	return p.capped()
}

// capped ends a read that has held, or has been told to expect, more rows than
// the row cap allows it to go on accumulating. The count it weighs is the rows
// at or past the origin offset, the advertised count less start, so a resumed
// window is judged by its own rows. A read still under the cap asks for the
// next window, so the bound held is the cap plus one answer's rows, and the
// answer that reached it is yielded first; what bounds one answer is the read
// cap its path carries. It is the backstop under which a totalless server
// ignoring the offset cannot page for ever.
func (p *pager) capped() (bool, error) {
	if p.read <= p.rowCap && p.lastTotal-p.start <= p.rowCap {
		return false, nil
	}
	err := p.incomplete(StopRowLimit, p.read)
	err.Limit = p.rowCap
	return true, err
}

// incomplete names the stop that ended the read, with the count the read had
// been told to expect and the rows it handed over.
func (p *pager) incomplete(stop ReadStop, read int64) *IncompleteReadError {
	return &IncompleteReadError{
		Method: http.MethodGet,
		Path:   p.route,
		Stop:   stop,
		Total:  p.lastTotal,
		Read:   read,
	}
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
// there, so a row that moves, goes or arrives mid-walk cannot hide an unread one.
func walkUpdated(ctx context.Context, sinceUnix int64, size int, wait func(context.Context) error, fetch func(ctx context.Context, since int64, size int) ([]Item, int64, error)) iter.Seq2[Item, error] {
	return func(yield func(Item, error) bool) {
		if size <= 0 {
			yield(Item{}, fmt.Errorf("invalid page size %d", size))
			return
		}
		w := updatedWalk{bound: sinceUnix, size: size, seen: map[string]struct{}{}}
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
	bound         int64
	read, maxRows int64
	size          int
	started       bool
}

func (w *updatedWalk) want() int {
	if w.size > math.MaxInt-len(w.seen) {
		return math.MaxInt
	}
	return len(w.seen) + w.size
}

func (w *updatedWalk) step(ctx context.Context, wait func(context.Context) error, fetch func(ctx context.Context, since int64, size int) ([]Item, int64, error), yield func(Item, error) bool) bool {
	if wait != nil {
		if err := wait(ctx); err != nil {
			yield(Item{}, err)
			return false
		}
	}
	want := w.want()
	rows, total, err := fetch(ctx, w.bound, want)
	if err == nil {
		err = w.check(rows, want, total)
	}
	if err != nil {
		yield(Item{}, err)
		return false
	}
	used, fresh := w.take(rows)
	for i := range fresh {
		if !yield(fresh[i], nil) {
			return false
		}
	}
	if used == len(rows) && int64(used) >= total {
		return false
	}
	if err := w.advance(rows[:used], fresh, total); err != nil {
		yield(Item{}, err)
		return false
	}
	return true
}

func (w *updatedWalk) check(rows []Item, want int, total int64) error {
	n := len(rows)
	switch {
	case n > want:
		return fmt.Errorf("plexapi: server ignored the page size and sent %d rows for %d", n, want)
	case int64(n) > total:
		return fmt.Errorf("plexapi: server sent %d rows of a listing of %d (totalSize missing or wrong)", n, total)
	case n == 0 && total > 0:
		return fmt.Errorf("plexapi: server sent an empty page of a listing of %d updated at or after %d", total, w.bound)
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
