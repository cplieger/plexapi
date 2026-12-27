package plexapi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"iter"
	"math"
	"net/http"
	"slices"
)

// rowID identifies one row of a walk, as a digest, so a row costs the same to
// identify whatever the length of the field naming it. The zero value is a row
// carrying no such field, which is an answer checkAnswer refuses.
type rowID [sha256.Size]byte

// rowDigest is the identity of a row named by s, and the zero rowID for a row
// that carries no identifying field.
func rowDigest(s string) rowID {
	if s == "" {
		return rowID{}
	}
	return sha256.Sum256([]byte(s))
}

// listedRow is one row of an answered page beside the identity that names it,
// so a page's rows and its identities cannot fall out of step and the two
// counts a page is judged by are one. The fetch pairs them, being the side that
// knows which field names a row of its route.
type listedRow[T any] struct {
	row T
	id  rowID
}

// envelope is what an answer's own container says about the window it holds:
// the rows it counts and the offset it answered from, each nil where the
// container carried no such field. A nil offset is an answer
// that did not say which window it holds, never agreement with the one asked
// for.
type envelope struct {
	total  *int64
	offset *int64
}

// listedPage is one answered page of a walk: its rows with their identities,
// what its envelope said about them and the route the request went to, which
// names the answer in an *IncompleteReadError. requestRoute strips the query,
// so every request of one walk carries the same route.
type listedPage[T any] struct {
	route string
	env   envelope
	rows  []listedRow[T]
}

// identities names a page's rows in the page's own order, which is what the
// pager compares and folds: it keeps no row of a page it has handed over.
func identities[T any](rows []listedRow[T]) []rowID {
	ids := make([]rowID, len(rows))
	for i := range rows {
		ids[i] = rows[i].id
	}
	return ids
}

type listWalk[T any] struct {
	fetch func(ctx context.Context, page Page) (listedPage[T], error)
	// route names the walk's requests in the one error no answer produced,
	// the page this walk cannot ask for. Every answered stop reads the route
	// off the answer instead (listedPage.route).
	route  string
	page   Page
	rowCap int64
}

// walkPages yields every row of an offset-paged listing from page.Start,
// page.Size rows per request, one in flight. advanceCounted and
// advanceUncounted own where it ends and whether that end is complete; a
// failed request ends it plainly.
func walkPages[T any](ctx context.Context, w listWalk[T]) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		if err := w.page.validate(); err != nil {
			var zero T
			yield(zero, fmt.Errorf("plexapi: %w for %s", err, w.route))
			return
		}
		p := pager{next: w.page, start: int64(w.page.Start), rowCap: w.rowCap}
		for walkPage(ctx, &p, w, yield) {
		}
	}
}

func walkPage[T any](ctx context.Context, p *pager, w listWalk[T], yield func(T, error) bool) bool {
	var zero T
	got, err := w.fetch(ctx, p.next)
	p.route = got.route
	p.noteWindow(got.env.offset)
	ids := identities(got.rows)
	if err == nil {
		err = p.checkAnswer(ids, got.env.total)
	}
	if err != nil {
		yield(zero, err)
		return false
	}
	for i := range got.rows {
		if !yield(got.rows[i].row, nil) {
			return false
		}
	}
	done, err := p.advance(got.env.total, ids)
	if err != nil {
		yield(zero, err)
	}
	return !done
}

// distinct reports whether a page can stand as evidence that the server
// answered one window twice: it holds a row and no identity appears on two of
// its rows. A page whose rows the walk cannot tell apart is evidence of
// nothing.
func distinct(ids []rowID) bool {
	if len(ids) == 0 {
		return false
	}
	seen := make(map[rowID]struct{}, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			return false
		}
		seen[id] = struct{}{}
	}
	return true
}

type pager struct {
	// seen holds the identities handed over, which a counted end is weighed
	// against.
	seen                 map[rowID]struct{}
	route                string
	prevIDs              []rowID
	next                 Page
	pages, read, maxRows int64
	// lastTotal is the highest row count any answer of the walk advertised.
	// Every end is judged against it, so no later answer, counting fewer rows
	// or none, can end a walk complete below a count one of its own answers
	// stated.
	lastTotal int64
	// start is the origin page's offset, the rows before the read's own
	// window, which capped subtracts from a count covering the whole listing.
	start  int64
	rowCap int64
	// windowNamed is set where the read's first answer named the offset that
	// request asked for. A read resumed at a nonzero start cannot claim
	// completeness without it: every row of its first answer is new, so no
	// identity contradicts a server that answered the listing's head instead.
	windowNamed bool
	// windowMissed is set by an answer naming another offset than the one asked
	// for, whose rows no end can place.
	windowMissed bool
}

// noteWindow records what an answer's own offset field says about the window
// asked for. Only the read's first answer can confirm where the read began: by a
// later one the rows of an unconfirmed window are already handed over.
func (p *pager) noteWindow(offset *int64) {
	switch {
	case offset == nil:
	case *offset != int64(p.next.Start):
		p.windowMissed = true
	case p.pages == 0:
		p.windowNamed = true
	}
}

// ended is the verdict on a read that reached the end of what its answers
// offered. A read from offset 0 asked for the whole listing, so that end is
// complete. A read resumed at a nonzero start is complete only where its
// first answer named that offset. An answer naming another offset than the one
// asked for, on any page, leaves its rows unplaced, so the rows are handed over
// and the read stops on StopWindowUnconfirmed. Only complete and
// rowless call this, so a read stopping for a reason of its own keeps it.
func (p *pager) ended() error {
	if !p.windowMissed && (p.start == 0 || p.windowNamed) {
		return nil
	}
	return p.incomplete(StopWindowUnconfirmed, p.read)
}

// rowless is the verdict on an answer listing no row in a read no answer of
// which carried a count, so nothing says the listing ended there. The window is
// judged first: a resumed read's doubt about rows skipped is the one its caller
// acts on.
func (p *pager) rowless() error {
	if err := p.ended(); err != nil {
		return err
	}
	return p.incomplete(StopEndUnconfirmed, p.read)
}

// checkAnswer refuses an answer whose own numbers contradict the listing it
// says it is part of, before any of its rows is yielded, and one that left a row
// unnamed. ids names the rows the answer listed, and total is its envelope's
// count, nil where it carried none.
func (p *pager) checkAnswer(ids []rowID, total *int64) error {
	if i := slices.Index(ids, rowID{}); i >= 0 {
		// The offset saturates rather than wraps: a wrapped number would
		// point the reader at another row.
		at := math.MaxInt
		if i <= math.MaxInt-p.next.Start {
			at = p.next.Start + i
		}
		return fmt.Errorf("plexapi: server sent a row with no identity at offset %d", at)
	}
	n := len(ids)
	if total == nil {
		return nil
	}
	if int64(n) > *total {
		return rowsPastTotal(n, *total)
	}
	return offsetIgnored(n, int64(p.next.Start), *total)
}

// rowsPastTotal is the wire fault of an answer listing more rows than the
// count its envelope carries, which every negative count is: the two numbers
// contradict each other, so neither can place the rows.
func rowsPastTotal(n int, total int64) error {
	return fmt.Errorf("plexapi: server sent %d rows of a listing of %d (totalSize wrong)", n, total)
}

// oversizePage is the wire fault of an answer holding more rows than the
// request asked for, which is not the window asked for: neither stepping by
// the asked size nor stepping past its rows places its rows.
func oversizePage(n, asked int) error {
	return fmt.Errorf("plexapi: server ignored the page size and sent %d rows for %d", n, asked)
}

// offsetIgnored reports a page from a nonzero offset whose rows end past
// total: they are not the window that offset asked for, whether or not the
// page holds more rows than asked. A rowless answer is exempt, being how a
// listing that shrank below the offset answers. It compares against
// total-start so the sum cannot overflow.
func offsetIgnored(n int, start, total int64) error {
	if start == 0 || n == 0 {
		return nil
	}
	if int64(n) > total-start {
		return fmt.Errorf("plexapi: server ignored the page offset and sent %d rows from %d of %d", n, start, total)
	}
	return nil
}

// advance reports whether the walk has ended after a page of the rows ids
// names, in the page's own order, under an envelope advertising total rows, nil
// where it carried no totalSize. A page repeating the page before it is a server
// whose rest cannot be paged to, whatever its envelope counted. The error says
// why an ended walk is incomplete.
func (p *pager) advance(total *int64, ids []rowID) (bool, error) {
	n := len(ids)
	if n > math.MaxInt-p.next.Start {
		return true, fmt.Errorf("plexapi: page offset overflows past %d", p.next.Start)
	}
	// A page after the first holding more rows than asked places none of
	// them (oversizePage), which the first page's own arms refuse below for
	// the same reason.
	if p.pages > 0 && n > p.next.Size {
		return true, oversizePage(n, p.next.Size)
	}
	// The answering envelope's count is folded in here, before any end is
	// judged.
	if total != nil {
		p.lastTotal = max(p.lastTotal, *total)
	}
	// A whole page repeated is a server stuck at one window, which is its own
	// stop whatever its envelope counted. Comparing first keeps distinct's map
	// off every page but a repeat.
	if slices.Equal(ids, p.prevIDs) && distinct(ids) {
		return true, p.incomplete(StopNoProgress, p.read+int64(n))
	}
	p.prevIDs = ids
	// Only advanceUncounted reads twice, and no counted answer reaches it:
	// computing it there would build a map per page for nobody.
	twice := total == nil && p.handedOverTwice(ids)
	p.fold(ids)
	if total == nil {
		return p.advanceUncounted(n, twice)
	}
	return p.advanceCounted(n)
}

// handedOverTwice reports whether a page hands over an identity this read
// already handed over, in the page itself or on an earlier one, which a
// listing holding still cannot do. It reads seen before fold absorbs the page.
func (p *pager) handedOverTwice(ids []rowID) bool {
	page := make(map[rowID]struct{}, len(ids))
	for _, id := range ids {
		_, earlier := p.seen[id]
		_, here := page[id]
		if earlier || here {
			return true
		}
		page[id] = struct{}{}
	}
	return false
}

// fold records the identities a page handed over, which is what a counted end
// is weighed against. A repeated identity does not grow the set, so it leaves
// the walk short of the count it was told to expect. The walk's own row cap
// bounds the set.
func (p *pager) fold(ids []rowID) {
	if p.seen == nil {
		p.seen = make(map[rowID]struct{}, len(ids))
	}
	for _, id := range ids {
		p.seen[id] = struct{}{}
	}
}

// advanceUncounted ends the walk after an answer whose envelope carried no
// count. The end has to come from the server's own stopping behaviour: a rowless
// answer ends it, completely or not as rowless judges, and a short answer is
// the server capping the window and not its end. A row handed over twice
// (twice) ends it as it ends a counted read, the evidence being the same.
func (p *pager) advanceUncounted(n int, twice bool) (bool, error) {
	// An answer carrying no count whose rows reach a count this read weighed
	// is the counted end it is, complete weighing the identities it handed
	// over: nothing is left for the missing count to place.
	if p.lastTotal > 0 && int64(p.next.Start+n) == p.lastTotal {
		p.step(n)
		return true, p.complete()
	}
	if p.lastTotal > 0 {
		// Such an answer places neither its own rows nor the rows an earlier
		// answer counted and did not deliver.
		if n > 0 {
			return true, p.incomplete(StopNoTotal, p.read+int64(n))
		}
		return true, p.incomplete(StopBelowTotal, p.read)
	}
	switch {
	case n > p.next.Size:
		return true, oversizePage(n, p.next.Size)
	case n == 0:
		return true, p.rowless()
	}
	p.step(n)
	if twice {
		return true, p.incomplete(StopUnidentified, p.read)
	}
	return p.capped()
}

// advanceCounted ends the walk after an answer whose count this read weighs,
// which advance has folded into lastTotal, against the highest count the walk
// has weighed and the growth bound the first counted answer set over the read's
// own window, the advertised count less start. An answer that reached that count has nothing
// left to accumulate, so the row cap does not judge it; capped holds every
// arm from which a further request goes out.
func (p *pager) advanceCounted(n int) (bool, error) {
	end := p.next.Start + n
	if p.pages == 0 && n > p.next.Size {
		if int64(end) < p.lastTotal {
			return true, fmt.Errorf("plexapi: server ignored paging and sent rows %d to %d of %d", p.next.Start, end, p.lastTotal)
		}
		p.step(n)
		return true, p.complete()
	}
	if p.maxRows == 0 {
		p.maxRows = rowLimit(p.lastTotal-p.start, p.next.Size)
	}
	p.step(n)
	switch {
	case int64(end) >= p.lastTotal:
		return true, p.complete()
	case n == 0:
		return true, p.incomplete(StopBelowTotal, p.read)
	case p.read >= p.maxRows:
		return true, fmt.Errorf("plexapi: listing still growing after %d rows in %d pages (offset %d of %d)", p.read, p.pages, end, p.lastTotal)
	}
	return p.capped()
}

// complete judges a read whose offset reached the count its answers
// advertised: it is complete only having handed over that many rows, each once,
// so one identity twice ends it incomplete instead: a listing that reshuffles
// between two requests hands one row over twice and leaves another unread while
// the offsets still add up.
func (p *pager) complete() error {
	if n := int64(len(p.seen)); n == p.read && n >= p.lastTotal-p.start {
		return p.ended()
	}
	return p.incomplete(StopUnidentified, p.read)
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

type updatedRead struct {
	fetch  func(ctx context.Context, since int64, size int) ([]Item, *int64, error)
	route  string
	bound  int64
	rowCap int64
	size   int
}

// walkUpdated walks a listing that fetch filters to rows updated at or after
// a bound, ascending by UpdatedAt, reading every page from offset 0 with room
// for size new rows and yielding at most size of them. It never skips by
// offset: a row is new unless it sits at the bound with a key already yielded
// there, so a row that moves, goes or arrives mid-walk cannot hide an unread
// one.
func walkUpdated(ctx context.Context, r updatedRead) iter.Seq2[Item, error] {
	return func(yield func(Item, error) bool) {
		if r.size <= 0 {
			yield(Item{}, refuse("plexapi: invalid page size %d for %s", r.size, r.route))
			return
		}
		w := updatedWalk{req: r, bound: r.bound, seen: map[string]struct{}{}}
		for w.step(ctx, yield) {
		}
	}
}

// updatedWalk is walkUpdated's cursor. Invariant: every row updated before
// bound has been yielded, and seen holds the keys yielded at bound itself;
// a seen key that leaves bound costs one row of room, never a skipped row.
// bound and seen come only from the consumed prefix of a page (take): taking
// them from rows past it would count an unyielded row as read.
type updatedWalk struct {
	seen map[string]struct{}
	req  updatedRead
	// lastTotal is the highest count an answer of the walk advertised for the
	// rows at or after its own bound, which is what a stop reports.
	lastTotal     int64
	bound         int64
	read, maxRows int64
	started       bool
}

func (w *updatedWalk) want() int {
	if w.req.size > math.MaxInt-len(w.seen) {
		return math.MaxInt
	}
	return len(w.seen) + w.req.size
}

// wedged says what an answer over the read cap means where rows at the bound
// have already been read: every further request asks for those rows plus
// size, which is the floor of its window. A smaller size still moves the
// bound where size is the larger term, so only a floor outgrowing the cap on
// its own leaves raising it as the remedy. It wraps the cap's own error,
// whose Limit a caller still reads.
func (w *updatedWalk) wedged(err error) error {
	if len(w.seen) == 0 {
		return err
	}
	if _, ok := errors.AsType[*ResponseTooLargeError](err); !ok {
		return err
	}
	return fmt.Errorf("plexapi: the %d rows updated at %d already read ride in every further request of this "+
		"walk, so no size shrinks its window below them: ask for a smaller size, or raise WithMaxListBodyBytes "+
		"where those rows alone outgrow it: %w", len(w.seen), w.bound, err)
}

func (w *updatedWalk) step(ctx context.Context, yield func(Item, error) bool) bool {
	want := w.want()
	rows, total, err := w.req.fetch(ctx, w.bound, want)
	if err == nil {
		err = w.check(rows, want, total)
	} else {
		err = w.wedged(err)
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
	// checkCounts ends every answer carrying no count, and refuses one
	// listing more rows than its count, so used at the count is every row it
	// carried.
	if int64(used) >= *total {
		return false
	}
	if err := w.advance(rows[:used], fresh, *total); err != nil {
		yield(Item{}, err)
		return false
	}
	return true
}

// checkCounts refuses an answer whose own count contradicts the rows it
// carries, and one carrying no count where this read needs one: the bound it
// stops an endless listing at is a count plus size, so only its first answer
// may arrive without one, and only while it lists no row. That answer's own
// emptiness is unmeasured, the field a count would have come in being absent,
// so it ends the read on StopEndUnconfirmed rather than completing it.
func (w *updatedWalk) checkCounts(n, want int, total *int64) error {
	switch {
	case n > want:
		return oversizePage(n, want)
	case total == nil && (w.started || n > 0):
		return fmt.Errorf("plexapi: server answered %d rows updated at or after %d under no totalSize, so "+
			"nothing bounds this read and its end cannot be told from a short answer", n, w.bound)
	case total == nil:
		return &IncompleteReadError{Method: http.MethodGet, Path: w.req.route, Stop: StopEndUnconfirmed}
	case int64(n) > *total:
		return rowsPastTotal(n, *total)
	case n == 0 && *total > 0:
		return fmt.Errorf("plexapi: server sent an empty page of a listing of %d updated at or after %d", *total, w.bound)
	}
	return nil
}

func (w *updatedWalk) check(rows []Item, want int, total *int64) error {
	if err := w.checkCounts(len(rows), want, total); err != nil {
		return err
	}
	n := len(rows)
	// No message names a ratingKey: it is a string the server or a proxy
	// wrote, so it can carry a credential into a consumer's logs.
	keys := make(map[string]struct{}, n)
	prev := w.bound
	for i := range rows {
		it := &rows[i]
		if it.RatingKey == "" {
			return fmt.Errorf("plexapi: server sent an item updated at %d with no ratingKey", it.UpdatedAt)
		}
		if _, dup := keys[it.RatingKey]; dup {
			return errors.New("plexapi: server sent one ratingKey twice in one answer")
		}
		keys[it.RatingKey] = struct{}{}
		switch u := it.UpdatedAt; {
		case i == 0 && u < prev:
			return fmt.Errorf("plexapi: server ignored the updatedAt filter: an item updated at %d is below %d", u, prev)
		case u < prev:
			return fmt.Errorf("plexapi: server ignored the updatedAt sort: an item updated at %d follows %d, out of order", u, prev)
		default:
			prev = u
		}
	}
	return nil
}

func (w *updatedWalk) take(rows []Item) (used int, fresh []Item) {
	fresh = make([]Item, 0, min(len(rows), w.req.size))
	for i := range rows {
		if _, ok := w.seen[rows[i].RatingKey]; ok && rows[i].UpdatedAt == w.bound {
			continue
		}
		if fresh = append(fresh, rows[i]); len(fresh) == w.req.size {
			return i + 1, fresh
		}
	}
	return len(rows), fresh
}

func (w *updatedWalk) advance(consumed, fresh []Item, total int64) error {
	if !w.started {
		w.maxRows = rowLimit(total, w.req.size)
		w.started = true
	}
	w.lastTotal = max(w.lastTotal, total)
	w.read += int64(len(fresh))
	switch {
	case len(fresh) == 0:
		return fmt.Errorf("plexapi: server sent no unread row updated at or after %d (%d rows of %d, all read)", w.bound, len(consumed), total)
	case w.read >= w.maxRows:
		return fmt.Errorf("plexapi: updated-since listing still growing after %d rows (%d at or after %d)", w.read, total, w.bound)
	case w.read > w.req.rowCap, total > w.req.rowCap:
		return w.capped()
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

// capped ends an incremental read asked to hold, or told to expect, more rows
// than the caller's cap allows it to go on accumulating, as capped ends an
// offset-paged one: the rows a count the answering server chose would add
// are no budget of the caller's.
func (w *updatedWalk) capped() error {
	return &IncompleteReadError{
		Method: http.MethodGet,
		Path:   w.req.route,
		Stop:   StopRowLimit,
		Total:  w.lastTotal,
		Read:   w.read,
		Limit:  w.req.rowCap,
	}
}
